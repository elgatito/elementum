package bittorrent

import (
	"bytes"
	"crypto/sha1"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/zeebo/bencode"

	"github.com/elgatito/elementum/broadcast"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
)

func TestCompletedFileNames(t *testing.T) {
	cases := []struct {
		files   []string
		isMovie bool
		season  int
		episode int
		want    map[string]string
	}{
		{
			files:   []string{"Dir/movie.2020.1080p.mkv", "Dir/movie.2020.1080p.eng.srt", "Dir/Sample/sample.mkv", "Dir/info.txt"},
			isMovie: true,
			want:    map[string]string{"Dir/movie.2020.1080p.mkv": "N.mkv", "Dir/movie.2020.1080p.eng.srt": "N.eng.srt"},
		},
		{
			files:   []string{"Dir/cd1.avi", "Dir/cd2.avi"},
			isMovie: true,
			want:    map[string]string{},
		},
		{
			files:  []string{"Pack/show.s01e01.mkv", "Pack/show.S01.E02.mkv", "Pack/show 1x03.mp4", "Pack/extras.mkv", "Pack/1920x1080.mkv"},
			season: 1,
			want:   map[string]string{"Pack/show.s01e01.mkv": "N S01E01.mkv", "Pack/show.S01.E02.mkv": "N S01E02.mkv", "Pack/show 1x03.mp4": "N S01E03.mp4"},
		},
		{
			files:   []string{"episode.mkv"},
			season:  2,
			episode: 5,
			want:    map[string]string{"episode.mkv": "N S02E05.mkv"},
		},
		{
			files: []string{"a.S01E01.720p.mkv", "a.S01E01.1080p.mkv"},
			want:  map[string]string{},
		},
	}

	for i, c := range cases {
		if got := completedFileNames(c.files, "N", c.isMovie, c.season, c.episode); !maps.Equal(got, c.want) {
			t.Errorf("case %d: got %v, want %v", i, got, c.want)
		}
	}
}

func TestSeedLimitReached(t *testing.T) {
	disk := &Torrent{DownloadStorage: config.StorageFile}
	cases := []struct {
		cfg  config.Configuration
		tor  *Torrent
		ts   TorrentStatus
		want string
	}{
		{cfg: config.Configuration{SeedTimeLimit: 60}, tor: disk, ts: TorrentStatus{SeedingTime: 60}, want: "Seeding time limit reached"},
		{cfg: config.Configuration{SeedTimeLimit: 60}, tor: disk, ts: TorrentStatus{FinishedTime: 60}, want: "Seeding time limit reached"},
		{cfg: config.Configuration{SeedTimeLimit: 60}, tor: disk, ts: TorrentStatus{SeedingTime: 59}},
		{cfg: config.Configuration{SeedTimeLimit: 60, SeedForever: true}, tor: disk, ts: TorrentStatus{SeedingTime: 60}},
		{cfg: config.Configuration{SeedTimeLimit: 60}, tor: &Torrent{DownloadStorage: config.StorageMemory}, ts: TorrentStatus{SeedingTime: 60}},
		{cfg: config.Configuration{SeedTimeRatioLimit: 100}, tor: disk, ts: TorrentStatus{SeedingTime: 50, ActiveTime: 100, AllTimeDownload: 1}, want: "Seeding time ratio reached"},
		{cfg: config.Configuration{SeedTimeRatioLimit: 100}, tor: disk, ts: TorrentStatus{SeedingTime: 40, ActiveTime: 100, AllTimeDownload: 1}},
		{cfg: config.Configuration{SeedTimeRatioLimit: 100}, tor: disk, ts: TorrentStatus{SeedingTime: 50, ActiveTime: 52}}, // files that were there
		{cfg: config.Configuration{ShareRatioLimit: 200}, tor: disk, ts: TorrentStatus{AllTimeDownload: 10, AllTimeUpload: 20}, want: "Share ratio reached"},
		{cfg: config.Configuration{ShareRatioLimit: 200}, tor: disk, ts: TorrentStatus{AllTimeDownload: 10, AllTimeUpload: 19}},
	}

	for i, c := range cases {
		s := &Service{config: &c.cfg}
		if got := s.seedLimitReached(c.tor, &c.ts, 100); got != "" {
			t.Errorf("case %d: got %q with no file chosen", i, got)
		}
		c.ts.TotalWanted = 1
		if got := s.seedLimitReached(c.tor, &c.ts, 100); got != c.want {
			t.Errorf("case %d: got %q, want %q", i, got, c.want)
		}
	}
}

func TestEpisodeFromFileName(t *testing.T) {
	cases := []struct {
		name            string
		show            string
		season, episode int
		ok              bool
	}{
		{"The.Pitt.2025.S01E02.1080p.WEB.mkv", "The Pitt 2025", 1, 2, true},
		{"Fallout - 1x08 - The Beginning.mkv", "Fallout", 1, 8, true},
		{"S02E10.mkv", "", 2, 10, true},
		{"My.Movie.2020.WEBDL.mp4", "", 0, 0, false},
	}
	for _, c := range cases {
		show, season, episode, ok := EpisodeFromFileName(c.name)
		if show != c.show || season != c.season || episode != c.episode || ok != c.ok {
			t.Errorf("%s: got %q %d %d %v", c.name, show, season, episode, ok)
		}
	}
}

func TestSetTargets(t *testing.T) {
	dir, dst := t.TempDir(), t.TempDir()
	write := func(path, content string) string {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(content), 0o600)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write(filepath.Join(dst, "a.mkv"), "another movie")
	write(filepath.Join(dst, "a (2).mkv"), "another movie")
	write(filepath.Join(dst, "N S01E02.mkv"), "a better copy")
	write(filepath.Join(dst, "video.avi"), "video")

	s := &Service{config: &config.Configuration{CompletedRename: true}}
	moves := []*fileMove{}
	want := []string{}
	for i, c := range []struct{ name, want string }{
		{"X/a.mkv", "a (3).mkv"},               // never over a file that is there
		{"Y/a.mkv", "a (4).mkv"},               // nor over one of the same torrent
		{"X/s.S01E01.mkv", "N S01E01.mkv"},     //
		{"X/s.S01E02.mkv", "s.S01E02.mkv"},     // the new name is taken
		{"X/extracted/video.avi", "video.avi"}, // unpacked again
	} {
		m := &fileMove{index: i, name: filepath.FromSlash(c.name), src: write(filepath.Join(dir, c.name), "video")}
		if strings.Contains(c.name, extractedDir) {
			m.index = -1
		}
		moves, want = append(moves, m), append(want, c.want)
	}
	s.setTargets(moves, &database.BTItem{Type: showType, Season: 1}, dst, "N")
	for i, m := range moves {
		if m.dst != filepath.Join(dst, want[i]) {
			t.Errorf("%s goes to %s, want %s", m.name, m.dst, want[i])
		}
	}
}

// testService starts a session. Another one can connect to cfg.ListenInterfaces.
func testService(t *testing.T, cfg *config.Configuration) *Service {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ListenInterfaces = l.Addr().String()
	l.Close()
	s := &Service{config: cfg, alertsBroadcaster: broadcast.New[*Alert]()}
	s.q = NewQueue(s)
	settings := testSettings(0)
	settings.SetStr("listen_interfaces", cfg.ListenInterfaces)
	settings.SetInt("alert_mask", int(lt.AlertStatusNotification|lt.AlertStorageNotification|lt.AlertErrorNotification))
	settings.SetInt("min_reconnect_time", 1)
	if cfg.DownloadStorage == config.StorageMemory {
		setMemoryStorageSettings(settings)
	}
	if !s.setSessionSettings(settings) {
		t.Fatal("session was not created")
	}
	s.wg.Add(2)
	go s.onAlertsConsumer()
	go s.onSaveResumeDataConsumer()
	t.Cleanup(func() {
		s.Closer.Set()
		s.CloseSession()
	})
	return s
}

// seedingTorrent adds a torrent with one piece per file to a new session. Files are on disk with their name as content,
// the ones that end in ".part" only in part and not selected for download.
func seedingTorrent(t *testing.T, cfg *config.Configuration, names ...string) *Torrent {
	t.Helper()
	const size = 16384
	data := func(name string) []byte { return []byte(strings.Repeat(name, size/len(name)+1)[:size]) }

	files, pieces := []any{}, []byte{}
	for _, name := range names {
		sum := sha1.Sum(data(name))
		pieces = append(pieces, sum[:]...)
		files = append(files, map[string]any{"length": size, "path": strings.Split(name, "/")})
		content := data(name)
		if strings.HasSuffix(name, ".part") {
			content = content[:100]
		}
		path := filepath.Join(cfg.DownloadPath, "Show", filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, content, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	b, err := bencode.EncodeBytes(map[string]any{"info": map[string]any{
		"name": "Show", "piece length": size, "pieces": string(pieces), "files": files}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "a.torrent")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}

	s := testService(t, cfg)
	tor, err := s.AddTorrent(nil, AddOptions{URI: path, DownloadStorage: config.StorageFile})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range tor.files {
		if !strings.HasSuffix(f.Name, ".part") {
			tor.DownloadFile(f)
		}
	}
	waitSaved(t, tor)
	for i := 0; ; i++ {
		tor.UpdateStatus(0)
		if ts := tor.GetStatus(); ts.IsFinished && ts.State != int(lt.TorrentStatusCheckingFiles) && ts.TotalDone > 0 {
			break
		}
		if i == 250 {
			t.Fatalf("not finished: %+v", tor.GetStatus())
		}
		time.Sleep(20 * time.Millisecond)
	}
	return tor
}

// waitFor polls a condition that something in the background fulfils.
// waitSaved waits for the last file of a new torrent that is written in the background, so nothing is written to the folders
// of a test that is over.
func waitSaved(t *testing.T, tor *Torrent) {
	t.Helper()
	path := filepath.Join(config.Get().Info.TempPath, tor.InfoHash()+".torrent")
	waitFor(t, "saved", func() bool { return util.FileExists(path) })
	os.Remove(path) // the same torrent can be added again
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; !ok(); i++ {
		if i == 250 {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func assertFile(t *testing.T, path, start string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || len(b) != 16384 || !strings.HasPrefix(string(b), start) {
		t.Errorf("%s: %d bytes, %v", path, len(b), err)
	}
}

func names(t *testing.T, dir string) (out []string) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Error(err)
	}
	for _, f := range files {
		out = append(out, f.Name())
	}
	return
}

// otherDisk returns a folder on another disk than the temporary one, or skips the test
func otherDisk(t *testing.T) string {
	dir, err := os.MkdirTemp("/dev/shm", "elementum-test")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if sameDisk(t.TempDir(), dir) {
		t.Skip("no other disk")
	}
	return dir
}

func TestMoveCompleted(t *testing.T) {
	t.Run("same disk", func(t *testing.T) { testMoveCompleted(t, t.TempDir()) })
	t.Run("another disk", func(t *testing.T) { testMoveCompleted(t, otherDisk(t)) })
}

func testMoveCompleted(t *testing.T, completed string) {
	dir := t.TempDir()
	cfg := &config.Configuration{DownloadPath: dir, TorrentsPath: t.TempDir(), CompletedMove: true, CompletedShowsPath: completed}
	tor := seedingTorrent(t, cfg, "S1/01.mkv", "S2/01.mkv", "S2/extra.part")
	s, show := tor.Service, filepath.Join(dir, "Show")
	// Another torrent has a file in the same folder
	other := filepath.Join(show, "S1", "other.mkv")
	if err := os.WriteFile(other, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}

	database.GetStorm().UpdateBTItem(tor.InfoHash(), 0, showType, nil, "")
	item := database.GetStorm().GetBTItem(tor.InfoHash())
	tor.PlayerAttached.Store(1)
	if err := s.moveCompleted(tor, item); err != errMoveLater {
		t.Fatalf("a torrent that plays: %v", err)
	}
	tor.PlayerAttached.Store(0)
	if got := names(t, completed); len(got) != 0 {
		t.Fatalf("left in the completed folder: %v", got)
	}

	tor.UpdateStatus(0)
	// Alerts of other flushes must not be taken for the end of the move, the old paths would be saved then
	tor.withHandle(func(th lt.TorrentHandle) {
		for range 200 {
			th.FlushCache()
		}
	})
	if err := s.moveCompleted(tor, item); err != nil {
		t.Fatal(err)
	}
	check := func(tor *Torrent) {
		t.Helper()
		assertFile(t, filepath.Join(completed, "01.mkv"), "S1/01.mkv")
		assertFile(t, filepath.Join(completed, "01 (2).mkv"), "S2/01.mkv")
		if got := names(t, completed); len(got) != 2 {
			t.Errorf("completed folder has %v", got)
		}
		waitFor(t, "seeding from the new place", func() bool {
			tor.UpdateStatus(0)
			ts := tor.GetStatus()
			return ts.IsFinished && !ts.Paused && ts.State != int(lt.TorrentStatusCheckingFiles) && ts.TotalWantedDone == 2*16384
		})
		if len(tor.filesToMove()) != 0 {
			t.Error("the files would be moved again")
		}
		// Played under the same address, from the new place
		f, err := NewTorrentFS(tor.Service, httptest.NewRequest("GET", "/", nil)).Open("/Show/S2/01.mkv")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		b := make([]byte, 100)
		if n, err := f.Read(b); n != len(b) || !strings.HasPrefix(string(b), "S2/01.mkv") {
			t.Errorf("read %q, %v", b[:n], err)
		}
		if !tor.HasReaders() {
			t.Error("the reader does not hold up a move")
		}
	}
	check(tor)
	if _, err := os.Stat(other); err != nil {
		t.Errorf("the file of another torrent: %v", err)
	}
	if got := names(t, filepath.Join(show, "S2")); !slices.Equal(got, []string{"extra.part"}) {
		t.Errorf("folder with a file that is not downloaded: %v", got)
	}

	// libtorrent reads the new files: a recheck finds all pieces
	tor.ForceRecheck()
	time.Sleep(100 * time.Millisecond)
	check(tor)

	// After a restart: the torrent file and the resume data are all there is
	resume := filepath.Join(cfg.TorrentsPath, tor.InfoHash()+".fastresume")
	uri := filepath.Join(t.TempDir(), "saved.torrent")
	if err := os.WriteFile(uri, tor.GetMetadata(), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "resume data with the new paths", func() bool {
		b, _ := os.ReadFile(resume)
		return bytes.Contains(b, []byte(filepath.Join(completed, "01 (2).mkv")))
	})
	restarted := func(firstTime bool) *Torrent {
		t.Helper()
		s.RemoveTorrent(ui.For(nil), tor, RemoveOptions{ForceDrop: true, ForceKeepTorrentData: true})
		var err error
		if tor, err = s.AddTorrent(nil, AddOptions{URI: uri, DownloadStorage: config.StorageFile, FirstTime: firstTime}); err != nil {
			t.Fatal(err)
		}
		return tor
	}
	hash := tor.InfoHash()
	check(restarted(false))
	if tor.InfoHash() != hash || tor.files[1].Path != filepath.Join("Show", "S2", "01.mkv") {
		t.Errorf("another torrent after a restart: %s, %s", tor.InfoHash(), tor.files[1].Path)
	}

	// A moved file that is gone is not downloaded into the completed folder again
	away := filepath.Join(t.TempDir(), "away.mkv")
	b, _ := os.ReadFile(filepath.Join(completed, "01.mkv"))
	if err := errors.Join(os.WriteFile(away, b, 0o600), os.Remove(filepath.Join(completed, "01.mkv"))); err != nil {
		t.Fatal(err)
	}
	restarted(false)
	time.Sleep(200 * time.Millisecond)
	tor.UpdateStatus(0)
	if ts := tor.GetStatus(); !ts.Paused || ts.AutoManaged || !tor.hasMovedFiles() {
		t.Errorf("not paused with a missing file: %+v", ts)
	}
	if err := os.WriteFile(filepath.Join(completed, "01.mkv"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	check(restarted(false)) // the disk is mounted again
	os.Remove(filepath.Join(completed, "01.mkv"))
	if restarted(true); tor.hasMovedFiles() {
		t.Error("the user's new download would go to the completed folder")
	}
}

// A torrent that is removed together with its files leaves the moved ones, they are part of the library.
func TestRemoveMovedWithData(t *testing.T) {
	dir, completed := t.TempDir(), t.TempDir()
	cfg := &config.Configuration{DownloadPath: dir, TorrentsPath: t.TempDir(), CompletedMove: true, CompletedMoviesPath: completed}
	tor := seedingTorrent(t, cfg, "a.mkv", "Sub/extra.part")
	database.GetStorm().UpdateBTItem(tor.InfoHash(), 0, movieType, nil, "")
	if err := tor.Service.moveCompleted(tor, database.GetStorm().GetBTItem(tor.InfoHash())); err != nil {
		t.Fatal(err)
	}
	tor.Service.RemoveTorrent(ui.For(nil), tor, RemoveOptions{ForceDrop: true, ForceDelete: true})
	tor.dropped.Wait()
	time.Sleep(time.Second) // libtorrent deletes files in the background
	assertFile(t, filepath.Join(completed, "a.mkv"), "a.mkv")
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("left in the download folder: %v", got)
	}
}

// The checks of the loop: a finished torrent is moved while it seeds, but not while somebody reads it.
func TestMoveIfFinished(t *testing.T) {
	completed := t.TempDir()
	cfg := &config.Configuration{DownloadPath: t.TempDir(), TorrentsPath: t.TempDir(), CompletedMove: true, CompletedMoviesPath: completed}
	tor := seedingTorrent(t, cfg, "a.mkv", "b.part")
	s := tor.Service
	database.GetStorm().UpdateBTItem(tor.InfoHash(), 0, "", nil, "")
	s.moveIfFinished(tor)
	if s.moving.Load() {
		t.Error("a torrent of unknown type keeps the others waiting")
	}
	database.GetStorm().UpdateBTItem(tor.InfoHash(), 0, movieType, nil, "")

	f, err := NewTorrentFS(s, httptest.NewRequest("GET", "/", nil)).Open("/Show/a.mkv")
	if err != nil {
		t.Fatal(err)
	}
	s.moveIfFinished(tor)
	if s.moving.Load() || tor.hasMovedFiles() {
		t.Error("moved while it is read")
	}
	f.Close()
	if tor.isMovedAndIdle() {
		t.Error("would be removed before it is moved")
	}

	s.moveIfFinished(tor)
	waitFor(t, "move", func() bool { return tor.hasMovedFiles() && !s.moving.Load() })
	assertFile(t, filepath.Join(completed, "a.mkv"), "a.mkv")
	if tor.moveFailed.Load() || s.GetTorrentByHash(tor.InfoHash()) != tor {
		t.Error("the torrent is not there anymore")
	}

	// Another client gets the file from the moved torrent
	dir := t.TempDir()
	peer := testService(t, &config.Configuration{DownloadPath: dir, TorrentsPath: t.TempDir()})
	got, err := peer.AddTorrent(nil, AddOptions{URI: "magnet:?xt=urn:btih:" + tor.InfoHash() + "&x.pe=" + cfg.ListenInterfaces, DownloadStorage: config.StorageFile})
	if err != nil {
		t.Fatal(err)
	}
	got.DownloadFile(got.files[0])
	waitFor(t, "download from the moved torrent", func() bool { return got.hasFile(got.files[0]) })
	if err := got.flushFiles(); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dir, "Show", "a.mkv"), "a.mkv")

	tor.UpdateStatus(0)
	if !tor.isMovedAndIdle() {
		t.Error("would stay after its seeding is over")
	}
	tor.PlayerAttached.Store(1)
	if tor.isMovedAndIdle() {
		t.Error("would be removed while it plays")
	}
}

// Of an archive only the unpacked video is moved. The archive stays and seeds.
func TestMoveUnpackedArchive(t *testing.T) {
	dir, completed := t.TempDir(), t.TempDir()
	tor := seedingTorrent(t, &config.Configuration{DownloadPath: dir, TorrentsPath: t.TempDir(), CompletedMoviesPath: completed},
		"a.part1.rar", "a.part2.rar", "a.r00", "a.nfo", "Subs/subs.rar")
	database.GetStorm().UpdateBTItem(tor.InfoHash(), 0, movieType, nil, "")
	extracted := filepath.Join(dir, "Show", extractedDir)
	if err := errors.Join(os.Mkdir(extracted, 0o755), os.WriteFile(filepath.Join(extracted, "a.mkv"), []byte("video"), 0o600)); err != nil {
		t.Fatal(err)
	}
	f, err := NewTorrentFS(tor.Service, httptest.NewRequest("GET", "/", nil)).Open("/Show/extracted/a.mkv")
	if err != nil {
		t.Fatalf("the unpacked video can't be played: %v", err)
	}
	f.Close()

	// What else an archive can have must not be served: anyone in the network can ask for it
	secret := filepath.Join(t.TempDir(), "secret")
	if err := errors.Join(os.WriteFile(secret, nil, 0o600), os.Mkdir(filepath.Join(extracted, "dir"), 0o755), os.Symlink(secret, filepath.Join(extracted, "link"))); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"extracted/dir", "extracted/link", "extracted/none", "none", "", "extracted", ".."} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/Show/"+name, nil)
		if FileServer(NewTorrentFS(tor.Service, r)).ServeHTTP(w, r); w.Code != http.StatusNotFound {
			t.Errorf("/Show/%s: %d", name, w.Code)
		}
	}
	os.RemoveAll(filepath.Join(extracted, "dir"))
	os.Remove(filepath.Join(extracted, "link"))

	if err := tor.Service.moveCompleted(tor, database.GetStorm().GetBTItem(tor.InfoHash())); err != nil {
		t.Fatal(err)
	}
	if got := names(t, completed); !slices.Equal(got, []string{"a.mkv", "a.nfo"}) {
		t.Errorf("completed folder has %v", got)
	}
	if got := names(t, filepath.Join(dir, "Show")); !slices.Equal(got, []string{"Subs", "a.part1.rar", "a.part2.rar", "a.r00"}) {
		t.Errorf("download folder has %v", got)
	}
}

// A torrent added again right after its removal must not be taken by that removal, which runs in the background.
func TestAddRightAfterRemoval(t *testing.T) {
	tor := seedingTorrent(t, &config.Configuration{DownloadPath: t.TempDir(), TorrentsPath: t.TempDir()}, "a.mkv")
	s, uri := tor.Service, tor.TorrentFile()
	copied := filepath.Join(t.TempDir(), "b.torrent")
	b, err := os.ReadFile(uri)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, b, 0o600); err != nil {
		t.Fatal(err)
	}

	tor.muHandle.RLock() // a call to libtorrent that holds up the removal
	s.RemoveTorrent(ui.For(nil), tor, RemoveOptions{ForceDrop: true, ForceKeepTorrentData: true})
	time.AfterFunc(200*time.Millisecond, tor.muHandle.RUnlock)
	again, err := s.AddTorrent(nil, AddOptions{URI: copied, DownloadStorage: config.StorageFile})
	if err != nil {
		t.Fatal(err)
	}
	if again.th.Equal(tor.th) {
		t.Error("got the torrent that is about to be removed")
	}
}

// A power cut can leave an empty torrent file, with which the torrent is gone after a restart.
func TestSaveMetainfoReplacesAnEmptyFile(t *testing.T) {
	cfg := *config.Get()
	cfg.DownloadPath, cfg.TorrentsPath = t.TempDir(), t.TempDir()
	tor := seedingTorrent(t, &cfg, "a.mkv")
	dir := t.TempDir()
	file := filepath.Join(dir, tor.InfoHash()+".torrent")
	for before, want := range map[string]string{"": string(tor.GetMetadata()), "kept": "kept"} {
		if err := os.WriteFile(file, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := tor.SaveMetainfo(dir)
		if got, _ := os.ReadFile(file); err != nil || string(got) != want {
			t.Errorf("a file with %q became %q, %v", before, got, err)
		}
	}
}

// Torrents come back after a restart as they were left, or paused if that is set. libtorrent used to start the latter itself.
func TestPausedAfterRestart(t *testing.T) {
	cfg := &config.Configuration{DownloadPath: t.TempDir(), TorrentsPath: t.TempDir()}
	tor := seedingTorrent(t, cfg, "a.mkv")
	s, resume := tor.Service, filepath.Join(cfg.TorrentsPath, tor.InfoHash()+".fastresume")
	uri := filepath.Join(t.TempDir(), "saved.torrent")
	if err := os.WriteFile(uri, tor.GetMetadata(), 0o600); err != nil {
		t.Fatal(err)
	}

	limit := getPlatformSpecificConnectionLimit()
	for _, c := range []struct {
		name                        string
		leftPaused, load, firstTime bool
		want                        bool
	}{
		{name: "left running"},
		{name: "left running, loaded paused", load: true, want: true},
		{name: "left paused", leftPaused: true, want: true},
		{name: "left paused, added again by the user", leftPaused: true, firstTime: true},
	} {
		saved := "6:pausedi0e"
		if tor.Resume(); c.leftPaused {
			tor.Pause()
			saved = "6:pausedi1e"
		}
		waitFor(t, c.name+": resume data", func() bool {
			tor.withHandle(func(th lt.TorrentHandle) { th.SaveResumeData() })
			b, _ := os.ReadFile(resume)
			return bytes.Contains(b, []byte(saved)) && bytes.Contains(b, fmt.Appendf(nil, "15:max_connectionsi%de", limit))
		})
		limit += 50 // of the user, it wins over the saved one
		cfg.ConnectionsLimit = limit
		s.RemoveTorrent(ui.For(nil), tor, RemoveOptions{ForceDrop: true, ForceKeepTorrentData: true})
		var err error
		if tor, err = s.AddTorrent(nil, AddOptions{URI: uri, DownloadStorage: config.StorageFile, Paused: c.load, FirstTime: c.firstTime}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1500 * time.Millisecond) // libtorrent decides each second what to start
		tor.UpdateStatus(0)
		ts := tor.GetStatus()
		if ts.Paused != c.want {
			t.Errorf("%s: paused %v, auto managed %v", c.name, ts.Paused, ts.AutoManaged)
		}
		if c.load && ts.NeedSaveResume {
			t.Errorf("%s: the pause would be saved, and stay when the setting is turned off", c.name)
		}
	}
}
