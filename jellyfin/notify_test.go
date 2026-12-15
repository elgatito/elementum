package jellyfin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
)

func TestNotify(t *testing.T) {
	var mu sync.Mutex
	got := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/Users":
			w.Write([]byte(`[{"Id":"u2","Name":"Dad","Policy":{"IsAdministrator":true}}]`))
		case r.URL.Path == "/Sessions":
			if r.URL.Query().Get("controllableByUserId") != "u2" || r.URL.Query().Get("activeWithinSeconds") != "600" {
				w.WriteHeader(400)
				return
			}
			w.Write([]byte(`[{"Id":"s1","SupportsRemoteControl":true},{"Id":"s2","SupportsRemoteControl":false},{"Id":"s3","SupportsRemoteControl":true}]`))
		default:
			var m map[string]any
			json.NewDecoder(r.Body).Decode(&m)
			got[r.URL.Path] = m
		}
	}))
	defer srv.Close()
	c := config.Get()
	defer func(u, k, n string) { c.JellyfinURL, c.JellyfinAPIKey, c.JellyfinUser = u, k, n }(c.JellyfinURL, c.JellyfinAPIKey, c.JellyfinUser)
	c.JellyfinUser = ""

	c.JellyfinURL, c.JellyfinAPIKey = "", ""
	Notify("t", "x") // not configured: no goroutine, no request
	c.JellyfinURL, c.JellyfinAPIKey = srv.URL, "k"
	time.Sleep(10 * time.Millisecond)
	if len(got) != 0 {
		t.Fatal("sent while unconfigured")
	}

	notify("Elementum", "no stream found")
	if len(got) != 2 {
		t.Fatalf("messages: %v", got)
	}
	m := got["/Sessions/s1/Message"]
	if m["Header"] != "Elementum" || m["Text"] != "no stream found" || m["TimeoutMs"] != float64(5000) || got["/Sessions/s3/Message"] == nil {
		t.Errorf("bad message %v", got)
	}
}
