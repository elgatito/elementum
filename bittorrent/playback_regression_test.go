package bittorrent

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/RoaringBitmap/roaring/v2"
	"github.com/anacrolix/sync"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/xbmc"
)

// Record calls at the actual SWIG boundary, without simulating peer speeds.
type playbackProbe struct {
	lt.TorrentHandle
	deadlines map[int]int
	vectors   [][]int
}

func (*playbackProbe) IsValid() bool                                 { return true }
func (*playbackProbe) Swigcptr() uintptr                             { return 1 }
func (*playbackProbe) GetDownloadQueue(lt.StdVectorPartialPieceInfo) {}
func (p *playbackProbe) SetPieceDeadline(args ...interface{}) {
	p.deadlines[args[0].(int)] = args[1].(int)
}
func (p *playbackProbe) PrioritizePieces(v lt.StdVectorDownloadPriority) {
	priorities := make([]int, int(v.Size()))
	for i := range priorities {
		priorities[i] = v.Get(i)
	}
	p.vectors = append(p.vectors, priorities)
	// RC_1_1 torrent::remove_time_critical_pieces drops filtered deadlines.
	for i := range p.deadlines {
		if i < len(priorities) && priorities[i] == 0 {
			delete(p.deadlines, i)
		}
	}
}

const firstMissing = 5964

func playbackReader(t *testing.T) (*TorrentFSEntry, *playbackProbe) {
	t.Helper()
	const length = 8 << 20
	const offset = 49984085797
	const count = 6200
	h := &playbackProbe{deadlines: map[int]int{}}
	tor := &Torrent{
		th: h, muHandle: &sync.RWMutex{}, muStatus: &sync.Mutex{}, muReaders: &sync.Mutex{},
		muDemandPieces: &sync.RWMutex{}, muAwaitingPieces: &sync.RWMutex{},
		awaitingPieces: roaring.NewBitmap(), demandPieces: roaring.NewBitmap(),
		pieceLength: length, pieceCount: count, totalSize: count * length, DownloadStorage: config.StorageMemory,
	}
	bits := make(Bitfield, (count+7)/8)
	for i := 5958; i < firstMissing; i++ {
		bits.SetBit(i, true)
	}
	tor.status.Store(&TorrentStatus{State: StatusDownloading, Pieces: bits, UpdatedAt: time.Now()})
	tor.IsPlaying.Store(true)
	f, err := os.CreateTemp(t.TempDir(), "episode")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if _, err = f.Seek(firstMissing*length-offset-1, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write([]byte{1, 2}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.Seek(-2, 1); err != nil {
		t.Fatal(err)
	}
	r := &TorrentFSEntry{
		File: f, t: tor, tfs: &TorrentFS{ctx: context.Background()}, f: &File{Offset: offset, Size: 1656185051}, readahead: 5 * length,
		totalLength: count * length, numPieces: count, pieceLength: length, isActive: true,
	}
	tor.readers = map[int64]*TorrentFSEntry{1: r}
	return r, h
}

func TestPlaybackDeadlineSpacing(t *testing.T) {
	r, h := playbackReader(t)
	r.t.PrioritizePiece(firstMissing, 0)
	want := map[int]int{5964: 0, 5965: 100, 5966: 200}
	if !reflect.DeepEqual(h.deadlines, want) {
		t.Fatalf("deadlines ms %v, want %v", h.deadlines, want)
	}
}

func TestPlaybackReadyPiecePrefetch(t *testing.T) {
	r, h := playbackReader(t)
	r.t.PrioritizePieces()
	if n, err := r.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatalf("read %d: %v", n, err)
	}
	if len(h.vectors) == 0 {
		t.Fatal("missing priority vector")
	}
	t.Logf("ordinary priority 5964=%d", h.vectors[0][5964])
	if _, ok := h.deadlines[firstMissing]; !ok {
		t.Fatal("no deadline for 5964 before crossing boundary")
	}
}

func TestPlaybackBufferingActiveReader(t *testing.T) {
	r, h := playbackReader(t)
	r.t.IsBuffering.Store(true)
	r.t.demandPieces.AddInt(6100)
	r.t.PrioritizePiece(firstMissing, 0)
	if _, ok := h.deadlines[firstMissing]; !ok {
		t.Fatal("buffering suppressed active reader deadline")
	}
}

func TestPlaybackInteriorPriority(t *testing.T) {
	r, h := playbackReader(t)
	r.t.PrioritizePieces()
	if len(h.vectors) != 1 {
		t.Fatal("initial vector missing")
	}
	r.t.awaitingPieces.AddInt(firstMissing)
	r.t.PrioritizePieces()
	if len(h.vectors) != 2 || h.vectors[1][firstMissing] != 7 {
		t.Fatalf("sent %d vectors, last priority %d, want 7", len(h.vectors), h.vectors[len(h.vectors)-1][firstMissing])
	}
}

func TestPlaybackLostDeadline(t *testing.T) {
	r, h := playbackReader(t)
	r.t.PrioritizePiece(firstMissing, 0)
	if len(h.deadlines) != 3 {
		t.Fatal("initial deadlines missing")
	}
	// Model external eviction while Go still has the awaiting bit.
	delete(h.deadlines, firstMissing)
	r.t.PrioritizePiece(firstMissing, 0)
	if _, ok := h.deadlines[firstMissing]; !ok {
		t.Fatal("repeat request did not restore lost deadline")
	}
}

func TestPlaybackWindowReturn(t *testing.T) {
	r, h := playbackReader(t)
	r.t.PrioritizePiece(firstMissing, 0)
	r.t.PrioritizePieces()
	if _, ok := h.deadlines[firstMissing]; !ok {
		t.Fatal("initial deadline missing")
	}
	start, err := r.File.Seek(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Advance the underlying reader and run the periodic priority pass.
	if _, err = r.File.Seek(start+10*int64(r.pieceLength), 0); err != nil {
		t.Fatal(err)
	}
	r.t.PrioritizePieces()
	if _, ok := h.deadlines[firstMissing]; ok {
		t.Fatal("control: old piece still urgent outside window")
	}
	if _, err = r.File.Seek(start, 0); err != nil {
		t.Fatal(err)
	}
	r.t.PrioritizePieces()
	r.t.PrioritizePiece(firstMissing, 0)
	if _, ok := h.deadlines[firstMissing]; !ok {
		t.Fatalf("priority on return %d, awaiting=%v but deadline absent", h.vectors[len(h.vectors)-1][firstMissing], r.t.awaitingPieces.ContainsInt(firstMissing))
	}
}

func TestPlaybackAvailableBoundary(t *testing.T) {
	r, _ := playbackReader(t)
	r.t.GetStatus().Pieces.SetBit(firstMissing, true)
	b := make([]byte, 2)
	if n, err := r.Read(b); n != 2 || err != nil || b[0] != 1 || b[1] != 2 {
		t.Fatalf("n=%d err=%v data=%v", n, err, b)
	}
}

func TestPlaybackLastPiece(t *testing.T) {
	r, h := playbackReader(t)
	r.t.PrioritizePiece(r.numPieces-1, 0)
	if len(h.deadlines) != 1 {
		t.Fatalf("piece count %d, sent %v", r.numPieces, h.deadlines)
	}
}

func TestPlaybackDisconnectAtBoundary(t *testing.T) {
	r, _ := playbackReader(t)
	ctx, cancel := context.WithCancel(context.Background())
	r.tfs.ctx = ctx
	cancel()
	buf := make([]byte, 2)
	n, err := r.Read(buf)
	if n != 1 || buf[0] != 1 || err != context.Canceled {
		t.Fatalf("n=%d err=%v data=%v", n, err, buf)
	}
}

func TestPlaybackDirectoryRefresh(t *testing.T) {
	for _, tc := range []struct {
		name, rpcError string
		want           []string
	}{
		{"scheduled", "", []string{"RefreshAfterPlayback"}},
		{"old addon", "Unknown method 'RefreshAfterPlayback'", []string{"RefreshAfterPlayback", "Refresh"}},
		{"handler failed", "InternalServerError", []string{"RefreshAfterPlayback"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			old := xbmc.XBMCExJSONRPCPort
			defer func() { xbmc.XBMCExJSONRPCPort = old }()
			_, xbmc.XBMCExJSONRPCPort, _ = net.SplitHostPort(ln.Addr().String())
			calls := make(chan string, 8)
			go serveAddonRefresh(ln, calls, tc.rpcError)
			p := &Player{chosenFile: &File{Path: "06.mkv", Size: 1642977119}, p: &PlayerParams{WatchedProgress: 99.96, ContentType: episodeType, TraktScrobbled: true}}
			p.UpdateWatched() // external player without Kodi
			p.xbmcHost = &xbmc.XBMCHost{Host: "127.0.0.1"}
			p.UpdateWatched()
			var got []string
			for len(calls) > 0 {
				got = append(got, <-calls)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("RPC calls %v, want %v", got, tc.want)
			}
		})
	}
}

func serveAddonRefresh(ln net.Listener, calls chan<- string, rpcError string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		var req struct {
			Method string
			ID     uint64
		}
		if json.NewDecoder(conn).Decode(&req) == nil {
			calls <- req.Method
			reply := map[string]any{"id": req.ID, "result": ""}
			if req.Method == "RefreshAfterPlayback" && rpcError != "" {
				reply["error"] = rpcError
				reply["result"] = nil
			}
			_ = json.NewEncoder(conn).Encode(reply)
		}
		conn.Close()
	}
}

func TestPlaybackPeriodicDeadlineRecovery(t *testing.T) {
	r, h := playbackReader(t)
	r.t.PrioritizePieces()
	delete(h.deadlines, firstMissing)
	r.t.PrioritizePieces()
	if delay, ok := h.deadlines[firstMissing]; !ok || delay != 100 || len(h.vectors) != 1 {
		t.Fatalf("expected deadline repair without reapplying vector, got %v and %d vectors", h.deadlines, len(h.vectors))
	}
}

func TestPlaybackIdleReader(t *testing.T) {
	r, h := playbackReader(t)
	r.SetActive(false)
	r.t.PrioritizePieces()
	if len(h.deadlines) != 0 {
		t.Fatalf("inactive reader requested %v", h.deadlines)
	}
}
func TestPlaybackEndOfFile(t *testing.T) {
	r, h := playbackReader(t)
	if _, err := r.File.Seek(r.f.Size, 0); err != nil {
		t.Fatal(err)
	}
	r.t.PrioritizePieces()
	if len(h.deadlines) != 0 {
		t.Fatalf("EOF requested %v", h.deadlines)
	}
}
