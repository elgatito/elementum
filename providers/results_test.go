package providers

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zeebo/bencode"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"
)

const testHash = "0123456789abcdef0123456789abcdef01234567"

// change sets the configuration for one test.
func change(t *testing.T, set func(c *config.Configuration)) {
	c := config.Get()
	old := *c
	set(c)
	t.Cleanup(func() { *c = old })
}

func process(torrents ...*bittorrent.TorrentFile) []*bittorrent.TorrentFile {
	ch := make(chan *bittorrent.TorrentFile, len(torrents))
	for _, t := range torrents {
		ch <- t
	}
	close(ch)
	return processLinks(nil, ch, SortMovies, true)
}

// decoded is a result as it comes from a provider.
func decoded(t *testing.T, js string) *bittorrent.TorrentFile {
	f := &bittorrent.TorrentFile{}
	if err := f.UnmarshalJSON([]byte(js)); err != nil {
		t.Fatal(err)
	}
	return f
}

// Sites write the info hash in upper or lower case, or in base32: it is one torrent.
func TestSameTorrentIsMerged(t *testing.T) {
	upper := strings.ToUpper(testHash)
	got := process(
		decoded(t, `{"uri":"magnet:?xt=urn:btih:`+upper+`","info_hash":"`+upper+`","provider":"A","seeds":1}`),
		decoded(t, `{"uri":"magnet:?xt=urn:btih:`+testHash+`","provider":"B","seeds":2}`),
		decoded(t, `{"uri":"magnet:?xt=urn:btih:AERUKZ4JVPG66AJDIVTYTK6N54ASGRLH","info_hash":"AERUKZ4JVPG66AJDIVTYTK6N54ASGRLH","provider":"C","seeds":3}`),
	)
	if len(got) != 1 || got[0].InfoHash != testHash || got[0].Seeds != 3 {
		t.Fatalf("want one torrent with hash %s, got %d: %+v", testHash, len(got), got)
	}
}

func TestMagnetTrackers(t *testing.T) {
	const tracker = "http://t/announce?a=1&b=2"
	got := process(&bittorrent.TorrentFile{URI: "magnet:?xt=urn:btih:" + testHash, InfoHash: testHash, Trackers: []string{tracker}})
	if again := bittorrent.NewTorrentFile(got[0].URI); !slices.Equal(again.Trackers, []string{tracker}) {
		t.Errorf("the link has the trackers %q, want %q", again.Trackers, tracker)
	}
}

// One private torrent on two trackers: each result announces to its own tracker, with the user's key for it. What
// Elementum does not know in the file, as the web seeds, stays there, and so does the info hash.
func TestPrivateTorrentFiles(t *testing.T) {
	change(t, func(c *config.Configuration) {
		c.Info, c.InternalProxyEnabled, c.UseCacheTorrents = &xbmc.AddonInfo{TempPath: t.TempDir()}, false, true
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := "http://tracker" + r.URL.Path + "?key=1"
		fmt.Fprintf(w, "d8:announce%d:%s4:infod6:lengthi5e4:name1:a12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaa7:privatei1ee8:url-list9:http://w/e", len(a), a)
	}))
	defer srv.Close()

	for _, search := range []string{"first", "again, from the saved files"} {
		got := process(
			&bittorrent.TorrentFile{URI: srv.URL + "/A", Provider: "A", Name: "a", Seeds: 2, InfoHash: "../wrong"},
			&bittorrent.TorrentFile{URI: srv.URL + "/B", Provider: "B", Name: "a", Seeds: 1},
		)
		if len(got) != 2 {
			t.Fatalf("%s: got %d torrents, want 2", search, len(got))
		}
		for _, f := range got {
			b, err := os.ReadFile(f.URI)
			if err != nil {
				t.Fatal(err)
			}
			var file map[string]any
			if err := bencode.DecodeBytes(b, &file); err != nil {
				t.Fatal(err)
			}
			if got, want := fmt.Sprint(file["announce-list"]), "[[http://tracker/"+f.Provider+"?key=1]]"; got != want {
				t.Errorf("%s: %s announces to %s, want %s", search, f.Provider, got, want)
			}
			if file["url-list"] != "http://w/" || file["title"] != "a" {
				t.Errorf("%s: %s has web seed %v, title %v", search, f.Provider, file["url-list"], file["title"])
			}
			again := &bittorrent.TorrentFile{}
			if err := again.LoadFromBytes(b); err != nil || again.InfoHash != f.InfoHash || len(f.InfoHash) != 40 {
				t.Errorf("%s: info hash %q became %q, %v", search, f.InfoHash, again.InfoHash, err)
			}
		}
	}
}

// What a provider sends as trackers must not replace those of the file: a private torrent has no other way to peers.
func TestTrackersOfProviderAndFile(t *testing.T) {
	change(t, func(c *config.Configuration) {
		c.Info, c.InternalProxyEnabled = &xbmc.AddonInfo{TempPath: t.TempDir()}, false
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "d8:announce14:http://a/?key=4:infod6:lengthi5e4:name1:a12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaa7:privatei1eee")
	}))
	defer srv.Close()

	got := process(&bittorrent.TorrentFile{URI: srv.URL + "/A", Provider: "A", Name: "a", Trackers: []string{"http://b/"}})
	if len(got) != 1 {
		t.Fatalf("got %d torrents, want 1", len(got))
	}
	b, _ := os.ReadFile(got[0].URI)
	again := &bittorrent.TorrentFile{}
	if err := again.LoadFromBytes(b); err != nil || !slices.Equal(again.Trackers, []string{"http://b/", "http://a/?key="}) {
		t.Errorf("the file has the trackers %q, %v", again.Trackers, err)
	}
}

// Equal torrents come in one order, not in another one with each search.
func TestSearchOrder(t *testing.T) {
	list := func() (out []*bittorrent.TorrentFile) {
		for i := range 20 {
			hash := fmt.Sprintf("%040d", i)
			out = append(out, &bittorrent.TorrentFile{URI: "magnet:?xt=urn:btih:" + hash, InfoHash: hash, Seeds: int64(i % 3), Resolution: i % 2, SizeParsed: uint64(i % 4)})
		}
		return out
	}
	for mode := range 4 {
		for resolution := range 4 {
			change(t, func(c *config.Configuration) {
				c.SortingModeMovies, c.ResolutionPreferenceMovies = mode, resolution
			})
			want := process(list()...)
			for range 5 {
				l := list()
				slices.Reverse(l)
				if got := process(l...); !reflect.DeepEqual(got, want) {
					t.Fatalf("mode %d, resolution %d: another order", mode, resolution)
				}
			}
			first, last := want[0], want[len(want)-1]
			switch {
			case mode == SortBySize && first.SizeParsed != 3,
				mode == SortBySeeders && first.Seeds != 2,
				mode == SortByResolution && resolution == Sort1080p720p480p && (first.Resolution != 1 || last.Resolution != 0),
				mode == SortByResolution && resolution == Sort480p720p1080p && (first.Resolution != 0 || last.Resolution != 1):
				t.Errorf("mode %d, resolution %d: first %+v, last %+v", mode, resolution, first, last)
			}
		}
	}
}

// Each provider gets a search object made from the same episode: making one must not change it for the next.
func TestEpisodeSearchObject(t *testing.T) {
	show := &tmdb.Show{ExternalIDs: &tmdb.ExternalIDs{}, Seasons: tmdb.SeasonList{{Season: 1, EpisodeCount: 12}, {Season: 2, EpisodeCount: 12}}}
	episode := &tmdb.Episode{SeasonNumber: 2, EpisodeNumber: 15}
	season := &tmdb.Season{Season: 2, Episodes: tmdb.EpisodeList{{EpisodeNumber: 13}, episode}}
	for i := range 2 {
		o := NewAddonSearcher(nil, "x", "x").GetEpisodeSearchObject(show, season, episode)
		if o.Season != 2 || o.Episode != 3 || o.AbsoluteNumber != 15 {
			t.Errorf("provider %d searches S%dE%d, absolute %d, want S2E3, 15", i+1, o.Season, o.Episode, o.AbsoluteNumber)
		}
	}
}

func TestSearchTitles(t *testing.T) {
	change(t, func(c *config.Configuration) { c.Language = "ru-RU" })
	got := searchTitles("Kimetsu no Yaiba", "JA", "Клинок (2019)", []*tmdb.AlternativeTitle{
		{Iso3166_1: "US", Title: "Demon Slayer"},
		{Iso3166_1: "JP", Title: "Kimetsu", Type: "Romaji"},
		{Iso3166_1: "JP", Title: "鬼滅の刃"},
	}, []*tmdb.Translation{
		{Iso3166_1: "FR", Iso639_1: "fr", Data: &tmdb.TranslationData{Name: "Les Rôdeurs"}},
		{Iso3166_1: "DE", Iso639_1: "de", Data: &tmdb.TranslationData{Title: "Der Film!"}},
		{Iso3166_1: "ES", Iso639_1: "es", Data: &tmdb.TranslationData{}},
		{Iso3166_1: "IT", Iso639_1: "it"},
	})
	want := map[string]string{
		"original": "kimetsu no yaiba", "source": "Kimetsu no Yaiba", "ja": "kimetsu no yaiba", "ru-ru": "клинок",
		"us": "demon slayer", "en": "demon slayer", "jp": "kimetsu", "fr": "les rôdeurs", "de": "der film",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// TMDB can answer without the ids of other sites, the search goes on by the title.
func TestSearchWithoutExternalIDs(t *testing.T) {
	as := NewAddonSearcher(nil, "127.0.0.1:1", "test")
	show := &tmdb.Show{Entity: tmdb.Entity{ID: 5, OriginalName: "Dark"}}
	season, episode := &tmdb.Season{Season: 1}, &tmdb.Episode{SeasonNumber: 1, EpisodeNumber: 2}
	if o := as.GetSeasonSearchObject(show, season); o.Title != "dark" || o.IMDBId != "" || o.TVDBId != 0 {
		t.Errorf("season: %+v", o)
	}
	if o := as.GetEpisodeSearchObject(show, season, episode); o.Title != "dark" || o.IMDBId != "" || o.TVDBId != 0 {
		t.Errorf("episode: %+v", o)
	}
}

// Providers choose the language themselves, and fall back to others. So they need the titles in all languages, also of what
// is cached without the descriptions in the languages the user does not have.
func TestTitlesInAllLanguages(t *testing.T) {
	change(t, func(c *config.Configuration) { c.Language, c.SecondLanguage = "ru", "" })
	const translations = `"translations": {"translations": [
		{"iso_3166_1": "RU", "iso_639_1": "ru", "data": {"KEY": "Фильм", "overview": "ru"}},
		{"iso_3166_1": "KR", "iso_639_1": "ko", "data": {"KEY": "영화", "overview": "ko"}},
		{"iso_3166_1": "BR", "iso_639_1": "pt", "data": {"KEY": "O Filme", "overview": "br"}},
		{"iso_3166_1": "PT", "iso_639_1": "pt", "data": {"KEY": "A Fita", "overview": "pt"}}]}}`
	answers := map[string]string{
		"/movie/5": `{"id": 5, "original_title": "Film", "original_language": "fr", "alternative_titles": {"titles": [{"iso_3166_1": "JP", "title": "Eiga", "type": "Romaji"}]}, ` +
			strings.ReplaceAll(translations, "KEY", "title"),
		"/tv/5": `{"id": 5, "original_name": "Film", "original_language": "fr", "alternative_titles": {"results": [{"iso_3166_1": "JP", "title": "Eiga", "type": "Romaji"}]}, ` +
			strings.ReplaceAll(translations, "KEY", "name"),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, answers[r.URL.Path]) }))
	defer srv.Close()
	defer func(old string) { reqapi.TMDBAPI.Endpoint = old }(reqapi.TMDBAPI.Endpoint)
	reqapi.TMDBAPI.Endpoint = srv.URL

	movie, show := tmdb.GetMovie(5, "ru"), tmdb.GetShow(5, "ru")
	if movie == nil || show == nil || movie.Translations.Translations[1].Data.Overview != "" || show.Translations.Translations[1].Data.Overview != "" {
		t.Fatalf("the test needs items without the Korean description: %+v, %+v", movie, show)
	}
	var cachedMovie *tmdb.Movie
	var cachedShow *tmdb.Show
	for from, to := range map[any]any{movie: &cachedMovie, show: &cachedShow} {
		b, err := cache.MarshalMsg(nil, from)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cache.UnmarshalMsg(b, to); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{
		"original": "film", "source": "Film", "fr": "film", "jp": "eiga",
		"ru": "фильм", "ko": "영화", "kr": "영화", "br": "o filme", "pt": "a fita",
	}
	searcher := NewAddonSearcher(nil, "x", "x")
	for name, got := range map[string]map[string]string{
		"movie": searcher.GetMovieSearchObject(movie).Titles, "cached movie": searcher.GetMovieSearchObject(cachedMovie).Titles,
		"show": showTitles(show), "cached show": showTitles(cachedShow),
	} {
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got  %q\nwant %q", name, got, want)
		}
	}
}

func TestMovieYears(t *testing.T) {
	movie := &tmdb.Movie{ReleaseDates: &tmdb.ReleaseDatesResults{Results: []*tmdb.ReleaseDates{
		{Iso3166_1: "US", ReleaseDates: []*tmdb.ReleaseDate{{ReleaseDate: "2020-01-01"}, {ReleaseDate: "2018-05-05"}, nil, {}}},
		{Iso3166_1: "DE", ReleaseDates: []*tmdb.ReleaseDate{{ReleaseDate: ""}}},
	}}}
	movie.ReleaseDate = "2019-01-01"
	for lowest, year := range map[bool]int{false: 2019, true: 2018} {
		change(t, func(c *config.Configuration) { c.ProviderUseLowestReleaseDate = lowest })
		o := NewAddonSearcher(nil, "x", "x").GetMovieSearchObject(movie)
		if want := map[string]int{"original": year, "us": 2018}; o.Year != year || !reflect.DeepEqual(o.Years, want) {
			t.Errorf("lowest %t: year %d, years %v, want %d, %v", lowest, o.Year, o.Years, year, want)
		}
	}
}

// An add-on that sends its results twice must not break Elementum, nor may the second ones get to another search.
func TestCallbackTwice(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/callbacks/:cid", CallbackHandler)
	cid, c := GetCallback()
	for _, body := range []string{"first", "second"} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/callbacks/"+cid, strings.NewReader(body)))
	}
	if got := string(<-c); got != "first" {
		t.Errorf("got %q", got)
	}
}

// A search does not wait for an add-on that could not be started.
func TestAddonNotStarted(t *testing.T) {
	kodi, err := net.Listen("tcp", "127.0.0.1:0") // hangs up at once
	if err != nil {
		t.Fatal(err)
	}
	defer kodi.Close()
	go func() {
		for {
			conn, err := kodi.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	old := xbmc.XBMCJSONRPCPort
	_, xbmc.XBMCJSONRPCPort, _ = net.SplitHostPort(kodi.Addr().String())
	defer func() { xbmc.XBMCJSONRPCPort = old }()
	change(t, func(c *config.Configuration) { c.CustomProviderTimeoutEnabled, c.CustomProviderTimeout = true, 20 })

	start := time.Now()
	if _, ok := NewAddonSearcher(&xbmc.XBMCHost{Host: "127.0.0.1"}, "x", "script.elementum.x").callRaw("search", nil); ok {
		t.Error("an answer without Kodi")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("waited %s", d)
	}
	if len(callbacks) != 0 {
		t.Errorf("%d callbacks are left", len(callbacks))
	}
}
