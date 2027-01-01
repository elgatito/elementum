package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

// pausedTracker also has a paused movie and episode, and counts the reads of the watchlist.
type pausedTracker struct {
	*listTracker
	watchlists []tracker.MediaType
}

func (p *pausedTracker) Watchlist(t tracker.MediaType, _ bool) ([]*tracker.Item, error) {
	p.watchlists = append(p.watchlists, t)
	return nil, nil
}

func (p *pausedTracker) Paused(t tracker.MediaType, _ bool) ([]*tracker.PausedItem, error) {
	i := &tracker.PausedItem{Item: tracker.Item{Type: t, IDs: tracker.IDs{TMDB: 9101}}, Progress: 50.5, Runtime: 7200, PausedAt: time.Unix(1700000000, 0)}
	if t == tracker.EpisodeType {
		i.Season, i.Episode = 1, 2
	}
	return []*tracker.PausedItem{i}, nil
}

// A full sync reads each watchlist once, and a paused item goes to Kodi once.
func TestFullSync(t *testing.T) {
	l, _ := listWorld(t)
	p := &pausedTracker{listTracker: l}
	tracker.Register(p)
	config.Get().TraktSyncPlaybackProgress = true
	lib := uid.Get()
	lib.Movies = []*uid.Movie{{ID: 31, UIDs: &uid.UniqueIDs{Kodi: 31, TMDB: 9101}}}
	lib.Shows = []*uid.Show{{ID: 41, UIDs: &uid.UniqueIDs{Kodi: 41, TMDB: 9101}, Episodes: []*uid.Episode{{ID: 42, Season: 1, Episode: 2, UIDs: &uid.UniqueIDs{Kodi: 42}}}}}

	var mu sync.Mutex
	var sent []string
	xbmc.XBMCJSONRPCPort = fakeKodi(t, func(req kodiRequest) any {
		if strings.HasPrefix(req.Method, "VideoLibrary.Set") {
			var d struct {
				MovieID, EpisodeID int
				Resume             struct{ Position, Total int }
			}
			if err := json.Unmarshal(req.Params, &d); err != nil {
				t.Error(err)
			}
			mu.Lock()
			sent = append(sent, fmt.Sprintf("%s %d %d/%d", req.Method, d.MovieID+d.EpisodeID, d.Resume.Position, d.Resume.Total))
			mu.Unlock()
		}
		return "OK"
	})

	for range 2 {
		IsTrackerInitialized = false
		syncTracker(t)
	}
	if want := []tracker.MediaType{tracker.MovieType, tracker.ShowType}; !slices.Equal(p.watchlists[:len(p.watchlists)/2], want) {
		t.Errorf("watchlists read: %v, want %v for each sync", p.watchlists, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"VideoLibrary.SetMovieDetails 31 3636/7200", "VideoLibrary.SetEpisodeDetails 42 3636/7200"}; !slices.Equal(sent, want) {
		t.Errorf("sent to Kodi: %q, want %q", sent, want)
	}
}
