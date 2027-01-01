package suites

import (
	"errors"
	"sync"
	"testing"
)

func TestRaftStressLeaderDiscovery(t *testing.T) {
	// A legitimate Raft implementation may return error 11 without a leader
	// hint. A client must not keep sending a fixed workload to that follower.
	calls := 0
	tracker := s68LeaderTracker{node: "n0", discover: func() (string, error) {
		calls++
		if calls == 1 {
			return "", errors.New("election in progress")
		}
		return "n3", nil
	}}
	_, first := tracker.target()
	tracker.after(first, s7OutcomeOK)
	tracker.after(first, s7OutcomeFail) // definite missing key/CAS mismatch
	if calls != 0 {
		t.Fatal("definite operation should not trigger discovery")
	}
	tracker.after(first, s7OutcomeInfo)
	if target, next := tracker.target(); target != "n0" || next == first {
		t.Fatalf("failed discovery should preserve target, advance generation: %s/%d", target, next)
	}
	_, second := tracker.target()
	// All four workers may receive failures from the same old endpoint.
	// They should not start competing discoveries or rotate the target back.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tracker.after(second, s7OutcomeInfo)
		}()
	}
	wg.Wait()
	if target, next := tracker.target(); target != "n3" || next == second || calls != 2 {
		t.Fatalf("expected one coordinated rediscovery to n3; calls=%d target=%s epoch=%d", calls, target, next)
	}
	tracker.after(second, s7OutcomeInfo) // late response to an old request
	if calls != 2 {
		t.Fatal("late failure displaced the recovered target")
	}
}
