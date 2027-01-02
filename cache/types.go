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
	// A week, for lists that are opened once a week.
	CacheStaleKeep = 7 * 24 * time.Hour

	TMDBKey          = "com.tmdb."
	TVDBKey          = "com.tvdb."
	TraktKey         = "com.trakt."
	SimklKey         = "com.simkl."
	MDBListKey       = "com.mdblist."
	ScrobKey         = "com.scrob."
	LibraryKey       = "library."
	FanartKey        = "fanart."
	OpensubtitlesKey = "osdb."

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
	TraktWatchedShowsProgressExpire = CacheExpireShort
	TraktLockedAccountKey           = TraktKey + "locked.account"
	TraktLockedAccountExpire        = 24 * time.Hour
	TraktPaginatedRequestKey        = TraktKey + "paginated.%s.%s"

	TVDBShowByIDKey    = TVDBKey + "show.%d.%s"
	TVDBShowByIDExpire = CacheExpireLong

	LibraryStateKey               = LibraryKey + "State.%s"
	LibraryStateExpire            = 30 * 24 * time.Hour
	LibraryKodiWatchedKey         = LibraryKey + "KodiWatched"
	LibraryKodiWatchedExpire      = 30 * 24 * time.Hour
	LibraryShowsLastUpdatesKey    = LibraryKey + "showsLastUpdates"
	LibraryShowsLastUpdatesExpire = 7 * 24 * time.Hour
	LibraryResolveFileKey         = LibraryKey + "Resolve_File_%s"
	LibraryResolveFileExpire      = 60 * 24 * time.Hour
)
