package trakt

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"

	"github.com/anacrolix/missinggo/perf"
	"github.com/jmcvetta/napping"
)

// GetMovie ...
func GetMovie(ID string) (movie *Movie) {
	defer perf.ScopeTimer()()

	req := reqapi.Request{
		API:    reqapi.TraktAPI,
		URL:    fmt.Sprintf("movies/%s", ID),
		Header: GetAvailableHeader(),
		Params: napping.Params{
			"extended": "full",
		}.AsUrlValues(),
		Result:      &movie,
		Description: "trakt movie",

		Cache:       true,
		CacheExpire: cache.CacheExpireLong,
	}

	if err := req.Do(); err != nil {
		log.Error(err)
		ui.Toast(fmt.Sprintf("Failed getting Trakt movie (%s), check your logs.", ID))
		return
	}

	return
}

// GetMovieByTMDB ...
func GetMovieByTMDB(tmdbID string) (movie *Movie) {
	defer perf.ScopeTimer()()

	var results MovieSearchResults
	req := reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         fmt.Sprintf("search/tmdb/%s?type=movie", tmdbID),
		Header:      GetAvailableHeader(),
		Params:      napping.Params{}.AsUrlValues(),
		Result:      &results,
		Description: "trakt movie by tmdb",

		Cache:       true,
		CacheExpire: cache.CacheExpireLong,
	}

	if err := req.Do(); err != nil {
		log.Error(err)
		ui.Toast("Failed getting Trakt movie using TMDB ID, check your logs.")
		return
	}

	if len(results) > 0 && results[0].Movie != nil {
		movie = results[0].Movie
	}
	return
}

// SearchMovies ...
func SearchMovies(query string, page string) (movies []*Movies, err error) {
	defer perf.ScopeTimer()()

	req := &reqapi.Request{
		API:    reqapi.TraktAPI,
		URL:    "search",
		Header: GetAvailableHeader(),
		Params: napping.Params{
			"page":     page,
			"limit":    strconv.Itoa(config.Get().ResultsPerPage),
			"query":    query,
			"extended": "full",
		}.AsUrlValues(),
		Result:      &movies,
		Description: "movie search",
	}

	if err = req.Do(); err != nil {
		return
	}

	// TODO use response headers for pagination limits:
	// X-Pagination-Page-Count:10
	// X-Pagination-Item-Count:100

	return
}

// TopMovies reads a Trakt movie chart; perPage is the page size, and a page below -1 fetches -page items from page 1.
func TopMovies(topCategory string, page string, perPage int) (movies []*Movies, total int, err error) {
	defer perf.ScopeTimer()()

	endPoint := "movies/" + topCategory
	if topCategory == "recommendations" {
		endPoint = topCategory + "/movies"
	}

	resultsPerPage := perPage
	limit := resultsPerPage
	pageInt, err := strconv.Atoi(page)
	if err != nil {
		return
	}
	if pageInt < -1 {
		resultsPerPage = pageInt * -1
		limit = pageInt * -1
		page = "1"
		pageInt = 1
	}
	page = strconv.Itoa((pageInt-1)*resultsPerPage/limit + 1)

	var movieList []*Movie
	req := &reqapi.Request{
		API:    reqapi.TraktAPI,
		URL:    endPoint,
		Header: GetAvailableHeader(),
		Params: napping.Params{
			"page":     page,
			"limit":    strconv.Itoa(limit),
			"extended": "full",
		}.AsUrlValues(),
		Result:      &movies,
		Description: "list movies",

		Cache:       true,
		CacheExpire: cache.CacheExpireMedium,
		CacheStale:  cache.CacheStaleKeep,
		AllowStale:  true,
	}

	if topCategory == "popular" || topCategory == "recommendations" {
		req.Result = &movieList
	}

	if err = req.Do(); err != nil {
		return movies, 0, err
	}

	if topCategory == "popular" || topCategory == "recommendations" {
		movieListing := make([]*Movies, 0)
		for _, movie := range movieList {
			movieItem := Movies{
				Movie: movie,
			}
			movieListing = append(movieListing, &movieItem)
		}
		movies = movieListing
	}

	pagination := getPagination(req.ResponseHeader)
	total = pagination.ItemCount
	if err != nil {
		log.Warning(err)
	}

	return
}

// PreviousWatchlistMovies ...
func PreviousWatchlistMovies() ([]*Movies, error) {
	return previousCached[*Movies](cache.TraktMoviesWatchlistKey)
}

// WatchlistMovies ...
func WatchlistMovies(isUpdateNeeded bool) (movies []*Movies, err error) {
	if err := Authorized(); err != nil {
		return movies, err
	}

	defer perf.ScopeTimer()()

	cacheStore := cache.NewDBStore()

	if !isUpdateNeeded {
		if err := cacheStore.Get(cache.TraktMoviesWatchlistKey, &movies); err == nil {
			return movies, nil
		}
	}

	watchlist, err := PaginatedRequest[*WatchlistMovie](
		"sync/watchlist/movies",
		napping.Params{
			"limit":    strconv.Itoa(250),
			"extended": "full",
		},
		true,
		isUpdateNeeded,
		false,
		cache.TraktMoviesWatchlistExpire,
	)

	log.Debugf("%d movies retrieved from Trakt", len(watchlist))

	slices.SortFunc(watchlist, func(a, b *WatchlistMovie) int {
		return b.ListedAt.Compare(a.ListedAt)
	})

	movies = make([]*Movies, 0, len(watchlist))
	for _, movie := range watchlist {
		movieItem := Movies{
			Movie: movie.Movie,
		}
		movies = append(movies, &movieItem)
	}

	if err != nil {
		defer cacheStore.Set(cache.TraktMoviesWatchlistKey, &movies, cache.TraktMoviesWatchlistExpire)
	}
	return
}

// PreviousCollectionMovies ...
func PreviousCollectionMovies() ([]*Movies, error) {
	return previousCached[*Movies](cache.TraktMoviesCollectionKey)
}

// CollectionMovies ...
func CollectionMovies(isUpdateNeeded bool) (movies []*Movies, err error) {
	if errAuth := Authorized(); errAuth != nil {
		return movies, errAuth
	}

	defer perf.ScopeTimer()()

	cacheStore := cache.NewDBStore()

	if !isUpdateNeeded {
		if err := cacheStore.Get(cache.TraktMoviesCollectionKey, &movies); err == nil {
			return movies, nil
		}
	}

	collection, err := PaginatedRequest[*CollectionMovie](
		"sync/collection/movies",
		napping.Params{
			"limit":    strconv.Itoa(250),
			"extended": "full",
		},
		true,
		isUpdateNeeded,
		false,
		cache.TraktMoviesCollectionExpire,
	)

	log.Debugf("%d movies retrieved from Trakt", len(collection))

	slices.SortFunc(collection, func(a, b *CollectionMovie) int {
		return b.CollectedAt.Compare(a.CollectedAt)
	})

	movies = make([]*Movies, 0, len(collection))
	for _, movie := range collection {
		movieItem := Movies{
			Movie: movie.Movie,
		}
		movies = append(movies, &movieItem)
	}

	if err != nil {
		defer cacheStore.Set(cache.TraktMoviesCollectionKey, &movies, cache.TraktMoviesCollectionExpire)
	}
	return movies, err
}

// Userlists ...
func Userlists() (lists []*List, err error) {
	defer perf.ScopeTimer()()

	traktUsername := config.Get().TraktUsername
	if traktUsername == "" || config.Get().TraktToken == "" || !config.Get().TraktAuthorized {
		return nil, tracker.ErrNotAuthorized
	}
	endPoint := fmt.Sprintf("users/%s/lists", traktUsername)

	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         endPoint,
		Header:      GetAvailableHeader(),
		Params:      napping.Params{}.AsUrlValues(),
		Result:      &lists,
		Description: "user list movies",
	}

	if err = req.Do(); err != nil {
		return nil, err
	}

	slices.SortFunc(lists, func(a, b *List) int {
		return cmp.Compare(a.Name, b.Name)
	})

	return lists, nil
}

// Likedlists ...
func Likedlists() (lists []*List) {
	defer perf.ScopeTimer()()

	traktUsername := config.Get().TraktUsername
	if traktUsername == "" || config.Get().TraktToken == "" {
		ui.Toast("LOCALIZE[30149]")
		return lists
	}

	inputLists := []*ListContainer{}
	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         "users/likes/lists",
		Header:      GetAvailableHeader(),
		Params:      napping.Params{}.AsUrlValues(),
		Result:      &inputLists,
		Description: "user list likes",
	}

	if err := req.Do(); err != nil {
		ui.Toast(err.Error())
		log.Error(err)
		return lists
	}

	for _, l := range inputLists {
		lists = append(lists, l.List)
	}

	slices.SortFunc(lists, func(a, b *List) int {
		return cmp.Compare(a.Name, b.Name)
	})

	return lists
}

// TopLists ...
func TopLists(page string) (lists []*ListContainer, hasNext bool) {
	defer perf.ScopeTimer()()

	pageInt, _ := strconv.Atoi(page)

	req := &reqapi.Request{
		API:    reqapi.TraktAPI,
		URL:    "lists/popular",
		Header: GetAvailableHeader(),
		Params: napping.Params{
			"page":  page,
			"limit": strconv.Itoa(ListsPerPage),
		}.AsUrlValues(),
		Result:      &lists,
		Description: "popular lists",
	}

	if err := req.Do(); err != nil {
		ui.Toast(err.Error())
		log.Error(err)
		return lists, hasNext
	}

	p := getPagination(req.ResponseHeader)
	hasNext = p.PageCount > pageInt

	return lists, hasNext
}

// PreviousListItemsMovies ...
func PreviousListItemsMovies(listID string) ([]*Movies, error) {
	return previousCached[*Movies](fmt.Sprintf(cache.TraktMoviesListKey, listID))
}

// ListItemsMovies ...
func ListItemsMovies(user, listID string) (movies []*Movies, err error) {
	defer perf.ScopeTimer()()

	// Check if this list needs a refresh from cache
	listActivities, err := GetListActivities(user, listID)
	if listActivities == nil {
		return movies, nil
	}

	isUpdateNeeded := err != nil || listActivities.IsUpdated()

	url := fmt.Sprintf("users/%s/lists/%s/items/movies", user, listID)
	if user == "Trakt" { // if this is "Official" public list - we use special endpoint
		url = fmt.Sprintf("/lists/%s/items/movies", listID)
	}

	cacheStore := cache.NewDBStore()
	key := fmt.Sprintf(cache.TraktMoviesListKey, listID)

	if !isUpdateNeeded {
		if err := cacheStore.Get(key, &movies); err == nil {
			return movies, nil
		}
	}

	list, err := PaginatedRequest[*ListItem](
		url,
		napping.Params{
			"limit":    strconv.Itoa(250),
			"extended": "full",
		},
		true,
		isUpdateNeeded,
		false,
		cache.TraktMoviesListExpire,
	)

	log.Debugf("%d movies retrieved from Trakt", len(list))

	slices.SortFunc(list, func(a, b *ListItem) int {
		return b.ListedAt.Compare(a.ListedAt)
	})

	movies = make([]*Movies, 0)
	for _, movie := range list {
		if movie.Movie == nil {
			continue
		}
		movieItem := Movies{
			Movie: movie.Movie,
		}
		movies = append(movies, &movieItem)
	}

	if err != nil {
		defer cacheStore.Set(key, &movies, cache.TraktMoviesListExpire)
	}
	return movies, err
}

// IMDBTop250 lists IMDb's Top 250 movies by rank, from the Trakt list that follows it. The total is negative when it failed.
func IMDBTop250(language string, page, perPage int) (tmdb.Movies, int) {
	defer perf.ScopeTimer()()

	var list []*ListItem
	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         "users/justin/lists/imdb-top-rated-movies/items/movies",
		Header:      GetAvailableHeader(),
		Params:      napping.Params{"page": strconv.Itoa(page), "limit": strconv.Itoa(perPage)}.AsUrlValues(),
		Result:      &list,
		Description: "IMDb Top 250",

		Cache:       true,
		CacheExpire: cache.CacheExpireLong,
		CacheStale:  cache.CacheStaleKeep,
		AllowStale:  true,
	}
	if err := req.Do(); err != nil {
		log.Error(err)
		return nil, -1
	}

	ids := make([]int, 0, len(list))
	for _, i := range list {
		if i != nil && i.Movie != nil && i.Movie.IDs != nil && i.Movie.IDs.TMDB != 0 {
			ids = append(ids, i.Movie.IDs.TMDB)
		}
	}
	return tmdb.GetMovies(ids, language), getPagination(req.ResponseHeader).ItemCount
}

// CalendarMovies ...
func CalendarMovies(endPoint string, page string, cacheExpire time.Duration, isUpdateNeeded bool) (movies []*CalendarMovie, total int, err error) {
	defer perf.ScopeTimer()()

	resultsPerPage := config.Get().ResultsPerPage
	limit := resultsPerPage
	pageInt, err := strconv.Atoi(page)
	if err != nil {
		return
	}
	page = strconv.Itoa((pageInt-1)*resultsPerPage/limit + 1)

	req := &reqapi.Request{
		API:    reqapi.TraktAPI,
		URL:    "calendars/" + endPoint,
		Header: GetAvailableHeader(),
		Params: napping.Params{
			"page":     page,
			"limit":    strconv.Itoa(limit),
			"extended": "full",
		}.AsUrlValues(),
		Result:      &movies,
		Description: "calendar movies",

		Cache:            true,
		CacheExpire:      cacheExpire,
		CacheForceExpire: isUpdateNeeded,
	}

	if err = req.Do(); err != nil {
		log.Error(err)
		return movies, 0, err
	}

	pagination := getPagination(req.ResponseHeader)
	total = pagination.ItemCount
	if err != nil {
		total = -1
	}

	return
}

// WatchedMovies ...
func WatchedMovies(isUpdateNeeded bool) (WatchedMoviesType, error) {
	defer perf.ScopeTimer()()

	cacheStore := cache.NewDBStore()

	if !isUpdateNeeded {
		movies := WatchedMoviesType{}
		if err := cacheStore.Get(cache.TraktMoviesWatchedKey, &movies); err == nil {
			return movies, nil
		}
	}

	movies, err := PaginatedRequest[*WatchedMovie](
		"sync/watched/movies",
		napping.Params{
			"limit":    strconv.Itoa(250),
			"extended": "full",
		},
		true,
		isUpdateNeeded,
		false,
		cache.TraktMoviesWatchedExpire,
	)

	log.Debugf("%d movies retrieved from Trakt", len(movies))

	slices.SortFunc(movies, func(a, b *WatchedMovie) int {
		return b.LastWatchedAt.Compare(a.LastWatchedAt)
	})

	if err == nil {
		defer cacheStore.Set(cache.TraktMoviesWatchedKey, &movies, cache.TraktMoviesWatchedExpire)
	}

	return movies, err
}

// PreviousWatchedMovies ...
func PreviousWatchedMovies() ([]*WatchedMovie, error) {
	return previousCached[*WatchedMovie](cache.TraktMoviesWatchedKey)
}

// PausedMovies ...
func PausedMovies(isUpdateNeeded bool) ([]*PausedMovie, error) {
	defer perf.ScopeTimer()()

	var movies []*PausedMovie
	err := Request(
		"sync/playback/movies",
		napping.Params{
			"extended": "full",
		},
		true,
		isUpdateNeeded,
		cache.TraktMoviesPausedExpire,
		&movies,
	)

	return movies, err
}

// ToListItem ...
func (movie *Movie) ToListItem() (item *xbmc.ListItem) {
	defer perf.ScopeTimer()()

	var tmdbMovie *tmdb.Movie
	if movie.IDs.TMDB != 0 {
		if tmdbMovie = tmdb.ListedMovie(movie.IDs.TMDB, config.Get().Language); tmdbMovie != nil {
			if !config.Get().ForceUseTrakt {
				item = tmdbMovie.ToListItem()
			}
		}
	}
	if item == nil {
		item = &xbmc.ListItem{
			Label: movie.Title,
			Info: &xbmc.ListItemInfo{
				Count:         rand.Int(),
				Title:         movie.Title,
				OriginalTitle: movie.Title,
				Year:          movie.Year,
				Genre:         movie.Genres,
				Plot:          movie.Overview,
				PlotOutline:   movie.Overview,
				TagLine:       movie.TagLine,
				Rating:        movie.Rating,
				Votes:         strconv.Itoa(movie.Votes),
				Duration:      movie.Runtime * 60,
				MPAA:          movie.Certification,
				Code:          movie.IDs.IMDB,
				IMDBNumber:    movie.IDs.IMDB,
				Trailer:       util.TrailerURL(movie.Trailer),
				PlayCount:     playcount.GetWatchedMovieByTMDB(movie.IDs.TMDB).Int(),
				DBTYPE:        "movie",
				Mediatype:     "movie",
			},
			Properties: &xbmc.ListItemProperties{},
			UniqueIDs: &xbmc.UniqueIDs{
				TMDB: strconv.Itoa(movie.IDs.TMDB),
			},
		}
		if tmdbMovie != nil {
			tmdbMovie.SetArt(item)
		}
	}

	var resume *uid.Resume
	if lm, err := uid.GetMovieByTMDB(movie.IDs.TMDB); lm != nil && err == nil {
		item.Info.DBID = lm.UIDs.Kodi
		resume = lm.Resume
	}
	uid.MovieResumeOrTracker(resume, movie.IDs.TMDB, item.Info.Duration).SetProperties(item.Properties)

	if item != nil && item.Info != nil && len(item.Info.Trailer) == 0 {
		item.Info.Trailer = util.TrailerURL(movie.Trailer)
	}

	return
}

func (m WatchedMoviesType) ToMovies() []*Movies {
	ret := []*Movies{}
	for _, movie := range m {
		ret = append(ret, &Movies{Movie: movie.Movie})
	}
	return ret
}
