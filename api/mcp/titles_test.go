package mcpapi

import "testing"

func TestTitleTools(t *testing.T) {
	checkTools(t, []toolCall{
		{"search_titles", `{"query":"matrix & co","type":"movie"}`, []string{"GET /api/search?query=matrix+%26+co&type=movie"}},
		{"search_titles", `{"query":"lost","type":"show","page":2,"limit":5}`, []string{"GET /api/search?limit=5&page=2&query=lost&type=show"}},
		{"discover_titles", `{"media":"movies","title":"dead","year":"2000-","genre":[28,12],"country":["US","FR"],"language":["en"],"cast":[6384],"sort":"rating","page":2}`,
			[]string{"GET /api/search/movies/advanced?cast=6384&country=US&country=FR&genre=28&genre=12&language=en&page=2&sort=rating&title=dead&year=2000-"}},
		{"list_titles", `{"media":"shows","list":"by_genre","genre":18,"year":1999,"limit":5}`, []string{"GET /api/shows/lists/by_genre?genre=18&limit=5&year=1999"}},
		{"list_genres", `{"media":"movies"}`, []string{"GET /api/movies/genres"}},
		{"get_title", `{"media":"shows","tmdb_id":1396}`, []string{"GET /api/shows/1396"}},
		{"get_season", `{"tmdb_id":1396,"season":0}`, []string{"GET /api/shows/1396/seasons/0"}},
		{"search_people", `{"query":"keanu"}`, []string{"GET /api/people?query=keanu"}},
		{"get_person_credits", `{"tmdb_id":6384}`, []string{"GET /api/people/6384/credits"}},
		{"list_library", `{"media":"movies","state":"started","genre":"Action","country":"US","language":"en","sort":"year","order":"asc","page":1}`,
			[]string{"GET /api/library/movies?country=US&genre=Action&language=en&order=asc&page=1&sort=year&state=started"}},
		{"add_to_library", `{"media":"movies","tmdb_id":603}`, []string{"POST /api/library/movies/603"}},
		{"remove_from_library", `{"media":"shows","tmdb_id":1396}`, []string{"DELETE /api/library/shows/1396"}},
		{"set_watched", `{"kind":"movie","tmdb_id":603,"watched":true}`, []string{"POST /api/watched/movie"}},
		{"set_watched", `{"kind":"season","tmdb_id":1396,"season":0,"watched":false}`, []string{"DELETE /api/watched/season"}},
		{"list_tracker", `{"media":"movies","list":"watchlist","limit":10}`, []string{"GET /api/tracker/movies/watchlist?limit=10"}},
		{"set_tracker_listed", `{"media":"movies","list":"watchlist","tmdb_id":603,"listed":true}`, []string{"POST /api/tracker/movies/watchlist/603?listed=true"}},
		{"set_tracker_listed", `{"media":"shows","list":"collection","tmdb_id":1396,"listed":false}`, []string{"DELETE /api/tracker/shows/collection/1396?listed=false"}},
		{"list_next_up", `{"page":2}`, []string{"GET /api/tracker/shows/progress?page=2"}},
	})
}

func TestPersonCredits(t *testing.T) {
	f, s := newClient(t)
	f.answer = `{"movies":[{"title":"A","overview":"long"}],"shows":[{"title":"B","overview":"long"}]}`
	want := `{"movies":[{"title":"A"}],"shows":[{"title":"B"}]}`
	if text, isError := callTool(t, s, "get_person_credits", `{"tmdb_id":1}`); isError || text != want {
		t.Errorf("got %q (error %v)", text, isError)
	}
}
