package library

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/anacrolix/missinggo/perf"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/xbmc"
)

var (
	// IsTrackerInitialized used to mark if we need only incremental updates from the tracker
	IsTrackerInitialized bool
	isKodiAdded          atomic.Bool

	lastTrackerID   string
	lastTrackerSync time.Time

	// failedLists could not be read, the next sync reads only them again. Used only by the running sync.
	failedLists []listOfType

	// trackerAddedItems collects list additions during a tracker sync, so Kodi is rescanned once at the end
	trackerAddedItems atomic.Bool
)

// listOfType is the movies or the shows of a list.
type listOfType struct {
	id string
	t  tracker.MediaType
}

// requestLibraryScan rescans Kodi library according to library_update setting,
// deferring it to the end of a running tracker sync, which syncs many lists in a row.
func requestLibraryScan(question string) {
	if uid.Get().Running.IsTracker.Load() {
		trackerAddedItems.Store(true)
		return
	}
	scanLibrary(question)
}

func scanLibrary(question string) {
	xbmcHost, _ := xbmc.GetLocalXBMCHost()
	if xbmcHost == nil {
		return
	}
	if config.Get().LibraryUpdate == 0 {
		scanKodi(xbmcHost)
	} else if config.Get().LibraryUpdate == 1 {
		// Kodi's own library: only Kodi is asked
		if yes, _ := ui.Kodi(xbmcHost).Confirm(context.Background(), ui.Question{Title: "Elementum", Message: question, Style: ui.ConfirmFocused, Default: true}); yes {
			scanKodi(xbmcHost)
		}
	}
}

// RefreshTracker gets user activities from the active tracker
// to see if we need to add movies/set watched status and so on
func RefreshTracker() error {
	return refreshTracker(false)
}

// ResyncTracker runs a full sync with the active tracker right away, ignoring the minimal sync interval.
func ResyncTracker() error {
	IsTrackerInitialized = false
	return refreshTracker(true)
}

func refreshTracker(force bool) error {
	xbmcHost, err := xbmc.GetLocalXBMCHost()
	if xbmcHost == nil || err != nil {
		log.Debugf("Stopping tracker refresh due to missing XBMC host")
		return err
	}

	l := uid.Get()
	p := tracker.Active()
	if p == nil || !config.Get().TraktSyncEnabled || (!config.Get().TraktSyncPlaybackEnabled && xbmcHost.PlayerIsPlaying()) {
		// Even if sync is disabled, check if current Trakt auth is fine to use.
		if config.Get().TraktToken != "" && !config.Get().TraktAuthorized {
			trakt.GetLastActivities()
		}

		l.Pending.IsTracker.Store(false)
		return nil
	} else if l.Running.IsTracker.Load() {
		log.Debugf("TrackerSync: already in scanning")
		return nil
	} else if l.Running.IsOverall.Load() {
		return nil
	}

	// Switching trackers starts over, as previous state belongs to another tracker
	if p.ID() != lastTrackerID {
		lastTrackerID = p.ID()
		IsTrackerInitialized = false
	}
	if !sendWatchedNow.Swap(false) && !force && IsTrackerInitialized && time.Since(lastTrackerSync) < p.MinSyncInterval() {
		l.Pending.IsTracker.Store(false)
		return nil
	}

	l.Pending.IsTracker.Store(false)
	l.Running.IsTracker.Store(true)
	defer func() {
		l.Running.IsTracker.Store(false)
	}()

	trackerAddedItems.Store(false)
	defer func() {
		if trackerAddedItems.Load() {
			scanLibrary("LOCALIZE[30288]")
		}
	}()

	log.Infof("Running %s sync", p.Name())
	started := time.Now()
	lastTrackerSync = started
	defer func() {
		log.Infof("%s sync finished in %s", p.Name(), time.Since(started))
	}()

	activities, err := tracker.GetActivities(p, "")
	if err != nil {
		log.Warningf("Cannot get activities: %s", err)
		return err
	}

	// If nothing changed from last check - skip everything
	isFirstRun := !IsTrackerInitialized
	isAdded := isKodiAdded.Swap(false)
	hasMovies, hasEpisodes := states.hasUnsent(MovieType), states.hasUnsent(EpisodeType)
	if !activities.Any() && !isFirstRun && !isAdded && !hasMovies && !hasEpisodes && len(failedLists) == 0 {
		log.Debugf("Skipping %s sync due to stale activities", p.Name())
		return nil
	}

	isErrored := false
	defer func() {
		if !isErrored {
			activities.Save()
		} else if isAdded {
			isKodiAdded.Store(true)
		}
	}()

	if isFirstRun {
		IsTrackerInitialized = true
	}

	run := func(f func() error) {
		if err := f(); err != nil {
			isErrored = true
		}
	}

	// Movies
	if isFirstRun || hasMovies || activities.Changed(tracker.MoviesWatched) {
		run(func() error {
			return RefreshTrackerWatched(xbmcHost, p, MovieType, activities.Changed(tracker.MoviesWatched))
		})
	}
	if isFirstRun || activities.Changed(tracker.MoviesCollected) {
		run(func() error {
			return RefreshTrackerCollected(p, MovieType, activities.Changed(tracker.MoviesCollected))
		})
	}
	if isFirstRun || activities.Changed(tracker.MoviesWatchlisted) {
		run(func() error {
			return RefreshTrackerWatchlisted(p, MovieType, activities.Changed(tracker.MoviesWatchlisted))
		})
	}
	if isFirstRun || isAdded || activities.Changed(tracker.MoviesPaused) {
		run(func() error {
			return RefreshTrackerPaused(xbmcHost, p, MovieType, activities.Changed(tracker.MoviesPaused))
		})
	}
	if isFirstRun || activities.Changed(tracker.MoviesHidden) {
		run(func() error { return RefreshTrackerHidden(p, MovieType, activities.Changed(tracker.MoviesHidden)) })
	}

	// Episodes
	if isFirstRun || hasEpisodes || activities.Changed(tracker.EpisodesWatched) {
		run(func() error {
			return RefreshTrackerWatched(xbmcHost, p, EpisodeType, activities.Changed(tracker.EpisodesWatched))
		})
	}
	if isFirstRun || activities.Changed(tracker.EpisodesCollected) {
		run(func() error {
			return RefreshTrackerCollected(p, EpisodeType, activities.Changed(tracker.EpisodesCollected))
		})
	}
	if isFirstRun || activities.Changed(tracker.EpisodesWatchlisted) {
		run(func() error {
			return RefreshTrackerWatchlisted(p, EpisodeType, activities.Changed(tracker.EpisodesWatchlisted))
		})
	}
	if isFirstRun || isAdded || activities.Changed(tracker.EpisodesPaused) {
		run(func() error {
			return RefreshTrackerPaused(xbmcHost, p, EpisodeType, activities.Changed(tracker.EpisodesPaused))
		})
	}

	// Shows
	if isFirstRun || activities.Changed(tracker.ShowsWatchlisted) {
		run(func() error {
			return RefreshTrackerWatchlisted(p, ShowType, activities.Changed(tracker.ShowsWatchlisted))
		})
	}
	if isFirstRun || activities.Changed(tracker.ShowsHidden) {
		run(func() error { return RefreshTrackerHidden(p, ShowType, activities.Changed(tracker.ShowsHidden)) })
	}

	// Seasons
	if isFirstRun || activities.Changed(tracker.SeasonsWatchlisted) {
		run(func() error {
			return RefreshTrackerWatchlisted(p, SeasonType, activities.Changed(tracker.SeasonsWatchlisted))
		})
	}
	if isFirstRun || activities.Changed(tracker.SeasonsHidden) {
		run(func() error { return RefreshTrackerHidden(p, SeasonType, activities.Changed(tracker.SeasonsHidden)) })
	}

	// Lists
	if isFirstRun || activities.Changed(tracker.ListsUpdated) {
		run(func() error { return RefreshTrackerLists(p, activities.Changed(tracker.ListsUpdated)) })
	} else {
		syncLists(failedLists, true)
	}

	return nil
}

// RefreshTrackerWatched ...
func RefreshTrackerWatched(xbmcHost *xbmc.XBMCHost, p tracker.Provider, itemType int, isRefreshNeeded bool) error {
	if !config.Get().TraktSyncWatched {
		return nil
	}

	l := uid.Get()
	mu := l.GetMutex(uid.TrackerMutex)
	mu.Lock()
	defer mu.Unlock()

	started := time.Now()
	defer func() {
		log.Debugf("%s sync watched for '%s' finished in %s", p.Name(), ItemTypes[itemType], time.Since(started))
		RefreshUIDsRunner(true)
	}()

	return refreshTrackerWatched(xbmcHost, p, itemType, isRefreshNeeded)
}

// addWatchedShow adds the watched episodes of a show, with the seasons and the show itself when they are complete.
func addWatchedShow(items *uid.LibraryContainer, s *tracker.WatchedItem) {
	if s == nil {
		return
	}
	uids := toUniqueIDs(s.IDs)

	perSeason := map[int]int{}
	for _, e := range s.Episodes {
		perSeason[e.Season]++
		items.Add(EpisodeType, uids, e.Season, e.Number)
	}

	tmdbShow := tmdb.GetShowByID(strconv.Itoa(s.IDs.TMDB), config.Get().Language)
	if tmdbShow == nil {
		return
	}
	completed := 0
	for season, count := range perSeason {
		if season > 0 && count == tmdbShow.GetSeasonEpisodes(season) {
			completed++
			items.Add(SeasonType, uids, season)
		}
	}
	if total := tmdbShow.CountRealSeasons(); s.Watched || (total != 0 && completed == total) {
		s.Watched = true
		items.Add(ShowType, uids)
	}
}

// RefreshTrackerCollected ...
func RefreshTrackerCollected(p tracker.Provider, itemType int, isRefreshNeeded bool) error {
	if _, ok := p.(tracker.Collector); !ok {
		return nil
	}

	return syncOwnList("collection", itemType, isRefreshNeeded)
}

// RefreshTrackerWatchlisted ...
func RefreshTrackerWatchlisted(p tracker.Provider, itemType int, isRefreshNeeded bool) error {
	return syncOwnList("watchlist", itemType, isRefreshNeeded)
}

// syncOwnList syncs the watchlist or collection, which have shows for everything but movies.
func syncOwnList(listID string, itemType int, isRefreshNeeded bool) error {
	t := tracker.ShowType
	if itemType == MovieType {
		t = tracker.MovieType
	}
	err := SyncList(listID, t, false, isRefreshNeeded)
	if err != nil {
		log.Warningf("Could not sync %s (%s): %s", listID, ItemTypes[t], err)
	}
	return err
}

// RefreshTrackerPaused ...
func RefreshTrackerPaused(xbmcHost *xbmc.XBMCHost, p tracker.Provider, itemType int, isRefreshNeeded bool) error {
	pr, ok := p.(tracker.PlaybackReader)
	if !ok || !config.Get().TraktSyncPlaybackProgress {
		return nil
	}

	cacheStore := cache.NewDBStore()
	lastUpdates := map[string]time.Time{}

	cacheKey := fmt.Sprintf("com.tracker.%s.paused.%d", p.ID(), itemType)
	cacheStore.Get(cacheKey, &lastUpdates)
	defer func() {
		cacheStore.Set(cacheKey, &lastUpdates, tracker.StateExpire)
	}()

	started := time.Now()
	defer func() {
		log.Debugf("%s sync paused for '%s' finished in %s", p.Name(), ItemTypes[itemType], time.Since(started))
	}()

	l := uid.Get()

	if itemType == MovieType {
		l.Running.IsMovies.Store(true)
		defer func() {
			l.Running.IsMovies.Store(false)
		}()

		movies, err := pr.Paused(tracker.MovieType, isRefreshNeeded)
		if err != nil {
			log.Warningf("TrackerSync: Got error from Paused movies: %s", err)
			return err
		}
		uid.SetTrackerPaused(tracker.MovieType, movies)
		if config.Get().LibraryReadOnly {
			return nil
		}

		for _, m := range movies {
			if m == nil || m.IDs.TMDB == 0 || int(m.Progress) <= 0 {
				continue
			}

			if lm, err := uid.GetMovieByTMDB(m.IDs.TMDB); err == nil {
				if t, ok := lastUpdates[m.Key()]; ok && !t.Before(m.PausedAt) {
					continue
				}
				// Not every tracker sends runtime
				if m.Runtime <= 0 {
					if tm := tmdb.GetMovie(m.IDs.TMDB, config.Get().Language); tm != nil {
						m.Runtime = tm.Runtime * 60
					}
				}
				if m.Runtime <= 0 {
					continue
				}

				lastUpdates[m.Key()] = m.PausedAt
				xbmcHost.SetMovieProgressWithDate(lm.UIDs.Kodi, m.Runtime/100*int(m.Progress), m.Runtime, m.PausedAt)
			}
		}
	} else if itemType == EpisodeType || itemType == SeasonType || itemType == ShowType {
		l.Running.IsShows.Store(true)
		defer func() {
			l.Running.IsShows.Store(false)
		}()

		shows, err := pr.Paused(tracker.EpisodeType, isRefreshNeeded)
		if err != nil {
			log.Warningf("TrackerSync: Got error from Paused episodes: %s", err)
			return err
		}
		uid.SetTrackerPaused(tracker.EpisodeType, shows)
		if config.Get().LibraryReadOnly {
			return nil
		}

		for _, s := range shows {
			if s == nil || s.IDs.TMDB == 0 || int(s.Progress) <= 0 {
				continue
			}

			if ls, err := uid.GetShowByTMDB(s.IDs.TMDB); err == nil {
				e := ls.GetEpisode(s.Season, s.Episode)
				if e == nil {
					continue
				} else if t, ok := lastUpdates[s.Key()]; ok && !t.Before(s.PausedAt) {
					continue
				}
				// Not every tracker sends runtime
				if s.Runtime <= 0 {
					if te := tmdb.GetEpisode(s.IDs.TMDB, s.Season, s.Episode, config.Get().Language); te != nil {
						s.Runtime = te.Runtime * 60
					}
				}
				if s.Runtime <= 0 {
					continue
				}

				lastUpdates[s.Key()] = s.PausedAt
				xbmcHost.SetEpisodeProgressWithDate(e.UIDs.Kodi, s.Runtime/100*int(s.Progress), s.Runtime, s.PausedAt)
			}
		}
	}

	return nil
}

// RefreshTrackerHidden ...
func RefreshTrackerHidden(p tracker.Provider, itemType int, isRefreshNeeded bool) error {
	hr, ok := p.(tracker.HiddenReader)
	if !ok || !config.Get().TraktSyncHidden {
		return nil
	}

	// https://trakt.docs.apiary.io/#reference/users/hidden-items/get-hidden-items
	if itemType == ShowType {
		// calendar and recommendations for shows are handled on trakt side, progress_watched should be handled manually
		if _, err := hr.Hidden("progress_watched", isRefreshNeeded); err != nil {
			log.Warningf("TrackerSync: Got error from Hidden for Watched Progress: %s", err)
			return err
		}
	}
	// Movies: calendar and recommendations are handled on trakt side, and they are the only options.
	// Seasons: looks like website does not allow to hide seasons, so we also can ignore them.

	return nil
}

// RefreshTrackerLists ...
func RefreshTrackerLists(p tracker.Provider, isRefreshNeeded bool) error {
	failedLists = nil // all are read here, or none exist
	lr, ok := p.(tracker.ListReader)
	if !ok {
		return nil
	}

	lists, err := lr.Lists()
	if errors.Is(err, tracker.ErrPaidAccount) {
		// not an error: nothing to sync, and failing would keep the whole sync from being saved
		log.Debugf("%s lists need a paid account, skipping", p.Name())
		return nil
	} else if err != nil {
		return err
	}
	all := make([]listOfType, 0, 2*len(lists))
	for _, list := range lists {
		if list != nil {
			all = append(all, listOfType{list.ID, tracker.MovieType}, listOfType{list.ID, tracker.ShowType})
		}
	}
	syncLists(all, isRefreshNeeded)

	return nil
}

// syncLists remembers the lists that fail, instead of returning an error: that would repeat the whole sync,
// for ever if a list can't be read at all.
func syncLists(lists []listOfType, isRefreshNeeded bool) {
	failedLists = nil
	for _, l := range lists {
		if err := SyncList(l.id, l.t, false, isRefreshNeeded); err != nil {
			log.Warningf("Could not sync list %s (%s), trying again with the next sync: %s", l.id, ItemTypes[l.t], err)
			failedLists = append(failedLists, l)
		}
	}
}

func syncMoviesRemovedBack(movies []*tracker.Item) error {
	xbmcHost, err := xbmc.GetLocalXBMCHost()
	if xbmcHost == nil || err != nil {
		return errors.New("No Kodi instance found")
	}

	for _, m := range movies {
		if m == nil || m.IDs.TMDB == 0 {
			continue
		}

		if kodiMovie, err := uid.GetMovieByTMDB(m.IDs.TMDB); err == nil && kodiMovie != nil {
			movie, paths, err := RemoveMovie(m.IDs.TMDB, true)
			if err != nil {
				log.Warningf("Could not remove movie from Kodi library: %s", err)
			} else if movie != nil && paths != nil {
				for _, path := range paths {
					xbmcHost.VideoLibraryCleanDirectory(path, "movies", false)
				}
				xbmcHost.VideoLibraryRemoveMovie(kodiMovie.XbmcUIDs.Kodi)
			}
		}
	}

	return nil
}

func syncShowsRemovedBack(shows []*tracker.Item) error {
	xbmcHost, err := xbmc.GetLocalXBMCHost()
	if xbmcHost == nil || err != nil {
		return errors.New("No Kodi instance found")
	}

	for _, s := range shows {
		if s == nil || s.IDs.TMDB == 0 {
			continue
		}

		if kodiShow, err := uid.GetShowByTMDB(s.IDs.TMDB); err == nil && kodiShow != nil {
			show, paths, err := RemoveShow(strconv.Itoa(s.IDs.TMDB), true)
			if err != nil {
				log.Warningf("Could not remove show from Kodi library: %s", err)
			} else if show != nil && paths != nil {
				for _, path := range paths {
					xbmcHost.VideoLibraryCleanDirectory(path, "tvshows", false)
				}
				xbmcHost.VideoLibraryRemoveTVShow(kodiShow.XbmcUIDs.Kodi)
			}
		}
	}

	return nil
}

// ItemsToUID replaces a library container with items.
func ItemsToUID(containerType uid.ContainerType, items []*tracker.Item) {
	defer perf.ScopeTimer()()

	container := uid.NewLibraryContainer()
	for _, i := range items {
		if i == nil {
			continue
		}

		var media uid.MediaItemType = MovieType
		if i.Type != tracker.MovieType {
			media = ShowType
		}
		container.Add(media, toUniqueIDs(i.IDs))
	}

	l := uid.Get()
	l.GetContainer(containerType).Replace(container)
	l.Store()
	log.Debugf("Synced %d items into container type %d", len(items), containerType)
}

func toUniqueIDs(ids tracker.IDs) *uid.UniqueIDs {
	return &uid.UniqueIDs{
		Trakt: ids.Trakt,
		IMDB:  ids.IMDB,
		TMDB:  ids.TMDB,
		TVDB:  ids.TVDB,
	}
}

func watchedToItems(watched []*tracker.WatchedItem) []*tracker.Item {
	ret := make([]*tracker.Item, 0, len(watched))
	for _, w := range watched {
		if w != nil {
			ret = append(ret, &w.Item)
		}
	}
	return ret
}

// SetTrackerListed adds a movie or show to the active tracker's watchlist or collection, or removes it, and drops the
// cached copies of that list.
func SetTrackerListed(item *tracker.Item, loc tracker.Location, add bool) error {
	p := tracker.Active()
	if p == nil {
		return tracker.ErrNotAuthorized
	}
	change := p.Remove
	if add {
		change = p.Add
	}
	if err := change(loc, "", []*tracker.Item{item}); err != nil {
		return err
	}
	list, media := "watchlist", "movies"
	if loc == tracker.LocationCollection {
		list = "collection"
	}
	if item.Type == tracker.ShowType {
		media = "shows"
	}
	for _, prefix := range []string{"com.trakt." + list + "." + media, "com.trakt." + media + "." + list, "page."} {
		database.GetCache().DeleteWithPrefix(database.CommonBucket, []byte(prefix))
	}
	return nil
}

// SyncTracker mirrors a library add or removal of a movie (MovieType) or a show to the tracker location
// chosen in the settings. It does nothing when that sync is off.
func SyncTracker(mediaType, tmdbID int, added bool) {
	c := config.Get()
	item := &tracker.Item{Type: tracker.ShowType, IDs: tracker.IDs{TMDB: tmdbID}}
	on, location, list := c.TraktSyncRemovedShows, c.TraktSyncRemovedShowsLocation, c.TraktSyncRemovedShowsList
	switch {
	case mediaType == MovieType && added:
		on, location, list = c.TraktSyncAddedMovies, c.TraktSyncAddedMoviesLocation, c.TraktSyncAddedMoviesList
	case mediaType == MovieType:
		on, location, list = c.TraktSyncRemovedMovies, c.TraktSyncRemovedMoviesLocation, c.TraktSyncRemovedMoviesList
	case added:
		on, location, list = c.TraktSyncAddedShows, c.TraktSyncAddedShowsLocation, c.TraktSyncAddedShowsList
	}
	if mediaType == MovieType {
		item.Type = tracker.MovieType
	}
	if !on {
		return
	}
	if added {
		tracker.AddTo(tracker.Location(location), list, item)
	} else {
		tracker.RemoveFrom(tracker.Location(location), list, item)
	}
}
