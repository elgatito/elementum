package bittorrent

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	audioTrackRe    = regexp.MustCompile(audioFileRegex)
	subtitleTrackRe = regexp.MustCompile(`(?i)\.(srt|ass|ssa|vtt)$`)

	bracketsRe   = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)`)
	techNumberRe = regexp.MustCompile(`(?i)\d{3,4}[pi]\b|\b[xh][. ]?26[45]\b|\b(8|10|12)[ -]?bits?\b|\bAAC\d|\b[257]\.[01]\b`)
	numberRe     = regexp.MustCompile(`\d+`)
)

// Track is a file of the torrent with the sound or the subtitles of a video.
type Track struct {
	*File
	Label string
}

// AudioTracks returns the audio files that belong to the video, which is duration seconds long.
func (t *Torrent) AudioTracks(video *File, duration float64) []Track {
	return t.tracksOf(video, audioTrackRe, int64(duration*48000/8)) // smaller ones are songs of a soundtrack
}

// SubtitleTracks returns the text subtitle files that belong to the video.
func (t *Torrent) SubtitleTracks(video *File) []Track { return t.tracksOf(video, subtitleTrackRe, 1) }

// tracksOf finds files by their names only: reading them would download a piece of each. When the torrent has no other video,
// any file of minSize is a track of this one.
func (t *Torrent) tracksOf(video *File, kind *regexp.Regexp, minSize int64) (tracks []Track) {
	videos := slices.DeleteFunc(slices.Clone(t.files), func(f *File) bool { return !isVideo(f) || completedSampleRe.MatchString(f.Name) })
	for _, f := range t.files {
		if f == video || !kind.MatchString(f.Name) {
			continue
		}
		score := trackScore(video, f)
		if score == 0 && (len(videos) != 1 || f.Size < minSize) {
			continue
		}
		// "Show - 1.5.mka" also begins like "Show - 1.mkv", and each season can have its own "01.mkv"
		if slices.ContainsFunc(videos, func(v *File) bool { return v != video && trackScore(v, f) > score }) {
			continue
		}
		tracks = append(tracks, Track{f, trackLabel(video, f)})
	}
	return tracks
}

// trackScore tells how well a file fits a video by their names, 0 when it does not: first how much of the name is the same, then
// how near their folders are.
func trackScore(video, f *File) int {
	score := 0
	if stem := stemOf(video.Name); hasStem(f.Name, stem) {
		score = 1 + len(stem)
	} else if _, s, e, ok := EpisodeFromFileName(f.Name); ok {
		if _, vs, ve, vok := EpisodeFromFileName(video.Name); vok && s == vs && e == ve {
			score = 1
		}
	} else if n := numbersOf(f.Name); len(n) > 0 && slices.Equal(n, numbersOf(video.Name)) {
		score = 1
	}
	if score == 0 {
		return 0
	}
	return score*1000 + min(len(commonFolders(video.Path, f.Path)), 999)
}

func stemOf(name string) string { return strings.TrimSuffix(name, filepath.Ext(name)) }

// hasStem reports whether a name begins with the stem as a whole: "Show - 1" is not the begin of "Show - 10.mka".
func hasStem(name, stem string) bool {
	if stem == "" || len(name) < len(stem) || !strings.EqualFold(name[:len(stem)], stem) {
		return false
	}
	next, _ := utf8.DecodeRuneInString(name[len(stem):])
	return !unicode.IsLetter(next) && !unicode.IsDigit(next)
}

// numbersOf returns the numbers in a name of a file, like the episode's, without those that tell its quality.
func numbersOf(name string) []string {
	numbers := numberRe.FindAllString(techNumberRe.ReplaceAllString(bracketsRe.ReplaceAllString(stemOf(name), " "), " "), -1)
	for i, n := range numbers {
		numbers[i] = strings.TrimLeft(n, "0")
	}
	return numbers
}

func foldersOf(path string) []string {
	dir := filepath.ToSlash(filepath.Dir(path))
	if dir == "." {
		return nil
	}
	return strings.Split(dir, "/")
}

func commonFolders(a, b string) []string {
	x, y := foldersOf(a), foldersOf(b)
	n := 0
	for n < len(x) && n < len(y) && x[n] == y[n] {
		n++
	}
	return x[:n]
}

// trackLabel names a track by what is different from the video: the folders it is in and the rest of its name.
func trackLabel(video, f *File) string {
	parts := foldersOf(f.Path)[len(commonFolders(video.Path, f.Path)):]
	rest := stemOf(f.Name)
	if stem := stemOf(video.Name); hasStem(f.Name, stem) {
		rest = f.Name[len(stem):]
		rest = strings.TrimSuffix(rest, filepath.Ext(rest))
	} else if len(parts) > 0 {
		rest = "" // the name of another release says less than its folder
	}
	labels := []string{}
	for _, part := range append(slices.Clone(parts), rest) {
		if part = strings.Trim(part, " .-_[]()"); part != "" {
			labels = append(labels, part)
		}
	}
	if len(labels) == 0 {
		return strings.ToUpper(strings.TrimPrefix(filepath.Ext(f.Name), "."))
	}
	return strings.Join(labels, " · ")
}
