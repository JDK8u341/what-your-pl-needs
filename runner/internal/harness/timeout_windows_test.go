//go:build windows

package harness

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestWindowsTimeoutKillsOrphanDescendantHoldingPipes verifies Issue #1:
// When a launcher process exits immediately while a descendant process still holds
// inherited stdout/stderr pipes open for 5s, RunProcess MUST enforce the 900ms hard timeout
// across BOTH process exit AND pipe drain, terminate the Job Object tree, report accurate
// execution duration, and leave the descendant terminated.
func TestWindowsTimeoutKillsOrphanDescendantHoldingPipes(t *testing.T) {
	baseCmd := helperRunCmd(t)
	tmpDir := t.TempDir()
	pidFile := filepath.Join(tmpDir, "child.pid")
	markerFile := filepath.Join(tmpDir, "child.survived")

	start := time.Now()
	res := RunProcess(context.Background(), ProcessSpec{
		Argv:    append(append([]string(nil), baseCmd...), "spawn-orphan-child", "5000", pidFile, markerFile),
		Env:     map[string]string{"WYPN_TEST_HELPER": "1"},
		Timeout: 900 * time.Millisecond,
	})
	actualElapsed := time.Since(start)

	if res.StartErr != nil {
		t.Fatalf("unexpected StartErr: %v", res.StartErr)
	}
	if !res.TimedOut {
		t.Fatalf("expected TimedOut=true when descendant holds pipes past timeout, got false (exit=%d, actual=%s, reported=%s)",
			res.ExitCode, actualElapsed, res.Duration)
	}
	if actualElapsed >= 3500*time.Millisecond {
		t.Fatalf("actual wall duration %s exceeded 3.5s bound (descendant 5s sleep was not cut short!)", actualElapsed)
	}
	if res.Duration < 700*time.Millisecond || res.Duration >= 2200*time.Millisecond {
		t.Fatalf("reported Duration %s inconsistent with 900ms timeout (actual wall time %s)", res.Duration, actualElapsed)
	}

	// Verify the descendant process was actually started and then terminated by TerminateJobObject.
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("expected descendant to write pid file before timeout: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid descendant pid %q: %v", string(pidBytes), err)
	}

	const winSynchronize = 0x00100000
	if h, err := syscall.OpenProcess(winSynchronize, false, uint32(pid)); err == nil {
		event, werr := syscall.WaitForSingleObject(h, 500)
		_ = syscall.CloseHandle(h)
		if werr != nil || event != syscall.WAIT_OBJECT_0 {
			t.Fatalf("descendant PID %d is still alive after Job termination (event=%d err=%v)", pid, event, werr)
		}
	}
	if _, err := os.Stat(markerFile); err == nil {
		t.Fatalf("descendant survived and wrote marker file %s", markerFile)
	}
	t.Logf("Verified Windows orphan-pipe timeout: TimedOut=%v actual=%s reported=%s descendantPID=%d terminated",
		res.TimedOut, actualElapsed.Round(time.Millisecond), res.Duration.Round(time.Millisecond), pid)
}
