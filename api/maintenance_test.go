package api

import (
	"encoding/base64"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/library/uid"
)

// Kodi refreshes a show by removing it and adding it again with its episodes. No scan finishes after that, so the
// shows have to be read because of the notification. During a scan they are read once, at its end.
func TestShowAddedInKodi(t *testing.T) {
	r := gin.New()
	r.Any("/notification", Notification(nil))
	pending := &uid.Get().Pending
	t.Cleanup(func() { pending.IsShows.Store(false); pending.IsMovies.Store(false) })

	// The last one plans something, so that its flag also tells the race detector that the others are done
	for _, c := range []struct {
		data          string
		shows, movies bool
	}{
		{`{"added":true,"item":{"id":4,"type":"tvshow"},"transaction":true}`, false, false},
		{`{"added":true,"item":{"id":4,"type":"musicvideo"}}`, false, false},
		{`{"added":true,"item":{"id":4,"type":"tvshow"}}`, true, false},
		{`{"added":true,"item":{"id":14,"type":"episode"}}`, true, false},
		{`{"added":true,"item":{"id":4,"type":"movie"}}`, false, true},
	} {
		pending.IsShows.Store(false)
		pending.IsMovies.Store(false)
		q := url.Values{"sender": {"xbmc"}, "method": {"VideoLibrary.OnUpdate"}, "data": {base64.StdEncoding.EncodeToString([]byte(c.data))}}
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/notification?"+q.Encode(), nil))
		time.Sleep(50 * time.Millisecond) // it is handled in the background
		if shows, movies := pending.IsShows.Load(), pending.IsMovies.Load(); shows != c.shows || movies != c.movies {
			t.Errorf("%s: shows planned %v, movies %v; want %v, %v", c.data, shows, movies, c.shows, c.movies)
		}
	}
}
