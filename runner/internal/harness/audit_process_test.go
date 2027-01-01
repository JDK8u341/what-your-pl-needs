package harness

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestManagedPipeCloseUnblocksPendingWrite(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close() // also releases the writer if this test fails
	stdin := &safeWriteCloser{f: w}
	writing := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(writing)
		_, err := stdin.Write([]byte("ab"))
		done <- err
	}()
	<-writing
	var first [1]byte
	if _, err := io.ReadFull(r, first[:]); err != nil {
		t.Fatal(err)
	} // Write is blocked with exactly one byte left.
	closed := make(chan struct{})
	go func() { _ = stdin.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("closing stdin waited for the blocked writer")
	}
	if err := <-done; err == nil {
		t.Fatal("partially sent input was reported as complete")
	}
}

const outputFirstInputBytes = 2 << 20

func TestChildReadsAfterClosingOutput(t *testing.T) {
	if os.Getenv("WYPN_AUDIT_CLOSE_OUTPUT") == "1" {
		_ = os.Stdout.Close()
		_ = os.Stderr.Close()
		time.Sleep(40 * time.Millisecond) // the parent sees EOF before we drain stdin
		n, err := io.Copy(io.Discard, os.Stdin)
		if n != outputFirstInputBytes || err != nil {
			os.Exit(7)
		}
		os.Exit(0)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	res := RunProcess(context.Background(), ProcessSpec{
		Argv:    []string{exe, "-test.run=^TestChildReadsAfterClosingOutput$"},
		Env:     map[string]string{"WYPN_AUDIT_CLOSE_OUTPUT": "1"},
		Stdin:   bytes.Repeat([]byte{'x'}, outputFirstInputBytes),
		Timeout: 5 * time.Second,
	})
	if res.StartErr != nil || res.TimedOut || res.ExitCode != 0 || res.StdinWriteErr != nil {
		t.Fatalf("input truncated after stdout/stderr EOF: %+v", res)
	}
}

func TestCaseUnsetWinsOverConfigEnv(t *testing.T) {
	const key = "WYPN_UNSET_IN_FIXTURE"
	t.Setenv(key, "host")
	for _, pair := range buildEnvList(map[string]string{key: "profile"}, []string{key}) {
		if strings.HasPrefix(pair, key+"=") {
			t.Fatalf("fixture explicitly unset %s, but child would see %q", key, pair)
		}
	}
}
