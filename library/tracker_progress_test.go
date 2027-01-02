package library

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util/reqapi"
)

type progressTracker struct {
	*fakeTracker
	episodes []*tracker.Item
	asked    chan bool
}

func (p *progressTracker) LastActivities() (*tracker.Activities, error) {
	a := tracker.NewActivities()
	a.Set(time.Now(), tracker.EpisodesWatched)
	return a, nil
}

func (p *progressTracker) Progress(bool) ([]*tracker.Item, error) {
	p.asked <- true
	return p.episodes, nil
}

// The user opens the progress after an episode was watched: the next one is there already.
func TestProgressIsLoadedAhead(t *testing.T) {
	listWorld(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(rw, `{"id": 991, "name": "S", "episodes": [{"episode_number": 4, "name": "E", "overview": "o"}]}`)
	}))
	defer srv.Close()
	old := reqapi.TMDBAPI.Endpoint
	defer func() { reqapi.TMDBAPI.Endpoint = old }()
	reqapi.TMDBAPI.Endpoint = srv.URL

	synced := &progressTracker{fakeTracker: &fakeTracker{}, asked: make(chan bool, 1)}
	tracker.Register(synced)
	syncTracker(t)
	select {
	case <-synced.asked:
	case <-time.After(2 * time.Second):
		t.Fatal("the sync does not load the progress")
	}

	loadProgress(&progressTracker{asked: make(chan bool, 1), fakeTracker: &fakeTracker{}, episodes: []*tracker.Item{
		{Type: tracker.EpisodeType, IDs: tracker.IDs{TMDB: 991}, Season: 3, Episode: 4}, {Type: tracker.EpisodeType}}})
	if n := requests.Load(); n != 2 { // the show and the season
		t.Fatalf("%d requests", n)
	}
	show, season, episode := tmdb.ListedEpisodeWithShow(991, 3, 4, config.Get().Language)
	if show == nil || season == nil || episode == nil || requests.Load() != 2 {
		t.Errorf("%v, %v, %v after %d requests", show, season, episode, requests.Load())
	}
}
