package jsonapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/xbmc"
)

// The actions do what the Kodi context-menu routes do (api/library.go, ToggleWatched in api/trakt.go) without
// the dialogs about Kodi's own library, and without asking Kodi to scan: an Elementum-only library does not need that.

var (
	alreadyInLibrary = failed(http.StatusConflict, ErrorCodeAlreadyInLibrary, "already in the Kodi library")
	addDeclined      = failed(http.StatusConflict, ErrorCodeDeclined, "removed from the library before, not added again")
	libraryFailed    = failed(http.StatusInternalServerError, ErrorCodeInternalError, "library update failed")
)

// libraryArgs checks the add/remove params and returns the library media type.
func libraryArgs(media MediaParam, id TmdbIdParam) (int, *failure) {
	if f := checkParams(nil, nil, media); f != nil {
		return 0, f
	}
	if id < 1 {
		return 0, bad("tmdb_id must be 1 or more")
	}
	if media == MediaKindMovies {
		return library.MovieType, nil
	}
	return library.ShowType, nil
}

func (Server) AddToLibrary(c *gin.Context, media MediaParam, tmdbID TmdbIdParam, p AddToLibraryParams) {
	mediaType, f := libraryArgs(media, tmdbID)
	if f == nil && p.ClientId != nil && !ui.ClientIDRe.MatchString(*p.ClientId) {
		f = badClientID
	}
	if f != nil {
		fail(c, f)
		return
	}
	if !library.IsInLibrary(tmdbID, mediaType) {
		title, err := library.Add(mediaType, tmdbID, false)
		if err == library.ErrVideoRemoved {
			if p.ClientId != nil && !confirmAddAgain(c.Request.Context(), *p.ClientId, title) {
				fail(c, addDeclined)
				return
			}
			_, err = library.Add(mediaType, tmdbID, true)
		}
		switch err {
		case nil:
			go library.SyncTracker(mediaType, tmdbID, true)
		case library.ErrDuplicate:
			f = alreadyInLibrary
		case library.ErrUnknown:
			f = tmdbNotFound
		default:
			log.Warningf("Adding %s %d to the library failed: %v", media, tmdbID, err)
			f = libraryFailed
		}
	}
	if f != nil {
		fail(c, f)
		return
	}
	c.Status(http.StatusNoContent)
}

// confirmAddAgain asks the client whether to add an item that was removed from the library, as Kodi is asked.
func confirmAddAgain(ctx context.Context, client, title string) bool {
	yes, _ := ui.ForClient(client).Confirm(ctx, ui.Question{Title: "Elementum", Message: "LOCALIZE[30279];;" + title, Style: ui.ConfirmFocused, Default: true})
	return yes && ctx.Err() == nil // a client that left accepts nothing
}

func (Server) RemoveFromLibrary(c *gin.Context, media MediaParam, tmdbID TmdbIdParam) {
	mediaType, f := libraryArgs(media, tmdbID)
	if f != nil {
		fail(c, f)
		return
	}
	if library.IsInLibrary(tmdbID, mediaType) {
		if _, _, err := library.Remove(mediaType, tmdbID, false); err != nil {
			// The database row is dropped even when the files are gone already, so the item is out of the library.
			log.Warningf("Removing %s %d from the library: %v", media, tmdbID, err)
		}
		go library.SyncTracker(mediaType, tmdbID, false)
	}
	c.Status(http.StatusNoContent)
}

func (Server) MarkWatched(c *gin.Context, kind WatchedKindParam) { markWatched(c, kind, true) }

func (Server) MarkUnwatched(c *gin.Context, kind WatchedKindParam) { markWatched(c, kind, false) }

func markWatched(c *gin.Context, kind WatchedKind, watched bool) {
	b := body[WatchedRequest](c)
	if b == nil {
		return
	}
	if f := setWatched(kind, b, watched); f != nil {
		fail(c, f)
		return
	}
	c.Status(http.StatusNoContent)
}

// setWatched marks the item in the Kodi library (when it is there and Kodi is running), on the linked tracker
// and in the in-memory watched state. With no tracker and no Kodi library entry there is nowhere to keep
// it, which is 409 tracker_not_authorized.
func setWatched(kind WatchedKind, b *WatchedRequest, watched bool) *failure {
	if f := checkParams(nil, nil, kind); f != nil {
		return f
	}
	switch {
	case b.TmdbId < 1:
		return bad("tmdb_id must be 1 or more")
	case (kind == WatchedKindSeason || kind == WatchedKindEpisode) && (b.Season == nil || *b.Season < 0):
		return bad("season (0 or more) is required for a season or an episode")
	case kind == WatchedKindEpisode && (b.Episode == nil || *b.Episode < 1):
		return bad("episode (1 or more) is required for an episode")
	}

	item := tracker.Item{IDs: tracker.IDs{TMDB: b.TmdbId}}
	count := 0 // playcount for Kodi
	if watched {
		count = 1
	}
	host, _ := xbmc.GetLocalXBMCHost()
	switch kind {
	case WatchedKindMovie:
		item.Type = tracker.MovieType
	case WatchedKindShow:
		item.Type = tracker.ShowType
	case WatchedKindSeason:
		item.Type, item.Season = tracker.SeasonType, *b.Season
	case WatchedKindEpisode:
		item.Type, item.Season, item.Episode = tracker.EpisodeType, *b.Season, *b.Episode
	}
	kodi := library.KodiWatchedSetter(item)

	// Decide first: a failure changes nothing, because Kodi's list overlays read the same playcount map.
	p := tracker.Active()
	if p == nil && (kodi == nil || host == nil) {
		return notLinked
	}
	if err := library.SetWatched(item, watched); err != nil {
		if errors.Is(err, library.ErrWatchedMetadata) {
			return tmdbFailed
		}
		if p != nil {
			return trackerFailure(p, err)
		}
		return trackerDown
	}
	if kodi != nil && host != nil {
		kodi(host, count)
	}
	return nil
}

func (Server) AddToWatchlist(c *gin.Context, media MediaParam, id TmdbIdParam) {
	setTrackerListed(c, media, id, tracker.LocationWatchlist, true)
}

func (Server) RemoveFromWatchlist(c *gin.Context, media MediaParam, id TmdbIdParam) {
	setTrackerListed(c, media, id, tracker.LocationWatchlist, false)
}

func (Server) AddToCollection(c *gin.Context, media MediaParam, id TmdbIdParam) {
	setTrackerListed(c, media, id, tracker.LocationCollection, true)
}

func (Server) RemoveFromCollection(c *gin.Context, media MediaParam, id TmdbIdParam) {
	setTrackerListed(c, media, id, tracker.LocationCollection, false)
}

func setTrackerListed(c *gin.Context, media MediaKind, id int, loc tracker.Location, add bool) {
	mediaType, f := libraryArgs(media, id)
	var p tracker.Provider
	if f == nil {
		p, f = activeTracker()
	}
	if f != nil {
		fail(c, f)
		return
	}
	item, kind := &tracker.Item{Type: tracker.MovieType, IDs: tracker.IDs{TMDB: id}}, uid.MovieType
	containers := map[tracker.Location]uid.ContainerType{tracker.LocationWatchlist: uid.WatchlistedMoviesContainer, tracker.LocationCollection: uid.CollectedMoviesContainer}
	if mediaType == library.ShowType {
		item.Type, kind = tracker.ShowType, uid.ShowType
		containers = map[tracker.Location]uid.ContainerType{tracker.LocationWatchlist: uid.WatchlistedShowsContainer, tracker.LocationCollection: uid.CollectedShowsContainer}
	}
	if err := library.SetTrackerListed(item, loc, add); err != nil {
		fail(c, trackerFailure(p, err))
		return
	}
	// Before the first sync the containers are empty and the flags unknown; one item would make the others look unlisted.
	if syncKnown() {
		uid.SetInContainer(containers[loc], kind, id, add)
	}
	c.Status(http.StatusNoContent)
}
