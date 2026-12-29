package jsonapi_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/util/reqapi"
)

// A show's progress is fetched again only when it was watched since, or when the last fetch failed.
func TestWatchedShowsProgressFetchesOnlyChanges(t *testing.T) {
	token := config.Get().TraktToken
	config.Get().TraktToken = "t"
	t.Cleanup(func() { config.Get().TraktToken = token })

	day, down := 1, false // when show 902 was last watched, and whether its progress fails
	seen := stubAPI(t, reqapi.TraktAPI, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/sync/last_activities":
			fmt.Fprintf(w, `{"episodes": {"watched_at": "2026-01-%02dT00:00:00Z"}}`, day)
		case r.URL.Path == "/sync/watched/shows":
			fmt.Fprintf(w, `[{"last_watched_at": "2025-01-01T00:00:00Z", "show": {"ids": {"trakt": 901}}},
				{"last_watched_at": "2026-01-%02dT00:00:00Z", "show": {"ids": {"trakt": 902}}}]`, day)
		case down && strings.HasPrefix(r.URL.Path, "/shows/902/"):
			w.WriteHeader(http.StatusInternalServerError)
		default:
			fmt.Fprintf(w, `{"next_episode": {"season": 1, "number": %d}}`, day)
		}
	})
	before := 0
	check := func(step string, episodes []int, fetched ...string) {
		t.Helper()
		shows, err := trakt.WatchedShowsProgress(tracker.Changed(trakt.NewProvider(), "test", tracker.EpisodesWatched))
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		var got []int
		for _, s := range shows {
			got = append(got, s.Episode.Number)
		}
		var ids []string
		for _, s := range seen()[before:] {
			if p := strings.Split(s, "/"); p[1] == "shows" {
				ids = append(ids, p[2])
			}
		}
		before = len(seen())
		slices.Sort(ids)
		if !slices.Equal(got, episodes) || !slices.Equal(ids, fetched) {
			t.Errorf("%s: episodes %v, fetched %v; want %v, %v", step, got, ids, episodes, fetched)
		}
	}
	check("first", []int{1, 1}, "901", "902")
	check("unchanged", []int{1, 1})
	day, down = 2, true
	check("watched, but Trakt fails", []int{1}, "902")
	down = false
	check("Trakt is back", []int{1, 2}, "902")
	check("unchanged again", []int{1, 2})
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
		movies, _ := trakt.ListItemsMovies("me", "5")
		shows, _ := trakt.ListItemsShows("me", "5")
		if len(movies) != 1 || len(shows) != 1 || movies[0].Year != day || shows[0].Year != day {
			t.Errorf("day %d: old entries", day)
		}
	}
}
