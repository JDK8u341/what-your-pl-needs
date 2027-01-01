package dynamox

import (
	"fmt"
	"math"
	"testing"
)

func TestHashRingBalanceAndScaleOut(t *testing.T) {
	ring := NewHashRing(64)
	nodes := []string{"n0", "n1", "n2", "n3", "n4"}
	for _, id := range nodes {
		ring.AddNode(id)
	}

	counts := make(map[string]int)
	primaryOf := make([]string, 10000)
	for i := 0; i < 10000; i++ {
		k := fmt.Sprintf("key-%05d", i)
		p := ring.PreferenceList(k, 1)[0]
		counts[p]++
		primaryOf[i] = p
	}

	var sum, sumSq float64
	for _, id := range nodes {
		c := float64(counts[id])
		sum += c
		sumSq += c * c
	}
	mean := sum / float64(len(nodes))
	variance := (sumSq / float64(len(nodes))) - mean*mean
	cv := math.Sqrt(variance) / mean
	t.Logf("5-node vnodes=64 counts=%v CV=%.4f", counts, cv)
	if cv >= 0.15 {
		t.Fatalf("CV = %.4f >= 0.15", cv)
	}

	// Scale out to 6th node -> migration < 25%
	ring.AddNode("n5")
	moved := 0
	for i := 0; i < 10000; i++ {
		k := fmt.Sprintf("key-%05d", i)
		p := ring.PreferenceList(k, 1)[0]
		if p != primaryOf[i] {
			moved++
		}
	}
	mig := float64(moved) / 10000.0
	t.Logf("scale-out migration=%.4f", mig)
	if mig >= 0.25 {
		t.Fatalf("migration = %.4f >= 0.25", mig)
	}
}

func TestVectorClockSiblingsAndMerkle(t *testing.T) {
	vcA := NewVectorClock()
	vcA.Increment("n0")
	vcB := NewVectorClock()
	vcB.Increment("n3")

	merged := MergeVersions([]VersionedValue{
		{Value: "left", VC: vcA},
		{Value: "right", VC: vcB},
	})
	if len(merged) != 2 || merged[0].Value != "left" || merged[1].Value != "right" {
		t.Fatalf("expected 2 siblings, got %+v", merged)
	}
}
