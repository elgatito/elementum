package bittorrent

import (
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
)

// The awaited piece is due when the wait starts and the next ones follow it 100 ms apart, whatever the piece number.
// Set again during the wait, the deadlines keep the same moment.
func TestPieceDeadline(t *testing.T) {
	for _, piece := range []int{0, 1, 1000} {
		for _, waited := range []time.Duration{0, 350 * time.Millisecond, 5 * time.Second} {
			for i, want := range []int{0, 100, 200} {
				want -= int(waited.Milliseconds())
				if got := pieceDeadline(piece, piece+i, waited); got != want {
					t.Errorf("pieceDeadline(%d, %d, %s)=%d, want %d", piece, piece+i, waited, got, want)
				}
			}
		}
	}
}

// The memory for already played pieces is added on top of the memory size, so the readahead keeps all of it.
func TestWithPlayedBuffer(t *testing.T) {
	old := config.Get().MemoryPlayedBuffer
	t.Cleanup(func() { config.Get().MemoryPlayedBuffer = old })

	const mb = 1024 * 1024
	for percent, want := range map[int]int64{0: 160 * mb, 20: 192 * mb, 50: 240 * mb} {
		config.Get().MemoryPlayedBuffer = percent
		if got := withPlayedBuffer(160 * mb); got != want {
			t.Errorf("withPlayedBuffer(160 MB) with %d%%=%d, want %d", percent, got, want)
		}
	}
}

// The buffer ends with the piece of its last byte. The one after it is not needed to start, and can belong to another file.
func TestBufferPieces(t *testing.T) {
	tor := &Torrent{pieceLength: 8, pieceCount: 10, totalSize: 77}
	for _, c := range []struct {
		fileOffset, off, length int64
		first, last             int
		size                    int64
	}{
		{0, 0, 16, 0, 1, 16},
		{0, 0, 17, 0, 2, 24},
		{4, 0, 8, 0, 1, 16},
		{4, 12, 8, 2, 2, 8},
		{60, 13, 4, 9, 9, 5}, // the last piece is shorter
		{60, 0, 100, 7, 9, 21},
	} {
		first, last, _, size := tor.getBufferSize(c.fileOffset, c.off, c.length)
		if first != c.first || last != c.last || size != c.size {
			t.Errorf("%+v: pieces %d-%d, %d bytes", c, first, last, size)
		}
	}
}
