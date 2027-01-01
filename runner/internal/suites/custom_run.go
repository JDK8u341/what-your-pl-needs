package suites

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"
)

// SubprocessOutcome captures the result of a single process execution or ManagedProc.Wait.
type SubprocessOutcome struct {
	ExitCode     int
	Stdout       []byte
	Stderr       []byte
	Duration     time.Duration
	PeakRSSBytes uint64
	TimedOut     bool
	StartErr     error
}

// ManagedProcSpec describes a long-lived child process managed by a CustomRun test.
type ManagedProcSpec struct {
	Argv           []string
	CommandBaseDir string
	WorkDir        string
	Env            map[string]string
	UnsetEnv       []string
	Timeout        time.Duration
}

// ManagedProc represents a running child process with streaming I/O, readiness detection,
// graceful shutdown, tree termination, and accurate Peak RSS collection.
type ManagedProc interface {
	WaitReadyLine(prefix string, timeout time.Duration) (line string, err error)
	Stdin() io.WriteCloser
	StdoutBytes() []byte
	StderrBytes() []byte
	SignalTerm() error
	Kill() error
	Wait(timeout time.Duration) SubprocessOutcome
}

// PTYController drives an interactive pseudo-terminal session and inspects its rendered VT100 grid.
type PTYController interface {
	Write(data []byte) error
	Resize(cols, rows int) error
	SyncFrame(quietWindow, maxWait time.Duration) error
	WaitGrid(pred func(lines []string, row, col int) bool, timeout time.Duration) error
	Lines() []string
	Cursor() (row, col int)
	Snapshot() string
	InAltScreen() bool
	RawOutput() []byte
	SignalTerm() error
	Kill() error
}

// PTYRunSpec configures an interactive pseudo-terminal test execution.
type PTYRunSpec struct {
	Argv           []string
	CommandBaseDir string
	WorkDir        string
	Env            map[string]string
	UnsetEnv       []string
	Cols           int
	Rows           int
	Timeout        time.Duration
	InitialInput   []byte
	Script         func(sess PTYController) error
}

// PTYOutcome records the rendered terminal state and process metrics after a PTY run.
type PTYOutcome struct {
	ExitCode             int
	Duration             time.Duration
	PeakRSSBytes         uint64
	PreExecRSSBoundBytes uint64 // harness-only bound; not a SUT measurement
	TimedOut             bool
	StartErr             error
	ScriptErr            error
	Lines                []string
	CursorRow            int
	CursorCol            int
	InAltScreen          bool
	Snapshot             string
	RawOutput            []byte
}

// CustomSubcall records an auxiliary subprocess invocation performed during a CustomRun case.
type CustomSubcall struct {
	Index        int
	Command      []string
	ExitCode     int
	Duration     time.Duration
	PeakRSSBytes uint64
	TimedOut     bool
	StartErr     string
	Stdin        []byte
	Stdout       []byte
	Stderr       []byte
}

// CustomRunContext provides harness primitives to custom protocol/cluster/PTY/FFI test cases.
type CustomRunContext struct {
	SoakSeconds    int
	Ctx            context.Context
	BaseCmd        []string
	WorkDir        string
	CommandBaseDir string
	Env            map[string]string
	UnsetEnv       []string
	Timeout        time.Duration
	Deadline       time.Time
	MBaseBytes     uint64
	TBoot          time.Duration

	RunProcess        func(argv []string, workDir string, env map[string]string, stdin []byte, timeout time.Duration) SubprocessOutcome
	StartManaged      func(spec ManagedProcSpec) (ManagedProc, error)
	RunPTY            func(spec PTYRunSpec) PTYOutcome
	EnsureCCompiler   func() (string, error)
	BuildCFixtureExec func(name string, files map[string][]byte) (string, error)
	BuildCFixtureLib  func(name string, files map[string][]byte) (string, error)
}

// CustomRunResult returns the verification outcome, resource metrics, and repro metadata of a CustomRun.
type CustomRunResult struct {
	Passed          bool
	Message         string
	ExitCode        int
	TimedOut        bool
	Duration        time.Duration
	PeakRSSBytes    uint64
	InvocationCount int
	ExpectedText    string
	ActualBytes     []byte
	Stderr          []byte
	Subcalls        []CustomSubcall
	Notes           []string
}

// ValidateTestCase enforces structural invariants across standard and CustomRun test cases.
func ValidateTestCase(suiteID int, tc TestCase) error {
	if tc.Name == "" {
		return fmt.Errorf("suite #%02d has unnamed test case", suiteID)
	}
	if tc.Oracle == nil && tc.StdoutConsumer == nil && tc.CustomRun == nil {
		return fmt.Errorf("suite #%02d/%s has neither Oracle, StdoutConsumer, nor CustomRun", suiteID, tc.Name)
	}
	if tc.CustomRun != nil && tc.Stress != nil && tc.Stress.Scaling != nil && tc.Stress.Scaling.SmallCustomRun == nil {
		return fmt.Errorf("suite #%02d/%s has CustomRun + ScalingSpec without SmallCustomRun", suiteID, tc.Name)
	}
	if argvLen := len(strings.Join(tc.Argv, " ")); argvLen > 26000 {
		return fmt.Errorf("suite #%02d/%s argv length %d exceeds safe Windows command-line budget (26000)", suiteID, tc.Name, argvLen)
	}
	if tc.Stress != nil && tc.Stress.Scaling != nil {
		if smallLen := len(strings.Join(tc.Stress.Scaling.SmallArgv, " ")); smallLen > 26000 {
			return fmt.Errorf("suite #%02d/%s small argv length %d exceeds safe Windows command-line budget (26000)", suiteID, tc.Name, smallLen)
		}
	}
	return nil
}
