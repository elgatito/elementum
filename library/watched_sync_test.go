package library

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"
)

// TestMain opens real cache and library DBs, which the state of the sync is kept in.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "library-test")
	if err != nil {
		panic(err)
	}
	conf := &config.Configuration{Info: &xbmc.AddonInfo{Profile: dir}}
	if _, err := database.InitCacheDB(conf); err != nil {
		panic(err)
	}
	if _, err := database.InitStormDB(conf); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

const testShow, testMovie = 501, 701

// video is an item of the Kodi library: an episode of testShow, or testMovie when episode is 0.
type video struct {
	id, season, episode, playcount int
	file                           string
	tmdb                           int // testMovie if 0
}

// kodiLibrary is a Kodi with a library that keeps what is written to it.
type kodiLibrary struct {
	mu     sync.Mutex
	videos []*video
	off    bool // refuses writes, and has no items
	partly bool // does not tell the episodes, and nobody knows the movie
	writes int
}

func (k *kodiLibrary) get(season, episode int) *video {
	for _, v := range k.videos {
		if v.season == season && v.episode == episode {
			return v
		}
	}
	return nil
}

func (k *kodiLibrary) has(season, episode int) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.get(season, episode).playcount > 0
}

func (k *kodiLibrary) turn(off bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.off = off
}

func (k *kodiLibrary) set(season, episode, playcount int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.get(season, episode).playcount = playcount
}

func (k *kodiLibrary) answer(req kodiRequest) any {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.off {
		return nil
	}
	list := []kodiItem{}
	var p struct {
		EpisodeID, MovieID int
		Playcount          *int
	}
	json.Unmarshal(req.Params, &p)
	switch req.Method {
	case "VideoLibrary.GetTVShows":
		return kodiItem{"tvshows": []kodiItem{{"tvshowid": 1, "uniqueid": kodiItem{"tmdb": fmt.Sprint(testShow)}}}}
	case "VideoLibrary.GetSeasons":
		return kodiItem{"seasons": []kodiItem{{"seasonid": 1, "tvshowid": 1, "season": 1}}}
	case "VideoLibrary.GetEpisodes":
		if k.partly {
			return nil
		}
		for _, v := range k.videos {
			if v.episode != 0 {
				list = append(list, kodiItem{"episodeid": v.id, "tvshowid": 1, "season": v.season, "episode": v.episode, "playcount": v.playcount, "file": v.file})
			}
		}
		return kodiItem{"episodes": list}
	case "VideoLibrary.GetMovies":
		for _, v := range k.videos {
			if v.episode == 0 {
				id := fmt.Sprint(cmp.Or(v.tmdb, testMovie))
				if k.partly {
					id = ""
				}
				list = append(list, kodiItem{"movieid": v.id, "playcount": v.playcount, "file": v.file, "uniqueid": kodiItem{"tmdb": id}})
			}
		}
		return kodiItem{"movies": list}
	case "VideoLibrary.SetEpisodeDetails", "VideoLibrary.SetMovieDetails":
		for _, v := range k.videos {
			if p.Playcount != nil && v.id == p.EpisodeID+p.MovieID && (v.episode == 0) == (p.MovieID != 0) {
				v.playcount = *p.Playcount
				k.writes++
			}
		}
		return "OK"
	case "VideoLibrary.SetSeasonDetails":
		return nil // Kodi rejects a play count of a season
	}
	return "OK" // also for SetTVShowDetails, which ignores the play count
}

// watchTracker is a tracker that keeps the watched episodes of testShow and the watched testMovie.
type watchTracker struct {
	*fakeTracker
	mu       sync.Mutex
	watched  map[[2]int]time.Time // season and episode, both 0 for the movie
	changed  time.Time
	fails    bool
	refuses  bool // takes requests, but does not know the items
	isEmpty  bool // answers with nothing at all
	adds     int  // plays added by Elementum
	requests int  // to change something
}

func (w *watchTracker) LastActivities() (*tracker.Activities, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	a := tracker.NewActivities()
	a.Set(w.changed, tracker.MoviesWatched, tracker.EpisodesWatched)
	return a, nil
}

func (w *watchTracker) Watched(t tracker.MediaType, _ bool) ([]*tracker.WatchedItem, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fails {
		return nil, errors.New("offline")
	}
	if w.isEmpty {
		return nil, nil
	}
	// Another movie and another show, as an empty list is not trusted
	if t == tracker.MovieType {
		ret := []*tracker.WatchedItem{{Item: tracker.Item{Type: t, IDs: tracker.IDs{TMDB: 9}}, Plays: 1}}
		if at, ok := w.watched[[2]int{}]; ok {
			ret = append(ret, &tracker.WatchedItem{Item: tracker.Item{Type: t, IDs: tracker.IDs{TMDB: testMovie}}, Plays: 1, LastWatchedAt: at})
		}
		return ret, nil
	}
	show := &tracker.WatchedItem{Item: tracker.Item{Type: t, IDs: tracker.IDs{TMDB: testShow}}}
	for k, at := range w.watched {
		if k[1] != 0 {
			show.Episodes = append(show.Episodes, tracker.WatchedEpisode{Season: k[0], Number: k[1], Plays: 1, LastWatchedAt: at})
		}
	}
	ret := []*tracker.WatchedItem{{Item: tracker.Item{Type: t, IDs: tracker.IDs{TMDB: 9}}, Episodes: []tracker.WatchedEpisode{{Season: 1, Number: 1, Plays: 1}}}}
	if len(show.Episodes) > 0 {
		ret = append(ret, show)
	}
	return ret, nil
}

func (w *watchTracker) SetWatched(items []*tracker.WatchedItem, watched bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fails {
		return errors.New("offline")
	}
	w.requests++
	for _, i := range items {
		if w.refuses || (i.IDs.TMDB != testShow && i.IDs.TMDB != testMovie) {
			continue
		}
		for n := range 20 {
			k := [2]int{i.Season, n}
			if i.Type == tracker.SeasonType || k[1] == i.Episode {
				if watched {
					w.watched[k] = time.Now()
					w.adds++
				} else {
					delete(w.watched, k)
				}
			}
		}
	}
	w.changed = time.Now()
	return nil
}

func (w *watchTracker) has(season, episode int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.watched[[2]int{season, episode}]
	return ok
}

// set is a change the user makes on the website of the tracker.
func (w *watchTracker) set(season, episode int, watched bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.watched, [2]int{season, episode})
	if watched {
		w.watched[[2]int{season, episode}] = time.Now()
	}
	w.changed = time.Now()
}

// watchedWorld has two episodes and a movie in the Kodi library, watched there and on the tracker, and synchronized.
func watchedWorld(t *testing.T) (*kodiLibrary, *watchTracker) {
	k := &kodiLibrary{videos: []*video{{1, 1, 1, 1, "e1.strm", 0}, {2, 1, 2, 1, "e2.strm", 0}, {1, 0, 0, 1, "m.strm", 0}}}
	useKodi(t, k.answer)
	long := time.Now().Add(-24 * time.Hour)
	w := &watchTracker{fakeTracker: &fakeTracker{}, changed: long, watched: map[[2]int]time.Time{{1, 1}: long, {1, 2}: long, {}: long}}
	tracker.Register(w)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(rw, `{"id": %d, "name": "Show", "season_number": 1, "seasons": [{"season_number": 1, "episode_count": 2, "air_date": "2000-01-01"}],
			"episodes": [{"id": 1, "season_number": 1, "episode_number": 1, "air_date": "2000-01-01"}, {"id": 2, "season_number": 1, "episode_number": 2, "air_date": "2000-01-01"},
			{"id": 3, "season_number": 1, "episode_number": 3, "air_date": "2999-01-01"}]}`, testShow)
	}))
	oldEndpoint := reqapi.TMDBAPI.Endpoint
	reqapi.TMDBAPI.Endpoint = srv.URL
	c := config.Get()
	c.TrackerProvider, c.LibraryPath = "faketest", t.TempDir()
	os.Mkdir(MoviesLibraryPath(), 0755)
	os.Mkdir(ShowsLibraryPath(), 0755)
	c.TraktSyncEnabled, c.TraktSyncPlaybackEnabled, c.TraktSyncWatched, c.TraktSyncWatchedBack = true, true, true, true
	tracker.ClearState("faketest")
	IsTrackerInitialized, lastTrackerSync = false, time.Time{}
	resetStates()
	oldDelay := kodiConfirmDelay
	kodiConfirmDelay = 20 * time.Millisecond
	t.Cleanup(func() {
		time.Sleep(3 * kodiConfirmDelay) // for the reads that are still planned
		kodiConfirmDelay = oldDelay
		resetStates()
		reqapi.TMDBAPI.Endpoint = oldEndpoint
		srv.Close()
		IsTrackerInitialized = false
	})
	syncAll(t)
	for _, e := range [][2]int{{1, 1}, {1, 2}, {0, 0}} {
		if !k.has(e[0], e[1]) || !w.has(e[0], e[1]) {
			t.Fatalf("the first sync changed %v", e)
		}
	}
	k.writes, w.adds, w.requests = 0, 0, 0
	return k, w
}

// syncAll reads the Kodi library and synchronizes with the tracker, as Elementum does after its start.
func syncAll(t *testing.T) {
	t.Helper()
	Refresh()
	syncTracker(t)
}

func syncTracker(t *testing.T) {
	t.Helper()
	lastTrackerSync = time.Time{}
	if err := RefreshTracker(); err != nil {
		t.Log(err)
	}
}

// confirm waits until a change in Kodi counts, and reads what was planned.
func confirm(t *testing.T) {
	t.Helper()
	time.Sleep(3 * kodiConfirmDelay)
	RefreshMovies()
	RefreshEpisodes()
	syncTracker(t)
}

func resetStates() {
	database.GetStormDB().Drop(&database.WatchedItem{})
	cache.NewDBStore().Delete(cache.LibraryKodiWatchedKey)
	restart()
}

// restart leaves only what is stored.
func restart() {
	states.mu.Lock()
	defer states.mu.Unlock()
	states.items = nil
}

func isWatched(season, episode int) bool {
	if episode == 0 {
		return bool(playcount.GetWatchedMovieByTMDB(testMovie))
	}
	return bool(playcount.GetWatchedEpisodeByTMDB(testShow, season, episode))
}

// expect checks where an episode is watched, the movie is 0, 0.
func expect(t *testing.T, k *kodiLibrary, w *watchTracker, season, episode int, watched bool) {
	t.Helper()
	inElementum := isWatched(season, episode)
	if inKodi, onTracker := k.has(season, episode), w.has(season, episode); inElementum != watched || inKodi != watched || onTracker != watched {
		t.Errorf("S%dE%d watched in Elementum %v, in Kodi %v, on the tracker %v; want %v", season, episode, inElementum, inKodi, onTracker, watched)
	}
}

func expectAll(t *testing.T, k *kodiLibrary, w *watchTracker, watched bool) {
	t.Helper()
	expect(t, k, w, 1, 1, watched)
	expect(t, k, w, 1, 2, watched)
	expect(t, k, w, 0, 0, watched)
}

// What is unwatched on the tracker becomes unwatched in Kodi, also if Kodi is off at that time and Elementum
// restarts in between. Kodi's old state must not come back to the tracker.
func TestUnwatchedOnTracker(t *testing.T) {
	for _, isKodiOff := range []bool{false, true} {
		t.Run(fmt.Sprintf("Kodi off %v", isKodiOff), func(t *testing.T) {
			k, w := watchedWorld(t)
			k.turn(isKodiOff)
			for _, e := range [][2]int{{1, 1}, {1, 2}, {0, 0}} {
				w.set(e[0], e[1], false)
			}
			syncTracker(t)
			if isKodiOff {
				restart()
				uid.Get().Shows, uid.Get().Movies = nil, nil
				k.turn(false)
			}
			syncAll(t)
			syncAll(t)
			expectAll(t, k, w, false)
			if w.adds != 0 {
				t.Errorf("%d plays were added on the tracker", w.adds)
			}
			w.set(1, 1, true)
			syncAll(t)
			expect(t, k, w, 1, 1, true)
			expect(t, k, w, 1, 2, false)
		})
	}
}

// The copy of the Kodi library in memory can be older than what was written to Kodi. It must not count as seen there,
// else the next read looks like a change made by the user.
func TestOldCopyOfKodi(t *testing.T) {
	k, w := watchedWorld(t)
	for _, v := range append(kodiEpisodes(), kodiMovies()...) {
		v.uids.Playcount = 0
	}
	k.turn(true)
	for _, e := range [][2]int{{1, 1}, {1, 2}, {0, 0}} {
		w.set(e[0], e[1], false)
	}
	syncTracker(t)
	k.turn(false)
	Refresh()
	confirm(t)
	expectAll(t, k, w, false)
	if w.adds != 0 {
		t.Errorf("%d plays were added on the tracker", w.adds)
	}
}

// What the user changes in Kodi gets to the tracker once it lasts, and only once.
func TestChangedInKodi(t *testing.T) {
	k, w := watchedWorld(t)
	k.set(1, 1, 0)
	k.set(0, 0, 0)
	PlanShowUpdate(1)
	RefreshEpisodes()
	RefreshMovies()
	if !w.has(1, 1) || !w.has(0, 0) || !isWatched(1, 1) {
		t.Error("a change in Kodi counted at once")
	}
	confirm(t)
	expect(t, k, w, 1, 1, false)
	expect(t, k, w, 1, 2, true)
	expect(t, k, w, 0, 0, false)

	k.set(1, 1, 1)
	PlanShowUpdate(1)
	RefreshEpisodes()
	confirm(t)
	syncAll(t)
	expect(t, k, w, 1, 1, true)
	if w.adds != 1 || k.writes != 0 {
		t.Errorf("%d plays added on the tracker, want 1; %d writes to Kodi, want 0", w.adds, k.writes)
	}
}

// A refresh that could not read or identify everything must not hide what the user changes next.
func TestChangedAfterPartOfLibrary(t *testing.T) {
	k, w := watchedWorld(t)
	k.partly = true
	Refresh()
	k.partly = false
	k.set(1, 1, 0)
	k.set(0, 0, 0)
	Refresh()
	confirm(t)
	expect(t, k, w, 1, 1, false)
	expect(t, k, w, 1, 2, true)
	expect(t, k, w, 0, 0, false)
}

// What a new item needs from the tracker is asked for again if the sync failed.
func TestAddedToKodiIsNotForgotten(t *testing.T) {
	_, w := watchedWorld(t)
	for _, fails := range []bool{true, false} {
		w.fails = fails
		w.set(1, 1, true)
		isKodiAdded.Store(true)
		syncTracker(t)
		if isKodiAdded.Load() != fails {
			t.Errorf("after a sync that failed %v: waiting %v", fails, !fails)
		}
	}
	isKodiAdded.Store(false)
}

// Kodi can lose a state for a moment, and gives an item it refreshes a new ID. Neither is a change made by the user.
func TestKodiMaintenance(t *testing.T) {
	for name, change := range map[string]func(k *kodiLibrary){
		"state lost for a moment": func(k *kodiLibrary) {
			for _, playcount := range []int{0, 1} {
				k.set(1, 1, playcount)
				PlanShowUpdate(1)
				RefreshEpisodes()
			}
		},
		"items added again": func(k *kodiLibrary) {
			for i, v := range k.videos {
				v.id, v.playcount = 100+i, 0
			}
		},
		"item added again with its old ID": func(k *kodiLibrary) {
			k.set(1, 1, 0)
			ForgetKodi(EpisodeType, k.videos[0].id)
		},
		"new library with the same IDs": func(k *kodiLibrary) {
			for i := range 5 {
				k.videos = append(k.videos, &video{10 + i, 0, 0, 1, fmt.Sprintf("m%d.strm", i), 800 + i})
			}
			RefreshMovies()
			for _, v := range k.videos {
				v.playcount = 0
			}
			RefreshMovies()
		},
	} {
		t.Run(name, func(t *testing.T) {
			k, w := watchedWorld(t)
			change(k)
			RefreshShows()
			confirm(t)
			syncAll(t)
			expectAll(t, k, w, true)
			if w.adds != 0 {
				t.Errorf("%d plays were added on the tracker", w.adds)
			}
		})
	}
}

func TestIsNewLibrary(t *testing.T) {
	for _, c := range []struct {
		titles, each, seen int
		want               bool
	}{
		{1, 300, 300, false}, // a whole show
		{2, 1, 2, false},
		{5, 1, 100, false},
		{5, 20, 100, true},
	} {
		s := watchedStates{kodi: map[string]bool{"0_1_f": true}, doubts: map[string]doubt{"0_1_f": {isLost: true}}}
		for i := range c.seen {
			key := fmt.Sprintf("%d_%d_f", EpisodeType, i)
			s.kodi[key] = true
			if i < c.titles*c.each {
				s.doubts[key] = doubt{watchedKey: watchedKey{EpisodeType, i % c.titles, 1, i}, isLost: true}
			}
		}
		if got := s.isNewLibrary(); got != c.want {
			t.Errorf("%d of %d lost in %d titles: got %v, want %v", c.titles*c.each, c.seen, c.titles, got, c.want)
		}
	}
}

// A change made in Elementum gets to Kodi at once, also for a whole season, and is undone by a later one in Kodi.
func TestChangedInElementum(t *testing.T) {
	k, w := watchedWorld(t)
	k.videos = append(k.videos, &video{3, 1, 3, 0, "e3.strm", 0}) // not aired yet
	RefreshShows()
	item := tracker.Item{Type: tracker.SeasonType, IDs: tracker.IDs{TMDB: testShow}, Season: 1}
	for _, watched := range []bool{false, true} {
		if err := SetWatched(item, watched); err != nil {
			t.Fatal(err)
		}
		count := 0
		if watched {
			count = 1
		}
		KodiWatchedSetter(item)(xbmc.XBMCLocalHost, count)
		expect(t, k, w, 1, 1, watched)
		expect(t, k, w, 1, 2, watched)
		if k.has(1, 3) || isWatched(1, 3) {
			t.Error("an episode was marked before it aired")
		}
	}
	// Before the tracker was asked again
	k.set(1, 1, 0)
	PlanShowUpdate(1)
	RefreshEpisodes()
	confirm(t)
	syncAll(t)
	expect(t, k, w, 1, 1, false)
	expect(t, k, w, 1, 2, true)
}

// A tracker that was down gets the state later. One that does not know the video is not asked again and again, and
// does not unmark it.
func TestTrackerNotFollowing(t *testing.T) {
	k, w := watchedWorld(t)
	w.fails = true
	Played(tracker.Item{Type: tracker.EpisodeType, IDs: tracker.IDs{TMDB: testShow}, Season: 1, Episode: 5}, false)
	syncTracker(t)
	if w.has(1, 5) || !isWatched(1, 5) {
		t.Fatal("the episode must be watched only in Elementum")
	}
	w.fails, w.refuses = false, true
	for range 3 {
		syncTracker(t)
	}
	if w.requests != 1 || !isWatched(1, 5) {
		t.Errorf("sent %d times, want 1; watched in Elementum: %v", w.requests, isWatched(1, 5))
	}
	expectAll(t, k, w, true)
}

// A scrobble marks the video itself. It is sent only if the tracker does not show it for a while.
func TestScrobbled(t *testing.T) {
	_, w := watchedWorld(t)
	episode := func(n int) tracker.Item {
		return tracker.Item{Type: tracker.EpisodeType, IDs: tracker.IDs{TMDB: testShow}, Season: 1, Episode: n}
	}
	Played(episode(5), true)
	Played(episode(6), true)
	w.set(1, 5, true)
	syncTracker(t)
	if w.adds != 0 {
		t.Fatalf("%d plays added after a scrobble", w.adds)
	}
	states.mu.Lock()
	for _, n := range []int{5, 6} {
		i := states.items[watchedKey{EpisodeType, testShow, 1, n}]
		i.ChangedAt = i.ChangedAt.Add(-2 * scrobbleDelay)
	}
	states.mu.Unlock()
	syncTracker(t)
	syncTracker(t)
	if w.adds != 1 || !w.has(1, 6) {
		t.Errorf("%d plays added, want 1 for the lost scrobble", w.adds)
	}
}

// Another account unmarks nothing, and gets only what is watched in the Kodi library.
func TestAnotherAccount(t *testing.T) {
	k, w := watchedWorld(t)
	w.set(3, 3, true)
	syncTracker(t)
	tracker.ClearState("faketest")
	w.watched = map[[2]int]time.Time{{1, 7}: time.Now()}
	syncAll(t)
	expectAll(t, k, w, true)
	if w.has(3, 3) || isWatched(3, 3) || !isWatched(1, 7) {
		t.Error("the accounts got mixed up")
	}
}

// A tracker that suddenly has nothing at all rather failed, and must not unmark everything.
func TestEmptyTracker(t *testing.T) {
	k, w := watchedWorld(t)
	w.isEmpty = true
	w.set(1, 1, false)
	syncAll(t)
	if !k.has(1, 1) || !k.has(0, 0) || !isWatched(1, 1) || !isWatched(0, 0) {
		t.Error("an empty answer of the tracker unmarked videos")
	}
}

// Without the sync back the tracker is left alone, and keeps the user's changes in Kodi.
func TestNoSyncBack(t *testing.T) {
	k, w := watchedWorld(t)
	config.Get().TraktSyncWatchedBack = false
	k.set(1, 1, 0)
	PlanShowUpdate(1)
	RefreshEpisodes()
	confirm(t)
	w.set(1, 2, false)
	syncAll(t)
	if k.has(1, 1) || !w.has(1, 1) || k.has(1, 2) {
		t.Errorf("Kodi %v %v, tracker %v", k.has(1, 1), k.has(1, 2), w.watched)
	}
	w.set(1, 1, true)
	syncAll(t)
	expect(t, k, w, 1, 1, true)
}

// A season or a show is not watched if one of its episodes is not, whatever the tracker or Kodi say.
func TestParentsOfUnwatchedEpisode(t *testing.T) {
	watchedWorld(t)
	if !playcount.GetWatchedShowByTMDB(testShow) || !playcount.GetWatchedSeasonByTMDB(testShow, 1) {
		t.Fatal("the show is not watched")
	}
	states.set([]watchedKey{{EpisodeType, testShow, 1, 2}}, false, notSent)
	RefreshUIDs()
	if bool(playcount.GetWatchedShowByTMDB(testShow) || playcount.GetWatchedSeasonByTMDB(testShow, 1)) || !isWatched(1, 1) {
		t.Error("want the first episode watched, and neither the season nor the show")
	}
}

// Kodi's own numbers of movies, shows and episodes overlap.
func TestUIDsOfKodiType(t *testing.T) {
	watchedWorld(t)
	for mediaType, want := range map[uid.MediaItemType]int{uid.MovieType: testMovie, uid.ShowType: testShow} {
		if u := uid.GetUIDsFromKodi(1, mediaType); u == nil || u.TMDB != want {
			t.Errorf("type %d: got %+v, want TMDB %d", mediaType, u, want)
		}
	}
}
