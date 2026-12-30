package bittorrent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/util/reqapi"

	"github.com/anacrolix/sync"
)

// A single file is matched with its own season only, a pack with all of them.
func TestSmartMatchLoadsNeededSeasons(t *testing.T) {
	var mu sync.Mutex
	var seasons []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/tv/7731/season/"); ok {
			mu.Lock()
			seasons = append(seasons, id)
			mu.Unlock()
			fmt.Fprintf(w, `{"season_number": %s, "episodes": [{"id": 7731%s1, "episode_number": 1}, {"id": 7731%s2, "episode_number": 2}]}`, id, id, id)
			return
		}
		fmt.Fprint(w, `{"id": 7731, "seasons": [{"season_number": 1, "episode_count": 2}, {"season_number": 2, "episode_count": 2}, {"season_number": 3, "episode_count": 2}]}`)
	}))
	endpoint, enabled, noCache := reqapi.TMDBAPI.Endpoint, config.Get().SmartEpisodeMatch, config.Args.DisableCache
	reqapi.TMDBAPI.Endpoint, config.Get().SmartEpisodeMatch, config.Args.DisableCache = srv.URL, true, true
	t.Cleanup(func() {
		srv.Close()
		reqapi.TMDBAPI.Endpoint, config.Get().SmartEpisodeMatch, config.Args.DisableCache = endpoint, enabled, noCache
	})

	for n, tc := range []struct {
		files, seasons []string
		linked         []int
	}{
		{[]string{"Show.S02E01E02.mkv"}, []string{"2"}, []int{773121}},
		{[]string{"Show.S01E02.mkv", "Show.S02E01.mkv", "Show.S03E01.mkv"}, []string{"1", "2", "3"}, []int{773112, 773121, 773131}},
	} {
		seasons = nil
		hash := fmt.Sprintf("%040d", n+1)
		btp := &Player{t: &Torrent{infoHash: hash, muHandle: &sync.RWMutex{}}, p: &PlayerParams{ShowID: 7731, Season: 2, Episode: 1}}
		var choices []*CandidateFile
		for i, name := range tc.files {
			choices = append(choices, &CandidateFile{Index: i, Filename: name})
		}
		btp.smartMatch(choices)
		if !slices.Equal(seasons, tc.seasons) {
			t.Errorf("%v: loaded seasons %v, want %v", tc.files, seasons, tc.seasons)
		}
		for _, id := range tc.linked {
			var link database.TorrentAssignItem
			if err := database.GetStormDB().One("TmdbID", id, &link); err != nil || link.InfoHash != hash {
				t.Errorf("%v: episode %d is linked to %q, %v", tc.files, id, link.InfoHash, err)
			}
		}
	}
}
