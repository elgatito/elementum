package bittorrent

import (
	"bytes"
	"crypto/sha1" // #nosec G505 -- the hash of torrents
	"os"
	"path/filepath"
	"testing"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/zeebo/bencode"
)

// A torrent that fits into memory keeps all its pieces, throwing one out would download it again forever.
func TestMemoryKeepsWholeTorrent(t *testing.T) {
	const pieces, size = 6, 16384
	dir := t.TempDir()
	hashes := make([]byte, 0, pieces*sha1.Size)
	for i := range pieces {
		h := sha1.Sum(bytes.Repeat([]byte{byte(i + 1)}, size)) // #nosec G401
		hashes = append(hashes, h[:]...)
	}
	b, err := bencode.EncodeBytes(map[string]any{"info": map[string]any{
		"name": "a.mkv", "piece length": size, "length": pieces * size, "pieces": string(hashes),
	}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "a.torrent")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}

	s := &Service{}
	s.q = NewQueue(s)
	if !s.setSessionSettings(testSettings(0)) {
		t.Fatal("session was not created")
	}
	defer s.CloseSession()
	defer s.Closer.Set()

	ec := lt.NewErrorCode()
	defer lt.DeleteErrorCode(ec)
	params := lt.NewAddTorrentParams()
	defer lt.DeleteAddTorrentParams(params)
	params.SetTorrentInfo(lt.NewTorrentInfo(path, ec))
	params.SetSavePath(dir)
	params.SetMemoryStorage(32 << 20)

	s.withSession(func(session lt.SessionHandle) {
		th, err := session.AddTorrent(params, ec)
		if err != nil || ec.Failed() {
			t.Fatalf("add torrent: %v, %v", err, ec.Message())
		}
		ms := th.GetMemoryStorage()
		ms.SetTorrentHandle(th)
		// Before this state libtorrent throws the added pieces away
		for end := time.Now().Add(10 * time.Second); th.Status().GetState() != lt.TorrentStatusDownloading; {
			if time.Now().After(end) {
				t.Fatal("the torrent did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		for i := range pieces {
			th.AddPiece(i, string(bytes.Repeat([]byte{byte(i + 1)}, size)))
		}
		for i, end := 0, time.Now().Add(10*time.Second); i < pieces && time.Now().Before(end); {
			if th.HavePiece(i) {
				i++
				continue
			}
			th.FlushCache() // misses the pieces that are not in the cache yet
			time.Sleep(20 * time.Millisecond)
		}
		for i := range pieces {
			got := make([]byte, size)
			if n := ms.Read(got, size, i, 0); n != size || got[0] != byte(i+1) {
				t.Errorf("piece %d is not in memory: %d bytes", i, n)
			}
		}
	})
}
