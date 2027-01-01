package transcode

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The clips have a white picture and a beep at the start of each of their 26 seconds, and a keyframe there.

// counter tells how much was read of a file.
type counter struct {
	*os.File
	n *atomic.Int64
}

func (c counter) Read(b []byte) (int, error) {
	n, err := c.File.Read(b)
	c.n.Add(int64(n))
	return n, err
}

func opener(name string, n *atomic.Int64) func(context.Context) (Input, error) {
	return func(context.Context) (Input, error) {
		f, err := os.Open("testdata/" + name)
		return counter{f, n}, err
	}
}

func probeFile(t *testing.T, name string) *Media {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, err := Probe(t.Context(), f)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return m
}

func newTestStream(t *testing.T, name, sound string, caps Caps) (*Stream, *atomic.Int64) {
	t.Helper()
	m, n := probeFile(t, name), &atomic.Int64{}
	src := Source{Media: m, Film: opener(name, n), Audio: m.DefaultAudio()}
	if sound != "" {
		src.Audio = probeFile(t, sound).DefaultAudio()
		src.Sound = opener(sound, n)
	}
	p, err := Decide(m, caps, src.Audio, true)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStream(src, p)
	t.Cleanup(s.Close)
	return s, n
}

func segment(t *testing.T, s *Stream, n int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := s.WriteSegment(t.Context(), &b, n); err != nil {
		t.Fatalf("segment %d: %v", n, err)
	}
	return b.Bytes()
}

// times returns when the packets of the picture and of the sound begin, in seconds of the film, and whether the picture starts with a keyframe.
func times(t *testing.T, ts []byte) (video, audio []float64, key bool) {
	t.Helper()
	if len(ts) == 0 || len(ts)%188 != 0 {
		t.Fatalf("%d bytes are no MPEG-TS", len(ts))
	}
	for ; len(ts) > 0; ts = ts[188:] {
		p := ts[:188]
		if p[0] != 0x47 {
			t.Fatal("lost sync")
		}
		if p[1]&0x40 == 0 {
			continue
		}
		pay, random := p[4:], false
		if p[3]&0x20 != 0 {
			random = p[4] > 0 && p[5]&0x40 != 0
			pay = p[5+int(p[4]):]
		}
		if len(pay) < 14 || pay[0] != 0 || pay[1] != 0 || pay[2] != 1 {
			continue // PAT, PMT
		}
		pts := float64(int64(pay[9]>>1&7)<<30|int64(pay[10])<<22|int64(pay[11]>>1)<<15|int64(pay[12])<<7|int64(pay[13]>>1))/90000 - 10
		if pay[3]&0xf0 == 0xe0 {
			if len(video) == 0 {
				key = random
			}
			video = append(video, pts)
		} else {
			audio = append(audio, pts)
		}
	}
	return video, audio, key
}

var stereo = Caps{Video: []string{"h264"}, Audio: []string{"aac"}, Channels: 2}

func TestSegments(t *testing.T) {
	for _, tc := range []struct {
		film, sound string
		caps        Caps
		plan        Plan
		segments    int
	}{
		{"film.mkv", "", stereo, Plan{AudioCodec: "aac", Channels: 1}, 5},
		{"film.mp4", "", Caps{Video: []string{"h264"}, Audio: []string{"ac3", "aac"}}, Plan{}, 5},
		{"film.ts", "", stereo, Plan{AudioCodec: "aac", Channels: 1}, 3}, // no index: a coarser grid
		{"hi10.mkv", "", stereo, Plan{ConvertVideo: true, AudioCodec: "aac", Channels: 1}, 5},
		{"film.mkv", "sound.ac3", Caps{Video: []string{"h264"}, Audio: []string{"ac3"}}, Plan{}, 5},
		{"hi10.mkv", "sound.ac3", stereo, Plan{ConvertVideo: true, AudioCodec: "aac", Channels: 1}, 5},
		{"hdr.mkv", "", stereo, Plan{ConvertVideo: true}, 5},
		{"dv5.mkv", "", stereo, Plan{ConvertVideo: true}, 5},
	} {
		t.Run(tc.film+"+"+tc.sound, func(t *testing.T) {
			t.Parallel()
			s, _ := newTestStream(t, tc.film, tc.sound, tc.caps)
			if s.plan != tc.plan || s.Segments() != tc.segments {
				t.Fatalf("plan %+v, %d segments", s.plan, s.Segments())
			}
			whole := make([][]byte, s.Segments())
			for n := range whole {
				whole[n] = segment(t, s, n)
			}
			frames := 0
			last := [2]float64{-1, -1}
			for n := range whole {
				video, audio, key := times(t, whole[n])
				frames += len(video)
				if !key {
					t.Errorf("segment %d does not start with a keyframe", n)
				}
				if d := video[0] - s.cuts[n]; d < -0.002 || d > 0.13 && len(s.src.Media.keys) > 0 {
					t.Errorf("segment %d starts at %.3f, its cut is %.3f", n, video[0], s.cuts[n])
				}
				for i, list := range [][]float64{video, audio} {
					if slices.Min(list) <= last[i] || !slices.IsSorted(audio) {
						t.Errorf("segment %d: times go back", n)
					}
					last[i] = slices.Max(list)
				}
			}
			if frames != 650 {
				t.Errorf("%d pictures of 650", frames)
			}
			if math.Abs(last[1]-26) > 0.4 { // a packet holds several frames of sound
				t.Errorf("sound ends at %.2f", last[1])
			}
			// From the last to the first, so each one is made by a run of its own
			for n := len(whole) - 1; n >= 0; n-- {
				video, audio, _ := times(t, whole[n])
				v, a, key := times(t, segment(t, s, n))
				if !key || !slices.Equal(v, video) || a[0] != audio[0] {
					t.Errorf("segment %d differs when made alone: %d and %d pictures, sound from %.3f and %.3f", n, len(video), len(v), audio[0], a[0])
				}
			}
		})
	}
}

// boxes lists the boxes of an MP4, the ones inside of moof too.
func boxes(t *testing.T, b []byte) (names []string, content [][]byte) {
	t.Helper()
	for len(b) > 0 {
		size := 0
		if len(b) >= 8 {
			size = int(binary.BigEndian.Uint32(b))
		}
		if size < 8 || size > len(b) {
			t.Fatalf("%d bytes are no MP4 box", len(b))
		}
		name := string(b[4:8])
		names, content = append(names, name), append(content, b[8:size])
		if name == "moof" || name == "traf" {
			n, c := boxes(t, b[8:size])
			names, content = append(names, n...), append(content, c...)
		}
		b = b[size:]
	}
	return names, content
}

// starts returns when the first and the last fragment of each track of a segment begin, in units of the track.
func starts(t *testing.T, segment []byte) map[uint32][2]uint64 {
	out := map[uint32][2]uint64{}
	names, content := boxes(t, segment)
	id := uint32(0)
	for i, name := range names {
		switch name {
		case "tfhd":
			id = binary.BigEndian.Uint32(content[i][4:])
		case "tfdt":
			at := binary.BigEndian.Uint64(content[i][4:])
			if _, ok := out[id]; !ok {
				out[id] = [2]uint64{at, at}
			}
			out[id] = [2]uint64{out[id][0], at}
		}
	}
	return out
}

// AV1 is copied into MP4 segments. Their header is the same whichever segment the player begins with.
func TestFragments(t *testing.T) {
	caps := stereo
	caps.Video, caps.Fragments = []string{"av1"}, true
	for _, sound := range []string{"", "sound.ac3"} {
		s, _ := newTestStream(t, "av1.mkv", sound, caps)
		if s.plan != (Plan{Fragments: true, AudioCodec: "aac", Channels: 1}) || s.Segments() != 5 {
			t.Fatalf("plan %+v, %d segments", s.plan, s.Segments())
		}
		if list := string(s.Playlist()); !strings.Contains(list, "#EXT-X-VERSION:7\n") || !strings.Contains(list, "#EXT-X-MAP:URI=\"init.mp4\"\n") || !strings.Contains(list, "\n4.m4s\n") {
			t.Errorf("playlist:\n%s", list)
		}
		header, err := s.Header(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if names, content := boxes(t, header); !slices.Equal(names, []string{"ftyp", "moov"}) || !bytes.Contains(content[1], []byte("av1C")) || !bytes.Contains(content[1], []byte("mp4a")) {
			t.Errorf("header: %q", names)
		}
		first := s.run
		var whole []map[uint32][2]uint64
		last := [2]uint64{}
		for n := range s.cuts {
			at := starts(t, segment(t, s, n))
			whole = append(whole, at)
			if len(at) != 2 {
				t.Fatalf("segment %d has %d tracks", n, len(at))
			}
			if got := float64(at[1][0])/90000 - 10; math.Abs(got-s.cuts[n]) > 0.002 {
				t.Errorf("segment %d starts at %.3f, its cut is %.3f", n, got, s.cuts[n])
			}
			if at[1][0] <= last[0] && n > 0 || at[2][0] <= last[1] && n > 0 {
				t.Errorf("segment %d: times go back", n)
			}
			if at[1][0] == at[1][1] {
				t.Errorf("segment %d comes in one piece, so a player waits for all of it", n)
			}
			last = [2]uint64{at[1][1], at[2][1]}
		}
		if s.run != first {
			t.Error("the run that made the header did not go on with the segments")
		}
		for n := len(whole) - 1; n >= 0; n-- {
			if at := starts(t, segment(t, s, n)); at[1][0] != whole[n][1][0] || at[2][0] != whole[n][2][0] {
				t.Errorf("segment %d starts at %v when made alone, not %v", n, at, whole[n])
			}
		}
		if again, err := s.Header(t.Context()); err != nil || !bytes.Equal(again, header) {
			t.Errorf("the header again: %d bytes, %v", len(again), err)
		}
	}
}

// Players ask for the header and for a segment, not always the first one, at the same time.
func TestHeaderWithSegment(t *testing.T) {
	caps := stereo
	caps.Video, caps.Fragments = []string{"av1"}, true
	for i := range 40 {
		s, _ := newTestStream(t, "av1.mkv", "", caps)
		header := make(chan error, 1)
		go func() {
			time.Sleep(time.Duration(i%4) * time.Millisecond)
			b, err := s.Header(t.Context())
			if names, _ := boxes(t, b); err == nil && len(names) != 2 {
				err = fmt.Errorf("only %q", names)
			}
			header <- err
		}()
		time.Sleep(time.Duration(i/4%3) * time.Millisecond)
		if err := s.WriteSegment(t.Context(), io.Discard, i%2*3); err != nil {
			t.Errorf("%d: segment: %v", i, err)
		}
		if err := <-header; err != nil {
			t.Errorf("%d: header: %v", i, err)
		}
		s.Close()
	}
}

// The whole of a raw file would be read, so downloaded, with FFmpeg's way to seek
func TestSeekInRawSound(t *testing.T) {
	s, n := newTestStream(t, "film.mkv", "sound.ac3", Caps{Video: []string{"h264"}, Audio: []string{"ac3"}})
	size := func(name string) int64 { st, _ := os.Stat("testdata/" + name); return st.Size() }
	segment(t, s, 4)
	if all := size("film.mkv") + size("sound.ac3"); n.Load() > all*3/4 {
		t.Errorf("read %d of %d bytes for the last segment", n.Load(), all)
	}
}

func TestDecide(t *testing.T) {
	tv := Caps{Containers: []string{"mkv", "mp4", "ts", "avi"}, Video: []string{"h264", "hevc", "hevc_10", "av1"}, Audio: []string{"ac3", "aac", "eac3", "mp3"}, Channels: 6}
	chrome := Caps{Containers: []string{"mkv", "mp4"}, Video: []string{"h264", "hevc", "hevc_10", "av1", "vp9"}, Audio: []string{"aac", "mp3", "flac", "opus"}, Channels: 2}
	fragments := chrome
	fragments.Fragments, fragments.Audio = true, []string{"ac3", "aac"}
	file := Plan{File: true}
	for name, tc := range map[string]struct {
		container, video, audio string
		channels                int
		caps                    Caps
		chosen                  bool
		want                    Plan
		err                     error
	}{
		"plays":                         {"mkv", "hevc_10", "eac3", 6, tv, false, file, nil},
		"DTS on a TV":                   {"mkv", "hevc_10", "dts", 6, tv, false, Plan{AudioCodec: "ac3", Channels: 6}, nil},
		"AC3 in Chrome":                 {"mkv", "h264", "ac3", 6, chrome, false, Plan{AudioCodec: "aac", Channels: 2}, nil},
		"another container":             {"ts", "h264", "aac", 2, chrome, false, Plan{}, nil},
		"FLAC does not go into MPEG-TS": {"ts", "h264", "flac", 2, chrome, false, Plan{AudioCodec: "aac", Channels: 2}, nil},
		"mono stays mono":               {"mkv", "h264", "dts", 1, tv, false, Plan{AudioCodec: "ac3", Channels: 1}, nil},
		"10-bit H.264":                  {"mkv", "h264_10", "aac", 2, chrome, false, Plan{ConvertVideo: true}, nil},
		"VC-1 with TrueHD":              {"mkv", "vc1", "truehd", 8, tv, false, Plan{ConvertVideo: true, AudioCodec: "ac3", Channels: 6}, nil},
		"AV1 with sound it cannot play": {"mkv", "av1", "eac3", 6, chrome, false, Plan{ConvertVideo: true, AudioCodec: "aac", Channels: 2}, nil},
		"the same in MP4 segments":      {"mkv", "av1", "eac3", 6, fragments, false, Plan{Fragments: true, AudioCodec: "aac", Channels: 2}, nil},
		"AC3 does not go into them":     {"mkv", "vp9", "ac3", 6, fragments, true, Plan{Fragments: true, AudioCodec: "aac", Channels: 2}, nil},
		"AAC of the film does":          {"mkv", "vp9", "aac", 2, fragments, true, Plan{Fragments: true}, nil},
		"HEVC stays in MPEG-TS":         {"mkv", "hevc", "ac3", 6, fragments, true, Plan{}, nil},
		"Dolby Vision 5":                {"mp4", "dv5", "eac3", 6, tv, false, Plan{ConvertVideo: true}, nil},
		"RealVideo":                     {"rm", "rv40", "cook", 2, tv, false, Plan{ConvertVideo: true}, ErrCannotConvert},
		"no sound":                      {"mkv", "h264", "", 0, tv, false, file, nil},
		"a track was chosen":            {"mkv", "h264", "aac", 2, tv, true, Plan{}, nil},
		"first retry: no container":     {"mkv", "h264", "aac", 2, Caps{Video: tv.Video, Audio: tv.Audio, Channels: 6}, false, Plan{}, nil},
		"second retry: not even H.264":  {"mkv", "h264", "aac", 2, Caps{Audio: tv.Audio, Channels: 6}, false, Plan{ConvertVideo: true}, nil},
		"4:2:2 is not the usual H.264":  {"mkv", "h264_pro", "aac", 2, tv, false, Plan{ConvertVideo: true}, nil},
	} {
		m := &Media{Container: tc.container, Video: &Track{Codec: tc.video}}
		var audio *Track
		if tc.audio != "" {
			m.Audio = []Track{{Codec: tc.audio, Channels: tc.channels}}
			audio = &m.Audio[0]
		}
		if got, err := Decide(m, tc.caps, audio, tc.chosen); got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	separate := &Track{Codec: "aac", Channels: 2} // such a file can lack what the header needs
	if p, err := Decide(&Media{Container: "mkv", Video: &Track{Codec: "av1"}}, fragments, separate, true); p.AudioCodec != "aac" || err != nil {
		t.Errorf("separate AAC in MP4 segments: %+v, %v", p, err)
	}
	if p, err := Decide(&Media{Container: "mp3"}, tv, &Track{Codec: "mp3"}, false); !p.File || err != nil {
		t.Errorf("without a picture: %+v, %v", p, err)
	}
}

func TestProbe(t *testing.T) {
	m := probeFile(t, "film.mkv")
	if m.Container != "mkv" || math.Abs(m.Duration-26) > 0.2 || m.Video.Codec != "h264" || m.Video.Width != 160 || m.Video.HDR != "none" || len(m.keys) != 26 {
		t.Errorf("%+v, picture %+v, %d keyframes", m, m.Video, len(m.keys))
	}
	if a := m.DefaultAudio(); a == nil || a.Codec != "dts" || a.Language != "rus" || a.Title != "Dub" || a.Channels != 1 || len(m.Subtitles) != 1 {
		t.Errorf("audio %+v, subtitles %+v", a, m.Subtitles)
	}
	if v := probeFile(t, "hi10.mkv").Video; v.Codec != "h264_10" {
		t.Errorf("10-bit is %s", v.Codec)
	}
	film, err := os.ReadFile("testdata/film.mkv")
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"empty": nil, "text": []byte(strings.Repeat("no film\n", 999))} {
		if m, err := Probe(t.Context(), bytes.NewReader(b)); err == nil {
			t.Errorf("%s: %+v", name, m)
		}
	}
	for i := 100; i < len(film); i += 997 { // must not crash
		film[i] ^= 0x55
	}
	Probe(t.Context(), bytes.NewReader(film))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Probe(ctx, bytes.NewReader(film)); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: %v", err)
	}
}

// FFmpeg opens a film that it could read only the start of, without the streams that come later. The next request must open
// it again.
func TestUnreadable(t *testing.T) {
	film, err := os.ReadFile("testdata/film.ts")
	if err != nil {
		t.Fatal(err)
	}
	for end := 0; end < len(film); end += 44000 {
		failed := false
		r := readSeeker{bytes.NewReader(film), func(at int64) error {
			if at > int64(end) {
				failed = true
				return io.ErrUnexpectedEOF
			}
			return nil
		}}
		if f, err := open(r, func() bool { return false }); err == nil {
			if f.close(); failed {
				t.Errorf("opened with %d bytes", end)
			}
		}

		s, n := newTestStream(t, "film.ts", "", stereo)
		s.src.Film = func(context.Context) (Input, error) { return r, nil }
		r.Seek(0, io.SeekStart)
		first := s.WriteSegment(t.Context(), io.Discard, 0)
		s.src.Film = opener("film.ts", n)
		if err := s.WriteSegment(t.Context(), io.Discard, 0); err != nil {
			t.Errorf("%d bytes, then all: %v, then %v", end, first, err)
		}
		s.Close()
	}
}

// readSeeker asks may before each read that begins at an offset.
type readSeeker struct {
	*bytes.Reader
	may func(at int64) error
}

func (r readSeeker) Close() error { return nil }

func (r readSeeker) Read(b []byte) (int, error) {
	at, _ := r.Seek(0, io.SeekCurrent)
	if err := r.may(at); err != nil {
		return 0, err
	}
	return r.Reader.Read(b)
}

// A stream that the file does not have any more must not crash Elementum.
func TestChangedFile(t *testing.T) {
	s, n := newTestStream(t, "film.mkv", "", stereo)
	s.src.Film = opener("sound.ac3", n)
	if err := s.WriteSegment(t.Context(), io.Discard, 0); err == nil {
		t.Error("made a segment")
	}
}

// A file can tell any duration, and each segment takes memory.
func TestDuration(t *testing.T) {
	film, err := os.ReadFile("testdata/film.mkv")
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(film, []byte{0x44, 0x89, 0x88}) + 3
	binary.BigEndian.PutUint64(film[at:], math.Float64bits(1e12)) // milliseconds
	m, err := Probe(t.Context(), bytes.NewReader(film))
	if err != nil || m.Duration != maxDuration {
		t.Errorf("%+v, %v", m, err)
	}
}

// The converter goes on by itself into the next segment only, and a request decides what it does.
func TestRequests(t *testing.T) {
	defer func(n int) { maxAhead = n }(maxAhead)
	maxAhead = 20 << 10
	s, read := newTestStream(t, "film.mkv", "", stereo)
	segment(t, s, 0)
	first := s.run
	n := int64(0)
	for end := time.Now().Add(30 * time.Second); n == 0 || read.Load() != n; time.Sleep(200 * time.Millisecond) {
		if n = read.Load(); time.Now().After(end) {
			break
		}
	}
	if film, err := os.Stat("testdata/film.mkv"); err != nil || n == 0 || n >= film.Size() {
		t.Errorf("read %d bytes while nobody asks: %v", n, err)
	}
	segment(t, s, 1)
	if s.run != first {
		t.Error("the next segment started a new run")
	}
	segment(t, s, 1)
	if s.run == first {
		t.Error("a segment that was sent cannot be sent again from the same run")
	}

	// A client that leaves in the middle
	ctx, cancel := context.WithCancel(t.Context())
	if err := s.WriteSegment(ctx, writer(func(b []byte) (int, error) { cancel(); return len(b), nil }), 2); !errors.Is(err, context.Canceled) {
		t.Errorf("client left: %v", err)
	}
	segment(t, s, 2)

	// The next one is asked for before this one is done
	run, started, done := s.run, make(chan struct{}), make(chan error)
	go func() {
		<-started
		done <- s.WriteSegment(t.Context(), io.Discard, 4)
	}()
	once := false
	if err := s.WriteSegment(t.Context(), writer(func(b []byte) (int, error) {
		if !once {
			once = true
			close(started)
			time.Sleep(50 * time.Millisecond)
		}
		return len(b), nil
	}), 3); err != nil {
		t.Errorf("segment 3 was given up for 4: %v", err)
	}
	if err := <-done; err != nil || s.run != run {
		t.Errorf("segment 4: %v, the same run: %v", err, s.run == run)
	}

	// Another place ends a request that waits
	go func() {
		done <- s.WriteSegment(t.Context(), writer(func(b []byte) (int, error) { time.Sleep(20 * time.Millisecond); return len(b), nil }), 0)
	}()
	time.Sleep(30 * time.Millisecond)
	segment(t, s, 3)
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Errorf("the old request: %v", err)
	}

	s.Close()
	if err := s.WriteSegment(t.Context(), io.Discard, 0); !errors.Is(err, ErrClosed) {
		t.Errorf("after the end: %v", err)
	}
}

type writer func([]byte) (int, error)

func (w writer) Write(b []byte) (int, error) { return w(b) }

func TestSubtitles(t *testing.T) {
	want := []Line{{2, 4, "Hello\nworld"}, {20.5, 22, "Привет"}}
	s, _ := newTestStream(t, "film.mkv", "", stereo)
	for _, n := range []int{0, 1, 2, 3, 4, 0} { // the last one reads the first line again
		segment(t, s, n)
	}
	stream := s.src.Media.Subtitles[0].Index
	if got := s.Lines().From(stream, 0, 99); !slices.Equal(got, want) {
		t.Errorf("inside the film: %+v", got)
	}
	if got := s.Lines().From(stream, 4, 99); len(got) != 1 {
		t.Errorf("after 4 s: %+v", got)
	}

	srt := "1\n00:00:02,000 --> 00:00:04,000\n<i>Hello</i>\nworld\n\n2\n00:00:20,500 --> 00:00:22,000\n"
	ass := "[Script Info]\nScriptType: v4.00+\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n" +
		"Dialogue: 0,0:00:02.00,0:00:04.00,D,,0,0,0,,{\\i1}Hello{\\i0}\\Nworld\nDialogue: 0,0:00:03.00,0:00:04.00,D,,0,0,0,,{\\p1}m 0 0 l 9 9\nDialogue: 0,0:00:20.50,0:00:22.00,D,,0,0,0,,Привет\n"
	for name, file := range map[string]string{
		"srt": srt + "Привет\n", "cp1251": srt + "\xcf\xf0\xe8\xe2\xe5\xf2, " + "\xf2\xf3\xf2 \xec\xed\xee\xe3\xee \xf0\xf3\xf1\xf1\xea\xee\xe3\xee \xf2\xe5\xea\xf1\xf2\xe0 \xe2 \xf1\xf2\xe0\xf0\xee\xec \xf4\xe0\xe9\xeb\xe5\n", "ass": ass,
		"vtt": "WEBVTT\n\n00:02.000 --> 00:04.000\n<i>Hello</i>\nworld\n\n00:20.500 --> 00:22.000\nПривет\n",
	} {
		l, err := ReadLines([]byte(file))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got := l.From(0, 0, 99)
		if len(got) == 2 {
			got[1].Text, _, _ = strings.Cut(got[1].Text, ",")
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if _, err := ReadLines([]byte("nothing")); err == nil {
		t.Error("no subtitles, but no error")
	}
}

func TestNextLevel(t *testing.T) {
	for _, tc := range []struct {
		level, want int
		worked      float64
	}{{0, 0, 2}, {0, 1, 6}, {1, 2, 20}, {2, 2, 60}} {
		if got := nextLevel(tc.level, 6, tc.worked); got != tc.want {
			t.Errorf("level %d after %.0f s: %d", tc.level, tc.worked, got)
		}
	}
}

func TestPlaylist(t *testing.T) {
	s, _ := newTestStream(t, "film.mkv", "", stereo)
	p := string(s.Playlist())
	if !strings.HasPrefix(p, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n") || strings.Count(p, "#EXTINF:6.000000,\n") != 4 || !strings.HasSuffix(p, "4.ts\n#EXT-X-ENDLIST\n") {
		t.Error(p)
	}
}
