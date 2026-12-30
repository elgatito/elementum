package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/reqapi"
)

// halt stops the loading and waits for what is being loaded, for the next test to start clean.
func (l *pageLoader) halt() {
	l.mu.Lock()
	if l.stop != nil {
		l.stop()
	}
	l.page = nil
	l.mu.Unlock()
	l.loading.Wait()
	// Answers are written to the cache in the background, and the next test has another one
	time.Sleep(50 * time.Millisecond)
	r := &reqapi.Request{API: reqapi.TMDBAPI}
	r.Lock() // for the race detector: the writing gives back a lock like this one
	r.Unlock()
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 400 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not happen", what)
}

// slowTMDB has lists of 60 movies, 20 on a page: the movies of page 2 are 201 to 220.
type slowTMDB struct {
	mu       sync.Mutex
	hold     chan struct{}  // the movies of page 2 are not answered before it is closed
	requests map[string]int // "movie/201" or "page 2"
	running  int            // movies being asked for
	most     int            // at the same time
}

func (s *slowTMDB) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	isItem := (strings.HasPrefix(name, "movie/") && name != "movie/top_rated") || strings.HasPrefix(name, "tv/")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if !isItem {
		name = fmt.Sprintf("page %d", page)
	}
	s.mu.Lock()
	s.requests[name]++
	if isItem {
		s.running++
		s.most = max(s.most, s.running)
	}
	s.mu.Unlock()

	if isItem {
		if strings.HasPrefix(name, "movie/2") {
			<-s.hold
		}
		s.mu.Lock()
		s.running--
		s.mu.Unlock()
		id := strings.Split(name, "/")[1]
		fmt.Fprintf(w, `{"id": %s, "title": "m%s", "name": "m%s", "air_date": "2999-01-01"}`, id, id, id)
		return
	}
	var ids []string
	for i := 1; i <= 20 && page <= 3; i++ {
		ids = append(ids, fmt.Sprintf(`{"id": %d}`, page*100+i))
	}
	fmt.Fprintf(w, `{"total_results": 60, "results": [%s]}`, strings.Join(ids, ","))
}

// of counts the requests for movies of a page, and how many of them were made more than once.
func (s *slowTMDB) of(page int) (movies, repeated int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, n := range s.requests {
		if strings.HasPrefix(name, fmt.Sprintf("movie/%d", page)) {
			movies++
			if n > 1 {
				repeated++
			}
		}
	}
	return
}

func stubPages(t *testing.T, trakt http.HandlerFunc) (*slowTMDB, func(path string) []kodiItem) {
	open := stubKodi(t, trakt)
	tmdb := &slowTMDB{hold: make(chan struct{}), requests: map[string]int{}}
	srv := httptest.NewServer(tmdb)
	reqapi.TMDBAPI.Endpoint = srv.URL
	setResultsPerPage(t, 20)
	nextPage.delay = 20 * time.Millisecond
	oldLimit := reqapi.TMDBAPI.RateLimiter
	reqapi.TMDBAPI.RateLimiter = util.NewRateLimiter(10000, time.Second, 50)
	t.Cleanup(func() {
		nextPage.halt()
		srv.Close()
		reqapi.TMDBAPI.RateLimiter = oldLimit
	})
	return tmdb, open
}

func TestNextPageIsReady(t *testing.T) {
	tmdb, open := stubPages(t, http.NotFound)

	if items := open("/movies/top"); len(items) != 21 {
		t.Fatalf("%d items", len(items))
	}
	if n, _ := tmdb.of(2); n != 0 {
		t.Errorf("%d movies of the next page were asked for before the user got this one", n)
	}
	tmdb.mu.Lock()
	tmdb.most = 0
	tmdb.mu.Unlock()
	close(tmdb.hold)
	nextPage.loading.Wait()
	if n, _ := tmdb.of(2); n != 20 || tmdb.most > nextPageParallel {
		t.Errorf("%d movies of the next page were loaded, %d at once", n, tmdb.most)
	}

	if items := open("/movies/top?page=2"); len(items) != 21 || items[0].Label != "m201" {
		t.Errorf("page 2: %+v", items)
	}
	if n, repeated := tmdb.of(2); n != 20 || repeated != 0 || tmdb.requests["page 2"] != 1 {
		t.Errorf("%d movies were asked for again, and the list %d times", repeated, tmdb.requests["page 2"])
	}
}

// The user opens the next page while its first movies are being loaded: the others are asked for at once, those are not asked for again.
func TestNextPageOpenedEarly(t *testing.T) {
	tmdb, open := stubPages(t, http.NotFound)

	open("/movies/top")
	eventually(t, "loading the next page", func() bool { n, _ := tmdb.of(2); return n == nextPageParallel })
	page := make(chan []kodiItem)
	go func() { page <- open("/movies/top?page=2") }()
	eventually(t, "asking for all movies", func() bool { n, _ := tmdb.of(2); return n == 20 })
	close(tmdb.hold)
	if items := <-page; len(items) != 21 || items[0].Label != "m201" {
		t.Errorf("page 2: %+v", items)
	}
	if _, repeated := tmdb.of(2); repeated != 0 {
		t.Errorf("%d movies were asked for twice", repeated)
	}
}

func TestNextPageLoadingStops(t *testing.T) {
	tmdb, open := stubPages(t, http.NotFound)

	open("/movies/top")
	eventually(t, "loading the next page", func() bool { n, _ := tmdb.of(2); return n == nextPageParallel })
	open("/movies/") // a menu, it has no next page
	close(tmdb.hold)
	nextPage.loading.Wait()
	if n, _ := tmdb.of(2); n != nextPageParallel {
		t.Errorf("%d movies were loaded, though the user left the list after the first %d", n, nextPageParallel)
	}

	open("/movies/top?page=3")
	nextPage.loading.Wait()
	tmdb.mu.Lock()
	defer tmdb.mu.Unlock()
	if tmdb.requests["page 4"] != 0 {
		t.Error("asked for a page after the last one")
	}
}

// Following "next page" shows everything TMDB found once, whatever the size of a page is.
func TestSearchPages(t *testing.T) {
	var want []string
	for page := 1; page <= 3; page++ {
		for i := 1; i <= 20; i++ {
			want = append(want, fmt.Sprintf("m%d", page*100+i))
		}
	}
	for _, path := range []string{"/movies/search?q=a", "/shows/search?q=a"} {
		for _, perPage := range []int{15, 20, 50} {
			t.Run(fmt.Sprint(path, perPage), func(t *testing.T) {
				tmdb, open := stubPages(t, http.NotFound)
				close(tmdb.hold)
				setResultsPerPage(t, perPage)

				var got []string
				for path := path; path != "" && len(got) <= len(want); {
					items := open(path)
					path = ""
					if n := len(items) - 1; n >= 0 && strings.Contains(items[n].Path, "page=") {
						path = strings.TrimPrefix(items[n].Path, "plugin://test")
						items = items[:n]
					}
					if len(items) != min(perPage, len(want)-len(got)) {
						t.Errorf("a page of %d after %d results", len(items), len(got))
					}
					got = append(got, labels(items)...)
				}
				if !slices.Equal(got, want) {
					t.Errorf("%d of %d results: %v", len(got), len(want), got)
				}
			})
		}
	}
}

func TestNextPageOfTrakt(t *testing.T) {
	tmdb, open := stubPages(t, func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		switch {
		case strings.HasSuffix(r.URL.Path, "/last_activities"):
			fmt.Fprint(w, `{}`)
		case strings.HasPrefix(r.URL.Path, "/movies/"):
			w.Header().Set("X-Pagination-Item-Count", "4")
			traktList(w, 2, func(i int) string { return fmt.Sprintf(`{"movie": {"title": "M", "ids": {"tmdb": %d}}}`, page*100+i) })
		case strings.HasPrefix(r.URL.Path, "/calendars/"):
			traktList(w, 3, func(i int) string {
				return fmt.Sprintf(`{"first_aired": "2999-01-0%d", "episode": {"season": 5, "number": %d, "ids": {}}, "show": {"title": "S", "ids": {"tmdb": %d}}}`, i, i, 500+i)
			})
		default:
			traktList(w, 3, func(i int) string {
				return fmt.Sprintf(`{"last_watched_at": "2026-01-0%dT00:00:00Z", "movie": {"title": "H", "ids": {"tmdb": %d}}}`, 9-i, 700+i)
			})
		}
	})
	close(tmdb.hold)
	setResultsPerPage(t, 2)

	for _, c := range []struct {
		path        string
		shown, next []string
	}{
		{"/movies/trakt/trending", []string{"movie/101", "movie/102"}, []string{"movie/201", "movie/202"}},
		{"/movies/trakt/history", []string{"movie/701", "movie/702"}, []string{"movie/703"}},
		{"/shows/trakt/calendars/allshows", []string{"tv/501", "tv/501/season/5", "tv/501/season/5/episode/1"}, []string{"tv/503", "tv/503/season/5", "tv/503/season/5/episode/3"}},
	} {
		if items := open(c.path); len(items) != 3 {
			t.Errorf("%s: %d items", c.path, len(items))
		}
		nextPage.loading.Wait()
		tmdb.mu.Lock()
		for _, name := range append(c.shown, c.next...) {
			if tmdb.requests[name] != 1 {
				t.Errorf("%s: %d requests for %s", c.path, tmdb.requests[name], name)
			}
		}
		tmdb.mu.Unlock()
	}
}

// Kodi asks for several lists at once, and playing a movie takes long: the loading waits for all of them.
func TestNextPageWaitsForAllRequests(t *testing.T) {
	l := &pageLoader{delay: time.Millisecond}
	loaded := make(chan string, 10)
	release := make(chan struct{})
	r := gin.New()
	r.Use(gin.CustomRecoveryWithWriter(nil, func(*gin.Context, any) {}), l.userFirst)
	r.GET("/list/:name", func(ctx *gin.Context) {
		name := ctx.Param("name")
		l.set(func() []func() { return []func(){func() { loaded <- name }} })
	})
	r.GET("/menu", func(*gin.Context) {})
	r.GET("/play", func(*gin.Context) { <-release })
	r.GET("/fail", func(*gin.Context) { panic("a bug") })
	open := func(path string) {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
	}

	var wg sync.WaitGroup
	wg.Go(func() { open("/play") })
	eventually(t, "the start of playing", func() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.active == 1 })
	open("/list/a")
	open("/list/b")
	open("/fail")
	open("/list/c")
	select {
	case name := <-loaded:
		t.Errorf("%s was loaded while the user waits", name)
	case <-time.After(50 * time.Millisecond):
	}
	finish := func() (got []string) {
		close(release)
		wg.Wait()
		l.loading.Wait()
		for len(loaded) > 0 {
			got = append(got, <-loaded)
		}
		return got
	}
	if got := finish(); !slices.Equal(got, []string{"c"}) {
		t.Errorf("loaded %v, want only the page after the last list", got)
	}

	release = make(chan struct{})
	wg.Go(func() { open("/play") })
	eventually(t, "the start of playing", func() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.active == 1 })
	open("/list/d")
	open("/menu")
	if got := finish(); len(got) != 0 {
		t.Errorf("loaded %v after the user left the list", got)
	}
}

func TestNextPageLeavesRequestsForTheUser(t *testing.T) {
	old := reqapi.FanartAPI.RateLimiter
	t.Cleanup(func() { reqapi.FanartAPI.RateLimiter = old })
	l := &pageLoader{}
	r := gin.New()
	r.Use(l.userFirst)
	loaded := make(chan bool, 2)
	r.GET("/list", func(*gin.Context) {
		l.set(func() []func() { return []func(){func() { loaded <- true }} })
	})
	r.GET("/menu", func(*gin.Context) {})
	open := func(path string) {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}

	limit := util.NewRateLimiter(4, time.Hour, 1)
	reqapi.FanartAPI.RateLimiter = limit
	limit.Wait()
	open("/list")
	l.loading.Wait()
	if len(loaded) != 1 {
		t.Error("not loaded, though only one of four requests was used")
	}

	limit.Wait()
	open("/list")
	time.Sleep(50 * time.Millisecond)
	open("/menu")
	l.loading.Wait() // does not wait for the limit once the user has left
	if len(loaded) != 1 {
		t.Error("loaded, though half of the requests were used")
	}

	reqapi.FanartAPI.RateLimiter = util.NewRateLimiter(2, 50*time.Millisecond, 1)
	reqapi.FanartAPI.RateLimiter.Wait()
	open("/list")
	l.loading.Wait()
	if len(loaded) != 2 {
		t.Error("not loaded after the requests were free again")
	}
}
