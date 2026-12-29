package bittorrent

import (
	"testing"
	"time"

	"github.com/anacrolix/sync"
	"github.com/elgatito/elementum/config"
)

// Tox3, 2026-12-18: Charmed S01E05 -> E06. /info showed +3++ and +++.
// No HTTP reader for E06 exists until its startup buffer completes.
type handoffHandle struct {
	*playbackProbe
	priority map[int]int
}

func (h *handoffHandle) PiecePriority(args ...interface{}) interface{} {
	i := args[0].(int)
	if len(args) > 1 {
		h.priority[i] = args[1].(int)
	}
	return h.priority[i]
}
func (*handoffHandle) ForceReannounce(...interface{}) {}
func (*handoffHandle) ForceDhtAnnounce()              {}

func handoffBuffer(t *testing.T) (*Torrent, *handoffHandle) {
	t.Helper()
	r, probe := playbackReader(t)
	tor := r.t
	h := &handoffHandle{probe, map[int]int{}}
	tor.th = h
	tor.muBuffer = &sync.RWMutex{}
	tor.BufferPiecesProgress = map[int]float64{}
	tor.bufferFinished = make(chan struct{}, 1)
	tor.MemorySize = 300 << 20
	tor.Service = &Service{config: &config.Configuration{BufferSize: 20 << 20, EndBufferSize: 4 << 20}}
	old := config.Get().EndBufferSize
	config.Get().EndBufferSize = 4 << 20
	t.Cleanup(func() { config.Get().EndBufferSize = old })
	tor.IsPlaying.Store(false)
	clear(tor.readers)
	tor.GetStatus().UpdatedAt = time.Now().Add(time.Hour)
	// Synthetic file size reproduces the logged tail range and offset.
	tor.Buffer(&File{Path: "Season_01/06.mkv", Offset: 10713946362, Size: 1619000000}, false)
	t.Cleanup(tor.bufferTicker.Stop)
	want := []int{1277, 1278, 1279, 1280, 1469, 1470, 1471}
	if len(tor.BufferPiecesProgress) != len(want) {
		t.Fatalf("unexpected buffer %v", tor.BufferPiecesProgress)
	}
	for _, i := range want {
		if _, ok := tor.BufferPiecesProgress[i]; !ok || h.priority[i] == 0 {
			t.Fatalf("missing piece %d: %v priorities=%v", i, tor.BufferPiecesProgress, h.priority)
		}
		tor.GetStatus().Pieces.SetBit(i, i != 1278)
	}
	// A plausible 99% sample, not a measured block count. The queue is
	// empty on subsequent ticks to model a lost request.
	tor.BufferPiecesProgress[1278] = 511.0 / 512
	return tor, h
}

func TestBufferHandoffStalledPiece(t *testing.T) {
	tor, h := handoffBuffer(t)
	for i := 0; i < 30; i++ {
		tor.bufferTickerEvent()
		tor.PrioritizePieces()
		if len(tor.bufferFinished) != 0 {
			t.Fatal("unverified piece allowed playback")
		}
	}
	if _, ok := h.deadlines[1278]; !ok {
		t.Fatalf("after 30 ticks: progress %.4f%%, piece 1278 priority=%d, no deadline before playback", tor.BufferProgress, h.priority[1278])
	}
}

func TestBufferHandoffVerifiedPiece(t *testing.T) {
	tor, _ := handoffBuffer(t)
	tor.bufferTickerEvent()
	if int(tor.BufferProgress) != 99 || len(tor.bufferFinished) != 0 {
		t.Fatalf("expected blocked at 99, got %v", tor.BufferProgress)
	}
	tor.GetStatus().Pieces.SetBit(1278, true)
	tor.bufferTickerEvent()
	if tor.BufferProgress != 100 || len(tor.bufferFinished) != 1 {
		t.Fatal("verified buffer did not complete")
	}
}

func TestBufferHandoffRenewsOnlyMissingDeadlines(t *testing.T) {
	tor, h := handoffBuffer(t)
	tor.IsPlaying.Store(true)
	tor.bufferTickerEvent()
	if len(h.deadlines) != 0 {
		t.Fatalf("background prefetch took deadlines: %v", h.deadlines)
	}
	tor.IsPlaying.Store(false)
	for i := 0; i < 2; i++ {
		clear(h.deadlines)
		tor.bufferTickerEvent()
		if _, ok := h.deadlines[1278]; !ok || len(h.deadlines) != 1 {
			t.Fatalf("tick %d: deadlines %v", i, h.deadlines)
		}
	}
}

func TestBufferHandoffEvictedPiece(t *testing.T) {
	tor, h := handoffBuffer(t)
	tor.bufferTickerEvent()
	tor.GetStatus().Pieces.SetBit(1277, false)
	tor.GetStatus().Pieces.SetBit(1278, true)
	clear(h.deadlines)
	tor.bufferTickerEvent()
	if _, ok := h.deadlines[1277]; !ok || len(tor.bufferFinished) != 0 {
		t.Fatalf("evicted piece was not requested again: progress %v deadlines %v", tor.BufferProgress, h.deadlines)
	}
}
