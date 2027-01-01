package procx

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("PROCX_TEST_HELPER") == "1" {
		mode := os.Getenv("PROCX_HELPER_MODE")
		switch mode {
		case "flood_err_then_out":
			errData := bytes.Repeat([]byte("E"), 1024*1024)
			outData := bytes.Repeat([]byte("O"), 1024*1024)
			_, _ = os.Stderr.Write(errData)
			_, _ = os.Stdout.Write(outData)
			os.Exit(0)
		case "coop_wait_stdin":
			_, _ = io.ReadAll(os.Stdin)
			_, _ = os.Stdout.WriteString("graceful_bye\n")
			os.Exit(0)
		case "inherited_pipes":
			if os.Getenv("PROCX_DESCENDANT") == "1" {
				signal.Ignore(syscall.SIGTERM)
				_, _ = os.Stdout.WriteString("descendant ready\n")
				// Bounded even when running the regression on a broken supervisor.
				time.Sleep(3 * time.Second)
				_, _ = os.Stdout.WriteString("natural exit\n")
				os.Exit(0)
			}
			child := exec.Command(os.Args[0])
			child.Env = append(os.Environ(), "PROCX_DESCENDANT=1")
			child.Stdout, child.Stderr = os.Stdout, os.Stderr
			if err := child.Start(); err != nil {
				os.Exit(2)
			}
			_ = child.Process.Release()
			os.Exit(0)
		case "ignore_grace":
			// Sleeping ignores stdin EOF, but not the POSIX graceful signal.
			signal.Ignore(syscall.SIGTERM)
			time.Sleep(5 * time.Second)
			os.Exit(0)
		}
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestSuperviseDualPipeAndTimeouts(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	baseEnv := append(os.Environ(), "PROCX_TEST_HELPER=1")

	rep, err := Supervise(SuperviseSpec{
		Cmd: []string{exe},
		Env: append(append([]string(nil), baseEnv...), "PROCX_HELPER_MODE=flood_err_then_out"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || rep.StdoutLen != 1048576 || rep.StderrLen != 1048576 {
		t.Fatalf("unexpected flood report: %+v", rep)
	}

	repTerm, err := Supervise(SuperviseSpec{
		Cmd:       []string{exe},
		Env:       append(append([]string(nil), baseEnv...), "PROCX_HELPER_MODE=coop_wait_stdin"),
		TimeoutMS: 200,
		GraceMS:   2000,
		GraceSet:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if repTerm.Reason != "timeout_term" || repTerm.OK {
		t.Fatalf("expected timeout_term, got %+v", repTerm)
	}

	repKill, err := Supervise(SuperviseSpec{
		Cmd:       []string{exe},
		Env:       append(append([]string(nil), baseEnv...), "PROCX_HELPER_MODE=ignore_grace"),
		TimeoutMS: 180,
		GraceMS:   200,
		GraceSet:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if repKill.Reason != "timeout_kill" || repKill.OK {
		t.Fatalf("expected timeout_kill, got %+v", repKill)
	}

	var outBuf, errBuf bytes.Buffer
	code := CLI([]string{"--timeout-ms", "-1", "--", exe}, &outBuf, &errBuf)
	if code != 2 || strings.TrimSpace(errBuf.String()) == "" {
		t.Fatalf("expected CLI code 2, got %d stderr=%q", code, errBuf.String())
	}
}

// The leader exits successfully, but the operation is not finished until its
// inherited stdout/stderr writers close. Its deadline must remain armed.
func TestDeadlineIncludesInheritedPipes(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Supervise(SuperviseSpec{
		Cmd: []string{exe}, Env: append(os.Environ(), "PROCX_TEST_HELPER=1", "PROCX_HELPER_MODE=inherited_pipes"),
		TimeoutMS: 900, GraceMS: 150, GraceSet: true, CaptureOutput: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Reason != "timeout_kill" || rep.ExitCode != 124 || string(rep.Stdout) != "descendant ready\n" {
		t.Fatalf("deadline did not supervise inherited streams: reason=%s code=%d stdout=%q", rep.Reason, rep.ExitCode, rep.Stdout)
	}
}
