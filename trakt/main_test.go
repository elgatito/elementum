package trakt

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"
)

// TestMain opens a real cache DB, which the lists are kept in.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "trakt-test")
	if err != nil {
		panic(err)
	}
	if _, err := database.InitCacheDB(&config.Configuration{Info: &xbmc.AddonInfo{Profile: dir}}); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// stubTrakt links an account, answers its requests with h and returns the requests since the last call:
// the path with the page, and the body of a change.
func stubTrakt(t *testing.T, h http.HandlerFunc) func() []string {
	t.Helper()
	cfg := config.Get()
	oldToken, oldUser, oldHidden, oldEndpoint := cfg.TraktToken, cfg.TraktUsername, cfg.TraktSyncHidden, reqapi.TraktAPI.Endpoint
	cfg.TraktToken, cfg.TraktUsername = "t", "me"

	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		line := strings.Trim(r.URL.Path, "/")
		if page := r.URL.Query().Get("page"); page != "" {
			line += " page " + page + " of " + r.URL.Query().Get("limit")
		}
		mu.Lock()
		seen = append(seen, strings.TrimSpace(line+" "+string(body)))
		mu.Unlock()
		h(w, r)
	}))
	reqapi.TraktAPI.Endpoint = srv.URL
	t.Cleanup(func() {
		srv.Close()
		cfg.TraktToken, cfg.TraktUsername, cfg.TraktSyncHidden, reqapi.TraktAPI.Endpoint = oldToken, oldUser, oldHidden, oldEndpoint
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		ret := seen
		seen = nil
		return ret
	}
}
