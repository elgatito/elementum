package jsonapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/tmdb"
)

func TestToTorrent(t *testing.T) {
	added := time.Unix(1700000000, 0)
	got := toTorrent(torrentInfo{
		hash: "08ADA5A7A6183AAE1E09D831DF6748D566095A10", name: "Sintel", size: 100, percent: 150, state: bittorrent.StatusSeeding,
		down: 1, up: 2, seeds: 3, peers: 4, added: added, players: 1,
		db: &database.BTItem{Type: "episode", ID: 7, ShowID: 42, Season: 2, Episode: 5},
	})
	if got.InfoHash != "08ada5a7a6183aae1e09d831df6748d566095a10" || got.State != TorrentStateSeeding || got.Progress != 1 ||
		got.AddedAt != 1700000000 || !got.HasPlayer || *got.TmdbId != 42 || *got.MediaType != TorrentMediaTypeEpisode || *got.Season != 2 || *got.Episode != 5 {
		t.Fatalf("%+v", got)
	}
	m := toTorrent(torrentInfo{state: bittorrent.StatusPaused, paused: true, db: &database.BTItem{Type: "movie", ID: 45745}})
	if m.State != TorrentStatePaused || !m.Paused || *m.TmdbId != 45745 || *m.MediaType != TorrentMediaTypeMovie || m.Season != nil || m.HasPlayer {
		t.Fatalf("%+v", m)
	}
	if u := toTorrent(torrentInfo{state: 99}); u.TmdbId != nil || u.MediaType != nil || u.State != TorrentStateQueued {
		t.Fatalf("%+v", u)
	}
}

func TestToTorrentRatios(t *testing.T) {
	got := toTorrent(torrentInfo{percent: 100, stats: torrentStats{downloaded: 100, uploaded: 150, seedsTotal: 9, peersTotal: 8, activeSeconds: 300, finishedSeconds: 200}})
	if got.Ratio != 1.5 || got.TimeRatio != 2 || got.SeedingTimeS != 200 || got.SeedsTotal != 9 || got.PeersTotal != 8 {
		t.Fatalf("%+v", got)
	}
	if n := toTorrent(torrentInfo{}); n.Ratio != 0 || n.TimeRatio != 0 { // no division by zero
		t.Fatalf("%+v", n)
	}
	if n := toTorrent(torrentInfo{stats: torrentStats{activeSeconds: 25, finishedSeconds: 23}}); n.TimeRatio != 0 { // the files were there
		t.Fatalf("%+v", n)
	}
}

func TestTorrentStatesMatchStatusConstants(t *testing.T) {
	want := map[int]TorrentState{
		bittorrent.StatusQueued: TorrentStateQueued, bittorrent.StatusChecking: TorrentStateChecking, bittorrent.StatusFinding: TorrentStateFinding,
		bittorrent.StatusDownloading: TorrentStateDownloading, bittorrent.StatusFinished: TorrentStateFinished, bittorrent.StatusSeeding: TorrentStateSeeding,
		bittorrent.StatusAllocating: TorrentStateAllocating, bittorrent.StatusStalled: TorrentStateStalled, bittorrent.StatusPaused: TorrentStatePaused,
		bittorrent.StatusBuffering: TorrentStateBuffering, bittorrent.StatusPlaying: TorrentStatePlaying,
	}
	if len(want) != len(bittorrent.StatusStrings) || len(torrentStates) != len(want) {
		t.Fatalf("%d states, %d statuses", len(torrentStates), len(bittorrent.StatusStrings))
	}
	for code, state := range want {
		if toTorrent(torrentInfo{state: code}).State != state {
			t.Errorf("status %d is not %s", code, state)
		}
	}
}

func TestToTorrentUnknownIDsAndName(t *testing.T) {
	got := toTorrent(torrentInfo{hash: "ABCD", db: &database.BTItem{Type: "movie", ID: 0}})
	if got.Name != "abcd" || got.TmdbId != nil || got.MediaType != nil {
		t.Fatalf("%+v", got)
	}
	ep := toTorrent(torrentInfo{db: &database.BTItem{Type: "episode", ShowID: 3, Season: 0}})
	if *ep.TmdbId != 3 || *ep.Season != 0 || ep.Episode != nil {
		t.Fatalf("%+v", ep)
	}
}

// badRequest runs a handler on a recorded gin context and reports whether it answered 400 bad_request.
func badRequest(handler func(*gin.Context)) bool {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	handler(c)
	c.Writer.WriteHeaderNow()
	var e Error
	return w.Code == http.StatusBadRequest && json.Unmarshal(w.Body.Bytes(), &e) == nil && e.Error.Code == ErrorCodeBadRequest
}

func TestBadInfoHash(t *testing.T) {
	for _, h := range []string{"", "abc", "zz" + string(make([]byte, 38)), "08ada5a7a6183aae1e09d831df6748d566095a1"} {
		if _, f := findTorrent(h); f != badHash {
			t.Errorf("%q: %v", h, f)
		}
	}
	s := Server{}
	if !badRequest(func(c *gin.Context) { s.PauseTorrent(c, "x") }) {
		t.Error("pause")
	}
	if !badRequest(func(c *gin.Context) { s.RemoveTorrent(c, "x", RemoveTorrentParams{}) }) {
		t.Error("remove")
	}
	if !badRequest(func(c *gin.Context) { s.RecheckTorrent(c, "x") }) {
		t.Error("recheck")
	}
}

func TestStopSessions(t *testing.T) {
	sessions.Lock()
	a, b := &session{id: "a", hash: "h1", state: PlaybackStateReady}, &session{id: "b", hash: "h2", state: PlaybackStateReady}
	sessions.byID = map[string]*session{"a": a, "b": b}
	sessions.active = a
	sessions.Unlock()
	stopSessions(func(s *session) bool { return s.hash == "h1" })
	sessions.Lock()
	defer sessions.Unlock()
	if len(sessions.byID) != 1 || sessions.byID["b"] != b || a.state != PlaybackStateStopped || sessions.active != nil || b.state != PlaybackStateReady {
		t.Fatalf("%v %v", sessions.byID, a.state)
	}
	sessions.byID = map[string]*session{}
}

func TestToPerson(t *testing.T) {
	b, _ := os.ReadFile("testdata/person.json")
	var p tmdb.Person
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	got := toPerson(&p)
	if got.TmdbId != 6384 || got.Name != "Keanu Reeves" || *got.Profile != tmdb.ImageURL(p.ProfilePath, "w185") || got.Birthday.Format("2006-01-02") != "1964-09-02" ||
		got.Deathday != nil || got.Biography != "" || *got.PlaceOfBirth != "Beirut, Lebanon" || *got.KnownForDepartment != "Acting" {
		t.Fatalf("%+v", got)
	}
}

func TestPersonBadLang(t *testing.T) {
	lang := "english"
	if !badRequest(func(c *gin.Context) { Server{}.GetPerson(c, 1, GetPersonParams{Lang: &lang}) }) {
		t.Error("person")
	}
	if !badRequest(func(c *gin.Context) { Server{}.GetPersonCredits(c, 1, GetPersonCreditsParams{Lang: &lang}) }) {
		t.Error("credits")
	}
}

func TestAssignTorrentChecksTheItem(t *testing.T) {
	for _, b := range []string{
		`{"media_type": "show", "tmdb_id": 1}`, `{"media_type": "movie", "tmdb_id": 0}`, `{"media_type": "episode", "tmdb_id": 1}`,
		`{"media_type": "episode", "tmdb_id": 1, "season": -1}`, `{"media_type": "episode", "tmdb_id": 1, "season": 1, "episode": 0}`,
	} {
		if !badRequest(func(c *gin.Context) {
			c.Request = httptest.NewRequest(http.MethodPut, "/", strings.NewReader(b))
			Server{}.AssignTorrent(c, "08ada5a7a6183aae1e09d831df6748d566095a10")
		}) {
			t.Error(b)
		}
	}
}

func TestAddTorrentRefuses(t *testing.T) {
	add := func(body string) bool {
		return badRequest(func(c *gin.Context) {
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			Server{}.AddTorrent(c)
		})
	}
	const magnet = `"magnet:?xt=urn:btih:08ada5a7a6183aae1e09d831df6748d566095a10"`
	for _, b := range []string{
		``, `{`, `{}`, `{"uri": ""}`, `{"uri": "http://example.com/a.torrent"}`, `{"uri": "file:///etc/passwd"}`, `{"uri": "/etc/passwd"}`,
		`{"uri": ` + magnet + `, "item": {"media_type": "show", "tmdb_id": 1}}`,
		`{"uri": ` + magnet + `, "item": {"media_type": "movie"}}`,
		`{"uri": ` + magnet + `, "item": {"media_type": "episode", "tmdb_id": 1}}`,
		`{"uri": ` + magnet + `, "item": {"media_type": "episode", "tmdb_id": 1, "season": 1, "episode": 0}}`,
	} {
		if !add(b) {
			t.Error(b)
		}
	}
}
