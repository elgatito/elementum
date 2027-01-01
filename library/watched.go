package library

import (
	"errors"
	"fmt"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"
)

var ErrWatchedMetadata = errors.New("could not load watched descendants")

// SetWatched updates the tracker and then the local hierarchy. Resolve descendants first so a
// metadata or tracker failure leaves the local state untouched. Kodi RPCs belong to the caller.
func SetWatched(item tracker.Item, watched bool) error {
	var seasons tmdb.SeasonList
	switch item.Type {
	case tracker.MovieType, tracker.EpisodeType:
	case tracker.ShowType:
		show := tmdb.GetShow(item.IDs.TMDB, config.Get().Language)
		if show == nil || show.ID == 0 {
			return ErrWatchedMetadata
		}
		seasons = append(tmdb.SeasonList(nil), show.Seasons...)
	case tracker.SeasonType:
		seasons = tmdb.SeasonList{{Season: item.Season}}
	default:
		return fmt.Errorf("unsupported watched type: %v", item.Type)
	}
	for i, season := range seasons {
		if season == nil {
			continue
		}
		s := tmdb.GetSeason(item.IDs.TMDB, season.Season, config.Get().Language, false)
		if s == nil || s.ID == 0 {
			return ErrWatchedMetadata
		}
		seasons[i] = s
	}
	if tracker.Active() != nil {
		if err := tracker.SetWatched([]*tracker.WatchedItem{{Item: item}}, watched); err != nil {
			return err
		}
	}
	id, state := item.IDs.TMDB, notSent
	if tracker.Active() != nil {
		state = sent
	}
	regular, complete := 0, 0
	switch item.Type {
	case tracker.MovieType:
		states.set([]watchedKey{{MovieType, id, 0, 0}}, watched, state)
		return nil
	case tracker.EpisodeType:
		states.set([]watchedKey{{EpisodeType, id, item.Season, item.Episode}}, watched, state)
		if !watched {
			playcount.Set(playcount.SeasonType, false, id, item.Season)
		}
	default:
		var episodes []watchedKey
		for _, season := range seasons {
			if season == nil {
				continue
			}
			aired := 0
			for _, episode := range season.Episodes {
				if episode == nil {
					continue
				}
				isAired := isAired(episode)
				if isAired {
					aired++
				}
				if isAired || !watched {
					episodes = append(episodes, watchedKey{EpisodeType, id, season.Season, episode.EpisodeNumber})
				}
			}
			// A bulk mark covers aired episodes; future or undated episodes keep the parent incomplete.
			seasonWatched := watched && aired > 0 && aired == len(season.Episodes)
			playcount.Set(playcount.SeasonType, seasonWatched, id, season.Season)
			if season.Season > 0 && len(season.Episodes) > 0 {
				regular++
				if seasonWatched {
					complete++
				}
			}
		}
		states.set(episodes, watched, state)
	}
	// Keep a known show state even without Kodi or a populated tracker sync container.
	showWatched := bool(playcount.GetWatchedShowByTMDB(id))
	if item.Type == tracker.ShowType {
		showWatched = watched && regular > 0 && regular == complete
	} else if !watched {
		showWatched = false
	}
	playcount.Set(playcount.ShowType, showWatched, id)
	return nil
}

func isAired(e *tmdb.Episode) bool {
	_, isAired := util.AirDateWithAiredCheck(e.AirDate, time.DateOnly, config.Get().ShowEpisodesOnReleaseDay)
	return isAired
}

// KodiWatchedSetter returns nil when the requested item is absent from Kodi's library.
// The caller supplies the host selected for its request.
func KodiWatchedSetter(item tracker.Item) func(h *xbmc.XBMCHost, playcount int) {
	if item.Type == tracker.MovieType {
		if m, err := uid.GetMovieByTMDB(item.IDs.TMDB); err == nil && m != nil {
			return func(h *xbmc.XBMCHost, pc int) { h.SetMovieDetails(m.ID, xbmc.Watched(pc, time.Now())) }
		}
		return nil
	}
	show, err := uid.GetShowByTMDB(item.IDs.TMDB)
	if err != nil || show == nil {
		return nil
	}
	// Kodi rejects a play count of a season, and ignores that of a show
	var episodes []*uid.Episode
	for _, e := range show.Episodes {
		if item.Type == tracker.ShowType || e.Season == item.Season && (item.Type == tracker.SeasonType || e.Episode == item.Episode) {
			episodes = append(episodes, e)
		}
	}
	if len(episodes) == 0 {
		return nil
	}
	return func(h *xbmc.XBMCHost, pc int) {
		seasons := map[int]*tmdb.Season{}
		for _, e := range episodes {
			// As in SetWatched, a season or a show marks only what is aired
			if pc > 0 && item.Type != tracker.EpisodeType {
				if _, ok := seasons[e.Season]; !ok {
					seasons[e.Season] = tmdb.GetSeason(item.IDs.TMDB, e.Season, config.Get().Language, false)
				}
				if s := seasons[e.Season]; s != nil {
					if episode := s.GetEpisode(e.Episode); episode != nil && !isAired(episode) {
						continue
					}
				}
			}
			h.SetEpisodeDetails(e.ID, xbmc.Watched(pc, time.Now()))
		}
	}
}
