package supervisex

import (
	"os"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--worker-subproc" {
		os.Exit(RunWorkerSubproc(os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}

func TestRestForOneAndEscalationAndSubproc(t *testing.T) {
	st := NewSupervisorTree()
	defer st.Shutdown()

	_ = st.AddSupervisor(SupervisorSpec{ID: "sup", Parent: "root", Strategy: RestForOne, MaxRestarts: 2, WindowMs: 5000})
	for _, id := range []string{"w1", "w2", "w3", "w4"} {
		if err := st.AddWorker(WorkerSpec{ID: id, Parent: "sup", MailboxCap: 8, Overflow: OverflowDropOldest, Mode: "inproc"}); err != nil {
			t.Fatal(err)
		}
	}

	rep, _, _, _, _, err := st.SendWorker("w1", "ECHO", "hi", 0, 1)
	if err != nil || rep != "hi" {
		t.Fatalf("echo w1: %q %v", rep, err)
	}

	// Crash w2 -> stops w4, w3, w2 and restarts w2, w3, w4 (w1 untouched)
	_, _, _, _, trig, err := st.SendWorker("w2", "CRASH", "", 0, 1)
	if err != nil || !trig {
		t.Fatalf("crash w2 failed: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		evs := st.Events(0)
		restarted := 0
		for _, e := range evs {
			if e.Kind == "restarted" {
				restarted++
			}
		}
		if restarted >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	evs := st.Events(0)
	var stopOrder, restartOrder []string
	for _, e := range evs {
		if e.Kind == "stopped" && e.Parent == "sup" {
			stopOrder = append(stopOrder, e.Node)
		}
		if e.Kind == "restarted" && e.Parent == "sup" {
			restartOrder = append(restartOrder, e.Node)
		}
	}
	if len(stopOrder) != 3 || stopOrder[0] != "w4" || stopOrder[1] != "w3" || stopOrder[2] != "w2" {
		t.Fatalf("rest_for_one stop order = %v, want [w4 w3 w2]", stopOrder)
	}
	if len(restartOrder) != 3 || restartOrder[0] != "w2" || restartOrder[1] != "w3" || restartOrder[2] != "w4" {
		t.Fatalf("rest_for_one restart order = %v, want [w2 w3 w4]", restartOrder)
	}

	// Subproc worker test
	if err := st.AddWorker(WorkerSpec{ID: "sub1", Parent: "root", MailboxCap: 4, Overflow: OverflowReject, Mode: "subproc"}); err != nil {
		t.Fatal(err)
	}
	srep, _, _, _, _, err := st.SendWorker("sub1", "ECHO", "sub-hi", 0, 1)
	if err != nil || srep != "sub-hi" {
		t.Fatalf("subproc echo = %q err=%v", srep, err)
	}
}
