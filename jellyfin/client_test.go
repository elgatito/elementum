package jellyfin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elgatito/elementum/config"
)

func TestMediaUpdated(t *testing.T) {
	var auth, path, body string
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, _ := io.ReadAll(r.Body)
		auth, path, body = r.Header.Get("Authorization"), r.URL.Path, string(b)
		w.WriteHeader(204)
	}))
	defer srv.Close()

	c := config.Get() // the live struct: tests set its fields
	defer func(u, k string) { c.JellyfinURL, c.JellyfinAPIKey = u, k }(c.JellyfinURL, c.JellyfinAPIKey)
	c.JellyfinURL, c.JellyfinAPIKey = "", ""
	MediaUpdated([]Update{{"/a.strm", "Created"}})
	if calls != 0 {
		t.Fatal("called while not configured")
	}

	c.JellyfinURL, c.JellyfinAPIKey = srv.URL, "key"
	MediaUpdated(nil)
	if calls != 0 {
		t.Fatal("called without updates")
	}
	MediaUpdated([]Update{{"/a.strm", "Created"}})
	if calls != 1 || path != "/Library/Media/Updated" || auth != `MediaBrowser Token="key"` ||
		body != `{"Updates":[{"Path":"/a.strm","UpdateType":"Created"}]}` {
		t.Errorf("got %d %s %s %s", calls, path, auth, body)
	}
}
