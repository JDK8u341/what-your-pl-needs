package harness

import (
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// VTCell represents a single terminal grid cell.
// Width is 1 for narrow runes, 2 for wide CJK/Emoji lead cells, and 0 for the trailing continuation cell of a wide rune.
type VTCell struct {
	Rune  rune
	Width uint8
}

type vtParseState uint8

const (
	vtStateGround vtParseState = iota
	vtStateEsc
	vtStateEscSkip1
	vtStateCSI
	vtStateOSC
	vtStateOSCEsc
	vtStateDCS
	vtStateDCSEsc
)

// VT100 is a pure-Go headless terminal emulator with 2D grid, CJK/Emoji width tracking,
// alt-screen buffer, OSC skipping, DEC private mode handling, and child-DSR \x1b[6n replies.
type VT100 struct {
	mu           sync.Mutex
	rows         int
	cols         int
	primary      [][]VTCell
	alt          [][]VTCell
	useAlt       bool
	row          int
	col          int
	savedRow     int
	savedCol     int
	altSavedRow  int
	altSavedCol  int
	scrollTop    int
	scrollBottom int
	wrapPending  bool
	onDSR        func(reply []byte)

	utf8Buf [4]byte
	utf8Len int

	state     vtParseState
	csiParams []int
	csiCur    int
	csiHasNum bool
	csiPriv   byte
}

// NewVT100 creates a headless VT100 emulator with the given dimensions (defaulting to 80x24 if <= 0).
func NewVT100(cols, rows int, onDSR func(reply []byte)) *VT100 {
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	v := &VT100{
		cols:         cols,
		rows:         rows,
		primary:      makeGrid(rows, cols),
		alt:          makeGrid(rows, cols),
		scrollTop:    0,
		scrollBottom: rows - 1,
		onDSR:        onDSR,
	}
	return v
}

func makeGrid(rows, cols int) [][]VTCell {
	g := make([][]VTCell, rows)
	for r := 0; r < rows; r++ {
		row := make([]VTCell, cols)
		for c := 0; c < cols; c++ {
			row[c] = VTCell{Rune: ' ', Width: 1}
		}
		g[r] = row
	}
	return g
}

func (v *VT100) activeGrid() [][]VTCell {
	if v.useAlt {
		return v.alt
	}
	return v.primary
}

// Resize updates the terminal dimensions, preserving existing content from the top-left.
func (v *VT100) Resize(cols, rows int) {
	if cols <= 0 {
		cols = 1
	}
	if rows <= 0 {
		rows = 1
	}
	v.mu.Lock()
	defer v.mu.Unlock()

	v.primary = resizeGrid(v.primary, rows, cols)
	v.alt = resizeGrid(v.alt, rows, cols)
	v.rows = rows
	v.cols = cols
	v.scrollTop = 0
	v.scrollBottom = rows - 1
	if v.row >= rows {
		v.row = rows - 1
	}
	if v.col >= cols {
		v.col = cols - 1
	}
	v.wrapPending = false
}

func resizeGrid(old [][]VTCell, newRows, newCols int) [][]VTCell {
	ng := makeGrid(newRows, newCols)
	copyRows := len(old)
	if newRows < copyRows {
		copyRows = newRows
	}
	for r := 0; r < copyRows; r++ {
		copyCols := len(old[r])
		if newCols < copyCols {
			copyCols = newCols
		}
		copy(ng[r][:copyCols], old[r][:copyCols])
		// Do not leave a half-split wide character at the right edge.
		if copyCols > 0 && ng[r][copyCols-1].Width == 2 {
			ng[r][copyCols-1] = VTCell{Rune: ' ', Width: 1}
		}
	}
	return ng
}

// Write feeds raw PTY output bytes into the VT100 state machine.
func (v *VT100) Write(p []byte) {
	var dsrReplies [][]byte

	v.mu.Lock()
	for _, b := range p {
		switch v.state {
		case vtStateGround:
			v.feedGroundByte(b)
		case vtStateEsc:
			v.feedEscByte(b)
		case vtStateEscSkip1:
			v.state = vtStateGround
		case vtStateCSI:
			if reply := v.feedCSIByte(b); reply != nil {
				dsrReplies = append(dsrReplies, reply)
			}
		case vtStateOSC:
			if b == 0x07 {
				v.state = vtStateGround
			} else if b == 0x1B {
				v.state = vtStateOSCEsc
			}
		case vtStateOSCEsc:
			if b == '\\' || b == 0x07 {
				v.state = vtStateGround
			} else if b != 0x1B {
				v.state = vtStateOSC
			}
		case vtStateDCS:
			if b == 0x07 {
				v.state = vtStateGround
			} else if b == 0x1B {
				v.state = vtStateDCSEsc
			}
		case vtStateDCSEsc:
			if b == '\\' || b == 0x07 {
				v.state = vtStateGround
			} else if b != 0x1B {
				v.state = vtStateDCS
			}
		}
	}
	cb := v.onDSR
	v.mu.Unlock()

	if cb != nil {
		for _, rep := range dsrReplies {
			cb(rep)
		}
	}
}

func (v *VT100) feedGroundByte(b byte) {
	if b < 0x20 {
		v.utf8Len = 0
		v.execC0(b)
		return
	}
	if b == 0x7F {
		v.utf8Len = 0
		return
	}
	if b < 0x80 {
		v.utf8Len = 0
		v.putRune(rune(b))
		return
	}

	// Start of a new UTF-8 multi-byte sequence while a partial invalid sequence was pending.
	if v.utf8Len > 0 && b >= 0xC0 {
		v.utf8Len = 0
	}
	if v.utf8Len == 0 && b < 0xC0 {
		// Unexpected continuation byte.
		return
	}
	v.utf8Buf[v.utf8Len] = b
	v.utf8Len++
	if utf8.FullRune(v.utf8Buf[:v.utf8Len]) {
		r, _ := utf8.DecodeRune(v.utf8Buf[:v.utf8Len])
		v.utf8Len = 0
		if r != utf8.RuneError {
			v.putRune(r)
		}
		return
	}
	if v.utf8Len >= len(v.utf8Buf) {
		v.utf8Len = 0
	}
}

func (v *VT100) execC0(b byte) {
	switch b {
	case 0x1B: // ESC
		v.state = vtStateEsc
	case '\r':
		v.col = 0
		v.wrapPending = false
	case '\n', '\v', '\f':
		v.indexDown()
		v.wrapPending = false
	case '\b':
		if v.wrapPending {
			v.wrapPending = false
		} else if v.col > 0 {
			v.col--
		}
	case '\t':
		v.wrapPending = false
		next := ((v.col / 8) + 1) * 8
		if next >= v.cols {
			next = v.cols - 1
		}
		v.col = next
	}
}

func (v *VT100) feedEscByte(b byte) {
	switch b {
	case '[':
		v.state = vtStateCSI
		v.csiParams = v.csiParams[:0]
		v.csiCur = 0
		v.csiHasNum = false
		v.csiPriv = 0
	case ']':
		v.state = vtStateOSC
	case 'P', 'X', '^', '_':
		v.state = vtStateDCS
	case '(', ')', '*', '+', '#':
		v.state = vtStateEscSkip1
	case '7':
		v.saveCursor()
		v.state = vtStateGround
	case '8':
		v.restoreCursor()
		v.state = vtStateGround
	case 'D':
		v.indexDown()
		v.wrapPending = false
		v.state = vtStateGround
	case 'M':
		v.reverseIndex()
		v.wrapPending = false
		v.state = vtStateGround
	case 'E':
		v.col = 0
		v.indexDown()
		v.wrapPending = false
		v.state = vtStateGround
	case 'c':
		v.reset()
		v.state = vtStateGround
	default:
		v.state = vtStateGround
	}
}

func (v *VT100) feedCSIByte(b byte) []byte {
	if b == 0x1B {
		v.state = vtStateEsc
		return nil
	}
	if b < 0x20 {
		v.execC0(b)
		return nil
	}
	if b >= '0' && b <= '9' {
		v.csiCur = v.csiCur*10 + int(b-'0')
		v.csiHasNum = true
		return nil
	}
	if b == ';' {
		if v.csiHasNum {
			v.csiParams = append(v.csiParams, v.csiCur)
		} else {
			v.csiParams = append(v.csiParams, 0)
		}
		v.csiCur = 0
		v.csiHasNum = false
		return nil
	}
	if (b == '?' || b == '>' || b == '<' || b == '=') && len(v.csiParams) == 0 && !v.csiHasNum {
		v.csiPriv = b
		return nil
	}
	if b < 0x40 {
		// Intermediate or sub-parameter bytes (e.g. ':', ' ').
		return nil
	}

	if v.csiHasNum || len(v.csiParams) > 0 {
		if v.csiHasNum {
			v.csiParams = append(v.csiParams, v.csiCur)
		} else {
			v.csiParams = append(v.csiParams, 0)
		}
	}
	v.state = vtStateGround
	return v.execCSI(b)
}

func (v *VT100) param(idx, def int) int {
	if idx >= len(v.csiParams) || v.csiParams[idx] <= 0 {
		return def
	}
	return v.csiParams[idx]
}

func (v *VT100) paramZero(idx, def int) int {
	if idx >= len(v.csiParams) {
		return def
	}
	return v.csiParams[idx]
}

func (v *VT100) execCSI(final byte) []byte {
	if v.csiPriv != 0 {
		if v.csiPriv == '?' && (final == 'h' || final == 'l') {
			set := final == 'h'
			for _, p := range v.csiParams {
				switch p {
				case 1049:
					if set {
						v.saveCursor()
						v.useAlt = true
						v.clearGrid(v.alt)
						v.row, v.col = 0, 0
						v.wrapPending = false
					} else {
						v.useAlt = false
						v.restoreCursor()
						v.wrapPending = false
					}
				case 47, 1047:
					if set {
						v.useAlt = true
						v.clearGrid(v.alt)
					} else {
						v.useAlt = false
					}
					v.wrapPending = false
				}
			}
		}
		// All unknown DEC private modes (e.g. ?25h/l, ?2004h/l, ?9001h) are cleanly ignored.
		return nil
	}

	switch final {
	case 'A': // CUU
		n := v.param(0, 1)
		top := 0
		if v.row >= v.scrollTop {
			top = v.scrollTop
		}
		v.row -= n
		if v.row < top {
			v.row = top
		}
		v.wrapPending = false
	case 'B': // CUD
		n := v.param(0, 1)
		bot := v.rows - 1
		if v.row <= v.scrollBottom {
			bot = v.scrollBottom
		}
		v.row += n
		if v.row > bot {
			v.row = bot
		}
		v.wrapPending = false
	case 'C': // CUF
		n := v.param(0, 1)
		v.col += n
		if v.col >= v.cols {
			v.col = v.cols - 1
		}
		v.wrapPending = false
	case 'D': // CUB
		n := v.param(0, 1)
		v.col -= n
		if v.col < 0 {
			v.col = 0
		}
		v.wrapPending = false
	case 'E': // CNL
		n := v.param(0, 1)
		v.row += n
		if v.row >= v.rows {
			v.row = v.rows - 1
		}
		v.col = 0
		v.wrapPending = false
	case 'F': // CPL
		n := v.param(0, 1)
		v.row -= n
		if v.row < 0 {
			v.row = 0
		}
		v.col = 0
		v.wrapPending = false
	case 'G', '`': // CHA / HPA
		c := v.param(0, 1) - 1
		v.col = clampInt(c, 0, v.cols-1)
		v.wrapPending = false
	case 'd': // VPA
		r := v.param(0, 1) - 1
		v.row = clampInt(r, 0, v.rows-1)
		v.wrapPending = false
	case 'H', 'f': // CUP / HVP
		r := v.param(0, 1) - 1
		c := v.param(1, 1) - 1
		v.row = clampInt(r, 0, v.rows-1)
		v.col = clampInt(c, 0, v.cols-1)
		v.wrapPending = false
	case 'J': // ED
		mode := v.paramZero(0, 0)
		g := v.activeGrid()
		switch mode {
		case 0:
			v.clearRowRange(g, v.row, v.col, v.cols)
			for r := v.row + 1; r < v.rows; r++ {
				v.clearRowRange(g, r, 0, v.cols)
			}
		case 1:
			for r := 0; r < v.row; r++ {
				v.clearRowRange(g, r, 0, v.cols)
			}
			v.clearRowRange(g, v.row, 0, v.col+1)
		case 2, 3:
			v.clearGrid(g)
		}
		v.wrapPending = false
	case 'K': // EL
		mode := v.paramZero(0, 0)
		g := v.activeGrid()
		switch mode {
		case 0:
			v.clearRowRange(g, v.row, v.col, v.cols)
		case 1:
			v.clearRowRange(g, v.row, 0, v.col+1)
		case 2:
			v.clearRowRange(g, v.row, 0, v.cols)
		}
		v.wrapPending = false
	case 'L': // IL
		if v.row >= v.scrollTop && v.row <= v.scrollBottom {
			n := v.param(0, 1)
			v.scrollRegionDown(v.row, v.scrollBottom, n)
		}
		v.wrapPending = false
	case 'M': // DL
		if v.row >= v.scrollTop && v.row <= v.scrollBottom {
			n := v.param(0, 1)
			v.scrollRegionUp(v.row, v.scrollBottom, n)
		}
		v.wrapPending = false
	case 'P': // DCH
		n := v.param(0, 1)
		g := v.activeGrid()
		if n > v.cols-v.col {
			n = v.cols - v.col
		}
		copy(g[v.row][v.col:], g[v.row][v.col+n:])
		v.clearRowRange(g, v.row, v.cols-n, v.cols)
		v.wrapPending = false
	case '@': // ICH
		n := v.param(0, 1)
		g := v.activeGrid()
		if n > v.cols-v.col {
			n = v.cols - v.col
		}
		copy(g[v.row][v.col+n:], g[v.row][v.col:v.cols-n])
		v.clearRowRange(g, v.row, v.col, v.col+n)
		v.wrapPending = false
	case 'X': // ECH
		n := v.param(0, 1)
		end := v.col + n
		if end > v.cols {
			end = v.cols
		}
		v.clearRowRange(v.activeGrid(), v.row, v.col, end)
		v.wrapPending = false
	case 'r': // DECSTBM
		top := v.param(0, 1) - 1
		bot := v.param(1, v.rows) - 1
		top = clampInt(top, 0, v.rows-1)
		bot = clampInt(bot, 0, v.rows-1)
		if top < bot {
			v.scrollTop = top
			v.scrollBottom = bot
		} else {
			v.scrollTop = 0
			v.scrollBottom = v.rows - 1
		}
		v.row, v.col = 0, 0
		v.wrapPending = false
	case 'S': // SU
		n := v.param(0, 1)
		v.scrollRegionUp(v.scrollTop, v.scrollBottom, n)
	case 'T': // SD
		n := v.param(0, 1)
		v.scrollRegionDown(v.scrollTop, v.scrollBottom, n)
	case 's':
		v.saveCursor()
	case 'u':
		v.restoreCursor()
	case 'n': // DSR
		if v.paramZero(0, 0) == 6 {
			return []byte(fmt.Sprintf("\x1b[%d;%dR", v.row+1, v.col+1))
		}
	case 'm': // SGR (attributes ignored; cell runes preserved)
	}
	return nil
}

func (v *VT100) putRune(r rune) {
	w := runeDisplayWidth(r)
	if w == 0 {
		return
	}
	if v.wrapPending {
		v.col = 0
		v.indexDown()
		v.wrapPending = false
	}
	if w == 2 && v.cols >= 2 && v.col == v.cols-1 {
		v.clearCell(v.activeGrid(), v.row, v.col)
		v.col = 0
		v.indexDown()
	}

	g := v.activeGrid()
	// Repair any wide-character cell that we are overwriting partially.
	if g[v.row][v.col].Width == 0 && v.col > 0 {
		g[v.row][v.col-1] = VTCell{Rune: ' ', Width: 1}
	} else if g[v.row][v.col].Width == 2 && v.col+1 < v.cols {
		g[v.row][v.col+1] = VTCell{Rune: ' ', Width: 1}
	}
	if w == 2 && v.col+1 < v.cols {
		if g[v.row][v.col+1].Width == 2 && v.col+2 < v.cols {
			g[v.row][v.col+2] = VTCell{Rune: ' ', Width: 1}
		}
	}

	if w == 2 && v.cols == 1 {
		w = 1
	}

	g[v.row][v.col] = VTCell{Rune: r, Width: w}
	if w == 2 && v.col+1 < v.cols {
		g[v.row][v.col+1] = VTCell{Rune: 0, Width: 0}
		if v.col+2 >= v.cols {
			v.col = v.cols - 1
			v.wrapPending = true
		} else {
			v.col += 2
		}
		return
	}
	if v.col+1 >= v.cols {
		v.wrapPending = true
	} else {
		v.col++
	}
}

func (v *VT100) clearCell(g [][]VTCell, r, c int) {
	if r < 0 || r >= v.rows || c < 0 || c >= v.cols {
		return
	}
	if g[r][c].Width == 0 && c > 0 {
		g[r][c-1] = VTCell{Rune: ' ', Width: 1}
	} else if g[r][c].Width == 2 && c+1 < v.cols {
		g[r][c+1] = VTCell{Rune: ' ', Width: 1}
	}
	g[r][c] = VTCell{Rune: ' ', Width: 1}
}

func (v *VT100) clearRowRange(g [][]VTCell, r, startCol, endCol int) {
	if r < 0 || r >= v.rows {
		return
	}
	if startCol < 0 {
		startCol = 0
	}
	if endCol > v.cols {
		endCol = v.cols
	}
	for c := startCol; c < endCol; c++ {
		v.clearCell(g, r, c)
	}
}

func (v *VT100) clearGrid(g [][]VTCell) {
	for r := 0; r < v.rows; r++ {
		for c := 0; c < v.cols; c++ {
			g[r][c] = VTCell{Rune: ' ', Width: 1}
		}
	}
}

func (v *VT100) indexDown() {
	if v.row == v.scrollBottom {
		v.scrollRegionUp(v.scrollTop, v.scrollBottom, 1)
	} else if v.row < v.rows-1 {
		v.row++
	}
}

func (v *VT100) reverseIndex() {
	if v.row == v.scrollTop {
		v.scrollRegionDown(v.scrollTop, v.scrollBottom, 1)
	} else if v.row > 0 {
		v.row--
	}
}

func (v *VT100) scrollRegionUp(top, bot, n int) {
	g := v.activeGrid()
	if n <= 0 || top >= bot {
		if n > 0 && top == bot {
			v.clearRowRange(g, top, 0, v.cols)
		}
		return
	}
	height := bot - top + 1
	if n > height {
		n = height
	}
	for r := top; r <= bot-n; r++ {
		copy(g[r], g[r+n])
	}
	for r := bot - n + 1; r <= bot; r++ {
		for c := 0; c < v.cols; c++ {
			g[r][c] = VTCell{Rune: ' ', Width: 1}
		}
	}
}

func (v *VT100) scrollRegionDown(top, bot, n int) {
	g := v.activeGrid()
	if n <= 0 || top >= bot {
		if n > 0 && top == bot {
			v.clearRowRange(g, top, 0, v.cols)
		}
		return
	}
	height := bot - top + 1
	if n > height {
		n = height
	}
	for r := bot; r >= top+n; r-- {
		copy(g[r], g[r-n])
	}
	for r := top; r < top+n; r++ {
		for c := 0; c < v.cols; c++ {
			g[r][c] = VTCell{Rune: ' ', Width: 1}
		}
	}
}

func (v *VT100) saveCursor() {
	if v.useAlt {
		v.altSavedRow, v.altSavedCol = v.row, v.col
	} else {
		v.savedRow, v.savedCol = v.row, v.col
	}
}

func (v *VT100) restoreCursor() {
	if v.useAlt {
		v.row = clampInt(v.altSavedRow, 0, v.rows-1)
		v.col = clampInt(v.altSavedCol, 0, v.cols-1)
	} else {
		v.row = clampInt(v.savedRow, 0, v.rows-1)
		v.col = clampInt(v.savedCol, 0, v.cols-1)
	}
}

func (v *VT100) reset() {
	v.useAlt = false
	v.clearGrid(v.primary)
	v.clearGrid(v.alt)
	v.row, v.col = 0, 0
	v.savedRow, v.savedCol = 0, 0
	v.altSavedRow, v.altSavedCol = 0, 0
	v.scrollTop = 0
	v.scrollBottom = v.rows - 1
	v.wrapPending = false
}

// Lines returns each row of the active terminal grid with trailing ASCII spaces trimmed.
func (v *VT100) Lines() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	g := v.activeGrid()
	out := make([]string, v.rows)
	for r := 0; r < v.rows; r++ {
		var b strings.Builder
		for c := 0; c < v.cols; c++ {
			cell := g[r][c]
			if cell.Width == 0 {
				continue
			}
			ch := cell.Rune
			if ch == 0 {
				ch = ' '
			}
			b.WriteRune(ch)
		}
		out[r] = strings.TrimRight(b.String(), " ")
	}
	return out
}

// Line returns a single row with trailing spaces trimmed.
func (v *VT100) Line(row int) string {
	lines := v.Lines()
	if row < 0 || row >= len(lines) {
		return ""
	}
	return lines[row]
}

// Cursor returns the 0-based (row, col) cursor position.
func (v *VT100) Cursor() (int, int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.row, v.col
}

// InAltScreen reports whether the alternate screen buffer is active.
func (v *VT100) InAltScreen() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.useAlt
}

// Snapshot returns the full grid joined by newlines.
func (v *VT100) Snapshot() string {
	return strings.Join(v.Lines(), "\n")
}

func clampInt(val, lo, hi int) int {
	if val < lo {
		return lo
	}
	if val > hi {
		return hi
	}
	return val
}

func runeDisplayWidth(r rune) uint8 {
	if r < 0x20 || (r >= 0x7F && r < 0xA0) {
		return 0
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	// Variation selectors
	if (r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF) {
		return 0
	}
	// East Asian Wide + Emoji blocks
	if (r >= 0x1100 && r <= 0x115F) ||
		r == 0x2329 || r == 0x232A ||
		(r >= 0x2E80 && r <= 0x303E) ||
		(r >= 0x3040 && r <= 0xA4CF) ||
		(r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE10 && r <= 0xFE19) ||
		(r >= 0xFE30 && r <= 0xFE6F) ||
		(r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) ||
		(r >= 0x1F300 && r <= 0x1FAFF) ||
		(r >= 0x20000 && r <= 0x2FFFD) ||
		(r >= 0x30000 && r <= 0x3FFFD) {
		return 2
	}
	return 1
}
