package trakt

import (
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
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"

	"github.com/anacrolix/missinggo/perf"
	"github.com/jmcvetta/napping"
)

func moviesList(endPoint string, refresh bool, expire time.Duration, date func(*ListItem) time.Time) ([]*Movie, error) {
	return mediaList(endPoint, 250, refresh, expire, date, (*ListItem).movie)
}

// TopMovies reads a page of a Trakt movie chart, and the length of the chart.
func TopMovies(chart string, page, perPage int) ([]*Movie, int, error) {
	return topList("movies", chart, page, perPage, (*ListItem).movie)
}

// WatchlistMovies ...
func WatchlistMovies(refresh bool) ([]*Movie, error) {
	return moviesList("sync/watchlist/movies", refresh, cache.TraktMoviesWatchlistExpire, (*ListItem).listed)
}

// CollectionMovies ...
func CollectionMovies(refresh bool) ([]*Movie, error) {
	return moviesList("sync/collection/movies", refresh, cache.TraktMoviesCollectionExpire, (*ListItem).collected)
}

// ListItemsMovies reads the movies of a user's list.
func ListItemsMovies(user, listID string) ([]*Movie, error) {
	return moviesList(listURL(user, listID)+"/items/movies", listChanged(user, listID, "movies"), cache.TraktMoviesListExpire, (*ListItem).listed)
}

// IMDBTop250 lists IMDb's Top 250 movies by rank, from the Trakt list that follows it. The total is negative when it failed.
func IMDBTop250(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Movie, int) {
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
	for _, m := range pick(list, (*ListItem).movie) {
		if m.IDs != nil && m.IDs.TMDB != 0 {
			ids = append(ids, m.IDs.TMDB)
		}
	}
	return tmdb.MoviesByID(ids, language, opts...), getPagination(req.ResponseHeader).ItemCount
}

// CalendarMovies reads a page of a movie calendar, and the length of the calendar.
func CalendarMovies(path string, page int) ([]*CalendarMovie, int, error) {
	if IsMyCalendar(path) {
		return calendar[CalendarMovie](path, page, cache.TraktMoviesCalendarMyExpire, tracker.MoviesWatchlisted, tracker.MoviesCollected)
	}
	return calendar[CalendarMovie](path, page, cache.TraktMoviesCalendarAllExpire)
}

// WatchedMovies lists the watched movies, the last one first.
func WatchedMovies(refresh bool) ([]*WatchedMovie, error) {
	movies, err := PaginatedRequest[WatchedMovie]("sync/watched/movies", napping.Params{"limit": "250", "extended": "full"}, refresh, cache.TraktMoviesWatchedExpire)
	slices.SortFunc(movies, func(a, b *WatchedMovie) int { return b.LastWatchedAt.Compare(a.LastWatchedAt) })
	return movies, err
}

// HistoryMovies is WatchedMovies without the watch times.
func HistoryMovies(refresh bool) ([]*Movie, error) {
	watched, err := WatchedMovies(refresh)
	return pick(watched, func(w *WatchedMovie) *Movie { return w.Movie }), err
}

// PausedMovies ...
func PausedMovies(refresh bool) (movies []*PausedMovie, err error) {
	err = Request("sync/playback/movies", napping.Params{"extended": "full"}, refresh, true, cache.TraktMoviesPausedExpire, &movies)
	return movies, err
}

// ToListItem ...
func (movie *Movie) ToListItem() (item *xbmc.ListItem) {
	defer perf.ScopeTimer()()

	var tmdbMovie *tmdb.Movie
	if movie.IDs.TMDB != 0 {
		if tmdbMovie = tmdb.ListedMovieWithArt(movie.IDs.TMDB, config.Get().Language); tmdbMovie != nil {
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
				Date:          movie.Released,
				Premiered:     movie.Released,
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
