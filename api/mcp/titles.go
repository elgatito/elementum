package mcpapi

import (
	"context"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type paging struct {
	Page  int `json:"page,omitempty" jsonschema:"from 1"`
	Limit int `json:"limit,omitempty" jsonschema:"page size, 1-100"`
}

type searchTitlesArgs struct {
	Query string    `json:"query" jsonschema:"title or part of it"`
	Type  titleType `json:"type"`
	paging
}

type discoverTitlesArgs struct {
	Media    mediaKind      `json:"media"`
	Title    string         `json:"title,omitempty" jsonschema:"part of the title; only the first 100 matches are filtered"`
	Year     string         `json:"year,omitempty" jsonschema:"2010, 2000-2010, 2010- or -2010"`
	Genre    []int          `json:"genre,omitempty" jsonschema:"genre ids from list_genres, all must match"`
	Country  []countryCode  `json:"country,omitempty" jsonschema:"like US, any matches"`
	Language []languageCode `json:"language,omitempty" jsonschema:"original language like en, any matches"`
	Cast     []int          `json:"cast,omitempty" jsonschema:"person ids from search_people, all must match; movies only"`
	Sort     searchSort     `json:"sort,omitempty"`
	paging
}

type listTitlesArgs struct {
	Media mediaKind `json:"media"`
	List  listName  `json:"list"`
	Genre int       `json:"genre,omitempty" jsonschema:"genre id from list_genres"`
	Year  int       `json:"year,omitempty"`
	paging
}

type mediaArgs struct {
	Media mediaKind `json:"media"`
}

type titleArgs struct {
	Media  mediaKind `json:"media"`
	TMDBID int       `json:"tmdb_id"`
}

type seasonArgs struct {
	TMDBID int `json:"tmdb_id" jsonschema:"the show's"`
	Season int `json:"season" jsonschema:"0 is specials"`
}

type searchPeopleArgs struct {
	Query string `json:"query" jsonschema:"name or part of it"`
}

type personArgs struct {
	TMDBID int `json:"tmdb_id" jsonschema:"the person's, from search_people"`
}

type listLibraryArgs struct {
	Media    mediaKind    `json:"media"`
	State    libraryState `json:"state,omitempty"`
	Genre    string       `json:"genre,omitempty" jsonschema:"genre name, not id, as list_genres gives it"`
	Country  countryCode  `json:"country,omitempty" jsonschema:"like US"`
	Language languageCode `json:"language,omitempty" jsonschema:"original language like en"`
	Sort     librarySort  `json:"sort,omitempty" jsonschema:"watched is the tracker's last watched date"`
	Order    sortOrder    `json:"order,omitempty" jsonschema:"default: asc for title, else desc"`
	paging
}

type setWatchedArgs struct {
	Kind    watchedKind `json:"kind"`
	TMDBID  int         `json:"tmdb_id" jsonschema:"the movie's or the show's"`
	Season  int         `json:"season,omitempty" jsonschema:"needed for season and episode; 0 is specials"`
	Episode int         `json:"episode,omitempty" jsonschema:"needed for episode"`
	Watched bool        `json:"watched"`
}

type listTrackerArgs struct {
	Media mediaKind   `json:"media"`
	List  trackerList `json:"list"`
	paging
}

type setTrackerListedArgs struct {
	Media  mediaKind   `json:"media"`
	List   trackerList `json:"list"`
	TMDBID int         `json:"tmdb_id"`
	Listed bool        `json:"listed" jsonschema:"true adds, false removes"`
}

// method is for a tool with a boolean that adds or removes.
func method(on bool) string {
	if on {
		return "POST "
	}
	return "DELETE "
}

func titleTools(s *server) {
	add(s, &mcp.Tool{Name: "search_titles", Annotations: readOnly(),
		Description: "Search movies or shows by name. Use it to get the TMDB id of a known title; returns one page and total_pages.",
	}, route[searchTitlesArgs]("GET /search"))
	handle(s, &mcp.Tool{Name: "discover_titles", Annotations: readOnly(),
		Description: "Find movies or shows that match all the given filters. Use it for requests like \"90s French thrillers\"; " +
			"sort defaults to popularity.",
	}, func(ctx context.Context, in discoverTitlesArgs, args map[string]any) (any, error) {
		if in.Media == "shows" && len(in.Cast) > 0 {
			return nil, errors.New("cast filters only movies; for shows use get_person_credits") // the API ignores it
		}
		return s.call(ctx, "GET /search/{media}/advanced", args, nil)
	})
	add(s, &mcp.Tool{Name: "list_titles", Annotations: readOnly(),
		Description: "Ready-made TMDB charts of movies or shows. by_genre needs genre, and year works only with it. " +
			"now_playing, upcoming and imdb_top250 are movies only, on_the_air is shows only; random gives other titles on each call.",
	}, route[listTitlesArgs]("GET /{media}/lists/{list}"))
	add(s, &mcp.Tool{Name: "list_genres", Annotations: readOnly(),
		Description: "Genre ids and names of movies or of shows; the two sets differ.",
	}, route[mediaArgs]("GET /{media}/genres"))
	add(s, &mcp.Tool{Name: "get_title", Annotations: readOnly(),
		Description: "Details of a movie or show, with its library and watched state. A show lists its seasons; use get_season for episodes.",
	}, route[titleArgs]("GET /{media}/{tmdb_id}"))
	add(s, &mcp.Tool{Name: "get_season", Annotations: readOnly(),
		Description: "Episodes of a show's season, with watched state and resume position when known.",
	}, route[seasonArgs]("GET /shows/{tmdb_id}/seasons/{season}"))
	add(s, &mcp.Tool{Name: "search_people", Annotations: readOnly(),
		Description: "Find actors, directors and other people by name, most popular first, to get their ids.",
	}, route[searchPeopleArgs]("GET /people"))
	handle(s, &mcp.Tool{Name: "get_person_credits", Annotations: readOnly(),
		Description: "All movies and shows a person acted in or worked on, most popular first, without overviews.",
	}, func(ctx context.Context, _ personArgs, args map[string]any) (any, error) {
		v, err := s.call(ctx, "GET /people/{tmdb_id}/credits", args, nil)
		m, _ := v.(map[string]any)
		for _, kind := range []string{"movies", "shows"} {
			items, _ := m[kind].([]any)
			for _, item := range items {
				if item, ok := item.(map[string]any); ok {
					delete(item, "overview") // an actor can have hundreds
				}
			}
		}
		return v, err
	})
	add(s, &mcp.Tool{Name: "list_library", Annotations: readOnly(),
		Description: "Movies or shows in Elementum's library. State started means partly watched, and for shows needs a linked tracker.",
	}, route[listLibraryArgs]("GET /library/{media}"))
	add(s, &mcp.Tool{Name: "add_to_library", Annotations: changing(),
		Description: "Add a movie or show to Elementum's library; it downloads nothing. " +
			"Depending on settings it is also added on the linked tracker.",
	}, route[titleArgs]("POST /library/{media}/{tmdb_id}"))
	add(s, &mcp.Tool{Name: "remove_from_library", Annotations: destructive(),
		Description: "Remove a movie or show from Elementum's library, deleting its library folder (.strm files), not torrents or downloads. " +
			"Depending on settings it is also removed on the linked tracker. Answers done even if it was not in the library.",
	}, route[titleArgs]("DELETE /library/{media}/{tmdb_id}"))
	handle(s, &mcp.Tool{Name: "set_watched", Annotations: changing(),
		Description: "Mark a movie, show, season or episode watched or unwatched, in Elementum and on the linked tracker.",
	}, func(ctx context.Context, in setWatchedArgs, args map[string]any) (any, error) {
		delete(args, "kind")
		delete(args, "watched")
		return s.call(ctx, method(in.Watched)+"/watched/"+string(in.Kind), nil, args)
	})
	add(s, &mcp.Tool{Name: "list_tracker", Annotations: readOnly(),
		Description: "The watchlist or collection of the tracker account (Trakt, Simkl, ...) linked in Elementum; fails if none is linked.",
	}, route[listTrackerArgs]("GET /tracker/{media}/{list}"))
	add(s, &mcp.Tool{Name: "set_tracker_listed", Annotations: changing(),
		Description: "Add or remove a movie or show on the linked tracker's watchlist or collection; fails if no tracker is linked.",
	}, func(in setTrackerListedArgs) string {
		return method(in.Listed) + "/tracker/{media}/{list}/{tmdb_id}"
	})
	add(s, &mcp.Tool{Name: "list_next_up", Annotations: readOnly(),
		Description: "The next episode to watch of each show in progress, from the linked tracker; fails if none is linked.",
	}, route[paging]("GET /tracker/shows/progress"))
}
