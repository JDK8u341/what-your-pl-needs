package suites

import "testing"

func TestPLForgePostWarmupResources(t *testing.T) {
	const m = 1 << 20
	// A single short-lived spike must not trump a stable first/last median.
	for _, tc := range []struct {
		name    string
		samples []s100Sample
		pass    bool
	}{
		{"spike", []s100Sample{{5 * m, 8}, {5 * m, 8}, {5 * m, 8}, {80 * m, 25}, {5 * m, 8}, {5 * m, 8}, {5 * m, 8}, {95 * m, 50}, {5 * m, 8}}, true},
		{"sustained RSS growth", []s100Sample{{m, 8}, {m, 8}, {m, 8}, {12 * m, 8}, {12 * m, 8}, {12 * m, 8}}, false},
		{"sustained descriptor growth", []s100Sample{{m, 8}, {m, 8}, {m, 8}, {m, 12}, {m, 12}, {m, 12}}, false},
		{"short sample", []s100Sample{{m, 8}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if (s100ResourceTrend(tc.samples) == nil) != tc.pass {
				t.Fatalf("trend verdict for %v", tc.samples)
			}
		})
	}
}
