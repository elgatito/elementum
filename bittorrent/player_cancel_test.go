package bittorrent

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/anacrolix/sync"

	"github.com/elgatito/elementum/broadcast"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/ui"
)

func TestCancelReachesEveryListenerOnce(t *testing.T) {
	p := NewPlayer(nil, PlayerParams{}, nil)
	buffer, done := p.bufferEvents.Listen()
	defer close(done)
	loop, loopDone := p.bufferEvents.Listen()
	defer close(loopDone)

	p.Cancel()
	p.Cancel()

	for _, c := range []<-chan error{buffer, loop} {
		select {
		case err := <-c:
			if err != ErrCancelled {
				t.Fatalf("got %v, want ErrCancelled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("cancel did not reach a listener")
		}
		select {
		case err := <-c:
			t.Fatalf("a second cancel was sent: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

type canceledDialog struct{}

func (canceledDialog) Update(int, string, string) {}
func (canceledDialog) Canceled() bool             { return true }
func (canceledDialog) Close()                     {}

func TestWatchCanceled(t *testing.T) {
	canceled := false
	watchCanceled(canceledDialog{}, make(chan struct{}), func() { canceled = true })
	if !canceled {
		t.Error("cancel was not called")
	}

	// Buffer closes its dialog when it finishes, and a closed dialog reports itself as canceled
	stop := make(chan struct{})
	close(stop)
	watchCanceled(canceledDialog{}, stop, func() { t.Error("a finished dialog is reported as canceled") })
}

func TestCancelWithdrawsQuestion(t *testing.T) {
	p := NewPlayer(nil, PlayerParams{External: true, UIClient: "cancelling-tab"}, nil)
	ui.Default.PollWeb(t.Context(), "cancelling-tab", nil, 0)
	answered := make(chan bool)
	go func() {
		_, ok := p.confirm(ui.Question{Title: "t", Message: "m"})
		answered <- ok
	}()
	if ev := ui.Default.PollWeb(t.Context(), "cancelling-tab", nil, 5*time.Second); len(ev) != 1 {
		t.Fatalf("got %+v, want a question", ev)
	}

	p.Cancel()
	select {
	case ok := <-answered:
		if ok {
			t.Error("a withdrawn question counts as answered")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the question outlived the cancel")
	}
}

// The next playback takes an existing "extracted" folder as unpacked, so a killed unrar must not leave one.
func TestCancelledUnpackingLeavesNoFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script as unrar")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\necho partial > \"$3/movie.mkv\"\nexec sleep 20\n"
	if err := os.WriteFile(filepath.Join(dir, "unrar"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	tor := &Torrent{BufferProgress: 100, muBuffer: &sync.RWMutex{}, muHandle: &sync.RWMutex{}, Service: &Service{alertsBroadcaster: broadcast.New[*Alert]()}}
	tor.status.Store(&TorrentStatus{SavePath: dir})
	tor.IsRarArchive.Store(true)
	tor.IsBufferingFinished.Set()
	p := NewPlayer(&Service{config: &config.Configuration{DownloadPath: dir}}, PlayerParams{External: true}, nil)
	p.t = tor
	p.chosenFile = &File{Path: "show/movie.rar"}

	extracted := filepath.Join(dir, "show", "extracted")
	go func() {
		for range 500 {
			if _, err := os.Stat(filepath.Join(extracted, "movie.mkv")); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		p.Cancel()
	}()
	if finished, err := p.updateBufferDialog(); finished || err != nil {
		t.Errorf("got %v, %v", finished, err)
	}
	if _, err := os.Stat(extracted); !os.IsNotExist(err) {
		t.Errorf("partly unpacked files stay: %v", err)
	}

	t.Setenv("PATH", "")
	p = NewPlayer(p.s, PlayerParams{External: true}, nil)
	p.t, p.chosenFile = tor, &File{Path: "show/movie.rar"}
	if finished, err := p.updateBufferDialog(); finished || err == nil {
		t.Errorf("without unrar: got %v, %v", finished, err)
	}
	if _, err := os.Stat(extracted); !os.IsNotExist(err) {
		t.Errorf("without unrar the folder stays: %v", err)
	}
}
