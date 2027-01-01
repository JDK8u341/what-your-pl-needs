package suites

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Compare the published roadmap with the registry, not with implementation
// imports: authors can satisfy the black-box contracts in different ways.
func TestPublishedChallengeMetadata(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	catalog, err := os.ReadFile(filepath.Join(root, "docs", "CATALOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string][]string{}
	for _, line := range strings.Split(string(catalog), "\n") {
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), " | ")
		if len(cells) == 8 && strings.Contains(cells[0], "../challenges/") {
			key := strings.TrimSpace(cells[0])
			if _, dup := rows[key]; dup {
				t.Fatalf("duplicate catalog entry %s", key)
			}
			rows[key] = cells
		}
	}
	suites := DefaultRegistry().All()
	if len(suites) != 100 || len(rows) != len(suites) {
		t.Fatalf("registry: %d; catalog: %d; want 100 each", len(suites), len(rows))
	}

	digits := regexp.MustCompile(`[0-9]+`)
	pressure := regexp.MustCompile(`DP-[0-9]+`)
	dep := regexp.MustCompile(`#[0-9]+`)
	numbers := func(ss []string) []int {
		var result []int
		for _, s := range ss {
			n, err := strconv.Atoi(digits.FindString(s))
			if err != nil {
				t.Fatal(err)
			}
			result = append(result, n)
		}
		slices.Sort(result)
		return result
	}
	for _, suite := range suites {
		dir := fmt.Sprintf("%02d-%s", suite.ID, suite.Slug)
		t.Run(dir, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(root, "challenges", dir, "SPEC.md"))
			if err != nil {
				t.Fatal(err)
			}
			fields := map[string]string{}
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "| **") {
					k, v, ok := strings.Cut(line, "** | ")
					if ok {
						fields[strings.TrimPrefix(k, "| **")] = v
					}
				}
			}
			for _, key := range []string{"Design Pressures", "Reuses Stdlib"} {
				if fields[key] == "" {
					t.Fatalf("missing SPEC field %s", key)
				}
			}
			ps := numbers(pressure.FindAllString(fields["Design Pressures"], -1))
			ds := numbers(dep.FindAllString(fields["Reuses Stdlib"], -1))
			if !slices.Equal(ps, numbers(suite.DesignPressures)) || !slices.Equal(ds, suite.Reuses) {
				t.Errorf("SPEC pressures/dependencies %v/%v; registry %v/%v", ps, ds, suite.DesignPressures, suite.Reuses)
			}
			label := fmt.Sprintf("[`#%02d`](../challenges/%s/SPEC.md)", suite.ID, dir)
			cells, ok := rows[label]
			if !ok {
				t.Fatalf("catalog missing %s", label)
			}
			if !slices.Equal(ps, numbers(digits.FindAllString(cells[5], -1))) || !slices.Equal(ds, numbers(dep.FindAllString(cells[6], -1))) {
				t.Errorf("catalog pressure/dependency columns %q/%q; SPEC %v/%v", cells[5], cells[6], ps, ds)
			}
		})
	}
}
