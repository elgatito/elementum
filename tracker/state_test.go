package tracker

import (
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type slowTracker struct {
	Provider
	calls atomic.Int32
}

func (*slowTracker) ID() string { return "slow" }
func (s *slowTracker) LastActivities() (*Activities, error) {
	s.calls.Add(1)
	time.Sleep(time.Second)
	a := NewActivities()
	a.Set(time.Unix(1, 0), MoviesWatchlisted)
	return a, nil
}

// The lists of a page ask at the same time: the tracker gets one request, and all get its answer.
func TestActivitiesAreShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &slowTracker{}
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				if s, _ := GetActivities(p, ""); s.Current == nil || len(s.Current.Buckets) != 1 {
					t.Errorf("activities: %+v", s.Current)
				}
			})
		}
		wg.Wait()
		if n := p.calls.Load(); n != 1 {
			t.Errorf("%d requests at the same time, want 1", n)
		}
		GetActivities(p, "")
		if n := p.calls.Load(); n != 2 {
			t.Errorf("a later call must ask again, %d requests", n)
		}
	})
}
