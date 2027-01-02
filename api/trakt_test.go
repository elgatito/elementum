package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"
)

type kodiItem struct {
	Label      string                  `json:"label"`
	Path       string                  `json:"path"`
	Menu       [][]string              `json:"context_menu"`
	Info       xbmc.ListItemInfo       `json:"info"`
	Properties xbmc.ListItemProperties `json:"properties"`
}

// menuPaths are the plugin paths of the context menu, without the plugin's name.
func (i kodiItem) menuPaths() (ret []string) {
	for _, m := range i.Menu {
		_, path, _ := strings.Cut(strings.TrimSuffix(m[1], ")"), "plugin://test")
		ret = append(ret, path)
	}
	return
}

func labels(items []kodiItem) (ret []string) {
	for _, i := range items {
		ret = append(ret, i.Label)
	}
	return
}

// stubKodi sets up a Kodi that asks for lists, with Trakt as its tracker, and answers for Trakt with h. TMDB knows nothing,
// so the items show what Trakt sent. The returned function opens a page.
func stubKodi(t *testing.T, h http.HandlerFunc) func(path string) []kodiItem {
	t.Helper()
	conf := &config.Configuration{Info: &xbmc.AddonInfo{Profile: t.TempDir()}}
	if _, err := database.InitCacheDB(conf); err != nil {
		t.Fatal(err)
	}
	if _, err := database.InitStormDB(conf); err != nil {
		t.Fatal(err)
	}
	cfg := config.Get()
	oldConfig, oldTrakt, oldTMDB := *cfg, reqapi.TraktAPI.Endpoint, reqapi.TMDBAPI.Endpoint
	oldHost, oldPort, oldExPort := xbmc.XBMCLocalHost, xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort
	srv, none := httptest.NewServer(h), httptest.NewServer(http.NotFoundHandler())
	reqapi.TraktAPI.Endpoint, reqapi.TMDBAPI.Endpoint = srv.URL, none.URL
	port := none.URL[strings.LastIndex(none.URL, ":")+1:]
	xbmc.XBMCLocalHost, xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort = &xbmc.XBMCHost{Host: "127.0.0.1"}, port, port // not a Kodi: hangs up at once
	cfg.Info, cfg.Platform = &xbmc.AddonInfo{ID: "test"}, &xbmc.Platform{Kodi: 21}
	cfg.TraktToken, cfg.TrackerProvider, cfg.TraktSyncEnabled, cfg.ResultsPerPage, cfg.Language = "t", "trakt", true, 3, "en"
	cfg.TraktCalendarsDateFormat, cfg.TraktProgressDateFormat = "yyyy-mm-dd", "yyyy-mm-dd"
	tracker.Register(trakt.NewProvider())
	oldDelay := nextPage.delay
	nextPage.delay = time.Hour // only the tests of the next page load it
	t.Cleanup(func() {
		nextPage.halt()
		nextPage.delay = oldDelay
		srv.Close()
		none.Close()
		config.Update(func(c *config.Configuration) { *c = oldConfig }) // a connection opened in the background still reads the other one
		reqapi.TraktAPI.Endpoint, reqapi.TMDBAPI.Endpoint = oldTrakt, oldTMDB
		xbmc.XBMCLocalHost, xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort = oldHost, oldPort, oldExPort
	})
	routes := Routes(nil, nil)
	return func(path string) []kodiItem {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = "127.0.0.1:1"
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		var view struct{ Items []kodiItem }
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: status %d, %v: %s", path, w.Code, err, w.Body)
		}
		return view.Items
	}
}

// traktList answers with n entries, made by entry from their number.
func traktList(w http.ResponseWriter, n int, entry func(i int) string) {
	var entries []string
	for i := 1; i <= n; i++ {
		entries = append(entries, entry(i))
	}
	fmt.Fprint(w, "["+strings.Join(entries, ",")+"]")
}

func movieJSON(i int) string {
	return fmt.Sprintf(`{"title": "M%d", "year": 2000, "released": "2999-01-%02d", "ids": {"trakt": %d, "tmdb": %d}}`, i, i, 700+i, 700+i)
}

// After a start nothing has told yet that the login works, and Trakt refuses the account's own calendars without it.
func TestMyCalendarHasLogin(t *testing.T) {
	open := stubKodi(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/last_activities"):
			fmt.Fprint(w, `{}`)
		case r.Header.Get("Authorization") == "":
			w.WriteHeader(http.StatusUnauthorized)
		case strings.HasSuffix(r.URL.Path, "/movies"):
			traktList(w, 1, func(i int) string { return `{"movie": ` + movieJSON(i+20) + `}` })
		default:
			traktList(w, 1, func(i int) string {
				return `{"first_aired": "2999-01-01T00:00:00Z", "episode": ` + episodeJSON(1, i, 1) + `, "show": ` + movieJSON(i+50) + `}`
			})
		}
	})
	for _, path := range []string{"/movies/trakt/calendars/movies", "/shows/trakt/calendars/shows"} {
		config.Get().TraktAuthorized = false
		if items := open(path); len(items) != 1 {
			t.Errorf("%s: %v", path, labels(items))
		}
	}
}

// After a change all pages of a calendar are read again: with one of them old, movies would be missing or shown twice.
func TestMyCalendarPagesAfterChange(t *testing.T) {
	var changed atomic.Int64
	var pages [3]atomic.Int32
	open := stubKodi(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/last_activities") {
			fmt.Fprintf(w, `{"movies": {"watchlisted_at": "%s"}}`, time.Unix(changed.Load(), 0).UTC().Format(time.RFC3339))
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		pages[page].Add(1)
		w.Header().Set("X-Pagination-Item-Count", "6")
		traktList(w, 3, func(i int) string { return `{"movie": ` + movieJSON(i+20) + `}` })
	})
	for want := int32(1); want <= 2; want++ {
		changed.Store(int64(want))
		for range 2 {
			open("/movies/trakt/calendars/movies")
			open("/movies/trakt/calendars/movies?page=2")
		}
		if first, second := pages[1].Load(), pages[2].Load(); first != want || second != want {
			t.Errorf("after %d changes page 1 was read %d times and page 2 %d times", want, first, second)
		}
	}
}

// A watched show has nothing left to watch, also if TMDB knows episodes that are not aired yet.
func TestUnwatchedEpisodesOfTraktShow(t *testing.T) {
	open := stubKodi(t, func(w http.ResponseWriter, _ *http.Request) {
		traktList(w, 1, func(int) string { return `{"show": {"title": "S", "ids": {"trakt": 810, "tmdb": 810}}}` })
	})
	tmdb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id": 810, "number_of_episodes": 10, "last_episode_to_air": {"season_number": 1, "episode_number": 6},
			"seasons": [{"season_number": 1, "episode_count": 10, "air_date": "2020-01-01"}]}`)
	}))
	defer tmdb.Close()
	reqapi.TMDBAPI.Endpoint = tmdb.URL
	c := config.Get()
	c.ForceUseTrakt, c.ShowUnwatchedEpisodesNumber, c.ShowUnairedEpisodes = true, true, false
	playcount.Set(playcount.ShowType, true, 810)
	defer playcount.Set(playcount.ShowType, false, 810)

	items := open("/shows/trakt/watchlist")
	if len(items) != 1 {
		t.Fatalf("%d items", len(items))
	}
	if p := items[0].Properties; p.TotalEpisodes != "6" || p.WatchedEpisodes != "6" || p.UnWatchedEpisodes != "0" {
		t.Errorf("%+v", p)
	}
}

// A list of shows that is in the menu of shows can be removed from it.
func TestPinnedTraktLists(t *testing.T) {
	open := stubKodi(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/users/me/lists") {
			traktList(w, 1, func(int) string {
				return `{"name": "L", "ids": {"trakt": 5}, "user": {"username": "me", "ids": {"slug": "me"}}}`
			})
			return
		}
		fmt.Fprint(w, "[]")
	})
	c := config.Get()
	c.TraktUsername, c.TraktAuthorized = "me", true
	for menu, pages := range map[*Menu]string{&MovieMenu: "movies", &TVMenu: "shows"} {
		old := menu.AddItems
		t.Cleanup(func() { menu.AddItems = old })
		for _, action := range []string{"add", "remove"} {
			menu.AddItems = nil
			if action == "remove" {
				menu.AddItems = []*MenuItem{{Name: "L", Link: "plugin://test/" + pages + "/trakt/lists/me/5"}}
			}
			items := open("/" + pages + "/trakt/lists/")
			if len(items) != 1 || !strings.Contains(items[0].menuPaths()[0], "/"+action+"?") {
				t.Errorf("%s, want %q: %+v", pages, action, items)
			}
		}
		menu.AddItems = nil
	}
}

func TestTraktMoviePages(t *testing.T) {
	open := stubKodi(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/last_activities"):
			fmt.Fprint(w, `{}`)
		case r.URL.Path == "/movies/anticipated":
			w.WriteHeader(http.StatusInternalServerError)
		case strings.HasPrefix(r.URL.Path, "/movies/"): // a chart: Trakt sends only the page
			w.Header().Set("X-Pagination-Item-Count", "7")
			traktList(w, 3, func(i int) string { return `{"movie": ` + movieJSON(i) + `}` })
		default: // whole lists
			traktList(w, 5, func(i int) string {
				return fmt.Sprintf(`{"last_watched_at": "2026-01-%02dT00:00:00Z", "listed_at": "2026-01-%02dT00:00:00Z", "movie": %s}`, 20-i, 20-i, movieJSON(i))
			})
		}
	})
	next := "LOCALIZE[30415];;"
	for path, want := range map[string][]string{
		"/movies/trakt/watchlist":          {"M1", "M2", "M3", next + "2"},
		"/movies/trakt/watchlist?page=2":   {"M4", "M5"},
		"/movies/tracker/watchlist":        {"M1", "M2", "M3", next + "2"},
		"/movies/trakt/history":            {"M1", "M2", "M3", next + "2"},
		"/movies/trakt/history?page=2":     {"M4", "M5"},
		"/movies/trakt/history?page=9":     nil,
		"/movies/trakt/trending?page=2":    {"M1", "M2", "M3", next + "3"},
		"/movies/trakt/trending?page=3":    {"M1", "M2", "M3"},
		"/movies/trakt/anticipated?page=1": nil, // an error still gives Kodi a page
	} {
		items := open(path)
		got := labels(items)
		if n := len(got); n > 0 && strings.HasPrefix(want[len(want)-1], next) && !strings.Contains(items[n-1].Path, "?page=") {
			t.Errorf("%s: the next page opens %s", path, items[n-1].Path)
		}
		for n := range got { // the label is translated already
			if strings.Contains(items[n].Path, "?page=") {
				got[n] = next + items[n].Path[strings.Index(items[n].Path, "?page=")+6:]
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

// The menu offers the opposite of the state the movie is in.
func TestMovieMenu(t *testing.T) {
	open := stubKodi(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/last_activities") {
			fmt.Fprint(w, `{}`)
			return
		}
		traktList(w, 2, func(i int) string { return `{"movie": ` + movieJSON(i+10) + `}` })
	})
	const id = 712 // the second one: in the library, on both lists and watched
	if err := database.GetStormDB().Save(&database.LibraryItem{Key: database.LibraryItemKey(library.MovieType, id), ID: id, MediaType: library.MovieType, State: library.StateActive}); err != nil {
		t.Fatal(err)
	}
	uid.SetInContainer(uid.WatchlistedMoviesContainer, uid.MovieType, id, true)
	uid.SetInContainer(uid.CollectedMoviesContainer, uid.MovieType, id, true)
	playcount.Set(playcount.MovieType, true, id)
	t.Cleanup(func() {
		uid.SetInContainer(uid.WatchlistedMoviesContainer, uid.MovieType, id, false)
		uid.SetInContainer(uid.CollectedMoviesContainer, uid.MovieType, id, false)
		playcount.Set(playcount.MovieType, false, id)
	})

	items := open("/movies/trakt/collected")
	if len(items) != 2 {
		t.Fatalf("items: %v", labels(items))
	}
	if items[0].Path != "plugin://test/movie/711/links/M11%20%282000%29" {
		t.Errorf("path: %s", items[0].Path)
	}
	for n, want := range [][]string{
		{"/movie/711/play/M11%20%282000%29", "/library/movie/add/711", "/movies/", "/movie/711/watched", "/movie/711/watchlist/add", "/movie/711/collection/add", "/setviewmode/movies"},
		{"/movie/712/play/M12%20%282000%29", "/library/movie/add/712?force=true", "/library/movie/remove/712", "/movies/", "/movie/712/unwatched", "/movie/712/watchlist/remove", "/movie/712/collection/remove", "/setviewmode/movies"},
	} {
		if got := items[n].menuPaths(); !slices.Equal(got, want) {
			t.Errorf("menu of %s:\n%v, want\n%v", items[n].Label, got, want)
		}
	}
}

func episodeJSON(season, number, days int) string {
	return fmt.Sprintf(`{"season": %d, "number": %d, "title": "E%d", "first_aired": "%s", "ids": {"trakt": 1}}`,
		season, number, number, time.Now().UTC().AddDate(0, 0, days).Format(time.RFC3339))
}

// Calendars start today, keep their order and can leave out what was watched.
func TestCalendars(t *testing.T) {
	open := stubKodi(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/last_activities"):
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/movies"):
			traktList(w, 3, func(i int) string { return `{"movie": ` + movieJSON(i+20) + `}` })
		case strings.HasSuffix(r.URL.Path, "/dvd"): // the day of the release on DVD counts, not the one in cinemas
			fmt.Fprintf(w, `[{"released": "2001-01-01", "movie": %s}, {"released": "2999-02-02", "movie": %s}]`, movieJSON(24), movieJSON(25))
		default:
			show := `"show": {"title": "S", "ids": {"trakt": 800, "tmdb": 800}}`
			fmt.Fprintf(w, `[{"episode": %s, %s}, {"episode": %s, %s}, {"episode": %s, %s}]`,
				episodeJSON(2, 1, -3), show, episodeJSON(2, 5, 3), show, episodeJSON(2, 6, 10), show)
		}
	})
	playcount.Set(playcount.MovieType, true, 722)
	playcount.Set(playcount.EpisodeType, true, 800, 2, 5)
	t.Cleanup(func() {
		playcount.Set(playcount.MovieType, false, 722)
		playcount.Set(playcount.EpisodeType, false, 800, 2, 5)
	})
	day := func(days int) string { return time.Now().UTC().AddDate(0, 0, days).Format(time.DateOnly) }
	fifth, sixth := day(3)+" | [B]S[/B] - [I]2x05 E5[/I]", day(10)+" | [B]S[/B] - [I]2x06 E6[/I]"
	m1, m2, m3 := "2999-01-21 | [B]M21[/B]", "2999-01-22 | [B]M22[/B]", "2999-01-23 | [B]M23[/B]"

	for _, c := range []struct {
		hide bool
		path string
		want []string
	}{
		{false, "/movies/trakt/calendars/movies", []string{m1, m2, m3}},
		{true, "/movies/trakt/calendars/movies", []string{m1, m3}},
		{false, "/movies/trakt/calendars/releases", []string{"2999-02-02 | [B]M25[/B]"}},
		{false, "/shows/trakt/calendars/shows", []string{fifth, sixth}},
		{true, "/shows/trakt/calendars/shows", []string{sixth}},
	} {
		config.Get().TraktCalendarsHideWatched = c.hide
		if got := labels(open(c.path)); !slices.Equal(got, c.want) {
			t.Errorf("%s, without watched %v: %v, want %v", c.path, c.hide, got, c.want)
		}
	}

	config.Get().TraktCalendarsHideWatched = false
	if got := open("/movies/trakt/calendars/releases")[0].Info; got.Date != "2999-02-02" || got.Premiered != "2999-01-25" {
		t.Errorf("DVD calendar: date %s, premiered %s", got.Date, got.Premiered)
	}
	items := open("/shows/trakt/calendars/shows")
	if items[0].Path != "plugin://test/search?q=S+S02E05" {
		t.Errorf("path: %s", items[0].Path)
	}
	want := []string{"/library/show/add/800", "/shows/", "/show/800/season/2/episode/5/unwatched", "/show/800/watchlist/add", "/show/800/collection/add", "/show/800/seasons", "/setviewmode/episodes"}
	if got := items[0].menuPaths(); !slices.Equal(got, want) {
		t.Errorf("menu:\n%v, want\n%v", got, want)
	}
}

// The day is the one where the show airs, and an episode without a date has none in its label.
func TestListedEpisodeDay(t *testing.T) {
	stubKodi(t, func(http.ResponseWriter, *http.Request) {})
	show := &trakt.Show{Object: trakt.Object{Title: "S", IDs: &trakt.IDs{}}, Airs: &trakt.Airs{Timezone: "America/New_York"}}
	for firstAired, want := range map[string][2]string{
		"2025-01-10T02:00:00.000Z": {"2025-01-09", "09.01.2025 | [B]S[/B] - [I]1x02 E[/I]"},
		"":                         {"", "[B]S[/B] - [I]1x02 E[/I]"},
	} {
		epi := &trakt.Episode{Title: "E", Season: 1, Number: 2, FirstAired: firstAired, IDs: &trakt.IDs{}}
		item := newListedEpisode(show, epi).listItem("02.01.2006", "none", "none", "none", "none")
		if i := item.Info; item.Label != want[1] || i.Date != want[0] || i.Aired != want[0] || i.Premiered != want[0] {
			t.Errorf("aired %q: %q, date %q, aired %q, premiered %q", firstAired, item.Label, i.Date, i.Aired, i.Premiered)
		}
	}
}

func TestProgress(t *testing.T) {
	open := stubKodi(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sync/progress/watched" {
			fmt.Fprint(w, `{}`)
			return
		}
		traktList(w, 3, func(i int) string { // S3 aired 5 days ago, S2 airs in 5 days, S1 aired yesterday
			return fmt.Sprintf(`{"show": {"title": "S%d", "ids": {"trakt": %d, "tmdb": %d}}, "progress": {"last_watched_at": "2026-01-01T00:00:00Z", "next_episode": %s}}`,
				4-i, 810+i, 810+i, episodeJSON(1, i, []int{0, -5, 5, -1}[i]))
		})
	})
	shows := func() (ret []string) {
		for _, l := range labels(open("/shows/trakt/progress")) {
			ret = append(ret, l[strings.Index(l, "[B]")+3:strings.Index(l, "[/B]")])
		}
		return
	}
	for _, c := range []struct {
		sort int
		hide bool
		want []string
	}{
		{trakt.ProgressSortWatched, false, []string{"S3", "S2", "S1"}},
		{trakt.ProgressSortWatched, true, []string{"S3", "S1"}},
		{trakt.ProgressSortShow, false, []string{"S1", "S2", "S3"}},
		{trakt.ProgressSortAiredNewer, false, []string{"S2", "S1", "S3"}},
		{trakt.ProgressSortAiredOlder, false, []string{"S3", "S1", "S2"}},
	} {
		cfg := config.Get() // a request can replace it
		cfg.TraktProgressSort, cfg.TraktProgressHideUnaired = c.sort, c.hide
		if got := shows(); !slices.Equal(got, c.want) {
			t.Errorf("sort %d, without unaired %v: %v, want %v", c.sort, c.hide, got, c.want)
		}
	}
	want := []string{"/show/811/season/1/episode/1/play/S3%20S01E01", "/show/811/season/1/episode/1/watched", "/show/811/seasons", "/setviewmode/episodes"}
	config.Get().TraktProgressSort = trakt.ProgressSortWatched
	if got := open("/shows/trakt/progress")[0].menuPaths(); !slices.Equal(got, want) {
		t.Errorf("menu:\n%v, want\n%v", got, want)
	}
}

// fakeTracker has a watchlist of five movies.
type fakeTracker struct{ tracker.Provider }

func (fakeTracker) ID() string                                   { return "fake" }
func (fakeTracker) Name() string                                 { return "Fake" }
func (fakeTracker) Authorized() bool                             { return true }
func (fakeTracker) LastActivities() (*tracker.Activities, error) { return tracker.NewActivities(), nil }
func (fakeTracker) Watchlist(tracker.MediaType, bool) (items []*tracker.Item, err error) {
	for i := range 5 {
		items = append(items, &tracker.Item{Title: fmt.Sprintf("M%d", i+1), IDs: tracker.IDs{TMDB: 900 + i}})
	}
	return items, nil
}

// The watchlist of any tracker has pages.
func TestTrackerPages(t *testing.T) {
	open := stubKodi(t, http.NotFound)
	tracker.Register(fakeTracker{})
	config.Get().TrackerProvider = "fake"
	for path, want := range map[string][]string{
		"/movies/tracker/watchlist":        {"M1", "M2", "M3", "/movies/tracker/watchlist?page=2"},
		"/movies/tracker/watchlist?page=2": {"M4", "M5"},
		"/shows/tracker/watchlist":         {"M1", "M2", "M3", "/shows/tracker/watchlist?page=2"},
	} {
		items := open(path)
		got := labels(items)
		if n := len(got) - 1; n >= 0 && strings.Contains(items[n].Path, "?page=") {
			got[n] = strings.TrimPrefix(items[n].Path, "plugin://test")
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}
