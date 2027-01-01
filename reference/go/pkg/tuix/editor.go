package tuix

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regexx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/unicodex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// Mode represents the active modal editor state.
type Mode uint8

const (
	ModeNormal Mode = iota
	ModeInsert
	ModeCommand
	ModeSearch
)

func (m Mode) String() string {
	switch m {
	case ModeNormal:
		return "NORMAL"
	case ModeInsert:
		return "INSERT"
	case ModeCommand:
		return "COMMAND"
	case ModeSearch:
		return "SEARCH"
	default:
		return "NORMAL"
	}
}

// Options configures the modal editor.
type Options struct {
	FilePath string
	ReadOnly bool
	TabWidth int
}

// Editor implements the modal text editor state machine backed by PieceTable, Terminal, and ScreenBuffer.
type Editor struct {
	pt       *PieceTable
	term     *Terminal
	screen   *ScreenBuffer
	filePath string
	readOnly bool
	tabWidth int

	mode       Mode
	curLine    int
	curColByte int
	scrollY    int
	scrollX    int
	dirty      bool
	statusMsg  string

	cmdBuf    string
	searchBuf string
	lastRegex *regexx.Regex

	pendingG bool
	pendingD bool

	undoStack []UndoOp
	redoStack []UndoOp

	quit     bool
	exitCode int
}

// NewEditor creates an Editor over initial bytes and a Terminal.
func NewEditor(initial []byte, term *Terminal, opts Options) *Editor {
	tw := opts.TabWidth
	if tw < 1 {
		tw = 4
	}
	return &Editor{
		pt:       NewPieceTable(initial),
		term:     term,
		screen:   NewScreenBuffer(),
		filePath: opts.FilePath,
		readOnly: opts.ReadOnly,
		tabWidth: tw,
		mode:     ModeNormal,
	}
}

// Run runs the interactive editor event loop until quit or fatal I/O error.
// Always leaves alternate screen and restores cursor visibility before returning.
func (e *Editor) Run() int {
	_, _ = e.term.Write([]byte("\x1b[?1049h\x1b[?25h"))
	defer func() {
		_, _ = e.term.Write([]byte("\x1b[?1049l\x1b[?25h"))
	}()

	e.render()

	for !e.quit {
		ev, err := e.term.ReadEvent(250 * time.Millisecond)
		if ev.Kind == EventNone {
			continue
		}
		if ev.Kind == EventEOF {
			if err != nil && !e.dirty {
				break
			}
			break
		}
		changed := false
		if ev.Kind == EventResize {
			changed = true
		} else if ev.Kind == EventKey {
			e.handleKey(ev)
			changed = true
		}
		// Drain any immediately queued events before re-rendering for snappy batch pasting.
		for !e.quit {
			ev2, _ := e.term.ReadEvent(0)
			if ev2.Kind == EventNone || ev2.Kind == EventEOF {
				break
			}
			if ev2.Kind == EventResize {
				changed = true
			} else if ev2.Kind == EventKey {
				e.handleKey(ev2)
				changed = true
			}
		}
		if changed && !e.quit {
			e.render()
		}
	}
	return e.exitCode
}

func (e *Editor) handleKey(ev Event) {
	switch e.mode {
	case ModeNormal:
		e.handleNormalKey(ev)
	case ModeInsert:
		e.handleInsertKey(ev)
	case ModeCommand:
		e.handleCommandKey(ev)
	case ModeSearch:
		e.handleSearchKey(ev)
	}
}

func (e *Editor) clampCursor() {
	nLines := e.pt.LineCount()
	if nLines < 1 {
		nLines = 1
	}
	if e.curLine < 0 {
		e.curLine = 0
	}
	if e.curLine >= nLines {
		e.curLine = nLines - 1
	}
	line := e.pt.LineBytes(e.curLine)
	if e.curColByte < 0 {
		e.curColByte = 0
	}
	if e.curColByte > len(line) {
		e.curColByte = len(line)
	}
	e.curColByte = snapToGraphemeStart(line, e.curColByte)
}

func snapToGraphemeStart(line []byte, byteOff int) int {
	if byteOff <= 0 {
		return 0
	}
	if byteOff >= len(line) {
		return len(line)
	}
	pos := 0
	b := line
	for len(b) > 0 {
		c, rest := unicodex.NextGrapheme(b)
		nextPos := pos + len(c)
		if byteOff < nextPos {
			return pos
		}
		pos = nextPos
		b = rest
	}
	return len(line)
}

func prevGraphemeStart(line []byte, byteOff int) int {
	if byteOff <= 0 {
		return 0
	}
	if byteOff > len(line) {
		byteOff = len(line)
	}
	pos := 0
	prev := 0
	b := line[:byteOff]
	for len(b) > 0 {
		c, rest := unicodex.NextGrapheme(b)
		prev = pos
		pos += len(c)
		b = rest
	}
	return prev
}

func nextGraphemeEnd(line []byte, byteOff int) int {
	if byteOff < 0 {
		byteOff = 0
	}
	if byteOff >= len(line) {
		return len(line)
	}
	b := line[byteOff:]
	c, _ := unicodex.NextGrapheme(b)
	if len(c) == 0 {
		return len(line)
	}
	return byteOff + len(c)
}

func visualColAtByte(line []byte, byteOff int, tabW int) int {
	if byteOff > len(line) {
		byteOff = len(line)
	}
	if byteOff <= 0 {
		return 0
	}
	col := 0
	b := line[:byteOff]
	for len(b) > 0 {
		c, rest := unicodex.NextGrapheme(b)
		if len(c) == 1 && c[0] == '\t' {
			step := tabW - (col % tabW)
			col += step
		} else {
			col += unicodex.GraphemeWidth(c)
		}
		b = rest
	}
	return col
}

func byteAtVisualCol(line []byte, targetCol int, tabW int) int {
	if targetCol <= 0 {
		return 0
	}
	col := 0
	pos := 0
	b := line
	for len(b) > 0 {
		c, rest := unicodex.NextGrapheme(b)
		var w int
		if len(c) == 1 && c[0] == '\t' {
			w = tabW - (col % tabW)
		} else {
			w = unicodex.GraphemeWidth(c)
		}
		if col+w > targetCol {
			return pos
		}
		col += w
		pos += len(c)
		b = rest
	}
	return len(line)
}

func (e *Editor) moveVertical(delta int) {
	curLineBytes := e.pt.LineBytes(e.curLine)
	vis := visualColAtByte(curLineBytes, e.curColByte, e.tabWidth)
	targetLine := e.curLine + delta
	if targetLine < 0 {
		targetLine = 0
	}
	nLines := e.pt.LineCount()
	if targetLine >= nLines {
		targetLine = nLines - 1
	}
	e.curLine = targetLine
	nextBytes := e.pt.LineBytes(e.curLine)
	e.curColByte = byteAtVisualCol(nextBytes, vis, e.tabWidth)
}

func (e *Editor) recordEdit(op UndoOp) {
	if len(op.Data) == 0 {
		return
	}
	e.undoStack = append(e.undoStack, op)
	e.redoStack = e.redoStack[:0]
	e.dirty = true
}

func (e *Editor) setCursorFromBytePos(bytePos int) {
	if bytePos < 0 {
		bytePos = 0
	}
	if bytePos > e.pt.TotalBytes() {
		bytePos = e.pt.TotalBytes()
	}
	// Binary search line index using LineStartByte!
	lo, hi := 0, e.pt.LineCount()-1
	best := 0
	for lo <= hi {
		mid := lo + (hi-lo)/2
		st := e.pt.LineStartByte(mid)
		if st <= bytePos {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	e.curLine = best
	lineStart := e.pt.LineStartByte(best)
	e.curColByte = bytePos - lineStart
	e.clampCursor()
}

func (e *Editor) handleNormalKey(ev Event) {
	if ev.Key != KeyRune || ev.Rune != 'g' {
		e.pendingG = false
	}
	if ev.Key != KeyRune || ev.Rune != 'd' {
		e.pendingD = false
	}

	switch ev.Key {
	case KeyLeft:
		line := e.pt.LineBytes(e.curLine)
		e.curColByte = prevGraphemeStart(line, e.curColByte)
	case KeyRight:
		line := e.pt.LineBytes(e.curLine)
		if e.curColByte < len(line) {
			e.curColByte = nextGraphemeEnd(line, e.curColByte)
		}
	case KeyUp:
		e.moveVertical(-1)
	case KeyDown:
		e.moveVertical(1)
	case KeyHome:
		e.curColByte = 0
	case KeyEnd:
		line := e.pt.LineBytes(e.curLine)
		e.curColByte = len(line)
	case KeyCtrlR:
		if len(e.redoStack) > 0 {
			op := e.redoStack[len(e.redoStack)-1]
			e.redoStack = e.redoStack[:len(e.redoStack)-1]
			e.pt.ApplyOp(op, false)
			e.undoStack = append(e.undoStack, op)
			e.dirty = true
			if op.IsInsert {
				e.setCursorFromBytePos(op.BytePos + len(op.Data))
			} else {
				e.setCursorFromBytePos(op.BytePos)
			}
			e.statusMsg = "Redo"
		}
	case KeyRune:
		switch ev.Rune {
		case 'h':
			line := e.pt.LineBytes(e.curLine)
			e.curColByte = prevGraphemeStart(line, e.curColByte)
		case 'l':
			line := e.pt.LineBytes(e.curLine)
			if e.curColByte < len(line) {
				e.curColByte = nextGraphemeEnd(line, e.curColByte)
			}
		case 'k':
			e.moveVertical(-1)
		case 'j':
			e.moveVertical(1)
		case '0':
			e.curColByte = 0
		case '$':
			line := e.pt.LineBytes(e.curLine)
			e.curColByte = len(line)
		case 'g':
			if e.pendingG {
				e.pendingG = false
				e.curLine = 0
				e.curColByte = 0
			} else {
				e.pendingG = true
			}
		case 'G':
			e.curLine = e.pt.LineCount() - 1
			e.curColByte = 0
		case 'i':
			if e.readOnly {
				e.statusMsg = "Buffer is read-only"
				return
			}
			e.mode = ModeInsert
			e.statusMsg = ""
		case 'a':
			if e.readOnly {
				e.statusMsg = "Buffer is read-only"
				return
			}
			line := e.pt.LineBytes(e.curLine)
			if e.curColByte < len(line) {
				e.curColByte = nextGraphemeEnd(line, e.curColByte)
			}
			e.mode = ModeInsert
			e.statusMsg = ""
		case 'o':
			if e.readOnly {
				e.statusMsg = "Buffer is read-only"
				return
			}
			_, end := e.pt.LineBounds(e.curLine)
			op := e.pt.Insert(end, []byte{'\n'})
			e.recordEdit(op)
			e.curLine++
			e.curColByte = 0
			e.mode = ModeInsert
			e.statusMsg = ""
		case 'x':
			if e.readOnly {
				e.statusMsg = "Buffer is read-only"
				return
			}
			line := e.pt.LineBytes(e.curLine)
			if e.curColByte < len(line) {
				endOff := nextGraphemeEnd(line, e.curColByte)
				absPos := e.pt.LineStartByte(e.curLine) + e.curColByte
				op := e.pt.Delete(absPos, endOff-e.curColByte)
				e.recordEdit(op)
				e.clampCursor()
			}
		case 'd':
			if e.readOnly {
				e.statusMsg = "Buffer is read-only"
				return
			}
			if e.pendingD {
				e.pendingD = false
				e.deleteCurrentLine()
			} else {
				e.pendingD = true
			}
		case 'u':
			if len(e.undoStack) > 0 {
				op := e.undoStack[len(e.undoStack)-1]
				e.undoStack = e.undoStack[:len(e.undoStack)-1]
				e.pt.ApplyOp(op, true)
				e.redoStack = append(e.redoStack, op)
				e.dirty = len(e.undoStack) > 0
				if op.IsInsert {
					e.setCursorFromBytePos(op.BytePos)
				} else {
					e.setCursorFromBytePos(op.BytePos + len(op.Data))
				}
				e.statusMsg = "Undo"
			}
		case ':':
			e.mode = ModeCommand
			e.cmdBuf = ""
			e.statusMsg = ""
		case '/':
			e.mode = ModeSearch
			e.searchBuf = ""
			e.statusMsg = ""
		case 'n':
			e.findNext()
		}
	}
}

func (e *Editor) deleteCurrentLine() {
	nLines := e.pt.LineCount()
	start, end := e.pt.LineBounds(e.curLine)
	delLen := end - start
	delStart := start
	if e.curLine+1 < nLines {
		// Delete through trailing '\n'
		delLen = (end + 1) - start
	} else if e.curLine > 0 {
		// Last line: delete preceding '\n' + line content
		delStart = start - 1
		delLen = end - delStart
	}
	if delLen <= 0 {
		return
	}
	op := e.pt.Delete(delStart, delLen)
	e.recordEdit(op)
	e.clampCursor()
}

func (e *Editor) handleInsertKey(ev Event) {
	switch ev.Key {
	case KeyEsc:
		e.mode = ModeNormal
		e.clampCursor()
	case KeyLeft:
		line := e.pt.LineBytes(e.curLine)
		e.curColByte = prevGraphemeStart(line, e.curColByte)
	case KeyRight:
		line := e.pt.LineBytes(e.curLine)
		if e.curColByte < len(line) {
			e.curColByte = nextGraphemeEnd(line, e.curColByte)
		}
	case KeyUp:
		e.moveVertical(-1)
	case KeyDown:
		e.moveVertical(1)
	case KeyHome:
		e.curColByte = 0
	case KeyEnd:
		line := e.pt.LineBytes(e.curLine)
		e.curColByte = len(line)
	case KeyEnter:
		absPos := e.pt.LineStartByte(e.curLine) + e.curColByte
		op := e.pt.Insert(absPos, []byte{'\n'})
		e.recordEdit(op)
		e.curLine++
		e.curColByte = 0
	case KeyBackspace:
		if e.curColByte > 0 {
			line := e.pt.LineBytes(e.curLine)
			prev := prevGraphemeStart(line, e.curColByte)
			absPos := e.pt.LineStartByte(e.curLine) + prev
			op := e.pt.Delete(absPos, e.curColByte-prev)
			e.recordEdit(op)
			e.curColByte = prev
		} else if e.curLine > 0 {
			prevLineLen := len(e.pt.LineBytes(e.curLine - 1))
			lineStart := e.pt.LineStartByte(e.curLine)
			if lineStart > 0 {
				op := e.pt.Delete(lineStart-1, 1)
				e.recordEdit(op)
				e.curLine--
				e.curColByte = prevLineLen
			}
		}
	case KeyDelete:
		line := e.pt.LineBytes(e.curLine)
		if e.curColByte < len(line) {
			endOff := nextGraphemeEnd(line, e.curColByte)
			absPos := e.pt.LineStartByte(e.curLine) + e.curColByte
			op := e.pt.Delete(absPos, endOff-e.curColByte)
			e.recordEdit(op)
		} else if e.curLine+1 < e.pt.LineCount() {
			_, end := e.pt.LineBounds(e.curLine)
			op := e.pt.Delete(end, 1)
			e.recordEdit(op)
		}
	case KeyTab:
		absPos := e.pt.LineStartByte(e.curLine) + e.curColByte
		op := e.pt.Insert(absPos, []byte{'\t'})
		e.recordEdit(op)
		e.curColByte++
	case KeyRune:
		var buf [4]byte
		n := utf8x.EncodeRune(uint32(ev.Rune), buf[:])
		if n > 0 {
			absPos := e.pt.LineStartByte(e.curLine) + e.curColByte
			op := e.pt.Insert(absPos, buf[:n])
			e.recordEdit(op)
			e.curColByte += n
		}
	}
}

func (e *Editor) handleCommandKey(ev Event) {
	switch ev.Key {
	case KeyEsc:
		e.mode = ModeNormal
		e.cmdBuf = ""
	case KeyBackspace:
		if len(e.cmdBuf) > 0 {
			b := []byte(e.cmdBuf)
			prev := prevGraphemeStart(b, len(b))
			e.cmdBuf = string(b[:prev])
		} else {
			e.mode = ModeNormal
		}
	case KeyEnter:
		cmd := strings.TrimSpace(e.cmdBuf)
		e.cmdBuf = ""
		e.mode = ModeNormal
		e.execCommand(cmd)
	case KeyRune:
		var buf [4]byte
		n := utf8x.EncodeRune(uint32(ev.Rune), buf[:])
		e.cmdBuf += string(buf[:n])
	}
}

func (e *Editor) execCommand(cmd string) {
	switch cmd {
	case "":
		return
	case "w":
		if err := e.saveFile(); err != nil {
			e.statusMsg = "Write error: " + err.Error()
		}
	case "q":
		if e.dirty {
			e.statusMsg = "No write since last change (add ! to override)"
			return
		}
		e.quit = true
		e.exitCode = 0
	case "q!":
		e.quit = true
		e.exitCode = 0
	case "wq":
		if err := e.saveFile(); err != nil {
			e.statusMsg = "Write error: " + err.Error()
			return
		}
		e.quit = true
		e.exitCode = 0
	default:
		if ln, err := strconv.Atoi(cmd); err == nil && ln >= 1 {
			if ln > e.pt.LineCount() {
				ln = e.pt.LineCount()
			}
			e.curLine = ln - 1
			e.curColByte = 0
			e.clampCursor()
			return
		}
		e.statusMsg = "Unknown command: " + cmd
	}
}

func (e *Editor) saveFile() error {
	if e.readOnly {
		return fmt.Errorf("read-only mode")
	}
	if e.filePath == "" {
		return fmt.Errorf("no file name")
	}
	dir := filepath.Dir(e.filePath)
	if dir == "" {
		dir = "."
	}
	tmp, err := os.CreateTemp(dir, ".wypn-ed-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := e.pt.WriteTo(tmp)
	if err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, e.filePath); err != nil {
		return err
	}
	cleanupTmp = false
	e.dirty = false
	e.statusMsg = fmt.Sprintf("written %dB", written)
	return nil
}

func (e *Editor) handleSearchKey(ev Event) {
	switch ev.Key {
	case KeyEsc:
		e.mode = ModeNormal
		e.searchBuf = ""
	case KeyBackspace:
		if len(e.searchBuf) > 0 {
			b := []byte(e.searchBuf)
			prev := prevGraphemeStart(b, len(b))
			e.searchBuf = string(b[:prev])
		} else {
			e.mode = ModeNormal
		}
	case KeyEnter:
		pat := e.searchBuf
		e.searchBuf = ""
		e.mode = ModeNormal
		if pat == "" {
			return
		}
		re, err := regexx.Compile(pat, false)
		if err != nil {
			e.statusMsg = "Invalid regex: " + err.Error()
			return
		}
		e.lastRegex = re
		e.findNext()
	case KeyRune:
		var buf [4]byte
		n := utf8x.EncodeRune(uint32(ev.Rune), buf[:])
		e.searchBuf += string(buf[:n])
	}
}

func (e *Editor) findNext() {
	if e.lastRegex == nil {
		e.statusMsg = "No previous search"
		return
	}
	line := e.pt.LineBytes(e.curLine)
	startCol := nextGraphemeEnd(line, e.curColByte)
	found, ln, col, _ := e.pt.Search(e.lastRegex, e.curLine, startCol)
	if !found {
		e.statusMsg = "Pattern not found"
		return
	}
	e.curLine = ln
	e.curColByte = snapToGraphemeStart(e.pt.LineBytes(ln), col)
	e.statusMsg = "Match at Ln " + coreio.FormatUintDecimal(uint64(ln+1))
}

func (e *Editor) render() {
	cols, rows := e.term.Size()
	if cols < 10 {
		cols = 10
	}
	if rows < 3 {
		rows = 3
	}
	textRows := rows - 2

	nLines := e.pt.LineCount()
	digits := len(coreio.FormatUintDecimal(uint64(nLines)))
	if digits < 2 {
		digits = 2
	}
	gutterW := digits + 1
	if gutterW >= cols-2 {
		gutterW = 2
	}
	textCols := cols - gutterW

	// Adjust vertical scroll.
	if e.curLine < e.scrollY {
		e.scrollY = e.curLine
	}
	if e.curLine >= e.scrollY+textRows {
		e.scrollY = e.curLine - textRows + 1
	}
	if e.scrollY < 0 {
		e.scrollY = 0
	}

	curLineBytes := e.pt.LineBytes(e.curLine)
	curVisCol := visualColAtByte(curLineBytes, e.curColByte, e.tabWidth)

	// Adjust horizontal scroll.
	if curVisCol < e.scrollX {
		e.scrollX = curVisCol
	}
	if curVisCol >= e.scrollX+textCols {
		e.scrollX = curVisCol - textCols + 1
	}
	if e.scrollX < 0 {
		e.scrollX = 0
	}

	desired := make([]string, rows)
	for r := 0; r < textRows; r++ {
		lineIdx := e.scrollY + r
		if lineIdx >= nLines {
			desired[r] = "~"
			continue
		}
		numStr := coreio.FormatUintDecimal(uint64(lineIdx + 1))
		pad := (gutterW - 1) - len(numStr)
		var rowBuf bytes.Buffer
		for p := 0; p < pad; p++ {
			rowBuf.WriteByte(' ')
		}
		rowBuf.WriteString(numStr)
		rowBuf.WriteByte(' ')
		lineBytes := e.pt.LineBytes(lineIdx)
		writeHorizontalWindow(&rowBuf, lineBytes, e.scrollX, textCols, e.tabWidth)
		desired[r] = rowBuf.String()
	}

	// Status bar row (rows - 2)
	name := e.filePath
	if name == "" {
		name = "[No Name]"
	} else {
		name = filepath.Base(name)
	}
	dirtyFlag := ""
	if e.dirty {
		dirtyFlag = " [+]"
	}
	roFlag := ""
	if e.readOnly {
		roFlag = " [RO]"
	}
	status := fmt.Sprintf("%s %s%s%s Ln %d,Col %d",
		e.mode.String(), name, dirtyFlag, roFlag, e.curLine+1, curVisCol+1)
	desired[rows-2] = unicodex.Truncate(status, cols, "")

	// Command / message row (rows - 1)
	var cmdLine string
	switch e.mode {
	case ModeCommand:
		cmdLine = ":" + e.cmdBuf
	case ModeSearch:
		cmdLine = "/" + e.searchBuf
	default:
		cmdLine = e.statusMsg
	}
	desired[rows-1] = unicodex.Truncate(cmdLine, cols, "")

	var cursorRow, cursorCol int
	switch e.mode {
	case ModeCommand:
		cursorRow = rows - 1
		cursorCol = 1 + unicodex.StringWidth(e.cmdBuf)
		if cursorCol >= cols {
			cursorCol = cols - 1
		}
	case ModeSearch:
		cursorRow = rows - 1
		cursorCol = 1 + unicodex.StringWidth(e.searchBuf)
		if cursorCol >= cols {
			cursorCol = cols - 1
		}
	default:
		cursorRow = e.curLine - e.scrollY
		cursorCol = gutterW + (curVisCol - e.scrollX)
		if cursorCol < gutterW {
			cursorCol = gutterW
		}
		if cursorCol >= cols {
			cursorCol = cols - 1
		}
	}

	ansi := e.screen.RenderDiff(desired, cols, rows, cursorRow, cursorCol)
	_, _ = e.term.Write(ansi)
}

func writeHorizontalWindow(out *bytes.Buffer, line []byte, scrollX, maxCols, tabW int) {
	if maxCols <= 0 || len(line) == 0 {
		return
	}
	vcol := 0
	used := 0
	b := line
	for len(b) > 0 && used < maxCols {
		c, rest := unicodex.NextGrapheme(b)
		b = rest
		var w int
		isTab := len(c) == 1 && c[0] == '\t'
		if isTab {
			w = tabW - (vcol % tabW)
		} else {
			w = unicodex.GraphemeWidth(c)
		}
		endCol := vcol + w
		if endCol <= scrollX {
			vcol = endCol
			continue
		}
		if vcol < scrollX {
			// Partially scrolled wide char or tab: fill visible remainder with spaces.
			rem := endCol - scrollX
			if rem > maxCols-used {
				rem = maxCols - used
			}
			for i := 0; i < rem; i++ {
				out.WriteByte(' ')
			}
			used += rem
			vcol = endCol
			continue
		}
		if used+w > maxCols {
			break
		}
		if isTab {
			for i := 0; i < w; i++ {
				out.WriteByte(' ')
			}
		} else {
			out.Write(c)
		}
		used += w
		vcol = endCol
	}
}
