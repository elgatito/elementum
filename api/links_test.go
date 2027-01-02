package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"
	"github.com/elgatito/elementum/xbmc/xbmctest"
)

// fakeKodi makes h answer for Kodi and its add-on, after stubKodi. It returns the methods that were called since the last call.
func fakeKodi(t *testing.T, h func(xbmctest.Request) any) func() []string {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	port := xbmctest.Serve(t, func(r xbmctest.Request) any {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method)
		return h(r)
	})
	xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort = port, port // stubKodi puts the old ones back
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		ret := calls
		calls = nil
		return ret
	}
}

func TestDetectPlayAction(t *testing.T) {
	old := *config.Get()
	t.Cleanup(func() { config.Update(func(c *config.Configuration) { *c = old }) })
	for _, c := range []struct {
		action      string
		force, auto bool
		want        string
	}{
		{action: "play", want: "play"},
		{action: "links", auto: true, want: "links"},
		{action: "links", force: true, auto: true, want: "play"},
		{action: "play", force: true, want: "links"},
		{action: "forceplay", force: true, want: "play"}, // from the context menu: the settings of the lists do not matter
		{action: "forcelinks", force: true, auto: true, want: "links"},
		{action: "download", force: true, auto: true, want: "download"},
		{action: "", auto: true, want: "play"}, // .strm files
		{action: "", want: "links"},
	} {
		config.Update(func(conf *config.Configuration) { conf.ForceLinkType, conf.ChooseStreamAutoShow = c.force, c.auto })
		if got := detectPlayAction(c.action, showType); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}

func TestLinkSearch(t *testing.T) {
	stubKodi(t, http.NotFound)
	calls := fakeKodi(t, func(r xbmctest.Request) any {
		switch r.Method {
		case "Dialog_Select_Large":
			return 1
		case "Dialog_Confirm_With_Timeout":
			return 0
		case "Keyboard":
			return "my query"
		}
		return nil
	})
	oldTimeout := xbmc.DialogAutoclose
	xbmc.DialogAutoclose = 30
	t.Cleanup(func() { xbmc.DialogAutoclose = oldTimeout })
	cfg := config.Get()
	cfg.UseCacheSearch, cfg.UseCacheSelection, cfg.CacheSearchDuration, cfg.ProvidersSource = true, true, 60, providers.SourceKodi
	torrent := func(c string) *bittorrent.TorrentFile {
		hash := strings.Repeat(c, 40)
		return &bittorrent.TorrentFile{URI: "magnet:?xt=urn:btih:" + hash, InfoHash: hash, Title: c, Name: c}
	}

	questions := []string{"Dialog_Select_Large", "Dialog_Confirm_With_Timeout", "Keyboard", "Player_Open"}
	for i, c := range []struct {
		name, action, query string
		chosen              bool   // a torrent was chosen earlier
		route, torrent      string // it redirects to, none without a route
		asked               []string
	}{
		{name: "first one", action: "play", route: "play", torrent: "a"},
		{name: "chosen in the dialog", action: "links", route: "play", torrent: "b", asked: questions[:1]},
		{name: "download", action: "download", route: "download", torrent: "b", asked: questions[:1]},
		{name: "opened in Kodi", action: "play", query: "external=1", asked: questions[3:]},
		{name: "a list asks nothing", action: "links", query: "list=1", chosen: true},
		{name: "own search is asked for", action: "play", query: "custom=1", asked: questions[2:3]},
		{name: "earlier choice refused", action: "play", chosen: true, route: "play", torrent: "a", asked: questions[1:2]},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := strconv.Itoa(i + 1)
			if err := providers.SetCachedTorrents(id, []*bittorrent.TorrentFile{torrent("a"), torrent("b")}); err != nil {
				t.Fatal(err)
			}
			if c.chosen {
				AddToTorrentsMap(id, torrent("b"))
			}
			w := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(w)
			ctx.Request = httptest.NewRequest("GET", "/?"+c.query, nil)
			ctx.Request.Header.Set("User-Agent", "plugin.video.elementum")
			calls()
			linkSearch{title: "Film", id: id, cacheKey: id, params: []string{"tmdb", id}, search: func() []*bittorrent.TorrentFile {
				t.Error("searched again")
				return nil
			}}.runMedia(ctx, &xbmc.XBMCHost{Host: "127.0.0.1"}, c.action)

			want := ""
			if c.route != "" {
				want = URLQuery(URLForXBMC("/%s", c.route), "doresume", "true", "tmdb", id, "uri", torrent(c.torrent).URI)
			}
			if got := w.Header().Get("Location"); got != want {
				t.Errorf("redirected to %q, want %q", got, want)
			}
			asked := slices.DeleteFunc(calls(), func(m string) bool { return !slices.Contains(questions, m) })
			if !slices.Equal(asked, c.asked) {
				t.Errorf("Kodi was called for %v, want %v", asked, c.asked)
			}
			if c.query == "list=1" && strings.Count(w.Body.String(), `"is_playable":true`) != 2 {
				t.Errorf("list: %s", w.Body)
			}
		})
	}
}

// A page that does not exist stopped the request with a panic.
func TestKodiLibraryPages(t *testing.T) {
	open := stubKodi(t, http.NotFound)
	tmdbAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		fmt.Fprintf(w, `{"id": %s, "title": "T%s", "name": "T%s", "overview": "o"}`, id, id, id)
	}))
	t.Cleanup(tmdbAPI.Close)
	reqapi.TMDBAPI.Endpoint = tmdbAPI.URL
	oldVersion := xbmc.KodiVersion
	xbmc.KodiVersion = 21
	t.Cleanup(func() { xbmc.KodiVersion = oldVersion })
	fakeKodi(t, func(r xbmctest.Request) any {
		var items []any
		for i := range 4 {
			items = append(items, map[string]any{"uniqueid": map[string]any{"elementum": fmt.Sprint(i + 1)}})
		}
		items = append(items, map[string]any{"uniqueid": map[string]any{"imdb": "tt1"}}) // not of Elementum
		switch r.Method {
		case "VideoLibrary.GetMovies":
			return map[string]any{"movies": items, "limits": map[string]any{"total": len(items)}}
		case "VideoLibrary.GetTVShows":
			return map[string]any{"tvshows": items, "limits": map[string]any{"total": len(items)}}
		}
		return nil
	})
	for _, list := range []string{"/movies/library", "/shows/library"} {
		for page, want := range map[string]int{"1": 4, "2": 1, "3": 0, "0": 4, "-1": 4, "9223372036854775807": 0} { // three of a page and the next page
			if got := open(list + "?page=" + page); len(got) != want {
				t.Errorf("%s, page %s: %v", list, page, labels(got))
			}
		}
	}
}

// All that is in the Elementum library is on one page, by name.
func TestElementumLibrary(t *testing.T) {
	open := stubKodi(t, http.NotFound)
	tmdbAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(filepath.Base(r.URL.Path))
		fmt.Fprintf(w, `{"id": %d, "title": "T%d", "name": "T%d", "overview": "o"}`, id, 9-id, 9-id)
	}))
	t.Cleanup(tmdbAPI.Close)
	reqapi.TMDBAPI.Endpoint = tmdbAPI.URL
	for _, mediaType := range []int{library.MovieType, library.ShowType} {
		for id := 1; id <= 5; id++ { // more than on a page
			li := database.LibraryItem{Key: database.LibraryItemKey(mediaType, id), ID: id, ShowID: id, MediaType: mediaType, State: library.StateActive}
			if err := database.GetStormDB().Save(&li); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, address := range []string{"/movies/elementum_library", "/shows/elementum_library"} {
		got := ""
		for _, i := range open(address) {
			got += i.Label + " "
		}
		if got != "T4 T5 T6 T7 T8 " {
			t.Errorf("%s: %s", address, got)
		}
	}
}

// TMDB can answer without an id, and there is nothing to assign the torrent to then.
func TestAssignWithoutID(t *testing.T) {
	stubKodi(t, http.NotFound)
	tmdbAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"name": "S", "overview": "o"}`) }))
	t.Cleanup(tmdbAPI.Close)
	reqapi.TMDBAPI.Endpoint = tmdbAPI.URL
	routes := Routes(nil, nil)
	for path, want := range map[string]int{
		"/context/torrents/assign/abc/tmdb/show/5/season/1": http.StatusOK,
		"/torrents/assign/abc/x":                            http.StatusBadRequest,
		"/torrents/assign/abc/0":                            http.StatusBadRequest,
	} {
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want || w.Header().Get("Location") != "" {
			t.Errorf("%s: %d %s", path, w.Code, w.Header().Get("Location"))
		}
	}
}

// A whole show of the Kodi library plays its next episode. The address it had never existed.
func TestContextPlayShow(t *testing.T) {
	stubKodi(t, http.NotFound)
	tmdbAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/season/") {
			fmt.Fprint(w, `{"season_number": 1, "episodes": [{"episode_number": 1, "name": "E", "overview": "o", "air_date": "2001-01-01"}]}`)
			return
		}
		fmt.Fprint(w, `{"id": 7002, "name": "S", "overview": "o", "seasons": [{"season_number": 1, "episode_count": 1}]}`)
	}))
	t.Cleanup(tmdbAPI.Close)
	reqapi.TMDBAPI.Endpoint = tmdbAPI.URL
	oldShows := uid.Get().Shows
	uid.Get().Shows = []*uid.Show{{Title: "S", UIDs: &uid.UniqueIDs{Kodi: 5, TMDB: 7002}}}
	t.Cleanup(func() { uid.Get().Shows = oldShows })
	routes := gin.New()
	known := Routes(&bittorrent.Service{}, nil).Routes()

	routes.GET("/context/media/:media/:kodiID/:action", ContextPlaySelector(nil))
	for _, c := range []struct {
		action, want string
		auto         bool
	}{
		{"play", "/show/7002/season/1/episode/1/forcelinks/S%20S01E01", false},
		{"play", "/show/7002/season/1/episode/1/forceplay/S%20S01E01", true},
		{"play?custom=1", "/show/7002/season/1/episode/1/forcelinks/S%20S01E01?custom=1", false},
		{"download", "/show/7002/season/1/episode/1/download/S%20S01E01", true},
		{"watched", "/show/7002/watched/S", true},
	} {
		config.Get().ChooseStreamAutoShow = c.auto
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, httptest.NewRequest("GET", "/context/media/tvshow/5/"+c.action, nil))
		got := strings.TrimSuffix(strings.TrimPrefix(w.Header().Get("Location"), "plugin://test"), "?") // URLQuery always adds one
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.action, got, c.want)
		}
	}
	for _, path := range []string{"/show/:showId/season/:season/episode/:episode/forcelinks/*ident", "/show/:showId/watched/*ident"} {
		if !slices.ContainsFunc(known, func(r gin.RouteInfo) bool { return r.Path == path }) {
			t.Errorf("no route %s", path)
		}
	}
}
