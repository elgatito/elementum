package jsonapi

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/transcode"
)

const (
	probeTimeout = 10 * time.Second // the film's start and end are there already
	trackTimeout = time.Minute      // a separate file is downloaded first
	maxSubtitles = 20 << 20
	maxLines     = 200

	// Values of the setting film_conversion, the first one is used when the add-on does not have it yet
	conversionWithCard = 0
	conversionOff      = 2
)

var (
	segmentName = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(ts|m4s)$`)

	trackNotFound = failed(http.StatusNotFound, ErrorCodeNotFound, "track not found")
	trackFailed   = failed(http.StatusBadGateway, ErrorCodePlaybackFailed, "the track could not be read")

	// selectTrack is replaced in tests, which have no torrent.
	selectTrack = (*bittorrent.Torrent).SelectTrack
)

// film is what the file of a session has, and the files of the torrent that belong to it.
type film struct {
	t                *bittorrent.Torrent
	file             *bittorrent.File
	media            *transcode.Media
	audio, subtitles []bittorrent.Track

	mu    sync.Mutex
	sound map[int]*transcode.Track // of the audio files that were read, by the number of the file
	lines map[int]*transcode.Lines // the same for subtitles
}

// stream is how a film is converted for the device of a session. Its link works as long as it is the session's.
type stream struct {
	*transcode.Stream
	token string
}

// opener opens files that are read together: Elementum downloads ahead for all files of one file system.
func opener(ctx context.Context) func(f *bittorrent.File) (http.File, error) {
	fs := streamFS((&http.Request{Method: http.MethodGet}).WithContext(ctx))
	return func(f *bittorrent.File) (http.File, error) { return fs.Open("/" + filepath.ToSlash(f.Path)) }
}

func probe(ctx context.Context, f *bittorrent.File) (*transcode.Media, error) {
	in, err := opener(ctx)(f)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	return transcode.Probe(ctx, in)
}

// readFilm returns nil when conversion is off, and for a file that cannot be read or has no picture: a player can still try it.
func readFilm(t *bittorrent.Torrent, file *bittorrent.File) *film {
	if config.Get().FilmConversion == conversionOff {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	m, err := probe(ctx, file)
	if err != nil || m.Video == nil {
		log.Warningf("Could not read what is in %s: %v", file.Path, err)
		return nil
	}
	return &film{t: t, file: file, media: m, audio: t.AudioTracks(file, m.Duration), subtitles: t.SubtitleTracks(file)}
}

func (f *film) view() *PlaybackMedia {
	video := f.media.Video
	m := &PlaybackMedia{
		DurationS: f.media.Duration, Container: f.media.Container, Audio: []PlaybackTrack{}, Subtitles: []PlaybackTrack{},
		Video: PlaybackVideo{Codec: video.Codec, Width: video.Width, Height: video.Height, Hdr: PlaybackVideoHdr(video.HDR)},
	}
	optional := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	inside := func(t *transcode.Track) PlaybackTrack {
		v := PlaybackTrack{Id: strconv.Itoa(t.Index), Label: t.Title, Language: optional(t.Language), Codec: optional(t.Codec), Default: t.Default}
		if t.Channels > 0 {
			v.Channels = &t.Channels
		}
		return v
	}
	external := func(t bittorrent.Track) PlaybackTrack {
		return PlaybackTrack{Id: "f" + strconv.Itoa(t.Index), Label: t.Label, External: true}
	}
	for i := range f.media.Audio {
		v := inside(&f.media.Audio[i])
		v.Default = &f.media.Audio[i] == f.media.DefaultAudio()
		m.Audio = append(m.Audio, v)
	}
	for i := range f.media.Subtitles {
		m.Subtitles = append(m.Subtitles, inside(&f.media.Subtitles[i]))
	}
	for _, t := range f.audio {
		m.Audio = append(m.Audio, external(t))
	}
	for _, t := range f.subtitles {
		m.Subtitles = append(m.Subtitles, external(t))
	}
	return m
}

// track finds a track by its id in the API, among those inside the film or the separate files. Both are nil when there is none.
func track(id string, inside []transcode.Track, external []bittorrent.Track) (*transcode.Track, *bittorrent.File) {
	for i := range inside {
		if id == strconv.Itoa(inside[i].Index) {
			return &inside[i], nil
		}
	}
	for _, t := range external {
		if id == "f"+strconv.Itoa(t.Index) {
			return nil, t.File
		}
	}
	return nil, nil
}

// readSound tells what is in a separate audio file.
func (f *film) readSound(ctx context.Context, file *bittorrent.File) (*transcode.Track, error) {
	f.mu.Lock()
	known := f.sound[file.Index]
	f.mu.Unlock()
	if known != nil {
		return known, nil
	}
	if err := selectTrack(f.t, ctx, file); err != nil {
		return nil, err
	}
	m, err := probe(ctx, file)
	if err != nil {
		return nil, err
	}
	sound := m.DefaultAudio()
	if sound == nil {
		return nil, errors.New("there is no sound in it")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sound == nil {
		f.sound = map[int]*transcode.Track{}
	}
	f.sound[file.Index] = sound
	return sound, nil
}

// readSubtitles reads a separate file of subtitles.
func (f *film) readSubtitles(ctx context.Context, file *bittorrent.File) (*transcode.Lines, error) {
	f.mu.Lock()
	known := f.lines[file.Index]
	f.mu.Unlock()
	if known != nil {
		return known, nil
	}
	if file.Size > maxSubtitles {
		return nil, fmt.Errorf("%d bytes are too many for subtitles", file.Size)
	}
	if err := selectTrack(f.t, ctx, file); err != nil {
		return nil, err
	}
	in, err := opener(ctx)(file)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	b, err := io.ReadAll(io.LimitReader(in, maxSubtitles))
	if err != nil {
		return nil, err
	}
	lines, err := transcode.ReadLines(b)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lines == nil {
		f.lines = map[int]*transcode.Lines{}
	}
	f.lines[file.Index] = lines
	return lines, nil
}

// newStream prepares to convert the film. sound is the separate file that audio is in, nil when it is in the film.
func (f *film) newStream(plan transcode.Plan, audio *transcode.Track, sound *bittorrent.File) *stream {
	var open func(*bittorrent.File) (http.File, error)
	from := func(file *bittorrent.File) func(context.Context) (transcode.Input, error) {
		return func(ctx context.Context) (transcode.Input, error) {
			if open == nil {
				open = opener(ctx) // ctx is the same for all files of a stream
			}
			return open(file)
		}
	}
	src := transcode.Source{Media: f.media, Film: from(f.file), Audio: audio, NoCard: config.Get().FilmConversion != conversionWithCard}
	if sound != nil {
		src.Sound = from(sound)
	}
	return &stream{transcode.NewStream(src, plan), rand.Text()}
}

// filmSession returns a session whose file was read, and keeps it alive.
func filmSession(id string) *session {
	sessions.Lock()
	defer sessions.Unlock()
	sess := sessions.byID[id]
	if sess == nil || sess.state != PlaybackStateReady || sess.film == nil {
		return nil
	}
	sess.seen = time.Now()
	return sess
}

// CreatePlaybackStream decides how the device of the client gets the film.
func (Server) CreatePlaybackStream(c *gin.Context, id SessionIdParam) {
	b := body[PlaybackDevice](c)
	if b == nil {
		return
	}
	if b.Channels < 1 {
		fail(c, bad("channels must be 1 or more"))
		return
	}
	sess := filmSession(id)
	if sess == nil {
		fail(c, sessionNotFound)
		return
	}
	f := sess.film
	audio, sound := f.media.DefaultAudio(), (*bittorrent.File)(nil)
	if b.AudioTrack != nil {
		if audio, sound = track(*b.AudioTrack, f.media.Audio, f.audio); audio == nil && sound == nil {
			fail(c, trackNotFound)
			return
		}
	}
	if sound != nil {
		ctx, cancel := context.WithTimeout(c.Request.Context(), trackTimeout)
		defer cancel()
		go keepAlive(ctx, sess)
		var err error
		if audio, err = f.readSound(ctx, sound); err != nil {
			log.Warningf("Could not read %s: %s", sound.Path, err)
			fail(c, trackFailed)
			return
		}
	}

	caps := transcode.Caps{Containers: b.Containers, Video: b.Video, Audio: b.Audio, Channels: b.Channels, Fragments: derefOr(b.HlsMp4)}
	plan, err := transcode.Decide(f.media, caps, audio, b.AudioTrack != nil)
	if err != nil {
		fail(c, failed(http.StatusConflict, ErrorCodeCannotConvert, fmt.Sprintf("%s: %s", err, f.media.Video.Codec)))
		return
	}
	log.Infof("Session %s: %s with %s, the device gets %+v", sess.id, f.media.Container, f.media.Video.Codec, plan)

	v := PlaybackStream{Type: PlaybackStreamTypeFile, Video: PlaybackStreamVideoCopy, Audio: PlaybackStreamAudioCopy}
	var s *stream
	if !plan.File {
		s = f.newStream(plan, audio, sound)
		v.Type, v.Url = PlaybackStreamTypeHls, fmt.Sprintf("http://%s/api/hls/%s/index.m3u8", c.Request.Host, s.token)
		if plan.ConvertVideo {
			v.Video = PlaybackStreamVideoConvert
		}
		if plan.AudioCodec != "" {
			v.Audio = PlaybackStreamAudioConvert
		}
	} else {
		v.Url = streamURL(c.Request.Host, sess.id, sess.file.Index, time.Now().Add(linkTTL).Unix())
	}

	sessions.Lock()
	ready := sess.state == PlaybackStateReady // it may have been stopped meanwhile
	if ready {
		if sess.stream != nil {
			go sess.stream.Close()
		}
		sess.stream = s
	}
	sessions.Unlock()
	if !ready {
		fail(c, sessionNotFound)
		return
	}
	c.JSON(http.StatusOK, v)
}

// GetHls serves the playlist, the header and the segments of a session's stream to its link (GET and HEAD). Every rejection is the same 403.
func (Server) GetHls(c *gin.Context, token string, file string) {
	var sess *session
	var s *stream
	sessions.Lock()
	for _, known := range sessions.byID {
		if known.state == PlaybackStateReady && known.stream != nil && known.stream.token == token {
			sess, s = known, known.stream
			sess.seen = time.Now()
		}
	}
	sessions.Unlock()

	n, mp4 := -1, s != nil && s.Fragments()
	if m := segmentName.FindStringSubmatch(file); m != nil && mp4 == (m[2] == "m4s") {
		n, _ = strconv.Atoi(m[1])
	}
	header := mp4 && file == "init.mp4"
	if s == nil || (file != "index.m3u8" && !header && (n < 0 || n >= s.Segments())) {
		fail(c, forbidden)
		return
	}
	c.Header("Cache-Control", "no-store")
	if n < 0 && !header {
		c.Data(http.StatusOK, "application/vnd.apple.mpegurl", s.Playlist())
		return
	}
	c.Header("Content-Type", "video/mp2t")
	if mp4 {
		c.Header("Content-Type", "video/mp4")
	}
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}

	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	go keepAlive(ctx, sess)
	var err error
	if header {
		var b []byte
		if b, err = s.Header(ctx); err == nil {
			c.Data(http.StatusOK, "video/mp4", b)
		}
	} else {
		err = s.WriteSegment(ctx, c.Writer, n)
	}
	switch {
	case err == nil:
	case c.Writer.Written():
		breakOff(c.Writer)
	case errors.Is(err, transcode.ErrClosed):
		fail(c, forbidden)
	default:
		fail(c, failed(http.StatusBadGateway, ErrorCodePlaybackFailed, "the segment could not be made"))
	}
}

// breakOff ends the connection in the middle of a response. A normal return would tell the player that this was all of it.
func breakOff(w gin.ResponseWriter) {
	// gin itself refuses to hijack after the first byte
	u, ok := w.(interface{ Unwrap() http.ResponseWriter })
	if !ok {
		return
	}
	if conn, _, err := http.NewResponseController(u.Unwrap()).Hijack(); err == nil {
		conn.Close()
	}
}

// GetPlaybackSubtitles answers with the next lines of a track.
func (Server) GetPlaybackSubtitles(c *gin.Context, id SessionIdParam, trackID string, p GetPlaybackSubtitlesParams) {
	sess := filmSession(id)
	if sess == nil {
		fail(c, sessionNotFound)
		return
	}
	inside, file := track(trackID, sess.film.media.Subtitles, sess.film.subtitles)
	var lines *transcode.Lines
	index := 0
	switch {
	case inside != nil:
		index = inside.Index
		sessions.Lock()
		if sess.stream != nil {
			lines = sess.stream.Lines()
		}
		sessions.Unlock()
	case file != nil:
		ctx, cancel := context.WithTimeout(c.Request.Context(), trackTimeout)
		defer cancel()
		go keepAlive(ctx, sess)
		var err error
		if lines, err = sess.film.readSubtitles(ctx, file); err != nil {
			log.Warningf("Could not read %s: %s", file.Path, err)
			fail(c, trackFailed)
			return
		}
	default:
		fail(c, trackNotFound)
		return
	}
	out := []SubtitleLine{}
	if lines != nil {
		for _, l := range lines.From(index, derefOr(p.From), maxLines) {
			out = append(out, SubtitleLine{StartS: l.Start, EndS: l.End, Text: l.Text})
		}
	}
	c.JSON(http.StatusOK, out)
}
