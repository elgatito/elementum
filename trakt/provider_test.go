package trakt

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/elgatito/elementum/tracker"
)

func item(t tracker.MediaType, season, episode int) *tracker.Item {
	return &tracker.Item{Type: t, IDs: tracker.IDs{TMDB: 5}, Season: season, Episode: episode}
}

// What is marked must be exactly the item: a request without seasons marks the whole show.
func TestSetWatchedRequests(t *testing.T) {
	seen := stubTrakt(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{}`)) })
	const at = `"watched_at":"20260102-03:04:05.000"`
	local := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).In(time.FixedZone("", 7200)) // as time.Now() is on a device
	for name, c := range map[string]struct {
		item *tracker.Item
		want string
	}{
		"movie":        {item(tracker.MovieType, 0, 0), `{"movies":[{"ids":{"tmdb":5},` + at + `}]}`},
		"show":         {item(tracker.ShowType, 0, 0), `{"shows":[{"ids":{"tmdb":5}}]}`},
		"season":       {item(tracker.SeasonType, 2, 0), `{"shows":[{"ids":{"tmdb":5},"seasons":[{"number":2,` + at + `}]}]}`},
		"episode":      {item(tracker.EpisodeType, 2, 3), `{"shows":[{"ids":{"tmdb":5},"seasons":[{"number":2,"episodes":[{"number":3,` + at + `}]}]}]}`},
		"specials":     {item(tracker.SeasonType, 0, 0), `{"shows":[{"ids":{"tmdb":5},"seasons":[{"number":0,` + at + `}]}]}`},
		"special":      {item(tracker.EpisodeType, 0, 3), `{"shows":[{"ids":{"tmdb":5},"seasons":[{"number":0,"episodes":[{"number":3,` + at + `}]}]}]}`},
		"episode zero": {item(tracker.EpisodeType, 1, 0), `{"shows":[{"ids":{"tmdb":5},"seasons":[{"number":1,"episodes":[{"number":0,` + at + `}]}]}]}`},
	} {
		for watched, path := range map[bool]string{true: "sync/history ", false: "sync/history/remove "} {
			err := NewProvider().SetWatched([]*tracker.WatchedItem{{Item: *c.item, LastWatchedAt: local}}, watched)
			if got := seen(); err != nil || !slices.Equal(got, []string{path + c.want}) {
				t.Errorf("%s, watched %v: %v, %v", name, watched, got, err)
			}
		}
	}
}

func TestListRequests(t *testing.T) {
	seen := stubTrakt(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{}`)) })
	p := NewProvider()
	items := []*tracker.Item{item(tracker.MovieType, 0, 0), item(tracker.ShowType, 0, 0)}
	const body = ` {"movies":[{"ids":{"tmdb":5}}],"shows":[{"ids":{"tmdb":5}}]}`
	for loc, path := range map[tracker.Location]string{
		tracker.LocationWatchlist: "sync/watchlist", tracker.LocationCollection: "sync/collection", tracker.LocationList: "users/me/lists/7/items",
	} {
		if err := errors.Join(p.Add(loc, "7", items), p.Remove(loc, "7", items)); err != nil {
			t.Error(err)
		}
		if got := seen(); !slices.Equal(got, []string{path + body, path + "/remove" + body}) {
			t.Errorf("%s: %v", path, got)
		}
	}
	if err := p.Add(tracker.Location(99), "", items); !errors.Is(err, tracker.ErrUnsupported) || len(seen()) != 0 {
		t.Errorf("unknown location: %v", err)
	}
}

func TestScrobble(t *testing.T) {
	status := http.StatusCreated
	stubTrakt(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
	episode := &tracker.Item{Type: tracker.EpisodeType, EpisodeTMDB: 9}
	for s, ok := range map[int]bool{http.StatusCreated: true, http.StatusConflict: true, http.StatusBadRequest: false} {
		status = s
		if err := NewProvider().Scrobble("start", episode, 12.5); (err == nil) != ok {
			t.Errorf("status %d: %v", s, err)
		}
	}
	if err := NewProvider().Scrobble("start", item(tracker.ShowType, 0, 0), 1); !errors.Is(err, tracker.ErrUnsupported) {
		t.Errorf("a show was scrobbled: %v", err)
	}
}

// An entry without a movie, show or ids is skipped everywhere.
func TestItemsSkipIncomplete(t *testing.T) {
	stubTrakt(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[null, {}, {"movie": {"title": "no ids"}, "show": {"title": "no ids"}},
			{"plays": 2, "progress": 40, "last_watched_at": "2026-01-01T00:00:00Z", "listed_at": "2026-01-01T00:00:00Z",
			 "movie": {"title": "M", "ids": {"trakt": 1, "tmdb": 2}, "runtime": 3}, "show": {"title": "S", "ids": {"trakt": 3, "tmdb": 4}},
			 "episode": {"season": 0, "number": 6, "runtime": 7, "ids": {"tmdb": 8}},
			 "seasons": [null, {"number": 1, "episodes": [null, {"number": 2, "plays": 1}]}]}]`))
	})
	p := NewProvider()
	for _, mt := range []tracker.MediaType{tracker.MovieType, tracker.ShowType} {
		tmdb := map[tracker.MediaType]int{tracker.MovieType: 2, tracker.ShowType: 4}[mt]
		for name, read := range map[string]func(tracker.MediaType, bool) ([]*tracker.Item, error){"watchlist": p.Watchlist, "collection": p.Collection} {
			if got, err := read(mt, true); err != nil || len(got) != 1 || got[0].IDs.TMDB != tmdb || got[0].Type != mt {
				t.Errorf("%s: %+v, %v", name, got, err)
			}
		}
		watched, err := p.Watched(mt, true)
		if err != nil || len(watched) != 1 || watched[0].IDs.TMDB != tmdb || watched[0].Plays != 2 {
			t.Fatalf("watched: %+v, %v", watched, err)
		}
		if mt == tracker.ShowType && (len(watched[0].Episodes) != 1 || watched[0].Episodes[0].Season != 1 || watched[0].Episodes[0].Number != 2) {
			t.Errorf("watched episodes: %+v", watched[0].Episodes)
		}
		paused, err := p.Paused(mt, true)
		if err != nil || len(paused) != 1 || paused[0].Progress != 40 {
			t.Fatalf("paused: %+v, %v", paused, err)
		}
		if i := paused[0]; mt == tracker.ShowType && (i.Type != tracker.EpisodeType || i.Episode != 6 || i.EpisodeTMDB != 8 || i.Runtime != 420) {
			t.Errorf("paused episode: %+v", i)
		}
	}
}
