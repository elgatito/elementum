package tmdb

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmcvetta/napping"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/util/reqapi"
)

// expire makes a cached entry look like its time has passed, once it is written.
func expire(t *testing.T, key string) {
	t.Helper()
	store := cache.NewDBStore()
	for range 200 {
		if data, err := store.GetBytes(key); err == nil {
			entry := reqapi.CacheEntry{}
			if _, err := entry.UnmarshalMsg(data); err != nil || entry.FreshUntil == 0 {
				t.Fatalf("%s: kept until %d, %v", key, entry.FreshUntil, err)
			}
			entry.FreshUntil = 1
			data, _ = entry.MarshalMsg(nil)
			store.SetBytes(key, data, time.Hour)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s was not cached", key)
}

// A list whose page and movies are all expired is complete at once, while TMDB does not answer.
func TestExpiredListDoesNotWait(t *testing.T) {
	var mu sync.Mutex
	var keys []string
	slow, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-slow:
			<-released
		default:
			query, _ := url.QueryUnescape(r.URL.RawQuery)
			mu.Lock()
			keys = append(keys, cache.TMDBKey+"reqapi.http://"+r.Host+r.URL.Path+"?"+query)
			mu.Unlock()
		}
		if id, ok := strings.CutPrefix(r.URL.Path, "/movie/"); ok {
			fmt.Fprintf(w, `{"id": %s, "title": "m%s"}`, id, id)
			return
		}
		fmt.Fprint(w, `{"total_results": 3, "results": [{"id": 1}, {"id": 2}, {"id": 3}]}`)
	}))
	old := reqapi.TMDBAPI.Endpoint
	reqapi.TMDBAPI.Endpoint = srv.URL
	t.Cleanup(func() { reqapi.TMDBAPI.Endpoint = old; srv.Close() })

	list := func() []int {
		movies, _ := listMovies("list", napping.Params{"language": "en"}, 1, 3)
		return ids(movies)
	}
	want := []int{1, 2, 3}
	if got := list(); !slices.Equal(got, want) || len(keys) != 4 {
		t.Fatalf("first page: %v with %d requests", got, len(keys))
	}
	for _, key := range keys {
		expire(t, key)
	}
	close(slow)
	defer release()

	done := make(chan []int, 1)
	go func() { done <- list() }()
	select {
	case got := <-done:
		if !slices.Equal(got, want) {
			t.Errorf("expired page: %v", got)
		}
	case <-time.After(2 * time.Second):
		t.Error("the expired page waited for TMDB")
	}

	// Library sync and playback use GetMovie, which must not return the expired movie.
	movie := make(chan *Movie, 1)
	go func() { movie <- GetMovie(1, "en") }()
	select {
	case m := <-movie:
		t.Errorf("GetMovie returned %+v without asking TMDB", m)
	case <-time.After(100 * time.Millisecond):
		release()
		if m := <-movie; m == nil || m.ID != 1 {
			t.Errorf("GetMovie: %+v", m)
		}
	}
}

func TestListCacheKey(t *testing.T) {
	day := time.Date(2026, 12, 29, 23, 0, 0, 0, time.UTC)
	key := func(now time.Time, lte, gte, query string) string {
		return listCacheKey("discover/tv", napping.Params{"first_air_date.lte": lte, "air_date.gte": gte, "query": query}, now)
	}
	today := key(day, "2026-12-29", "2026-12-26", "a")
	if tomorrow := key(day.AddDate(0, 0, 1), "2026-12-30", "2026-12-27", "a"); tomorrow != today {
		t.Errorf("the key changes with the day:\n%s\n%s", today, tomorrow)
	}
	if other := key(day, "2020-01-01", "2026-12-26", "a"); other == today || !strings.Contains(other, "2020-01-01") {
		t.Errorf("a chosen date is lost: %s", other)
	}
	if search := key(day, "", "", "2026-12-29"); !strings.Contains(search, "query=2026-12-29") {
		t.Errorf("a search text was changed: %s", search)
	}
	if !strings.HasPrefix(today, cache.TMDBKey) {
		t.Errorf("clearing the TMDB cache would miss %s", today)
	}
}
