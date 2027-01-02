package jsonapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elgatito/elementum/api/json"
	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util/reqapi"
)

type datesTracker struct{ fakeTracker }

func (datesTracker) ID() string { return "watched" }
func (datesTracker) Watched(t tracker.MediaType, _ bool) ([]*tracker.WatchedItem, error) {
	at := func(id, day int) *tracker.WatchedItem {
		return &tracker.WatchedItem{Item: tracker.Item{IDs: tracker.IDs{TMDB: id}}, LastWatchedAt: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)}
	}
	if t == tracker.ShowType {
		return []*tracker.WatchedItem{at(64, 1), at(65, 2)}, nil
	}
	return []*tracker.WatchedItem{at(61, 1), at(62, 2)}, nil
}

func TestLibraryFilters(t *testing.T) {
	setCreds(t, "", "")
	useTracker(t, datesTracker{fakeTracker{authorized: true}})
	seen := stubAPI(t, reqapi.TMDBAPI, func(w http.ResponseWriter, r *http.Request) {
		answers := map[string]string{
			"/movie/61":                `{"id": 61, "title": "b", "release_date": "2001-01-01", "vote_average": 7, "original_language": "en", "genres": [{"name": "Drama"}], "production_countries": [{"iso_3166_1": "US"}, {"iso_3166_1": "FR"}]}`,
			"/movie/62":                `{"id": 62, "title": "C", "release_date": "2003-01-01", "vote_average": 5, "original_language": "fr", "genres": [{"name": "Drama"}, {"name": "Crime"}], "production_countries": [{"iso_3166_1": "FR"}]}`,
			"/movie/63":                `{"id": 63, "title": "A", "release_date": "", "original_language": "fr"}`,
			"/tv/64":                   `{"id": 64, "name": "x", "first_air_date": "2001-01-01", "original_language": "en", "origin_country": ["GB"]}`,
			"/tv/65":                   `{"id": 65, "name": "y", "first_air_date": "2002-01-01", "original_language": "en", "origin_country": ["US"]}`,
			"/configuration/countries": `[{"iso_3166_1": "FR", "english_name": "France", "native_name": "Francia"}]`,
			"/configuration/languages": `[{"iso_639_1": "fr", "english_name": "French", "name": "Français"}]`,
		}
		if a := answers[r.URL.Path]; a != "" {
			fmt.Fprint(w, a)
			return
		}
		http.NotFound(w, r)
	})

	oldPath := config.Get().LibraryPath
	config.Get().LibraryPath = t.TempDir()
	t.Cleanup(func() { config.Get().LibraryPath = oldPath })
	for _, i := range []struct{ id, mediaType, day int }{
		{61, library.MovieType, 2}, {62, library.MovieType, 1}, {63, library.MovieType, 0}, {64, library.ShowType, 1}, {65, library.ShowType, 2},
	} {
		li := database.LibraryItem{ID: i.id, MediaType: i.mediaType, State: library.StateActive, Key: database.LibraryItemKey(i.mediaType, i.id)}
		root, link := library.Path(library.MovieType), fmt.Sprintf("plugin://plugin.video.elementum/library/movie/play/%d", i.id)
		if i.mediaType == library.ShowType {
			li.ShowID = i.id
			root, link = library.Path(library.ShowType), fmt.Sprintf("plugin://plugin.video.elementum/library/show/play/%d/1/1", i.id)
		}
		if err := database.GetStormDB().Save(&li); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { database.GetStormDB().DeleteStruct(&li) })
		if i.day == 0 { // no files
			continue
		}
		dir := filepath.Join(root, fmt.Sprint(i.id))
		file := filepath.Join(dir, "x S01E01.strm")
		at := time.Date(2026, 1, i.day, 0, 0, 0, 0, time.UTC)
		if os.MkdirAll(dir, 0755) != nil || os.WriteFile(file, []byte(link), 0644) != nil || os.Chtimes(file, at, at) != nil {
			t.Fatal("library files")
		}
	}
	playcount.Set(playcount.MovieType, true, 62)
	playcount.Set(playcount.ShowType, true, 65)
	t.Cleanup(func() { playcount.Set(playcount.MovieType, false, 62); playcount.Set(playcount.ShowType, false, 65) })
	for id, position := range map[int]float64{61: 0, 62: 300, 63: 300} {
		key := bittorrent.TMDBResumeKey(false, id, 0, 0)
		database.GetCache().SetCachedObject(database.CommonBucket, 3600, key, map[string]float64{"position": position, "total": 1200})
		t.Cleanup(func() { database.GetCache().Delete(database.CommonBucket, key) })
	}

	for query, want := range map[string][]int{
		"movies?sort=added":                {61, 62, 63}, // without a date: last
		"movies?sort=added&order=asc":      {62, 61, 63},
		"movies?sort=watched":              {62, 61, 63},
		"movies?sort=watched&order=asc":    {61, 62, 63},
		"movies?sort=title":                {63, 61, 62},
		"movies?sort=year&order=asc":       {61, 62, 63},
		"movies?sort=rating":               {61, 62, 63},
		"movies?genre=Drama&sort=year":     {62, 61},
		"movies?genre=Drama&country=US":    {61},
		"movies?language=fr&sort=title":    {63, 62},
		"movies?state=watched":             {62},
		"movies?state=unwatched":           {61, 63},
		"movies?state=started":             {63}, // the other ones: at the start, watched
		"movies?genre=None":                {},
		"movies?sort=title&page=2&limit=2": {62},
		"shows?state=started":              {64},
		"shows?country=US&sort=added":      {65},
	} {
		got := []int{}
		for _, i := range getPage(t, "/api/library/"+query).Items {
			if i.TmdbId > 60 { // other tests leave items
				got = append(got, i.TmdbId)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
	}
	for _, bad := range []string{"sort=x", "order=x", "state=x"} {
		if w := do(newEngine(), request{path: "/api/library/movies?" + bad}); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d", bad, w.Code)
		}
	}

	w := do(newEngine(), request{path: "/api/library/movies/filters"})
	var f jsonapi.LibraryFilters
	if err := json.Unmarshal(w.Body.Bytes(), &f); err != nil || w.Code != http.StatusOK {
		t.Fatalf("filters: %d, %v: %s", w.Code, err, w.Body)
	}
	if got, want := fmt.Sprint(f), "{[{2 Francia FR} {1 US US}] [{2 Drama Drama} {1 Crime Crime}] [{2 Français fr} {1 en en}]}"; got != want {
		t.Errorf("filters = %s, want %s", got, want)
	}
	n := 0
	for _, r := range seen() {
		if strings.HasPrefix(r, "/movie/61?") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("movie 61 was read from TMDB %d times", n)
	}
}

// What has expired is used as it is, while TMDB is asked for it again.
func TestLibraryIndexExpires(t *testing.T) {
	setCreds(t, "", "")
	answer := make(chan struct{})
	stubAPI(t, reqapi.TMDBAPI, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/movie/71" {
			<-answer
		}
		fmt.Fprintf(w, `{"id": %s, "title": "new", "original_language": "en", "genres": [{"name": "Drama"}]}`, filepath.Base(r.URL.Path))
	})
	li := database.LibraryItem{ID: 71, MediaType: library.MovieType, State: library.StateActive, Key: database.LibraryItemKey(library.MovieType, 71)}
	if err := database.GetStormDB().Save(&li); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.GetStormDB().DeleteStruct(&li) })
	type meta struct {
		At     time.Time
		Genres []string
	}
	old := map[int]meta{71: {At: time.Now().Add(-31 * 24 * time.Hour), Genres: []string{"Old"}}}
	if err := cache.NewDBStore().Set("library.index.0.xx", old, time.Hour); err != nil {
		t.Fatal(err)
	}

	genres := func() string {
		w := do(newEngine(), request{path: "/api/library/movies/filters?lang=xx"})
		return w.Body.String()
	}
	if got := genres(); !strings.Contains(got, "Old") {
		t.Errorf("before TMDB has answered: %s", got)
	}
	close(answer)
	for end := time.Now().Add(5 * time.Second); !strings.Contains(genres(), "Drama"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("after TMDB has answered: %s", genres())
		}
	}
	if got := genres(); strings.Contains(got, "Old") {
		t.Errorf("the old one is still used: %s", got)
	}
}
