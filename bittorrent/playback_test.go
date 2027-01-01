package bittorrent

import (
	"bytes"
	"context"
	"crypto/sha1"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/zeebo/bencode"

	"github.com/elgatito/elementum/config"
)

// seedFilm starts a client that has a whole file, and returns the file and a magnet that finds the client.
func seedFilm(t *testing.T, pieceSize, pieces int) (content []byte, magnet string) {
	t.Helper()
	content = make([]byte, pieceSize*pieces)
	rand.NewChaCha8([32]byte{1}).Read(content)
	var hashes []byte
	for p := range pieces {
		sum := sha1.Sum(content[p*pieceSize:][:pieceSize])
		hashes = append(hashes, sum[:]...)
	}

	seedCfg := &config.Configuration{DownloadPath: t.TempDir(), TorrentsPath: t.TempDir()}
	b, err := bencode.EncodeBytes(map[string]any{"info": map[string]any{
		"name": "film.mkv", "piece length": pieceSize, "pieces": string(hashes), "length": len(content)}})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "a.torrent")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seedCfg.DownloadPath, "film.mkv"), content, 0o600); err != nil {
		t.Fatal(err)
	}

	s := testService(t, seedCfg)
	neverReconnect(s)
	seed, err := s.AddTorrent(nil, AddOptions{URI: file, DownloadStorage: config.StorageFile})
	if err != nil {
		t.Fatal(err)
	}
	waitSaved(t, seed)
	seed.DownloadFile(seed.files[0])
	waitFor(t, "seeding", func() bool { seed.UpdateStatus(0); return seed.GetStatus().Progress == 1 })
	return content, "magnet:?xt=urn:btih:" + seed.InfoHash() + "&x.pe=" + seedCfg.ListenInterfaces
}

// neverReconnect lets a test notice when a connection is closed.
func neverReconnect(s *Service) {
	s.applySettings(func(settings lt.SettingsPack) { settings.SetInt("min_reconnect_time", 600) })
}

// Plays a file from another client through memory that has room for a part of it. Players read the end first, memory drops
// it later, and it is needed again when all other pieces were loaded once.
func TestPlaybackFromMemoryReachesTheEnd(t *testing.T) {
	const pieceSize = 64 << 10
	content, magnet := seedFilm(t, pieceSize, 60)

	config.Update(func(c *config.Configuration) { c.MemorySize = 12 * pieceSize })
	s := testService(t, &config.Configuration{DownloadStorage: config.StorageMemory, TemporaryPath: t.TempDir(), TorrentsPath: t.TempDir(), SessionSave: 1})
	s.wg.Add(3)
	go s.updateStatusLoop()
	go s.prioritizeLoop()
	go s.onSaveResumeDataWriter()
	tor, err := s.AddTorrent(nil, AddOptions{URI: magnet, DownloadStorage: config.StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	neverReconnect(s)
	tor.playing.Store(1)

	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	r, err := NewTorrentFSEntry(nil, &TorrentFS{s: s, ctx: ctx}, tor, tor.files[0], "film.mkv")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	for _, from := range []int{len(content) - 1000, 0, 20 * pieceSize} {
		if _, err := r.Seek(int64(from), io.SeekStart); err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, content[from:]) {
			t.Fatalf("from %d: got %d of %d bytes, %v", from, len(got), len(content)-from, err)
		}
	}
	if files, _ := filepath.Glob(filepath.Join(s.config.TorrentsPath, "*.fastresume")); len(files) != 0 {
		t.Errorf("playing from memory writes to the disk: %s", files)
	}
}

// A new torrent has no files selected and counts as finished, which must not close the connection it got its metadata from.
func TestMagnetKeepsItsSeeds(t *testing.T) {
	_, magnet := seedFilm(t, 64<<10, 4)
	s := testService(t, &config.Configuration{DownloadPath: t.TempDir(), TorrentsPath: t.TempDir()})
	time.Sleep(1200 * time.Millisecond) // a peer connected in the first second of a session counts as never connected
	tor, err := s.AddTorrent(nil, AddOptions{URI: magnet, DownloadStorage: config.StorageFile, FirstTime: true})
	if err != nil {
		t.Fatal(err)
	}
	neverReconnect(s)
	waitSaved(t, tor)
	time.Sleep(300 * time.Millisecond) // the user chooses a file
	tor.DownloadFile(tor.files[0])
	// Pieces get the priority of their file. When that comes later, it undoes the priorities of the buffer
	tor.withHandle(func(th lt.TorrentHandle) {
		if th.PiecePriority(3) == 0 {
			t.Error("the priority of the file is not in effect yet")
		}
	})
	waitFor(t, "downloaded", func() bool { tor.UpdateStatus(0); return tor.GetStatus().Progress == 1 })

	closes := func() (closes bool) {
		s.applySettings(func(settings lt.SettingsPack) { closes = settings.GetBool("close_redundant_connections") })
		return
	}
	if s.stopKeepingSeeds(time.Now()); closes() {
		t.Error("seeds are not kept long enough")
	}
	if s.stopKeepingSeeds(time.Now().Add(keepSeedsDuration)); !closes() {
		t.Error("seeds of finished torrents are kept forever")
	}
}
