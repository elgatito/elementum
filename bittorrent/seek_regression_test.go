package bittorrent

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/elgatito/elementum/config"
)

// Byte offsets logged for Charmed S01E04. The torrent offset is synthetic.
const seekTarget int64 = 1476563085
const seekResume int64 = 15859712

type seekStorage struct {
	lt.MemoryStorage
	reads []int
}

func (s *seekStorage) Read(b []byte, n, piece, off int) int {
	s.reads = append(s.reads, piece)
	for i := range b {
		b[i] = byte(piece + off + i)
	}
	return n
}
func seekReader(t *testing.T) (*TorrentFSEntry, *playbackProbe, *seekStorage) {
	r, h := playbackReader(t)
	r.t.Service = &Service{}
	r.t.MemorySize = 314572800
	r.t.GetStatus().UpdatedAt = time.Now().Add(time.Hour)
	r.f.Name = "episode.mkv"
	r.storageType = config.StorageMemory
	r.f.Offset = 889*int64(r.pieceLength) + (2 << 20)
	s := &seekStorage{}
	r.File = NewMemoryFile(r.t, r.tfs, s, r.f, "episode.mkv")
	if _, err := r.File.Seek(seekResume, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	return r, h, s
}

func TestSeekUpdatesReaderBeforePrioritization(t *testing.T) {
	r, h, _ := seekReader(t)
	old, _ := r.pieceFromOffset(seekResume)
	target, _ := r.pieceFromOffset(seekTarget)
	if pos, err := r.Seek(seekTarget, io.SeekStart); err != nil || pos != seekTarget {
		t.Fatalf("pos=%d err=%v", pos, err)
	}
	if len(h.vectors) == 0 {
		t.Fatal("no immediate priorities")
	}
	v := h.vectors[len(h.vectors)-1]
	if v[target] == 0 || v[old] != 0 {
		t.Fatalf("immediate priorities old[%d]=%d target[%d]=%d", old, v[old], target, v[target])
	}
}

func TestSeekPeriodicRecovery(t *testing.T) {
	r, h, _ := seekReader(t)
	if _, err := r.Seek(seekTarget, 0); err != nil {
		t.Fatal(err)
	}
	r.t.PrioritizePieces()
	target, _ := r.pieceFromOffset(seekTarget)
	if d, ok := h.deadlines[target]; !ok || d != 0 {
		t.Fatalf("deadlines %v", h.deadlines)
	}
}

func TestSeekDoesNotReadIntermediatePieces(t *testing.T) {
	r, _, s := seekReader(t)
	target, _ := r.pieceFromOffset(seekTarget)
	r.t.GetStatus().Pieces.SetBit(target, true)
	if _, err := r.Seek(seekTarget, 0); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r.tfs.ctx = ctx
	if n, err := r.Read(make([]byte, 4096)); n != 4096 || err != nil || len(s.reads) != 1 || s.reads[0] != target {
		t.Fatalf("read %d err=%v pieces=%v", n, err, s.reads)
	}
}

func TestSeekOverlayTracksTorrentProgress(t *testing.T) {
	r, _, _ := seekReader(t)
	p := &Player{t: r.t, p: &PlayerParams{}}
	for _, pct := range []float64{63.99, 50.93, 54.82} {
		status := r.t.GetStatus()
		status.Progress = pct / 100
		line, _, _ := p.statusStrings(r.t.GetProgress(), status)
		t.Log(line)
		if !strings.Contains(line, fmt.Sprintf("%.2f%%", pct)) {
			t.Fatal("overlay did not follow injected torrent progress")
		}
	}
}
