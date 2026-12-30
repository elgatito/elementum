package library

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"
)

// listTracker has lists of movies. A list of broken fails.
type listTracker struct {
	*fakeTracker
	changed time.Time
	movies  map[string][]tracker.IDs
	broken  map[string]bool
	reads   []string
}

func (l *listTracker) LastActivities() (*tracker.Activities, error) {
	a := tracker.NewActivities()
	a.Set(l.changed, tracker.ListsUpdated)
	return a, nil
}

func (l *listTracker) Lists() (lists []*tracker.List, err error) {
	for id := range l.movies {
		lists = append(lists, &tracker.List{ID: id})
	}
	return lists, nil
}

func (l *listTracker) ListItems(id string, t tracker.MediaType, refresh bool) (items []*tracker.Item, err error) {
	l.reads = append(l.reads, fmt.Sprintf("%s %s %v", id, ItemTypes[t], refresh))
	if l.broken[id] {
		return nil, errors.New("no answer")
	}
	if t == tracker.MovieType {
		for _, ids := range l.movies[id] {
			items = append(items, &tracker.Item{Type: t, IDs: ids})
		}
	}
	return items, nil
}

// add puts a movie on a list, as on the website of the tracker.
func (l *listTracker) add(list string, ids tracker.IDs) {
	l.movies[list] = append(l.movies[list], ids)
	l.changed = l.changed.Add(time.Minute)
}

// listWorld has the empty lists a and b, synchronized. TMDB has every movie and show, but does not answer while isDown.
func listWorld(t *testing.T) (l *listTracker, isDown *bool) {
	useKodi(t, func(kodiRequest) any { return kodiItem{} })
	isDown = new(bool)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		id := filepath.Base(r.URL.Path)
		if *isDown {
			http.Error(rw, "{}", http.StatusInternalServerError)
		} else if n, isIMDB := strings.CutPrefix(id, "tt"); isIMDB {
			fmt.Fprintf(rw, `{"movie_results": [{"id": %s}]}`, n)
		} else {
			fmt.Fprintf(rw, `{"id": %[1]s, "original_title": "M%[1]s", "release_date": "2000-01-01", "original_name": "M%[1]s", "first_air_date": "2000-01-01"}`, id)
		}
	}))
	oldEndpoint := reqapi.TMDBAPI.Endpoint
	reqapi.TMDBAPI.Endpoint = srv.URL

	c := config.Get()
	c.Info = &xbmc.AddonInfo{ID: "plugin.video.elementum"}
	c.TrackerProvider, c.LibraryPath, c.TraktSyncEnabled, c.TraktSyncPlaybackEnabled = "faketest", t.TempDir(), true, true
	c.TraktSyncUserlists, c.TraktSyncRemovedMoviesBack, c.LibraryUpdate = true, true, 2
	l = &listTracker{fakeTracker: &fakeTracker{}, changed: time.Now().Add(-time.Hour), movies: map[string][]tracker.IDs{"a": nil, "b": nil}, broken: map[string]bool{}}
	tracker.Register(l)
	tracker.ClearState("faketest")
	IsTrackerInitialized, failedLists = false, nil
	t.Cleanup(func() {
		IsTrackerInitialized, failedLists = false, nil
		reqapi.TMDBAPI.Endpoint = oldEndpoint
		srv.Close()
	})
	syncTracker(t)
	l.reads = nil
	return l, isDown
}

func hasFile(id int) bool {
	_, err := os.Stat(filepath.Join(MoviesLibraryPath(), fmt.Sprintf("M%d (2000)", id), fmt.Sprintf("M%d (2000).strm", id)))
	return err == nil
}

// A list that fails is read again by the next sync, alone, until it answers.
func TestFailedListIsReadAgain(t *testing.T) {
	l, _ := listWorld(t)
	l.add("a", tracker.IDs{TMDB: 9001})
	l.add("b", tracker.IDs{TMDB: 9002})
	l.broken["a"] = true

	syncTracker(t)
	if hasFile(9001) || !hasFile(9002) {
		t.Fatalf("after the failure: movie of the broken list %v, of the other %v", hasFile(9001), hasFile(9002))
	}
	want := []string{"a Movie true", "a Show true"}
	for range 2 {
		l.reads = nil
		if syncTracker(t); !slices.Equal(l.reads, want) {
			t.Fatalf("still broken: read %v, want %v", l.reads, want)
		}
	}

	l.broken["a"], l.reads = false, nil
	if syncTracker(t); !slices.Equal(l.reads, want) || !hasFile(9001) {
		t.Errorf("after the repair: read %v, movie added %v", l.reads, hasFile(9001))
	}
	l.reads = nil
	if syncTracker(t); len(l.reads) != 0 {
		t.Errorf("nothing failed or changed, but %v was read", l.reads)
	}
}

// What is new on a list stays new until the library has it.
func TestNewItemsAreNotLost(t *testing.T) {
	for _, tc := range []struct {
		name          string
		breakIt, heal func(isDown *bool)
		isRestarted   bool
	}{
		{"the library folder is not there",
			func(*bool) { os.Rename(config.Get().LibraryPath, config.Get().LibraryPath+".away") },
			func(*bool) { os.Rename(config.Get().LibraryPath+".away", config.Get().LibraryPath) }, false},
		{"TMDB does not answer", func(isDown *bool) { *isDown = true }, func(isDown *bool) { *isDown = false }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, isDown := listWorld(t)
			id := 9100
			if tc.isRestarted {
				id = 9101
			}
			l.add("a", tracker.IDs{TMDB: id})
			tc.breakIt(isDown)
			syncTracker(t)
			if hasFile(id) {
				t.Fatal("the movie was written, so the test shows nothing")
			}

			tc.heal(isDown)
			if tc.isRestarted { // else the next sync has to do
				IsTrackerInitialized, failedLists = false, nil
			}
			if syncTracker(t); !hasFile(id) {
				t.Error("the movie was lost")
			}
		})
	}
}

// A TMDB ID that had to be looked up must not make the movie look removed from the list, that would delete it.
func TestMovieWithoutTMDBStaysInLibrary(t *testing.T) {
	l, _ := listWorld(t)
	l.add("a", tracker.IDs{IMDB: "tt9200"})
	syncTracker(t)
	if !hasFile(9200) {
		t.Fatal("the movie was not added")
	}
	uid.Get().Movies = []*uid.Movie{{UIDs: &uid.UniqueIDs{TMDB: 9200, MediaType: MovieType}, XbmcUIDs: &xbmc.UniqueIDs{}}}

	l.add("a", tracker.IDs{TMDB: 9201})
	if syncTracker(t); !hasFile(9200) || !hasFile(9201) {
		t.Errorf("in the library: the old movie %v, the new one %v", hasFile(9200), hasFile(9201))
	}
}
