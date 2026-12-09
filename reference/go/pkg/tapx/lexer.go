package tapx

import "github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"

type lineKind uint8

const (
	lineComment lineKind = iota
	lineVersionValid
	lineVersionInvalid
	linePlanValid
	linePlanInvalid
	lineTestPoint
	lineOther
)

type parsedLine struct {
	kind      lineKind
	planN     uint64
	ok        bool
	hasNum    bool
	numValid  bool
	num       uint64
	directive DirectiveKind
}

func countLeadingSpaces(s string) int {
	i := 0
	for i < len(s) && s[i] == ' ' {
		i++
	}
	return i
}

func trimLeadingSpacesAndTabs(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return s[i:]
}

func trimTrailingSpacesAndTabs(s string) string {
	hi := len(s)
	for hi > 0 && (s[hi-1] == ' ' || s[hi-1] == '\t') {
		hi--
	}
	return s[:hi]
}

func isBlankLine(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return false
		}
	}
	return true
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

func isBailOut(line string) bool {
	trimmed := trimLeadingSpacesAndTabs(line)
	return hasPrefixStr(trimmed, "Bail out!")
}

func classifyContent(content string) parsedLine {
	if len(content) == 0 || content[0] == '#' {
		return parsedLine{kind: lineComment}
	}

	// Version line: "TAP version <X>"
	if hasPrefixStr(content, "TAP version ") {
		ver := trimTrailingSpacesAndTabs(content[len("TAP version "):])
		if ver == "14" || ver == "13" {
			return parsedLine{kind: lineVersionValid}
		}
		return parsedLine{kind: lineVersionInvalid}
	}

	// Plan line: "1..<N>[ # ...]"
	if hasPrefixStr(content, "1..") {
		rest := content[3:]
		end := 0
		for end < len(rest) && rest[end] != ' ' && rest[end] != '\t' && rest[end] != '#' {
			end++
		}
		numToken := rest[:end]
		n, ok := coreio.ParseUint64(numToken)
		if !ok {
			return parsedLine{kind: linePlanInvalid}
		}
		after := trimLeadingSpacesAndTabs(rest[end:])
		if len(after) > 0 && after[0] != '#' {
			return parsedLine{kind: linePlanInvalid}
		}
		return parsedLine{kind: linePlanValid, planN: n}
	}

	// Test point: "ok" or "not ok" followed by EOL, ' ', or '\t'.
	if hasPrefixStr(content, "ok") && (len(content) == 2 || content[2] == ' ' || content[2] == '\t') {
		return parseTestPoint(true, content[2:])
	}
	if hasPrefixStr(content, "not ok") && (len(content) == 6 || content[6] == ' ' || content[6] == '\t') {
		return parseTestPoint(false, content[6:])
	}

	return parsedLine{kind: lineOther}
}

func parseTestPoint(ok bool, rest string) parsedLine {
	pl := parsedLine{
		kind: lineTestPoint,
		ok:   ok,
	}
	s := trimLeadingSpacesAndTabs(rest)
	if len(s) == 0 {
		return pl
	}

	// Optional test number immediately after "ok"/"not ok".
	if s[0] >= '0' && s[0] <= '9' {
		end := 0
		for end < len(s) && s[end] != ' ' && s[end] != '\t' && s[end] != '#' {
			end++
		}
		tok := s[:end]
		allDigits := true
		for i := 0; i < len(tok); i++ {
			if tok[i] < '0' || tok[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			pl.hasNum = true
			v, pok := coreio.ParseUint64(tok)
			pl.numValid = pok
			pl.num = v
			s = trimLeadingSpacesAndTabs(s[end:])
		}
	}

	// Scan for first unescaped '#' directive marker.
	hashIdx := -1
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '#' {
			hashIdx = i
			break
		}
	}
	if hashIdx >= 0 {
		dirText := trimLeadingSpacesAndTabs(s[hashIdx+1:])
		if len(dirText) >= 4 {
			word := coreio.ToLowerASCII(dirText[:4])
			boundary := len(dirText) == 4 || dirText[4] == ' ' || dirText[4] == '\t' || dirText[4] == ':'
			if boundary {
				if word == "skip" {
					pl.directive = DirectiveSkip
				} else if word == "todo" {
					pl.directive = DirectiveTodo
				}
			}
		}
	}

	return pl
}
