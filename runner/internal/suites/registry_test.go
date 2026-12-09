package suites

import "testing"

func TestRegistryAndSelect(t *testing.T) {
	reg := NewRegistry()
	for _, s := range []ChallengeSuite{
		{ID: 1, Slug: "mininl", Title: "Minimal Line Numberer", Stage: 1, HostTier: "L0", HarnessMode: "cli-stdio"},
		{ID: 2, Slug: "utf8check", Title: "UTF-8 Check", Stage: 1, HostTier: "L0", HarnessMode: "cli-stdio"},
		{ID: 10, Slug: "tap-check", Title: "TAP v14 Check", Stage: 1, HostTier: "L1", HarnessMode: "cli-stdio"},
	} {
		if err := reg.Add(s); err != nil {
			t.Fatalf("Add(%d) failed: %v", s.ID, err)
		}
	}

	// Duplicate ID rejected
	if err := reg.Add(ChallengeSuite{ID: 1, Slug: "other", Stage: 1}); err == nil {
		t.Fatal("expected duplicate ID error")
	}
	// Duplicate slug rejected
	if err := reg.Add(ChallengeSuite{ID: 3, Slug: "MiniNL", Stage: 1}); err == nil {
		t.Fatal("expected duplicate slug error")
	}

	// Select by range
	got, err := reg.Select("1-10")
	if err != nil || len(got) != 3 {
		t.Fatalf("Select(1-10) = (%d items, %v), want 3", len(got), err)
	}

	// Select by slug with hyphen ("tap-check") must NOT be misparsed as numeric range
	got, err = reg.Select("tap-check,01")
	if err != nil || len(got) != 2 || got[0].ID != 1 || got[1].ID != 10 {
		t.Fatalf("Select(tap-check,01) = (%+v, %v)", got, err)
	}

	// Unknown selector errors
	if _, err := reg.Select("99"); err == nil {
		t.Fatal("expected error for unregistered challenge 99")
	}
	if _, err := reg.Select("5-3"); err == nil {
		t.Fatal("expected error for inverted range")
	}
}
