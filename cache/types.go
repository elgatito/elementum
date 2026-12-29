package cache

import (
	"time"
)

const (
	CacheExpireShort  = 1 * time.Hour
	CacheExpireMedium = 6 * time.Hour
	CacheExpireLong   = 24 * time.Hour
	CacheExpireExtra  = 7 * 24 * time.Hour

	// CacheStaleKeep is how long after its expiry an entry is kept, for lists that show it while it is refreshed.
	CacheStaleKeep = 3 * 24 * time.Hour

	TMDBKey          = "com.tmdb."
	TVDBKey          = "com.tvdb."
	TraktKey         = "com.trakt."
	SimklKey         = "com.simkl."
	MDBListKey       = "com.mdblist."
	ScrobKey         = "com.scrob."
	LibraryKey       = "library."
	FanartKey        = "fanart."
	OpensubtitlesKey = "osdb."

	TMDBEpisodeKey                  = TMDBKey + "episode.%d.%d.%d.%s"
	TMDBEpisodeExpire               = CacheExpireLong
	TMDBFindKey                     = TMDBKey + "find.%s.%s"
	TMDBFindExpire                  = CacheExpireLong
	TMDBCountriesKey                = TMDBKey + "countries.%s"
	TMDBCountriesExpire             = CacheExpireLong
	TMDBLanguagesKey                = TMDBKey + "languages.%s"
	TMDBLanguagesExpire             = CacheExpireLong
	TMDBMovieImagesKey              = TMDBKey + "movie.%d.images"
	TMDBMovieImagesExpire           = CacheExpireLong
	TMDBMovieByIDKey                = TMDBKey + "movie.%s.%s"
	TMDBMovieByIDExpire             = CacheExpireLong
	TMDBMovieGenresKey              = TMDBKey + "genres.movies.%s"
	TMDBMovieGenresExpire           = CacheExpireLong
	TMDBMoviesIMDBKey               = TMDBKey + "imdb.list.%s.%d.%d"
	TMDBMoviesIMDBExpire            = 24 * time.Hour
	TMDBMoviesIMDBTotalKey          = TMDBKey + "imdb.list.%s.total"
	TMDBMoviesIMDBTotalExpire       = 24 * time.Hour
	TMDBMoviesTopMoviesKey          = TMDBKey + "topmovies.%s.%s.%s.%s.%d.%d"
	TMDBMoviesTopMoviesExpire       = 24 * time.Hour
	TMDBMoviesTopMoviesTotalKey     = TMDBKey + "topmovies.%s.%s.%s.%s.total"
	TMDBMoviesTopMoviesTotalExpire  = 24 * time.Hour
	TMDBSeasonKey                   = TMDBKey + "season.%d.%d.%s.%t"
	TMDBSeasonExpire                = CacheExpireLong
	TMDBSeasonImagesKey             = TMDBKey + "show.%d.%d.images"
	TMDBSeasonImagesExpire          = CacheExpireLong
	TMDBShowByIDKey                 = TMDBKey + "show.%d.%s"
	TMDBShowByIDExpire              = CacheExpireLong
	TMDBShowImagesKey               = TMDBKey + "show.%d.images"
	TMDBShowImagesExpire            = CacheExpireLong
	TMDBShowGenresKey               = TMDBKey + "genres.shows.%s"
	TMDBShowGenresExpire            = CacheExpireLong
	TMDBShowsTopShowsKey            = TMDBKey + "topshows.%s.%s.%s.%s.%d.%d"
	TMDBShowsTopShowsExpire         = 24 * time.Hour
	TMDBShowsTopShowsTotalKey       = TMDBKey + "topshows.%s.%s.%s.%s.total"
	TMDBShowsTopShowsTotalExpire    = 24 * time.Hour
	TMDBEpisodeImagesKey            = TMDBKey + "show.%d.%d.%d.images"
	TMDBEpisodeImagesExpire         = CacheExpireLong
	TraktListActivitiesKey          = TraktKey + "list_activities.%s.%s.%s"
	TraktListActivitiesExpire       = 30 * 24 * time.Hour
	TraktMoviesWatchlistExpire      = CacheExpireLong
	TraktMoviesCollectionExpire     = CacheExpireLong
	TraktMoviesListExpire           = CacheExpireExtra
	TraktMoviesCalendarAllExpire    = CacheExpireLong
	TraktMoviesCalendarMyExpire     = CacheExpireShort
	TraktMoviesWatchedExpire        = CacheExpireLong
	TraktMoviesPausedExpire         = CacheExpireLong
	TraktShowsWatchlistExpire       = CacheExpireLong
	TraktShowsWatchedExpire         = CacheExpireLong
	TraktShowsPausedExpire          = CacheExpireLong
	TraktShowsCollectionExpire      = CacheExpireLong
	TraktShowsListExpire            = CacheExpireExtra
	TraktShowsCalendarAllExpire     = CacheExpireExtra
	TraktShowsCalendarMyExpire      = CacheExpireLong
	TraktShowsHiddenProgressExpire  = CacheExpireLong
	TraktWatchedShowsProgressKey    = TraktKey + "progress.watched.%d.%d"
	TraktWatchedShowsProgressExpire = CacheExpireLong
	TraktLockedAccountKey           = TraktKey + "locked.account"
	TraktLockedAccountExpire        = 24 * time.Hour
	TraktPaginatedRequestKey        = TraktKey + "paginated.%s.%s"

	TVDBShowByIDKey    = TVDBKey + "show.%d.%s"
	TVDBShowByIDExpire = CacheExpireLong

	FanartMovieByIDKey    = FanartKey + "movie.%d"
	FanartMovieByIDExpire = CacheExpireLong
	FanartShowByIDKey     = FanartKey + "show.%d"
	FanartShowByIDExpire  = CacheExpireLong

	LibraryStateKey               = LibraryKey + "State.%s"
	LibraryStateExpire            = 30 * 24 * time.Hour
	LibraryWatchedPlaycountKey    = LibraryKey + "WatchedLastPlaycount.%s"
	LibraryWatchedPlaycountExpire = 30 * 24 * time.Hour
	LibraryShowsLastUpdatesKey    = LibraryKey + "showsLastUpdates"
	LibraryShowsLastUpdatesExpire = 7 * 24 * time.Hour
	LibraryResolveFileKey         = LibraryKey + "Resolve_File_%s"
	LibraryResolveFileExpire      = 60 * 24 * time.Hour
	LibrarySyncPlaycountKey       = LibraryKey + "SyncLastPlaycount.%s"
	LibrarySyncPlaycountExpire    = 30 * 24 * time.Hour
)
