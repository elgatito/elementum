package jsonapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/jellyfin"
	"github.com/elgatito/elementum/xbmc"
)

func playURL(path string) string { return path + "?token=" + jellyfin.Token(path) }

// readySession is the session of a play URL's item, already buffered.
func readySession(id string, req PlaybackRequest) *session {
	sess := addSession(id, PlaybackStateReady)
	sess.req, sess.item = req, item(&req)
	sess.file = &bittorrent.File{Index: 3}
	return sess
}

func TestPlayToken(t *testing.T) {
	resetSessions(t)
	oldLogin, oldPassword := config.Args.LocalLogin, config.Args.LocalPassword
	config.Args.LocalLogin, config.Args.LocalPassword = "user", "pass" // play URLs must not need it
	t.Cleanup(func() { config.Args.LocalLogin, config.Args.LocalPassword = oldLogin, oldPassword })
	r := playbackEngine()

	season, episode := 2, 5
	readySession("MOVIE", PlaybackRequest{Type: PlaybackTypeMovie, TmdbId: 603})

	movie, ep := jellyfin.MoviePath(603), jellyfin.EpisodePath(1396, 2, 5)
	for name, target := range map[string]string{
		"no token":          movie,
		"wrong token":       movie + "?token=" + jellyfin.Token(ep),
		"junk token":        movie + "?token=x",
		"other movie":       jellyfin.MoviePath(604) + "?token=" + jellyfin.Token(movie),
		"other episode":     jellyfin.EpisodePath(1396, 2, 6) + "?token=" + jellyfin.Token(ep),
		"episode, movie id": "/api/play/shows/1396/seasons/2/episodes/x?token=" + jellyfin.Token(ep),
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			if w := serve(r, method, target, ""); w.Code != http.StatusForbidden {
				t.Errorf("%s %s: %d, want 403", method, name, w.Code)
			}
		}
	}

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		w := serve(r, method, playURL(movie), "")
		want := streamURL("tv.example:65220", "MOVIE", 3, 0)[:len("http://tv.example:65220/api/stream/MOVIE/3?exp=")]
		if loc := w.Header().Get("Location"); w.Code != http.StatusFound || len(loc) < len(want) || loc[:len(want)] != want {
			t.Errorf("%s: %d Location %q, want 302 to %s...", method, w.Code, loc, want)
		}
	}

	readySession("EPISODE", PlaybackRequest{Type: PlaybackTypeEpisode, TmdbId: 1396, Season: &season, Episode: &episode})
	w := serve(r, http.MethodGet, playURL(ep), "")
	if w.Code != http.StatusFound || w.Header().Get("Location")[:len("http://tv.example:65220/api/stream/EPISODE/")] != "http://tv.example:65220/api/stream/EPISODE/" {
		t.Errorf("episode: %d %v", w.Code, w.Header())
	}
}

func TestPlaySessionReuse(t *testing.T) {
	resetSessions(t)
	movie := PlaybackRequest{Type: PlaybackTypeMovie, TmdbId: 603}
	for _, state := range []PlaybackState{PlaybackStateResolving, PlaybackStateReady} {
		sess := readySession("S", movie)
		sess.state = state
		got, f := playSession(nil, &movie, nil)
		if f != nil || got != sess {
			t.Errorf("%s: got %v, %v; want the session", state, got, f)
		}
	}
	// Another item does not reuse it: it searches (the fake finds nothing, or no provider is available).
	other := PlaybackRequest{Type: PlaybackTypeMovie, TmdbId: 604}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	searched := false
	got, f := playSession(c, &other, func(*xbmc.XBMCHost, string) ([]*bittorrent.TorrentFile, *failure) {
		searched = true
		return nil, nil
	})
	if got != nil || f == nil || (searched && f != notFoundStream) {
		t.Errorf("another movie: got %v, %v", got, f)
	}
	// Same id, another kind of item.
	season, episode := 1, 1
	if item(&movie) == item(&PlaybackRequest{Type: PlaybackTypeEpisode, TmdbId: 603, Season: &season, Episode: &episode}) {
		t.Error("a movie and an episode of the same id share an item")
	}
}

func TestLargest(t *testing.T) {
	files := []PlaybackFile{{Index: 4, SizeBytes: 100}, {Index: 7, SizeBytes: 900}, {Index: 9, SizeBytes: 300}}
	if got := largest(files); got != 7 {
		t.Errorf("got %d, want 7", got)
	}
	if got := largest(files[:1]); got != 4 {
		t.Errorf("got %d, want 4", got)
	}
}

func TestPlayIdle(t *testing.T) {
	resetSessions(t)
	now := time.Now()
	api, play := addSession("API", PlaybackStateReady), addSession("PLAY", PlaybackStateReady)
	api.seen, play.seen, play.idle = now.Add(-2*idleTimeout), now.Add(-2*idleTimeout), playIdle
	sessions.Lock()
	sessions.byID["API"] = api // addSession made PLAY the active one and stopped API; reap deletes both entries anyway
	sessions.Unlock()
	reap(now)
	sessions.Lock()
	_, playKept := sessions.byID["PLAY"]
	_, apiKept := sessions.byID["API"]
	playState := play.state
	sessions.Unlock()
	if !playKept {
		t.Error("play session reaped after the API idle timeout")
	}
	if apiKept {
		t.Error("API session kept")
	}
	if playState == PlaybackStateStopped {
		t.Error("play session stopped early")
	}
	reap(now.Add(playIdle))
	sessions.Lock()
	defer sessions.Unlock()
	if play.state != PlaybackStateStopped {
		t.Error("play session not stopped once idle")
	}
}
