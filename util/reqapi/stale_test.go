package reqapi_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"
)

func TestMain(m *testing.M) {
	dir, _ := os.MkdirTemp("", "elementum-reqapi")
	_, err := database.InitCacheDB(&config.Configuration{Info: &xbmc.AddonInfo{Profile: dir}})
	if err != nil {
		panic(err)
	}
	code := m.Run()
	// The database stays open: entries are written in the background, also after the last test
	os.RemoveAll(dir)
	os.Exit(code)
}

type page struct{ Version int }

// server answers with the number of the request; status and hold change its next answers.
type server struct {
	api    *reqapi.API
	hits   atomic.Int32
	status atomic.Int32
	hold   chan struct{} // answers after the first wait for it
}

func newServer(t *testing.T) *server {
	s := &server{hold: make(chan struct{})}
	s.status.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := s.hits.Add(1)
		if n > 1 {
			<-s.hold
		}
		w.WriteHeader(int(s.status.Load()))
		fmt.Fprintf(w, `{"Version":%d,"id":%[1]d}`, n)
	}))
	t.Cleanup(srv.Close)
	s.api = &reqapi.API{Ident: reqapi.TraktIdent, Endpoint: srv.URL, RateLimiter: util.NewRateLimiter(100, time.Second, 10)}
	return s
}

// get makes a request whose entry is expired as soon as it is written, but kept for an hour.
func (s *server) get(allowStale bool) (int, error) {
	var p *page
	err := (&reqapi.Request{API: s.api, URL: "list", Result: &p, Cache: true, CacheExpire: -5 * time.Second, CacheStale: time.Hour, AllowStale: allowStale}).Do()
	if p == nil {
		return 0, err
	}
	return p.Version, err
}

func (s *server) waitVersion(t *testing.T, want int) {
	t.Helper()
	for range 200 {
		if v, _ := s.get(true); v >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("version %d never came", want)
}

func TestStaleIsReturnedWhileRefreshing(t *testing.T) {
	s := newServer(t)
	if v, err := s.get(true); v != 1 || err != nil {
		t.Fatalf("first request: %d, %v", v, err)
	}
	s.waitVersion(t, 1) // written in the background

	// The server does not answer: every list still gets the old page, and only one refresh is running
	start := time.Now()
	for range 20 {
		if v, err := s.get(true); v != 1 || err != nil {
			t.Fatalf("stale request: %d, %v", v, err)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("waited for the refresh: %s", d)
	}
	for s.hits.Load() < 2 && time.Since(start) < 5*time.Second { // a refresh waits for its turn
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if n := s.hits.Load(); n != 2 {
		t.Errorf("%d requests, want the first and one refresh", n)
	}
	close(s.hold)
	s.waitVersion(t, 2)
}

func TestStaleIsNotForOtherRequests(t *testing.T) {
	s := newServer(t)
	close(s.hold)
	s.get(true)
	if v, err := s.get(false); v != 2 || err != nil {
		t.Errorf("a request without AllowStale got version %d, %v; want a new one", v, err)
	}
}

func TestStaleSurvivesFailedRefresh(t *testing.T) {
	s := newServer(t)
	close(s.hold)
	s.get(true)
	s.status.Store(500)
	s.waitVersion(t, 1)
	for s.hits.Load() < 3 { // at least one refresh has failed by the third request
		if v, err := s.get(true); v != 1 || err != nil {
			t.Fatalf("after a failed refresh: %d, %v", v, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The caller knows only once that a list has changed. If the request for it fails, the old one must not come back.
func TestFailedForcedRequest(t *testing.T) {
	s := newServer(t)
	close(s.hold)
	get := func(force bool) (int, error) {
		var p page
		err := (&reqapi.Request{API: s.api, URL: "forced", Result: &p, Cache: true, CacheExpire: time.Hour, CacheForceExpire: force}).Do()
		return p.Version, err
	}
	get(false)
	if v, err := get(false); v != 1 || err != nil {
		t.Fatalf("not from the cache: %d, %v", v, err)
	}
	s.status.Store(500)
	if _, err := get(true); err == nil {
		t.Fatal("no error")
	}
	s.status.Store(200)
	if v, err := get(false); v != 3 || err != nil {
		t.Errorf("got version %d, %v", v, err)
	}
}

// While a changed list is read again, somebody else who opens it waits for the new one.
func TestForcedRequestHidesOldEntry(t *testing.T) {
	s := newServer(t)
	get := func(force bool) int {
		var p page
		(&reqapi.Request{API: s.api, URL: "hidden", Result: &p, Cache: true, CacheExpire: time.Hour, AllowStale: true, CacheForceExpire: force}).Do()
		return p.Version
	}
	get(false)
	forced, other := make(chan int), make(chan int)
	go func() { forced <- get(true) }()
	for s.hits.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	go func() { other <- get(false) }()
	select {
	case v := <-other:
		close(s.hold)
		t.Fatalf("got version %d while the new one was on its way", v)
	case <-time.After(50 * time.Millisecond):
	}
	close(s.hold)
	if a, b := <-forced, <-other; a != 2 || b != 2 {
		t.Errorf("got versions %d and %d", a, b)
	}
}

func TestStaleNotFoundIsNotKept(t *testing.T) {
	s := newServer(t)
	close(s.hold)
	s.status.Store(404)
	if _, err := s.get(true); !errors.Is(err, util.ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	s.status.Store(200)
	if v, err := s.get(true); v != 2 || err != nil {
		t.Errorf("an expired 404 was returned: %d, %v", v, err)
	}
}

// What Fetched changes is what gets cached, also by the refresh in the background. It runs once: a type with bindings is
// cached as it was changed, of any other the answer is cached.
func TestFetched(t *testing.T) {
	t.Run("answer", func(t *testing.T) { testFetched(t, func(p *page) *int { return &p.Version }) })
	t.Run("bindings", func(t *testing.T) { testFetched(t, func(p *tmdb.IDName) *int { return &p.ID }) })
}

func testFetched[T any](t *testing.T, version func(*T) *int) {
	s := newServer(t)
	close(s.hold)
	get := func() int {
		var p *T
		(&reqapi.Request{API: s.api, URL: t.Name(), Result: &p, Cache: true, CacheExpire: -5 * time.Second, CacheStale: time.Hour, AllowStale: true,
			Fetched: func(result any) { *version(*result.(**T)) += 100 }}).Do()
		if p == nil {
			return 0
		}
		return *version(p)
	}
	if v := get(); v != 101 {
		t.Errorf("new answer: %d", v)
	}
	v := 0
	for start := time.Now(); v < 103 && time.Since(start) < 5*time.Second; time.Sleep(5 * time.Millisecond) {
		if v = get(); v < 101 || v > 199 { // 1 without Fetched, 201 when it runs twice
			t.Fatalf("cached answer: %d", v)
		}
	}
	if v < 103 {
		t.Errorf("the refreshed answer never came, only %d", v)
	}
}
