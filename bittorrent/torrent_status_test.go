package bittorrent

import (
	"testing"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/anacrolix/sync"
)

func TestWithHandleRefusesWithoutLiveHandle(t *testing.T) {
	tor := &Torrent{muHandle: &sync.RWMutex{}}

	if tor.withHandle(func(lt.TorrentHandle) { t.Fatal("called without handle") }) {
		t.Fatal("expected false for missing handle")
	}

	if tor.GetMetadata() != nil {
		t.Fatal("expected no metadata without handle")
	}

	tor.Closer.Set()
	if tor.withHandle(func(lt.TorrentHandle) { t.Fatal("called on closed torrent") }) {
		t.Fatal("expected false for closed torrent")
	}
}

func TestHasFileChecksOnlyFilePieces(t *testing.T) {
	tor := &Torrent{muHandle: &sync.RWMutex{}, muStatus: &sync.Mutex{}}
	pieces := make(Bitfield, 2)
	for i := 0; i <= 7; i++ {
		pieces.SetBit(i, true)
	}
	tor.status.Store(&TorrentStatus{State: StatusFinished, Pieces: pieces, UpdatedAt: time.Now()})

	if !tor.hasFile(&File{PieceStart: 2, PieceEnd: 7}) {
		t.Fatal("expected downloaded file")
	}
	if tor.hasFile(&File{PieceStart: 7, PieceEnd: 8}) {
		t.Fatal("expected file with missing piece to be not downloaded")
	}
	if tor.hasFile(nil) {
		t.Fatal("expected false for nil file")
	}

	tor.status.Store(&TorrentStatus{State: StatusAllocating, Pieces: pieces, UpdatedAt: time.Now()})
	if tor.hasFile(&File{PieceStart: 2, PieceEnd: 7}) {
		t.Fatal("expected false while allocating")
	}
}

// An idle torrent is asked for its status rarely, so nothing that still changes may count as one.
func TestIsIdle(t *testing.T) {
	for name, tc := range map[string]struct {
		status  TorrentStatus
		playing bool
		want    bool
	}{
		"paused":             {status: TorrentStatus{Paused: true}, want: true},
		"finished":           {status: TorrentStatus{IsFinished: true}, want: true},
		"downloading":        {status: TorrentStatus{}},
		"finished with peer": {status: TorrentStatus{IsFinished: true, NumPeers: 1}},
		"still sending":      {status: TorrentStatus{Paused: true, UploadRate: 1}},
		"being moved":        {status: TorrentStatus{IsFinished: true, MovingStorage: true}},
		"playing":            {status: TorrentStatus{IsFinished: true}, playing: true},
	} {
		tor := &Torrent{}
		tor.status.Store(&tc.status)
		tor.IsPlaying.Store(tc.playing)
		if got := tor.isIdle(); got != tc.want {
			t.Errorf("%s: idle = %v", name, got)
		}
	}
}

func TestSameTorrentFile(t *testing.T) {
	saved := "d8:announce1:a13:creation datei1e4:infod4:name1:nee"
	for name, tc := range map[string]struct {
		file string
		want bool
	}{
		"other date":    {"d8:announce1:a13:creation datei2e4:infod4:name1:nee", true},
		"no date":       {"d8:announce1:a4:infod4:name1:nee", true},
		"other tracker": {"d8:announce1:b13:creation datei1e4:infod4:name1:nee", false},
		"title added":   {"d8:announce1:a13:creation datei1e4:infod4:name1:ne5:title1:te", false},
		"damaged":       {"d8:announce", false},
		"old format":    {`{"uri":"magnet:"}`, false},
	} {
		if got := sameTorrentFile([]byte(saved), []byte(tc.file)); got != tc.want {
			t.Errorf("%s: same = %v", name, got)
		}
	}
}
