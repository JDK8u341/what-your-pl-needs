package crdtx

import "testing"

func TestAlgebraicLaws500Trials(t *testing.T) {
	if err := VerifyAlgebraicLaws(42, 500); err != nil {
		t.Fatalf("VerifyAlgebraicLaws failed: %v", err)
	}
}

func TestORSetAddWinsAndRGAConvergence(t *testing.T) {
	a := NewReplicaState("r1")
	b := NewReplicaState("r2")

	a.OR.Add("r1", "x")
	b.Merge(a)
	// Concurrent add("x") on r1 + remove("x") on r2
	a.OR.Add("r1", "x")
	b.OR.Remove("x")

	ab := a.OR.Clone()
	ab.Merge(b.OR)
	ba := b.OR.Clone()
	ba.Merge(a.OR)
	if len(ab.Elements()) != 1 || ab.Elements()[0] != "x" || !ab.Equal(ba) {
		t.Fatalf("ORSet Add-Wins failed: ab=%v ba=%v", ab.Elements(), ba.Elements())
	}

	// RGA concurrent same-offset UTF-8 inserts
	r1 := NewRGAText()
	r2 := NewRGAText()
	r1.InsertAt(0, "hello ", "r1")
	r2.Merge(r1)

	r1.InsertAt(0, "世界-", "r1")
	r1.InsertAt(3, "alpha", "r1")
	r2.InsertAt(0, "🚀-", "r2")
	r2.InsertAt(2, "beta", "r2")

	m12 := r1.Clone()
	m12.Merge(r2)
	m21 := r2.Clone()
	m21.Merge(r1)
	if m12.String() != m21.String() {
		t.Fatalf("RGA divergence: m12=%q vs m21=%q", m12.String(), m21.String())
	}
}
