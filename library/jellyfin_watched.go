package library

import (
	"encoding/json"
	"maps"
	"sync"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/jellyfin"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/xbmc"
)

const (
	jellyfinPlayedKey    = "jellyfin.played" // JSON map of item key to the Jellyfin played state last seen
	jellyfinWatchedEvery = 5 * time.Minute
)

var jellyfinWatchedMu sync.Mutex // one run at a time

// watchedOps are what a run reads and changes, so the decisions can be tested without Jellyfin or trackers.
type watchedOps struct {
	local    func(ref jellyfin.Ref) (watched, known bool) // known: watched, or explicitly unwatched since the last refresh
	setLocal func(ref jellyfin.Ref, watched bool) error
	setJF    func(itemID string, played bool) error
}

// reconcile decides per item which side changed and copies it to the other. prev is the Jellyfin state seen last
// run; the result is the state to store. An item whose copy failed keeps its old state, so the next run retries.
func reconcile(items map[string]jellyfin.Played, prev map[string]bool, ops watchedOps) (next map[string]bool, changed int) {
	next = make(map[string]bool, len(items))
	for key, it := range items {
		p, seen := prev[key]
		local, known := ops.local(it.Ref)
		state := it.Played
		var err error
		switch {
		case seen && it.Played != p: // changed in Jellyfin
			if it.Played != local {
				err = ops.setLocal(it.Ref, it.Played)
				changed++
			}
		case !seen: // first sight: union, never unmark
			if it.Played && !local {
				err = ops.setLocal(it.Ref, true)
				changed++
			} else if local && !it.Played {
				err = ops.setJF(it.ID, true)
				state = true
				changed++
			}
		// Unchanged in Jellyfin: Elementum wins. "Not watched" can also be unknown: only an item that was unmarked is
		// unmarked in Jellyfin.
		case local != it.Played && (local || known):
			err = ops.setJF(it.ID, local)
			state = local
			changed++
		}
		if err != nil {
			log.Warningf("Jellyfin watched sync of %s failed, will retry: %s", key, err)
			if seen {
				next[key] = p
			}
			continue
		}
		next[key] = state
	}
	return next, changed
}

// SyncJellyfinWatched makes watched state agree between Jellyfin and Elementum. Nothing changes if Jellyfin
// cannot be read.
func SyncJellyfinWatched() {
	c := config.Get()
	if c.JellyfinURL == "" || c.JellyfinAPIKey == "" || c.JellyfinLibraryPath == "" {
		return
	}
	jellyfinWatchedMu.Lock()
	defer jellyfinWatchedMu.Unlock()

	user, err := jellyfin.UserID()
	if err != nil {
		log.Warningf("Jellyfin watched sync: %s", err)
		return
	}
	items, err := jellyfin.PlayedItems(user)
	if err != nil {
		log.Warningf("Jellyfin watched sync: %s", err)
		return
	}

	prev := map[string]bool{}
	db := database.GetCache()
	if db != nil {
		if b, err := db.GetBytes(database.CommonBucket, jellyfinPlayedKey); err == nil && len(b) > 0 {
			json.Unmarshal(b, &prev)
		}
	}

	next, changed := reconcile(items, prev, watchedOps{
		local: func(r jellyfin.Ref) (bool, bool) {
			if r.Movie {
				return bool(playcount.GetWatchedMovieByTMDB(r.ID)), playcount.Known(playcount.MovieType, r.ID)
			}
			return bool(playcount.GetWatchedEpisodeByTMDB(r.ID, r.Season, r.Episode)),
				playcount.Known(playcount.EpisodeType, r.ID, r.Season, r.Episode)
		},
		setLocal: func(r jellyfin.Ref, watched bool) error {
			item := tracker.Item{Type: tracker.MovieType, IDs: tracker.IDs{TMDB: r.ID}}
			if !r.Movie {
				item = tracker.Item{Type: tracker.EpisodeType, Season: r.Season, Episode: r.Episode, IDs: tracker.IDs{TMDB: r.ID}}
			}
			return SetWatched(item, watched)
		},
		setJF: func(id string, played bool) error { return jellyfin.SetPlayed(user, id, played) },
	})
	if changed > 0 {
		log.Infof("Jellyfin watched sync changed %d items", changed)
		xbmcHost, _ := xbmc.GetLocalXBMCHost()
		syncKodiWatched(xbmcHost, append(kodiMovies(), kodiEpisodes()...), time.Time{})
	}
	if db != nil && !maps.Equal(next, prev) {
		if b, err := json.Marshal(next); err == nil {
			if err := db.SetBytes(database.CommonBucket, jellyfinPlayedKey, b); err != nil {
				log.Warningf("Could not store the Jellyfin watched state: %s", err)
			}
		}
	}
}

// jellyfinWatchedLoop runs the sync once soon after start and then every few minutes, until the library closes.
func jellyfinWatchedLoop() {
	closing := closer.C()
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-closing:
			return
		case <-timer.C:
			SyncJellyfinWatched()
			timer.Reset(jellyfinWatchedEvery)
		}
	}
}
