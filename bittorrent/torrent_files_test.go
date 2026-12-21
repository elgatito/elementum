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

// A file that downloads without being chosen, as after fastresume data, is listed and can be switched off.
func TestDownloadingFiles(t *testing.T) {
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
	defer func() {
		s.Closer.Set()
		s.CloseSession()
	}()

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
	if len(tor.ChosenFiles) != 0 {
		t.Fatal("no file was chosen yet")
	}
	tor.UnDownloadFile(tor.GetFileByIndex(1))
	check("switched off without being chosen", "bc")
	tor.DownloadFile(tor.GetFileByIndex(1))
	check("switched on", "bac")
	tor.UnDownloadFile(tor.GetFileByIndex(1))
	check("switched off", "bc")
	if len(tor.ChosenFiles) != 0 {
		t.Fatal("switched off file is still chosen")
	}
}
