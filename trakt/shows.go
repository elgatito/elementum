package trakt

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // Windows and small systems have no time zones that Go can read

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"

	"github.com/anacrolix/missinggo/perf"
	"github.com/jmcvetta/napping"
)

// GetSeasonEpisodes ...
func GetSeasonEpisodes(showID, seasonNumber int) (episodes []*Episode) {
	defer perf.ScopeTimer()()

	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         fmt.Sprintf("shows/%d/seasons/%d", showID, seasonNumber),
		Header:      GetAvailableHeader(),
		Params:      napping.Params{"extended": "full"}.AsUrlValues(),
		Result:      &episodes,
		Description: "show season episodes",

		Cache:       true,
		CacheExpire: cache.CacheExpireLong,
	}

	if err := req.Do(); err != nil {
		log.Error(err)
	}
	return
}

func showsList(endPoint string, refresh bool, expire time.Duration, date func(*ListItem) time.Time) ([]*Show, error) {
	return mediaList(endPoint, 100, refresh, expire, date, (*ListItem).show)
}

// TopShows reads a page of a Trakt show chart, and the length of the chart.
func TopShows(chart string, page, perPage int) ([]*Show, int, error) {
	return topList("shows", chart, page, perPage, (*ListItem).show)
}

// WatchlistShows ...
func WatchlistShows(refresh bool) ([]*Show, error) {
	return showsList("sync/watchlist/shows", refresh, cache.TraktShowsWatchlistExpire, nil)
}

// CollectionShows ...
func CollectionShows(refresh bool) ([]*Show, error) {
	return showsList("sync/collection/shows", refresh, cache.TraktShowsCollectionExpire, func(i *ListItem) time.Time { return i.LastCollectedAt })
}

// ListItemsShows reads the shows of a user's list.
func ListItemsShows(user, listID string) ([]*Show, error) {
	return showsList(listURL(user, listID)+"/items/shows", listChanged(user, listID, "shows"), cache.TraktShowsListExpire, nil)
}

// HiddenShows lists the shows hidden from a section of Trakt, such as progress_watched.
func HiddenShows(section string, refresh bool) ([]*Show, error) {
	hidden, err := PaginatedRequest[ListItem]("users/hidden/"+section, napping.Params{"type": "show", "limit": "100"}, refresh, cache.TraktShowsHiddenProgressExpire)
	return pick(hidden, (*ListItem).show), err
}

// CalendarShows reads a page of a show calendar, and the length of the calendar.
func CalendarShows(path string, page int) ([]*CalendarShow, int, error) {
	if IsMyCalendar(path) {
		return calendar[CalendarShow](path, page, cache.TraktShowsCalendarMyExpire,
			tracker.ShowsWatchlisted, tracker.EpisodesWatchlisted, tracker.EpisodesCollected, tracker.EpisodesWatched)
	}
	return calendar[CalendarShow](path, page, cache.TraktShowsCalendarAllExpire)
}

// WatchedShows ...
func WatchedShows(refresh bool) ([]*WatchedShow, error) {
	return PaginatedRequest[WatchedShow]("sync/watched/shows", napping.Params{"limit": "100", "extended": "full,progress"}, refresh, cache.TraktShowsWatchedExpire)
}

// HistoryShows is WatchedShows without the watched episodes.
func HistoryShows(refresh bool) ([]*Show, error) {
	watched, err := WatchedShows(refresh)
	return pick(watched, func(w *WatchedShow) *Show { return w.Show }), err
}

// PausedShows ...
func PausedShows(refresh bool) (shows []*PausedEpisode, err error) {
	err = Request("sync/playback/episodes", napping.Params{"extended": "full"}, refresh, true, cache.TraktShowsPausedExpire, &shows)
	return shows, err
}

// WatchedShowsProgress finds the next episode of the watched shows, the last watched show first. It reads them again when
// refresh is set, as an episode was watched since.
func WatchedShowsProgress(refresh bool) ([]*ProgressShow, error) {
	defer perf.ScopeTimer()()

	if err := Authorized(); err != nil {
		return nil, err
	}

	hidden := map[int]bool{}
	var wg sync.WaitGroup
	if config.Get().TraktSyncHidden {
		wg.Go(func() {
			list, _ := HiddenShows("progress_watched", false)
			for _, s := range list {
				if s.IDs != nil {
					hidden[s.IDs.Trakt] = true
				}
			}
		})
	}

	shows, err := allPages(func(page int) (shows []*WatchedProgressShow, headers http.Header, err error) {
		req := &reqapi.Request{
			API:    reqapi.TraktAPI,
			URL:    "sync/progress/watched",
			Header: GetAuthenticatedHeader(),
			Params: napping.Params{
				"hide_completed": "true",
				"extended":       "full",
				"limit":          "250",
				"page":           strconv.Itoa(page),
			}.AsUrlValues(),
			Result:      &shows,
			Description: "progress of watched shows",

			// Only an episode that aired since can be missing from an expired page
			Cache:            true,
			CacheExpire:      cache.TraktWatchedShowsProgressExpire,
			CacheStale:       cache.CacheStaleKeep,
			AllowStale:       true,
			CacheForceExpire: refresh,
		}
		err = req.Do()
		return shows, req.ResponseHeader, err
	})
	wg.Wait()
	if err != nil {
		log.Errorf("Error getting the progress of watched shows: %v", err)
		return nil, err
	}

	shows = slices.DeleteFunc(shows, func(s *WatchedProgressShow) bool {
		if s.Show == nil || s.Show.IDs == nil || hidden[s.Show.IDs.Trakt] || s.Progress == nil {
			return true
		}
		next := s.Progress.NextEpisode
		// Trakt also lists shows of which nothing was watched, they have no date
		return s.Progress.LastWatchedAt.IsZero() || next == nil || next.Number == 0 || next.Season == 0
	})
	slices.SortStableFunc(shows, func(a, b *WatchedProgressShow) int {
		return b.Progress.LastWatchedAt.Compare(a.Progress.LastWatchedAt)
	})
	return pick(shows, func(s *WatchedProgressShow) *ProgressShow {
		return &ProgressShow{Show: s.Show, Episode: s.Progress.NextEpisode}
	}), nil
}

// InAirZone returns t in the time zone the show airs in. Trakt's times are in UTC, where an American evening is already the next day.
func (show *Show) InAirZone(t time.Time) time.Time {
	if show.Airs != nil {
		if zone, err := time.LoadLocation(show.Airs.Timezone); err == nil {
			return t.In(zone)
		}
	}
	return t
}

// airDay returns the day of a first_aired of the show or its episodes, like TMDB's air dates. It is empty without a date.
func (show *Show) airDay(firstAired string) string {
	aired, err := time.Parse(time.RFC3339, firstAired)
	if err != nil {
		return ""
	}
	return show.InAirZone(aired).Format(time.DateOnly)
}

// ToListItem ...
func (show *Show) ToListItem() (item *xbmc.ListItem) {
	defer perf.ScopeTimer()()

	var tmdbShow *tmdb.Show
	if show.IDs.TMDB != 0 {
		if tmdbShow = tmdb.ListedShowWithArt(show.IDs.TMDB, config.Get().Language); tmdbShow != nil {
			if !config.Get().ForceUseTrakt {
				item = tmdbShow.ToListItem()
			}
		}
	}
	if item == nil {
		aired := show.airDay(show.FirstAired)
		item = &xbmc.ListItem{
			Label: show.Title,
			Info: &xbmc.ListItemInfo{
				Count:         rand.Int(),
				Title:         show.Title,
				OriginalTitle: show.Title,
				Year:          show.Year,
				Date:          aired,
				Aired:         aired,
				Premiered:     aired,
				Genre:         show.Genres,
				Plot:          show.Overview,
				PlotOutline:   show.Overview,
				TagLine:       show.TagLine,
				Rating:        show.Rating,
				Votes:         strconv.Itoa(show.Votes),
				Duration:      show.Runtime * 60 * show.AiredEpisodes,
				MPAA:          show.Certification,
				Code:          show.IDs.IMDB,
				IMDBNumber:    show.IDs.IMDB,
				Trailer:       util.TrailerURL(show.Trailer),
				PlayCount:     playcount.GetWatchedShowByTMDB(show.IDs.TMDB).Int(),
				DBTYPE:        "tvshow",
				Mediatype:     "tvshow",
				Studio:        []string{show.Network},
			},
			Properties: &xbmc.ListItemProperties{
				TotalEpisodes: strconv.Itoa(show.AiredEpisodes),
			},
			UniqueIDs: &xbmc.UniqueIDs{
				TMDB: strconv.Itoa(show.IDs.TMDB),
			},
		}
		if tmdbShow != nil {
			tmdbShow.SetArt(item)
		}
	}

	if ls, err := uid.GetShowByTMDB(show.IDs.TMDB); ls != nil && err == nil {
		item.Info.DBID = ls.UIDs.Kodi
	}

	if config.Get().ShowUnwatchedEpisodesNumber && item.Properties != nil && tmdbShow != nil {
		totalEpisodes := tmdbShow.CountEpisodesNumber()
		tmdbShow.NumberOfEpisodes = totalEpisodes // what a watched show counts as watched
		item.Properties.TotalSeasons = strconv.Itoa(tmdbShow.CountRealSeasons())
		item.Properties.TotalEpisodes = strconv.Itoa(totalEpisodes)

		watchedEpisodes := tmdbShow.CountWatchedEpisodesNumber()
		item.Properties.WatchedEpisodes = strconv.Itoa(watchedEpisodes)
		item.Properties.UnWatchedEpisodes = strconv.Itoa(totalEpisodes - watchedEpisodes)
	}

	if len(item.Info.Trailer) == 0 {
		item.Info.Trailer = util.TrailerURL(show.Trailer)
	}

	return
}

// ToListItem ...
func (episode *Episode) ToListItem(show *Show) (item *xbmc.ListItem) {
	defer perf.ScopeTimer()()

	if show == nil || show.IDs == nil || episode == nil || episode.IDs == nil {
		return nil
	}

	var tmdbShow *tmdb.Show
	var tmdbSeason *tmdb.Season
	var tmdbEpisode *tmdb.Episode
	if show.IDs.TMDB != 0 {
		tmdbShow, tmdbSeason, tmdbEpisode = tmdb.ListedEpisodeWithShow(show.IDs.TMDB, episode.Season, episode.Number, config.Get().Language)
		if tmdbShow != nil && tmdbSeason != nil && tmdbEpisode != nil && !config.Get().ForceUseTrakt {
			item = tmdbEpisode.ToListItem(tmdbShow, tmdbSeason)
		}
	}

	if item == nil {
		episodeLabel := episode.Title
		if config.Get().AddEpisodeNumbers {
			episodeLabel = fmt.Sprintf("%dx%02d %s", episode.Season, episode.Number, episode.Title)
		}

		runtime := episode.Runtime * 60
		if runtime == 0 {
			runtime = show.Runtime * 60
		}

		aired := show.airDay(episode.FirstAired)
		year, _ := strconv.Atoi(strings.Split(aired, "-")[0])
		item = &xbmc.ListItem{
			Label:  episodeLabel,
			Label2: fmt.Sprintf("%f", episode.Rating),
			Info: &xbmc.ListItemInfo{
				Count:         rand.Int(),
				Title:         episodeLabel,
				OriginalTitle: episode.Title,
				Season:        episode.Season,
				Episode:       episode.Number,
				TVShowTitle:   show.Title,
				Plot:          episode.Overview,
				PlotOutline:   episode.Overview,
				Rating:        episode.Rating,
				Year:          year,
				Date:          aired,
				Aired:         aired,
				Duration:      runtime,
				Genre:         show.Genres,
				Code:          show.IDs.IMDB,
				IMDBNumber:    show.IDs.IMDB,
				PlayCount:     playcount.GetWatchedEpisodeByTMDB(show.IDs.TMDB, episode.Season, episode.Number).Int(),
				DBTYPE:        "episode",
				Mediatype:     "episode",
				Studio:        []string{show.Network},
			},
			UniqueIDs: &xbmc.UniqueIDs{
				TMDB: strconv.Itoa(episode.IDs.TMDB),
			},
			Properties: &xbmc.ListItemProperties{
				ShowTMDBId: strconv.Itoa(show.IDs.TMDB),
			},
		}
		if tmdbShow != nil && tmdbSeason != nil && tmdbEpisode != nil {
			tmdbEpisode.SetArt(tmdbShow, tmdbSeason, item)
		}
	}

	var resume *uid.Resume
	if ls, err := uid.GetShowByTMDB(show.IDs.TMDB); ls != nil && err == nil {
		if le := ls.GetEpisode(episode.Season, episode.Number); le != nil {
			item.Info.DBID = le.UIDs.Kodi
			resume = le.Resume
		}
	}
	uid.EpisodeResumeOrTracker(resume, show.IDs.TMDB, episode.Season, episode.Number, item.Info.Duration).SetProperties(item.Properties)

	return item
}
