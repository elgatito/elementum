package providers

import (
	"cmp"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/anacrolix/sync"
	"github.com/goccy/go-json"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"
	"github.com/gin-gonic/gin"
	"github.com/op/go-logging"
)

// AddonSearcher ...
type AddonSearcher struct {
	MovieSearcher
	SeasonSearcher
	EpisodeSearcher

	addonID      string
	callbackHost string
	xbmcHost     *xbmc.XBMCHost
	log          *logging.Logger
}

var cbLock sync.Mutex
var callbacks = map[string]chan []byte{}

// GetCallback ...
func GetCallback() (string, chan []byte) {
	cid := strconv.Itoa(rand.Int())
	c := make(chan []byte, 1) // make sure we don't block clients when we write on it
	cbLock.Lock()
	callbacks[cid] = c
	cbLock.Unlock()
	return cid, c
}

// takeCallback forgets a callback and returns it, nil when it is gone: answered already, or too slow.
func takeCallback(cid string) chan []byte {
	cbLock.Lock()
	defer cbLock.Unlock()

	c := callbacks[cid]
	delete(callbacks, cid)
	return c
}

// CallbackHandler ...
func CallbackHandler(ctx *gin.Context) {
	if c := takeCallback(ctx.Params.ByName("cid")); c != nil {
		body, _ := io.ReadAll(ctx.Request.Body)
		c <- body
	}
}

// CallbackHost returns daemon address, that Kodi uses to send provider results back.
// Kodi requests came to the address it can reach, but Web UI could be opened by an address, that chosen Kodi can't reach.
func CallbackHost(ctx *gin.Context, xbmcHost *xbmc.XBMCHost) string {
	if ctx.GetHeader("User-Agent") == "plugin.video.elementum" || xbmcHost == nil {
		return ctx.Request.Host
	}

	host := config.Args.ServerExternalIP
	if host == "" {
		localIP, err := ip.LocalIPFor(xbmcHost.Host)
		if err != nil {
			return ctx.Request.Host
		}
		host = localIP.String()
	}
	return net.JoinHostPort(host, strconv.Itoa(config.Args.LocalPort))
}

func getSearchers(xbmcHost *xbmc.XBMCHost, callbackHost string) []any {
	list := make([]any, 0)
	if useBuiltin() {
		list = append(list, builtinSearcher{NewAddonSearcher(xbmcHost, callbackHost, "builtin")})
	}
	if !useKodi(xbmcHost) {
		return list
	}
	for _, addon := range xbmcHost.GetAddons("xbmc.python.script", "executable", true).Addons {
		if strings.HasPrefix(addon.ID, "script.elementum.") {
			list = append(list, NewAddonSearcher(xbmcHost, callbackHost, addon.ID))
		}
	}
	return list
}

// GetMovieSearchers ...
func GetMovieSearchers(xbmcHost *xbmc.XBMCHost, callbackHost string) []MovieSearcher {
	searchers := make([]MovieSearcher, 0)
	for _, searcher := range getSearchers(xbmcHost, callbackHost) {
		searchers = append(searchers, searcher.(MovieSearcher))
	}
	return searchers
}

// GetSeasonSearchers ...
func GetSeasonSearchers(xbmcHost *xbmc.XBMCHost, callbackHost string) []SeasonSearcher {
	searchers := make([]SeasonSearcher, 0)
	for _, searcher := range getSearchers(xbmcHost, callbackHost) {
		searchers = append(searchers, searcher.(SeasonSearcher))
	}
	return searchers
}

// GetEpisodeSearchers ...
func GetEpisodeSearchers(xbmcHost *xbmc.XBMCHost, callbackHost string) []EpisodeSearcher {
	searchers := make([]EpisodeSearcher, 0)
	for _, searcher := range getSearchers(xbmcHost, callbackHost) {
		searchers = append(searchers, searcher.(EpisodeSearcher))
	}
	return searchers
}

// GetSearchers ...
func GetSearchers(xbmcHost *xbmc.XBMCHost, callbackHost string) []Searcher {
	searchers := make([]Searcher, 0)
	for _, searcher := range getSearchers(xbmcHost, callbackHost) {
		searchers = append(searchers, searcher.(Searcher))
	}
	return searchers
}

// NewAddonSearcher ...
func NewAddonSearcher(xbmcHost *xbmc.XBMCHost, callbackHost string, addonID string) *AddonSearcher {
	if callbackHost == "" {
		if config.Args.LocalHost != "" {
			callbackHost = fmt.Sprintf("%s:%d", config.Args.LocalHost, config.Args.LocalPort)
		} else {
			callbackHost = fmt.Sprintf("%s:%d", "127.0.0.1", config.Args.LocalPort)
		}
	}

	return &AddonSearcher{
		xbmcHost:     xbmcHost,
		addonID:      addonID,
		callbackHost: callbackHost,
		log:          logging.MustGetLogger(fmt.Sprintf("AddonSearcher %s", addonID)),
	}
}

func (as *AddonSearcher) general() GeneralSearchObject {
	return GeneralSearchObject{
		ProxyURL:         config.Get().ProxyURL,
		ElementumURL:     ip.ElementumURL(as.xbmcHost),
		InternalProxyURL: ip.InternalProxyURL(as.xbmcHost),
	}
}

// GetQuerySearchObject ...
func (as *AddonSearcher) GetQuerySearchObject(query string) *QuerySearchObject {
	return &QuerySearchObject{GeneralSearchObject: as.general(), Query: query}
}

// GetMovieSearchSilentObject ...
func (as *AddonSearcher) GetMovieSearchSilentObject(movie *tmdb.Movie, withAuth bool) *MovieSearchObject {
	o := as.GetMovieSearchObject(movie)
	o.Silent = true
	o.SkipAuth = !withAuth

	return o
}

// GetMovieSearchObject ...
func (as *AddonSearcher) GetMovieSearchObject(movie *tmdb.Movie) *MovieSearchObject {
	year, _ := strconv.Atoi(strings.Split(movie.ReleaseDate, "-")[0])
	title := movie.OriginalTitle

	// The earliest year of release in each country
	years := map[string]int{}
	if movie.ReleaseDates != nil {
		for _, r := range movie.ReleaseDates.Results {
			for _, d := range r.ReleaseDates {
				if d == nil {
					continue
				}
				country := strings.ToLower(r.Iso3166_1)
				y, _ := strconv.Atoi(strings.Split(d.ReleaseDate, "-")[0])
				if y > 0 && (years[country] == 0 || y < years[country]) {
					years[country] = y
				}
				if y > 0 && y < year && config.Get().ProviderUseLowestReleaseDate {
					year = y
				}
			}
		}
	}
	years["original"] = year

	sObject := &MovieSearchObject{
		GeneralSearchObject: as.general(),

		IMDBId: movie.IMDBId,
		TMDBId: movie.ID,
		Title:  NormalizeTitle(title),
		Year:   year,
		Years:  years,
		Titles: movieTitles(movie),
	}

	return sObject
}

func movieTitles(movie *tmdb.Movie) map[string]string {
	var alternative []*tmdb.AlternativeTitle
	if movie.AlternativeTitles != nil {
		alternative = movie.AlternativeTitles.Titles
	}
	var translations []*tmdb.Translation
	if movie.Translations != nil {
		translations = movie.Translations.Translations
	}
	return searchTitles(movie.OriginalTitle, movie.OriginalLanguage, movie.GetTitle(), alternative, translations)
}

func showTitles(show *tmdb.Show) map[string]string {
	var alternative []*tmdb.AlternativeTitle
	if show.AlternativeTitles != nil {
		alternative = show.AlternativeTitles.Titles
	}
	var translations []*tmdb.Translation
	if show.Translations != nil {
		translations = show.Translations.Translations
	}
	return searchTitles(show.OriginalName, show.OriginalLanguage, show.GetName(), alternative, translations)
}

// searchTitles collects the titles providers can search with, by country and by language.
func searchTitles(original, originalLanguage, localized string, alternative []*tmdb.AlternativeTitle, translations []*tmdb.Translation) map[string]string {
	titles := map[string]string{"original": NormalizeTitle(original), "source": original}

	var romaji string
	for _, title := range alternative {
		lang := strings.ToLower(title.Iso3166_1)
		titles[lang] = NormalizeTitle(title.Title)
		if lang == "us" {
			titles["en"] = titles[lang]
		}
		// try to find title in Romaji for anime
		if lang == "jp" && strings.ToLower(title.Type) == "romaji" {
			romaji = titles[lang]
		}
	}
	if romaji != "" {
		titles["jp"] = romaji
	}

	for _, tr := range translations {
		if tr.Data == nil {
			continue
		}
		// Movies have a title, shows a name
		if title := NormalizeTitle(cmp.Or(tr.Data.Title, tr.Data.Name)); title != "" {
			titles[strings.ToLower(tr.Iso3166_1)] = title
			titles[strings.ToLower(tr.Iso639_1)] = title
		}
	}

	titles[strings.ToLower(originalLanguage)] = titles["original"]
	titles[strings.ToLower(config.Get().Language)] = NormalizeTitle(localized)

	return titles
}

// GetSeasonSearchObject ...
func (as *AddonSearcher) GetSeasonSearchObject(show *tmdb.Show, season *tmdb.Season) *SeasonSearchObject {
	year, _ := strconv.Atoi(strings.Split(season.AirDate, "-")[0])
	title := show.OriginalName

	sObject := &SeasonSearchObject{
		GeneralSearchObject: as.general(),

		IMDBId:     show.ExternalIDs.IMDBId,
		TVDBId:     util.StrInterfaceToInt(show.ExternalIDs.TVDBID),
		ShowTMDBId: show.ID,
		Title:      NormalizeTitle(title),
		Titles:     showTitles(show),
		Year:       year,
		Season:     season.Season,
		Anime:      show.IsAnime(),
	}

	return sObject
}

// GetEpisodeSearchObject ...
func (as *AddonSearcher) GetEpisodeSearchObject(show *tmdb.Show, season *tmdb.Season, episode *tmdb.Episode) *EpisodeSearchObject {
	if show == nil || season == nil || episode == nil {
		return nil
	}

	seasonCurrent := show.GetSeasonByRealNumber(episode.SeasonNumber)
	seasonFirst := show.GetSeasonByRealNumber(1)

	seasonYear := 0
	showYear := 0

	year, _ := strconv.Atoi(strings.Split(episode.AirDate, "-")[0])

	if seasonCurrent != nil {
		seasonYear, _ = strconv.Atoi(strings.Split(seasonCurrent.AirDate, "-")[0])
	}
	if seasonFirst != nil {
		showYear, _ = strconv.Atoi(strings.Split(seasonFirst.AirDate, "-")[0])
	}

	title := show.OriginalName

	seasonName := ""
	if s := show.GetSeasonByRealNumber(episode.SeasonNumber); s != nil {
		seasonName = s.Name
	}

	tvdbID := util.StrInterfaceToInt(show.ExternalIDs.TVDBID)

	// Some Torrents use absolute episodes range in name.
	// Provider can use Absolute number to filter such.
	absoluteNumber, episodeNumber := 0, episode.EpisodeNumber
	if season.GetFirstEpisodeNumber() > 1 {
		// If season starts with episode number > 1, we need to adjust absolute number
		// to be able to search for absolute episodes.
		absoluteNumber = episode.EpisodeNumber
		episodeNumber -= show.EpisodesTillSeason(episode.SeasonNumber)
	} else {
		absoluteNumber = episode.EpisodeNumber + show.EpisodesTillSeason(episode.SeasonNumber)
	}

	// Try with TVDB as the fallback
	if absoluteNumber == 0 && tvdbID > 0 {
		an, st := show.ShowInfo(episode)

		if an != 0 {
			absoluteNumber = an
		}
		if st != "" {
			title = st
		}
	}

	sObject := &EpisodeSearchObject{
		GeneralSearchObject: as.general(),

		IMDBId:         show.ExternalIDs.IMDBId,
		TVDBId:         tvdbID,
		TMDBId:         episode.ID,
		ShowTMDBId:     show.ID,
		Title:          NormalizeTitle(title),
		Titles:         showTitles(show),
		Season:         episode.SeasonNumber,
		SeasonName:     seasonName,
		Episode:        episodeNumber,
		Year:           year,
		SeasonYear:     seasonYear,
		ShowYear:       showYear,
		AbsoluteNumber: absoluteNumber,
		Anime:          show.IsAnime(),
	}

	return sObject
}

func (as *AddonSearcher) call(method string, searchObject any) []*bittorrent.TorrentFile {
	torrents := make([]*bittorrent.TorrentFile, 0)
	result, ok := as.callRaw(method, searchObject)
	if !ok {
		as.log.Warningf("Provider %s did not answer. Ignored.", as.addonID)
	} else if err := json.Unmarshal(result, &torrents); err != nil {
		log.Errorf("Failed to unmarshal torrents: %s", err)
	}

	return torrents
}

// SearchTimeout is how long providers are waited for
func SearchTimeout() time.Duration {
	if config.Get().CustomProviderTimeoutEnabled {
		return time.Duration(config.Get().CustomProviderTimeout) * time.Second
	}
	return providerTimeout()
}

// callRaw executes the addon and returns the callback body, ok is false if addon did not respond in time
func (as *AddonSearcher) callRaw(method string, searchObject any) (result []byte, ok bool) {
	cid, c := GetCallback()
	cbURL := fmt.Sprintf("http://%s/callbacks/%s", as.callbackHost, cid)

	payload := &SearchPayload{
		Method:           method,
		CallbackURL:      cbURL,
		CallbackLogin:    config.Args.LocalLogin,
		CallbackPassword: config.Args.LocalPassword,
		SearchObject:     searchObject,
	}

	if err := as.xbmcHost.ExecuteAddon(as.addonID, payload.String()); err != nil {
		as.log.Errorf("Can't start %s: %s", as.addonID, err)
		takeCallback(cid)
		return nil, false
	}

	select {
	case <-time.After(SearchTimeout()):
		takeCallback(cid)
		return nil, false
	case result = <-c:
		return result, true
	}
}

// SearchLinks ...
func (as *AddonSearcher) SearchLinks(query string) []*bittorrent.TorrentFile {
	return as.call("search", as.GetQuerySearchObject(query))
}

// SearchMovieLinks ...
func (as *AddonSearcher) SearchMovieLinks(movie *tmdb.Movie) []*bittorrent.TorrentFile {
	if movie == nil {
		return []*bittorrent.TorrentFile{}
	}

	return as.call("search_movie", as.GetMovieSearchObject(movie))
}

// SearchMovieLinksSilent ...
func (as *AddonSearcher) SearchMovieLinksSilent(movie *tmdb.Movie, withAuth bool) []*bittorrent.TorrentFile {
	if movie == nil {
		return []*bittorrent.TorrentFile{}
	}

	return as.call("search_movie", as.GetMovieSearchSilentObject(movie, withAuth))
}

// SearchSeasonLinks ...
func (as *AddonSearcher) SearchSeasonLinks(show *tmdb.Show, season *tmdb.Season) []*bittorrent.TorrentFile {
	if show == nil || season == nil {
		return []*bittorrent.TorrentFile{}
	}

	return as.call("search_season", as.GetSeasonSearchObject(show, season))
}

// SearchEpisodeLinks ...
func (as *AddonSearcher) SearchEpisodeLinks(show *tmdb.Show, season *tmdb.Season, episode *tmdb.Episode) []*bittorrent.TorrentFile {
	if show == nil || season == nil || episode == nil {
		return []*bittorrent.TorrentFile{}
	}

	return as.call("search_episode", as.GetEpisodeSearchObject(show, season, episode))
}

// SearchEpisodeLinksSilent is SearchEpisodeLinks without Kodi dialogs in the provider.
func (as *AddonSearcher) SearchEpisodeLinksSilent(show *tmdb.Show, season *tmdb.Season, episode *tmdb.Episode, withAuth bool) []*bittorrent.TorrentFile {
	if show == nil || season == nil || episode == nil {
		return []*bittorrent.TorrentFile{}
	}

	o := as.GetEpisodeSearchObject(show, season, episode)
	o.Silent = true
	o.SkipAuth = !withAuth
	return as.call("search_episode", o)
}
