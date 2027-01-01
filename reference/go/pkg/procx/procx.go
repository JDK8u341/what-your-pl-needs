package procx

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/buildx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

const DefaultGraceMS = 500

// SuperviseSpec configures a single or retried supervised execution.
type SuperviseSpec struct {
	Cmd            []string
	Cwd            string
	Env            []string
	TimeoutMS      int64
	GraceMS        int64
	GraceSet       bool
	Retries        int
	BackoffMS      int64
	NoSleepBackoff bool
	CaptureOutput  bool
	ForwardStdout  io.Writer
	ForwardStderr  io.Writer
}

// SuperviseReport captures the final result across retries.
type SuperviseReport struct {
	OK                bool
	ExitCode          int
	Reason            string
	Attempts          int
	DurationMS        int64
	StdoutLen         int64
	StderrLen         int64
	StdoutSHA256      string
	StderrSHA256      string
	BackoffScheduleMS []int64
	Stdout            []byte
	Stderr            []byte
}

type streamResult struct {
	n      int64
	shaHex string
	data   []byte
	err    error
}

func drainPipe(r *os.File, capture bool, fwd io.Writer) streamResult {
	h := cryptox.NewSHA256()
	var total int64
	var buf bytes.Buffer
	chunk := make([]byte, 32*1024)
	for {
		nr, err := r.Read(chunk)
		if nr > 0 {
			slice := chunk[:nr]
			total += int64(nr)
			h.Update(slice)
			if capture {
				buf.Write(slice)
			}
			if fwd != nil {
				_, _ = fwd.Write(slice)
			}
		}
		if err != nil {
			_ = r.Close()
			sum := h.Final()
			var outErr error
			if err != io.EOF {
				outErr = err
			}
			return streamResult{
				n:      total,
				shaHex: binx.HexEncodeLower(sum[:]),
				data:   buf.Bytes(),
				err:    outErr,
			}
		}
	}
}

func superviseOnce(spec SuperviseSpec) SuperviseReport {
	t0 := time.Now()
	emptyHash := cryptox.SHA256Sum(nil)
	emptyHex := binx.HexEncodeLower(emptyHash[:])

	if len(spec.Cmd) == 0 || spec.Cmd[0] == "" {
		return SuperviseReport{
			OK:           false,
			ExitCode:     1,
			Reason:       "spawn_error",
			Attempts:     1,
			StdoutSHA256: emptyHex,
			StderrSHA256: emptyHex,
		}
	}

	cwd := spec.Cwd
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}

	exe, rerr := buildx.ResolveExecutable(spec.Cmd[0], cwd)
	if rerr != nil {
		return SuperviseReport{
			OK:           false,
			ExitCode:     1,
			Reason:       "spawn_error",
			Attempts:     1,
			DurationMS:   time.Since(t0).Milliseconds(),
			StdoutSHA256: emptyHex,
			StderrSHA256: emptyHex,
		}
	}

	outR, outW, err := os.Pipe()
	if err != nil {
		return SuperviseReport{OK: false, ExitCode: 1, Reason: "spawn_error", Attempts: 1, StdoutSHA256: emptyHex, StderrSHA256: emptyHex}
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return SuperviseReport{OK: false, ExitCode: 1, Reason: "spawn_error", Attempts: 1, StdoutSHA256: emptyHex, StderrSHA256: emptyHex}
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		return SuperviseReport{OK: false, ExitCode: 1, Reason: "spawn_error", Attempts: 1, StdoutSHA256: emptyHex, StderrSHA256: emptyHex}
	}

	cmd := exec.Command(exe, spec.Cmd[1:]...)
	cmd.Dir = cwd
	if len(spec.Env) > 0 {
		cmd.Env = spec.Env
	}
	cmd.Stdin = inR
	cmd.Stdout = outW
	cmd.Stderr = errW
	configureProcAttrs(cmd)

	if err := cmd.Start(); err != nil {
		_ = inR.Close()
		_ = inW.Close()
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		return SuperviseReport{
			OK:           false,
			ExitCode:     1,
			Reason:       "spawn_error",
			Attempts:     1,
			DurationMS:   time.Since(t0).Milliseconds(),
			StdoutSHA256: emptyHex,
			StderrSHA256: emptyHex,
		}
	}

	// Close child ends in parent immediately.
	_ = inR.Close()
	_ = outW.Close()
	_ = errW.Close()

	pg := attachProcGroup(cmd)
	defer pg.closeHandle()

	var outRes, errRes streamResult
	var drainWG sync.WaitGroup
	drainWG.Add(2)
	go func() {
		defer drainWG.Done()
		outRes = drainPipe(outR, spec.CaptureOutput, spec.ForwardStdout)
	}()
	go func() {
		defer drainWG.Done()
		errRes = drainPipe(errR, spec.CaptureOutput, spec.ForwardStderr)
	}()

	waitCh := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		// The leader may exit while another member of its process group
		// still owns the output pipes. Keep the deadline armed through EOF
		// so the normal TERM/KILL sequence can finish draining the tree.
		_ = inW.Close()
		drainWG.Wait()
		waitCh <- err
	}()

	reason := "exited"
	var waitErr error

	if spec.TimeoutMS > 0 {
		timer := time.NewTimer(time.Duration(spec.TimeoutMS) * time.Millisecond)
		select {
		case waitErr = <-waitCh:
			timer.Stop()
		case <-timer.C:
			// Phase 1: Graceful termination (close child stdin + signal group)
			_ = inW.Close()
			pg.sendGraceful()

			graceMS := spec.GraceMS
			if !spec.GraceSet && graceMS == 0 {
				graceMS = DefaultGraceMS
			}
			graceTimer := time.NewTimer(time.Duration(graceMS) * time.Millisecond)
			select {
			case waitErr = <-waitCh:
				graceTimer.Stop()
				reason = "timeout_term"
			case <-graceTimer.C:
				// Phase 2: Hard group kill (kills child and rogue grandchildren)
				pg.sendHardKill()
				waitErr = <-waitCh
				reason = "timeout_kill"
			}
		}
	} else {
		waitErr = <-waitCh
	}

	durMS := time.Since(t0).Milliseconds()
	exitCode := 0
	if reason == "timeout_term" || reason == "timeout_kill" {
		exitCode = 124
	} else if waitErr != nil {
		exitCode = 1
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			if code := exitErr.ExitCode(); code > 0 {
				exitCode = code
			}
		}
	}

	return SuperviseReport{
		OK:           reason == "exited" && exitCode == 0,
		ExitCode:     exitCode,
		Reason:       reason,
		Attempts:     1,
		DurationMS:   durMS,
		StdoutLen:    outRes.n,
		StderrLen:    errRes.n,
		StdoutSHA256: outRes.shaHex,
		StderrSHA256: errRes.shaHex,
		Stdout:       outRes.data,
		Stderr:       errRes.data,
	}
}

// Supervise runs spec.Cmd with deadlock-free dual-pipe draining, timeout escalation, and optional retries.
func Supervise(spec SuperviseSpec) (SuperviseReport, error) {
	if len(spec.Cmd) == 0 || spec.Cmd[0] == "" {
		return SuperviseReport{}, errors.New("procx: missing command")
	}
	if spec.TimeoutMS < 0 || spec.GraceMS < 0 || spec.Retries < 0 || spec.BackoffMS < 0 {
		return SuperviseReport{}, errors.New("procx: negative numeric parameter")
	}

	totalT0 := time.Now()
	maxAttempts := spec.Retries + 1
	schedule := make([]int64, 0, spec.Retries)
	var last SuperviseReport

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		last = superviseOnce(spec)
		last.Attempts = attempt
		if last.OK {
			last.DurationMS = time.Since(totalT0).Milliseconds()
			last.BackoffScheduleMS = schedule
			return last, nil
		}
		if attempt < maxAttempts {
			shift := attempt - 1
			if shift > 30 {
				shift = 30
			}
			delay := spec.BackoffMS << uint(shift)
			schedule = append(schedule, delay)
			if !spec.NoSleepBackoff && delay > 0 {
				time.Sleep(time.Duration(delay) * time.Millisecond)
			}
		}
	}

	last.DurationMS = time.Since(totalT0).Milliseconds()
	last.BackoffScheduleMS = schedule
	return last, nil
}

// ReportToJSON encodes a SuperviseReport in Canonical JSON.
func ReportToJSON(rep SuperviseReport) ([]byte, error) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("ok", jsonx.BoolVal(rep.OK))
	obj.ObjSet("exit_code", jsonx.IntVal(int64(rep.ExitCode)))
	obj.ObjSet("reason", jsonx.StringVal(rep.Reason))
	obj.ObjSet("attempts", jsonx.IntVal(int64(rep.Attempts)))
	obj.ObjSet("duration_ms", jsonx.IntVal(rep.DurationMS))
	obj.ObjSet("stdout_len", jsonx.IntVal(rep.StdoutLen))
	obj.ObjSet("stderr_len", jsonx.IntVal(rep.StderrLen))
	obj.ObjSet("stdout_sha256", jsonx.StringVal(rep.StdoutSHA256))
	obj.ObjSet("stderr_sha256", jsonx.StringVal(rep.StderrSHA256))
	schedVals := make([]*jsonx.Value, 0, len(rep.BackoffScheduleMS))
	for _, ms := range rep.BackoffScheduleMS {
		schedVals = append(schedVals, jsonx.IntVal(ms))
	}
	obj.ObjSet("backoff_schedule_ms", jsonx.ArrayVal(schedVals))
	return jsonx.EncodeCanonicalJCS(obj)
}

// CLI implements the `proc-supervise` command entrypoint.
func CLI(args []string, stdout, stderr io.Writer) int {
	spec := SuperviseSpec{
		TimeoutMS: 0,
		GraceMS:   DefaultGraceMS,
		GraceSet:  true,
		Retries:   0,
		BackoffMS: 50,
	}
	jsonMode := false

	i := 0
	var cmdArgs []string
	for i < len(args) {
		a := args[i]
		if a == "--" {
			cmdArgs = args[i+1:]
			break
		}
		switch a {
		case "--timeout-ms":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "proc-supervise: missing value for --timeout-ms\n")
				return 2
			}
			v, ok := coreio.ParseInt64(args[i+1])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "proc-supervise: invalid --timeout-ms\n")
				return 2
			}
			spec.TimeoutMS = v
			i += 2
		case "--grace-ms":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "proc-supervise: missing value for --grace-ms\n")
				return 2
			}
			v, ok := coreio.ParseInt64(args[i+1])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "proc-supervise: invalid --grace-ms\n")
				return 2
			}
			spec.GraceMS = v
			spec.GraceSet = true
			i += 2
		case "--retries":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "proc-supervise: missing value for --retries\n")
				return 2
			}
			v, ok := coreio.ParseInt64(args[i+1])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "proc-supervise: invalid --retries\n")
				return 2
			}
			spec.Retries = int(v)
			i += 2
		case "--backoff-ms":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "proc-supervise: missing value for --backoff-ms\n")
				return 2
			}
			v, ok := coreio.ParseInt64(args[i+1])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "proc-supervise: invalid --backoff-ms\n")
				return 2
			}
			spec.BackoffMS = v
			i += 2
		case "--no-sleep-backoff":
			spec.NoSleepBackoff = true
			i++
		case "--json":
			jsonMode = true
			i++
		default:
			_, _ = io.WriteString(stderr, "proc-supervise: unknown flag or missing --: "+a+"\n")
			return 2
		}
	}

	if len(cmdArgs) == 0 {
		_, _ = io.WriteString(stderr, "proc-supervise: missing -- <CMD> [ARGS...]\n")
		return 2
	}
	spec.Cmd = cmdArgs
	if !jsonMode {
		spec.ForwardStdout = stdout
		spec.ForwardStderr = stderr
	}

	rep, err := Supervise(spec)
	if err != nil {
		_, _ = io.WriteString(stderr, "proc-supervise: "+err.Error()+"\n")
		return 2
	}

	if jsonMode {
		raw, jerr := ReportToJSON(rep)
		if jerr != nil {
			_, _ = io.WriteString(stderr, "proc-supervise: json encode failed\n")
			return 1
		}
		_, _ = stdout.Write(append(raw, '\n'))
	}

	if rep.OK {
		return 0
	}
	if rep.Reason == "timeout_term" || rep.Reason == "timeout_kill" {
		return 124
	}
	if rep.ExitCode == 0 {
		return 1
	}
	return rep.ExitCode
}
