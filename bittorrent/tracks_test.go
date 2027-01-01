package bittorrent

import (
	"context"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
)

const gb = 1 << 30

func torrentOf(sizes map[string]int64, paths ...string) *Torrent {
	t := &Torrent{}
	for i, p := range paths {
		size, ok := sizes[p]
		if !ok {
			size = 300 << 20
			if isVideo(&File{Name: p}) {
				size = 2 * gb
			}
		}
		t.files = append(t.files, &File{Index: i, Path: p, Name: path.Base(p), Size: size})
	}
	return t
}

// Separate audio tracks made Elementum ask which of the files is the film
func TestCandidatesWithSeparateAudio(t *testing.T) {
	for _, ext := range []string{".mka", ".eac3", ".dtshd", ".flac", ".AC3", ".dts", ".srt"} {
		tor := torrentOf(nil, "Movie/Movie.mkv", "Movie/Movie.rus"+ext)
		if c, biggest, err := tor.GetCandidateFiles(nil); len(c) > 1 || biggest != 0 || err != nil {
			t.Errorf("%s: %d candidates, biggest %d, %v", ext, len(c), biggest, err)
		}

		season := torrentOf(nil, "Show/Show.S01E01.mkv", "Show/Rus/Show.S01E01"+ext, "Show/Show.S01E02.mkv", "Show/Rus/Show.S01E02"+ext)
		c, _, _ := season.GetCandidateFiles(nil)
		if i, n := MatchEpisodeFilename(1, 2, false, 1, nil, nil, nil, c); n != 1 || c[i].Path != "Show/Show.S01E02.mkv" {
			t.Errorf("%s: S01E02 matches %d of %d files", ext, n, len(c))
		}
		if f := season.GetNextEpisodeFile(1, 2); f == nil || f.Path != "Show/Show.S01E02.mkv" {
			t.Errorf("%s: next episode is %v", ext, f)
		}
	}
	album := torrentOf(nil, "Album/cd1.flac", "Album/cd2.flac", "Album/cover.jpg")
	if c, _, _ := album.GetCandidateFiles(nil); len(c) != 3 {
		t.Errorf("album: %d candidates", len(c))
	}
	// A big dub next to a film that is too small for a candidate
	small := torrentOf(map[string]int64{"M/Movie.mkv": 50 << 20}, "M/Movie.mka", "M/Movie.mkv")
	if _, biggest, _ := small.GetCandidateFiles(nil); biggest != 1 {
		t.Errorf("small film: file %d is the biggest", biggest)
	}
}

func TestTracksOf(t *testing.T) {
	for name, tc := range map[string]struct {
		video string
		files []string
		want  []string // path=label
		small []string
	}{
		"film": {
			video: "Movie (2010)/Movie.2010.mkv",
			files: []string{"Movie (2010)/Movie.2010.rus.mka", "Movie (2010)/Sound/Dub.ac3", "Movie (2010)/Movie.2010.ac3"},
			want:  []string{"Movie (2010)/Movie.2010.rus.mka=rus", "Movie (2010)/Sound/Dub.ac3=Sound", "Movie (2010)/Movie.2010.ac3=AC3"},
		},
		"soundtrack beside a film": {
			video: "Movie/Movie.mkv", files: []string{"Movie/OST/01 - Theme.flac"}, small: []string{"Movie/OST/01 - Theme.flac"},
		},
		"sample does not count as a video": {
			video: "Movie/Movie.mkv", files: []string{"Movie/Sample/sample.mkv", "Movie/dub.dts"}, want: []string{"Movie/dub.dts=dub"},
		},
		"anime, one folder per studio": {
			video: "Show/Show - 05.mkv",
			files: []string{"Show/Show - 5.5.mkv", "Show/Show - 15.mkv", "Show/Rus Sound/[AniDUB]/Show - 05.mka", "Show/Rus Sound/[AniDUB]/Show - 15.mka", "Show/Rus Sound/[Other]/[Other] Show - 05 [720p].mka"},
			want:  []string{"Show/Rus Sound/[AniDUB]/Show - 05.mka=Rus Sound · AniDUB", "Show/Rus Sound/[Other]/[Other] Show - 05 [720p].mka=Rus Sound · Other"},
		},
		"1 is not 10": {
			video: "Show/Show - 1.mkv", files: []string{"Show/Show - 10.mkv", "Show/Show - 10.mka", "Show/Show - 1.mka"}, want: []string{"Show/Show - 1.mka=MKA"},
		},
		"half an episode is another one": {
			video: "Show/Show - 1.mkv", files: []string{"Show/Show - 1.5.mkv", "Show/Show - 1.5.mka"},
		},
		"SxxEyy in different names, upper case": {
			video: "Show/Show.S01E02.1080p.mkv", files: []string{"Show/Show.S01E03.mkv", "Show/Dub/show s01e02 rus.AC3", "Show/Dub/show s01e03 rus.AC3"},
			want: []string{"Show/Dub/show s01e02 rus.AC3=Dub"},
		},
		"the same names in two seasons": {
			video: "Show/S1/05.mkv", files: []string{"Show/S2/05.mkv", "Show/S1/Rus/05.mka", "Show/S2/Rus/05.mka"}, want: []string{"Show/S1/Rus/05.mka=Rus"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			sizes := map[string]int64{}
			for _, s := range tc.small {
				sizes[s] = 30 << 20
			}
			tor := torrentOf(sizes, append([]string{tc.video}, tc.files...)...)
			got := []string{}
			for _, track := range tor.AudioTracks(tor.files[0], 7200) {
				got = append(got, track.Path+"="+track.Label)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got  %s\nwant %s", strings.Join(got, "\n     "), strings.Join(tc.want, "\n     "))
			}
		})
	}
	tor := torrentOf(nil, "S/S.S01E01.mkv", "S/S.S01E02.mkv", "S/Subs/S.S01E01.en.srt", "S/Subs/S.S01E01.forced.ASS", "S/Subs/S.S01E02.en.srt", "S/S.S01E01.idx")
	if got := tor.SubtitleTracks(tor.files[0]); len(got) != 2 || got[0].Label != "Subs · en" || got[1].Label != "Subs · forced" {
		t.Errorf("subtitles: %v", got)
	}
}

// The audio track of a film needs little ahead, and must not take half of the memory from the film.
func TestReadersShareBySize(t *testing.T) {
	tor := newTestTorrent(t)
	tor.pieceLength, tor.pieceCount = 1<<20, 3
	film, sound := &File{Index: 0, Size: 9 << 30}, &File{Index: 1, Size: 1 << 30}
	tfs := &TorrentFS{s: tor.Service, ctx: t.Context()}
	add := func(id int64, f *File) *TorrentFSEntry {
		r := &TorrentFSEntry{t: tor, tfs: tfs, f: f, id: id, File: NewMemoryFile(tor, tfs, nil, f, "")}
		r.isActive.Store(true)
		tor.readers[id] = r
		return r
	}
	a, all := add(1, film), int64(0)
	tor.ResetReaders()
	if all = a.readahead.Load(); all <= 0 {
		t.Fatalf("readahead %d", all)
	}
	b := add(2, sound)
	tor.ResetReaders()
	if f, s := a.readahead.Load(), b.readahead.Load(); f < all*8/10 || s < 2<<20 || s > all*15/100 || f+s > all {
		t.Errorf("film %d, sound %d of %d", f, s, all)
	}

	// Another player that starts elsewhere makes the others idle, a file read together does not
	b.Seek(0, io.SeekStart)
	if !a.IsActive() {
		t.Error("the film is idle after a seek in its sound")
	}
	c := add(3, film)
	c.tfs = &TorrentFS{s: tor.Service, ctx: t.Context()}
	c.Seek(0, io.SeekStart)
	if a.IsActive() || b.IsActive() {
		t.Error("the readers of the old player are active")
	}
}

func TestSelectTrack(t *testing.T) {
	tor := newTestTorrent(t)
	testReader(t, tor, config.StorageMemory)
	tor.IsPaused.Store(true)
	if err := tor.SelectTrack(t.Context(), tor.files[1]); err != nil || !tor.files[1].Selected {
		t.Errorf("a file that is there: %v", err)
	}
	if tor.IsPaused.Load() { // its first piece can be there with the end of the film
		t.Error("the torrent is still paused")
	}
	st := *tor.GetStatus()
	st.Pieces = Bitfield{0}
	tor.status.Store(&st)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := tor.SelectTrack(ctx, tor.files[2]); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a file that does not come: %v", err)
	}
}

func TestChooseFileFor(t *testing.T) {
	tor := torrentOf(nil, "Show/Show.S01E01.mkv", "Show/Show.S01E02.mkv")
	tor.PlayerAttached.Store(1)
	tor.HasNextFile.Store(true)
	if f, err := tor.ChooseFileFor(0, database.BTItem{Type: episodeType, Season: 1, Episode: 2}); err != nil || f != tor.files[1] {
		t.Errorf("%v, %v", f, err)
	}
	if _, err := tor.ChooseFileFor(0, database.BTItem{}); !errors.Is(err, ErrChooseFile) {
		t.Errorf("nothing tells which: %v", err)
	}
	if tor.PlayerAttached.Load() != 1 || !tor.HasNextFile.Load() {
		t.Error("the player of the torrent is disturbed")
	}
}
