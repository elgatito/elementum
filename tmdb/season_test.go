package tmdb

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util/reqapi"
)

// serveTMDB answers with answers by "path language" and returns a function giving the requests made so far.
func serveTMDB(t *testing.T, answers map[string]string) func() []string {
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path + " " + r.URL.Query().Get("language")
		mu.Lock()
		requests = append(requests, key)
		mu.Unlock()
		if answer, ok := answers[key]; ok {
			fmt.Fprint(w, answer)
		} else {
			http.NotFound(w, r)
		}
	}))
	old := reqapi.TMDBAPI.Endpoint
	reqapi.TMDBAPI.Endpoint = srv.URL
	t.Cleanup(func() { reqapi.TMDBAPI.Endpoint = old; srv.Close() })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		slices.Sort(requests)
		return slices.Clone(requests)
	}
}

func TestSeasonFillsMissingTexts(t *testing.T) {
	setLanguages(t, "ru", "de", "RU")
	config.Get().ShowUnairedEpisodes = false
	// TMDB can number episodes through all seasons, so they are matched by number and not by place
	requests := serveTMDB(t, map[string]string{
		"/tv/1/season/2 ru": `{"season_number": 2, "episodes": [
			{"episode_number": 100, "name": "ru100", "overview": "ru", "air_date": "2020-01-01"},
			{"episode_number": 101, "name": "ru101", "air_date": "2020-01-02"},
			{"episode_number": 102, "air_date": "2020-01-03"},
			{"episode_number": 103, "name": "ru103", "air_date": "2020-01-04"},
			{"episode_number": 104, "name": "ru104", "air_date": "2020-01-05"},
			{"episode_number": 105, "name": "ru105", "air_date": "2999-01-01"}]}`,
		"/tv/1/season/2 de": `{"season_number": 2, "episodes": [{"episode_number": 101, "name": "de101", "overview": "de"}]}`,
		"/tv/1/season/2 en": `{"season_number": 2, "episodes": [{"episode_number": 101, "overview": "en"}, {"episode_number": 102, "name": "en102", "overview": "en"}]}`,
		"/tv/1 ru":          `{"id": 1, "original_language": "ja"}`,
		"/tv/1/season/2 ja": `{"season_number": 2, "episodes": [{"episode_number": 103, "name": "ja103", "overview": "ja"}]}`,
	})
	season := GetSeason(1, 2, "ru", true)
	var got []string
	for _, e := range season.Episodes {
		got = append(got, e.Name+" "+e.Overview)
	}
	if want := []string{"ru100 ru", "ru101 de", "en102 en", "ru103 ja", "ru104 ", "ru105 "}; !slices.Equal(got, want) {
		t.Errorf("episodes %q, want %q", got, want)
	}
	want := []string{"/tv/1 ru", "/tv/1/season/2 de", "/tv/1/season/2 en", "/tv/1/season/2 ja", "/tv/1/season/2 ru"}
	if r := requests(); !slices.Equal(r, want) {
		t.Errorf("requests %q, want %q", r, want)
	}
}

func TestSeasonAsksOnlyWhenTextsAreMissing(t *testing.T) {
	setLanguages(t, "ru", "en", "RU")
	config.Get().ShowUnairedEpisodes = false
	requests := serveTMDB(t, map[string]string{
		"/tv/1/season/1 ru": `{"episodes": [{"episode_number": 1, "name": "a", "overview": "b", "air_date": "2020-01-01"}, {"episode_number": 2, "air_date": ""}]}`,
	})
	if s := GetSeason(1, 1, "ru", true); s == nil || s.EpisodeCount != 2 {
		t.Fatalf("season %+v", s)
	}
	if r := requests(); len(r) != 1 {
		t.Errorf("requests %q", r)
	}
	if s := GetSeason(1, 9, "ru", true); s != nil {
		t.Errorf("a season TMDB does not have: %+v", s)
	}
}

// The season has its episodes, so a list asks only for the one without a text or that TMDB does not have in the season.
func TestListedEpisodeWithShow(t *testing.T) {
	setLanguages(t, "ru", "", "RU")
	requests := serveTMDB(t, map[string]string{
		"/tv/21 ru": `{"id": 21, "name": "show"}`,
		"/tv/21/season/1 ru": `{"season_number": 1, "episodes": [
			{"episode_number": 1, "name": "one", "overview": "text"},
			{"episode_number": 2, "name": "two"},
			{"episode_number": 3, "name": "three"}]}`,
		"/tv/21/season/1/episode/2 ru": `{"episode_number": 2, "name": "two", "translations": {"translations": []}}`,
		"/tv/21/season/2/episode/1 ru": `{"episode_number": 1, "name": "next"}`,
	})
	for _, tc := range []struct {
		season, episode int
		name            string
		asked           bool // for the episode
	}{
		{1, 1, "one", false},
		{1, 2, "two", true},
		{1, 3, "three", true}, // TMDB fails, and the season has at least the name
		{2, 1, "next", true},  // no season
		{1, 4, "", true},
	} {
		show, season, episode := ListedEpisodeWithShow(21, tc.season, tc.episode, "ru")
		if show == nil || show.Name != "show" || (season == nil) != (tc.season == 2) {
			t.Fatalf("S%dE%d: show %v, season %v", tc.season, tc.episode, show, season)
		}
		name := ""
		if episode != nil {
			name = episode.Name
		}
		asked := slices.Contains(requests(), fmt.Sprintf("/tv/21/season/%d/episode/%d ru", tc.season, tc.episode))
		if name != tc.name || asked != tc.asked {
			t.Errorf("S%dE%d: %q, asked for the episode %v; want %q, %v", tc.season, tc.episode, name, asked, tc.name, tc.asked)
		}
	}
}

func TestCountEpisodes(t *testing.T) {
	setLanguages(t, "ru", "en", "RU")
	c := config.Get()
	c.ShowUnairedEpisodes, c.ShowSeasonsSpecials = false, true
	requests := serveTMDB(t, map[string]string{
		"/tv/1/season/0 ru": `{"season_number": 0, "episodes": [{"episode_number": 1, "air_date": "2020-01-01"}, {"episode_number": 2, "air_date": "2999-01-01"}, {"episode_number": 3}]}`,
	})
	show := func() *Show {
		return &Show{
			Entity:           Entity{ID: 1},
			LastEpisodeToAir: &Episode{SeasonNumber: 2, EpisodeNumber: 4},
			Seasons: SeasonList{
				{Season: 0, EpisodeCount: 3, AirDate: "2020-01-01"}, nil,
				{Season: 1, EpisodeCount: 10, AirDate: "2020-01-01"},
				{Season: 2, EpisodeCount: 8, AirDate: "2021-01-01"},
				{Season: 3, EpisodeCount: 6, AirDate: time.Now().AddDate(1, 0, 0).Format(time.DateOnly)},
				{Season: 4, EpisodeCount: 5}, // TMDB does not give this one
			},
		}
	}
	// one special, the first season, four episodes of the current one, and the whole season nothing is known about
	s := show()
	if n := s.CountEpisodesNumber(); n != 1+10+4+0+5 {
		t.Errorf("%d episodes", n)
	}
	if r := requests(); !slices.Equal(r, []string{"/tv/1/season/0 ru", "/tv/1/season/4 ru"}) {
		t.Errorf("requests %q: a season of the next year needs none", r)
	}
	if s.Seasons[5] == nil || s.Seasons[5].EpisodeCount != 5 {
		t.Errorf("a season that failed to load is lost: %+v", s.Seasons[5])
	}

	c.ShowSeasonsSpecials = false
	if n := show().CountEpisodesNumber(); n != 10+4+5 {
		t.Errorf("%d episodes without specials", n)
	}
	c.ShowUnairedEpisodes = true
	if n := show().CountEpisodesNumber(); n != 10+8+6+5 {
		t.Errorf("%d episodes with unaired", n)
	}
	if strings.Count(strings.Join(requests(), " "), "season/3") != 0 {
		t.Error("asked for a season that has to be counted whole")
	}
}
