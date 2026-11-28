package bittorrent

import "testing"

// The awaited piece is due now and the next ones follow it 100 ms apart, whatever the piece number.
func TestPieceDeadline(t *testing.T) {
	for _, piece := range []int{0, 1, 1000} {
		for i, want := range []int{0, 100, 200} {
			if got := pieceDeadline(piece, piece+i); got != want {
				t.Errorf("pieceDeadline(%d, %d)=%d, want %d", piece, piece+i, got, want)
			}
		}
	}
}
