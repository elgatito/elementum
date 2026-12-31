package bittorrent

import (
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/xbmc"
	"github.com/elgatito/elementum/xbmc/xbmctest"
)

// kodiPlaying starts a Kodi that plays the file, at the position in seconds of an hour.
func kodiPlaying(t *testing.T, file *string, position *int) *xbmc.XBMCHost {
	t.Helper()
	oldKodi, oldAddon := xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort
	t.Cleanup(func() { xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort = oldKodi, oldAddon })
	xbmc.XBMCJSONRPCPort = xbmctest.Serve(t, func(req xbmctest.Request) any {
		switch req.Method {
		case "Player.GetProperties":
			return map[string]any{"time": map[string]int{"seconds": *position}, "totaltime": map[string]int{"hours": 1}}
		case "XBMC.GetInfoBooleans":
			return map[string]bool{"Player.HasMedia": *file != ""}
		}
		return map[string]any{}
	})
	xbmc.XBMCExJSONRPCPort = xbmctest.Serve(t, func(req xbmctest.Request) any {
		if req.Method == "Player_GetPlayingFile" {
			return *file
		}
		return ""
	})
	return &xbmc.XBMCHost{Host: "127.0.0.1"}
}

// Kodi goes to the next episode without a stop, and tells its position before this player knows that.
func TestPositionOfNextEpisodeIsNotTaken(t *testing.T) {
	file, position := "http://127.0.0.1:65220/files/show/1.mkv", 3500
	p := &Player{t: &Torrent{}, p: &PlayerParams{}, chosenFile: &File{Path: "show/1.mkv"}, xbmcHost: kodiPlaying(t, &file, &position)}
	if !p.updateWatchTimes() || p.p.WatchedTime != 3500 || !p.IsWatched() {
		t.Fatalf("at %v of %v", p.p.WatchedTime, p.p.VideoDuration)
	}
	file, position = "http://127.0.0.1:65220/files/show/2.mkv", 5
	if p.updateWatchTimes() || p.p.WatchedTime != 3500 {
		t.Errorf("at %v after the next episode has started", p.p.WatchedTime)
	}
	if file = ""; p.updateWatchTimes() {
		t.Error("plays without a file")
	}
}

// The player of the next episode can start before the one of the last episode has noticed the end: that must not stop or
// remove the torrent.
func TestNextEpisodeKeepsPlaying(t *testing.T) {
	tor := newTestTorrent(t)
	tor.Service.config = &config.Configuration{}
	tor.Service.q.Add(tor)
	newPlayer := func(watched float64) *Player {
		p := NewPlayer(tor.Service, PlayerParams{External: true, WatchedProgress: watched, VideoDuration: 3600}, nil)
		p.SetTorrent(tor)
		return p
	}
	last, next := newPlayer(99), newPlayer(0)
	ended := make(chan struct{})
	tor.playing.Add(1)
	go func() {
		<-last.closer.C()
		tor.playing.Add(-1)
		close(ended)
	}()
	tor.playing.Add(1)
	tor.HasNextFile.Store(true) // there is one more episode

	last.Close()
	<-ended
	if !tor.IsPlaying() || tor.IsNextFile.Load() || tor.Closer.IsSet() {
		t.Errorf("playing %v, waits for the next file %v, removed %v", tor.IsPlaying(), tor.IsNextFile.Load(), tor.Closer.IsSet())
	}
	// The last one that closes decides about the torrent
	tor.playing.Add(-1)
	next.p.WatchedProgress = 99
	next.Close()
	if !tor.IsNextFile.Load() || tor.PlayerAttached.Load() != 0 {
		t.Errorf("waits for the next file %v, %d players", tor.IsNextFile.Load(), tor.PlayerAttached.Load())
	}
	time.Sleep(50 * time.Millisecond) // the players are detached
}
