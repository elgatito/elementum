package library

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tracker"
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

// resetStatus is atomic, as a timer of the test before can still plan something.
func resetStatus(status ...*uid.Status) {
	for _, s := range status {
		for _, b := range []*atomic.Bool{&s.IsOverall, &s.IsMovies, &s.IsMovie, &s.IsShows, &s.IsEpisodes, &s.IsTracker, &s.IsKodi, &s.IsKodiShows} {
			b.Store(false)
		}
	}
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
		resetStatus(&l.Running, &l.Pending)
		l.Shows, l.Movies, l.UIDs = nil, nil, nil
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
	if n := len(takePending(pendingShows)); n != 0 {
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

// Those who use the library meanwhile must see complete shows, and what Kodi does not answer stays.
func TestRefreshShowsKeepsWhatIsKnown(t *testing.T) {
	fails, isRemoved, isEmpty := false, false, false
	var l *uid.Library
	l = useKodi(t, func(req kodiRequest) any {
		if len(l.Shows) != 0 && !uid.IsDuplicateEpisode(101, 1, 1) {
			t.Errorf("the episode is missing during %s", req.Method)
		}
		var params struct{ TVShowID int }
		json.Unmarshal(req.Params, &params)
		switch {
		case fails && (req.Method == "VideoLibrary.GetSeasons" || params.TVShowID == 1):
			return errors.New("busy")
		case isRemoved && req.Method == "VideoLibrary.GetSeasons":
			RefreshShow(2, ActionSafeDelete)
		case isEmpty:
			return kodiItem{"limits": kodiItem{"total": 0}}
		}
		return twoShows(req)
	})
	for range 2 {
		if err := RefreshShows(); err != nil {
			t.Fatal(err)
		}
		for _, s := range l.Shows {
			if len(s.Seasons) != 1 || len(s.Episodes) != 1 {
				t.Errorf("requests fail: %v, show %d: %d seasons, %d episodes", fails, s.ID, len(s.Seasons), len(s.Episodes))
			}
		}
		fails = true
	}
	fails, isRemoved = false, true
	if err := RefreshShows(); err != nil || !l.Pending.IsShows.Load() {
		t.Errorf("a show was removed while it was read, but nothing is planned: %v", err)
	}
	isRemoved, isEmpty = false, true
	if err := RefreshShows(); err != nil || len(l.Shows) != 0 {
		t.Errorf("Kodi has no shows: %d, %v", len(l.Shows), err)
	}
}

// A changed movie is read alone, unless many changed or it can't be read.
func TestRefreshChangedMovies(t *testing.T) {
	var asked []string
	plays := false
	l := useKodi(t, func(req kodiRequest) any {
		asked = append(asked, req.Method)
		var params struct{ MovieID int }
		json.Unmarshal(req.Params, &params)
		movie := func(id int) kodiItem {
			return kodiItem{"movieid": id, "playcount": 1, "uniqueid": kodiItem{"tmdb": strconv.Itoa(700 + id)}}
		}
		switch {
		case req.Method == "XBMC.GetInfoBooleans":
			return kodiItem{"Player.HasMedia": plays}
		case req.Method == "VideoLibrary.GetMovies":
			return kodiItem{"movies": []kodiItem{movie(1), movie(2)}}
		case params.MovieID > 2:
			return errors.New("Invalid params.")
		case req.Method == "VideoLibrary.GetMovieDetails":
			return kodiItem{"moviedetails": movie(params.MovieID)}
		}
		return twoShows(req)
	})
	resetStates()
	t.Cleanup(resetStates)
	l.Movies = []*uid.Movie{
		{ID: 1, UIDs: &uid.UniqueIDs{Kodi: 1, TMDB: 701}, Resume: &uid.Resume{}},
		{ID: 2, UIDs: &uid.UniqueIDs{Kodi: 2, TMDB: 702}, Resume: &uid.Resume{}},
	}
	RefreshUIDs()

	RefreshMovie(1, ActionUpdate)
	refreshPendingMovies()
	if !slices.Equal(asked, []string{"VideoLibrary.GetMovieDetails"}) || l.Pending.IsMovies.Load() || l.Running.IsAny() {
		t.Errorf("asked for one changed movie: %v", asked)
	}
	if len(l.Movies) != 2 || !playcount.GetWatchedMovieByTMDB(701) || playcount.GetWatchedMovieByTMDB(702) {
		t.Errorf("%d movies, only the first must be watched", len(l.Movies))
	}

	PlanMovieUpdate(3) // not in Kodi anymore
	refreshPendingMovies()
	if !l.Pending.IsMovies.Load() {
		t.Error("all movies must be read after a failure")
	}
	l.Pending.IsMovies.Store(false)
	asked = nil
	for id := range maxSingleMovies + 1 {
		PlanMovieUpdate(id)
	}
	refreshPendingMovies()
	if len(asked) != 0 || !l.Pending.IsMovies.Load() {
		t.Errorf("many changed, asked for %v", asked)
	}

	// A refresh waits for the end of the playback
	config.Get().LibrarySyncPlaybackEnabled, plays, asked = false, true, nil
	Refresh()
	if !l.Pending.IsOverall.Load() || slices.Contains(asked, "VideoLibrary.GetMovies") {
		t.Errorf("during a playback: planned %v, asked for %v", l.Pending.IsOverall.Load(), asked)
	}
	plays = false
	Refresh()
	if l.Pending.IsOverall.Load() || l.Pending.IsMovies.Load() || !slices.Contains(asked, "VideoLibrary.GetMovies") {
		t.Errorf("after the playback: planned %v, asked for %v", l.Pending.IsOverall.Load(), asked)
	}
}

// Kodi answers slowly while it starts or scans. The same job was started each second then.
func TestSlowKodiIsReadOnce(t *testing.T) {
	var reads atomic.Int32
	answer := make(chan struct{})
	l := useKodi(t, func(req kodiRequest) any {
		switch req.Method {
		case "VideoLibrary.GetMovies":
			reads.Add(1)
			return kodiItem{"movies": []kodiItem{}, "limits": kodiItem{"total": 0}}
		case "XBMC.GetInfoBooleans":
			<-answer
			return kodiItem{}
		}
		return "OK"
	})
	config.Get().LibrarySyncPlaybackEnabled = false
	initialized.Store(true)
	defer initialized.Store(false)

	l.Pending.IsMovies.Store(true)
	for range 3 {
		startPending(xbmc.XBMCLocalHost)
		time.Sleep(20 * time.Millisecond)
	}
	close(answer)
	for deadline := time.Now().Add(5 * time.Second); l.Pending.IsMovies.Load() || l.Running.IsAny() || isJobStarted.Load(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the job does not end")
		}
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("the movies were read %d times", n)
	}
}

type brokenTracker struct{ *fakeTracker }

func (brokenTracker) LastActivities() (*tracker.Activities, error) {
	panic("an answer nobody expected")
}

// The same answer comes after a restart too, so it must not end the program.
func TestFailedJob(t *testing.T) {
	listWorld(t)
	tracker.Register(brokenTracker{&fakeTracker{}})
	IsTrackerInitialized = false // it does not wait for the next time
	initialized.Store(true)
	defer initialized.Store(false)
	l := uid.Get()
	l.Pending.IsTracker.Store(true)
	startPending(xbmc.XBMCLocalHost)
	for deadline := time.Now().Add(5 * time.Second); isJobStarted.Load(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the job does not end")
		}
	}
	if l.Pending.IsTracker.Load() || l.Running.IsAny() {
		t.Error("the next jobs wait for the one that failed")
	}
}
