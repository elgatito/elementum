package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"
)

func trackerSynced() bool {
	return tracker.Active() != nil && config.Get().TraktSyncEnabled
}

func inMoviesWatchlist(tmdbID int) bool {
	return trackerSynced() && uid.InContainer(uid.WatchlistedMoviesContainer, library.MovieType, tmdbID)
}

func inShowsWatchlist(tmdbID int) bool {
	return trackerSynced() && uid.InContainer(uid.WatchlistedShowsContainer, library.ShowType, tmdbID)
}

func inMoviesCollection(tmdbID int) bool {
	return trackerSynced() && uid.InContainer(uid.CollectedMoviesContainer, library.MovieType, tmdbID)
}

func inShowsCollection(tmdbID int) bool {
	return trackerSynced() && uid.InContainer(uid.CollectedShowsContainer, library.ShowType, tmdbID)
}

//
// Authorization
//

// AuthorizeTracker starts authorization on the tracker selected in settings
func AuthorizeTracker(ctx *gin.Context) {
	trackerAuthAction(ctx, tracker.Provider.Authorize)
}

// DeauthorizeTracker removes authorization of the tracker selected in settings
func DeauthorizeTracker(ctx *gin.Context) {
	trackerAuthAction(ctx, tracker.Provider.Deauthorize)
}

func trackerAuthAction(ctx *gin.Context, action func(tracker.Provider) error) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

	// Settings actions name their tracker, as the daemon may not have reloaded a just changed selection yet
	p := tracker.Get(ctx.Query("tracker"))
	if p == nil {
		p = settingsTracker(xbmcHost)
	}
	if p == nil {
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30795]")
	} else if err := action(p); err != nil {
		ui.ToastOn(ui.For(xbmcHost), err.Error())
	}
	ctx.String(200, "")
}

//
// Lists
//

// traktRender shows a page of a list, see pageOf.
type traktRender[T any] func(ctx *gin.Context, entries []*T, total, page int)

// traktView shows a page of what fetch reads. After an error Kodi is told about it, and gets the entries that were read.
func traktView[T any](fetch func(ctx *gin.Context, page int) ([]*T, int, error), render traktRender[T]) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost == nil {
			return
		}

		page, _ := strconv.Atoi(ctx.DefaultQuery("page", "1"))
		entries, total, err := fetch(ctx, page)
		if err != nil {
			ui.ToastOn(ui.For(xbmcHost), err.Error())
		}
		render(ctx, entries, total, page)

		if _, hasNext := pageOf(entries, total, page); hasNext {
			ctx := ctx.Copy() // gin uses the original again after the answer
			loadNextPage(func() []*T {
				if total != -1 { // entries is only this page
					entries, total, _ = fetch(ctx, page+1)
				}
				next, _ := pageOf(entries, total, page+1)
				return next
			})
		}
	}
}

// traktWholeView shows a list without pages.
func traktWholeView[T any](fetch func() ([]*T, error), render traktRender[T]) gin.HandlerFunc {
	return traktView(func(*gin.Context, int) ([]*T, int, error) {
		entries, err := fetch()
		return entries, 0, err // no next page to prepare
	}, func(ctx *gin.Context, entries []*T, total, _ int) { render(ctx, entries, total, 0) })
}

// traktSynced reads a list of the account, again when bucket changed since source was shown.
func traktSynced[T any](fetch func(refresh bool) ([]*T, error), source string, bucket tracker.Bucket) func() ([]*T, error) {
	return func() ([]*T, error) { return fetch(tracker.Changed(trakt.NewProvider(), source, bucket)) }
}

// traktPagedView pages a list Trakt returns whole.
func traktPagedView[T any](fetch func() ([]*T, error), render traktRender[T]) gin.HandlerFunc {
	return traktView(func(*gin.Context, int) ([]*T, int, error) {
		entries, err := fetch()
		return entries, -1, err
	}, render)
}

func traktUserList[T any](fetch func(user, listID string) ([]*T, error), render traktRender[T]) gin.HandlerFunc {
	return traktView(func(ctx *gin.Context, _ int) ([]*T, int, error) {
		entries, err := fetch(ctx.Params.ByName("user"), ctx.Params.ByName("listId"))
		return entries, -1, err
	}, render)
}

func traktChart[T any](fetch func(chart string, page, perPage int) ([]*T, int, error), chart string, render traktRender[T]) gin.HandlerFunc {
	return traktView(func(_ *gin.Context, page int) ([]*T, int, error) {
		return fetch(chart, page, config.Get().ResultsPerPage)
	}, render)
}

// traktTopOf shows the first pages of a chart as one list.
func traktTopOf[T any](fetch func(chart string, page, perPage int) ([]*T, int, error), chart string, pages int, render traktRender[T]) gin.HandlerFunc {
	return traktWholeView(func() ([]*T, error) {
		entries, _, err := fetch(chart, 1, pages*config.Get().ResultsPerPage)
		return entries, err
	}, render)
}

func traktCalendar[T any](fetch func(path string, page int) ([]*T, int, error), path string, render traktRender[T]) gin.HandlerFunc {
	return traktView(func(_ *gin.Context, page int) ([]*T, int, error) { return fetch(path, page) }, render)
}

// The lists that are both under /trakt and, while Trakt is the tracker, under /tracker.
var (
	traktMoviesWatchlist  = traktPagedView(traktSynced(trakt.WatchlistMovies, "WatchlistMovies", tracker.MoviesWatchlisted), renderTraktMovies)
	traktMoviesCollection = traktPagedView(traktSynced(trakt.CollectionMovies, "CollectionMovies", tracker.MoviesCollected), renderTraktMovies)
	traktShowsWatchlist   = traktPagedView(traktSynced(trakt.WatchlistShows, "WatchlistShows", tracker.ShowsWatchlisted), renderTraktShows)
	traktShowsCollection  = traktPagedView(traktSynced(trakt.CollectionShows, "CollectionShows", tracker.EpisodesCollected), renderTraktShows)
	traktShowsProgress    = traktWholeView(traktSynced(trakt.WatchedShowsProgress, tracker.ProgressView, tracker.EpisodesWatched), renderProgressShows)
)

func renderTrakt[T any](ctx *gin.Context, view string, entries []*T, total, page int, toItem func(*T) *xbmc.ListItem) {
	entries, hasNext := pageOf(entries, total, page)
	items := listItems(entries, toItem)
	if hasNext {
		items = append(items, nextPageItem(ctx, page))
	}
	ctx.JSON(200, xbmc.NewViewFor(ctx, view, items))
}

func renderTraktMovies(ctx *gin.Context, movies []*trakt.Movie, total, page int) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	renderTrakt(ctx, "movies", movies, total, page, func(m *trakt.Movie) *xbmc.ListItem {
		return setMovieItem(xbmcHost, m.ToListItem(), m.IDs.TMDB, m.Year)
	})
}

func renderTraktShows(ctx *gin.Context, shows []*trakt.Show, total, page int) {
	defer perf.ScopeTimer()()

	renderTrakt(ctx, "tvshows", shows, total, page, func(s *trakt.Show) *xbmc.ListItem {
		return setShowItem(s.ToListItem(), s.IDs.TMDB)
	})
}

// renderCalendarMovies shows the movies of a calendar from today on, by the day of the release on DVD or in cinemas.
func renderCalendarMovies(isDVD bool) traktRender[trakt.CalendarMovie] {
	return func(ctx *gin.Context, movies []*trakt.CalendarMovie, total, page int) {
		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		conf := config.Get()
		dateFormat := prepareDateFormat(conf.TraktCalendarsDateFormat)
		now := util.UTCBod()

		renderTrakt(ctx, "movies", movies, total, page, func(m *trakt.CalendarMovie) *xbmc.ListItem {
			if m.Movie == nil {
				return nil
			}

			airDate, airDateFormat := m.Movie.Released, time.DateOnly
			if isDVD {
				airDate = m.Released
			}
			if len(airDate) > 10 && strings.Contains(airDate, "T") {
				airDateFormat = time.RFC3339
			}
			aired, _ := time.Parse(airDateFormat, airDate)
			// hide expired cached items
			if aired.Before(now) {
				return nil
			}

			item := m.Movie.ToListItem()
			if conf.TraktCalendarsHideWatched && item.Info.PlayCount > 0 {
				return nil
			}

			item.Label = fmt.Sprintf(`%s | [B]%s[/B]`,
				util.ApplyColor(aired.Format(dateFormat), conf.TraktCalendarsColorDate), util.ApplyColor(item.Label, conf.TraktCalendarsColorShow))
			item.Info.Title = item.Label
			item.Info.Date = aired.Format(time.DateOnly) // Kodi sorts by it
			return setMovieItem(xbmcHost, item, m.Movie.IDs.TMDB, m.Movie.Year)
		})
	}
}

// listedEpisode is an episode of a Trakt list with its details from TMDB, as far as TMDB has them.
type listedEpisode struct {
	traktShow    *trakt.Show
	traktEpisode *trakt.Episode
	show         *tmdb.Show
	season       *tmdb.Season
	episode      *tmdb.Episode

	showName, showOriginalName, name string
	seasonNumber, number             int
	aired                            time.Time
	isAired                          bool
}

func newListedEpisode(show *trakt.Show, epi *trakt.Episode) *listedEpisode {
	e := &listedEpisode{
		traktShow: show, traktEpisode: epi,
		showName: show.Title, showOriginalName: show.Title, name: epi.Title,
		seasonNumber: epi.Season, number: epi.Number,
	}
	airDate, airDateFormat := epi.FirstAired, time.RFC3339
	language := config.Get().Language

	if !config.Get().ForceUseTrakt && show.IDs.TMDB != 0 {
		e.show, e.season, e.episode = tmdb.ListedEpisodeWithShow(show.IDs.TMDB, epi.Season, epi.Number, language)
		if e.show != nil {
			e.showName, e.showOriginalName = e.show.GetName(), e.show.OriginalName
		}
		if e.episode != nil {
			airDate, airDateFormat = e.episode.GetLowestAirDate(airDate, airDateFormat)
			e.seasonNumber, e.number, e.name = e.episode.SeasonNumber, e.episode.EpisodeNumber, e.episode.Name
			if e.show != nil {
				e.name = e.episode.GetName(e.show)
			}
		}
	}
	// items from other trackers carry no Trakt id to look the air date up with
	if airDate == "" && show.IDs.Trakt != 0 {
		for _, other := range trakt.GetSeasonEpisodes(show.IDs.Trakt, e.seasonNumber) {
			if other != nil && other.Number == epi.Number {
				airDate, airDateFormat = other.FirstAired, time.RFC3339
				break
			}
		}
	}
	e.aired, e.isAired = util.AirDateWithAiredCheck(airDate, airDateFormat, config.Get().ShowEpisodesOnReleaseDay)
	if airDateFormat == time.RFC3339 { // TMDB's dates are days already
		e.aired = show.InAirZone(e.aired)
	}
	return e
}

// listItem labels the episode with its air date, show and name.
func (e *listedEpisode) listItem(dateFormat, colorDate, colorShow, colorEpisode, colorUnaired string) *xbmc.ListItem {
	var item *xbmc.ListItem
	if e.show != nil && e.season != nil && e.episode != nil {
		item = e.episode.ToListItem(e.show, e.season)
	} else {
		item = e.traktEpisode.ToListItem(e.traktShow)
	}
	if item == nil {
		return nil
	}

	if !e.isAired {
		colorEpisode = colorUnaired
	}
	item.Label = fmt.Sprintf(`[B]%s[/B] - [I]%s[/I]`, util.ApplyColor(e.showName, colorShow),
		util.ApplyColor(fmt.Sprintf(`%dx%02d %s`, e.seasonNumber, e.number, e.name), colorEpisode))
	day := ""
	if !e.aired.IsZero() { // an episode can have no date yet
		day = e.aired.Format(time.DateOnly)
		item.Label = util.ApplyColor(e.aired.Format(dateFormat), colorDate) + " | " + item.Label
	}
	item.Info.Date, item.Info.Aired, item.Info.DateAdded, item.Info.Premiered = day, day, day, day
	item.Info.Title = item.Label
	return item
}

func (e *listedEpisode) openShowAction() []string {
	return containerUpdate("LOCALIZE[30709];;"+e.showName, "/show/%d/seasons", e.traktShow.IDs.TMDB)
}

// renderCalendarShows shows the episodes of a calendar from today on.
func renderCalendarShows(ctx *gin.Context, shows []*trakt.CalendarShow, total, page int) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	conf := config.Get()
	dateFormat := prepareDateFormat(conf.TraktCalendarsDateFormat)
	now := util.UTCBod()

	renderTrakt(ctx, "episodes", shows, total, page, func(s *trakt.CalendarShow) *xbmc.ListItem {
		if s.Show == nil || s.Episode == nil {
			return nil
		}
		e := newListedEpisode(s.Show, s.Episode)
		// hide expired cached items
		if e.aired.Before(now) {
			return nil
		}
		item := e.listItem(dateFormat, conf.TraktCalendarsColorDate, conf.TraktCalendarsColorShow, conf.TraktCalendarsColorEpisode, conf.TraktCalendarsColorUnaired)
		if item == nil || (conf.TraktCalendarsHideWatched && item.Info.PlayCount > 0) {
			return nil
		}

		showID, season, number := s.Show.IDs.TMDB, s.Episode.Season, s.Episode.Number
		search := fmt.Sprintf("%s S%02dE%02d", e.showOriginalName, season, number)
		if season > 100 {
			search = fmt.Sprintf("%s %d %d", e.showOriginalName, number, season)
		}
		item.Path = URLQuery(URLForXBMC("/search"), "q", search)
		item.IsPlayable = true
		setEpisodeItemProgress(xbmcHost, item.Path, showID, e.seasonNumber, e.number)

		// TODO: calendar show episodes, but library, watchlist and collection actions are for shows, which might be confusing
		watched := watchedAction(fmt.Sprintf("/show/%d/season/%d/episode/%d", showID, season, number), item.Info.PlayCount > 0)
		item.ContextMenu = mediaMenu(showType, showID, "episodes", watched, e.openShowAction())
		return item
	})
}

func renderProgressShows(ctx *gin.Context, shows []*trakt.ProgressShow, _, _ int) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	conf := config.Get()
	dateFormat := prepareDateFormat(conf.TraktProgressDateFormat)

	items := listItems(shows, func(s *trakt.ProgressShow) *xbmc.ListItem {
		if s.Show == nil || s.Episode == nil {
			return nil
		}
		e := newListedEpisode(s.Show, s.Episode)
		if conf.TraktProgressHideUnaired && !e.isAired {
			return nil
		}
		item := e.listItem(dateFormat, conf.TraktProgressColorDate, conf.TraktProgressColorShow, conf.TraktProgressColorEpisode, conf.TraktProgressColorUnaired)
		if item == nil {
			return nil
		}
		setEpisodeItem(xbmcHost, item, s.Show.IDs.TMDB, e.seasonNumber, e.number, s.Show.Title, e.openShowAction())
		return item
	})

	switch conf.TraktProgressSort {
	case trakt.ProgressSortShow:
		slices.SortFunc(items, func(a, b *xbmc.ListItem) int { return cmp.Compare(a.Info.TVShowTitle, b.Info.TVShowTitle) })
	case trakt.ProgressSortAiredNewer:
		slices.SortFunc(items, func(a, b *xbmc.ListItem) int { return cmp.Compare(b.Info.Aired, a.Info.Aired) })
	case trakt.ProgressSortAiredOlder:
		slices.SortFunc(items, func(a, b *xbmc.ListItem) int { return cmp.Compare(a.Info.Aired, b.Info.Aired) })
	}
	ctx.JSON(200, xbmc.NewViewFor(ctx, "episodes", items))
}

//
// List actions
//

// TrackerListAction adds an item to, or removes it from, the watchlist or collection of the active tracker.
func TrackerListAction(media string, loc tracker.Location, add bool) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost == nil {
			return
		}

		t, param, noun := tracker.MovieType, "tmdbId", "Movie"
		if media == showType {
			t, param, noun = tracker.ShowType, "showId", "Show"
		}
		list := "watchlist"
		if loc == tracker.LocationCollection {
			list = "collection"
		}
		if err := library.SetTrackerListed(trackerItem(t, ctx.Params.ByName(param)), loc, add); err != nil {
			ui.ToastOn(ui.For(xbmcHost), err.Error())
			return
		}

		verb := "removed from"
		if add {
			verb = "added to"
		}
		ui.ToastOn(ui.For(xbmcHost), fmt.Sprintf("%s %s %s", noun, verb, list))
		if ctx != nil {
			ctx.Abort()
		}
		library.ClearPageCache(xbmcHost)
	}
}

// SelectTrackerUserList lets the user pick a list of the active tracker for added/removed sync
func SelectTrackerUserList(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

	action := ctx.Params.ByName("action")
	media := ctx.Params.ByName("media")

	p := settingsTracker(xbmcHost)
	lr, ok := p.(tracker.ListReader)
	if !ok || !p.Authorized() {
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30795]")
		ctx.String(200, "")
		return
	}

	lists, err := lr.Lists()
	if err != nil {
		ui.ToastOn(ui.For(xbmcHost), err.Error())
	}
	items := make([]string, 0, len(lists))
	for _, l := range lists {
		items = append(items, l.Name)
	}
	// The choice is stored in Kodi's settings, so only that Kodi is asked.
	idx, answered := ui.For(xbmcHost).Select(context.Background(), ui.Question{Title: "LOCALIZE[30438]", Options: items})
	if answered && idx[0] < len(lists) {
		choice := idx[0]
		config.SetSetting(fmt.Sprintf("trakt_sync_%s_%s_location", action, media), "2")
		config.SetSetting(fmt.Sprintf("trakt_sync_%s_%s_list_name", action, media), lists[choice].Name)
		config.SetSetting(fmt.Sprintf("trakt_sync_%s_%s_list", action, media), lists[choice].ID)
	}

	ctx.String(200, "")
}

// SelectTrackerSyncLists lets the user pick which lists of the active tracker are synced into the library
func SelectTrackerSyncLists(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	defer ctx.String(200, "")

	p := settingsTracker(xbmcHost)
	lr, ok := p.(tracker.ListReader)
	if !ok || !p.Authorized() {
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30795]")
		return
	}

	lists, err := lr.Lists()
	if err != nil {
		ui.ToastOn(ui.For(xbmcHost), err.Error())
		return
	}
	lists = slices.DeleteFunc(lists, func(l *tracker.List) bool { return l == nil })

	selected := strings.Split(settingOf(xbmcHost, "trakt_sync_userlists_ids"), ",")
	items := make([]string, 0, len(lists))
	preselect := []int{}
	for i, l := range lists {
		items = append(items, l.Name)
		if slices.Contains(selected, l.ID) {
			preselect = append(preselect, i)
		}
	}

	chosen, answered := ui.For(xbmcHost).Select(context.Background(), ui.Question{Title: "LOCALIZE[30808]", Options: items, Preselect: preselect, Multi: true})
	if !answered {
		return
	}
	ids := make([]string, 0, len(chosen))
	names := make([]string, 0, len(chosen))
	for _, i := range chosen {
		if i >= 0 && i < len(lists) {
			ids = append(ids, lists[i].ID)
			names = append(names, lists[i].Name)
		}
	}
	config.SetSetting("trakt_sync_userlists_names", strings.Join(names, ", "))
	config.SetSetting("trakt_sync_userlists_ids", strings.Join(ids, ","))
}

// ToggleWatched mark as watched or unwatched on the active tracker and in Kodi library
func ToggleWatched(media string, setWatched bool) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost == nil {
			return
		}

		var item tracker.Item
		showID, _ := strconv.Atoi(ctx.Params.ByName("showId"))
		seasonNumber, _ := strconv.Atoi(ctx.Params.ByName("season"))
		episodeNumber, _ := strconv.Atoi(ctx.Params.ByName("episode"))
		switch media {
		case movieType:
			movieID, _ := strconv.Atoi(ctx.Params.ByName("tmdbId"))
			item = tracker.Item{Type: tracker.MovieType, IDs: tracker.IDs{TMDB: movieID}}
		case episodeType:
			item = tracker.Item{Type: tracker.EpisodeType, IDs: tracker.IDs{TMDB: showID}, Season: seasonNumber, Episode: episodeNumber}
		case seasonType:
			item = tracker.Item{Type: tracker.SeasonType, IDs: tracker.IDs{TMDB: showID}, Season: seasonNumber}
		case showType:
			item = tracker.Item{Type: tracker.ShowType, IDs: tracker.IDs{TMDB: showID}}
		default:
			return
		}
		setter := library.KodiWatchedSetter(item)

		if setter != nil {
			playcount := 1
			if !setWatched {
				playcount = 0
			}
			setter(xbmcHost, playcount)
		} else {
			xbmcHost.ToggleWatched()
		}
		if setter != nil || tracker.Active() != nil {
			go func() {
				if err := library.SetWatched(item, setWatched); err != nil {
					log.Warningf("Could not set watched state: %s", err)
				}
			}()
		}
	}
}

func prepareDateFormat(f string) string {
	f = strings.ToLower(f)
	f = strings.ReplaceAll(f, "yyyy", "2006")
	f = strings.ReplaceAll(f, "yy", "06")
	f = strings.ReplaceAll(f, "y", "6")
	f = strings.ReplaceAll(f, "mm", "01")
	f = strings.ReplaceAll(f, "m", "1")
	f = strings.ReplaceAll(f, "dd", "02")
	f = strings.ReplaceAll(f, "d", "2")

	return f
}
