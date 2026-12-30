package library

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/xbmc"
)

// Kodi sends the same OnRemove for "Remove from library" and for "Refresh",
// which deletes the item and adds it back, so the removal is confirmed only after this delay.
const kodiRemovalDelay = 5 * time.Minute

var (
	errNoKodiResponse = errors.New("empty response from Kodi")

	// kodiRemovalMu lets removals in one at a time: each reads all movies or shows of Kodi, and a user can remove many at once
	kodiRemovalMu sync.Mutex
)

// PlanKodiRemoval removes a movie or show, deleted from Kodi library by the user, from Elementum library,
// unless Kodi adds it back in the meantime. Must be called before cached Kodi IDs are refreshed.
func PlanKodiRemoval(kodiID int, mediaType int) {
	if !config.Get().LibrarySyncKodiRemovals {
		return
	}

	uids := uid.GetUIDsFromKodi(kodiID, uid.MediaItemType(mediaType))
	if uids == nil || uids.TMDB == 0 || !IsInLibrary(uids.TMDB, mediaType) {
		return
	}

	removed := *uids
	log.Infof("Kodi removed %s with TMDB %d from library, checking again in %s", ItemTypes[mediaType], removed.TMDB, kodiRemovalDelay)
	time.AfterFunc(kodiRemovalDelay, func() { removeKodiRemoved(removed, mediaType) })
}

func removeKodiRemoved(removed uid.UniqueIDs, mediaType int) {
	kodiRemovalMu.Lock()
	defer kodiRemovalMu.Unlock()

	tmdbID := removed.TMDB
	if !config.Get().LibrarySyncKodiRemovals || !IsInLibrary(tmdbID, mediaType) {
		return
	}

	xbmcHost, _ := xbmc.GetLocalXBMCHost()
	if xbmcHost == nil {
		return
	}
	if isBack, err := isInKodiLibrary(xbmcHost, removed, mediaType); err != nil {
		log.Warningf("Not removing %s with TMDB %d, cannot read Kodi library: %s", ItemTypes[mediaType], tmdbID, err)
		return
	} else if isBack {
		log.Infof("Kodi added %s with TMDB %d back, keeping it", ItemTypes[mediaType], tmdbID)
		return
	}

	if mediaType == MovieType {
		if _, _, err := RemoveMovie(tmdbID, false); err != nil {
			log.Warningf("Could not remove movie %d deleted from Kodi library: %s", tmdbID, err)
		}
	} else {
		if _, _, err := RemoveShow(strconv.Itoa(tmdbID), false); err != nil {
			log.Warningf("Could not remove show %d deleted from Kodi library: %s", tmdbID, err)
		}
	}
	SyncTracker(mediaType, tmdbID, false)
}

// isInKodiLibrary asks Kodi directly, as cached library state can be outdated or not reloaded at all.
func isInKodiLibrary(xbmcHost *xbmc.XBMCHost, removed uid.UniqueIDs, mediaType int) (bool, error) {
	matches := func(ids xbmc.UniqueIDs, imdbNumber, file string, year int) (isSame, isKnown bool) {
		if ids.IMDB == "" && strings.HasPrefix(imdbNumber, "tt") {
			ids.IMDB = imdbNumber
		}
		u := &uid.UniqueIDs{}
		parseUniqueID(uid.MediaItemType(mediaType), u, &ids, file, year)
		// The other IDs are for the time when TMDB, which translates them, does not answer
		return u.TMDB == removed.TMDB || (u.IMDB != "" && u.IMDB == removed.IMDB) || (u.TVDB != 0 && u.TVDB == removed.TVDB), u.TMDB != 0
	}

	if mediaType == MovieType {
		movies, err := xbmcHost.VideoLibraryGetMovies()
		if err != nil {
			return false, err
		} else if movies == nil {
			return false, errNoKodiResponse
		}
		for _, m := range movies.Movies {
			if isSame, _ := matches(m.UniqueIDs, m.IMDBNumber, m.File, m.Year); isSame {
				return true, nil
			}
		}
		return false, nil
	}

	shows, err := xbmcHost.VideoLibraryGetShows()
	if err != nil {
		return false, err
	} else if shows == nil {
		return false, errNoKodiResponse
	}
	for _, s := range shows.Shows {
		isSame, isKnown := matches(s.UniqueIDs, s.IMDBNumber, "", s.Year)
		if isSame {
			return true, nil
		} else if isKnown {
			continue
		}

		// Known only by the files of its episodes, as in RefreshShows
		episodes, err := xbmcHost.VideoLibraryGetEpisodes(s.ID)
		if err != nil {
			return false, err
		} else if episodes == nil {
			return false, errNoKodiResponse
		}
		for _, e := range episodes.Episodes {
			if id, _ := findTMDBInFile(e.File, ""); id == removed.TMDB {
				return true, nil
			} else if id != 0 {
				break
			}
		}
	}
	return false, nil
}
