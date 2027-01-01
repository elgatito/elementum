package bittorrent

import (
	"strings"
	"testing"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/anacrolix/sync"

	"github.com/elgatito/elementum/config"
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
		setPlaying(tor, tc.playing)
		if got := tor.isIdle(); got != tc.want {
			t.Errorf("%s: idle = %v", name, got)
		}
	}
}

// Each of these ended the whole program in the decoder. Lists as deep as in a real torrent are fine.
func TestLoadHarmfulTorrent(t *testing.T) {
	for name, in := range map[string]string{
		"lists without end": "d4:info" + strings.Repeat("l", 20<<20),
		"2 GB string":       "d4:info2147483647:a",
		"no number":         "d4:infoi12",
		"no string":         "d4:info12",
		"negative length":   "d-4:info",
	} {
		if err := (&TorrentFile{}).LoadFromBytes([]byte(in)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	for _, in := range []string{"d4:infod4:name1:aee", "de", "li1e0:e", "3:abc", "d1:a" + strings.Repeat("l", 99) + strings.Repeat("e", 100)} {
		if err := checkBencode([]byte(in)); err != nil {
			t.Errorf("%.30q: %s", in, err)
		}
	}
}

// Numbers that an add-on sends index the lists of names.
func TestUnknownNumbersOfProvider(t *testing.T) {
	var tor TorrentFile
	if err := tor.UnmarshalJSON([]byte(`{"name": "A 720p", "resolution": 99, "video_codec": -1, "audio_codec": 99, "rip_type": 99}`)); err != nil {
		t.Fatal(err)
	}
	if tor.Resolution != Resolution720p || tor.VideoCodec != 0 || tor.AudioCodec != 0 || tor.RipType != 0 {
		t.Errorf("got %+v", tor)
	}
	tor.StreamInfo()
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

// A magnet is in the list while its metadata is awaited. The debug page shows it then too.
func TestTorrentInfoWithoutMetadata(t *testing.T) {
	s := testService(t, &config.Configuration{DownloadPath: t.TempDir(), TorrentsPath: t.TempDir()})
	const hash = "0123456789abcdef0123456789abcdef01234567"
	cancel, added := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(added)
		s.AddTorrent(nil, AddOptions{URI: "magnet:?xt=urn:btih:" + hash + "&dn=Film", DownloadStorage: config.StorageFile, Cancel: cancel})
	}()
	defer func() { close(cancel); <-added }()
	waitFor(t, "magnet in the list", func() bool { return s.GetTorrentByHash(hash) != nil })

	tor := s.GetTorrentByHash(hash)
	if b := tor.GetMetadata(); len(b) != 0 {
		t.Errorf("metadata from nowhere: %q", b)
	}
	var page strings.Builder
	tor.TorrentInfo(nil, &page, true, true)
	if !strings.Contains(page.String(), "Title:              Film") {
		t.Errorf("no title in %q", page.String())
	}
}

// Kodi tells a duration below a second while a video opens: divided by it as a whole number, the program ended.
func TestStatusOfVideoWithoutDuration(t *testing.T) {
	tor := &Torrent{muHandle: &sync.RWMutex{}}
	tor.playing.Add(1)
	tor.status.Store(&TorrentStatus{})
	btp := &Player{t: tor, p: &PlayerParams{VideoDuration: 0.5}}
	if line, _, _ := btp.statusStrings(50, tor.GetStatus()); !strings.Contains(line, "50.00%") || strings.Contains(line, "MBit") {
		t.Errorf("status is %q", line)
	}
}

// A torrent that seeds is changed for libtorrent each second, by its counters: all files were written again each 15 seconds.
func TestSeedingIsRarelySaved(t *testing.T) {
	tor, now := &Torrent{DownloadStorage: config.StorageFile}, time.Now()
	st := TorrentStatus{HasMetadata: true, NeedSaveResume: true, State: int(lt.TorrentStatusSeeding), TotalDone: 10, TotalWanted: 10}
	save := func(what string, want bool) {
		t.Helper()
		copied := st
		tor.status.Store(&copied)
		if got := tor.needsResumeSave(now); got != want {
			t.Errorf("%s: saved = %v", what, got)
		}
	}
	save("first time", true)
	st.SeedingTime, st.AllTimeUpload = 15, 1000
	save("only the counters", false)
	st.TotalWanted = 20
	save("one more file is chosen", true)
	st.TotalDone = 11
	save("new piece", true)
	st.Paused = true
	save("paused", true)
	st.NeedSaveResume = false
	now = now.Add(countersSaveInterval)
	save("nothing", false)
	st.NeedSaveResume = true
	save("counters after a while", true)
	tor.DownloadStorage = config.StorageMemory
	st.Paused = false
	save("memory", false)
}
