package bittorrent

import (
	"context"
	"testing"
	"time"

	"github.com/elgatito/elementum/ui"
)

func TestBufferWithoutKodiNeedsExternal(t *testing.T) {
	// Fails before touching the service, so a nil one is fine.
	if err := NewPlayer(nil, PlayerParams{}, nil).Buffer(); err != errNoXBMCHost {
		t.Fatalf("got %v, want errNoXBMCHost", err)
	}
}

func TestGetActivePlayerSkipsExternal(t *testing.T) {
	s := &Service{}
	tor := &Torrent{}
	s.AttachPlayer(&Player{t: tor, p: &PlayerParams{External: true}})
	if p := s.GetActivePlayer(); p != nil {
		t.Fatal("external player returned")
	}
	// The next episode of the same torrent starts before the last one has ended
	last, next := &Player{t: tor, p: &PlayerParams{}}, &Player{t: tor, p: &PlayerParams{}}
	s.AttachPlayer(last)
	if p := s.GetActivePlayer(); p != last {
		t.Fatal("Kodi player not returned")
	}
	s.AttachPlayer(next)
	s.DetachPlayer(last)
	if p := s.GetActivePlayer(); p != next {
		t.Fatal("the player of the next episode not returned")
	}
}

// An API session stopped while its reused torrent still waits for metadata: Close releases the torrent
// once, and Buffer must not release it again.
func TestStopReusedTorrentBeforeBuffer(t *testing.T) {
	s := &Service{}
	tor := &Torrent{infoHash: "abc"}
	kodi := &Player{s: s, t: tor, p: &PlayerParams{}}
	s.AttachPlayer(kodi)
	tor.PlayerAttached.Store(1) // Kodi plays it too, so nobody removes it

	p := NewPlayer(s, PlayerParams{External: true, ResumeHash: "abc"}, nil)
	p.SetTorrent(tor)
	p.Close()
	if err := p.Buffer(); err != errPlayerClosed {
		t.Fatalf("Buffer: %v, want errPlayerClosed", err)
	}
	p.Close()

	time.Sleep(50 * time.Millisecond) // Close detaches in a goroutine
	if n := tor.PlayerAttached.Load(); n != 1 {
		t.Fatalf("PlayerAttached %d, want 1", n)
	}
	if s.GetActivePlayer() != kodi {
		t.Fatal("API player detach dropped Kodi's player entry")
	}
	s.DetachPlayer(kodi)

	s.AttachPlayer(p) // stopped during processMetadata, attached afterwards
	if len(s.players) != 0 {
		t.Fatal("closed player was registered")
	}
}

// Only the client that plays is asked, and closing the player withdraws the question.
func TestExternalQuestionGoesToItsClient(t *testing.T) {
	ctx := context.Background()
	ui.Default.Poll(ctx, "other-tv", nil, 0)
	ui.Default.PollWeb(ctx, "playing-tab", nil, 0)
	p := NewPlayer(nil, PlayerParams{External: true, UIClient: "playing-tab"}, nil)
	done := make(chan bool)
	go func() {
		_, answered := p.confirm(ui.Question{Title: "t", Message: "m"})
		done <- answered
	}()

	ev := ui.Default.PollWeb(ctx, "playing-tab", nil, 5*time.Second)
	if len(ev) != 1 || ev[0].Kind != ui.KindConfirm || !p.Asking() {
		t.Fatalf("the playing tab got %+v, asking %v", ev, p.Asking())
	}
	if ev := ui.Default.Poll(ctx, "other-tv", nil, 0); len(ev) != 0 {
		t.Fatalf("another client got %+v", ev)
	}
	p.Close()
	if <-done || p.Asking() {
		t.Fatal("the question outlived the player")
	}
	if ev := ui.Default.PollWeb(ctx, "playing-tab", nil, time.Second); len(ev) != 1 || ev[0].Kind != ui.KindCancelled {
		t.Fatalf("the dialog stays open: %+v", ev)
	}
}
