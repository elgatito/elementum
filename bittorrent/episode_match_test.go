package bittorrent

import (
	"fmt"
	"regexp"
	"testing"
)

func TestGetNextEpisodeFilePreference(t *testing.T) {
	folder := &File{Name: "17.mkv", Path: "Season_01/17.mkv"}
	explicit := &File{Name: "Show.S01E17.mkv", Path: "Show.S01E17.mkv"}
	subtitle := &File{Name: "17.en.srt", Path: "Season_01/17.en.srt"}
	explicitSubtitle := &File{Name: "Show.S01E17.en.srt", Path: "Show.S01E17.en.srt"}
	for _, tc := range []struct {
		files []*File
		want  *File
	}{
		{[]*File{folder, explicit}, explicit},
		{[]*File{explicit, folder}, explicit},
		{[]*File{subtitle, folder}, folder},
		{[]*File{explicitSubtitle, folder}, folder},
		{[]*File{subtitle}, nil},
		{[]*File{folder}, folder},
		{[]*File{folder, {Name: "17.alt.mkv", Path: "Season_01/17.alt.mkv"}}, folder},
		{[]*File{{Name: "18.mkv", Path: "Season_01/18.mkv"}}, nil},
	} {
		torrent := &Torrent{files: tc.files}
		if got := torrent.GetNextEpisodeFile(1, 17); got != tc.want {
			t.Errorf("first file %q: got %v, want %v", tc.files[0].Path, got, tc.want)
		}
	}
}

func TestMatchSeasonFolderEpisode(t *testing.T) {
	cases := []struct {
		path    string
		season  int
		episode int
		want    bool
	}{
		{`Season_01\17. Забытая сделка.mkv`, 1, 17, true},
		{`Season_01/17. Забытая сделка.mkv`, 1, 17, true},
		{`Season_01\18. Когда зло становится добром.mkv`, 1, 18, true},
		{`Season_01\18. Когда зло становится добром.mkv`, 1, 17, false},
		{`Season_02\01. Испытание ведьм.mkv`, 2, 1, true},
		{`Season_02\01. Испытание ведьм.mkv`, 1, 1, false},
		{`Season_02\05. Она — мужчина!.mkv`, 2, 5, true},
		{`Season_02/17. Другая.mkv`, 1, 17, false},
		{`Season_02/17. Другая.mkv`, 2, 17, true},
		{`Season_11/01. Title.mkv`, 1, 1, false},
		{`Season_11/01. Title.mkv`, 11, 1, true},
		{`Season_01/11. Title.mkv`, 1, 1, false},
		{`Season_01/11. Title.mkv`, 1, 11, true},
		{`Season_01/01. Title.mkv`, 1, 1, true},
		{`Season_01/07. Title.mkv`, 1, 17, false},
		{`Season_01/17. Title.mkv`, 1, 7, false},
		{`Show/Season_01/17. Title.mkv`, 1, 17, true},
		{`Show.1998/Season_02/01. Title.mkv`, 2, 1, true},
		{`Show.1998/Season_02/01. Title.mkv`, 1, 1, false},
		{`Season 01/17 - Title.mkv`, 1, 17, true},
		{`Season_01/Show - 17 - Title.mkv`, 1, 17, true},
		{`Season_01/Title E17.mkv`, 1, 17, true},
		{`Season_01/Title_ep017.mkv`, 1, 17, true},
		{`Season_01/Title E117.mkv`, 1, 17, false},
		{`Season_01/Title 17a.mkv`, 1, 17, false},
		{`Season_17/Title.mkv`, 17, 17, false},
		{`Season_01/Video/17.mkv`, 1, 17, true},
		{`Season_02 Part 1/17.mkv`, 1, 17, false},
		{`Season_02 Part 1/17.mkv`, 2, 17, false},
		{`Season_01 [1080p]/17.mkv`, 1, 17, false},
		{`Season_01/Disc 1 of 2/17.mkv`, 1, 17, false},
		{`Season_01 Part 01/17.mkv`, 1, 17, false},
		{`S01/17.mkv`, 1, 17, true},
		{`Staffel_02/05. Title.mkv`, 2, 5, true},
		{`Сезон_01/17. Title.mkv`, 1, 17, true},
		{`01/17. Title.mkv`, 1, 17, true},
		{`17. Забытая сделка.mkv`, 1, 17, false},
		{`Season_01/17. Title.mkv`, 2, 17, false},
	}

	for _, tc := range cases {
		re := newEpisodeMatcher(singleEpisodeMatchRegex, tc.episode)
		if got := matchSeasonFolderEpisode(tc.path, tc.season, re); got != tc.want {
			t.Errorf("matchSeasonFolderEpisode(%q, %d, %d) = %v, want %v", tc.path, tc.season, tc.episode, got, tc.want)
		}
	}
}

// The quick check of the number must not skip a name that the expression matches.
func TestEpisodeMatcherIsTheExpression(t *testing.T) {
	names := []string{
		"Show.S01E02.1080p.h264.mkv", "S1E11", "Show 111.mkv", "Show 1111.mkv", "Show - 0012 [1080p].mkv", "Show 1x02é.mkv",
		"s0112.mkv", "Show.102.mkv", "Show_ep12_.mkv", "E12", "12", "", "Show 01 - 002.mkv", "Show 12a.mkv", "Show.S10E100-101.mkv", "1.1.1",
	}
	for season := range 12 {
		for episode := range 120 {
			for pattern, numbers := range map[string][]any{episodeMatchRegex: {season, episode}, singleEpisodeMatchRegex: {episode}} {
				re, matcher := regexp.MustCompile(fmt.Sprintf(pattern, numbers...)), newEpisodeMatcher(pattern, numbers...)
				for _, name := range names {
					if want := re.MatchString(name); matcher.MatchString(name) != want {
						t.Errorf("%q, %v of %s: want %v", name, numbers, pattern, want)
					}
				}
			}
		}
	}
}

func TestMatchEpisodeFilenameSeasonFolders(t *testing.T) {
	choices := []*CandidateFile{
		{Filename: "17. Забытая сделка.mkv", Path: `Season_01\17. Забытая сделка.mkv`},
		{Filename: "18. Когда зло становится добром.mkv", Path: `Season_01\18. Когда зло становится добром.mkv`},
		{Filename: "01. Испытание ведьм.mkv", Path: `Season_02\01. Испытание ведьм.mkv`},
		{Filename: "05. Она — мужчина!.mkv", Path: `Season_02\05. Она — мужчина!.mkv`},
		{Filename: "17. Другая.mkv", Path: `Season_02\17. Другая.mkv`},
		{Filename: "01. Title.mkv", Path: `Season_11\01. Title.mkv`},
	}

	index, found := MatchEpisodeFilename(1, 17, false, 1, nil, nil, nil, choices)
	if found != 1 || index != 0 {
		t.Fatalf("S01E17: index=%d found=%d, want index 0 found 1", index, found)
	}

	index, found = MatchEpisodeFilename(2, 1, false, 2, nil, nil, nil, choices)
	if found != 1 || index != 2 {
		t.Fatalf("S02E01: index=%d found=%d, want index 2 found 1", index, found)
	}

	index, found = MatchEpisodeFilename(2, 5, false, 2, nil, nil, nil, choices)
	if found != 1 || index != 3 {
		t.Fatalf("S02E05: index=%d found=%d, want index 3 found 1", index, found)
	}

	index, found = MatchEpisodeFilename(11, 1, false, 11, nil, nil, nil, choices)
	if found != 1 || index != 5 {
		t.Fatalf("S11E01: index=%d found=%d, want index 5 found 1", index, found)
	}
}
