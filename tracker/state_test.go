package tracker

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/xbmc"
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

type listTracker struct {
	Provider
	changed   time.Time
	refreshed []string
}

func (*listTracker) ID() string { return "lists" }
func (l *listTracker) LastActivities() (*Activities, error) {
	a := NewActivities()
	a.Set(l.changed, ListsUpdated)
	return a, nil
}
func (*listTracker) Lists() ([]*List, error) { return nil, nil }
func (l *listTracker) ListItems(id string, _ MediaType, refresh bool) ([]*Item, error) {
	if refresh {
		l.refreshed = append(l.refreshed, id)
	}
	return nil, nil
}

// The tracker does not tell which list has changed: each is read again, not only the one opened first.
func TestChangedListIsReadAgain(t *testing.T) {
	if _, err := database.InitCacheDB(&config.Configuration{Info: &xbmc.AddonInfo{Profile: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	p := &listTracker{changed: time.Unix(1, 0)}
	open := func() []string {
		p.refreshed = nil
		for _, id := range []string{"a", "b"} {
			ViewItems(p, KindList, id, MovieType, ListsUpdated)
		}
		return p.refreshed
	}
	open()
	if got := open(); len(got) != 0 {
		t.Errorf("read again without a change: %v", got)
	}
	p.changed = time.Unix(2, 0)
	if got := open(); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("read again after a change: %v", got)
	}
}
