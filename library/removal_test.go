package library

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"
)

// Removing from the library deleted the whole folder of a .strm file, with any other videos in it.
func TestRemovingKeepsOtherFiles(t *testing.T) {
	l := useKodi(t, twoShows)
	base := t.TempDir()
	conf := &config.Configuration{Info: &xbmc.AddonInfo{Profile: t.TempDir()}}
	if _, err := database.InitCacheDB(conf); err != nil {
		t.Fatal(err)
	}
	if _, err := database.InitStormDB(conf); err != nil {
		t.Fatal(err)
	}
	config.Get().LibraryPath = filepath.Join(base, "library")
	if err := os.Mkdir(config.Get().LibraryPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(config.Get().LibraryPath, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		fmt.Fprintf(w, `{"id": %s, "title": "T%s", "original_title": "T%s", "release_date": "2001-01-01", "name": "T%s", "original_name": "T%s", "first_air_date": "2001-01-01", "overview": "o"}`, id, id, id, id, id)
	}))
	t.Cleanup(srv.Close)
	oldEndpoint := reqapi.TMDBAPI.Endpoint
	reqapi.TMDBAPI.Endpoint = srv.URL
	t.Cleanup(func() { reqapi.TMDBAPI.Endpoint = oldEndpoint })

	movie := func(id int) func() error {
		return func() error { _, _, err := Remove(MovieType, id, false); return err }
	}
	show := func() error { _, _, err := Remove(ShowType, 21, false); return err }
	for _, c := range []struct {
		name         string
		remove       func() error
		inKodi       string // of the movie, or of an episode of the show
		gone, remain []string
	}{
		{"movie in a folder of the user", movie(11), "mine/A.strm", []string{"mine/A.strm", "mine/A.nfo"}, []string{"mine/holiday.mkv", "mine/B.strm", "mine/B (2002)/B.mkv"}},
		{"movie of the library", movie(12), "library/Movies/T12 (2001)/T12 (2001).strm", []string{"library/Movies/T12 (2001)/T12 (2001).strm", "library/Movies/T12 (2001)/T12 (2001).nfo", "library/Movies/T12 (2001)"}, []string{"library/Movies"}},
		{"movie with its download", movie(13), "library/Movies/T13 (2001)/T13 (2001).strm", []string{"library/Movies/T13 (2001)/T13 (2001).strm"}, []string{"library/Movies/T13 (2001)/download.mkv"}},
		{"movie that Kodi does not have", movie(14), "", []string{"library/Movies/T14 (2001)/T14 (2001).strm", "library/Movies/T14 (2001)"}, []string{"library/Movies"}},
		{"show with an episode that Kodi does not have", show, "library/Shows/T21 (2001)/T21 S01E01.strm", []string{"library/Shows/T21 (2001)/T21 S01E01.strm", "library/Shows/T21 (2001)/T21 S01E02.strm", "library/Shows/T21 (2001)/tvshow.nfo", "library/Shows/T21 (2001)"}, []string{"library/Shows"}},
		{"show of the library by another path", show, "link/Shows/T21 (2001)/T21 S01E01.strm", []string{"library/Shows/T21 (2001)/T21 S01E01.strm", "library/Shows/T21 (2001)/T21 S01E02.strm", "library/Shows/T21 (2001)/tvshow.nfo", "library/Shows/T21 (2001)"}, []string{"library/Shows"}},
		{"show in a folder of the user", show, "mine/S01E01.strm", []string{"mine/S01E01.strm"}, []string{"mine/S01E02.mkv", "mine/tvshow.nfo"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, f := range slices.Concat(c.gone, c.remain) {
				p := filepath.Join(base, f)
				if filepath.Ext(f) == "" {
					os.MkdirAll(p, 0o755)
					continue
				}
				os.MkdirAll(filepath.Dir(p), 0o755)
				if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			l.Movies, l.Shows = nil, nil
			if c.inKodi != "" {
				file := filepath.Join(base, c.inKodi)
				l.Shows = []*uid.Show{{UIDs: &uid.UniqueIDs{TMDB: 21}, Episodes: []*uid.Episode{{File: file}}}}
				for id := 11; id < 15; id++ {
					l.Movies = append(l.Movies, &uid.Movie{File: file, UIDs: &uid.UniqueIDs{TMDB: id}})
				}
			}
			if err := c.remove(); err != nil {
				t.Fatal(err)
			}
			for _, f := range c.gone {
				if _, err := os.Stat(filepath.Join(base, f)); err == nil {
					t.Errorf("%s is still there", f)
				}
			}
			for _, f := range c.remain {
				if _, err := os.Stat(filepath.Join(base, f)); err != nil {
					t.Errorf("%s is gone", f)
				}
			}
		})
	}
}
