package uid

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/elgatito/elementum/library/playcount"
)

func TestContainerFindsItemsByAnyID(t *testing.T) {
	c := NewLibraryContainer()
	c.Add(EpisodeType, &UniqueIDs{TMDB: 1, Trakt: 2, IMDB: "tt3"}, 4, 5)
	c.Add(SeasonType, &UniqueIDs{TMDB: 1, Trakt: 2}, 4)
	c.Add(EpisodeType, &UniqueIDs{TMDB: 7}, 4, 5)

	for _, ids := range []*UniqueIDs{{TMDB: 1}, {Trakt: 2}, {IMDB: "tt3"}, {TMDB: 99, IMDB: "tt3"}} {
		if !c.Has(EpisodeType, ids, 4, 5) {
			t.Errorf("%+v is not found", ids)
		}
	}
	if !c.Has(SeasonType, &UniqueIDs{Trakt: 2}, 4) {
		t.Error("season is not found by its Trakt ID")
	}
	// The TMDB and Trakt IDs are different things, and an item without IDs is not another one without IDs
	for _, ids := range []*UniqueIDs{{TMDB: 2}, {Trakt: 1}, {}} {
		if c.Has(EpisodeType, ids, 4, 5) || c.Has(SeasonType, ids, 4) {
			t.Errorf("%+v is found", ids)
		}
	}
	if c.Has(EpisodeType, &UniqueIDs{TMDB: 1}, 4, 6) || c.Has(ShowType, &UniqueIDs{TMDB: 1}) {
		t.Error("another episode or the show is found")
	}

	c.Remove(EpisodeType, &UniqueIDs{TMDB: 1, Trakt: 2, IMDB: "tt3"}, 4, 5)
	if c.Has(EpisodeType, &UniqueIDs{TMDB: 1, Trakt: 2, IMDB: "tt3"}, 4, 5) || !c.Has(SeasonType, &UniqueIDs{TMDB: 1}, 4) {
		t.Error("only the episode must be removed")
	}
}

// RefreshUIDs copies the keys of the containers into playcount.Watched.
func TestContainerKeysMatchPlaycount(t *testing.T) {
	for _, test := range []struct {
		media MediaItemType
		ids   []int
	}{{MovieType, nil}, {ShowType, nil}, {SeasonType, []int{2}}, {EpisodeType, []int{2, 3}}} {
		c := NewLibraryContainer()
		c.Add(test.media, &UniqueIDs{TMDB: 1}, test.ids...)
		if _, ok := c.Keys()[playcount.Key(int(test.media), append([]int{1}, test.ids...)...)]; !ok {
			t.Errorf("type %d has another key in playcount", test.media)
		}
	}
}

// Run with -race.
func TestLibraryIsSafeForConcurrentUse(t *testing.T) {
	l := &Library{Mu: map[MutexType]*sync.RWMutex{}, Containers: map[ContainerType]*LibraryContainer{}}
	var wg sync.WaitGroup
	containers, mutexes := make([]*LibraryContainer, 20), make([]*sync.RWMutex, 20)
	for i := range 20 {
		wg.Go(func() {
			containers[i], mutexes[i] = l.GetContainer(WatchedMoviesContainer), l.GetMutex(MoviesMutex)
			containers[i].Add(MovieType, &UniqueIDs{TMDB: 1 + i})
			containers[i].Has(MovieType, &UniqueIDs{TMDB: 1})
			if _, err := json.Marshal(containers[i].Keys()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for i := range 20 {
		if containers[i] != containers[0] || mutexes[i] != mutexes[0] {
			t.Fatal("goroutines got different containers or mutexes")
		}
	}
	if n := len(containers[0].Keys()); n != 20 {
		t.Errorf("got %d items, want 20", n)
	}
}
