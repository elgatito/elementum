package bittorrent

import (
	"io"
	"os"
	"testing"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"

	"github.com/elgatito/elementum/config"
)

// testReader opens the first file of a torrent whose pieces are all there.
func testReader(t *testing.T, tor *Torrent, storage int) *TorrentFSEntry {
	t.Helper()
	tor.DownloadStorage = storage
	tor.pieceLength, tor.pieceCount, tor.totalSize = 16384, 3, 3*16384
	tor.MakeFiles()
	st := *tor.GetStatus()
	st.Pieces, st.State, st.UpdatedAt = Bitfield{0xff}, int(lt.TorrentStatusSeeding), time.Now().Add(time.Hour)
	tor.status.Store(&st)

	f := tor.files[0]
	tfs := &TorrentFS{s: tor.Service, ctx: t.Context()}
	r, err := NewTorrentFSEntry(NewMemoryFile(tor, tfs, nil, f, f.Path), tfs, tor, f, f.Path)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A read of 0 bytes without an error makes io.Copy, which serves the player, try again forever.
func TestReadAlwaysEnds(t *testing.T) {
	tor := newTestTorrent(t)
	r := testReader(t, tor, config.StorageMemory)

	r.File.Seek(r.f.Size, io.SeekStart)
	if n, err := r.Read(make([]byte, 100)); n != 0 || err != io.EOF {
		t.Errorf("at the end of the file: %d, %v, want EOF", n, err)
	}
	r.File.Seek(0, io.SeekStart)
	tor.Closer.Set()
	if n, err := r.Read(make([]byte, 100)); n != 0 || err != os.ErrClosed {
		t.Errorf("of a removed torrent: %d, %v, want ErrClosed", n, err)
	}
}

// File storage downloads in order, except for pieces with the top priority: these must follow the reader.
func TestReaderPiecesGetTopPriority(t *testing.T) {
	tor := newTestTorrent(t)
	r := testReader(t, tor, config.StorageFile)
	tor.chosenFiles = tor.files
	tor.IsPlaying.Store(true)
	r.f = &File{Size: 3 * 16384}

	for _, c := range []struct {
		piece int64
		want  [3]int
	}{
		{1, [3]int{1, 7, 7}},
		{2, [3]int{1, 1, 7}},
		{0, [3]int{7, 7, 7}},
	} {
		r.readahead.Store(3 * 16384)
		if _, err := r.Seek(c.piece*16384, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		var got [3]int
		tor.withHandle(func(th lt.TorrentHandle) {
			for i := range got {
				got[i] = th.PiecePriority(i).(int)
			}
		})
		if got != c.want {
			t.Errorf("reader at piece %d: priorities %v, want %v", c.piece, got, c.want)
		}
	}
}

// A tick can still run when the torrent is closed, and nobody reads what it sends.
func TestBufferTickAfterClose(t *testing.T) {
	tor := newTestTorrent(t)
	testReader(t, tor, config.StorageFile)
	watched := make(chan struct{})
	go func() {
		tor.Watch()
		close(watched)
	}()
	tor.Closer.Set()
	<-watched
	tor.Closer.Clear() // the tick checked it before
	tor.IsBuffering.Store(true)
	tor.BufferPiecesProgress = map[int]float64{0: 1}

	done := make(chan struct{})
	go func() {
		for range 3 {
			tor.bufferTickerEvent()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the tick waits for somebody to read its signal")
	}
}
