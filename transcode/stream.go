package transcode

/*
#include "ffmpeg.h"
#include <stdlib.h>
*/
import "C"

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"runtime/cgo"
	"sync"
	"time"
	"unsafe"
)

const (
	segmentLength = 6.0  // seconds, at least
	gridLength    = 12.0 // without an index; keyframes are up to 10 s apart, and each segment needs one
	levels        = C.TC_LEVELS
)

// maxAhead is how much of the next segments waits in memory, a 4K film has 60 MB in one.
var maxAhead = 8 << 20

// Input is a file that the converter reads. It is closed with the stream.
type Input interface {
	io.ReadSeeker
	io.Closer
}

// Source gives the files of a stream when they are needed. ctx ends when the converter has to stop reading, and is another one for
// each run: a file must ask it anew each time it waits.
type Source struct {
	Media *Media
	Film  func(ctx context.Context) (Input, error)
	Audio *Track                                   // of the film, or of Sound; nil for none
	Sound func(ctx context.Context) (Input, error) // a separate file with the sound, else nil

	NoCard bool // the graphics card is not used
}

// Stream is one film in segments. It has one converter, which runs on into the next segment and waits there.
type Stream struct {
	src  Source
	plan Plan
	cuts []float64 // where the segments begin

	mu     sync.Mutex
	run    *run
	level  int // of the picture's size, see TC_LEVELS: lower when the computer is too slow
	closed bool
	header []byte // of an MP4, see Header
	timed  bool   // the log tells how fast it is

	// Used by one run at a time
	film, sound *source
	files       []Input
	ctx         currentContext

	lines Lines
}

// NewStream prepares a stream; the converter starts with the first segment that is asked for.
func NewStream(src Source, plan Plan) *Stream {
	return &Stream{src: src, plan: plan, cuts: cutsOf(src.Media, plan.ConvertVideo)}
}

// cutsOf returns the times where segments begin: keyframes when the picture is copied, else a grid.
func cutsOf(m *Media, convert bool) []float64 {
	cuts := []float64{0}
	if len(m.keys) > 0 && !convert {
		for _, key := range m.keys {
			if key-cuts[len(cuts)-1] >= segmentLength && key < m.Duration-0.5 {
				cuts = append(cuts, key)
			}
		}
		return cuts
	}
	length := segmentLength
	if !convert {
		length = gridLength
	}
	for t := length; t < m.Duration-1; t += length {
		cuts = append(cuts, t)
	}
	return cuts
}

// Playlist is the whole film from the start on, so the player can seek anywhere.
func (s *Stream) Playlist() []byte {
	var b bytes.Buffer
	longest := 0.0
	version, header, ext := 3, "", "ts"
	if s.plan.Fragments {
		version, header, ext = 7, "#EXT-X-MAP:URI=\"init.mp4\"\n", "m4s"
	}
	end := func(n int) float64 {
		if n+1 < len(s.cuts) {
			return s.cuts[n+1]
		}
		return max(s.src.Media.Duration, s.cuts[n]+0.1)
	}
	for n := range s.cuts {
		longest = max(longest, end(n)-s.cuts[n])
	}
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:%d\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n%s", version, int(longest+0.999), header)
	for n := range s.cuts {
		fmt.Fprintf(&b, "#EXTINF:%.6f,\n%d.%s\n", end(n)-s.cuts[n], n, ext)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.Bytes()
}

// Segments returns how many there are.
func (s *Stream) Segments() int { return len(s.cuts) }

// Fragments tells that the segments are MP4, with a Header, and not MPEG-TS.
func (s *Stream) Fragments() bool { return s.plan.Fragments }

// Header is what a player needs before any MP4 segment. Players ask for it and for a segment at the same time, so it comes
// from the converter of whoever is first, and never stops one.
func (s *Stream) Header(ctx context.Context) ([]byte, error) {
	for {
		s.mu.Lock()
		r, header := s.run, s.header
		s.mu.Unlock()
		if header != nil {
			return header, nil
		}
		if r == nil || r.ctx.Err() != nil {
			var err error
			if r, err = s.runFor(ctx, 0); err != nil {
				return nil, err
			}
			r.mu.Lock()
			r.busy = false
			r.mu.Unlock()
			r.changed.Broadcast()
		}
		stop := context.AfterFunc(ctx, r.wake)
		r.mu.Lock()
		for r.header == nil && ctx.Err() == nil && r.ctx.Err() == nil && !r.ended {
			r.changed.Wait()
		}
		header, err, ended := r.header, r.err, r.ended
		r.mu.Unlock()
		stop()
		switch {
		case header != nil:
			s.mu.Lock()
			s.header = header
			s.mu.Unlock()
			return header, nil
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case r.ctx.Err() != nil: // a request for another segment took over
		case err != nil:
			return nil, err
		case ended:
			return nil, ErrClosed
		}
	}
}

// Lines are the subtitles inside the film, as far as it was converted.
func (s *Stream) Lines() *Lines { return &s.lines }

// currentContext is a context whose end is the one of the current run.
type currentContext struct {
	mu  sync.Mutex
	ctx context.Context
}

func (c *currentContext) set(ctx context.Context) { c.mu.Lock(); c.ctx = ctx; c.mu.Unlock() }
func (c *currentContext) get() context.Context    { c.mu.Lock(); defer c.mu.Unlock(); return c.ctx }

func (c *currentContext) Deadline() (time.Time, bool) { return c.get().Deadline() }
func (c *currentContext) Done() <-chan struct{}       { return c.get().Done() }
func (c *currentContext) Err() error                  { return c.get().Err() }
func (c *currentContext) Value(key any) any           { return c.get().Value(key) }

// run is one go of the converter, from a segment on until it is stopped or the film ends.
type run struct {
	s      *Stream
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu      sync.Mutex
	changed *sync.Cond
	chunks  []chunk
	size    int
	writing int    // the segment that is made
	reading int    // the segment that a request reads or will read next
	busy    bool   // a request reads it
	ended   bool   // nothing follows
	header  []byte // of MP4, once it is complete
	sent    bool   // there was something of a segment
	err     error  // why it ended, nil at the end of the film

	// Only the converter's goroutine uses these
	head   []byte        // becomes the header
	began  time.Time     // of the segment
	waited time.Duration // since then, for a player that has enough
}

type chunk struct {
	segment int
	data    []byte
}

// ErrClosed means that the stream or its converter was stopped, by another request or by its owner.
var ErrClosed = errors.New("the stream was stopped")

// WriteSegment makes segment n and writes it to w while it is made. A request for the segment that the converter works on goes
// on with that, any other one starts the converter anew.
func (s *Stream) WriteSegment(ctx context.Context, w io.Writer, n int) error {
	if n < 0 || n >= len(s.cuts) {
		return fmt.Errorf("no segment %d", n)
	}
	r, err := s.runFor(ctx, n)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, r.wake)
	defer stop()
	complete := false
	defer func() {
		r.mu.Lock()
		r.busy = false
		if complete {
			r.reading = n + 1
		}
		r.mu.Unlock()
		if !complete {
			r.cancel() // a part of the segment is gone, so nobody can go on with it
		}
		r.changed.Broadcast()
	}()
	for {
		data, err := r.next(ctx, n)
		if err == io.EOF {
			complete = true
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
}

// runFor returns the converter at segment n, reserved for the caller.
func (s *Stream) runFor(ctx context.Context, n int) (*run, error) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, ErrClosed
		}
		old := s.run
		if old != nil {
			old.mu.Lock()
			switch {
			case old.ctx.Err() == nil && !old.busy && old.reading == n && (old.err == nil || len(old.chunks) > 0):
				old.busy = true
				old.mu.Unlock()
				s.mu.Unlock()
				return old, nil
			case old.ctx.Err() == nil && old.busy && old.reading+1 == n:
				// Some players ask for the next segment before they have this one
				s.mu.Unlock()
				stop := context.AfterFunc(ctx, old.wake)
				for old.busy && ctx.Err() == nil && old.ctx.Err() == nil {
					old.changed.Wait()
				}
				old.mu.Unlock()
				stop()
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				continue
			}
			old.mu.Unlock()
			old.cancel()
		}
		r := &run{s: s, done: make(chan struct{}), writing: n, reading: n, busy: true}
		r.changed = sync.NewCond(&r.mu)
		r.ctx, r.cancel = context.WithCancel(context.Background())
		context.AfterFunc(r.ctx, r.wake)
		s.run = r
		s.mu.Unlock()
		go r.convert(old, n)
		return r, nil
	}
}

func (r *run) wake() { r.mu.Lock(); r.mu.Unlock(); r.changed.Broadcast() } //nolint:staticcheck // a waiter is either before its check or waits

// next returns more of segment n, io.EOF at its end.
func (r *run) next(ctx context.Context, n int) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for {
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case r.ctx.Err() != nil:
			return nil, ErrClosed
		case len(r.chunks) > 0 && r.chunks[0].segment == n:
			c := r.chunks[0]
			r.chunks[0] = chunk{} // else the array keeps the data
			r.chunks = r.chunks[1:]
			r.size -= len(c.data)
			r.changed.Broadcast()
			return c.data, nil
		case r.writing > n:
			return nil, io.EOF
		case r.ended && r.err != nil:
			return nil, r.err
		case r.ended:
			return nil, io.EOF
		}
		r.changed.Wait()
	}
}

// convert runs FFmpeg after the previous run has ended: they share the opened files.
func (r *run) convert(previous *run, n int) {
	defer close(r.done)
	if previous != nil {
		<-previous.done
	}
	s := r.s
	err := r.ctx.Err()
	if err == nil {
		s.ctx.set(r.ctx)
		err = r.convertFrom(n)
	}
	if err != nil && r.ctx.Err() == nil {
		log.Warningf("Converting stopped in segment %d: %s", r.writing, err)
		s.closeInputs() // what they have read is in an unknown state
	}
	r.mu.Lock()
	r.ended, r.err = true, err
	r.mu.Unlock()
	r.changed.Broadcast()
}

func (r *run) stopped() bool { return r.ctx.Err() != nil }

func (r *run) convertFrom(n int) error {
	s := r.s
	fresh := s.film == nil
	if err := s.openInputs(); err != nil {
		return err
	}
	job := (*C.tc_job)(C.calloc(1, C.sizeof_tc_job))
	defer C.free(unsafe.Pointer(job))
	job.film, job.video, job.audio = s.film.in, C.int(s.src.Media.Video.Index), -1
	if s.src.Audio != nil {
		job.audio = C.int(s.src.Audio.Index)
	}
	if s.sound != nil {
		job.sound = s.sound.in
	}
	if s.plan.ConvertVideo {
		job.encode_video = 1
	}
	if s.plan.AudioCodec != "" {
		job.audio_encoder = C.CString(s.plan.AudioCodec)
		defer C.free(unsafe.Pointer(job.audio_encoder))
	}
	if len(s.src.Media.keys) > 0 {
		job.indexed = 1
	}
	if fresh {
		job.fresh = 1
	}
	cuts := (*C.double)(C.malloc(C.size_t(len(s.cuts)) * C.sizeof_double))
	defer C.free(unsafe.Pointer(cuts))
	for i, t := range s.cuts {
		unsafe.Slice(cuts, len(s.cuts))[i] = C.double(t)
	}
	job.cuts, job.nb_cuts, job.first = cuts, C.int(len(s.cuts)), C.int(n)
	job.channels, job.threads = C.int(s.plan.Channels), C.int(min(runtime.NumCPU(), 8))
	s.mu.Lock()
	job.level = C.int(s.level)
	s.mu.Unlock()

	if s.plan.Fragments {
		job.fragments = 1
	}
	if s.plan.ConvertVideo && !s.src.NoCard {
		job.card = card()
	}

	h := cgo.NewHandle(r)
	defer h.Delete()
	for {
		ret := C.tc_convert(job, C.uintptr_t(h))
		if ret >= 0 {
			return nil
		}
		err := avError(ret)
		if job.card_failed == 0 || r.stopped() {
			return err
		}
		log.Warningf("The graphics card failed to %s (%s), the processor does it from now on", cardParts[job.card_failed], err)
		C.tc_card_failed(job.card, job.card_failed)
		r.mu.Lock()
		sent := r.sent
		r.mu.Unlock()
		if sent {
			return err // the player asks for this segment again
		}
		job.card_failed, job.fresh = 0, 0
	}
}

var cardParts = map[C.int]string{C.TC_DECODES: "decode", C.TC_ENCODES: "encode", C.TC_DECODES | C.TC_ENCODES: "decode and encode"}

func (s *Stream) openInputs() error {
	if s.film != nil {
		return nil
	}
	openOne := func(open_ func(context.Context) (Input, error)) (*source, error) {
		f, err := open_(&s.ctx)
		if err != nil {
			return nil, err
		}
		s.files = append(s.files, f)
		return open(f, func() bool { return s.ctx.Err() != nil })
	}
	var err error
	if s.src.Sound != nil {
		if s.sound, err = openOne(s.src.Sound); err != nil {
			s.closeInputs()
			return fmt.Errorf("audio track: %w", err)
		}
	}
	if s.film, err = openOne(s.src.Film); err != nil {
		s.closeInputs()
	}
	return err
}

func (s *Stream) closeInputs() {
	for _, in := range []**source{&s.film, &s.sound} {
		if *in != nil {
			(*in).close()
			*in = nil
		}
	}
	for _, f := range s.files {
		f.Close()
	}
	s.files = nil
}

// Close stops the converter and closes the files.
func (s *Stream) Close() {
	s.mu.Lock()
	closed, r := s.closed, s.run
	s.closed = true
	s.mu.Unlock()
	if closed {
		return
	}
	if r != nil {
		r.cancel()
		<-r.done
	}
	s.closeInputs()
}

func runOf(h C.uintptr_t) *run { return cgo.Handle(h).Value().(*run) }

//export goStopped
func goStopped(h C.uintptr_t) C.int {
	if runOf(h).stopped() {
		return 1
	}
	return 0
}

//export goWrite
func goWrite(h C.uintptr_t, buf *C.uint8_t, n C.int) C.int {
	r := runOf(h)
	defer func(t time.Time) { r.waited += time.Since(t) }(time.Now())
	r.mu.Lock()
	defer r.mu.Unlock()
	for r.size >= maxAhead && r.ctx.Err() == nil {
		r.changed.Wait()
	}
	if r.ctx.Err() != nil {
		return C.AVERROR_EXIT
	}
	if r.began.IsZero() { // before the first cut
		r.head = append(r.head, C.GoBytes(unsafe.Pointer(buf), n)...)
		return n
	}
	r.sent = true
	r.chunks = append(r.chunks, chunk{r.writing, C.GoBytes(unsafe.Pointer(buf), n)})
	r.size += int(n)
	r.changed.Broadcast()
	return n
}

// goCut begins segment n and returns the level of the picture for the next ones. parts are those the graphics card does.
//
//export goCut
func goCut(h C.uintptr_t, n, parts C.int) C.int {
	r := runOf(h)
	s := r.s
	inputs := s.film.waited
	s.film.waited = 0
	if s.sound != nil {
		inputs += s.sound.waited
		s.sound.waited = 0
	}
	worked := time.Since(r.began) - r.waited - inputs
	first := r.began.IsZero()
	r.began, r.waited = time.Now(), 0

	r.mu.Lock()
	made := r.writing
	r.writing = int(n)
	r.header = r.head
	stopped := r.ctx.Err() != nil
	r.mu.Unlock()
	r.changed.Broadcast()
	if stopped {
		return -1
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.plan.ConvertVideo && !first && int(n) == made+1 && int(n) < len(s.cuts) {
		length := s.cuts[n] - s.cuts[made]
		if !s.timed {
			s.timed = true
			with := "the processor"
			if parts != 0 {
				with = "the graphics card, which can " + cardParts[parts]
			}
			log.Infof("Converted %.0f s of the picture in %.1f s with %s", length, worked.Seconds(), with)
		}
		s.level = nextLevel(s.level, length, worked.Seconds())
	}
	return C.int(s.level)
}

//export goTried
func goTried(possible, parts C.int) {
	if wrong := possible &^ parts; wrong != 0 {
		log.Warningf("The graphics card was tried and does not %s such films correctly, so the processor does that", cardParts[wrong])
	}
}

// nextLevel makes the picture smaller when a segment took about as long to make as it plays.
func nextLevel(level int, length, worked float64) int {
	if worked > length*0.9 && level < levels-1 {
		log.Warningf("Converting %.0f s of the picture took %.1f s, going on with a smaller one", length, worked)
		return level + 1
	}
	return level
}
