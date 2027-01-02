package bittorrent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/zeebo/bencode"

	"github.com/elgatito/elementum/config"
)

// newTestTorrent adds a torrent of three files, one piece each, to a new session.
func newTestTorrent(t *testing.T) *Torrent {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "a.torrent")
	b, err := bencode.EncodeBytes(map[string]any{"info": map[string]any{
		"name": "show", "piece length": 16384, "pieces": string(make([]byte, 60)),
		"files": []any{
			map[string]any{"length": 16384, "path": []string{"b.mkv"}},
			map[string]any{"length": 16384, "path": []string{"a.mkv"}},
			map[string]any{"length": 16384, "path": []string{"c.mkv"}},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}

	s := &Service{}
	s.q = NewQueue(s)
	if !s.setSessionSettings(testSettings(0)) {
		t.Fatal("session was not created")
	}
	t.Cleanup(func() {
		s.Closer.Set()
		s.CloseSession()
	})

	ec := lt.NewErrorCode()
	defer lt.DeleteErrorCode(ec)
	params := lt.NewAddTorrentParams()
	defer lt.DeleteAddTorrentParams(params)
	params.SetTorrentInfo(lt.NewTorrentInfo(path, ec))
	params.SetSavePath(dir)

	var tor *Torrent
	s.withSession(func(session lt.SessionHandle) {
		th, err := session.AddTorrent(params, ec)
		if err != nil || ec.Failed() {
			t.Fatalf("add torrent: %v, %v", err, ec.Message())
		}
		tor = NewTorrent(s, th, th.TorrentFile(), path, config.StorageFile)
	})
	tor.MakeFiles()
	return tor
}

func setPlaying(tor *Torrent, playing bool) {
	tor.playing.Store(0)
	if playing {
		tor.playing.Store(1)
	}
}

// A buffer that is almost full makes its missing pieces time critical, which raises them to the top priority.
// The preload of the next file does not, it would outrank the file that is playing.
func TestAlmostFullBufferIsUrged(t *testing.T) {
	tor := newTestTorrent(t)
	tick := func(playing bool, progress float64) int {
		tor.withHandle(func(th lt.TorrentHandle) { th.PiecePriority(0, 3) })
		setPlaying(tor, playing)
		tor.IsBuffering.Store(true)
		tor.BufferPiecesProgress = map[int]float64{0: progress}
		tor.bufferTickerEvent()
		prio := 0
		tor.withHandle(func(th lt.TorrentHandle) { prio = th.PiecePriority(0).(int) })
		return prio
	}
	if p := tick(false, 0.5); p != 3 {
		t.Errorf("half full: priority %d, want 3", p)
	}
	if p := tick(true, 0.95); p != 3 {
		t.Errorf("preload: priority %d, want 3", p)
	}
	if p := tick(false, 0.95); p != 7 {
		t.Errorf("almost full: priority %d, want 7", p)
	}
}

// A buffer that stops filling is urged too, at any level: many stuck peers can hold it well below 90%.
func TestStalledBufferIsUrged(t *testing.T) {
	tor := newTestTorrent(t)
	for i := 0; tor.GetState() == StatusChecking; i++ {
		if i == 100 {
			t.Fatal("torrent is still checking")
		}
		time.Sleep(20 * time.Millisecond)
	}

	for _, c := range []struct {
		name     string
		playing  bool
		progress []float64
		want     int // tick that urges, 0 for none
	}{
		{"stalled", false, []float64{0.5, 0.5, 0.5, 0.5, 0.5}, 4},
		{"filling again", false, []float64{0.5, 0.5, 0.5, 0.6, 0.6, 0.6, 0.6}, 7},
		{"slow but filling", false, []float64{0.1, 0.1, 0.2, 0.2, 0.3, 0.3, 0.4}, 0},
		{"not started", false, make([]float64, 12), 10},
		{"preload", true, []float64{0.5, 0.5, 0.5, 0.5, 0.5, 0.5}, 0},
	} {
		tor.ResetBuffering()
		setPlaying(tor, c.playing)
		tor.IsBuffering.Store(true)
		tor.withHandle(func(th lt.TorrentHandle) { th.PiecePriority(0, 3) })

		got := 0
		for i, progress := range c.progress {
			tor.BufferPiecesProgress = map[int]float64{0: progress}
			tor.bufferTickerEvent()
			prio := 0
			tor.withHandle(func(th lt.TorrentHandle) { prio = th.PiecePriority(0).(int) })
			if prio == 7 {
				got = i + 1
				break
			}
		}
		if got != c.want {
			t.Errorf("%s: urged at tick %d, want %d", c.name, got, c.want)
		}
	}
}

// A file that downloads without being chosen, as after fastresume data, is listed and can be switched off.
func TestDownloadingFiles(t *testing.T) {
	tor := newTestTorrent(t)

	check := func(step, want string) {
		t.Helper()
		got := ""
		// Priorities are applied asynchronously
		for range 100 {
			got = ""
			for _, f := range tor.DownloadingFiles() {
				got += f.Name[:1]
			}
			if got == want {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s: downloading %q, want %q", step, got, want)
	}

	check("added", "bac")
	if len(tor.ChosenFiles()) != 0 {
		t.Fatal("no file was chosen yet")
	}
	tor.UnDownloadFile(tor.GetFileByIndex(1))
	check("switched off without being chosen", "bc")
	tor.DownloadFile(tor.GetFileByIndex(1))
	check("switched on", "bac")
	tor.UnDownloadFile(tor.GetFileByIndex(1))
	check("switched off", "bc")
	if len(tor.ChosenFiles()) != 0 {
		t.Fatal("switched off file is still chosen")
	}
}

// A list of torrents has all that are open, as libtorrent sees them now.
func TestFreshTorrents(t *testing.T) {
	tor := newTestTorrent(t)
	tor.Service.q.Add(tor)
	tor.status.Store(&TorrentStatus{})
	if got := tor.Service.FreshTorrents(); len(got) != 1 || got[0].Name() != "show" {
		t.Errorf("open: %v", got)
	}
	tor.Closer.Set()
	if got := tor.Service.FreshTorrents(); len(got) != 0 {
		t.Errorf("closed: %v", got)
	}
}
