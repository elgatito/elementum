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
	tor.playing.Store(1)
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
		if got := piecePriorities(tor); got != c.want {
			t.Errorf("reader at piece %d: priorities %v, want %v", c.piece, got, c.want)
		}
	}
}

func piecePriorities(tor *Torrent) (got [3]int) {
	tor.withHandle(func(th lt.TorrentHandle) {
		for i := range got {
			got[i] = th.PiecePriority(i).(int)
		}
	})
	return
}

// Two connections of a player can need the same piece, one of them sooner. At its end a file needs nothing more.
func TestReadersTogether(t *testing.T) {
	tor := newTestTorrent(t)
	a := testReader(t, tor, config.StorageMemory)
	b := testReader(t, tor, config.StorageMemory)
	tor.playing.Store(1)
	for _, r := range []*TorrentFSEntry{a, b} {
		r.f = &File{Size: 3 * 16384}
		r.readahead.Store(3 * 16384)
	}

	for _, c := range []struct {
		a, b int64
		want [3]int
	}{
		{0, 1, [3]int{6, 6, 5}},
		{2, 0, [3]int{6, 5, 6}},
		{3, 3, [3]int{0, 0, 0}},
	} {
		a.File.Seek(c.a*16384, io.SeekStart)
		b.File.Seek(c.b*16384, io.SeekStart)
		for range 5 { // the readers come in random order
			tor.PrioritizePieces()
			if got := piecePriorities(tor); got != c.want {
				t.Errorf("readers at pieces %d and %d: priorities %v, want %v", c.a, c.b, got, c.want)
			}
		}
	}
}

// The next file is prepared while this one plays, which goes first. What was prepared is dropped from the list once it is
// opened: else memory would download the start again and again while the end plays.
func TestPreparedFile(t *testing.T) {
	tor := newTestTorrent(t)
	tor.Service.config = &config.Configuration{BufferSize: 1}
	testReader(t, tor, config.StorageFile) // files are b, a and c, of one piece each
	st := *tor.GetStatus()
	st.Pieces, st.State = Bitfield{0}, StatusDownloading
	tor.status.Store(&st)
	tor.playing.Store(1)

	tor.Buffer(tor.files[1], false)
	if got := piecePriorities(tor)[1]; got != 3 {
		t.Errorf("the next file has priority %d, want 3", got)
	}
	tor.PrioritizePiece(0, 0)
	if got := piecePriorities(tor)[0]; got != 7 {
		t.Errorf("the piece that the player waits for has priority %d, want 7", got)
	}

	open := func(f *File) {
		if _, err := NewTorrentFSEntry(NewMemoryFile(tor, nil, nil, f, f.Path), &TorrentFS{s: tor.Service, ctx: t.Context()}, tor, f, f.Path); err != nil {
			t.Fatal(err)
		}
	}
	tor.bufferFinishedEvent()
	if open(tor.files[0]); !tor.demandPieces.ContainsInt(1) {
		t.Error("a seek in this file drops the next one")
	}
	if open(tor.files[1]); !tor.demandPieces.IsEmpty() {
		t.Error("the file is still prepared while it plays")
	}

	// The user can choose another file than the one that was prepared
	tor.Buffer(tor.files[1], false)
	tor.Buffer(tor.files[2], false)
	if p := tor.BufferPiecesProgress; len(p) != 1 || tor.demandPieces.GetCardinality() != 1 || !tor.demandPieces.ContainsInt(2) {
		t.Errorf("waits for the pieces %v, %v", p, tor.demandPieces)
	}
}

// Memory storage can drop a piece before the rest of the buffer is there.
func TestDroppedPieceIsNotBuffered(t *testing.T) {
	tor := newTestTorrent(t)
	testReader(t, tor, config.StorageMemory)
	tor.BufferPiecesProgress = map[int]float64{0: 0, 1: 0}
	if p := tor.GetBufferProgress(); p != 100 || !tor.isBuffered() {
		t.Errorf("progress %v with all pieces", p)
	}
	st := *tor.GetStatus()
	st.Pieces = Bitfield{0x7f}
	tor.status.Store(&st)
	if p := tor.GetBufferProgress(); p != 50 || tor.isBuffered() {
		t.Errorf("progress %v without one of two pieces", p)
	}
}

// Nothing has to be downloaded, so playback should not wait for the next second either.
func TestFullBufferIsNoticedSoon(t *testing.T) {
	tor := newTestTorrent(t)
	tor.Service.config = &config.Configuration{BufferSize: 1}
	testReader(t, tor, config.StorageFile)
	go tor.Watch()
	defer tor.Closer.Set()
	tor.Buffer(tor.files[0], true)
	select {
	case <-tor.IsBufferingFinished.C():
	case <-time.After(bufferTickInterval * 3 / 4):
		t.Error("still buffering")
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
