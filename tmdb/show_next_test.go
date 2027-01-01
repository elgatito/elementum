package tmdb

import (
	"testing"

	"github.com/elgatito/elementum/library/playcount"
)

func TestNextEpisode(t *testing.T) {
	setLanguages(t, "en", "", "")
	const id = 7001
	serveTMDB(t, map[string]string{
		"/tv/7001/season/1 en": `{"season_number": 1, "episodes": [{"episode_number": 1, "name": "a", "overview": "a", "air_date": "2020-01-01"}, {"episode_number": 2, "name": "b", "overview": "b", "air_date": "2020-01-02"}]}`,
		// Numbered through all seasons, and still running
		"/tv/7001/season/2 en": `{"season_number": 2, "episodes": [{"episode_number": 3, "name": "c", "overview": "c", "air_date": "2021-01-01"}, {"episode_number": 4, "name": "d", "overview": "d", "air_date": "2999-01-01"}]}`,
	})
	next := func(want [2]int) {
		t.Helper()
		// Seasons as the user may sort them, with specials and one that is only announced
		show := &Show{Entity: Entity{ID: id}, LastEpisodeToAir: &Episode{SeasonNumber: 2, EpisodeNumber: 3},
			Seasons: SeasonList{{Season: 3}, {Season: 2, EpisodeCount: 2}, nil, {Season: 1, EpisodeCount: 2}, {Season: 0, EpisodeCount: 5}}}
		if season, episode := show.NextEpisode(); [2]int{season, episode} != want {
			t.Errorf("S%02dE%02d, want %v", season, episode, want)
		}
	}
	t.Cleanup(func() {
		playcount.Mu.Lock()
		defer playcount.Mu.Unlock()
		for _, ids := range [][]int{{id, 1}, {id, 2}} {
			delete(playcount.Watched, playcount.Key(playcount.SeasonType, ids...))
		}
		for _, ids := range [][]int{{id, 1, 1}, {id, 1, 2}, {id, 2, 3}} {
			delete(playcount.Watched, playcount.Key(playcount.EpisodeType, ids...))
		}
	})

	next([2]int{1, 1}) // nothing is watched
	playcount.Set(playcount.EpisodeType, true, id, 1, 1)
	next([2]int{1, 2})
	playcount.Set(playcount.SeasonType, true, id, 1)
	playcount.Set(playcount.SeasonType, true, id, 2) // before its episode 3 aired
	next([2]int{2, 3})
	playcount.Set(playcount.EpisodeType, true, id, 2, 3)
	next([2]int{1, 1}) // all are watched

	if season, episode := (&Show{}).NextEpisode(); season != 1 || episode != 1 {
		t.Errorf("without seasons: S%02dE%02d", season, episode)
	}
}
