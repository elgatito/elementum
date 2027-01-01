package api

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"
)

// TVIndex ...
func TVIndex(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	items := xbmc.ListItems{
		{Label: "LOCALIZE[30209]", Path: URLForXBMC("/shows/search"), Thumbnail: config.AddonResource("img", "search.png")},
		{Label: "LOCALIZE[30765]", Path: URLForXBMC("/shows/advanced"), Thumbnail: config.AddonResource("img", "search_advanced.png")},
	}
	items = append(items, trackerMenuItems(showType)...)
	items = append(items, xbmc.ListItems{
		{Label: "Trakt > LOCALIZE[30290]", Path: URLForXBMC("/shows/trakt/calendars/"), Thumbnail: config.AddonResource("img", "calendar.png"), TraktAuth: true},
		{Label: "Trakt > LOCALIZE[30423]", Path: URLForXBMC("/shows/trakt/recommendations"), Thumbnail: config.AddonResource("img", "recommendations.png"), TraktAuth: true},
		{Label: "Trakt > LOCALIZE[30246]", Path: URLForXBMC("/shows/trakt/trending"), Thumbnail: config.AddonResource("img", "trending.png")},
		{Label: "Trakt > LOCALIZE[30210]", Path: URLForXBMC("/shows/trakt/popular"), Thumbnail: config.AddonResource("img", "popular.png")},
		{Label: "Trakt > LOCALIZE[30247]", Path: URLForXBMC("/shows/trakt/played"), Thumbnail: config.AddonResource("img", "most_played.png")},
		{Label: "Trakt > LOCALIZE[30248]", Path: URLForXBMC("/shows/trakt/watched"), Thumbnail: config.AddonResource("img", "most_watched.png")},
		{Label: "Trakt > LOCALIZE[30249]", Path: URLForXBMC("/shows/trakt/collected"), Thumbnail: config.AddonResource("img", "most_collected.png")},
		{Label: "Trakt > LOCALIZE[30250]", Path: URLForXBMC("/shows/trakt/anticipated"), Thumbnail: config.AddonResource("img", "most_anticipated.png")},

		{Label: "TMDB > LOCALIZE[30238]", Path: URLForXBMC("/shows/recent/episodes"), Thumbnail: config.AddonResource("img", "fresh.png")},
		{Label: "TMDB > LOCALIZE[30237]", Path: URLForXBMC("/shows/recent/shows"), Thumbnail: config.AddonResource("img", "clock.png")},
		{Label: "TMDB > LOCALIZE[30210]", Path: URLForXBMC("/shows/popular"), Thumbnail: config.AddonResource("img", "popular.png")},
		{Label: "TMDB > LOCALIZE[30211]", Path: URLForXBMC("/shows/top"), Thumbnail: config.AddonResource("img", "top_rated.png")},
		{Label: "TMDB > LOCALIZE[30212]", Path: URLForXBMC("/shows/mostvoted"), Thumbnail: config.AddonResource("img", "most_voted.png")},
		{Label: "TMDB > LOCALIZE[30811]", Path: URLForXBMC("/shows/random"), Thumbnail: config.AddonResource("img", "random.png")},
		{Label: "TMDB > LOCALIZE[30812]", Path: URLForXBMC("/shows/people"), Thumbnail: config.AddonResource("img", "people.png")},
		{Label: "TMDB > LOCALIZE[30289]", Path: URLForXBMC("/shows/genres"), Thumbnail: config.AddonResource("img", "genres.png")},
		{Label: "TMDB > LOCALIZE[30373]", Path: URLForXBMC("/shows/languages"), Thumbnail: config.AddonResource("img", "languages.png")},
		{Label: "TMDB > LOCALIZE[30374]", Path: URLForXBMC("/shows/countries"), Thumbnail: config.AddonResource("img", "countries.png")},

		{Label: "Trakt > LOCALIZE[30361]", Path: URLForXBMC("/shows/trakt/history"), Thumbnail: config.AddonResource("img", "history_watched.png"), TraktAuth: true},

		{Label: "LOCALIZE[30517]", Path: URLForXBMC("/shows/library"), Thumbnail: config.AddonResource("img", "library.png")},
		{Label: "LOCALIZE[30687]", Path: URLForXBMC("/shows/elementum_library"), Thumbnail: config.AddonResource("img", "library_elementum.png")},
	}...)
	for _, item := range items {
		item.ContextMenu = append([][]string{runPlugin("30143", "/setviewmode/menus_tvshows")}, item.ContextMenu...)
	}
	items = slices.Insert(items, 1, TVMenu.listItems("tv")...)

	ctx.JSON(200, xbmc.NewViewFor(ctx, "menus_tvshows", filterListItems(items)))
}

// TVLibrary ...
func TVLibrary(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	shows, err := xbmcHost.VideoLibraryGetElementumShows()
	if err != nil || shows == nil {
		return
	}
	var ids []int
	for _, s := range shows.Shows {
		if id, err := strconv.Atoi(s.UniqueIDs.Elementum); err == nil {
			ids = append(ids, id)
		}
	}
	showShowIDs(ctx, ids)
}

// showShowIDs shows the page of a list whose ids are known.
func showShowIDs(ctx *gin.Context, ids []int) {
	showShows(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Show, int) {
		return tmdb.ShowsByID(pageIDs(ids, page, perPage), language, opts...), len(ids)
	})
}

// TVElementumLibrary ...
func TVElementumLibrary(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	renderShows(ctx, tmdb.GetShows(library.ActiveIDs(library.ShowType), config.Get().Language), -1, 0, true)
}

// CalendarShows ...
func CalendarShows(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	items := xbmc.ListItems{
		{Label: "LOCALIZE[30295]", Path: URLForXBMC("/shows/trakt/calendars/shows"), Thumbnail: config.AddonResource("img", "calendar_shows.png")},
		{Label: "LOCALIZE[30296]", Path: URLForXBMC("/shows/trakt/calendars/newshows"), Thumbnail: config.AddonResource("img", "calendar_new_shows.png")},
		{Label: "LOCALIZE[30297]", Path: URLForXBMC("/shows/trakt/calendars/premieres"), Thumbnail: config.AddonResource("img", "calendar_premieres.png")},
		{Label: "LOCALIZE[30298]", Path: URLForXBMC("/shows/trakt/calendars/allshows"), Thumbnail: config.AddonResource("img", "calendar_shows.png")},
		{Label: "LOCALIZE[30299]", Path: URLForXBMC("/shows/trakt/calendars/allnewshows"), Thumbnail: config.AddonResource("img", "calendar_new_shows.png")},
		{Label: "LOCALIZE[30300]", Path: URLForXBMC("/shows/trakt/calendars/allpremieres"), Thumbnail: config.AddonResource("img", "calendar_premieres.png")},
	}
	ctx.JSON(200, xbmc.NewViewFor(ctx, "menus_tvshows", filterListItems(items)))
}

func renderShows(ctx *gin.Context, shows []*tmdb.Show, page int, total int, nameSort bool) {
	renderTMDB(ctx, "tvshows", shows, page, total, nameSort, func(show *tmdb.Show) *xbmc.ListItem {
		return setShowItem(show.ToListItem(), show.ID)
	})
}

// PopularShows ...
func PopularShows(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	filters := discoverFilters(ctx)
	showShows(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Show, int) {
		return tmdb.PopularShows(filters, language, page, perPage, opts...)
	})
}

// RandomShows shows a shuffled random page of popular shows, a new one on every visit
func RandomShows(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	shows, _ := tmdb.RandomShows(config.Get().Language, config.Get().ResultsPerPage)
	renderShows(ctx, shows, -1, len(shows), false)
}

// PersonShows lists shows of a TMDB person, ones they have most episodes in first
func PersonShows(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	id, _ := strconv.Atoi(ctx.Params.ByName("id"))
	showShowIDs(ctx, tmdb.PersonShows(id))
}

// RecentShows ...
func RecentShows(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	filters := discoverFilters(ctx)
	showShows(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Show, int) {
		return tmdb.RecentShows(filters, language, page, perPage, opts...)
	})
}

// RecentEpisodes ...
func RecentEpisodes(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	filters := discoverFilters(ctx)
	showShows(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Show, int) {
		return tmdb.RecentEpisodes(filters, language, page, perPage, opts...)
	})
}

// TopRatedShows ...
func TopRatedShows(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	showShows(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Show, int) {
		return tmdb.TopRatedShows("", language, page, perPage, opts...)
	})
}

// TVMostVoted ...
func TVMostVoted(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	showShows(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Show, int) {
		return tmdb.MostVotedShows("", language, page, perPage, opts...)
	})
}

// SearchShows ...
func SearchShows(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	query := ctx.Query("q")
	keyboard := ctx.Query("keyboard")
	historyType := "shows"

	if len(query) == 0 {
		searchHistoryProcess(ctx, historyType, keyboard)
		return
	}

	// Update query last use date to show it on the top
	database.GetStorm().AddSearchHistory(historyType, query)

	showShows(ctx, func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*tmdb.Show, int) {
		return tmdb.SearchShows(query, language, page, perPage, opts...)
	})
}

// ShowSeasons ...
func ShowSeasons(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	showID, _ := strconv.Atoi(ctx.Params.ByName("showId"))

	show := tmdb.GetShow(showID, config.Get().Language)

	if show == nil {
		ctx.Error(errors.New("Unable to find show"))
		return
	}

	items := show.Seasons.ToListItems(show)
	reversedItems := make(xbmc.ListItems, 0)
	for _, item := range items {
		if item == nil || item.Info == nil {
			continue
		}

		path := fmt.Sprintf("/show/%d/season/%d", show.ID, item.Info.Season)
		item.Path = URLForXBMC("%s/episodes", path)

		address, other := playURLs(path, fmt.Sprintf("%s S%02d", show.OriginalName, item.Info.Season), autoPlay(showType))
		label := linksLabel
		if autoPlay(showType) {
			label = playLabel
		}
		item.ContextMenu = oldKodiMenu([][]string{
			other,
			{label, fmt.Sprintf("PlayMedia(%s)", address)},
			watchedAction(path, item.Info.PlayCount > 0),
			runPlugin("30036", "/setviewmode/seasons"),
		})

		reversedItems = append(reversedItems, item)
	}

	if config.Get().ShowSeasonsAll {
		item := &xbmc.ListItem{
			Label:       "LOCALIZE[30571]",
			Path:        URLForXBMC("/show/%d/season/all/episodes", show.ID),
			ContextMenu: [][]string{runPlugin("30036", "/setviewmode/seasons")},
		}

		reversedItems = append(xbmc.ListItems{item}, reversedItems...)
	}

	// xbmc.ListItems always returns false to Less() so that order is unchanged

	ctx.JSON(200, xbmc.NewViewFor(ctx, "seasons", filterListItems(reversedItems)))
}

// ShowEpisodes ...
func ShowEpisodes(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	showID, _ := strconv.Atoi(ctx.Params.ByName("showId"))
	seasonParam := ctx.Params.ByName("season")
	seasonNumber, _ := strconv.Atoi(seasonParam)
	language := config.Get().Language

	show := tmdb.GetShow(showID, language)
	if show == nil {
		ctx.Error(errors.New("Unable to find show"))
		return
	}

	seasonsToShow := []int{seasonNumber}
	if seasonParam == "all" {
		seasonsToShow = []int{}
		for _, s := range show.Seasons {
			if s.EpisodeCount == 0 {
				continue
			}
			if !config.Get().ShowUnairedSeasons {
				if _, isAired := util.AirDateWithAiredCheck(s.AirDate, time.DateOnly, config.Get().ShowEpisodesOnReleaseDay); !isAired {
					continue
				}
			}
			if !config.Get().ShowSeasonsSpecials && s.Season <= 0 {
				continue
			}

			seasonsToShow = append(seasonsToShow, s.Season)
		}

		slices.Sort(seasonsToShow)
		if len(seasonsToShow) > 0 && seasonsToShow[0] == 0 {
			seasonsToShow = append(seasonsToShow[1:], seasonsToShow[0])
		}
	}

	show.SetArt(&xbmc.ListItem{}) // gets its fanart.tv images once, before all seasons need them at the same time

	episodesCollection := make([][]*xbmc.ListItem, len(seasonsToShow))
	var missing atomic.Bool
	var wg sync.WaitGroup
	for idx, seasonNumber := range seasonsToShow {
		wg.Go(func() {
			defer logPanic("Could not show a season")

			season := tmdb.GetSeason(showID, seasonNumber, language, true)
			if season == nil {
				missing.Store(true)
				return
			}

			items := season.Episodes.ToListItems(show, season)

			for _, item := range items {
				if item == nil || item.Info == nil {
					continue
				}

				// Kodi's own season view label format ("%E. %T"); "all" mixes seasons, so keep the SxEE label there
				if seasonParam != "all" && item.Info.Episode > 0 {
					format := "%02d. %s"
					if seasonNumber == 0 {
						format = "S%02d. %s"
					}
					item.Label = fmt.Sprintf(format, item.Info.Episode, item.Info.OriginalTitle)
					item.Info.Title = item.Label
				}

				setEpisodeItem(xbmcHost, item, show.ID, seasonNumber, item.Info.Episode, show.OriginalName)
			}

			episodesCollection[idx] = items
		})
	}
	wg.Wait()
	if missing.Load() {
		ctx.Error(errors.New("Unable to find season"))
	}
	episodes := slices.Concat(episodesCollection...)

	ctx.JSON(200, xbmc.NewViewFor(ctx, "episodes", filterListItems(episodes)))
}

// setEpisodeItemProgress is setMovieItemProgress for an episode.
func setEpisodeItemProgress(xbmcHost *xbmc.XBMCHost, path string, showID, seasonNumber, episodeNumber int) {
	if ls, err := uid.GetShowByTMDB(showID); ls != nil && err == nil {
		if le := ls.GetEpisode(seasonNumber, episodeNumber); le != nil && le.Resume != nil && le.Resume.Position > 0 {
			if xbmcHost != nil {
				log.Debugf("SetFileProgress: %s %d %d", path, int(le.Resume.Position), int(le.Resume.Total))
				xbmcHost.SetFileProgress(path, int(le.Resume.Position), int(le.Resume.Total))
			}
		}
	}
}

func showSeasonLinks(xbmcHost *xbmc.XBMCHost, callbackHost string, show *tmdb.Show, season *tmdb.Season) []*bittorrent.TorrentFile {
	log.Infof("Searching links for %s, season %d (TMDB %d)", show.GetName(), season.Season, show.ID)

	searchers := providers.GetSeasonSearchers(xbmcHost, callbackHost)
	if len(searchers) == 0 {
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30204]")
		return nil
	}

	return providers.SearchSeason(xbmcHost, searchers, show, season)
}

// ShowSeasonRun is MovieRun for a whole season.
func ShowSeasonRun(action string, s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost == nil {
			return
		}

		showID, _ := strconv.Atoi(ctx.Params.ByName("showId"))
		seasonNumber, _ := strconv.Atoi(ctx.Params.ByName("season"))

		show := tmdb.GetShow(showID, config.Get().Language)
		if show == nil {
			ctx.Error(errors.New("Unable to find show"))
			return
		}

		season := tmdb.GetSeason(showID, seasonNumber, config.Get().Language, true)
		if season == nil {
			ctx.Error(errors.New("Unable to find season"))
			return
		}

		id := strconv.Itoa(season.ID)
		linkSearch{
			title:    season.GetSearchTitle(show),
			id:       id,
			cacheKey: fmt.Sprintf("%d_%d", showID, seasonNumber),
			existing: s.HasTorrentBySeason(showID, seasonNumber),
			resume:   ctx.Query("silent") != "",
			params:   []string{"tmdb", id, "show", ctx.Params.ByName("showId"), "season", ctx.Params.ByName("season"), "type", "episode"},
			search: func() []*bittorrent.TorrentFile {
				return showSeasonLinks(xbmcHost, providers.CallbackHost(ctx, xbmcHost), show, season)
			},
		}.runMedia(ctx, xbmcHost, detectPlayAction(action, showType))
	}
}

func showEpisodeLinks(xbmcHost *xbmc.XBMCHost, callbackHost string, showID int, seasonNumber int, episodeNumber int) []*bittorrent.TorrentFile {
	show, season, episode, err := tmdb.GetShowSeasonEpisode(showID, seasonNumber, episodeNumber, config.Get().Language)
	if err != nil {
		log.Warningf("Can't search links for episode %d of season %d (TMDB %d): %s", episodeNumber, seasonNumber, showID, err)
		return nil
	}
	log.Infof("Searching links for %s S%02dE%02d (TMDB %d)", show.GetName(), seasonNumber, episodeNumber, showID)

	searchers := providers.GetEpisodeSearchers(xbmcHost, callbackHost)
	if len(searchers) == 0 {
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30204]")
		return nil
	}

	return providers.SearchEpisode(xbmcHost, searchers, show, season, episode)
}

// ShowEpisodeRun is MovieRun for an episode.
func ShowEpisodeRun(action string, s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost == nil {
			return
		}

		showID, _ := strconv.Atoi(ctx.Params.ByName("showId"))
		seasonNumber, _ := strconv.Atoi(ctx.Params.ByName("season"))
		episodeNumber, _ := strconv.Atoi(ctx.Params.ByName("episode"))

		show := tmdb.GetShow(showID, config.Get().Language)
		if show == nil {
			ctx.Error(errors.New("Unable to find show"))
			return
		}

		episode := tmdb.GetEpisode(showID, seasonNumber, episodeNumber, config.Get().Language)
		if episode == nil {
			ctx.Error(errors.New("Unable to find episode"))
			return
		}

		id := strconv.Itoa(episode.ID)
		existing := s.HasTorrentByEpisode(showID, seasonNumber, episodeNumber)
		linkSearch{
			title:    episode.GetSearchTitle(show),
			id:       id,
			cacheKey: providers.EpisodeCacheKey(showID, seasonNumber, episodeNumber),
			existing: existing,
			resume:   ctx.Query("silent") != "" || isSmartNext(existing),
			params: []string{"tmdb", id, "show", ctx.Params.ByName("showId"), "season", ctx.Params.ByName("season"),
				"episode", ctx.Params.ByName("episode"), "type", "episode"},
			search: func() []*bittorrent.TorrentFile {
				return showEpisodeLinks(xbmcHost, providers.CallbackHost(ctx, xbmcHost), showID, seasonNumber, episodeNumber)
			},
		}.runMedia(ctx, xbmcHost, detectPlayAction(action, showType))
	}
}
