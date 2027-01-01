package tuix

import (
	"bytes"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diffx"
)

// ScreenBuffer holds the previously rendered terminal rows for dirty-line differential updates.
type ScreenBuffer struct {
	Rows []string
	Cols int
	RowsCount int
}

// NewScreenBuffer creates an empty ScreenBuffer.
func NewScreenBuffer() *ScreenBuffer {
	return &ScreenBuffer{}
}

// RenderDiff computes minimal VT100 dirty-line ANSI escape output transforming prev into next
// and positioning the physical cursor at 0-based (cursorRow, cursorCol).
func (sb *ScreenBuffer) RenderDiff(next []string, cols, rows, cursorRow, cursorCol int) []byte {
	var out bytes.Buffer
	fullRedraw := sb.Cols != cols || sb.RowsCount != rows || len(sb.Rows) != len(next)

	out.WriteString("\x1b[?25l")
	if fullRedraw {
		out.WriteString("\x1b[2J")
	}

	for r := 0; r < len(next); r++ {
		if fullRedraw || r >= len(sb.Rows) || sb.Rows[r] != next[r] {
			out.WriteString("\x1b[")
			out.WriteString(coreio.FormatUintDecimal(uint64(r + 1)))
			out.WriteString(";1H\x1b[2K")
			out.WriteString(next[r])
		}
	}

	if cursorRow < 0 {
		cursorRow = 0
	}
	if rows > 0 && cursorRow >= rows {
		cursorRow = rows - 1
	}
	if cursorCol < 0 {
		cursorCol = 0
	}
	if cols > 0 && cursorCol >= cols {
		cursorCol = cols - 1
	}

	out.WriteString("\x1b[")
	out.WriteString(coreio.FormatUintDecimal(uint64(cursorRow + 1)))
	out.WriteByte(';')
	out.WriteString(coreio.FormatUintDecimal(uint64(cursorCol + 1)))
	out.WriteString("H\x1b[?25h")

	cp := make([]string, len(next))
	copy(cp, next)
	sb.Rows = cp
	sb.Cols = cols
	sb.RowsCount = rows
	return out.Bytes()
}

// DiffLinesSummary computes a unified diff summary against original bytes using #35 diffx.
func DiffLinesSummary(labelA, labelB string, origBytes, curBytes []byte) (string, bool) {
	a := diffx.SplitLines(origBytes)
	b := diffx.SplitLines(curBytes)
	return diffx.FormatUnified(labelA, labelB, a, b, 3)
}
