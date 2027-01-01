package suites

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestBPTreeCheckpointsCheckIntermediateResults(t *testing.T) {
	work := s71BuildWorkload(1000, 200, 71999)
	if len(work.batches) != 5 {
		t.Fatalf("checkpoints: %d, want 5", len(work.batches))
	}
	var inputs, outputs []byte
	for _, b := range work.batches {
		inputs = append(inputs, b.stdin...)
		outputs = append(outputs, b.want...)
	}
	for _, prefix := range []string{"GET ", "PUT ", "DEL ", "SCAN "} {
		if !bytes.Contains(inputs, []byte(prefix)) {
			t.Fatalf("missing %s operation", prefix)
		}
	}
	for _, prefix := range []string{"VAL ", "MISS\n", "COUNT ", "OK\n"} {
		if !bytes.Contains(outputs, []byte(prefix)) {
			t.Fatalf("missing %s response", prefix)
		}
	}
	// Change only one intermediate read; the last scan and verify still
	// match, so checking just the final state would silently accept it.
	for _, corrupt := range []bool{false, true} {
		batch := 0
		mutated := false
		ctx := CustomRunContext{Ctx: context.Background(), RunProcess: func(argv []string, _ string, _ map[string]string, _ []byte, _ time.Duration) SubprocessOutcome {
			switch argv[0] {
			case "batch":
				out := work.batches[batch].want
				batch++
				if corrupt && !mutated && bytes.Contains(out, []byte("VAL ")) {
					out = bytes.Replace(out, []byte("VAL "), []byte("BAD "), 1)
					mutated = true
				}
				return SubprocessOutcome{Stdout: out}
			case "verify":
				return SubprocessOutcome{Stdout: []byte(fmt.Sprintf(`{"ok":true,"keys":%d,"height":3}`, work.batches[batch-1].live))}
			case "scan":
				return SubprocessOutcome{Stdout: work.finalScan}
			default:
				t.Fatalf("unexpected CLI operation %q", argv)
				return SubprocessOutcome{}
			}
		}}
		res := s71CheckWorkload(ctx, ".", "test.db", work, true)
		if corrupt {
			if !mutated || res.Passed || !strings.Contains(res.Message, "replies") {
				t.Fatalf("incorrect intermediate read was not identified: %+v", res)
			}
		} else if !res.Passed || res.InvocationCount != 11 {
			t.Fatalf("exact output rejected or checkpoints skipped: %+v", res)
		}
	}
}
