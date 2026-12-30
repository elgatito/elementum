package library

import (
	"encoding/json"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/xbmc"
)

type kodiItem = map[string]any

// twoShows are 1 (TMDB 101) with a watched episode and 2 (TMDB 102) with an unwatched one.
func twoShows(req kodiRequest) any {
	switch req.Method {
	case "VideoLibrary.GetTVShows":
		return kodiItem{"tvshows": []kodiItem{
			{"tvshowid": 1, "uniqueid": kodiItem{"tmdb": "101"}},
			{"tvshowid": 2, "uniqueid": kodiItem{"tmdb": "102"}},
		}}
	case "VideoLibrary.GetSeasons":
		return kodiItem{"seasons": []kodiItem{
			{"seasonid": 11, "tvshowid": 1, "season": 1, "playcount": 1},
			{"seasonid": 21, "tvshowid": 2, "season": 1},
		}}
	case "VideoLibrary.GetEpisodes":
		var params struct{ TVShowID int }
		json.Unmarshal(req.Params, &params)
		id := params.TVShowID
		return kodiItem{"episodes": []kodiItem{
			{"episodeid": 100 * id, "tvshowid": id, "season": 1, "episode": 1, "playcount": 2 - id},
		}}
	}
	return "OK"
}

func useKodi(t *testing.T, result any) *uid.Library {
	l, c := uid.Get(), config.Get()
	oldConfig := *c
	c.LibraryEnabled, c.LibrarySyncEnabled, c.LibrarySyncPlaybackEnabled = true, true, true
	oldPort, oldHost, oldVersion := xbmc.XBMCJSONRPCPort, xbmc.XBMCLocalHost, xbmc.KodiVersion
	xbmc.XBMCJSONRPCPort, xbmc.XBMCLocalHost, xbmc.KodiVersion = fakeKodi(t, result), &xbmc.XBMCHost{Host: "127.0.0.1"}, 21
	t.Cleanup(func() {
		*c = oldConfig
		xbmc.XBMCJSONRPCPort, xbmc.XBMCLocalHost, xbmc.KodiVersion = oldPort, oldHost, oldVersion
		l.Running, l.Pending, l.Shows, l.Movies, l.UIDs = uid.Status{}, uid.Status{}, nil, nil, nil
		playcount.Watched = map[uint64]playcount.WatchedState{}
	})
	return l
}

// A change of one show that is still pending must not leave the others without episodes.
func TestRefreshShowsGetsAllEpisodes(t *testing.T) {
	l := useKodi(t, twoShows)
	PlanShowUpdate(2)

	if err := RefreshShows(); err != nil {
		t.Fatal(err)
	}
	if len(l.Shows) != 2 {
		t.Fatalf("got %d shows, want 2", len(l.Shows))
	}
	for i, s := range l.Shows {
		if s.UIDs.TMDB != 101+i || len(s.Seasons) != 1 || len(s.Episodes) != 1 {
			t.Errorf("show %d: TMDB %d, %d seasons, %d episodes", s.ID, s.UIDs.TMDB, len(s.Seasons), len(s.Episodes))
		}
	}
	if n := len(takePendingShows()); n != 0 {
		t.Errorf("%d shows are still pending", n)
	}
	if !playcount.GetWatchedEpisodeByTMDB(101, 1, 1) || !playcount.GetWatchedSeasonByTMDB(101, 1) {
		t.Error("the watched season or episode of show 1 is not marked")
	}
	if playcount.GetWatchedEpisodeByTMDB(102, 1, 1) || playcount.GetWatchedSeasonByTMDB(102, 1) {
		t.Error("the unwatched season or episode of show 2 is marked")
	}
}

// Kodi reports a removal also for an episode whose show is gone from the library.
func TestRefreshRemovedItems(t *testing.T) {
	l := useKodi(t, twoShows)
	if err := RefreshShows(); err != nil {
		t.Fatal(err)
	}
	reading := l.Shows
	RefreshEpisode(100, ActionSafeDelete)
	if n := len(l.Shows[0].Episodes); n != 0 {
		t.Errorf("show 1 has %d episodes, want 0", n)
	}
	RefreshShow(1, ActionSafeDelete)
	RefreshEpisode(100, ActionSafeDelete)
	if len(l.Shows) != 1 || l.Shows[0].ID != 2 {
		t.Errorf("only show 2 must be left, got %d shows", len(l.Shows))
	}
	if reading[0].ID != 1 || reading[1].ID != 2 {
		t.Error("the list changed for those who still read it")
	}
}

// Kodi does not answer for one of the shows: what was seen there before must stay, until the show has really gone.
func TestRefreshKeepsSeenOfUnreadShow(t *testing.T) {
	fails, isGone := false, false
	useKodi(t, func(req kodiRequest) any {
		var params struct{ TVShowID int }
		json.Unmarshal(req.Params, &params)
		switch {
		case fails && req.Method == "VideoLibrary.GetEpisodes" && params.TVShowID == 1:
			return nil
		case isGone && req.Method == "VideoLibrary.GetTVShows":
			return kodiItem{"tvshows": []kodiItem{{"tvshowid": 2, "uniqueid": kodiItem{"tmdb": "102"}}}}
		}
		return twoShows(req)
	})
	resetStates()
	t.Cleanup(resetStates)
	for _, c := range []struct {
		fails, isGone bool
		want          int
	}{{false, false, 2}, {true, false, 2}, {false, true, 1}} {
		fails, isGone = c.fails, c.isGone
		if err := RefreshShows(); err != nil {
			t.Fatal(err)
		}
		if n := len(states.kodi); n != c.want {
			t.Errorf("%+v: %d episodes are known", c, n)
		}
	}
}
