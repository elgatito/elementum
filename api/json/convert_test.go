package jsonapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/transcode"
)

const testClips = "../../transcode/testdata"

// testFilmSession is ready with one of the converter's clips, a separate audio file and separate subtitles.
func testFilmSession(t *testing.T, clip string) *session {
	t.Helper()
	resetSessions(t)
	dir := t.TempDir()
	for _, name := range []string{clip, "sound.ac3"} {
		path, _ := filepath.Abs(filepath.Join(testClips, name))
		if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "film.srt"), []byte("1\n00:00:02,000 --> 00:00:04,000\nHello\n\n2\n00:00:20,000 --> 00:00:22,000\nBye\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "bad.mka"), []byte("no sound"), 0o644)

	oldFS, oldSelect := streamFS, selectTrack
	streamFS = func(*http.Request) http.FileSystem { return http.Dir(dir) }
	selectTrack = func(*bittorrent.Torrent, context.Context, *bittorrent.File) error { return nil }
	t.Cleanup(func() {
		sessions.Lock()
		for _, sess := range sessions.byID {
			if sess.stream != nil {
				sess.stream.Close()
			}
		}
		sessions.Unlock()
		streamFS, selectTrack = oldFS, oldSelect
	})

	file := func(i int, name string) *bittorrent.File {
		return &bittorrent.File{Index: i, Path: name, Name: name, Size: 1}
	}
	sess := addSession("SID", PlaybackStateReady)
	sess.file = file(0, clip)
	m, err := probe(t.Context(), sess.file)
	if err != nil {
		t.Fatal(err)
	}
	sess.film = &film{
		file: sess.file, media: m,
		audio:     []bittorrent.Track{{File: file(7, "sound.ac3"), Label: "Dub"}, {File: file(8, "bad.mka"), Label: "Bad"}},
		subtitles: []bittorrent.Track{{File: file(9, "film.srt"), Label: "Full"}},
	}
	return sess
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) (v T) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return v
}

const (
	tvCaps     = `{"containers":["mkv"],"video":["h264"],"audio":["dts","ac3","aac"],"channels":6}`
	chromeCaps = `{"containers":["mkv","mp4"],"video":["h264"],"audio":["aac","mp3"],"channels":2}`
)

func TestPlaybackMedia(t *testing.T) {
	testFilmSession(t, "film.mkv")
	m := decode[PlaybackSession](t, serve(playbackEngine(), http.MethodGet, "/api/playback/SID", "")).Media
	if m == nil || m.Container != "mkv" || m.Video.Codec != "h264" || m.Video.Hdr != "none" || len(m.Audio) != 3 || len(m.Subtitles) != 2 {
		t.Fatalf("%+v", m)
	}
	if a := m.Audio[0]; a.Id != "1" || a.Label != "Dub" || *a.Language != "rus" || *a.Codec != "dts" || *a.Channels != 1 || !a.Default || a.External {
		t.Errorf("track of the film: %+v", a)
	}
	if a := m.Audio[1]; a.Id != "f7" || a.Label != "Dub" || a.Codec != nil || a.Default || !a.External {
		t.Errorf("separate track: %+v", a)
	}
}

func TestPlaybackStream(t *testing.T) {
	sess := testFilmSession(t, "film.mkv")
	r := playbackEngine()
	ask := func(caps string) PlaybackStream {
		return decode[PlaybackStream](t, serve(r, http.MethodPost, "/api/playback/SID/stream", caps))
	}
	path := func(s PlaybackStream) string { return strings.TrimPrefix(s.Url, "http://tv.example:65220") }

	s := ask(tvCaps)
	if s.Type != PlaybackStreamTypeFile || !strings.Contains(s.Url, "/api/stream/SID/0?") {
		t.Errorf("a file the device plays: %+v", s)
	}
	if w := serve(r, http.MethodHead, path(s), ""); w.Code != http.StatusOK {
		t.Errorf("its link: %d", w.Code)
	}

	// Only the link authorizes it
	oldLogin, oldPassword := config.Args.LocalLogin, config.Args.LocalPassword
	t.Cleanup(func() { config.Args.LocalLogin, config.Args.LocalPassword = oldLogin, oldPassword })
	s = ask(chromeCaps)
	config.Args.LocalLogin, config.Args.LocalPassword = "user", "pass"
	if s.Type != PlaybackStreamTypeHls || s.Video != PlaybackStreamVideoCopy || s.Audio != PlaybackStreamAudioConvert {
		t.Fatalf("sound the device cannot play: %+v", s)
	}
	list := path(s)
	w := serve(r, http.MethodGet, list, "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/vnd.apple.mpegurl" || !strings.HasPrefix(w.Body.String(), "#EXTM3U") {
		t.Fatalf("playlist: %d %v %s", w.Code, w.Header(), w.Body)
	}
	segment := strings.TrimSuffix(list, "index.m3u8") + "1.ts"
	sess.seen = time.Now().Add(-time.Hour)
	if w := serve(r, http.MethodHead, segment, ""); w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "video/mp2t" {
		t.Errorf("HEAD: %d %v", w.Code, w.Header())
	}
	if time.Since(sess.seen) > time.Minute {
		t.Error("a request does not keep the session")
	}
	if w := serve(r, http.MethodGet, segment, ""); w.Code != http.StatusOK || w.Body.Len() < 188 || w.Body.Bytes()[0] != 0x47 {
		t.Errorf("segment: %d, %d bytes", w.Code, w.Body.Len())
	}
	for _, name := range []string{"99.ts", "-1.ts", "01.ts", "1.ts.ts", "x", "1.mp4"} {
		if w := serve(r, http.MethodGet, strings.TrimSuffix(list, "index.m3u8")+name, ""); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := serve(r, http.MethodGet, "/api/hls/WRONG/index.m3u8", ""); w.Code != http.StatusForbidden {
		t.Errorf("unknown link: %d", w.Code)
	}
	config.Args.LocalLogin, config.Args.LocalPassword = oldLogin, oldPassword

	// The user chooses a separate track: the old link ends
	s = ask(strings.Replace(chromeCaps, "{", `{"audio_track":"f7",`, 1))
	if s.Type != PlaybackStreamTypeHls || s.Audio != PlaybackStreamAudioConvert || path(s) == list {
		t.Errorf("separate track: %+v", s)
	}
	if w := serve(r, http.MethodGet, list, ""); w.Code != http.StatusForbidden {
		t.Errorf("link of the old stream: %d", w.Code)
	}
	if w := serve(r, http.MethodGet, strings.TrimSuffix(path(s), "index.m3u8")+"4.ts", ""); w.Code != http.StatusOK || w.Body.Len() < 188 {
		t.Errorf("segment with the separate track: %d", w.Code)
	}

	for body, want := range map[string]int{
		`{"containers":[],"video":[],"audio":[],"channels":0}`: http.StatusBadRequest,
		`{`: http.StatusBadRequest,
		strings.Replace(tvCaps, "{", `{"audio_track":"5",`, 1):  http.StatusNotFound,
		strings.Replace(tvCaps, "{", `{"audio_track":"f8",`, 1): http.StatusBadGateway,
	} {
		if w := serve(r, http.MethodPost, "/api/playback/SID/stream", body); w.Code != want {
			t.Errorf("%s: %d, want %d", body, w.Code, want)
		}
	}
	if w := serve(r, http.MethodGet, path(s), ""); w.Code != http.StatusOK {
		t.Errorf("a refused request ended the stream: %d", w.Code)
	}

	// Only MP4 segments carry AV1
	sess.film.media.Video.Codec = "av1"
	mp4 := strings.Replace(chromeCaps, `"h264"`, `"av1"`, 1)
	if s := ask(mp4); s.Video != PlaybackStreamVideoConvert {
		t.Errorf("AV1 for an app without MP4 segments: %+v", s)
	}
	sess.film.media.Video.Codec = "rv40"
	if w := serve(r, http.MethodPost, "/api/playback/SID/stream", tvCaps); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"cannot_convert"`) {
		t.Errorf("unknown codec: %d %s", w.Code, w.Body)
	}

	serve(r, http.MethodDelete, "/api/playback/SID", "")
	if w := serve(r, http.MethodGet, path(s), ""); w.Code != http.StatusForbidden {
		t.Errorf("after the session: %d", w.Code)
	}
	if err := sess.stream.WriteSegment(t.Context(), io.Discard, 0); err == nil {
		t.Error("the converter still works after the session")
	}
}

func TestPlaybackMP4Segments(t *testing.T) {
	testFilmSession(t, "av1.mkv")
	r := playbackEngine()
	s := decode[PlaybackStream](t, serve(r, http.MethodPost, "/api/playback/SID/stream", `{"containers":["mp4"],"video":["av1"],"audio":["aac"],"channels":2,"hls_mp4":true}`))
	if s.Type != PlaybackStreamTypeHls || s.Video != PlaybackStreamVideoCopy || s.Audio != PlaybackStreamAudioConvert {
		t.Fatalf("%+v", s)
	}
	base := strings.TrimSuffix(strings.TrimPrefix(s.Url, "http://tv.example:65220"), "index.m3u8")
	for name, want := range map[string]int{"index.m3u8": 200, "init.mp4": 200, "0.m4s": 200, "4.m4s": 200, "0.ts": 403, "5.m4s": 403, "init.m4s": 403} {
		w := serve(r, http.MethodGet, base+name, "")
		if w.Code != want || (want == 200 && name != "index.m3u8" && (w.Header().Get("Content-Type") != "video/mp4" || w.Body.Len() < 500)) {
			t.Errorf("%s: %d, %s, %d bytes", name, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
	}
	if w := serve(r, http.MethodHead, base+"init.mp4", ""); w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Errorf("HEAD: %d, %d bytes", w.Code, w.Body.Len())
	}
}

// Without conversion a session has no media, so an app plays the file as it always did.
func TestConversionOff(t *testing.T) {
	sess := testFilmSession(t, "film.mkv")
	old := config.Get().FilmConversion
	t.Cleanup(func() { config.Get().FilmConversion = old })
	config.Get().FilmConversion = conversionOff
	if f := readFilm(nil, sess.file); f != nil {
		t.Errorf("the film was read: %+v", f.media)
	}
}

func TestPlaybackSubtitles(t *testing.T) {
	testFilmSession(t, "film.mkv")
	r := playbackEngine()
	lines := func(target string) []SubtitleLine {
		return decode[[]SubtitleLine](t, serve(r, http.MethodGet, "/api/playback/SID/subtitles/"+target, ""))
	}
	if l := lines("f9"); len(l) != 2 || l[0] != (SubtitleLine{StartS: 2, EndS: 4, Text: "Hello"}) {
		t.Errorf("separate file: %+v", l)
	}
	if l := lines("f9?from=10"); len(l) != 1 || l[0].Text != "Bye" {
		t.Errorf("from 10 s: %+v", l)
	}
	if l := lines("2"); len(l) != 0 {
		t.Errorf("before anything is converted: %+v", l)
	}
	s := decode[PlaybackStream](t, serve(r, http.MethodPost, "/api/playback/SID/stream", chromeCaps))
	serve(r, http.MethodGet, strings.TrimSuffix(strings.TrimPrefix(s.Url, "http://tv.example:65220"), "index.m3u8")+"0.ts", "")
	if l := lines("2"); len(l) == 0 || l[0].Text != "Hello\nworld" {
		t.Errorf("inside the film: %+v", l)
	}
	for _, target := range []string{"f10", "1", "0", "x"} {
		if w := serve(r, http.MethodGet, "/api/playback/SID/subtitles/"+target, ""); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", target, w.Code)
		}
	}
}

// brokenFile fails after a part of the film.
type brokenFile struct {
	http.File
	left int
}

func (f *brokenFile) Read(b []byte) (int, error) {
	if f.left -= len(b); f.left < 0 {
		return 0, os.ErrClosed
	}
	return f.File.Read(b)
}

type brokenFS struct {
	http.FileSystem
	left int
}

func (fs brokenFS) Open(name string) (http.File, error) {
	f, err := fs.FileSystem.Open(name)
	return &brokenFile{f, fs.left}, err
}

// A player that got a part of a segment has to know it: it would skip the rest of it otherwise.
func TestBrokenSegment(t *testing.T) {
	sess := testFilmSession(t, "film.ts")
	fs := streamFS(nil)
	srv := httptest.NewServer(playbackEngine())
	defer srv.Close()

	refused, broken := 0, 0
	for left := 100 << 10; left < 1000<<10; left += 100 << 10 {
		streamFS = func(*http.Request) http.FileSystem { return brokenFS{fs, left} }
		s := sess.film.newStream(transcode.Plan{AudioCodec: "aac", Channels: 1}, sess.film.media.DefaultAudio(), nil)
		sessions.Lock()
		sess.stream = s
		sessions.Unlock()
		for n := range s.Segments() {
			res, err := http.Get(fmt.Sprintf("%s/api/hls/%s/%d.ts", srv.URL, s.token, n))
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode == http.StatusBadGateway {
				refused++
				break
			}
			if err != nil {
				broken++
				break
			}
			if len(b) < 50<<10 {
				t.Errorf("file fails after %d bytes, segment %d: %d with %d bytes seems complete", left, n, res.StatusCode, len(b))
			}
		}
		s.Close()
	}
	if refused == 0 || broken == 0 {
		t.Errorf("%d segments refused, %d broken off", refused, broken)
	}
}
