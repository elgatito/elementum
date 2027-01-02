package bittorrent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RoaringBitmap/roaring/v2"
	"github.com/anacrolix/sync"

	"github.com/elgatito/elementum/config"
)

// A client that closes the connection stops the wait for a piece that does not come.
func TestWaitForPieceStopsWhenClientLeaves(t *testing.T) {
	tor := &Torrent{muHandle: &sync.RWMutex{}, muStatus: &sync.Mutex{}, muAwaitingPieces: &sync.RWMutex{}, awaitingPieces: roaring.NewBitmap()}
	tor.status.Store(&TorrentStatus{State: StatusDownloading, Pieces: make(Bitfield, 1), UpdatedAt: time.Now().Add(time.Hour)})

	ctx, cancel := context.WithCancel(context.Background())
	tf := &TorrentFSEntry{t: tor, tfs: &TorrentFS{ctx: ctx}}
	time.AfterFunc(50*time.Millisecond, cancel)

	done := make(chan error, 1)
	go func() { done <- tf.waitForPiece(0) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting after the client left")
	}
}

// A piece whose hash is right is not read before it is written: a slow disk has zeros in its place.
func TestWaitForPieceIsWritten(t *testing.T) {
	tor := newTestTorrent(t) // it has no data
	tor.status.Store(&TorrentStatus{State: StatusDownloading, Pieces: Bitfield{0xff}, UpdatedAt: time.Now().Add(time.Hour)})
	for storage, want := range map[int]error{config.StorageFile: context.DeadlineExceeded, config.StorageMemory: nil} {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		tf := &TorrentFSEntry{t: tor, f: tor.files[0], tfs: &TorrentFS{ctx: ctx}, storageType: storage}
		if err := tf.waitForPiece(0); !errors.Is(err, want) {
			t.Errorf("storage %d: err=%v, want %v", storage, err, want)
		}
	}
}

// noStart is a folder with files whose first 5 bytes are not downloaded yet.
type noStart struct {
	http.Dir
	t *testing.T
}

type noStartFile struct {
	http.File
	t *testing.T
}

func (d noStart) Open(name string) (http.File, error) {
	f, err := d.Dir.Open(name)
	return noStartFile{f, d.t}, err
}

func (f noStartFile) Read(b []byte) (int, error) {
	if pos, _ := f.Seek(0, io.SeekCurrent); pos < 5 {
		f.t.Errorf("reads from %d, the player would wait for it", pos)
	}
	return f.File.Read(b)
}

// A seek needs only the part of the file that the player asks for, and a HEAD request nothing.
func TestFileServerReadsOnlyWhatIsAsked(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]string{
		"film.mkv": "video/x-matroska", "FILM.TS": "video/mp2t", "film.unknown": "application/octet-stream", "film.srt": "text/plain",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("0123456789"), 0o600); err != nil {
			t.Fatal(err)
		}
		var fs http.FileSystem = noStart{http.Dir(dir), t}
		if name == "film.srt" {
			fs = http.Dir(dir) // small, and players want to know that it is text
		}
		for method, body := range map[string]string{http.MethodGet: "5678", http.MethodHead: ""} {
			r := httptest.NewRequest(method, "/"+name, nil)
			r.Header.Set("Range", "bytes=5-8")
			w := httptest.NewRecorder()
			FileServer(fs).ServeHTTP(w, r)
			ct := w.Header().Get("Content-Type")
			if w.Code != http.StatusPartialContent || w.Body.String() != body || (!strings.HasPrefix(ct, want) && name != "film.srt") {
				t.Errorf("%s %s: %d, %q, %s", method, name, w.Code, w.Body, ct)
			}
		}
	}
}
