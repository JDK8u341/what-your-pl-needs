package lspx

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// UTF16Pos is a 0-based (Line, Character) LSP position in UTF-16 code units.
type UTF16Pos struct {
	Line      int // 0-based
	Character int // 0-based UTF-16 code units
}

// UTF16Range is an LSP half-open range in UTF-16 coordinates.
type UTF16Range struct {
	Start UTF16Pos
	End   UTF16Pos
}

// computeLineStarts returns the byte offset of the start of each 0-based line.
func computeLineStarts(text string) []int {
	starts := []int{0}
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func lineBounds(text string, starts []int, line int) (startByte, endByte int, ok bool) {
	if line < 0 || line >= len(starts) {
		return 0, 0, false
	}
	startByte = starts[line]
	if line+1 < len(starts) {
		endByte = starts[line+1] - 1
	} else {
		endByte = len(text)
	}
	if endByte > startByte && text[endByte-1] == '\r' {
		endByte--
	}
	return startByte, endByte, true
}

// UTF16ToByteOffset converts a 0-based (line, utf16Col) LSP position to a UTF-8 byte offset.
// Codepoints >= U+10000 (e.g. Emoji) count as 2 UTF-16 code units (surrogate pair).
func UTF16ToByteOffset(text string, pos UTF16Pos) (int, error) {
	if pos.Line < 0 || pos.Character < 0 {
		return 0, errors.New("lspx: negative UTF-16 position")
	}
	starts := computeLineStarts(text)
	lineStart, lineEnd, ok := lineBounds(text, starts, pos.Line)
	if !ok {
		if pos.Line == len(starts) && pos.Character == 0 {
			return len(text), nil
		}
		return 0, errors.New("lspx: line out of bounds")
	}
	curU16 := 0
	i := lineStart
	b := []byte(text)
	for i < lineEnd && curU16 < pos.Character {
		cp, width, valid := utf8x.DecodeNext(b[i:lineEnd])
		if !valid || width <= 0 {
			width = 1
			cp = utf8x.ReplacementRune
		}
		u16w := 1
		if cp >= 0x10000 {
			u16w = 2
		}
		if curU16+u16w > pos.Character {
			return 0, errors.New("lspx: UTF-16 column splits surrogate pair")
		}
		curU16 += u16w
		i += width
	}
	if curU16 != pos.Character {
		return 0, errors.New("lspx: UTF-16 column out of line bounds")
	}
	return i, nil
}

// UTF8ToUTF16Pos converts a UTF-8 byte offset into a 0-based (Line, Character) UTF-16 position.
func UTF8ToUTF16Pos(text string, byteOff int) UTF16Pos {
	if byteOff < 0 {
		byteOff = 0
	}
	if byteOff > len(text) {
		byteOff = len(text)
	}
	starts := computeLineStarts(text)
	lo, hi := 0, len(starts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if starts[mid] <= byteOff {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	line := lo
	lineStart, lineEnd, _ := lineBounds(text, starts, line)
	target := byteOff
	if target > lineEnd {
		target = lineEnd
	}
	u16 := 0
	b := []byte(text)
	i := lineStart
	for i < target {
		cp, width, valid := utf8x.DecodeNext(b[i:target])
		if !valid || width <= 0 {
			width = 1
			cp = utf8x.ReplacementRune
		}
		if cp >= 0x10000 {
			u16 += 2
		} else {
			u16++
		}
		i += width
	}
	return UTF16Pos{Line: line, Character: u16}
}
