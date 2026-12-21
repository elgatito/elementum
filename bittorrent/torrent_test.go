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
