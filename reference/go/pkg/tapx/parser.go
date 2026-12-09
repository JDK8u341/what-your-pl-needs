package tapx

import (
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

type scopeFrame struct {
	depth        int
	hasPlan      bool
	planned      uint64
	planAtEnd    bool
	seenPoints   uint64
	inYAML       bool
	valid        bool
	seenNonEmpty bool
}

func finalizeFrame(f scopeFrame) bool {
	return f.valid && !f.inYAML && f.hasPlan && f.planned == f.seenPoints
}

// Parser streams TAP v14 documents into an aggregated Summary without building an in-memory DOM.
type Parser struct {
	Summary Summary
}

// NewParser returns a fresh TAP v14 Parser.
func NewParser() *Parser {
	return &Parser{
		Summary: NewSummary(),
	}
}

// ParseStream parses a single independent TAP v14 stream from br and folds it into p.Summary.
func (p *Parser) ParseStream(br *coreio.BufReader) error {
	p.Summary.Files++
	stack := []scopeFrame{{depth: 0, valid: true}}
	var lineBuf []byte

	// Keep explicit DAG link to #02 utf8x and #05 mapx.
	_ = utf8x.ValidScalar('T')
	_ = mapx.HashString64("tap")

	for {
		rawLine, err := br.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		lineBuf = rawLine
		line := string(coreio.StripEOL(rawLine))
		if isBlankLine(line) {
			continue
		}

		// Bail out! at any indentation halts parsing of this stream immediately.
		if isBailOut(line) {
			p.Summary.BailedOut = true
			return nil
		}

		// Handle active YAML diagnostic block on top scope frame.
		top := &stack[len(stack)-1]
		if top.inYAML {
			yamlIndent := top.depth*4 + 2
			indent := countLeadingSpaces(line)
			if indent == yamlIndent && trimTrailingSpacesAndTabs(line[indent:]) == "..." {
				top.inYAML = false
				continue
			}
			if indent >= yamlIndent {
				continue
			}
			// Dedented before closing '...': protocol error, fall through to re-process line.
			top.valid = false
			top.inYAML = false
		}

		indent := countLeadingSpaces(line)

		// Check YAML diagnostic block opener (4*d + 2 spaces + "---").
		if indent == top.depth*4+2 && trimTrailingSpacesAndTabs(line[indent:]) == "---" {
			if top.seenPoints == 0 {
				top.valid = false
			}
			top.inYAML = true
			continue
		}

		// Indentation outside YAML blocks must be a multiple of 4 spaces.
		if indent%4 != 0 {
			top.valid = false
			continue
		}

		targetDepth := indent / 4

		// Dedent: close & validate completed nested subtest frames.
		for top.depth > targetDepth && len(stack) > 1 {
			finished := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !finalizeFrame(finished) {
				p.Summary.PlanOK = false
			}
			top = &stack[len(stack)-1]
		}

		// Indent: open a new child subtest frame.
		if targetDepth == top.depth+1 {
			p.Summary.Subtests++
			stack = append(stack, scopeFrame{depth: targetDepth, valid: true})
			top = &stack[len(stack)-1]
		} else if targetDepth > top.depth+1 {
			// Skipped indentation level.
			top.valid = false
			continue
		}

		content := line[top.depth*4:]
		p.applyContent(content, top)
	}

	// EOF: unwind and validate all open frames.
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !finalizeFrame(f) {
			p.Summary.PlanOK = false
		}
	}
	return nil
}

func (p *Parser) applyContent(content string, frame *scopeFrame) {
	pl := classifyContent(content)
	isFirst := !frame.seenNonEmpty
	frame.seenNonEmpty = true

	switch pl.kind {
	case lineComment:
		// Comments do not affect counts or plans.
		return

	case lineVersionValid:
		if frame.depth != 0 || !isFirst {
			frame.valid = false
		}
		return

	case lineVersionInvalid:
		frame.valid = false
		return

	case linePlanInvalid:
		frame.valid = false
		return

	case linePlanValid:
		if frame.hasPlan {
			frame.valid = false
			return
		}
		frame.hasPlan = true
		frame.planned = pl.planN
		if frame.seenPoints > 0 {
			frame.planAtEnd = true
		}
		return

	case lineTestPoint:
		if frame.planAtEnd {
			frame.valid = false
		}
		frame.seenPoints++
		if pl.hasNum {
			if !pl.numValid || pl.num != frame.seenPoints {
				frame.valid = false
			}
		}
		// No double-counting rule: only top-level (depth 0) test points aggregate into totals.
		if frame.depth == 0 {
			p.Summary.Total++
			switch pl.directive {
			case DirectiveSkip:
				p.Summary.Skipped++
			case DirectiveTodo:
				if pl.ok {
					p.Summary.TodoPass++
				} else {
					p.Summary.TodoFail++
				}
			default:
				if pl.ok {
					p.Summary.Passed++
				} else {
					p.Summary.Failed++
				}
			}
		}
		return

	default:
		// Non-TAP prose lines at top level are ignored in TAP v14 unless violating structure.
		return
	}
}
