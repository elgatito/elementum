package api

import (
	"fmt"
	"net/http"

	"github.com/anacrolix/missinggo/perf"
	"github.com/asdine/storm/v3"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/xbmc"
)

// History ...
func History(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	infohash := ctx.Query("infohash")
	index := ctx.DefaultQuery("index", "")
	if torrent := InTorrentsHistory(infohash); torrent != nil {
		ctx.Redirect(302, URLQuery(
			URLForXBMC("/play"), "uri", torrent.URI, "index", index,
		))
		return
	}

	items := []*xbmc.ListItem{}
	for _, th := range torrentsHistory() {
		items = append(items, &xbmc.ListItem{
			Label: th.Name,
			Path:  torrentHistoryGetXbmcURL(th.InfoHash),
			ContextMenu: [][]string{
				{"LOCALIZE[30406]", fmt.Sprintf("RunPlugin(%s)",
					URLQuery(URLForXBMC("/history/remove"),
						"infohash", th.InfoHash,
					))},
			},
			Info: &xbmc.ListItemInfo{
				Mediatype: "video",
			},
			IsPlayable: true,
		})
	}

	ctx.JSON(200, xbmc.NewViewFor(ctx, "", items))
}

// torrentsHistory returns the history, newest first
func torrentsHistory() (ths []database.TorrentHistory) {
	if err := database.GetStormDB().AllByIndex("Dt", &ths, storm.Reverse()); err != nil {
		log.Infof("Could not get list of history items: %s", err)
	}
	return
}

// HistoryWeb lists the history for the Web UI
func HistoryWeb(ctx *gin.Context) {
	items := []gin.H{}
	for _, th := range torrentsHistory() {
		items = append(items, gin.H{"info_hash": th.InfoHash, "name": th.Name, "added_at": th.Dt.Unix()})
	}
	ctx.JSON(http.StatusOK, gin.H{"enabled": config.Get().UseTorrentHistory, "items": items})
}

// HistoryURI answers the address to add or play a torrent from the history with
func HistoryURI(ctx *gin.Context) {
	torrent := InTorrentsHistory(ctx.Query("infohash"))
	if torrent == nil {
		ctx.String(http.StatusNotFound, "not in the history")
		return
	}
	ctx.String(http.StatusOK, torrent.URI)
}

// HistoryRemove ...
func HistoryRemove(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx) // nil for the Web UI without Kodi

	infohash := ctx.DefaultQuery("infohash", "")

	if len(infohash) == 0 {
		return
	}

	log.Debugf("Removing infohash '%s' with torrent history", infohash)
	var th database.TorrentHistory
	if err := database.GetStormDB().One("InfoHash", infohash, &th); err == nil {
		database.GetStormDB().DeleteStruct(&th)
		database.GetStormDB().ReIndex(&database.TorrentHistory{})
	}

	xbmcHost.Refresh()

	ctx.String(200, "")
}

// HistoryClear ...
func HistoryClear(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx) // nil for the Web UI without Kodi

	log.Debugf("Cleaning queries with torrent history")
	if err := database.GetStormDB().Drop(&database.TorrentHistory{}); err != nil {
		log.Infof("Could not clean torrent history: %s", err)
	}
	database.GetStormDB().ReIndex(&database.TorrentHistory{})

	xbmcHost.Refresh()

	ctx.String(200, "")
}

func torrentHistoryGetXbmcURL(infohash string) string {
	return URLQuery(URLForXBMC("/history"), "infohash", infohash)
}
