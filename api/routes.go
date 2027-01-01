package api

import (
	"cmp"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	jsonapi "github.com/elgatito/elementum/api/json"
	mcpapi "github.com/elgatito/elementum/api/mcp"
	"github.com/elgatito/elementum/api/repository"
	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/ident"

	"github.com/dustin/go-humanize"
	"github.com/gin-gonic/gin"
	"github.com/op/go-logging"
)

var log = logging.MustGetLogger("api")

// Default log formatter, but with added response size information
var logFormatter = func(param gin.LogFormatterParams) string {
	var statusColor, methodColor, resetColor string
	if param.IsOutputColor() {
		statusColor = param.StatusCodeColor()
		methodColor = param.MethodColor()
		resetColor = param.ResetColor()
	}

	if param.Latency > time.Minute {
		param.Latency = param.Latency.Truncate(time.Second)
	}
	return string(util.HideSecrets(fmt.Appendf(nil, "[GIN] %v |%s %3d %s| %13v | %8s | %15s |%s %-7s %s %#v\n%s",
		param.TimeStamp.Format("2006/01/02 - 15:04:05"),
		statusColor, param.StatusCode, resetColor,
		param.Latency,
		humanize.Bytes(uint64(param.BodySize)),
		param.ClientIP,
		methodColor, param.Method, resetColor,
		param.Path,
		param.ErrorMessage,
	)))
}

// isAPI reports whether a path is the JSON API's, the interface meant for other apps.
func isAPI(path string) bool { return path == "/api" || strings.HasPrefix(path, "/api/") }

// CORS lets browsers call the JSON API from any origin: apps such as the TV app have their own. The other
// routes are for Kodi and the Web UI (same origin), which need none.
func CORS() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !isAPI(c.Request.URL.Path) {
			c.Next()
			return
		}
		c.Header("Access-Control-Allow-Origin", "*")
		c.Header("Access-Control-Allow-Credentials", "true")
		c.Header("Access-Control-Allow-Headers", "Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, accept, origin, Cache-Control, X-Requested-With")
		c.Header("Access-Control-Allow-Methods", "POST, HEAD, PATCH, OPTIONS, GET, PUT, DELETE")
		c.Header("Access-Control-Expose-Headers", "X-UI-Epoch, X-UI-Language")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}

		c.Next()
	}
}

// SameSite refuses requests to the Kodi and Web UI routes that a browser makes on behalf of another web
// site, such as a page on the internet loading http://<elementum>/shutdown in an image. The Web UI's own
// requests are same-origin, and Kodi, players and scripts send no such headers, so they all pass.
func SameSite() gin.HandlerFunc {
	return func(c *gin.Context) {
		if openToSites(c.Request) || !crossSite(c.Request) {
			c.Next()
			return
		}
		log.Warningf("Refused a request to %s made by another web site (%s)", c.Request.URL.Path, cmp.Or(c.Request.Header.Get("Origin"), c.Request.Referer(), "unknown"))
		c.AbortWithStatus(http.StatusForbidden)
	}
}

// openToSites reports whether pages of other web sites may make the request: the JSON API is for other apps, but its
// settings and IPTV playlists only for the TV apps. Their pages are local files, so their Origin names no host, like a sandboxed page's;
// a page cannot fake the TV's User-Agent.
func openToSites(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/api/settings") && !strings.HasPrefix(r.URL.Path, "/api/iptv") {
		return isAPI(r.URL.Path)
	}
	u, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && u.Host == "" && tvRe.MatchString(r.UserAgent())
}

var tvRe = regexp.MustCompile(`Tizen|Web0S|webOS`)

// crossSite reports whether a browser made the request for a page of another site. Browsers tell it with
// Sec-Fetch-Site; older ones only with an Origin of another host.
func crossSite(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site":
		return true
	case "same-origin", "same-site", "none": // "none": typed in or a bookmark
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	return err != nil || u.Host != r.Host // "null" (a sandboxed or local file page) has no host
}

// Auth asks for the login and password, when there are some, on all routes outside the JSON API.
func Auth() gin.HandlerFunc {
	return func(c *gin.Context) {
		// /api/ does its own JSON auth, see jsonapi
		if !strings.HasPrefix(c.Request.URL.Path, "/api/") && !jsonapi.LoggedIn(c.Request) {
			c.Header("WWW-Authenticate", `Basic realm="Elementum"`)
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Next()
	}
}

// Routes ...
func Routes(s *bittorrent.Service, shutdown func(code int), logs ...io.Writer) *gin.Engine {
	r := gin.New()
	r.Use(gin.RecoveryWithWriter(util.SecretsHider{Writer: io.MultiWriter(config.LogFile, gin.DefaultErrorWriter)}))

	for _, out := range logs {
		r.Use(gin.LoggerWithConfig(gin.LoggerConfig{
			Formatter: logFormatter,
			Output:    out,
			SkipPaths: []string{"/torrents/list", "/notification"},
		}))
	}
	r.Use(CORS())
	r.Use(SameSite())
	r.Use(Auth())

	gin.SetMode(gin.ReleaseMode)

	jsonapi.Register(r, s)
	mcpapi.Register(r, ident.GetVersion())

	r.GET("/", Index(s))
	r.GET("/playtorrent", PlayTorrent)
	r.GET("/infolabels", InfoLabelsStored(s))
	r.GET("/changelog", Changelog)
	r.GET("/donate", Donate)
	r.GET("/settings/:addon", Settings)
	r.GET("/status", Status(s))
	r.GET("/kodis", KodiHosts)
	r.GET("/providericon/:id", ProviderIcon)
	r.HEAD("/providericon/:id", ProviderIcon) // Kodi shows an image only after a HEAD request for it

	r.Any("/info", s.ClientInfo)
	r.Any("/info/*ident", s.ClientInfo)

	r.Any("/debug/all", bittorrent.DebugAll(s))
	r.Any("/debug/bundle", bittorrent.DebugBundle(s, false))
	r.Any("/debug/elementum", bittorrent.DebugBundle(s, true))
	debugRoutes(r)

	r.Any("/reload", Reload(s))
	r.Any("/notification", Notification(s))
	r.Any("/restart", Restart(shutdown))
	r.Any("/shutdown", Shutdown(shutdown))

	history := r.Group("/history")
	{
		history.GET("", History)
		history.GET("/", History)
		history.GET("/remove", HistoryRemove)
		history.GET("/clear", HistoryClear)

		// Web UI json
		history.GET("/list", HistoryWeb)
		history.GET("/uri", HistoryURI)
	}

	search := r.Group("/search", nextPage.userFirst)
	{
		search.GET("", Search(s))
		search.GET("/remove", SearchRemove)
		search.GET("/clear", SearchClear)
		search.GET("/infolabels/:tmdbId", InfoLabelsSearch(s))
	}

	get := []string{http.MethodGet, http.MethodHead}
	r.Match(get, "/web/", WebUI)
	r.Match(get, "/web/static/:file", WebUI)

	torrents := r.Group("/torrents")
	{
		torrents.GET("/", ListTorrents(s))
		torrents.Any("/add", AddTorrent(s))
		torrents.GET("/pause", PauseSession(s))
		torrents.GET("/resume", ResumeSession(s))
		torrents.GET("/move/:torrentId", MoveTorrent(s))
		torrents.GET("/pause/:torrentId", PauseTorrent(s))
		torrents.GET("/resume/:torrentId", ResumeTorrent(s))
		torrents.GET("/recheck/:torrentId", RecheckTorrent(s))
		torrents.GET("/delete/:torrentId", RemoveTorrent(s))
		torrents.GET("/downloadall/:torrentId", DownloadAllTorrent(s))
		torrents.GET("/undownloadall/:torrentId", UnDownloadAllTorrent(s))
		torrents.GET("/selectfile/:torrentId", SelectFileTorrent(s, true))
		torrents.GET("/downloadfile/:torrentId", SelectFileTorrent(s, false))
		torrents.GET("/downloadfile/:torrentId/:file", SwitchFileTorrent(s, true))
		torrents.GET("/undownloadfile/:torrentId/:file", SwitchFileTorrent(s, false))
		torrents.GET("/assign/:torrentId/:tmdbId", AssignTorrent(s))

		// Web UI json
		torrents.GET("/list", ListTorrentsWeb(s))
		torrents.GET("/files/:torrentId", ListTorrentFilesWeb(s))
	}

	movies := r.Group("/movies", nextPage.userFirst)
	{
		movies.GET("/", MoviesIndex)
		movies.GET("/search", SearchMovies)
		movies.GET("/advanced", AdvancedSearch("movies"))
		movies.GET("/advanced/edit/:field", AdvancedSearchEdit("movies"))
		movies.GET("/advanced/results", AdvancedSearchResults("movies"))
		movies.GET("/popular", PopularMovies)
		movies.GET("/popular/genre/:genre", PopularMovies)
		movies.GET("/popular/language/:language", PopularMovies)
		movies.GET("/popular/country/:country", PopularMovies)
		movies.GET("/recent", RecentMovies)
		movies.GET("/recent/genre/:genre", RecentMovies)
		movies.GET("/recent/language/:language", RecentMovies)
		movies.GET("/recent/country/:country", RecentMovies)
		movies.GET("/top", TopRatedMovies)
		movies.GET("/random", RandomMovies)
		movies.GET("/people", PopularPeople("movies"))
		movies.GET("/imdb250", IMDBTop250)
		movies.GET("/mostvoted", MoviesMostVoted)
		movies.GET("/genres", MovieGenres)
		movies.GET("/languages", MovieLanguages)
		movies.GET("/countries", MovieCountries)
		movies.GET("/library", MovieLibrary)
		movies.GET("/elementum_library", MovieElementumLibrary)

		trackerGroup := movies.Group("/tracker")
		{
			trackerGroup.GET("/watchlist", trackerView(traktMoviesWatchlist, trackerListView(tracker.KindWatchlist, tracker.MovieType, tracker.MoviesWatchlisted)))
			trackerGroup.GET("/collection", trackerView(traktMoviesCollection, trackerListView(tracker.KindCollection, tracker.MovieType, tracker.MoviesCollected)))
			trackerGroup.GET("/lists/", trackerView(MoviesTraktLists, trackerListsView(movieType)))
			trackerGroup.GET("/lists/:listId", trackerListView(tracker.KindList, tracker.MovieType, tracker.ListsUpdated))
		}

		traktGroup := movies.Group("/trakt")
		{
			traktGroup.GET("/watchlist", traktMoviesWatchlist)
			traktGroup.GET("/collection", traktMoviesCollection)
			traktGroup.GET("/popular", traktChart(trakt.TopMovies, "popular", renderTraktMovies))
			traktGroup.GET("/recommendations", traktTopOf(trakt.TopMovies, "recommendations", 5, renderTraktMovies))
			traktGroup.GET("/trending", traktChart(trakt.TopMovies, "trending", renderTraktMovies))
			traktGroup.GET("/toplists", TopTraktLists)
			traktGroup.GET("/played", traktChart(trakt.TopMovies, "played", renderTraktMovies))
			traktGroup.GET("/watched", traktChart(trakt.TopMovies, "watched", renderTraktMovies))
			traktGroup.GET("/collected", traktChart(trakt.TopMovies, "collected", renderTraktMovies))
			traktGroup.GET("/anticipated", traktChart(trakt.TopMovies, "anticipated", renderTraktMovies))
			traktGroup.GET("/boxoffice", traktTopOf(trakt.TopMovies, "boxoffice", 1, renderTraktMovies))
			traktGroup.GET("/history", traktHistory(traktSynced(trakt.HistoryMovies, "HistoryMovies", tracker.MoviesWatched), renderTraktMovies))

			lists := traktGroup.Group("/lists")
			{
				lists.GET("/", MoviesTraktLists)
				lists.GET("/:user/:listId", traktUserList(trakt.ListItemsMovies, renderTraktMovies))
			}

			calendars := traktGroup.Group("/calendars")
			{
				calendars.GET("/", CalendarMovies)
				calendars.GET("/movies", traktCalendar(trakt.CalendarMovies, "my/movies", renderCalendarMovies(false)))
				calendars.GET("/releases", traktCalendar(trakt.CalendarMovies, "my/dvd", renderCalendarMovies(true)))
				calendars.GET("/allmovies", traktCalendar(trakt.CalendarMovies, "all/movies", renderCalendarMovies(false)))
				calendars.GET("/allreleases", traktCalendar(trakt.CalendarMovies, "all/dvd", renderCalendarMovies(true)))
			}
		}
	}
	movie := r.Group("/movie", nextPage.userFirst)
	{
		movie.GET("/:tmdbId/infolabels", InfoLabelsMovie(s))
		movie.GET("/:tmdbId/download", MovieRun("download", s))
		movie.GET("/:tmdbId/download/*ident", MovieRun("download", s))
		movie.GET("/:tmdbId/links", MovieRun("links", s))
		movie.GET("/:tmdbId/links/*ident", MovieRun("links", s))
		movie.GET("/:tmdbId/forcelinks", MovieRun("forcelinks", s))
		movie.GET("/:tmdbId/forcelinks/*ident", MovieRun("forcelinks", s))
		movie.GET("/:tmdbId/play", MovieRun("play", s))
		movie.GET("/:tmdbId/play/*ident", MovieRun("play", s))
		movie.GET("/:tmdbId/forceplay", MovieRun("forceplay", s))
		movie.GET("/:tmdbId/forceplay/*ident", MovieRun("forceplay", s))
		movie.GET("/:tmdbId/watchlist/add", TrackerListAction(movieType, tracker.LocationWatchlist, true))
		movie.GET("/:tmdbId/watchlist/remove", TrackerListAction(movieType, tracker.LocationWatchlist, false))
		movie.GET("/:tmdbId/collection/add", TrackerListAction(movieType, tracker.LocationCollection, true))
		movie.GET("/:tmdbId/collection/remove", TrackerListAction(movieType, tracker.LocationCollection, false))
		movie.GET("/:tmdbId/watched", ToggleWatched("movie", true))
		movie.GET("/:tmdbId/watched/*ident", ToggleWatched("movie", true))
		movie.GET("/:tmdbId/unwatched", ToggleWatched("movie", false))
		movie.GET("/:tmdbId/unwatched/*ident", ToggleWatched("movie", false))
	}

	shows := r.Group("/shows", nextPage.userFirst)
	{
		shows.GET("/", TVIndex)
		shows.GET("/search", SearchShows)
		shows.GET("/advanced", AdvancedSearch("shows"))
		shows.GET("/advanced/edit/:field", AdvancedSearchEdit("shows"))
		shows.GET("/advanced/results", AdvancedSearchResults("shows"))
		shows.GET("/popular", PopularShows)
		shows.GET("/popular/genre/:genre", PopularShows)
		shows.GET("/popular/language/:language", PopularShows)
		shows.GET("/popular/country/:country", PopularShows)
		shows.GET("/recent/shows", RecentShows)
		shows.GET("/recent/shows/genre/:genre", RecentShows)
		shows.GET("/recent/shows/language/:language", RecentShows)
		shows.GET("/recent/shows/country/:country", RecentShows)
		shows.GET("/recent/episodes", RecentEpisodes)
		shows.GET("/recent/episodes/genre/:genre", RecentEpisodes)
		shows.GET("/recent/episodes/language/:language", RecentEpisodes)
		shows.GET("/recent/episodes/country/:country", RecentEpisodes)
		shows.GET("/top", TopRatedShows)
		shows.GET("/random", RandomShows)
		shows.GET("/people", PopularPeople("shows"))
		shows.GET("/person/:id", PersonShows)
		shows.GET("/mostvoted", TVMostVoted)
		shows.GET("/genres", TVGenres)
		shows.GET("/languages", TVLanguages)
		shows.GET("/countries", TVCountries)
		shows.GET("/library", TVLibrary)
		shows.GET("/elementum_library", TVElementumLibrary)

		trackerGroup := shows.Group("/tracker")
		{
			trackerGroup.GET("/watchlist", trackerView(traktShowsWatchlist, trackerListView(tracker.KindWatchlist, tracker.ShowType, tracker.ShowsWatchlisted)))
			trackerGroup.GET("/collection", trackerView(traktShowsCollection, trackerListView(tracker.KindCollection, tracker.ShowType, tracker.EpisodesCollected)))
			trackerGroup.GET("/progress", trackerView(traktShowsProgress, trackerProgressView))
			trackerGroup.GET("/lists/", trackerView(TVTraktLists, trackerListsView(showType)))
			trackerGroup.GET("/lists/:listId", trackerListView(tracker.KindList, tracker.ShowType, tracker.ListsUpdated))
		}

		traktGroup := shows.Group("/trakt")
		{
			traktGroup.GET("/watchlist", traktShowsWatchlist)
			traktGroup.GET("/collection", traktShowsCollection)
			traktGroup.GET("/popular", traktChart(trakt.TopShows, "popular", renderTraktShows))
			traktGroup.GET("/recommendations", traktTopOf(trakt.TopShows, "recommendations", 5, renderTraktShows))
			traktGroup.GET("/trending", traktChart(trakt.TopShows, "trending", renderTraktShows))
			traktGroup.GET("/played", traktChart(trakt.TopShows, "played", renderTraktShows))
			traktGroup.GET("/watched", traktChart(trakt.TopShows, "watched", renderTraktShows))
			traktGroup.GET("/collected", traktChart(trakt.TopShows, "collected", renderTraktShows))
			traktGroup.GET("/anticipated", traktChart(trakt.TopShows, "anticipated", renderTraktShows))
			traktGroup.GET("/progress", traktShowsProgress)
			traktGroup.GET("/history", traktHistory(traktSynced(trakt.HistoryShows, "HistoryShows", tracker.EpisodesWatched), renderTraktShows))

			lists := traktGroup.Group("/lists")
			{
				lists.GET("/", TVTraktLists)
				lists.GET("/:user/:listId", traktUserList(trakt.ListItemsShows, renderTraktShows))
			}

			calendars := traktGroup.Group("/calendars")
			{
				calendars.GET("/", CalendarShows)
				calendars.GET("/shows", traktCalendar(trakt.CalendarShows, "my/shows", renderCalendarShows))
				calendars.GET("/newshows", traktCalendar(trakt.CalendarShows, "my/shows/new", renderCalendarShows))
				calendars.GET("/premieres", traktCalendar(trakt.CalendarShows, "my/shows/premieres", renderCalendarShows))
				calendars.GET("/allshows", traktCalendar(trakt.CalendarShows, "all/shows", renderCalendarShows))
				calendars.GET("/allnewshows", traktCalendar(trakt.CalendarShows, "all/shows/new", renderCalendarShows))
				calendars.GET("/allpremieres", traktCalendar(trakt.CalendarShows, "all/shows/premieres", renderCalendarShows))
			}
		}
	}
	show := r.Group("/show", nextPage.userFirst)
	{
		show.GET("/:showId/watched", ToggleWatched("show", true))
		show.GET("/:showId/watched/*ident", ToggleWatched("show", true))
		show.GET("/:showId/unwatched", ToggleWatched("show", false))
		show.GET("/:showId/unwatched/*ident", ToggleWatched("show", false))
		show.GET("/:showId/seasons", ShowSeasons)
		show.GET("/:showId/season/:season/download", ShowSeasonRun("download", s))
		show.GET("/:showId/season/:season/download/*ident", ShowSeasonRun("download", s))
		show.GET("/:showId/season/:season/links", ShowSeasonRun("links", s))
		show.GET("/:showId/season/:season/links/*ident", ShowSeasonRun("links", s))
		show.GET("/:showId/season/:season/forcelinks", ShowSeasonRun("forcelinks", s))
		show.GET("/:showId/season/:season/forcelinks/*ident", ShowSeasonRun("forcelinks", s))
		show.GET("/:showId/season/:season/play", ShowSeasonRun("play", s))
		show.GET("/:showId/season/:season/play/*ident", ShowSeasonRun("play", s))
		show.GET("/:showId/season/:season/forceplay", ShowSeasonRun("forceplay", s))
		show.GET("/:showId/season/:season/forceplay/*ident", ShowSeasonRun("forceplay", s))
		show.GET("/:showId/season/:season/watched", ToggleWatched("season", true))
		show.GET("/:showId/season/:season/watched/*ident", ToggleWatched("season", true))
		show.GET("/:showId/season/:season/unwatched", ToggleWatched("season", false))
		show.GET("/:showId/season/:season/unwatched/*ident", ToggleWatched("season", false))
		show.GET("/:showId/season/:season/episodes", ShowEpisodes)
		show.GET("/:showId/season/:season/episode/:episode/infolabels", InfoLabelsEpisode(s))
		show.GET("/:showId/season/:season/episode/:episode/play", ShowEpisodeRun("play", s))
		show.GET("/:showId/season/:season/episode/:episode/play/*ident", ShowEpisodeRun("play", s))
		show.GET("/:showId/season/:season/episode/:episode/forceplay", ShowEpisodeRun("forceplay", s))
		show.GET("/:showId/season/:season/episode/:episode/forceplay/*ident", ShowEpisodeRun("forceplay", s))
		show.GET("/:showId/season/:season/episode/:episode/download", ShowEpisodeRun("download", s))
		show.GET("/:showId/season/:season/episode/:episode/download/*ident", ShowEpisodeRun("download", s))
		show.GET("/:showId/season/:season/episode/:episode/links", ShowEpisodeRun("links", s))
		show.GET("/:showId/season/:season/episode/:episode/links/*ident", ShowEpisodeRun("links", s))
		show.GET("/:showId/season/:season/episode/:episode/forcelinks", ShowEpisodeRun("forcelinks", s))
		show.GET("/:showId/season/:season/episode/:episode/forcelinks/*ident", ShowEpisodeRun("forcelinks", s))
		show.GET("/:showId/season/:season/episode/:episode/watched", ToggleWatched("episode", true))
		show.GET("/:showId/season/:season/episode/:episode/watched/*ident", ToggleWatched("episode", true))
		show.GET("/:showId/season/:season/episode/:episode/unwatched", ToggleWatched("episode", false))
		show.GET("/:showId/season/:season/episode/:episode/unwatched/*ident", ToggleWatched("episode", false))
		show.GET("/:showId/watchlist/add", TrackerListAction(showType, tracker.LocationWatchlist, true))
		show.GET("/:showId/watchlist/remove", TrackerListAction(showType, tracker.LocationWatchlist, false))
		show.GET("/:showId/collection/add", TrackerListAction(showType, tracker.LocationCollection, true))
		show.GET("/:showId/collection/remove", TrackerListAction(showType, tracker.LocationCollection, false))
	}
	// TODO: add routes for episode.
	// episode := r.Group("/episode")
	// {
	// 	episode.GET("/:episodeId/watchlist/add", AddEpisodeToWatchlist)
	// }

	library := r.Group("/library")
	{
		library.GET("/movie/add/:tmdbId", AddMovie)
		library.GET("/movie/remove/:tmdbId", RemoveMovie)
		library.GET("/movie/list/add/:listId", AddMoviesList)
		library.GET("/movie/play/:tmdbId", PlayMovie(s))
		library.GET("/show/add/:tmdbId", AddShow)
		library.GET("/show/remove/:tmdbId", RemoveShow)
		library.GET("/show/list/add/:listId", AddShowsList)
		library.GET("/show/play/:showId/:season/:episode", PlayShow(s))

		library.GET("/update", UpdateLibrary)
		library.GET("/unduplicate", UnduplicateLibrary)

		// DEPRECATED
		library.GET("/play/movie/:tmdbId", PlayMovie(s))
		library.GET("/play/show/:showId/season/:season/episode/:episode", PlayShow(s))
	}

	context := r.Group("/context")
	{
		context.GET("/media/query/:query/:action", ContextPlaySelector(s))
		context.GET("/media/:media/:kodiID/:action", ContextPlaySelector(s))
		context.GET("/library/:media/:kodiID/:action", ContextActionFromKodiLibrarySelector(s))
		torrents := context.Group("/torrents")
		{
			torrents.GET("/assign/:torrentId/kodi/:media/:kodiID", ContextAssignKodiSelector(s))
			torrents.GET("/assign/:torrentId/tmdb/movie/:tmdbId", ContextAssignTMDBSelector(s, "movie"))
			torrents.GET("/assign/:torrentId/tmdb/show/:tmdbId/season/:season", ContextAssignTMDBSelector(s, "season"))
			torrents.GET("/assign/:torrentId/tmdb/show/:tmdbId/season/:season/episode/:episode", ContextAssignTMDBSelector(s, "episode"))
		}
	}

	provider := r.Group("/provider")
	{
		provider.GET("/", ProviderList)
		provider.GET("/:provider/check", ProviderCheck)
		provider.GET("/:provider/enable", ProviderEnable)
		provider.GET("/:provider/disable", ProviderDisable)
		provider.GET("/:provider/failure", ProviderFailure)
		provider.GET("/:provider/settings", ProviderSettings)

		provider.GET("/:provider/movie/:tmdbId", ProviderGetMovie)
		provider.GET("/:provider/show/:showId/season/:season/episode/:episode", ProviderGetEpisode)
	}

	allproviders := r.Group("/providers")
	{
		allproviders.GET("/enable", ProvidersEnableAll)
		allproviders.GET("/disable", ProvidersDisableAll)
		allproviders.GET("/diagnose", ProvidersDiagnose)
		allproviders.GET("/builtin", BuiltinSettings)
	}

	repo := r.Group("/repository")
	{
		repo.GET("/:user/:repository/*filepath", repository.GetAddonFiles)
		repo.HEAD("/:user/:repository/*filepath", repository.GetAddonFilesHead)
	}

	// /trakt routes are kept as aliases for settings of older add-on versions
	for _, prefix := range []string{"/tracker", "/trakt"} {
		g := r.Group(prefix)
		g.GET("/authorize", AuthorizeTracker)
		g.GET("/deauthorize", DeauthorizeTracker)
		g.GET("/select_list/:action/:media", SelectTrackerUserList)
		g.GET("/select_sync_lists", SelectTrackerSyncLists)
		g.GET("/update", UpdateTracker)
	}

	r.GET("/setviewmode/:content_type", SetViewMode)

	r.GET("/subtitles", SubtitlesIndex(s))
	r.GET("/subtitle/:id", SubtitleGet)

	r.GET("/play", Play(s))
	r.GET("/play/*ident", Play(s))
	r.Any("/playuri", PlayURI(s))
	r.Any("/playuri/*ident", PlayURI(s))
	r.GET("/download", Download(s))
	r.GET("/download/*ident", Download(s))

	r.POST("/callbacks/:cid", providers.CallbackHandler)

	// r.GET("/notification", Notification(s))

	r.GET("/versions", Versions(s))

	cmd := r.Group("/cmd")
	{
		cmd.GET("/clear_cache_key/:key", ClearCache)
		cmd.GET("/clear_page_cache", ClearPageCache)
		cmd.GET("/clear_trakt_cache", ClearTraktCache)
		cmd.GET("/clear_tmdb_cache", ClearTmdbCache)

		cmd.GET("/reset_path", ResetPath)
		cmd.GET("/reset_path/:path", ResetCustomPath)
		cmd.GET("/open_path/:path", OpenCustomPath)

		cmd.GET("/leftovers", Leftovers(s))
		cmd.GET("/leftovers/delete", LeftoversDelete(s))
		cmd.GET("/leftovers/files/*path", LeftoversFile)
		cmd.GET("/leftovers/list", LeftoversWeb(s))
		cmd.POST("/leftovers/delete", LeftoversWebDelete(s))
		cmd.GET("/storage", Storage(s))
		cmd.GET("/storage/refresh", StorageRefresh)

		cmd.GET("/paste/:type", Pastebin)
		cmd.POST("/paste/:type", PastebinLink)

		cmd.GET("/select_interface/:type", SelectNetworkInterface)

		cmd.GET("/select_language", SelectLanguage)
		cmd.GET("/select_second_language", SelectSecondLanguage)
		cmd.GET("/select_strm_language", SelectStrmLanguage)

		database := cmd.Group("/database")
		{
			database.GET("/clear_movies", ClearDatabaseMovies)
			database.GET("/clear_shows", ClearDatabaseShows)
			database.GET("/clear_deleted_movies", ClearDatabaseDeletedMovies)
			database.GET("/clear_deleted_shows", ClearDatabaseDeletedShows)
			database.GET("/clear_torrent_history", ClearDatabaseTorrentHistory)
			database.GET("/clear_search_history", ClearDatabaseSearchHistory)
			database.GET("/clear_database", ClearDatabase)
			database.GET("/compact_database", CompactDatabase)
		}

		cache := cmd.Group("/cache")
		{
			cache.GET("/clear_tmdb", ClearCacheTMDB)
			cache.GET("/clear_trakt", ClearCacheTrakt)
			cache.GET("/clear_cache", ClearCache)
			cache.GET("/compact_cache", CompactCache)
		}
	}

	menu := r.Group("/menu")
	{
		menu.GET("/:type/add", MenuAdd)
		menu.GET("/:type/remove", MenuRemove)
	}

	MovieMenu.Load()
	TVMenu.Load()

	return r
}
