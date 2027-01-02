package trakt

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/elgatito/elementum/config"
)

func titles(movies []*Movie) (ret []string) {
	for _, m := range movies {
		ret = append(ret, m.Title)
	}
	return
}

// All pages are read with the page size Trakt allows, sorted by date and kept until a refresh. After a failed
// one the old list is not shown: the change that asked for the refresh is not told again.
func TestWatchlistPages(t *testing.T) {
	name, fail := "old", ""
	seen := stubTrakt(t, func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		if page == fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("X-Pagination-Page-Count", "2")
		w.Header().Set("X-Pagination-Limit", "100")
		fmt.Fprintf(w, `[{"listed_at": "2026-01-0%sT00:00:00Z", "movie": {"title": "%s %s"}}]`, page, name, page)
	})
	check := func(step string, refresh, ok bool, want, requests []string) {
		t.Helper()
		movies, err := WatchlistMovies(refresh)
		if (err == nil) != ok || !slices.Equal(titles(movies), want) {
			t.Errorf("%s: %v, %v", step, titles(movies), err)
		}
		if got := seen(); !slices.Equal(got, requests) {
			t.Errorf("%s: requests %v", step, got)
		}
	}
	first, second := "sync/watchlist/movies page 1 of 250", "sync/watchlist/movies page 2 of 100"
	check("first", true, true, []string{"old 2", "old 1"}, []string{first, second})
	name = "new"
	check("cached", false, true, []string{"old 2", "old 1"}, nil)
	fail = "2"
	check("failed", true, false, nil, []string{first, second})
	fail = ""
	check("read after the failure", false, true, []string{"new 2", "new 1"}, []string{first, second})
	check("cached again", false, true, []string{"new 2", "new 1"}, nil)
}

func TestTopMovies(t *testing.T) {
	seen := stubTrakt(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Pagination-Item-Count", "40")
		if strings.HasSuffix(r.URL.Path, "/popular") || strings.HasPrefix(r.URL.Path, "/recommendations") {
			fmt.Fprint(w, `[{"title": "plain"}]`)
			return
		}
		fmt.Fprint(w, `[{"watchers": 3, "movie": {"title": "wrapped"}}, {"watchers": 1}]`)
	})
	for chart, want := range map[string][2]string{
		"trending":        {"wrapped", "movies/trending"},
		"popular":         {"plain", "movies/popular"},
		"recommendations": {"plain", "recommendations/movies"},
	} {
		movies, total, err := TopMovies(chart, 2, 10)
		if err != nil || total != 40 || !slices.Equal(titles(movies), []string{want[0]}) {
			t.Errorf("%s: %v of %d, %v", chart, titles(movies), total, err)
		}
		if got := seen(); !slices.Equal(got, []string{want[1] + " page 2 of 10"}) {
			t.Errorf("%s: requests %v", chart, got)
		}
	}
}

// The account's calendars are read again after a change that matters to them, those of everyone are not.
func TestCalendarRefresh(t *testing.T) {
	old := config.Get().ResultsPerPage
	config.Get().ResultsPerPage = 10
	t.Cleanup(func() { config.Get().ResultsPerPage = old })

	watchlisted, watched := 1, 1
	seen := stubTrakt(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/calendars") {
			fmt.Fprint(w, `[{"released": "2026-01-01", "movie": {"title": "A"}}]`)
			return
		}
		fmt.Fprintf(w, `{"movies": {"watchlisted_at": "2026-01-%02dT00:00:00Z", "watched_at": "2026-01-%02dT00:00:00Z"}}`, watchlisted, watched)
	})
	check := func(step, path string, want bool) {
		t.Helper()
		if movies, _, err := CalendarMovies(path, 1); err != nil || len(movies) != 1 {
			t.Errorf("%s: %d movies, %v", step, len(movies), err)
		}
		if got := slices.Contains(seen(), "calendars/"+path+" page 1 of 10"); got != want {
			t.Errorf("%s: calendar requested %v, want %v", step, got, want)
		}
	}
	check("first", "my/movies", true)
	check("first", "all/movies", true)
	check("unchanged", "my/movies", false)
	watched++
	check("a movie was watched", "my/movies", false)
	watchlisted++
	check("a movie was added to the watchlist", "my/movies", true)
	check("a movie was added to the watchlist", "all/movies", false)
}

func TestProgressSkipsHiddenAndFinished(t *testing.T) {
	entry := func(id, day, season, number int) string {
		return fmt.Sprintf(`{"show": {"ids": {"trakt": %d}}, "progress": {"last_watched_at": "2026-01-%02dT00:00:00.000Z", "next_episode": {"season": %d, "number": %d}}}`, id, day, season, number)
	}
	seen := stubTrakt(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sync/progress/watched":
			w.Header().Set("X-Pagination-Page-Count", "3")
			switch r.URL.Query().Get("page") {
			case "1":
				fmt.Fprintf(w, `[null, {}, {"show": {}}, {"show": {"ids": {"trakt": 5}}}, %s, %s]`, entry(1, 7, 1, 5), entry(2, 6, 1, 5))
			case "2": // an all watched show, one that was never watched, and one with a special next
				fmt.Fprintf(w, `[{"show": {"ids": {"trakt": 3}}, "progress": {"last_watched_at": "2026-01-09T00:00:00.000Z", "next_episode": null}},
					{"show": {"ids": {"trakt": 7}}, "progress": {"last_watched_at": null, "next_episode": {"season": 1, "number": 1}}}, %s]`, entry(6, 5, 0, 2))
			default:
				fmt.Fprintf(w, `[%s]`, entry(4, 8, 2, 1)) // watched last, but on the last page
			}
		case "/users/hidden/progress_watched":
			fmt.Fprint(w, `[{"show": {"ids": {"trakt": 2}}}]`)
		default:
			t.Errorf("unexpected request of %s", r.URL.Path)
		}
	})
	for hide, want := range map[bool][]int{true: {4, 1}, false: {4, 1, 2}} {
		config.Get().TraktSyncHidden = hide
		before := len(seen())
		shows, err := WatchedShowsProgress(true)
		var got []int
		for _, s := range shows {
			got = append(got, s.Show.IDs.Trakt)
		}
		if err != nil || !slices.Equal(got, want) || shows[0].Episode.Season != 2 {
			t.Errorf("hidden shows left out %v: %v, %v", hide, got, err)
		}
		if n := len(seen()) - before; n > 4 {
			t.Errorf("%d requests, want one for each page and one for the hidden shows", n)
		}
	}
}

// A list is never shown without one of its pages: the library sync would take the rest for removed.
func TestListWithoutPageFails(t *testing.T) {
	stubTrakt(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Pagination-Page-Count", "6")
		page := r.URL.Query().Get("page")
		if page == "4" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, `[{"plays": %s}]`, page)
	})
	if shows, err := WatchedShows(true); err == nil || shows != nil {
		t.Errorf("%d shows without page 4, %v", len(shows), err)
	}
}
