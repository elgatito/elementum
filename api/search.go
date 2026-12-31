package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/anacrolix/missinggo/perf"
	"github.com/asdine/storm/v3/q"
	"github.com/cespare/xxhash/v2"
	"github.com/gin-gonic/gin"
	"github.com/op/go-logging"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"
)

var searchLog = logging.MustGetLogger("search")

// Search ...
func Search(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost == nil {
			return
		}

		query := ctx.Query("q")
		keyboard := ctx.Query("keyboard")
		action := ctx.Query("action")
		silent := ctx.DefaultQuery("silent", "")
		index := ctx.DefaultQuery("index", "")
		historyType := ""
		listMode := wantsLinksList(ctx)

		runAction := "/play"
		if action == "download" {
			runAction = "/download"
		}

		if len(query) == 0 {
			searchHistoryProcess(ctx, historyType, keyboard)
			return
		}

		// Update query last use date to show it on the top
		database.GetStorm().AddSearchHistory(historyType, query)

		fakeTmdbID := bittorrent.SearchID(query)
		existingTorrent := s.HasTorrentByQuery(query)
		if existingTorrent != nil && !listMode && (silent != "" || config.Get().SilentStreamStart || existingTorrent.IsPlaying() || (existingTorrent.IsNextFile.Load() && config.Get().SmartEpisodeChoose) || confirmResume(ui.For(xbmcHost), existingTorrent.Title())) {
			xbmcHost.PlayURLWithTimeout(URLQuery(
				URLForXBMC("%s", runAction),
				"resume", existingTorrent.InfoHash(),
				"query", query,
				"tmdb", fakeTmdbID,
				"index", index,
				"type", "search"))
			return
		}

		if torrent := providers.InTorrentsMap(context.Background(), ui.For(xbmcHost), fakeTmdbID, fakeTmdbID); torrent != nil && !listMode {
			xbmcHost.PlayURLWithTimeout(URLQuery(
				URLForXBMC("%s", runAction), "uri", torrent.URI,
				"query", query,
				"tmdb", fakeTmdbID,
				"index", index,
				"type", "search"))
			return
		}

		var torrents []*bittorrent.TorrentFile
		var err error

		if torrents, err = providers.GetCachedTorrents(fakeTmdbID); err != nil || len(torrents) == 0 {
			torrents = searchLinks(xbmcHost, providers.CallbackHost(ctx, xbmcHost), query)

			providers.SetCachedTorrents(fakeTmdbID, torrents)
		}

		if listMode {
			renderLinks(ctx, torrents, URLForXBMC("%s", runAction),
				"query", query,
				"tmdb", fakeTmdbID,
				"index", index,
				"type", "search")
			return
		}

		if len(torrents) == 0 {
			ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30205]")
			return
		}

		choices := make([]string, 0, len(torrents))
		for _, torrent := range torrents {
			resolution := ""
			if torrent.Resolution > 0 {
				resolution = fmt.Sprintf("[B]%s[/B] ", util.ApplyColor(bittorrent.Resolutions[torrent.Resolution], bittorrent.Colors[torrent.Resolution]))
			}

			info := make([]string, 0)
			if torrent.Size != "" {
				info = append(info, fmt.Sprintf("[B][%s][/B]", torrent.Size))
			}
			if torrent.RipType > 0 {
				info = append(info, bittorrent.Rips[torrent.RipType])
			}
			if torrent.VideoCodec > 0 {
				info = append(info, bittorrent.Codecs[torrent.VideoCodec])
			}
			if torrent.AudioCodec > 0 {
				info = append(info, bittorrent.Codecs[torrent.AudioCodec])
			}
			if torrent.Provider != "" {
				info = append(info, fmt.Sprintf(" - [B]%s[/B]", torrent.Provider))
			}

			multi := ""
			if torrent.Multi {
				multi = multiType
			}

			label := fmt.Sprintf("%s(%d / %d) %s\n%s\n%s%s",
				resolution,
				torrent.Seeds,
				torrent.Peers,
				strings.Join(info, " "),
				torrent.Name,
				kodiIcon(xbmcHost, torrent.Icon),
				multi,
			)
			choices = append(choices, label)
		}

		choice := -1
		if detectPlayAction("", searchType) == "play" {
			choice = 0
		} else {
			choice = selectLink(xbmcHost, query, choices)
		}

		if choice >= 0 {
			AddToTorrentsMap(fakeTmdbID, torrents[choice])

			xbmcHost.PlayURLWithTimeout(URLQuery(
				URLForXBMC("%s", runAction),
				"uri", torrents[choice].URI,
				"query", query,
				"tmdb", fakeTmdbID,
				"index", index,
				"type", "search"))
			return
		}
	}
}

// wantsLinksList reports whether the caller wants found links in the response instead of a selection dialog in Kodi:
// direct HTTP clients (web UI, remote API) or plugin:// callers that pass "list=1".
func wantsLinksList(ctx *gin.Context) bool {
	return ctx.GetHeader("User-Agent") != "plugin.video.elementum" || ctx.Query("list") != ""
}

// renderLinks responds with torrents as playable items, each pointing to route with "uri" and query added.
func renderLinks(ctx *gin.Context, torrents []*bittorrent.TorrentFile, route string, query ...string) {
	items := make(xbmc.ListItems, 0, len(torrents))
	for _, t := range torrents {
		info := []string{fmt.Sprintf("%d / %d", t.Seeds, t.Peers)}
		if t.Resolution > 0 {
			info = append(info, bittorrent.Resolutions[t.Resolution])
		}
		if t.Size != "" {
			info = append(info, t.Size)
		}

		items = append(items, &xbmc.ListItem{
			Label: t.Name,
			// Provider name, may be colored with Kodi formatting, like "[COLOR FFFFDE00]RuTor[/COLOR]"
			Label2:     t.Provider,
			Icon:       providerIcon(ctx, t.Icon),
			Path:       URLQuery(route, append([]string{"uri", t.URI}, query...)...),
			IsPlayable: true,
			Info: &xbmc.ListItemInfo{
				Title:   t.Name,
				TagLine: strings.Join(info, " - "),
				Code:    t.InfoHash,
			},
		})
	}

	ctx.JSON(200, xbmc.NewViewFor(ctx, "", items))
}

// providerIcons keeps icon paths, that were sent as URLs, by their IDs
var providerIcons sync.Map

// providerIcon returns provider's icon for the caller. Icon is a file path on Kodi side:
// Kodi can read it itself (see kodiIcon), but browser can't, so it gets URL of ProviderIcon instead.
func providerIcon(ctx *gin.Context, path string) string {
	if path == "" {
		return path
	}
	if ctx.GetHeader("User-Agent") == "plugin.video.elementum" {
		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		return kodiIcon(xbmcHost, path)
	}

	return "/providericon/" + providerIconID(path)
}

func providerIconID(path string) string {
	id := strconv.FormatUint(xxhash.Sum64String(path), 16)
	providerIcons.Store(id, path)
	return id
}

// kodiIcon returns provider's icon for a dialog of Kodi: icons of the built-in search are files of this machine,
// so Kodi on another one gets URL of ProviderIcon. A file that is not here is an icon of that Kodi's own add-on.
func kodiIcon(xbmcHost *xbmc.XBMCHost, path string) string {
	if path == "" || xbmcHost == nil || ip.IsThisMachine(xbmcHost.Host) {
		return path
	}
	if _, err := os.Stat(config.WindowsToWSLPath(path)); err != nil {
		return path
	}
	return kodiFileURL(xbmcHost, "providericon", providerIconID(path))
}

// ProviderIcon serves provider icon to Web UI and to Kodi on another machine. Only paths, given by providers, can be served.
func ProviderIcon(ctx *gin.Context) {
	path, ok := providerIcons.Load(ctx.Param("id"))
	if !ok {
		ctx.Status(http.StatusNotFound)
		return
	}

	// Kodi on another machine has a path, that is not available here
	file := config.WindowsToWSLPath(path.(string))
	if _, err := os.Stat(file); err != nil {
		ctx.Status(http.StatusNotFound)
		return
	}
	ctx.Header("Cache-Control", "max-age=86400")
	ctx.File(file)
}

// confirmResume asks whether to resume an already added torrent; Kodi's timeout answer is yes.
func confirmResume(host ui.Host, title string) bool {
	yes, answered := host.Confirm(context.Background(), ui.Question{Title: "Elementum", Message: fmt.Sprintf("LOCALIZE[30608];;[B]%s[/B]", title), Style: ui.ConfirmFocused, Default: true})
	return yes || !answered
}

// selectLink shows the list of found links and returns the chosen index, -1 on cancel.
func selectLink(xbmcHost *xbmc.XBMCHost, subject string, choices []string) int {
	idx, ok := ui.For(xbmcHost).Select(context.Background(), ui.Question{Title: "LOCALIZE[30228]", Message: subject, Options: choices, Large: true})
	if !ok {
		return -1
	}
	return idx[0]
}

func searchLinks(xbmcHost *xbmc.XBMCHost, callbackHost string, query string) []*bittorrent.TorrentFile {
	searchLog.Infof("Searching providers for query: %s", query)

	searchers := providers.GetSearchers(xbmcHost, callbackHost)
	if len(searchers) == 0 {
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30204]")
	}

	return providers.Search(xbmcHost, searchers, query)
}

func searchHistoryProcess(ctx *gin.Context, historyType string, keyboard string) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	if len(keyboard) > 0 {
		query := ""
		if query, _ = ui.For(xbmcHost).Input(context.Background(), ui.Question{Title: "LOCALIZE[30206]"}); len(query) == 0 {
			return
		}
		searchHistoryAppend(ctx, historyType, query)
	} else {
		searchHistoryList(ctx, historyType)
	}
}

func searchHistoryAppend(ctx *gin.Context, historyType string, query string) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	database.GetStorm().AddSearchHistory(historyType, query)

	go xbmcHost.UpdatePath(searchHistoryGetXbmcURL(historyType, query))
	ctx.String(200, "")
}

func searchHistoryList(ctx *gin.Context, historyType string) {
	historyList := []string{}
	var qs []database.QueryHistory
	database.GetStormDB().Select(q.Eq("Type", historyType)).OrderBy("Dt").Reverse().Find(&qs)
	for _, q := range qs {
		historyList = append(historyList, q.Query)
	}

	urlPrefix := ""
	if len(historyType) > 0 {
		urlPrefix = "/" + historyType
	}

	items := make(xbmc.ListItems, 0, len(historyList)+1)
	items = append(items, &xbmc.ListItem{
		Label:     "LOCALIZE[30323]",
		Path:      URLQuery(URLForXBMC("%s", urlPrefix+"/search"), "keyboard", "1"),
		Thumbnail: config.AddonResource("img", "search.png"),
		Icon:      config.AddonResource("img", "search.png"),
	})

	for _, query := range historyList {
		items = append(items, &xbmc.ListItem{
			Label: query,
			Path:  searchHistoryGetXbmcURL(historyType, query),
			ContextMenu: [][]string{
				{
					"LOCALIZE[30406]",
					fmt.Sprintf("RunPlugin(%s)",
						URLQuery(URLForXBMC("/search/remove"),
							"query", query,
							"type", historyType,
						),
					),
				},
				{
					"LOCALIZE[30604]",
					fmt.Sprintf("RunPlugin(%s)",
						URLQuery(URLForXBMC("/search/clear"),
							"type", historyType,
						),
					),
				},
			},
		})
	}

	ctx.JSON(200, xbmc.NewViewFor(ctx, "", items))
}

// SearchRemove ...
func SearchRemove(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	query := ctx.DefaultQuery("query", "")
	historyType := ctx.DefaultQuery("type", "")

	if len(query) == 0 {
		return
	}

	log.Debugf("Removing query '%s' with history type '%s'", query, historyType)
	database.GetStorm().RemoveSearchHistory(historyType, query)
	xbmcHost.Refresh()

	ctx.String(200, "")
}

// SearchClear ...
func SearchClear(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	historyType := ctx.DefaultQuery("type", "")

	log.Debugf("Cleaning queries with history type %s", historyType)
	database.GetStorm().CleanSearchHistory(historyType)
	xbmcHost.Refresh()

	ctx.String(200, "")
}

func searchHistoryGetXbmcURL(historyType string, query string) string {
	urlPrefix := ""
	if len(historyType) > 0 {
		urlPrefix = "/" + historyType
	}

	return URLQuery(URLForXBMC("%s", urlPrefix+"/search"), "q", query)
}
