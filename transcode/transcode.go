// Package transcode converts films for players that cannot play them, with FFmpeg linked into the program: Probe tells what is in
// a file, Decide what a player needs, and Stream makes the segments of an HLS playlist when they are asked for.
//
// It knows nothing of torrents: files come as io.ReadSeeker.
package transcode

/*
#cgo pkg-config: --static libavfilter libavformat libavcodec libswresample libswscale libavutil
#include "ffmpeg.h"
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"errors"
	"io"
	"runtime/cgo"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/op/go-logging"
)

var log = logging.MustGetLogger("transcode")

func init() { C.tc_init() }

// card is the graphics card, opened with the first film that needs it and kept. nil when there is none.
var card = sync.OnceValue(func() *C.tc_card {
	c := C.tc_open_card()
	if c == nil {
		log.Info("No graphics card for converting films, the processor does all of it")
	} else {
		log.Infof("Films are converted with the help of the graphics card (%s)", C.GoString(c.name))
	}
	return c
})

// Media is what a file has. Streams that no player can use, like covers and picture subtitles, are left out.
type Media struct {
	Container string // mkv, mp4, ts, avi, or FFmpeg's name
	Duration  float64
	Video     *Track // nil when there is none
	Audio     []Track
	Subtitles []Track

	keys []float64 // times of the keyframes, when the container has an index
}

// Track is one stream of a file. Codec is FFmpeg's name, with an ending for kinds that only some players know: h264_10, hevc_10,
// and dv5 for Dolby Vision in its own colours.
type Track struct {
	Index                   int
	Codec, Language, Title  string
	Channels, Width, Height int
	HDR                     string // none, hdr10, hlg or dolby_vision
	Default                 bool
}

// DefaultAudio is the track a player starts with, nil when there is none.
func (m *Media) DefaultAudio() *Track {
	for i := range m.Audio {
		if m.Audio[i].Default {
			return &m.Audio[i]
		}
	}
	if len(m.Audio) > 0 {
		return &m.Audio[0]
	}
	return nil
}

var containers = map[string]string{"matroska,webm": "mkv", "mov,mp4,m4a,3gp,3g2,mj2": "mp4", "mpegts": "ts", "mpeg": "mpg", "asf": "wmv"}

// source is an opened file. The callbacks of FFmpeg run in the goroutine that called it, so only one uses it at a time.
type source struct {
	r      io.ReadSeeker
	size   int64
	stop   func() bool // tells to end reading
	waited time.Duration
	h      cgo.Handle
	in     *C.AVFormatContext
}

func open(r io.ReadSeeker, stop func() bool) (*source, error) {
	size, err := r.Seek(0, io.SeekEnd) // once, a seek is not free in a torrent
	if err != nil {
		return nil, err
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	s := &source{r: r, size: size, stop: stop}
	s.h = cgo.NewHandle(s)
	if ret := C.tc_open(&s.in, C.uintptr_t(s.h)); ret < 0 {
		s.h.Delete()
		return nil, avError(ret)
	}
	return s, nil
}

func (s *source) close() {
	C.tc_close(&s.in)
	s.h.Delete()
}

func avError(ret C.int) error {
	if ret == C.AVERROR_EXIT {
		return context.Canceled
	}
	var b [C.AV_ERROR_MAX_STRING_SIZE]C.char
	C.av_strerror(ret, &b[0], C.AV_ERROR_MAX_STRING_SIZE)
	return errors.New(C.GoString(&b[0]))
}

// maxDuration in seconds is for what a damaged or evil file tells: each segment of it takes memory.
const maxDuration = 48 * 3600

// Probe reads what is in a file, mostly from its start and its end. The reader has to end with ctx.
func Probe(ctx context.Context, r io.ReadSeeker) (*Media, error) {
	s, err := open(r, func() bool { return ctx.Err() != nil })
	if err != nil {
		return nil, err
	}
	defer s.close()
	return s.probe()
}

func (s *source) probe() (*Media, error) {
	var c C.tc_media
	ret := C.tc_probe(s.in, &c)
	defer C.free(unsafe.Pointer(c.keys))
	if ret < 0 {
		return nil, avError(ret)
	}
	m := &Media{Container: C.GoString(&c.format[0]), Duration: min(float64(c.duration), maxDuration)}
	if name := containers[m.Container]; name != "" {
		m.Container = name
	}
	for _, st := range c.streams[:c.nb_streams] {
		t := Track{
			Index: int(st.index), Codec: C.GoString(&st.codec[0]), Language: text(&st.language[0]), Title: text(&st.title[0]),
			Channels: int(st.channels), Width: int(st.width), Height: int(st.height), HDR: C.GoString(&st.hdr[0]), Default: st.is_default != 0,
		}
		switch st.kind {
		case 'v':
			m.Video = &t
		case 'a':
			m.Audio = append(m.Audio, t)
		case 's':
			m.Subtitles = append(m.Subtitles, t)
		}
	}
	for _, t := range unsafe.Slice(c.keys, c.nb_keys) {
		m.keys = append(m.keys, float64(t))
	}
	return m, nil
}

// text is a string from a file, which can be in any encoding or cut in the middle of a letter.
func text(s *C.char) string { return strings.ToValidUTF8(C.GoString(s), "") }

//export goRead
func goRead(src C.uintptr_t, buf *C.uint8_t, n C.int) C.int {
	s := cgo.Handle(src).Value().(*source)
	defer func(t time.Time) { s.waited += time.Since(t) }(time.Now())
	if s.stop() {
		return C.AVERROR_EXIT
	}
	m, err := s.r.Read(unsafe.Slice((*byte)(buf), int(n)))
	switch {
	case m > 0:
		return C.int(m)
	case err == io.EOF:
		return C.AVERROR_EOF
	case s.stop():
		return C.AVERROR_EXIT
	}
	return -C.EIO
}

//export goSeek
func goSeek(src C.uintptr_t, off C.int64_t, whence C.int) C.int64_t {
	s := cgo.Handle(src).Value().(*source)
	if whence&C.AVSEEK_SIZE != 0 {
		return C.int64_t(s.size)
	}
	pos, err := s.r.Seek(int64(off), int(whence&3))
	if err != nil {
		return -1
	}
	return C.int64_t(pos)
}

//export goLog
func goLog(line *C.char) { log.Errorf("FFmpeg: %s", strings.TrimSpace(C.GoString(line))) }
