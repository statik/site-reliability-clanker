package api

import "testing"

func TestCatchUpNarrativeAgreesWithEachCount(t *testing.T) {
	cases := []struct {
		name    string
		counts  map[string]int
		waiting int
		want    string
	}{
		{"nothing happened", map[string]int{}, 0,
			"Since 2026-11-20: 0 changes applied, 0 failed, 0 rolled back, 0 incidents. " +
				"0 decisions wait for an approver."},
		{"one of each", map[string]int{"applied": 1, "failed": 1, "rolled_back": 1,
			"incidents": 1}, 1,
			"Since 2026-11-20: 1 change applied, 1 failed, 1 rolled back, 1 incident. " +
				"1 decision waits for an approver."},
		{"many of each", map[string]int{"applied": 3, "failed": 2, "rolled_back": 4,
			"incidents": 5}, 2,
			"Since 2026-11-20: 3 changes applied, 2 failed, 4 rolled back, 5 incidents. " +
				"2 decisions wait for an approver."},
	}
	for _, c := range cases {
		if got := catchUpNarrative("2026-11-20", c.counts, c.waiting); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}
