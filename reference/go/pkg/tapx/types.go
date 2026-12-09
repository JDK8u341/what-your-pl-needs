package tapx

// DirectiveKind identifies an optional TAP v14 test-point directive.
type DirectiveKind uint8

const (
	DirectiveNone DirectiveKind = iota
	DirectiveSkip
	DirectiveTodo
)

// Summary aggregates the parsed verdict across one or more TAP v14 streams.
type Summary struct {
	Files     uint64
	Total     uint64
	Passed    uint64
	Failed    uint64
	Skipped   uint64
	TodoFail  uint64
	TodoPass  uint64
	Subtests  uint64
	PlanOK    bool
	BailedOut bool
}

// NewSummary creates an initialized Summary with PlanOK = true.
func NewSummary() Summary {
	return Summary{PlanOK: true}
}

// PassedSuite reports whether the aggregated TAP verdict is PASS.
func (s Summary) PassedSuite() bool {
	return s.Files >= 1 && s.Failed == 0 && s.PlanOK && !s.BailedOut
}

// Status returns "PASS" or "FAIL".
func (s Summary) Status() string {
	if s.PassedSuite() {
		return "PASS"
	}
	return "FAIL"
}
