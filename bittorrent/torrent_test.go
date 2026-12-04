package bittorrent

import (
	"testing"
	"time"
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
