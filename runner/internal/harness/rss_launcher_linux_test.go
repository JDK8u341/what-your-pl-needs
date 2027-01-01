//go:build linux && (amd64 || arm64)

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

func rssLauncherHelper(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return []string{exe, "-test.run=^TestRSSLauncherChild$", "--"}
}

type rssChildIdentity struct {
	Pid, PPid, Pgid, Sid int
	Cwd, Environment     string
}

func TestRSSLauncherChild(t *testing.T) {
	if os.Getenv("WYPN_RSS_LAUNCH_TEST") != "1" {
		return
	}
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	if len(args) < 2 {
		os.Exit(9)
	}
	switch args[1] {
	case "identity":
		group, _ := syscall.Getpgid(0)
		sid, _, _ := syscall.Syscall(syscall.SYS_GETSID, 0, 0, 0)
		cwd, _ := os.Getwd()
		b, _ := json.Marshal(rssChildIdentity{os.Getpid(), os.Getppid(), group, int(sid), cwd, os.Getenv("WYPN_RSS_ID")})
		fmt.Println(string(b))
	case "instant":
		n, _ := strconv.Atoi(args[2])
		b := make([]byte, n<<20)
		for i := 0; i < len(b); i += 4096 {
			b[i] = byte(i/4096 + 1)
		}
		runtime.KeepAlive(b)
		// Intentionally do not sleep: a sampler could miss this entire allocation.
	case "exit":
		os.Exit(23)
	default:
		os.Exit(9)
	}
	os.Exit(0)
}

func TestLinuxRSSIndependentOfRunnerHeapAndShortLivedAllocation(t *testing.T) {
	base := rssLauncherHelper(t)
	env := map[string]string{"WYPN_RSS_LAUNCH_TEST": "1"}
	run := func(n string) ProcessResult {
		res := RunProcess(context.Background(), ProcessSpec{
			Argv: append(append([]string(nil), base...), "instant", n), Env: env, Timeout: 5 * time.Second})
		if res.StartErr != nil || res.TimedOut || res.ExitCode != 0 || res.PreExecRSSBoundBytes == 0 || res.PreExecRSSBoundBytes > maxLauncherVAS {
			t.Fatalf("child n=%s: %+v", n, res)
		}
		return res
	}
	smallBefore := run("0")
	bigParent := make([]byte, 96<<20)
	for i := 0; i < len(bigParent); i += 4096 {
		bigParent[i] = byte(i/4096 + 1)
	}
	smallAfter := run("0")
	bigAfter := run("28")
	runtime.KeepAlive(bigParent)

	const mib = 1 << 20
	if smallAfter.PeakRSSBytes > smallBefore.PeakRSSBytes+8*mib || smallAfter.PeakRSSBytes > 24*mib {
		t.Fatalf("96 MiB parent contaminated child peak: before=%d after=%d", smallBefore.PeakRSSBytes, smallAfter.PeakRSSBytes)
	}
	if bigAfter.PeakRSSBytes < smallAfter.PeakRSSBytes+16*mib {
		t.Fatalf("missed short-lived 28 MiB allocation: noop=%d alloc=%d", smallAfter.PeakRSSBytes, bigAfter.PeakRSSBytes)
	}
	for _, v := range []ProcessResult{smallBefore, smallAfter, bigAfter} {
		if rssLower(v.PeakRSSBytes, v.PreExecRSSBoundBytes) != v.PeakRSSBytes {
			t.Fatalf("expected measurement above verified launcher floor: %+v", v)
		}
	}
	t.Logf("parent +96MiB: target noop before/after %.2f/%.2f MiB; short-lived alloc %.2f MiB; launcher bounds %d/%d/%d bytes",
		bytesToMiB(smallBefore.PeakRSSBytes), bytesToMiB(smallAfter.PeakRSSBytes), bytesToMiB(bigAfter.PeakRSSBytes), smallBefore.PreExecRSSBoundBytes, smallAfter.PreExecRSSBoundBytes, bigAfter.PreExecRSSBoundBytes)
}

func TestLinuxRSSLauncherPreservesProcessIdentityAndPTY(t *testing.T) {
	dir := t.TempDir()
	resolvedDir, _ := filepath.EvalSymlinks(dir)
	argv := append(rssLauncherHelper(t), "identity")
	env := map[string]string{"WYPN_RSS_LAUNCH_TEST": "1", "WYPN_RSS_ID": "present"}
	check := func(raw []byte, pty bool) {
		t.Helper()
		var id rssChildIdentity
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &id); err != nil {
			t.Fatalf("invalid identity %q: %v", raw, err)
		}
		if id.PPid != os.Getpid() || id.Pid != id.Pgid || id.Cwd != resolvedDir || id.Environment != "present" {
			t.Fatalf("lost direct parent/group/cwd/env: %+v (want ppid=%d cwd=%s)", id, os.Getpid(), resolvedDir)
		}
		if pty && id.Pid != id.Sid {
			t.Fatalf("PTY child is not session leader: %+v", id)
		}
	}
	r := RunProcess(context.Background(), ProcessSpec{Argv: argv, WorkDir: dir, Env: env, Timeout: 5 * time.Second})
	if r.StartErr != nil || r.ExitCode != 0 {
		t.Fatalf("ordinary: %+v", r)
	}
	check(r.Stdout, false)
	m, err := StartManagedProc(context.Background(), suites.ManagedProcSpec{Argv: argv, WorkDir: dir, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	o := m.Wait(5 * time.Second)
	if o.ExitCode != 0 {
		t.Fatalf("managed: %+v", o)
	}
	check(o.Stdout, false)
	p := RunPTY(context.Background(), suites.PTYRunSpec{Argv: argv, WorkDir: dir, Env: env, Timeout: 5 * time.Second})
	if p.StartErr != nil || p.ExitCode != 0 {
		t.Fatalf("pty: %+v", p)
	}
	check(p.RawOutput, true)
	if p.PreExecRSSBoundBytes == 0 || p.PeakRSSBytes <= p.PreExecRSSBoundBytes {
		t.Fatalf("expected certified PTY peak: %+v", p)
	}
}

func TestLinuxRSSLauncherExecFailureAndExitCode(t *testing.T) {
	ctx := context.Background()
	broken := filepath.Join(t.TempDir(), "broken")
	if err := os.WriteFile(broken, []byte("#!/nonexistent-wypn-audit-interpreter\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		out := RunProcess(ctx, ProcessSpec{Argv: []string{broken}, Timeout: time.Second})
		if !errors.Is(out.StartErr, syscall.ENOENT) {
			t.Fatalf("wanted child exec error ENOENT, got %+v", out)
		}
	}
	r := RunProcess(ctx, ProcessSpec{Argv: append(rssLauncherHelper(t), "exit"), Env: map[string]string{"WYPN_RSS_LAUNCH_TEST": "1"}, Timeout: time.Second})
	if r.StartErr != nil || r.ExitCode != 23 {
		t.Fatalf("launcher exit status leaked: %+v", r)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	r = RunProcess(ctx, ProcessSpec{Argv: []string{"/bin/true"}})
	if !r.TimedOut || r.StartErr != nil {
		t.Fatalf("canceled context started a child: %+v", r)
	}
}
