package api

import (
	"net"
	"testing"
	"time"

	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/xbmc"
)

// The resume point goes to the Kodi that asked for the list, not to the one next to Elementum.
func TestSetMovieItemProgressUsesRequestHost(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()

	lib := uid.Get()
	oldPort, oldLocal, oldMovies := xbmc.XBMCJSONRPCPort, xbmc.XBMCLocalHost, lib.Movies
	defer func() { xbmc.XBMCJSONRPCPort, xbmc.XBMCLocalHost, lib.Movies = oldPort, oldLocal, oldMovies }()
	_, xbmc.XBMCJSONRPCPort, _ = net.SplitHostPort(l.Addr().String())
	xbmc.XBMCLocalHost = &xbmc.XBMCHost{Host: "127.0.0.1"} // nothing listens there
	lib.Movies = []*uid.Movie{{UIDs: &uid.UniqueIDs{TMDB: 550}, Resume: &uid.Resume{Position: 10, Total: 100}}}

	asked := make(chan struct{})
	go func() {
		if conn, err := l.Accept(); err == nil {
			close(asked)
			conn.Close()
		}
	}()
	setMovieItemProgress(&xbmc.XBMCHost{Host: "127.0.0.2"}, "plugin://x", 550)
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the requesting Kodi was not asked")
	}
}
