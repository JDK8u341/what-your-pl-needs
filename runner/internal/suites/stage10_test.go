package suites

import (
	"strings"
	"testing"
)

func TestStage10SuitesStructuralIntegrity(t *testing.T) {
	reg := DefaultRegistry()
	all := reg.All()
	if len(all) != 100 {
		t.Fatalf("expected 100 total registered challenges, got %d", len(all))
	}
	for id := 91; id <= 100; id++ {
		s, ok := reg.Get(id)
		if !ok {
			t.Fatalf("missing Stage 10 challenge #%d", id)
		}
		if s.Stage != 10 {
			t.Fatalf("challenge #%d stage = %d, want 10", id, s.Stage)
		}
		for _, dep := range s.Reuses {
			if dep >= id {
				t.Fatalf("DAG violation: #%d reuses #%d (must be dep < id)", id, dep)
			}
		}
		cases := s.Cases()
		if len(cases) < 4 {
			t.Fatalf("challenge #%d has %d cases, expected >= 4", id, len(cases))
		}
		hasStress := false
		for _, tc := range cases {
			if err := ValidateTestCase(id, tc); err != nil {
				t.Fatalf("ValidateTestCase(#%d, %q): %v", id, tc.Name, err)
			}
			if tc.Category == CategoryStress {
				hasStress = true
				if tc.Stress == nil || tc.Stress.Scaling == nil || tc.Stress.Scaling.SmallCustomRun == nil {
					t.Fatalf("challenge #%d stress case %q missing Scaling.SmallCustomRun", id, tc.Name)
				}
			}
		}
		if !hasStress {
			t.Fatalf("challenge #%d missing CategoryStress test case", id)
		}
	}
}

func TestStage10NegativeRejectionRegressions(t *testing.T) {
	// 1. Overlong LEB128 in Wasm binary section length rejected by pure-Go validator
	overlong := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01, 0x81, 0x80, 0x80, 0x80, 0x80, 0x00, 0x00}
	if err := s93ValidateWasmBinary(overlong); err == nil {
		t.Fatalf("s93ValidateWasmBinary failed to reject overlong LEB128")
	}

	// 2. Wasm memory > 64 pages (4 MiB) rejected by pure-Go validator
	memTooBig := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x05, 0x04, 0x01, 0x01, 0x01, 0x41, // min=1, max=65 (>64)
	}
	if err := s93ValidateWasmBinary(memTooBig); err == nil || !strings.Contains(err.Error(), "64") {
		t.Fatalf("s93ValidateWasmBinary failed to reject >64 memory pages, got: %v", err)
	}

	// 3. Truncated LSP JSON-RPC frame rejected
	if _, err := s95ParseFrames([]byte("Content-Length: 50\r\n\r\n{\"incomplete\":1")); err == nil {
		t.Fatalf("s95ParseFrames failed to reject truncated frame")
	}
}
