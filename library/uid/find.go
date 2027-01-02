package uid

import "github.com/anacrolix/missinggo/perf"

//
// Library searchers
//

// find returns the first item that matches, nil when none does. items is read with the lock held: a refresh replaces the list.
func find[T any](id MutexType, items *[]*T, match func(*T) bool) *T {
	mu := l.GetMutex(id)
	mu.RLock()
	defer mu.RUnlock()

	for _, item := range *items {
		if item != nil && match(item) {
			return item
		}
	}
	return nil
}

// IsDuplicate tells whether Kodi has the movie or show.
func IsDuplicate(mediaType MediaItemType, tmdbID int) bool {
	defer perf.ScopeTimer()()

	return tmdbID != 0 && find(UIDsMutex, &l.UIDs, func(u *UniqueIDs) bool { return u.MediaType == mediaType && u.TMDB == tmdbID }) != nil
}

// IsDuplicateEpisode tells whether Kodi has the episode.
func IsDuplicateEpisode(showID, season, episode int) bool {
	defer perf.ScopeTimer()()

	// Kodi can have a show twice, with other episodes
	return find(ShowsMutex, &l.Shows, func(s *Show) bool { return s.UIDs.TMDB == showID && s.GetEpisode(season, episode) != nil }) != nil
}

// GetUIDsFromKodi returns the IDs of an item by its Kodi ID, which is unique only for one media type.
func GetUIDsFromKodi(kodiID int, mediaType MediaItemType) *UniqueIDs {
	if kodiID == 0 {
		return nil
	}
	return find(UIDsMutex, &l.UIDs, func(u *UniqueIDs) bool { return u.Kodi == kodiID && u.MediaType == mediaType })
}

// GetLibraryMovie finds Movie from library
func GetLibraryMovie(kodiID int) *Movie {
	return find(MoviesMutex, &l.Movies, func(m *Movie) bool { return m.UIDs.Kodi == kodiID })
}

// GetLibraryShow finds Show from library
func GetLibraryShow(kodiID int) *Show {
	return find(ShowsMutex, &l.Shows, func(s *Show) bool { return s.UIDs.Kodi == kodiID })
}

// GetLibrarySeason finds Show/Season from library
func GetLibrarySeason(kodiID int) (*Show, *Season) {
	mu := l.GetMutex(ShowsMutex)
	mu.RLock()
	defer mu.RUnlock()

	for _, s := range l.Shows {
		for _, se := range s.Seasons {
			if se.UIDs.Kodi == kodiID {
				return s, se
			}
		}
	}

	return nil, nil
}

// GetLibraryEpisode finds Show/Episode from library
func GetLibraryEpisode(kodiID int) (*Show, *Episode) {
	mu := l.GetMutex(ShowsMutex)
	mu.RLock()
	defer mu.RUnlock()

	for _, s := range l.Shows {
		for _, e := range s.Episodes {
			if e.UIDs.Kodi == kodiID {
				return s, e
			}
		}
	}

	return nil, nil
}

// GetMovieByTMDB returns the movie of Kodi, nil when it has none.
func GetMovieByTMDB(id int) *Movie {
	return find(MoviesMutex, &l.Movies, func(m *Movie) bool { return m.UIDs.TMDB == id })
}

// GetMovieByIMDB is GetMovieByTMDB for an IMDB ID.
func GetMovieByIMDB(id string) *Movie {
	return find(MoviesMutex, &l.Movies, func(m *Movie) bool { return m.UIDs.IMDB == id })
}

// GetShowByTMDB returns the show of Kodi, nil when it has none.
func GetShowByTMDB(id int) *Show {
	return find(ShowsMutex, &l.Shows, func(s *Show) bool { return s.UIDs.TMDB == id })
}

// GetShowByIMDB is GetShowByTMDB for an IMDB ID.
func GetShowByIMDB(id string) *Show {
	return find(ShowsMutex, &l.Shows, func(s *Show) bool { return s.UIDs.IMDB == id })
}

// GetEpisode ...
func (s *Show) GetEpisode(season, episode int) *Episode {
	for _, e := range s.Episodes {
		if e.Season == season && e.Episode == episode {
			return e
		}
	}

	return nil
}

// GetSeason returns season by Kodi library ID
func (s *Show) GetSeason(season int) *Season {
	for _, se := range s.Seasons {
		if se.Season == season {
			return se
		}
	}

	return nil
}
