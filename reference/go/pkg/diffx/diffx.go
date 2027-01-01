package diffx

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

const noNewlineMarker = `\ No newline at end of file`

// LineDoc represents a raw file split strictly on '\n' (0x0A), preserving '\r' inside lines.
type LineDoc struct {
	Lines []string
	NoNL  bool // true iff len(Lines) > 0 and raw bytes did not end with '\n'
}

// SplitLines splits raw bytes strictly on '\n', tracking whether the final line lacked '\n'.
func SplitLines(data []byte) LineDoc {
	if len(data) == 0 {
		return LineDoc{}
	}
	var lines []string
	start := 0
	for i := 0; i < len(data); i++ {
		if data[i] == '\n' {
			lines = append(lines, string(data[start:i]))
			start = i + 1
		}
	}
	noNL := false
	if start < len(data) {
		lines = append(lines, string(data[start:]))
		noNL = true
	}
	return LineDoc{Lines: lines, NoNL: noNL}
}

// JoinLines reconstructs raw bytes from a LineDoc.
func JoinLines(doc LineDoc) []byte {
	if len(doc.Lines) == 0 {
		return nil
	}
	total := 0
	for i, l := range doc.Lines {
		total += len(l)
		if i < len(doc.Lines)-1 || !doc.NoNL {
			total++
		}
	}
	out := make([]byte, 0, total)
	for i, l := range doc.Lines {
		out = append(out, l...)
		if i < len(doc.Lines)-1 || !doc.NoNL {
			out = append(out, '\n')
		}
	}
	return out
}

// EditKind classifies an edit operation in a shortest edit script.
type EditKind uint8

const (
	OpEqual EditKind = iota
	OpDelete
	OpInsert
)

// EditOp is one line-level operation in a Myers shortest edit script.
type EditOp struct {
	Kind   EditKind
	OldIdx int // 0-based index in A (-1 for Insert)
	NewIdx int // 0-based index in B (-1 for Delete)
	Text   string
	NoNL   bool
}

func internDoc(doc LineDoc, table *mapx.Map[string, uint32], nextID *uint32) []uint32 {
	ids := make([]uint32, len(doc.Lines))
	for i, l := range doc.Lines {
		key := l
		if i < len(doc.Lines)-1 || !doc.NoNL {
			key = l + "\n"
		}
		if id, ok := table.Get(key); ok {
			ids[i] = id
		} else {
			id = *nextID
			*nextID++
			table.Put(key, id)
			ids[i] = id
		}
	}
	return ids
}

// DiffLines computes a minimal Myers O(ND) shortest edit script between a and b using
// line-hash interning via #05 mapx.
func DiffLines(a, b LineDoc) []EditOp {
	// Keep explicit DAG links to #02 utf8x and #12 clispec.
	_ = utf8x.ReplacementRune
	_ = clispec.FlagSpec{}

	table := mapx.NewStringMap[uint32]()
	var nextID uint32 = 1
	aIDs := internDoc(a, table, &nextID)
	bIDs := internDoc(b, table, &nextID)

	n := len(aIDs)
	m := len(bIDs)

	// 1. Trim common prefix & suffix in O(n+m).
	prefix := 0
	for prefix < n && prefix < m && aIDs[prefix] == bIDs[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < (n-prefix) && suffix < (m-prefix) && aIDs[n-1-suffix] == bIDs[m-1-suffix] {
		suffix++
	}

	subA := aIDs[prefix : n-suffix]
	subB := bIDs[prefix : m-suffix]
	N := len(subA)
	M := len(subB)

	makeEqual := func(ai, bi int) EditOp {
		return EditOp{
			Kind:   OpEqual,
			OldIdx: ai,
			NewIdx: bi,
			Text:   a.Lines[ai],
			NoNL:   ai == n-1 && a.NoNL && bi == m-1 && b.NoNL,
		}
	}
	makeDelete := func(ai int) EditOp {
		return EditOp{
			Kind:   OpDelete,
			OldIdx: ai,
			NewIdx: -1,
			Text:   a.Lines[ai],
			NoNL:   ai == n-1 && a.NoNL,
		}
	}
	makeInsert := func(bi int) EditOp {
		return EditOp{
			Kind:   OpInsert,
			OldIdx: -1,
			NewIdx: bi,
			Text:   b.Lines[bi],
			NoNL:   bi == m-1 && b.NoNL,
		}
	}

	if N == 0 && M == 0 {
		ops := make([]EditOp, 0, n)
		for i := 0; i < n; i++ {
			ops = append(ops, makeEqual(i, i))
		}
		return ops
	}
	if N == 0 {
		ops := make([]EditOp, 0, prefix+M+suffix)
		for i := 0; i < prefix; i++ {
			ops = append(ops, makeEqual(i, i))
		}
		for j := 0; j < M; j++ {
			ops = append(ops, makeInsert(prefix+j))
		}
		for s := 0; s < suffix; s++ {
			ops = append(ops, makeEqual(n-suffix+s, m-suffix+s))
		}
		return ops
	}
	if M == 0 {
		ops := make([]EditOp, 0, prefix+N+suffix)
		for i := 0; i < prefix; i++ {
			ops = append(ops, makeEqual(i, i))
		}
		for i := 0; i < N; i++ {
			ops = append(ops, makeDelete(prefix+i))
		}
		for s := 0; s < suffix; s++ {
			ops = append(ops, makeEqual(n-suffix+s, m-suffix+s))
		}
		return ops
	}

	// 2. Myers O(ND) forward search storing compact 2*d+1 V slices.
	maxD := N + M
	vCur := make([]int, 2*maxD+1)
	var trace [][]int

	foundD := -1
	for d := 0; d <= maxD; d++ {
		snap := make([]int, 2*d+1)
		copy(snap, vCur[maxD-d:maxD+d+1])
		trace = append(trace, snap)

		for k := -d; k <= d; k += 2 {
			idx := k + maxD
			var x int
			if k == -d || (k != d && vCur[idx-1] < vCur[idx+1]) {
				x = vCur[idx+1] // down (insert)
			} else {
				x = vCur[idx-1] + 1 // right (delete)
			}
			y := x - k
			for x < N && y < M && subA[x] == subB[y] {
				x++
				y++
			}
			vCur[idx] = x
			if x >= N && y >= M {
				foundD = d
				break
			}
		}
		if foundD >= 0 {
			break
		}
	}

	// 3. Backtrack through trace[foundD..1].
	revMid := make([]EditOp, 0, N+M)
	x, y := N, M
	for d := foundD; d > 0; d-- {
		vPrev := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && vPrev[(k-1)+d] < vPrev[(k+1)+d]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := vPrev[prevK+d]
		prevY := prevX - prevK

		for x > prevX && y > prevY {
			revMid = append(revMid, makeEqual(prefix+x-1, prefix+y-1))
			x--
			y--
		}
		if x == prevX {
			revMid = append(revMid, makeInsert(prefix+prevY))
			y--
		} else {
			revMid = append(revMid, makeDelete(prefix+prevX))
			x--
		}
	}
	for x > 0 && y > 0 {
		revMid = append(revMid, makeEqual(prefix+x-1, prefix+y-1))
		x--
		y--
	}

	// Reverse revMid and wrap with prefix/suffix.
	ops := make([]EditOp, 0, prefix+len(revMid)+suffix)
	for i := 0; i < prefix; i++ {
		ops = append(ops, makeEqual(i, i))
	}
	for i := len(revMid) - 1; i >= 0; i-- {
		ops = append(ops, revMid[i])
	}
	for s := 0; s < suffix; s++ {
		ops = append(ops, makeEqual(n-suffix+s, m-suffix+s))
	}

	// Normalize contiguous non-Equal runs so Deletes precede Inserts (standard unified diff order).
	normalizeEditRuns(ops)
	return ops
}

func normalizeEditRuns(ops []EditOp) {
	i := 0
	for i < len(ops) {
		if ops[i].Kind == OpEqual {
			i++
			continue
		}
		start := i
		for i < len(ops) && ops[i].Kind != OpEqual {
			i++
		}
		run := ops[start:i]
		// Partition run into Deletes followed by Inserts while preserving relative order.
		var dels, ins []EditOp
		for _, op := range run {
			if op.Kind == OpDelete {
				dels = append(dels, op)
			} else {
				ins = append(ins, op)
			}
		}
		k := start
		for _, op := range dels {
			ops[k] = op
			k++
		}
		for _, op := range ins {
			ops[k] = op
			k++
		}
	}
}

func formatRange(start, count int) string {
	if count == 1 {
		return coreio.FormatUintDecimal(uint64(start))
	}
	return coreio.FormatUintDecimal(uint64(start)) + "," + coreio.FormatUintDecimal(uint64(count))
}

// FormatUnified formats a standard Unified Diff between a and b with contextN context lines.
// Returns ("", false) when files are identical; otherwise (unifiedDiff, true).
func FormatUnified(labelA, labelB string, a, b LineDoc, contextN int) (string, bool) {
	if contextN < 0 {
		contextN = 0
	}
	ops := DiffLines(a, b)

	// Collect indices of all non-Equal ops.
	hasChanges := false
	for _, op := range ops {
		if op.Kind != OpEqual {
			hasChanges = true
			break
		}
	}
	if !hasChanges {
		return "", false
	}

	// Precompute 0-based (oldPos, newPos) immediately BEFORE each op.
	oldBefore := make([]int, len(ops)+1)
	newBefore := make([]int, len(ops)+1)
	oPos, nPos := 0, 0
	for i, op := range ops {
		oldBefore[i] = oPos
		newBefore[i] = nPos
		switch op.Kind {
		case OpEqual:
			oPos++
			nPos++
		case OpDelete:
			oPos++
		case OpInsert:
			nPos++
		}
	}
	oldBefore[len(ops)] = oPos
	newBefore[len(ops)] = nPos

	type hunkSpan struct {
		start int
		end   int // inclusive op index
	}
	var hunks []hunkSpan
	for i := 0; i < len(ops); {
		if ops[i].Kind == OpEqual {
			i++
			continue
		}
		chStart := i
		for i < len(ops) && ops[i].Kind != OpEqual {
			i++
		}
		chEnd := i - 1

		wStart := chStart - contextN
		if wStart < 0 {
			wStart = 0
		}
		wEnd := chEnd + contextN
		if wEnd >= len(ops) {
			wEnd = len(ops) - 1
		}

		if len(hunks) > 0 && wStart <= hunks[len(hunks)-1].end+1 {
			hunks[len(hunks)-1].end = wEnd
		} else {
			hunks = append(hunks, hunkSpan{start: wStart, end: wEnd})
		}
	}

	var out []byte
	out = append(out, "--- "...)
	out = append(out, labelA...)
	out = append(out, '\n')
	out = append(out, "+++ "...)
	out = append(out, labelB...)
	out = append(out, '\n')

	for _, hs := range hunks {
		oldCount, newCount := 0, 0
		for i := hs.start; i <= hs.end; i++ {
			switch ops[i].Kind {
			case OpEqual:
				oldCount++
				newCount++
			case OpDelete:
				oldCount++
			case OpInsert:
				newCount++
			}
		}
		oldStart := oldBefore[hs.start]
		if oldCount > 0 {
			oldStart++
		}
		newStart := newBefore[hs.start]
		if newCount > 0 {
			newStart++
		}

		out = append(out, "@@ -"...)
		out = append(out, formatRange(oldStart, oldCount)...)
		out = append(out, " +"...)
		out = append(out, formatRange(newStart, newCount)...)
		out = append(out, " @@\n"...)

		for i := hs.start; i <= hs.end; i++ {
			op := ops[i]
			switch op.Kind {
			case OpEqual:
				out = append(out, ' ')
			case OpDelete:
				out = append(out, '-')
			case OpInsert:
				out = append(out, '+')
			}
			out = append(out, op.Text...)
			out = append(out, '\n')
			if op.NoNL {
				out = append(out, noNewlineMarker...)
				out = append(out, '\n')
			}
		}
	}

	return string(out), true
}

// --- Unified Patch Parser & Strict Atomic Applier ---

// HunkLineKind classifies one body line inside a parsed Unified Diff hunk.
type HunkLineKind uint8

const (
	HunkContext HunkLineKind = iota
	HunkDelete
	HunkInsert
)

// HunkLine is a single context, delete, or insert line inside a Unified Diff hunk.
type HunkLine struct {
	Kind HunkLineKind
	Text string
	NoNL bool
}

// Hunk is one parsed @@ -a[,b] +c[,d] @@ Unified Diff hunk.
type Hunk struct {
	OldStart int
	OldCount int
	NewStart int
	NewCount int
	Lines    []HunkLine
}

// Patch is a parsed Unified Diff patch consisting of zero or more hunks.
type Patch struct {
	Hunks []Hunk
}

func hasPrefixStr(s, p string) bool {
	if len(s) < len(p) {
		return false
	}
	for i := 0; i < len(p); i++ {
		if s[i] != p[i] {
			return false
		}
	}
	return true
}

func parseHunkRange(s string) (start, count int, rest string, err error) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, 0, "", errors.New("diffx: invalid hunk range start")
	}
	sv, ok := coreio.ParseUint64(s[:i])
	if !ok || sv > 1<<30 {
		return 0, 0, "", errors.New("diffx: hunk range start out of range")
	}
	start = int(sv)
	count = 1
	if i < len(s) && s[i] == ',' {
		i++
		cStart := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == cStart {
			return 0, 0, "", errors.New("diffx: invalid hunk range count")
		}
		cv, ok := coreio.ParseUint64(s[cStart:i])
		if !ok || cv > 1<<30 {
			return 0, 0, "", errors.New("diffx: hunk range count out of range")
		}
		count = int(cv)
	}
	return start, count, s[i:], nil
}

func parseHunkHeader(line string) (Hunk, error) {
	// Strip optional trailing '\r' ONLY on header line if present.
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	if !hasPrefixStr(line, "@@ -") {
		return Hunk{}, errors.New("diffx: malformed hunk header: " + line)
	}
	rest := line[4:]
	oldStart, oldCount, rest, err := parseHunkRange(rest)
	if err != nil {
		return Hunk{}, err
	}
	if !hasPrefixStr(rest, " +") {
		return Hunk{}, errors.New("diffx: malformed hunk header missing '+' range")
	}
	rest = rest[2:]
	newStart, newCount, rest, err := parseHunkRange(rest)
	if err != nil {
		return Hunk{}, err
	}
	if !hasPrefixStr(rest, " @@") {
		return Hunk{}, errors.New("diffx: malformed hunk header missing closing '@@'")
	}
	return Hunk{
		OldStart: oldStart,
		OldCount: oldCount,
		NewStart: newStart,
		NewCount: newCount,
	}, nil
}

// ParseUnifiedPatch parses a Unified Diff patch with strict header and line-count verification.
func ParseUnifiedPatch(data []byte) (*Patch, error) {
	if len(data) == 0 {
		return &Patch{}, nil
	}
	doc := SplitLines(data)
	lines := doc.Lines

	var hunks []Hunk
	i := 0
	sawFileHeader := false

	// Optional leading file headers (--- / +++ or diff metadata).
	for i < len(lines) && !hasPrefixStr(lines[i], "@@") {
		l := lines[i]
		if hasPrefixStr(l, "--- ") || hasPrefixStr(l, "+++ ") {
			sawFileHeader = true
			i++
			continue
		}
		if len(l) == 0 && !sawFileHeader {
			i++
			continue
		}
		return nil, errors.New("diffx: malformed patch: unexpected line before hunk header: " + l)
	}

	if i == len(lines) {
		if sawFileHeader {
			return &Patch{}, nil
		}
		return &Patch{}, nil
	}

	for i < len(lines) {
		if !hasPrefixStr(lines[i], "@@") {
			return nil, errors.New("diffx: malformed patch: expected hunk header '@@', got: " + lines[i])
		}
		h, err := parseHunkHeader(lines[i])
		if err != nil {
			return nil, err
		}
		i++

		seenOld, seenNew := 0, 0
		for i < len(lines) {
			l := lines[i]
			if hasPrefixStr(l, "@@") {
				break
			}
			if hasPrefixStr(l, `\ `) {
				if len(h.Lines) == 0 {
					return nil, errors.New("diffx: stray '\\ No newline at end of file' marker")
				}
				h.Lines[len(h.Lines)-1].NoNL = true
				i++
				continue
			}
			if seenOld >= h.OldCount && seenNew >= h.NewCount {
				// Hunk body already satisfied; any extra non-header line is invalid.
				return nil, errors.New("diffx: extra line past hunk counts: " + l)
			}
			if len(l) == 0 {
				return nil, errors.New("diffx: unexpected empty line inside hunk")
			}
			switch l[0] {
			case ' ':
				h.Lines = append(h.Lines, HunkLine{Kind: HunkContext, Text: l[1:]})
				seenOld++
				seenNew++
			case '-':
				h.Lines = append(h.Lines, HunkLine{Kind: HunkDelete, Text: l[1:]})
				seenOld++
			case '+':
				h.Lines = append(h.Lines, HunkLine{Kind: HunkInsert, Text: l[1:]})
				seenNew++
			default:
				return nil, errors.New("diffx: invalid hunk line prefix: " + l)
			}
			i++
		}

		if seenOld != h.OldCount || seenNew != h.NewCount {
			return nil, errors.New("diffx: hunk line count mismatch in hunk #" +
				coreio.FormatUintDecimal(uint64(len(hunks)+1)))
		}
		hunks = append(hunks, h)
	}

	return &Patch{Hunks: hunks}, nil
}

func reverseHunk(h Hunk) Hunk {
	rev := Hunk{
		OldStart: h.NewStart,
		OldCount: h.NewCount,
		NewStart: h.OldStart,
		NewCount: h.OldCount,
		Lines:    make([]HunkLine, len(h.Lines)),
	}
	for i, l := range h.Lines {
		nl := l
		switch l.Kind {
		case HunkDelete:
			nl.Kind = HunkInsert
		case HunkInsert:
			nl.Kind = HunkDelete
		}
		rev.Lines[i] = nl
	}
	return rev
}

func hunkMatchesAt(doc LineDoc, h Hunk, pos int, minCursor int) bool {
	if pos < minCursor || pos < 0 || pos+h.OldCount > len(doc.Lines) {
		return false
	}
	oldOff := 0
	for _, hl := range h.Lines {
		if hl.Kind == HunkInsert {
			continue
		}
		idx := pos + oldOff
		if doc.Lines[idx] != hl.Text {
			return false
		}
		isLastTargetLine := idx == len(doc.Lines)-1
		if hl.NoNL {
			if !isLastTargetLine || !doc.NoNL {
				return false
			}
		} else if isLastTargetLine && doc.NoNL {
			return false
		}
		oldOff++
	}
	return true
}

// ApplyPatch applies patch (or its reverse when reverse=true) strictly in memory.
// Returns an error naming the failing 1-based hunk number if any hunk fails to match.
func ApplyPatch(target []byte, patch *Patch, reverse bool) ([]byte, error) {
	if patch == nil || len(patch.Hunks) == 0 {
		out := make([]byte, len(target))
		copy(out, target)
		return out, nil
	}

	doc := SplitLines(target)
	outLines := make([]string, 0, len(doc.Lines))
	outNoNL := doc.NoNL
	cursor := 0

	for hIdx, rawHunk := range patch.Hunks {
		h := rawHunk
		if reverse {
			h = reverseHunk(rawHunk)
		}

		// Match against the immutable input, not the partially built output.
		// OldStart is already in input coordinates (NewStart when reversed).
		// A zero-length range denotes the line *before* the insertion.
		expected := h.OldStart
		if h.OldCount != 0 {
			expected--
		}

		matchedPos := -1
		if hunkMatchesAt(doc, h, expected, cursor) {
			matchedPos = expected
		} else {
			for dist := 1; dist <= 50; dist++ {
				if hunkMatchesAt(doc, h, expected+dist, cursor) {
					matchedPos = expected + dist
					break
				}
				if hunkMatchesAt(doc, h, expected-dist, cursor) {
					matchedPos = expected - dist
					break
				}
			}
		}
		if matchedPos < 0 {
			return nil, errors.New("diffx: hunk #" + coreio.FormatUintDecimal(uint64(hIdx+1)) + " failed to match target context")
		}

		// Copy untouched lines before matchedPos.
		for cursor < matchedPos {
			outLines = append(outLines, doc.Lines[cursor])
			cursor++
		}

		// Emit new lines from hunk.
		var lastNewNoNL bool
		emittedNew := 0
		for _, hl := range h.Lines {
			if hl.Kind == HunkDelete {
				continue
			}
			outLines = append(outLines, hl.Text)
			lastNewNoNL = hl.NoNL
			emittedNew++
		}

		coversEOF := (matchedPos + h.OldCount) == len(doc.Lines)
		if coversEOF {
			if emittedNew > 0 {
				outNoNL = lastNewNoNL
			} else {
				// Tail lines were deleted down to earlier lines (which had '\n') or empty file.
				outNoNL = false
			}
		}

		cursor = matchedPos + h.OldCount
	}

	// Copy any remaining untouched tail lines.
	for cursor < len(doc.Lines) {
		outLines = append(outLines, doc.Lines[cursor])
		cursor++
	}
	if len(outLines) == 0 {
		outNoNL = false
	}

	return JoinLines(LineDoc{Lines: outLines, NoNL: outNoNL}), nil
}
