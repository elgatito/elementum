package library

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cespare/xxhash/v2"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/xbmc"
)

// Elementum keeps the watched state of movies and episodes itself; the tracker and Kodi follow it. What they say
// counts only if it changed since it was last seen there. If it did not change but differs from Elementum's state,
// they are behind (ie. Kodi was off, or the tracker was down) and get that state.

const (
	// scrobbleDelay is the time a tracker gets to show a scrobbled video as watched.
	scrobbleDelay = 2 * time.Minute
	// rewatchDelay is the difference of dates that makes another watch of a movie.
	rewatchDelay = time.Hour
)

// kodiConfirmDelay is how long a change in Kodi has to last. An item can lose its state for a moment while Kodi
// refreshes it, so its notifications only make Elementum look, and look again.
var kodiConfirmDelay = 10 * time.Second

// Values of database.WatchedItem.Sent
const (
	notSent = iota
	// scrobbled is sent again if the tracker does not show it after scrobbleDelay.
	scrobbled
	// sent is never sent again: a tracker that takes it but does not show it does not know the video.
	sent
)

// watchedKey is a movie or an episode. id is the TMDB ID of the movie or of the show.
type watchedKey struct{ mediaType, id, season, episode int }

func (k watchedKey) ids() []int {
	if k.mediaType == MovieType {
		return []int{k.id}
	}
	return []int{k.id, k.season, k.episode}
}

// kodiVideo is a movie or an episode in the Kodi library.
type kodiVideo struct {
	watchedKey
	uids      *uid.UniqueIDs
	resume    *uid.Resume
	playcount int
	show      int    // Kodi ID of the show
	kodiKey   string // see kodiPrefix. A Kodi item that is removed and added again has another one.
}

func kodiPrefix(mediaType, kodiID int) string {
	return fmt.Sprintf("%d_%d_", mediaType, kodiID)
}

func newKodiVideo(k watchedKey, uids *uid.UniqueIDs, resume *uid.Resume, file string, show int) kodiVideo {
	return kodiVideo{k, uids, resume, uids.Playcount, show, fmt.Sprintf("%s%x", kodiPrefix(k.mediaType, uids.Kodi), xxhash.Sum64String(file))}
}

// kodiMovies returns the movies with these Kodi IDs, or all. The TMDB ID of those that are not identified yet is 0.
func kodiMovies(ids ...int) (ret []kodiVideo) {
	l := uid.Get()
	mu := l.GetMutex(uid.MoviesMutex)
	mu.RLock()
	defer mu.RUnlock()

	for _, m := range l.Movies {
		if len(ids) != 0 && !slices.Contains(ids, m.ID) {
			continue
		}
		ret = append(ret, newKodiVideo(watchedKey{mediaType: MovieType, id: m.UIDs.TMDB}, m.UIDs, m.Resume, m.File, 0))
	}
	return
}

// kodiEpisodes returns the episodes of shows, which are their Kodi IDs, or of all shows.
func kodiEpisodes(shows ...int) (ret []kodiVideo) {
	wanted := map[int]bool{}
	for _, id := range shows {
		wanted[id] = true
	}
	l := uid.Get()
	mu := l.GetMutex(uid.ShowsMutex)
	mu.RLock()
	defer mu.RUnlock()

	for _, s := range l.Shows {
		if len(shows) != 0 && !wanted[s.ID] {
			continue
		}
		for _, e := range s.Episodes {
			ret = append(ret, newKodiVideo(watchedKey{EpisodeType, s.UIDs.TMDB, e.Season, e.Episode}, e.UIDs, e.Resume, e.File, s.ID))
		}
	}
	return
}

func kodiVideos(mediaType int) []kodiVideo {
	if mediaType == MovieType {
		return kodiMovies()
	}
	return kodiEpisodes()
}

// watchedStates are the states Elementum holds, and what it needs to tell a change from an old state.
type watchedStates struct {
	mu     sync.Mutex // taken before the mutexes of the library and of playcount
	items  map[watchedKey]*database.WatchedItem
	kodi   map[string]bool  // state last seen in Kodi, by kodiKey
	doubts map[string]doubt // changes in Kodi to be confirmed, by kodiKey
}

type doubt struct {
	watchedKey
	isLost bool // watched before
	since  time.Time
}

var (
	states watchedStates

	// sendWatchedNow makes the next tracker sync ignore the minimal interval, as the user changed something.
	sendWatchedNow atomic.Bool
)

// load needs mu. The states are read once, before their first use.
func (s *watchedStates) load() {
	if s.items != nil {
		return
	}
	s.items, s.kodi, s.doubts = map[watchedKey]*database.WatchedItem{}, map[string]bool{}, map[string]doubt{}
	if database.GetStormDB() == nil {
		return
	}
	var rows []*database.WatchedItem
	if err := database.GetStormDB().All(&rows); err != nil {
		log.Warningf("Could not read the watched states: %s", err)
	}
	for _, i := range rows {
		k := watchedKey{i.MediaType, i.TMDB, i.Season, i.Episode}
		s.items[k] = i
		playcount.Set(k.mediaType, i.Watched, k.ids()...)
	}
	if cache.NewDBStore().Get(cache.LibraryKodiWatchedKey, &s.kodi); s.kodi == nil {
		s.kodi = map[string]bool{}
	}
}

// save needs mu.
func (s *watchedStates) save(changed, removed []*database.WatchedItem) {
	if len(changed)+len(removed) == 0 || database.GetStormDB() == nil {
		return
	}
	err := func() error {
		tx, err := database.GetStormDB().Begin(true)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, i := range changed {
			if err := tx.Save(i); err != nil {
				return err
			}
		}
		for _, i := range removed {
			if err := tx.DeleteStruct(i); err != nil {
				return err
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		log.Warningf("Could not save the watched states: %s", err)
	}
}

// saveKodi needs mu.
func (s *watchedStates) saveKodi() {
	if err := cache.NewDBStore().Set(cache.LibraryKodiWatchedKey, s.kodi, cache.LibraryKodiWatchedExpire); err != nil {
		log.Warningf("Could not save the watched states of Kodi: %s", err)
	}
}

// change needs mu, and the returned item has to be saved.
func (s *watchedStates) change(k watchedKey, watched bool, at time.Time, sent int) *database.WatchedItem {
	i := s.items[k]
	if i == nil {
		i = &database.WatchedItem{
			Key:       strings.Trim(fmt.Sprint(append([]int{k.mediaType}, k.ids()...)), "[]"),
			MediaType: k.mediaType, TMDB: k.id, Season: k.season, Episode: k.episode,
		}
		s.items[k] = i
	}
	if i.Sent != notSent && i.Watched != watched {
		i.Tracker = i.Watched // it was sent, so the tracker has it, and has to get the new state too
	}
	i.Watched, i.WatchedAt, i.ChangedAt, i.Sent = watched, at, time.Now(), sent
	playcount.Set(k.mediaType, watched, k.ids()...)
	return i
}

// set is a change made in Elementum.
func (s *watchedStates) set(keys []watchedKey, watched bool, sent int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()

	var changed []*database.WatchedItem
	for _, k := range keys {
		if k.id != 0 {
			changed = append(changed, s.change(k, watched, time.Now(), sent))
		}
	}
	s.save(changed, nil)
}

// fromTracker takes over what changed on the tracker. list has everything watched there, with the dates. isFirst is
// the first look at this account, which unmarks nothing. It returns the movies that were watched once more.
func (s *watchedStates) fromTracker(mediaType int, list map[watchedKey]time.Time, isFirst bool) map[watchedKey]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()

	var changed, removed []*database.WatchedItem
	if isFirst {
		// What only another tracker or account said must not get into this one
		inKodi := map[watchedKey]bool{}
		for _, v := range kodiVideos(mediaType) {
			inKodi[v.watchedKey] = true
		}
		for k, i := range s.items {
			if k.mediaType == mediaType && i.Watched && i.Tracker && !inKodi[k] {
				delete(s.items, k)
				removed = append(removed, i)
			}
		}
	}

	rewatched := map[watchedKey]bool{}
	for k, i := range s.items {
		if k.mediaType != mediaType {
			continue
		}
		at, watched := list[k]
		before := *i
		isNew := watched != i.Watched && (watched && (isFirst || at.After(i.ChangedAt)) ||
			!isFirst && i.Sent == notSent && watched != i.Tracker)
		switch {
		case isNew:
			s.change(k, watched, at, notSent)
			i.Tracker = watched
		case watched == i.Watched || isFirst:
			i.Tracker, i.Sent = watched, notSent
			if watched && at.After(i.WatchedAt) {
				if mediaType == MovieType && !i.WatchedAt.IsZero() && at.After(i.WatchedAt.Add(rewatchDelay)) {
					rewatched[k] = true
				}
				i.WatchedAt = at
			}
		case i.Sent == scrobbled:
			if time.Since(i.ChangedAt) > scrobbleDelay {
				i.Tracker, i.Sent = watched, notSent
			}
		default:
			i.Tracker = watched
		}
		if *i != before {
			changed = append(changed, i)
		}
	}
	for k, at := range list {
		if s.items[k] == nil {
			i := s.change(k, true, at, notSent)
			i.Tracker = true
			changed = append(changed, i)
		}
	}
	s.save(changed, removed)
	return rewatched
}

// needsSending: the state has to be sent to the tracker.
func needsSending(i *database.WatchedItem) bool {
	return i.Watched != i.Tracker && i.Sent != sent
}

// hasUnsent reports whether the tracker is behind, if it is wanted to follow at all.
func (s *watchedStates) hasUnsent(mediaType int) bool {
	c := config.Get()
	if !c.TraktSyncWatched || !c.TraktSyncWatchedBack || c.LibraryReadOnly {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()

	for k, i := range s.items {
		if k.mediaType == mediaType && needsSending(i) {
			return true
		}
	}
	return false
}

// toTracker sends the states the tracker is behind with. Call it right after fromTracker with a new list: an item
// that was watched there in the meantime would get a second play.
func (s *watchedStates) toTracker(p tracker.Provider, mediaType int) {
	for _, watched := range []bool{false, true} {
		var items []*tracker.WatchedItem
		var before []database.WatchedItem
		s.mu.Lock()
		for k, i := range s.items {
			if k.mediaType == mediaType && i.Watched == watched && needsSending(i) && i.Sent != scrobbled {
				item := tracker.Item{Type: tracker.MediaType(mediaType), IDs: tracker.IDs{TMDB: k.id}, Season: k.season, Episode: k.episode}
				items = append(items, &tracker.WatchedItem{Item: item, LastWatchedAt: i.WatchedAt, Undated: watched && i.WatchedAt.IsZero()})
				before = append(before, *i)
			}
		}
		s.mu.Unlock()
		if len(items) == 0 {
			continue
		}
		log.Infof("Sending %d items to %s as watched: %v", len(items), p.Name(), watched)
		if err := p.SetWatched(items, watched); err != nil {
			log.Warningf("Could not send the watched states to %s, the next sync tries again: %s", p.Name(), err)
			continue
		}

		s.mu.Lock()
		var changed []*database.WatchedItem
		for _, b := range before {
			// Unless it changed while it was sent
			if i := s.items[watchedKey{b.MediaType, b.TMDB, b.Season, b.Episode}]; i != nil && *i == b {
				i.Sent = sent
				changed = append(changed, i)
			}
		}
		s.save(changed, nil)
		s.mu.Unlock()
	}
}

// inKodi needs mu. It is the last known state in Kodi: the copy of its library in memory can be older than what was
// written to Kodi since.
func (s *watchedStates) inKodi(v kodiVideo) bool {
	if seen, isKnown := s.kodi[v.kodiKey]; isKnown {
		return seen
	}
	return v.playcount > 0
}

// fromKodi takes over what the user changed in Kodi, and returns the videos Kodi is behind with. readAt is when
// their request to Kodi was sent. If it is zero, they were not read again and can't show a change.
func (s *watchedStates) fromKodi(videos []kodiVideo, readAt time.Time) (behind []kodiVideo, isChanged bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	videos = slices.DeleteFunc(videos, func(v kodiVideo) bool { return v.id == 0 }) // not identified yet

	var changed []*database.WatchedItem
	var confirmed []kodiVideo
	isSeen := false
	see := func(v kodiVideo) {
		if old, ok := s.kodi[v.kodiKey]; !ok || old != (v.playcount > 0) {
			s.kodi[v.kodiKey] = v.playcount > 0
			isSeen = true
		}
		delete(s.doubts, v.kodiKey)
	}
	var doubted []kodiVideo

	read := videos
	if readAt.IsZero() {
		read = nil
	}
	for _, v := range read {
		watched := v.playcount > 0
		seen, isKnown := s.kodi[v.kodiKey]
		i := s.items[v.watchedKey]
		switch {
		case i == nil && watched:
			changed = append(changed, s.change(v.watchedKey, true, time.Time{}, notSent))
			see(v)
		case i == nil || watched == i.Watched:
			see(v)
		case isKnown && watched != seen:
			if d, ok := s.doubts[v.kodiKey]; ok && !readAt.Before(d.since.Add(kodiConfirmDelay)) {
				confirmed = append(confirmed, v)
			} else if !ok {
				s.doubts[v.kodiKey] = doubt{v.watchedKey, seen, time.Now()}
				doubted = append(doubted, v)
			}
		}
	}

	if len(confirmed) > 0 && s.isNewLibrary() {
		log.Warningf("Kodi lost the watched state of %d videos at once, marking them again", len(s.doubts))
		clear(s.kodi)
		clear(s.doubts)
		isSeen = true
	} else {
		for _, v := range confirmed {
			log.Infof("Changed in Kodi: %v, watched: %v", v.watchedKey, v.playcount > 0)
			changed = append(changed, s.change(v.watchedKey, v.playcount > 0, time.Now(), notSent))
			see(v)
		}
	}
	s.save(changed, nil)
	if isSeen {
		s.saveKodi()
	}

	if len(doubted) > 0 {
		time.AfterFunc(kodiConfirmDelay, func() {
			for _, v := range doubted {
				if v.mediaType == MovieType {
					PlanMovieUpdate(v.uids.Kodi)
				} else {
					PlanShowUpdate(v.show)
				}
			}
		})
	}
	for _, v := range videos {
		_, isDoubted := s.doubts[v.kodiKey]
		if i := s.items[v.watchedKey]; i != nil && i.Watched != s.inKodi(v) && !isDoubted {
			behind = append(behind, v)
		}
	}
	return behind, len(changed) > 0
}

// isNewLibrary needs mu. It tells a new Kodi library, whose items can get the IDs they had before, from a user that
// unmarks videos: most of the watched movies or episodes, of several titles, are not watched anymore. Taking that
// over would delete the history on the tracker.
func (s *watchedStates) isNewLibrary() bool {
	for _, mediaType := range []int{MovieType, EpisodeType} {
		lost, titles := 0, map[int]bool{}
		for _, d := range s.doubts {
			if d.mediaType == mediaType && d.isLost {
				lost++
				titles[d.id] = true
			}
		}
		watched, prefix := 0, fmt.Sprintf("%d_", mediaType)
		for k, isWatched := range s.kodi {
			if isWatched && strings.HasPrefix(k, prefix) {
				watched++
			}
		}
		if len(titles) > 2 && lost*2 > watched {
			return true
		}
	}
	return false
}

// toKodi marks videos in the Kodi library as Elementum has them. It is one request for each, so it can take a while.
func (s *watchedStates) toKodi(xbmcHost *xbmc.XBMCHost, videos []kodiVideo, isRewatched bool) {
	if xbmcHost == nil || config.Get().LibraryReadOnly || len(videos) == 0 {
		return
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.saveKodi()
	}()

	failures := 0
	for _, v := range videos {
		s.mu.Lock()
		i := s.items[v.watchedKey]
		if i == nil || (i.Watched == s.inKodi(v) && !isRewatched) {
			s.mu.Unlock()
			continue
		}
		watched, at := i.Watched, i.WatchedAt
		s.mu.Unlock()

		if at.IsZero() {
			at = time.Now()
		}
		playcount, answer := 0, ""
		switch {
		case watched && v.mediaType == MovieType:
			playcount = v.playcount + 1
			answer = xbmcHost.SetMovieWatchedWithDate(v.uids.Kodi, playcount, 0, 0, at.Local())
		case watched:
			playcount = 1
			answer = xbmcHost.SetEpisodeWatchedWithDate(v.uids.Kodi, playcount, 0, 0, at.Local())
		case v.mediaType == MovieType:
			answer = xbmcHost.SetMoviePlaycount(v.uids.Kodi, 0)
		default:
			answer = xbmcHost.SetEpisodePlaycount(v.uids.Kodi, 0)
		}
		if answer != "OK" {
			log.Warningf("Kodi did not mark %v as watched: %v, the next sync tries again", v.watchedKey, watched)
			if failures++; failures == 3 {
				return
			}
			continue
		}
		failures = 0

		mutex := uid.ShowsMutex
		if v.mediaType == MovieType {
			mutex = uid.MoviesMutex
		}
		mu := uid.Get().GetMutex(mutex)
		mu.Lock()
		v.uids.Playcount = playcount
		if watched && v.resume != nil {
			*v.resume = uid.Resume{}
		}
		mu.Unlock()

		s.mu.Lock()
		s.kodi[v.kodiKey] = watched
		delete(s.doubts, v.kodiKey)
		s.mu.Unlock()
	}
}

// forgetKodi makes Elementum's state win for the items of the Kodi library that match, as if they were new.
func (s *watchedStates) forgetKodi(match func(kodiKey string) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()

	before := len(s.kodi)
	maps.DeleteFunc(s.kodi, func(k string, _ bool) bool { return match(k) })
	maps.DeleteFunc(s.doubts, func(k string, _ doubt) bool { return match(k) })
	if len(s.kodi) != before {
		s.saveKodi()
	}
}

// keepKodi forgets the items that are not in the Kodi library anymore. videos are all of this type.
func (s *watchedStates) keepKodi(mediaType int, videos []kodiVideo) {
	keep := make(map[string]bool, len(videos))
	for _, v := range videos {
		keep[v.kodiKey] = true
	}
	prefix := fmt.Sprintf("%d_", mediaType)
	s.forgetKodi(func(k string) bool { return strings.HasPrefix(k, prefix) && !keep[k] })
}

// syncKodiWatched brings videos of the Kodi library and Elementum together, see fromKodi.
func syncKodiWatched(xbmcHost *xbmc.XBMCHost, videos []kodiVideo, readAt time.Time) {
	behind, isChanged := states.fromKodi(videos, readAt)
	states.toKodi(xbmcHost, behind, false)
	if isChanged {
		sendWatchedNow.Store(true)
		PlanTrackerUpdate()
	}
}

// ForgetKodi is called when Kodi adds or removes an item: what was seen there before says nothing about a new one.
func ForgetKodi(mediaType, kodiID int) {
	prefix := kodiPrefix(mediaType, kodiID)
	states.forgetKodi(func(k string) bool { return strings.HasPrefix(k, prefix) })
}

// IsKodiWatchedKnown reports whether a play count from a notification of Kodi is no news, ie. as Elementum set it.
func IsKodiWatchedKnown(mediaType, kodiID, playcount int) bool {
	states.mu.Lock()
	defer states.mu.Unlock()
	states.load()

	prefix := kodiPrefix(mediaType, kodiID)
	for k, watched := range states.kodi {
		if strings.HasPrefix(k, prefix) {
			return watched == (playcount > 0)
		}
	}
	return false
}

// Played marks a video as watched after its playback. If its scrobble does not do that on the tracker, it is sent
// there now, or by the next sync when that fails.
func Played(item tracker.Item, isScrobbled bool) {
	state := notSent
	if isScrobbled {
		state = scrobbled
	} else if tracker.Active() != nil && tracker.SetWatched([]*tracker.WatchedItem{{Item: item}}, true) == nil {
		state = sent
	}
	k := watchedKey{MovieType, item.IDs.TMDB, 0, 0}
	if item.Type == tracker.EpisodeType {
		k = watchedKey{EpisodeType, item.IDs.TMDB, item.Season, item.Episode}
	}
	states.set([]watchedKey{k}, true, state)
}

// refreshTrackerWatched takes over the changes made on the tracker, and brings Kodi and then the tracker up to date.
func refreshTrackerWatched(xbmcHost *xbmc.XBMCHost, p tracker.Provider, mediaType int, isRefreshNeeded bool) error {
	t := tracker.MovieType
	if mediaType == EpisodeType {
		t = tracker.ShowType
	}

	// Dropped with the account, see tracker.ClearState
	cacheStore, syncedKey, synced := cache.NewDBStore(), fmt.Sprintf("com.tracker.%s.watched.%d", p.ID(), mediaType), false
	cacheStore.Get(syncedKey, &synced)
	hasUnsent := states.hasUnsent(mediaType)
	isNew := isRefreshNeeded || !synced || hasUnsent

	current, err := p.Watched(t, isNew)
	if err != nil {
		log.Warningf("Got error from getting watched %ss: %s", ItemTypes[mediaType], err)
		return err
	} else if len(current) == 0 {
		// Rather a failure of the tracker than an account with nothing watched, and it would unmark everything
		return nil
	}

	if isNew {
		list := map[watchedKey]time.Time{}
		for _, w := range current {
			if w == nil {
				continue
			}
			id := tmdbID(t, w.IDs)
			if id == 0 {
				continue
			} else if mediaType == MovieType {
				list[watchedKey{MovieType, id, 0, 0}] = w.LastWatchedAt
			}
			for _, e := range w.Episodes {
				if e.Plays > 0 {
					list[watchedKey{EpisodeType, id, e.Season, e.Number}] = e.LastWatchedAt
				}
			}
		}
		rewatched := states.fromTracker(mediaType, list, !synced)
		cacheStore.Set(syncedKey, true, tracker.StateExpire)

		if len(rewatched) > 0 {
			videos := slices.DeleteFunc(kodiVideos(mediaType), func(v kodiVideo) bool { return !rewatched[v.watchedKey] })
			states.toKodi(xbmcHost, videos, true)
		}
	}

	syncKodiWatched(xbmcHost, kodiVideos(mediaType), time.Time{})
	if isNew && states.hasUnsent(mediaType) {
		states.toTracker(p, mediaType)
	}

	if mediaType == MovieType {
		ItemsToUID(uid.WatchedMoviesContainer, watchedToItems(current))
		return nil
	}
	items := uid.NewLibraryContainer()
	forEach(current, func(s *tracker.WatchedItem) { addWatchedShow(items, s) })
	uid.Get().GetContainer(uid.WatchedShowsContainer).Replace(items)
	uid.Get().Store()
	return nil
}

// tmdbID finds the TMDB ID of an item of the tracker, which can have only an IMDB ID, in the Kodi library.
func tmdbID(t tracker.MediaType, ids tracker.IDs) int {
	if ids.TMDB != 0 || ids.IMDB == "" {
		return ids.TMDB
	}
	if t == tracker.MovieType {
		if m, err := uid.GetMovieByIMDB(ids.IMDB); err == nil {
			return m.UIDs.TMDB
		}
	} else if s, err := uid.GetShowByIMDB(ids.IMDB); err == nil {
		return s.UIDs.TMDB
	}
	return 0
}
