package api

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/xbmc"
)

// Maps TMDB movie genre ids to slugs for images
var genreSlugs = map[int]string{
	28:    "action",
	10759: "action",
	12:    "adventure",
	16:    "animation",
	35:    "comedy",
	80:    "crime",
	99:    "documentary",
	18:    "drama",
	10761: "education",
	10751: "family",
	14:    "fantasy",
	10769: "foreign",
	36:    "history",
	27:    "horror",
	10762: "kids",
	10402: "music",
	9648:  "mystery",
	10763: "news",
	10764: "reality",
	10749: "romance",
	878:   "scifi",
	10765: "scifi",
	10766: "soap",
	10767: "talk",
	10770: "tv",
	53:    "thriller",
	10752: "war",
	10768: "war",
	37:    "western",
}

// MoviesIndex ...
func MoviesIndex(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	items := xbmc.ListItems{
		{Label: "LOCALIZE[30209]", Path: URLForXBMC("/movies/search"), Thumbnail: config.AddonResource("img", "search.png")},
		{Label: "LOCALIZE[30765]", Path: URLForXBMC("/movies/advanced"), Thumbnail: config.AddonResource("img", "search_advanced.png")},
	}
	items = append(items, trackerMenuItems(movieType)...)
	items = append(items, xbmc.ListItems{
		{Label: "Trakt > LOCALIZE[30290]", Path: URLForXBMC("/movies/trakt/calendars/"), Thumbnail: config.AddonResource("img", "calendar.png"), TraktAuth: true},
		{Label: "Trakt > LOCALIZE[30423]", Path: URLForXBMC("/movies/trakt/recommendations"), Thumbnail: config.AddonResource("img", "recommendations.png"), TraktAuth: true},
		{Label: "Trakt > LOCALIZE[30422]", Path: URLForXBMC("/movies/trakt/toplists"), Thumbnail: config.AddonResource("img", "toplists.png")},
		{Label: "Trakt > LOCALIZE[30246]", Path: URLForXBMC("/movies/trakt/trending"), Thumbnail: config.AddonResource("img", "trending.png")},
		{Label: "Trakt > LOCALIZE[30210]", Path: URLForXBMC("/movies/trakt/popular"), Thumbnail: config.AddonResource("img", "popular.png")},
		{Label: "Trakt > LOCALIZE[30247]", Path: URLForXBMC("/movies/trakt/played"), Thumbnail: config.AddonResource("img", "most_played.png")},
		{Label: "Trakt > LOCALIZE[30248]", Path: URLForXBMC("/movies/trakt/watched"), Thumbnail: config.AddonResource("img", "most_watched.png")},
		{Label: "Trakt > LOCALIZE[30249]", Path: URLForXBMC("/movies/trakt/collected"), Thumbnail: config.AddonResource("img", "most_collected.png")},
		{Label: "Trakt > LOCALIZE[30250]", Path: URLForXBMC("/movies/trakt/anticipated"), Thumbnail: config.AddonResource("img", "most_anticipated.png")},
		{Label: "Trakt > LOCALIZE[30251]", Path: URLForXBMC("/movies/trakt/boxoffice"), Thumbnail: config.AddonResource("img", "box_office.png")},

		{Label: "TMDB > LOCALIZE[30210]", Path: URLForXBMC("/movies/popular"), Thumbnail: config.AddonResource("img", "popular.png")},
		{Label: "TMDB > LOCALIZE[30211]", Path: URLForXBMC("/movies/top"), Thumbnail: config.AddonResource("img", "top_rated.png")},
		{Label: "TMDB > LOCALIZE[30212]", Path: URLForXBMC("/movies/mostvoted"), Thumbnail: config.AddonResource("img", "most_voted.png")},
		{Label: "TMDB > LOCALIZE[30236]", Path: URLForXBMC("/movies/recent"), Thumbnail: config.AddonResource("img", "clock.png")},
		{Label: "TMDB > LOCALIZE[30811]", Path: URLForXBMC("/movies/random"), Thumbnail: config.AddonResource("img", "random.png")},
		{Label: "TMDB > LOCALIZE[30812]", Path: URLForXBMC("/movies/people"), Thumbnail: config.AddonResource("img", "people.png")},
		{Label: "Trakt > LOCALIZE[30213]", Path: URLForXBMC("/movies/imdb250"), Thumbnail: config.AddonResource("img", "imdb.png")},
		{Label: "TMDB > LOCALIZE[30289]", Path: URLForXBMC("/movies/genres"), Thumbnail: config.AddonResource("img", "genres.png")},
		{Label: "TMDB > LOCALIZE[30373]", Path: URLForXBMC("/movies/languages"), Thumbnail: config.AddonResource("img", "languages.png")},
		{Label: "TMDB > LOCALIZE[30374]", Path: URLForXBMC("/movies/countries"), Thumbnail: config.AddonResource("img", "countries.png")},

		{Label: "Trakt > LOCALIZE[30361]", Path: URLForXBMC("/movies/trakt/history"), Thumbnail: config.AddonResource("img", "history_watched.png"), TraktAuth: true},

		{Label: "LOCALIZE[30517]", Path: URLForXBMC("/movies/library"), Thumbnail: config.AddonResource("img", "library.png")},
		{Label: "LOCALIZE[30687]", Path: URLForXBMC("/movies/elementum_library"), Thumbnail: config.AddonResource("img", "library_elementum.png")},
	}...)
	for _, item := range items {
		item.ContextMenu = append([][]string{runPlugin("30142", "/setviewmode/menus_movies")}, item.ContextMenu...)
	}
	items = slices.Insert(items, 1, MovieMenu.listItems("movie")...)

	ctx.JSON(200, xbmc.NewViewFor(ctx, "menus_movies", filterListItems(items)))
}

// MovieLibrary ...
func MovieLibrary(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	ids, err := xbmcHost.ElementumMovies()
	if err != nil {
		return
	}
	showMovies(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Movie, int) {
		return tmdb.MoviesByID(pageIDs(ids, page, perPage), language, opts...), len(ids)
	})
}

// MovieElementumLibrary ...
func MovieElementumLibrary(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	renderLibrary(ctx, "movies", library.ActiveIDs(library.MovieType), func(ids []int) []*tmdb.Movie {
		return tmdb.GetMovies(ids, config.Get().Language)
	}, movieItem(ctx))
}

// TopTraktLists ...
func TopTraktLists(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	pageParam := ctx.DefaultQuery("page", "1")
	page, _ := strconv.Atoi(pageParam)

	items := xbmc.ListItems{}
	lists, hasNextPage := trakt.TopLists(pageParam)
	for _, list := range lists {
		if list == nil || list.List == nil || list.List.User == nil {
			continue
		}

		link := URLForXBMC("/movies/trakt/lists/%s/%d", list.List.User.Ids.Slug, list.List.IDs.Trakt)
		items = append(items, &xbmc.ListItem{
			Label:       list.List.Name,
			Path:        link,
			Thumbnail:   config.AddonResource("img", "lists.png"),
			ContextMenu: [][]string{MovieMenu.switchAction("movie", list.List.Name, link)},
		})
	}
	if hasNextPage {
		items = append(items, nextPageItem(ctx, page))
	}

	ctx.JSON(200, xbmc.NewViewFor(ctx, "menus_movies", filterListItems(items)))
}

// CalendarMovies ...
func CalendarMovies(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	items := xbmc.ListItems{
		{Label: "LOCALIZE[30291]", Path: URLForXBMC("/movies/trakt/calendars/movies"), Thumbnail: config.AddonResource("img", "calendar_movies.png")},
		{Label: "LOCALIZE[30292]", Path: URLForXBMC("/movies/trakt/calendars/releases"), Thumbnail: config.AddonResource("img", "calendar_releases.png")},
		{Label: "LOCALIZE[30293]", Path: URLForXBMC("/movies/trakt/calendars/allmovies"), Thumbnail: config.AddonResource("img", "calendar_movies.png")},
		{Label: "LOCALIZE[30294]", Path: URLForXBMC("/movies/trakt/calendars/allreleases"), Thumbnail: config.AddonResource("img", "calendar_releases.png")},
	}
	ctx.JSON(200, xbmc.NewViewFor(ctx, "menus_movies", filterListItems(items)))
}

func renderMovies(ctx *gin.Context, movies []*tmdb.Movie, page int, total int) {
	defer perf.ScopeTimer()()

	renderTMDB(ctx, "movies", movies, page, total, movieItem(ctx))
}

func movieItem(ctx *gin.Context) func(*tmdb.Movie) *xbmc.ListItem {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	return func(movie *tmdb.Movie) *xbmc.ListItem {
		item := movie.ToListItem()
		return setMovieItem(xbmcHost, item, movie.ID, item.Info.Year)
	}
}

// renderTMDB answers a page of a TMDB list; entries has only that page.
func renderTMDB[T any](ctx *gin.Context, view string, entries []*T, page, total int, toItem func(*T) *xbmc.ListItem) {
	items := listItems(entries, toItem)
	if page > 0 && page*config.Get().ResultsPerPage < total {
		items = append(items, nextPageItem(ctx, page))
	}
	ctx.JSON(200, xbmc.NewViewFor(ctx, view, items))
}

// renderLibrary answers the whole Elementum library, sorted by name. It gets a part at a time: the details of an item are
// big, and a device can have little memory.
func renderLibrary[T any](ctx *gin.Context, view string, ids []int, get func(ids []int) []*T, toItem func(*T) *xbmc.ListItem) {
	items := xbmc.ListItems{}
	for part := range slices.Chunk(ids, 100) {
		items = append(items, listItems(get(part), toItem)...)
	}
	slices.SortFunc(items, func(a, b *xbmc.ListItem) int {
		return cmp.Compare(a.Label, b.Label)
	})
	ctx.JSON(200, xbmc.NewViewFor(ctx, view, items))
}

// setMovieItemProgress saves the resume point in the Kodi that shows the item, it can be a remote one.
func setMovieItemProgress(xbmcHost *xbmc.XBMCHost, path string, movieID int) {
	if lm := uid.GetMovieByTMDB(movieID); lm != nil {
		setItemProgress(xbmcHost, path, lm.Resume)
	}
}

// setEpisodeItemProgress is setMovieItemProgress for an episode.
func setEpisodeItemProgress(xbmcHost *xbmc.XBMCHost, path string, showID, seasonNumber, episodeNumber int) {
	if ls := uid.GetShowByTMDB(showID); ls != nil {
		if le := ls.GetEpisode(seasonNumber, episodeNumber); le != nil {
			setItemProgress(xbmcHost, path, le.Resume)
		}
	}
}

func setItemProgress(xbmcHost *xbmc.XBMCHost, path string, resume *uid.Resume) {
	if xbmcHost != nil && resume != nil && resume.Position > 0 {
		log.Debugf("SetFileProgress: %s %d %d", path, int(resume.Position), int(resume.Total))
		xbmcHost.SetFileProgress(path, int(resume.Position), int(resume.Total))
	}
}

// PopularMovies ...
func PopularMovies(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	filters := discoverFilters(ctx)
	showMovies(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Movie, int) {
		return tmdb.PopularMovies(filters, language, page, perPage, opts...)
	})
}

// RecentMovies ...
func RecentMovies(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	filters := discoverFilters(ctx)
	showMovies(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Movie, int) {
		return tmdb.RecentMovies(filters, language, page, perPage, opts...)
	})
}

// TopRatedMovies ...
func TopRatedMovies(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	showMovies(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Movie, int) {
		return tmdb.TopRatedMovies("", language, page, perPage, opts...)
	})
}

// IMDBTop250 ...
func IMDBTop250(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	showMovies(ctx, trakt.IMDBTop250)
}

// MoviesMostVoted ...
func MoviesMostVoted(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	showMovies(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Movie, int) {
		return tmdb.MostVotedMovies("", language, page, perPage, opts...)
	})
}

// RandomMovies shows a shuffled random page of popular movies, a new one on every visit
func RandomMovies(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	movies, _ := tmdb.RandomMovies(config.Get().Language, config.Get().ResultsPerPage)
	renderMovies(ctx, movies, -1, len(movies))
}

// PopularPeople lists TMDB popular people, each opening their movies or shows
func PopularPeople(mediaType string) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		page, _ := strconv.Atoi(ctx.DefaultQuery("page", "1"))
		people, totalPages := tmdb.PopularPeople(config.Get().Language, page)

		items := xbmc.ListItems{}
		for _, p := range people {
			thumb := tmdb.ImageURL(p.ProfilePath, "w500")
			path := URLForXBMC("/shows/person/%d", p.ID)
			if mediaType == "movies" {
				path = URLQuery(URLForXBMC("/movies/advanced/results"), "cast", fmt.Sprintf("%d:%s", p.ID, p.Name))
			}
			items = append(items, &xbmc.ListItem{
				Label:     p.Name,
				Path:      path,
				Thumbnail: thumb,
				Art:       &xbmc.ListItemArt{Thumbnail: thumb, Poster: thumb},
			})
		}
		if page < totalPages {
			items = append(items, nextPageItem(ctx, page))
		}

		view := "menus_movies"
		if mediaType == "shows" {
			view = "menus_tvshows"
		}
		ctx.JSON(200, xbmc.NewViewFor(ctx, view, filterListItems(items)))
	}
}

// SearchMovies ...
func SearchMovies(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	query := ctx.Query("q")
	keyboard := ctx.Query("keyboard")
	historyType := "movies"

	if len(query) == 0 {
		searchHistoryProcess(ctx, historyType, keyboard)
		return
	}

	// Update query last use date to show it on the top
	database.GetStorm().AddSearchHistory(historyType, query)

	showMovies(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Movie, int) {
		return tmdb.SearchMovies(query, language, page, perPage, opts...)
	})
}

func movieLinks(xbmcHost *xbmc.XBMCHost, callbackHost string, movie *tmdb.Movie) []*bittorrent.TorrentFile {
	log.Infof("Searching links for %s (TMDB %d)", movie.GetTitle(), movie.ID)

	searchers := providers.GetMovieSearchers(xbmcHost, callbackHost)
	if len(searchers) == 0 {
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30204]")
		return nil
	}

	return providers.SearchMovie(xbmcHost, searchers, movie)
}

// MovieRun plays or downloads a movie. action is play, links, forceplay, forcelinks or download; the settings decide for
// an empty one.
func MovieRun(action string, s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		tmdbID := ctx.Params.ByName("tmdbId")
		movie := tmdb.GetMovieByID(tmdbID, config.Get().Language)
		if movie == nil {
			return
		}

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost == nil {
			return
		}

		linkSearch{
			title:    movie.GetSearchTitle(),
			query:    movie.GetTitle(),
			id:       tmdbID,
			cacheKey: tmdbID,
			existing: s.HasTorrentByID(movie.ID),
			params:   []string{"tmdb", tmdbID, "type", "movie"},
			search: func() []*bittorrent.TorrentFile {
				return movieLinks(xbmcHost, providers.CallbackHost(ctx, xbmcHost), movie)
			},
		}.runMedia(ctx, xbmcHost, detectPlayAction(action, movieType))
	}
}
