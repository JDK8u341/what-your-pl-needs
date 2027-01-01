package suites

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

// CaseCategory classifies a test case into Gate 1 (Correctness) or Gate 2 (Design Pressure).
type CaseCategory string

const (
	CategorySmoke       CaseCategory = "smoke"
	CategoryConformance CaseCategory = "conformance"
	CategoryAdversarial CaseCategory = "adversarial"
	CategoryStress      CaseCategory = "stress"
)

// Gate returns 1 for functional/conformance/adversarial cases and 2 for stress cases.
func (c CaseCategory) Gate() int {
	if c == CategoryStress {
		return 2
	}
	return 1
}

// FixtureFile represents a file created inside an fs-sandbox test directory before execution.
type FixtureFile struct {
	RelPath string
	Content []byte
	Mode    os.FileMode // Defaults to 0644 if 0.
}

// ScalingSpec configures an N vs 10N asymptotic scaling ratio gate.
// The main TestCase runs at size 10N; ScalingSpec provides the companion size N run.
type ScalingSpec struct {
	SmallArgv           []string
	SmallEnv            map[string]string
	SmallUnsetEnv       []string
	SmallStdin          []byte
	SmallStdinGen       func(w io.Writer) error
	SmallStdoutConsumer func(r io.Reader) error
	SmallFixtures       []FixtureFile
	SmallSetupFS        func(dir string) error
	SmallTimeout        time.Duration
	SmallOracle         oracle.Oracle
	SmallCustomRun      func(ctx CustomRunContext) CustomRunResult

	// MaxRatio is rho_max in: (T(10N) - T_boot) / max(T(N) - T_boot, MinBaseDuration) <= rho_max.
	MaxRatio float64
	// MinBaseDuration clamps the denominator against timer jitter (defaults to 10ms).
	MinBaseDuration time.Duration
}

// StressMetrics exposes measured Gate 2 resource metrics to custom stress checks.
type StressMetrics struct {
	PeakRSSBytes    uint64
	WorkingRSSBytes uint64
	MBaseBytes      uint64
	Duration        time.Duration
	SmallDuration   time.Duration
	TBoot           time.Duration
	ScalingRatio    float64
	ExitCode        int
	Stdout          []byte
	Stderr          []byte
}

// StressSpec defines Gate 2 design-pressure thresholds for a stress test case.
type StressSpec struct {
	// MaxWorkingRSSBytes enforces PeakRSS <= M_base + MaxWorkingRSSBytes when > 0.
	MaxWorkingRSSBytes uint64
	// Scaling optionally runs a companion N-sized workload to enforce asymptotic scaling.
	Scaling *ScalingSpec
	// Check optionally runs an extra Gate 2 validation check on collected metrics.
	Check func(m StressMetrics) error
}

// TestCase defines a single black-box evaluation case for a challenge.
type TestCase struct {
	Name        string
	Category    CaseCategory
	Description string

	Argv     []string
	Env      map[string]string
	UnsetEnv []string

	// Input: set either Stdin (static bytes) or StdinGen (streaming generator for large inputs).
	Stdin    []byte
	StdinGen func(w io.Writer) error

	// Output streaming hook: when non-nil, stdout is streamed to StdoutConsumer instead of
	// buffered fully in memory (ideal for 40MB-256MB streaming stress cases).
	StdoutConsumer func(r io.Reader) error

	// Sandbox filesystem setup (fs-sandbox mode).
	Fixtures []FixtureFile
	SetupFS  func(dir string) error
	Sandbox  bool

	Timeout time.Duration
	Oracle  oracle.Oracle

	// CustomRun optionally replaces single-shot RunProcess+Oracle execution with custom
	// protocol, cluster, PTY, or FFI harness logic while preserving sandbox/env/timeout/RSS/repro invariants.
	CustomRun func(ctx CustomRunContext) CustomRunResult

	// MaxWorkingRSSBytes enforces PeakRSS <= M_base + MaxWorkingRSSBytes when > 0,
	// checked uniformly for BOTH Gate 1 (e.g. adversarial zip/length bombs) and Gate 2 cases.
	MaxWorkingRSSBytes uint64

	// Stress holds Gate 2 thresholds (used when Category == CategoryStress).
	Stress *StressSpec
}

// EffectiveMaxWorkingRSSBytes returns the enforced working RSS ceiling in bytes (0 if none),
// combining TestCase.MaxWorkingRSSBytes and Stress.MaxWorkingRSSBytes (taking the tighter positive cap if both are set).
func (tc TestCase) EffectiveMaxWorkingRSSBytes() uint64 {
	a := tc.MaxWorkingRSSBytes
	var b uint64
	if tc.Stress != nil {
		b = tc.Stress.MaxWorkingRSSBytes
	}
	if a > 0 && b > 0 {
		if a < b {
			return a
		}
		return b
	}
	if a > 0 {
		return a
	}
	return b
}

// UsesSandbox reports whether this test case requires an isolated temporary directory.
func (tc TestCase) UsesSandbox() bool {
	return tc.Sandbox || len(tc.Fixtures) > 0 || tc.SetupFS != nil
}

// ChallengeSuite describes a registered challenge and lazily produces its test cases.
type ChallengeSuite struct {
	ID              int      `json:"id"`
	Slug            string   `json:"slug"`
	Title           string   `json:"title"`
	Stage           int      `json:"stage"`
	HostTier        string   `json:"host_tier"`
	HarnessMode     string   `json:"harness_mode"`
	DesignPressures []string `json:"design_pressures"`
	Reuses          []int    `json:"reuses,omitempty"`

	Cases func() []TestCase `json:"-"`
}

// Registry stores registered ChallengeSuites indexed by numeric ID and slug.
type Registry struct {
	mu     sync.RWMutex
	byID   map[int]ChallengeSuite
	bySlug map[string]int
}

// NewRegistry creates an empty Registry.
func NewRegistry() *Registry {
	return &Registry{
		byID:   make(map[int]ChallengeSuite),
		bySlug: make(map[string]int),
	}
}

var defaultRegistry = NewRegistry()

// DefaultRegistry returns the global challenge registry populated by suite packages.
func DefaultRegistry() *Registry {
	return defaultRegistry
}

// Register adds a challenge suite to the global DefaultRegistry.
// Panics on duplicate ID/slug or invalid metadata (intended for init() registration).
func Register(s ChallengeSuite) {
	if err := defaultRegistry.Add(s); err != nil {
		panic(fmt.Sprintf("suites.Register(%02d-%s): %v", s.ID, s.Slug, err))
	}
}

// Add registers a challenge suite into this Registry.
func (r *Registry) Add(s ChallengeSuite) error {
	if s.ID < 1 || s.ID > 100 {
		return fmt.Errorf("challenge ID %d out of range [1, 100]", s.ID)
	}
	if s.Slug == "" {
		return fmt.Errorf("challenge #%02d has empty slug", s.ID)
	}
	if s.Stage < 1 || s.Stage > 10 {
		return fmt.Errorf("challenge #%02d stage %d out of range [1, 10]", s.ID, s.Stage)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.byID[s.ID]; dup {
		return fmt.Errorf("duplicate challenge ID #%02d", s.ID)
	}
	slugKey := strings.ToLower(s.Slug)
	if prevID, dup := r.bySlug[slugKey]; dup {
		return fmt.Errorf("duplicate challenge slug %q (already used by #%02d)", s.Slug, prevID)
	}
	r.byID[s.ID] = s
	r.bySlug[slugKey] = s.ID
	return nil
}

// All returns all registered challenges sorted by ascending ID.
func (r *Registry) All() []ChallengeSuite {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ChallengeSuite, 0, len(r.byID))
	for _, s := range r.byID {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Get retrieves a challenge by numeric ID.
func (r *Registry) Get(id int) (ChallengeSuite, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.byID[id]
	return s, ok
}

// BySlug retrieves a challenge by case-insensitive slug.
func (r *Registry) BySlug(slug string) (ChallengeSuite, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.bySlug[strings.ToLower(slug)]
	if !ok {
		return ChallengeSuite{}, false
	}
	return r.byID[id], true
}

// Select parses a selector string like "1,2,3", "1-10", "01,03-05", or "mininl"
// and returns the matching registered challenges sorted by ID.
// An empty selector returns all registered challenges.
func (r *Registry) Select(selector string) ([]ChallengeSuite, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return r.All(), nil
	}

	selected := make(map[int]ChallengeSuite)
	parts := strings.Split(selector, ",")
	for _, raw := range parts {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		// Try exact slug match first (important for slugs containing '-' like "tap-check").
		if s, ok := r.BySlug(tok); ok {
			selected[s.ID] = s
			continue
		}
		// Try numeric range "a-b".
		if dash := strings.IndexByte(tok, '-'); dash > 0 && dash < len(tok)-1 {
			loStr := strings.TrimPrefix(strings.TrimSpace(tok[:dash]), "#")
			hiStr := strings.TrimPrefix(strings.TrimSpace(tok[dash+1:]), "#")
			lo, errLo := strconv.Atoi(loStr)
			hi, errHi := strconv.Atoi(hiStr)
			if errLo == nil && errHi == nil {
				if lo > hi || lo < 1 || hi > 100 {
					return nil, fmt.Errorf("invalid challenge range %q", tok)
				}
				foundAny := false
				for id := lo; id <= hi; id++ {
					if s, ok := r.Get(id); ok {
						selected[id] = s
						foundAny = true
					}
				}
				if !foundAny {
					return nil, fmt.Errorf("no registered challenges in range %q", tok)
				}
				continue
			}
		}
		// Try single numeric ID (with optional leading '#').
		numStr := strings.TrimPrefix(tok, "#")
		id, err := strconv.Atoi(numStr)
		if err != nil {
			return nil, fmt.Errorf("unknown challenge selector %q", tok)
		}
		s, ok := r.Get(id)
		if !ok {
			return nil, fmt.Errorf("challenge #%02d is not registered", id)
		}
		selected[id] = s
	}

	out := make([]ChallengeSuite, 0, len(selected))
	for _, s := range selected {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// StageName returns the canonical stage title for stage 1..10.
func StageName(stage int) string {
	switch stage {
	case 1:
		return "Bootstrap, UTF-8 Text & Core CLI"
	case 2:
		return "Structured Data, Markup, Diagnostics & Clocks"
	case 3:
		return "Binary Codecs, Bit-Packing, Crypto & Compression"
	case 4:
		return "Automata, Parsing, Diff, Time & Graphs"
	case 5:
		return "OS Automation, Processes, WAL & Local IPC"
	case 6:
		return "Networking & Wire Protocols"
	case 7:
		return "Concurrency, Resilience & Distributed Consensus"
	case 8:
		return "Storage Engines, Search & Data Systems"
	case 9:
		return "Compute, Media, Simulation, TUI & Native ABI"
	case 10:
		return "Language Engineering, Toolchains & Capstone"
	default:
		return fmt.Sprintf("Stage %d", stage)
	}
}

// DPName returns the canonical human-readable name for a DP-01..DP-15 code.
func DPName(code string) string {
	switch code {
	case "DP-01":
		return "Hidden O(n^2) & Complexity Traps"
	case "DP-02":
		return "UTF-8 Text vs Raw Binary Boundaries"
	case "DP-03":
		return "Deep Recursion & Call-Stack Exhaustion"
	case "DP-04":
		return "Error Propagation & Diagnostic Ergonomics"
	case "DP-05":
		return "Fixed-Width Bitwise, Endianness & Overflow"
	case "DP-06":
		return "Streaming I/O & Constant Memory Ceiling"
	case "DP-07":
		return "Resource Lifecycle, FD Leaks & Cleanup"
	case "DP-08":
		return "Partial Reads, Short Writes & Arbitrary Framing"
	case "DP-09":
		return "High Concurrency, Cancellation & Backpressure"
	case "DP-10":
		return "Deterministic Fault Injection & Partitions"
	case "DP-11":
		return "Crash Safety, Atomic Persistence & Recovery"
	case "DP-12":
		return "Memory Layout, Allocation Churn & Tail Latency"
	case "DP-13":
		return "Graph Structures, Cycles & Incremental Recompute"
	case "DP-14":
		return "Numeric Throughput, Float Determinism & Precision"
	case "DP-15":
		return "Multi-Module Scale, Namespaces & Native ABI"
	default:
		return code
	}
}
