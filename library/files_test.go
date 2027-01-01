package library

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/util/reqapi"
)

// The update of a show writes what is missing or empty, and does not read seasons that ended and are written.
func TestUpdateShowFiles(t *testing.T) {
	const id = 9301
	listWorld(t)
	var asked []string
	day := func(days int) string { return time.Now().AddDate(0, 0, days).Format(time.DateOnly) }
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		asked = append(asked, name)
		air := map[string]string{"1": day(-800), "2": day(-10), "3": day(300)}[name]
		if air == "" {
			fmt.Fprintf(rw, `{"id": %d, "original_name": "Files", "first_air_date": "2000-01-01", "seasons": [
				{"season_number": 1, "episode_count": 2, "air_date": %q},
				{"season_number": 2, "episode_count": 1, "air_date": %q},
				{"season_number": 3, "episode_count": 2, "air_date": %q}]}`, id, day(-800), day(-10), day(300))
			return
		}
		// Season 2 has an episode more than the show knows
		fmt.Fprintf(rw, `{"season_number": %s, "episodes": [{"id": 1, "episode_number": 1, "air_date": %[2]q}, {"id": 2, "episode_number": 2, "air_date": %[2]q}]}`, name, air)
	}))
	defer srv.Close()
	reqapi.TMDBAPI.Endpoint = srv.URL // listWorld restores it
	config.Get().LibraryNFOShows, config.Get().LibraryNFOMovies = true, true
	config.Args.DisableCacheGet = true // each read is a request
	defer func() { config.Args.DisableCacheGet = false }()

	dir := filepath.Join(ShowsLibraryPath(), "Files (2000)")
	write := func(want ...string) {
		t.Helper()
		asked = nil
		if err := writeShowStrm(id, false); err != nil {
			t.Fatal(err)
		}
		slices.Sort(asked)
		if !slices.Equal(asked, want) {
			t.Errorf("asked for %v, want %v", asked, want)
		}
		var files []string
		entries, _ := os.ReadDir(dir)
		for _, f := range entries {
			if hasContent(filepath.Join(dir, f.Name())) {
				files = append(files, f.Name())
			}
		}
		if len(files) != 5 {
			t.Errorf("written: %v", files)
		}
	}
	write("1", "2", "9301")
	write("2", "9301")
	os.Truncate(filepath.Join(dir, "Files (2000) S01E02.strm"), 0)
	os.Truncate(filepath.Join(dir, "tvshow.nfo"), 0)
	write("1", "2", "9301")

	// The same NFO is not written again
	nfo, old := filepath.Join(dir, "m.nfo"), time.Now().Add(-time.Hour).Truncate(time.Second)
	m := &tmdb.Movie{}
	writeMovieNFO(m, nfo)
	os.Chtimes(nfo, old, old)
	writeMovieNFO(m, nfo)
	if info, err := os.Stat(nfo); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("the same NFO was written again: %v", err)
	}
	m.ID = 5
	writeMovieNFO(m, nfo)
	if info, err := os.Stat(nfo); err != nil || info.ModTime().Equal(old) {
		t.Errorf("the changed NFO was not written: %v", err)
	}
}

// Each start sets the state of all movies and shows that have files: only a change may reach the disk.
func TestUnchangedStateIsNotSaved(t *testing.T) {
	writes := func(do func()) int64 {
		before := database.GetStormDB().Bolt.Stats()
		do()
		after := database.GetStormDB().Bolt.Stats()
		return after.TxStats.GetWrite() - before.TxStats.GetWrite()
	}
	ids := []int{98001, 98002}
	t.Cleanup(func() {
		for _, id := range ids {
			deleteDBItem(id, ShowType, true, true)
		}
	})
	save := func(state int) func() { return func() { updateBatchDBItem(ids, state, ShowType, 0) } }
	if writes(save(StateActive)) == 0 || !IsInLibrary(98002, ShowType) {
		t.Error("new rows are not saved")
	}
	if n := writes(save(StateActive)); n != 0 {
		t.Errorf("%d writes without a change", n)
	}
	if writes(func() { deleteDBItem(98001, ShowType, true, false) }) == 0 || !wasRemoved(98001, ShowType) {
		t.Error("the removal is not saved")
	}
	if n := writes(func() { deleteDBItem(98001, ShowType, true, false) }); n != 0 {
		t.Errorf("%d writes for a removal that is known", n)
	}
	if writes(save(StateActive)) == 0 || !IsInLibrary(98001, ShowType) {
		t.Error("the show is not back")
	}
}

// Two movies of one folder outside of the library were written to the same file, named like the folder.
func TestPathOfMovieKodiHas(t *testing.T) {
	l := useKodi(t, twoShows)
	config.Get().LibraryPath = t.TempDir()
	l.Movies = []*uid.Movie{
		{File: "/mine/A.strm", UIDs: &uid.UniqueIDs{TMDB: 1}},
		{File: "/mine/B.strm", UIDs: &uid.UniqueIDs{TMDB: 2}},
		{File: "/mine/C.mkv", UIDs: &uid.UniqueIDs{TMDB: 3}},
	}
	l.Shows = []*uid.Show{{UIDs: &uid.UniqueIDs{TMDB: 4}, Episodes: []*uid.Episode{{File: "/tv/a.mkv"}, {File: "/tv/Show/1.strm"}, {File: "/tv/Other/2.strm"}}}}
	for id, want := range map[int][2]string{1: {"/mine", "A"}, 2: {"/mine", "B"}, 3: {filepath.Join(MoviesLibraryPath(), "T (2001)"), "T (2001)"}} {
		movie := &tmdb.Movie{OriginalTitle: "T", ReleaseDate: "2001-02-03"}
		movie.ID = id
		if dir, name := GetMovieLibraryPath(movie); dir != want[0] || name != want[1] {
			t.Errorf("movie %d: %s %s, want %v", id, dir, name, want)
		}
	}
	show := &tmdb.Show{}
	show.ID = 4
	if dir, name := GetShowLibraryPath(show); dir != "/tv/Show" || name != "Show" {
		t.Errorf("show: %s %s", dir, name)
	}
}

func TestSearchStrm(t *testing.T) {
	dir, linked := t.TempDir(), t.TempDir()
	for _, f := range []string{"A/1.strm", "A/2.strm", "A/Extras/3.strm", "B/movie.mkv", "C/4.strm"} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0755)
		os.WriteFile(filepath.Join(dir, f), nil, 0644)
	}
	os.WriteFile(filepath.Join(linked, "5.strm"), nil, 0644)
	os.Symlink(linked, filepath.Join(dir, "D"))
	os.Symlink("/nowhere", filepath.Join(dir, "E"))
	for _, l := range []string{"F", "G", "H"} {
		os.Symlink(linked, filepath.Join(linked, l)) // circles
	}
	var got []string
	for _, f := range searchStrm(dir) {
		f, _ = filepath.Rel(dir, f)
		got = append(got, f)
	}
	if want := []string{"A/1.strm", "A/Extras/3.strm", "C/4.strm", "D/5.strm"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestWaitForPaths(t *testing.T) {
	useKodi(t, twoShows)
	path := filepath.Join(t.TempDir(), "drive")
	config.Get().LibraryPath = path
	os.WriteFile(path, nil, 0644)
	if err := checkLibraryPath(); err == nil {
		t.Error("a file is taken for the library")
	}
	os.Remove(path)
	time.AfterFunc(50*time.Millisecond, func() { os.Mkdir(path, 0755) })
	if !waitForPaths(10*time.Millisecond) || !isDir(MoviesLibraryPath()) || !isDir(ShowsLibraryPath()) {
		t.Error("the library is not used after its drive was mounted")
	}
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
