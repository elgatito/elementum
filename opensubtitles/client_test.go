package opensubtitles

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"
	"github.com/elgatito/elementum/xbmc/xbmctest"
)

func serve(t *testing.T, h http.HandlerFunc) string {
	srv := httptest.NewServer(h)
	c := config.Get()
	oldConfig, oldEndpoint := *c, reqapi.OpenSubtitlesAPI.Endpoint
	c.OSDBUser, c.OSDBPass, c.InternalProxyEnabled = "", "", false
	c.DownloadPath = filepath.Join(t.TempDir(), "not", "there", "yet")
	reqapi.OpenSubtitlesAPI.Endpoint = srv.URL
	t.Cleanup(func() {
		config.Update(func(c *config.Configuration) { *c = oldConfig }) // a connection opened in the background still reads the other one
		reqapi.OpenSubtitlesAPI.Endpoint = oldEndpoint
		srv.Close()
	})
	return srv.URL
}

// The pages are asked for together, but not more than 5 a second: then the server refuses them. They come in their
// order. A page that fails does not lose the others.
func TestSearchPages(t *testing.T) {
	time.Sleep(1100 * time.Millisecond) // requests of other tests count too
	var mu sync.Mutex
	var times []time.Time
	for _, broken := range []int{0, 7} {
		var active, most atomic.Int32
		serve(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			times = append(times, time.Now())
			mu.Unlock()
			n := active.Add(1)
			defer active.Add(-1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			time.Sleep(20 * time.Millisecond)
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if page == broken || r.URL.Query().Get("moviehash") != "8e245d9679d31e12" {
				w.WriteHeader(http.StatusNotAcceptable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"total_pages":7,"data":[{"id":"%d"}]}`, page)
		})

		got, err := DoSearch([]SearchPayload{{Query: "q", Hash: "8e245d9679d31e12"}}, "")
		if err != nil {
			t.Fatal(err)
		}
		want := 7
		if broken > 0 {
			want = 6
		}
		if len(got) != want {
			t.Fatalf("page %d broken: got %d results, want %d", broken, len(got), want)
		}
		for i, s := range got {
			if s.ID != strconv.Itoa(i+1) {
				t.Errorf("page %d broken: result %d is of page %s", broken, i+1, s.ID)
			}
		}
		for i := 5; i < len(times); i++ {
			if d := times[i].Sub(times[i-5]); d < time.Second {
				t.Errorf("6 requests in %s", d)
			}
		}
		if m := most.Load(); m < 2 || m > searchWorkers {
			t.Errorf("%d requests at once, want 2 to %d", m, searchWorkers)
		}
	}
}

func TestDownload(t *testing.T) {
	name, status := "a.srt", http.StatusOK
	var address string
	address = serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/download" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"link":"%s/file","file_name":%q}`, address, name)
			return
		}
		w.WriteHeader(status)
		fmt.Fprint(w, "content")
	})
	folder := filepath.Join(config.Get().DownloadPath, "Subtitles")

	for _, name = range []string{"a.srt", "../../../evil.srt", "/etc/evil.srt"} {
		_, path, err := DoDownload("1")
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(path); filepath.Dir(path) != folder || string(b) != "content" {
			t.Errorf("%s is saved to %s with %q", name, path, b)
		}
	}

	name, status = "error.srt", http.StatusForbidden
	if _, path, err := DoDownload("1"); err == nil {
		t.Errorf("an error page is saved as subtitles: %s", path)
	}
}

// A token can end before its time: the next request gets a new one.
func TestTokenIsRefused(t *testing.T) {
	logins := 0
	serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/login" {
			logins++
			fmt.Fprint(w, `{"token":"new"}`)
		} else if r.Header.Get("Authorization") != "Bearer new" {
			w.WriteHeader(http.StatusUnauthorized)
		} else {
			fmt.Fprint(w, `{"total_pages":1,"data":[{"id":"1"}]}`)
		}
	})
	config.Update(func(c *config.Configuration) {
		c.OSDBUser, c.OSDBPass, c.OSDBToken, c.OSDBTokenExpiry = "user", "pass", "old", time.Now().Add(time.Hour).Unix()
	})
	for n, works := range []bool{false, true, true} {
		if got, err := SearchSubtitles([]SearchPayload{{Query: "q"}}); (err == nil && len(got) == 1) != works {
			t.Errorf("search %d: %v, %v", n+1, got, err)
		}
	}
	if logins != 1 {
		t.Errorf("%d logins, want 1", logins)
	}
}

// Kodi gives any text as the number.
func TestMoviePayload(t *testing.T) {
	for number, want := range map[string]string{"": "", "1": "1", "tt0133093": "0133093"} {
		var got []SearchPayload
		if err := appendMoviePayloads(map[string]string{"VideoPlayer.Title": "The Matrix", "VideoPlayer.Year": "1999", "VideoPlayer.IMDBNumber": number}, &got); err != nil || len(got) != 1 || got[0].IMDBId != want {
			t.Errorf("%q: %+v, %v", number, got, err)
		}
	}
}

// The language of Kodi is asked for only when the user did not choose another one.
func TestPayloadLanguages(t *testing.T) {
	serve(t, http.NotFound)
	oldPort, oldExPort := xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort
	t.Cleanup(func() { xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort = oldPort, oldExPort })
	port := xbmctest.Serve(t, func(r xbmctest.Request) any {
		if r.Method != "ConvertLanguage" {
			return map[string]string{}
		}
		for name, code := range map[string]string{"Ukrainian": "uk", "English": "en", `"it"`: "it"} {
			if strings.Contains(string(r.Params), name) {
				return code
			}
		}
		return ""
	})
	xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort = port, port

	for _, c := range []struct {
		auto   bool
		chosen string
		want   string
	}{
		{true, "it", "uk,en"},
		{false, "it", "it"},
		{false, "pt-BR", "pt-br"},
	} {
		config.Update(func(conf *config.Configuration) { conf.OSDBAutoLanguage, conf.OSDBLanguage = c.auto, c.chosen })
		got, _ := GetPayloads(&xbmc.XBMCHost{Host: "127.0.0.1"}, "film", []string{"English"}, "Ukrainian", 0, "")
		if len(got) != 1 || got[0].Languages != c.want {
			t.Errorf("%+v: %+v", c, got)
		}
	}
}
