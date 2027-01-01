package transcode

/*
#include "ffmpeg.h"
*/
import "C"

import (
	"bytes"
	"cmp"
	"regexp"
	"runtime/cgo"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// Line is one text of the subtitles, in seconds of the film.
type Line struct {
	Start, End float64
	Text       string
}

// Lines collects subtitles by their stream, in the order of time.
type Lines struct {
	mu      sync.Mutex
	streams map[int][]Line
}

// From returns the lines of a stream that end after a time, at most n.
func (l *Lines) From(stream int, from float64, n int) []Line {
	l.mu.Lock()
	defer l.mu.Unlock()
	found := []Line{}
	for _, line := range l.streams[stream] {
		if line.End > from && len(found) < n {
			found = append(found, line)
		}
	}
	return found
}

func (l *Lines) add(stream int, line Line) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.streams == nil {
		l.streams = map[int][]Line{}
	}
	lines := l.streams[stream]
	// Where this start would be: the same part of a film is read again after a seek back
	i, _ := slices.BinarySearchFunc(lines, line.Start, func(a Line, t float64) int { return cmp.Compare(a.Start, t) })
	for j := i; j < len(lines) && lines[j].Start == line.Start; j++ {
		if lines[j] == line {
			return
		}
	}
	l.streams[stream] = slices.Insert(lines, i, line)
}

var (
	assTagRe     = regexp.MustCompile(`\{[^}]*\}`)
	assDrawingRe = regexp.MustCompile(`\\p[1-9]`)
	assBreaks    = strings.NewReplacer(`\N`, "\n", `\n`, "\n", `\h`, " ")
)

// plainText takes the text out of an ASS event as FFmpeg gives all text subtitles: eight fields, then the text with styles.
func plainText(event string) string {
	parts := strings.SplitN(event, ",", 9)
	if len(parts) < 9 || assDrawingRe.MatchString(parts[8]) {
		return ""
	}
	return strings.TrimSpace(assBreaks.Replace(assTagRe.ReplaceAllString(strings.ToValidUTF8(parts[8], ""), "")))
}

//export goLine
func goLine(h C.uintptr_t, stream C.int, start, end C.double, event *C.char) {
	s := plainText(C.GoString(event))
	if s == "" {
		return
	}
	lines, ok := cgo.Handle(h).Value().(*Lines)
	if !ok {
		lines = &runOf(h).s.lines
	}
	lines.add(int(stream), Line{float64(start), float64(end), s})
}

// ReadLines reads a file of subtitles.
func ReadLines(file []byte) (*Lines, error) {
	s, err := open(bytes.NewReader(utf8Text(file)), func() bool { return false })
	if err != nil {
		return nil, err
	}
	defer s.close()
	l := &Lines{}
	h := cgo.NewHandle(l)
	defer h.Delete()
	if ret := C.tc_subtitles(s.in, 0, C.uintptr_t(h)); ret < 0 {
		return nil, avError(ret)
	}
	return l, nil
}

// utf8Text converts old files, which are in the code page of their language. UTF-16 is known to FFmpeg by its first bytes.
func utf8Text(b []byte) []byte {
	if utf8.Valid(b) || bytes.HasPrefix(b, []byte{0xff, 0xfe}) || bytes.HasPrefix(b, []byte{0xfe, 0xff}) {
		return b
	}
	// Letters of Cyrillic words are nearly all in the upper half, in Western languages it is one now and then
	high, letters := 0, 0
	for _, c := range b {
		switch {
		case c >= 0xc0:
			high++
			letters++
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			letters++
		}
	}
	page := charmap.Windows1252
	if high*2 > letters {
		page = charmap.Windows1251
	}
	if out, err := page.NewDecoder().Bytes(b); err == nil {
		return out
	}
	return b
}
