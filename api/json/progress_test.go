package jsonapi_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/util/reqapi"
)

// The progress is fetched again only when an episode was watched since, or when the last fetch failed.
func TestWatchedShowsProgressFetchesOnlyChanges(t *testing.T) {
	token := config.Get().TraktToken
	config.Get().TraktToken = "t"
	t.Cleanup(func() { config.Get().TraktToken = token })

	day, down := 1, false // when an episode was last watched, and whether the progress fails
	seen := stubAPI(t, reqapi.TraktAPI, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/sync/last_activities":
			fmt.Fprintf(w, `{"episodes": {"watched_at": "2026-01-%02dT00:00:00Z"}}`, day)
		case down:
			w.WriteHeader(http.StatusInternalServerError)
		default:
			fmt.Fprintf(w, `[{"show": {"ids": {"trakt": 901}}, "progress": {"last_watched_at": "2026-01-%02dT00:00:00Z", "next_episode": {"season": 1, "number": %d}}}]`, day, day)
		}
	})
	before := 0
	check := func(step string, episode, fetched int) {
		t.Helper()
		shows, err := trakt.WatchedShowsProgress(tracker.Changed(trakt.NewProvider(), "test", tracker.EpisodesWatched))
		got := 0
		if len(shows) == 1 {
			got = shows[0].Episode.Number
		}
		n := 0
		for _, s := range seen()[before:] {
			if strings.HasPrefix(s, "/sync/progress/watched?") {
				n++
			}
		}
		before = len(seen())
		if got != episode || n != fetched || (err != nil) != (episode == 0) {
			t.Errorf("%s: episode %d, fetched %d times, %v; want %d, %d", step, got, n, err, episode, fetched)
		}
	}
	check("first", 1, 1)
	check("unchanged", 1, 0)
	day, down = 2, true
	check("watched, but Trakt fails", 0, 1)
	down = false
	check("Trakt is back", 2, 1)
	check("unchanged again", 2, 0)
}

// A failed request must not leave an empty watchlist in the cache.
func TestFailedWatchlistIsNotKept(t *testing.T) {
	token := config.Get().TraktToken
	config.Get().TraktToken = "t"
	t.Cleanup(func() { config.Get().TraktToken = token })

	down := true
	stubAPI(t, reqapi.TraktAPI, func(w http.ResponseWriter, _ *http.Request) {
		if down {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, `[{"listed_at": "2026-01-01T00:00:00Z", "movie": {"title": "A", "ids": {"tmdb": 1}}}]`)
	})
	if _, err := trakt.WatchlistMovies(true); err == nil {
		t.Fatal("no error while Trakt is down")
	}
	down = false
	if movies, err := trakt.WatchlistMovies(false); err != nil || len(movies) != 1 {
		t.Errorf("after Trakt is back: %d movies, %v", len(movies), err)
	}
}

// Reading the movies of a changed list must not make its shows look up to date.
func TestListChangeIsSeenByMoviesAndShows(t *testing.T) {
	token := config.Get().TraktToken
	config.Get().TraktToken = "t"
	t.Cleanup(func() { config.Get().TraktToken = token })

	listID := strconv.FormatInt(time.Now().UnixNano(), 10) // not in the cache yet, also when the test runs again
	day := 1
	stubAPI(t, reqapi.TraktAPI, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/movies"):
			fmt.Fprintf(w, `[{"movie": {"year": %d}}]`, day)
		case strings.HasSuffix(r.URL.Path, "/shows"):
			fmt.Fprintf(w, `[{"show": {"year": %d}}]`, day)
		default:
			fmt.Fprintf(w, `{"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-%02dT00:00:00Z"}`, day)
		}
	})
	for day = 1; day <= 2; day++ {
		movies, _ := trakt.ListItemsMovies("me", listID)
		shows, _ := trakt.ListItemsShows("me", listID)
		if len(movies) != 1 || len(shows) != 1 || movies[0].Year != day || shows[0].Year != day {
			t.Errorf("day %d: old entries", day)
		}
	}
}
