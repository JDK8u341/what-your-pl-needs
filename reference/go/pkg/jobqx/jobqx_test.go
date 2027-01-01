package jobqx

import (
	"testing"
	"time"
)

func TestPriorityDelayLeaseFencingAndCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenBroker(dir, true)
	if err != nil {
		t.Fatal(err)
	}

	j1, _, _ := b.Enqueue("default", `{"id":1}`, 1, 0, 1000, 3, 100, "k1")
	j1Dup, dedup, _ := b.Enqueue("default", `{"id":1}`, 1, 0, 1000, 3, 100, "k1")
	if !dedup || j1Dup.ID != j1.ID {
		t.Fatalf("expected deduplication")
	}
	j10, _, _ := b.Enqueue("default", `{"id":10}`, 10, 0, 1000, 3, 100, "")
	jDel, _, _ := b.Enqueue("default", `{"id":99}`, 20, 500, 1000, 3, 100, "")

	// Pop highest ready (j10)
	l1, ok, _ := b.LeaseNext("default", "w1", 0)
	if !ok || l1.JobID != j10.ID {
		t.Fatalf("expected j10 first, got %+v", l1)
	}

	// Expire l1 via virtual clock -> requeues j10 AND promotes jDel!
	_, exp, prom, err := b.AdvanceClock(1100)
	if err != nil || exp != 1 || prom != 1 {
		t.Fatalf("advance got exp=%d prom=%d err=%v", exp, prom, err)
	}

	// jDel (prio 20) comes out first
	l2, ok, _ := b.LeaseNext("default", "w2", 0)
	if !ok || l2.JobID != jDel.ID {
		t.Fatalf("expected jDel, got %+v", l2)
	}
	// j10 comes next with new token
	l3, ok, _ := b.LeaseNext("default", "w2", 0)
	if !ok || l3.JobID != j10.ID || l3.LeaseToken == l1.LeaseToken {
		t.Fatalf("expected j10 with new token, got %+v", l3)
	}
	// Stale ack with l1.LeaseToken MUST be rejected
	ackOK, _ := b.Ack(j10.ID, l1.LeaseToken)
	if ackOK {
		t.Fatal("stale token ACK should fail")
	}
	// Valid ack with l3.LeaseToken succeeds
	ackOK, _ = b.Ack(j10.ID, l3.LeaseToken)
	if !ackOK {
		t.Fatal("valid token ACK failed")
	}

	b.Close(time.Second)

	// Reopen from WAL and verify state preserved
	b2, err := OpenBroker(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer b2.Close(time.Second)
	st := b2.Stats("default")
	if st.Ready != 1 || st.Leased != 1 || st.Acked != 1 {
		t.Fatalf("recovered stats mismatch: %+v", st)
	}
}
