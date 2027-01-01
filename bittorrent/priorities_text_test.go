package bittorrent

import "testing"

func TestPrioritiesText(t *testing.T) {
	for want, priorities := range map[string][]int{
		"":                                  {0, 1, 1},
		"[1:7:100, 2:6:50]\n[5:2:0, 6:2:0]": {1, 7, 6, 1, 0, 2, 2},
	} {
		if got := prioritiesText(priorities, map[int]float64{1: 1, 2: 0.5}); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
