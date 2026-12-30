package playcount

import (
	"fmt"

	"github.com/anacrolix/sync"
	"github.com/cespare/xxhash/v2"
)

// tmdbScraper is TMDBScraper of library/uid, whose containers have the same keys.
const tmdbScraper = 1

const (
	// MovieType ...
	MovieType = iota
	// ShowType ...
	ShowType
	// SeasonType ...
	SeasonType
	// EpisodeType ...
	EpisodeType
)

// Watched stores all "watched" items
var (
	// Mu is a global lock for Playcount package
	Mu = sync.RWMutex{}

	// Watched contains uint64 hashed bools
	Watched = map[uint64]WatchedState{}
)

// WatchedState just a simple bool with Int() conversion
type WatchedState bool

func watched(mediaType int, ids ...int) WatchedState {
	Mu.RLock()
	defer Mu.RUnlock()

	return Watched[Key(mediaType, ids...)]
}

// GetWatchedMovieByTMDB checks whether item is watched
func GetWatchedMovieByTMDB(id int) WatchedState { return watched(MovieType, id) }

// GetWatchedShowByTMDB checks whether item is watched
func GetWatchedShowByTMDB(id int) WatchedState { return watched(ShowType, id) }

// GetWatchedSeasonByTMDB checks whether item is watched
func GetWatchedSeasonByTMDB(id int, season int) WatchedState { return watched(SeasonType, id, season) }

// GetWatchedEpisodeByTMDB checks whether item is watched
func GetWatchedEpisodeByTMDB(id int, season, episode int) WatchedState {
	return watched(EpisodeType, id, season, episode)
}

// Int converts bool to int
func (w WatchedState) Int() (r int) {
	if w {
		r = 1
	}

	return
}

// Set marks an item watched or unwatched in the in-memory state; the next library refresh rebuilds that of
// shows and seasons, and takes that of movies and episodes from the states the library stores. Keys have the same shape as the Get* lookups.
// ids: a movie or show has its TMDB id; a season adds the season; an episode adds season and episode.
func Set(mediaType int, watched bool, ids ...int) {
	Mu.Lock()
	defer Mu.Unlock()
	// False is retained to distinguish a successful unwatch from unknown state.
	Watched[Key(mediaType, ids...)] = WatchedState(watched)
}

// Known reports whether the local map has a value, including an explicit unwatch.
func Known(mediaType int, ids ...int) bool {
	Mu.RLock()
	defer Mu.RUnlock()
	_, ok := Watched[Key(mediaType, ids...)]
	return ok
}

// Key is the key of an item in Watched, ids are as in Set.
func Key(mediaType int, ids ...int) uint64 {
	key := fmt.Sprintf("%d_%d", mediaType, tmdbScraper)
	for _, id := range ids {
		key += fmt.Sprintf("_%d", id)
	}
	return xxhash.Sum64String(key)
}
