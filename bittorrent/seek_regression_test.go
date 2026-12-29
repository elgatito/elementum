package bittorrent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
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

// Only Open is stubbed. FileServer uses TorrentFSEntry.Seek/Read and MemoryFile.Stat.
type seekFS struct{ r *TorrentFSEntry }

func (fs seekFS) Open(string) (http.File, error) { return fs.r, nil }

func TestSeekRangeResponseAfterHTTPTimeout(t *testing.T) {
	for _, mode := range []string{"explicit-mime", "mkv", "mkv-cold", "mkv-first-ready", "unknown-mime", "unknown-mime-first-ready"} {
		t.Run(mode, func(t *testing.T) { checkSeekRange(t, mode) })
	}
}
func checkSeekRange(t *testing.T, mode string) {

	r, _, s := seekReader(t)
	target, off := r.pieceFromOffset(seekTarget)
	r.t.GetStatus().Pieces.SetBit(target, true)
	if strings.HasPrefix(mode, "unknown") {
		r.f.Name = "episode.no-mime-for-test"
	}
	first, _ := r.pieceFromOffset(0)
	if strings.HasSuffix(mode, "first-ready") {
		r.t.GetStatus().Pieces.SetBit(first, true)
	}
	done := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		defer func() { done <- struct{}{} }()
		if mode == "explicit-mime" {
			w.Header().Set("Content-Type", "video/x-matroska")
		}
		fs := &TorrentFS{ctx: q.Context()}
		entry := &TorrentFSEntry{t: r.t, f: r.f, tfs: fs, storageType: r.storageType, pieceLength: r.pieceLength, numPieces: r.numPieces, totalLength: r.totalLength, readahead: r.readahead, File: NewMemoryFile(r.t, fs, s, r.f, r.f.Name)}
		r.t.readers[1] = entry
		http.StripPrefix("/files/", TorrentFileServer(seekFS{entry})).ServeHTTP(w, q)
	}))
	defer srv.Close()
	request := func(start int64, timeout time.Duration) (*http.Response, []byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/files/"+r.f.Name, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, start+4095))
		res, err := srv.Client().Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		return res, b, err
	}
	wait := func() {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("server still blocked")
		}
	}
	t.Logf("mime for .mkv = %q", mime.TypeByExtension(".mkv"))
	if mode != "mkv-cold" {
		_, _, err := request(seekResume, 250*time.Millisecond)
		wait()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("first request: %v reads=%v", err, s.reads)
		}
		t.Logf("before reconnect reads=%v", s.reads)
		s.reads = nil
	}
	res, b, err := request(seekTarget, 2*time.Second)
	wait()
	if err != nil {
		t.Fatalf("%v reads after handler exit=%v", err, s.reads)
	}
	wantType := "video/x-matroska"
	if strings.HasPrefix(mode, "unknown") {
		wantType = "application/octet-stream"
	}
	if got := res.Header.Get("Content-Type"); got != wantType {
		t.Fatalf("Content-Type %q, want %q", got, wantType)
	}
	for _, piece := range s.reads {
		if piece != target {
			t.Fatalf("range for %d read unrelated piece %d", target, piece)
		}
	}
	cr := res.Header.Get("Content-Range")
	t.Logf("HTTP %d Content-Range=%s length=%d pieces=%v", res.StatusCode, cr, res.ContentLength, s.reads)
	if res.StatusCode != 206 || cr != fmt.Sprintf("bytes %d-%d/%d", seekTarget, seekTarget+4095, r.f.Size) || res.ContentLength != 4096 || len(b) != 4096 || len(s.reads) == 0 || s.reads[len(s.reads)-1] != target {
		t.Fatal("incorrect range response")
	}
	for i, v := range b {
		if v != byte(target+off+i) {
			t.Fatalf("wrong byte %d", i)
		}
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
