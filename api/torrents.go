package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/dustin/go-humanize"
	"github.com/gin-gonic/gin"
	"github.com/op/go-logging"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/ident"
	"github.com/elgatito/elementum/xbmc"
)

var (
	torrentsLog = logging.MustGetLogger("torrents")
)

// TorrentsWeb ...
type TorrentsWeb struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	AddedTime     int64   `json:"added_time"`
	Size          string  `json:"size"`
	SizeBytes     int64   `json:"size_bytes"`
	Status        string  `json:"status"`
	StatusCode    int     `json:"status_code"`
	Progress      float64 `json:"progress"`
	Ratio         float64 `json:"ratio"`
	TimeRatio     float64 `json:"time_ratio"`
	SeedingTime   string  `json:"seeding_time"`
	SeedTime      float64 `json:"seed_time"`
	SeedTimeLimit int     `json:"seed_time_limit"`
	DownloadRate  float64 `json:"download_rate"`
	UploadRate    float64 `json:"upload_rate"`
	TotalDownload float64 `json:"total_download"`
	TotalUpload   float64 `json:"total_upload"`
	Seeders       int     `json:"seeders"`
	SeedersTotal  int     `json:"seeders_total"`
	Peers         int     `json:"peers"`
	PeersTotal    int     `json:"peers_total"`
}

// TorrentFilesWeb ...
type TorrentFilesWeb struct {
	// Memory storage downloads only what is being played, so its files cannot be switched
	Switchable bool              `json:"switchable"`
	Files      []*TorrentFileWeb `json:"files"`
}

// TorrentFileWeb ...
type TorrentFileWeb struct {
	Index    int    `json:"index"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Download bool   `json:"download"`
}

// AddToTorrentsMap ...
func AddToTorrentsMap(tmdbID string, torrent *bittorrent.TorrentFile) {
	defer perf.ScopeTimer()()

	if strings.HasPrefix(torrent.URI, "magnet") {
		torrentsLog.Debugf("Saving torrent entry for TMDB: %#v", tmdbID)
		if b, err := torrent.MarshalJSON(); err == nil {
			database.GetStorm().AddTorrentLink(tmdbID, torrent.InfoHash, b, false)
		}

		return
	}

	b, err := os.ReadFile(torrent.URI)
	if err != nil {
		return
	}

	torrentsLog.Debugf("Saving torrent entry for TMDB: %#v", tmdbID)
	database.GetStorm().AddTorrentLink(tmdbID, torrent.InfoHash, b, false)
}

// AssignTorrent assigns torrent by its id to elementum's item by its TMDB id
func AssignTorrent(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrentID := ctx.Params.ByName("torrentId")

		var infoHash string
		var metadata []byte
		var found bool

		//Try to find torrent in torrents history first
		if config.Get().UseTorrentHistory {
			var th database.TorrentHistory
			if err := database.GetStormDB().One("InfoHash", torrentID, &th); err == nil {
				infoHash = th.InfoHash
				metadata = th.Metadata
				found = true
			}
		}

		//Try to find torrent in active torrents list
		if !found {
			torrent, err := GetTorrentFromParam(s, torrentID)
			if err != nil {
				log.Error(err.Error())
				ui.ToastOn(ui.For(xbmcHost), err.Error())
				ctx.Error(err)
				return
			}
			infoHash = torrent.InfoHash()
			metadata = torrent.GetMetadata()
		}

		tmdbID := ctx.Params.ByName("tmdbId")

		log.Infof("AssignTorrent %s to tmdbID %s", torrentID, tmdbID)

		// make old torrent disappear from "found in active torrents" dialog in runtime
		tmdbInt, _ := strconv.Atoi(tmdbID)
		var ti database.TorrentAssignItem
		if err := database.GetStormDB().One("TmdbID", tmdbInt, &ti); err == nil {
			// check that old torrent is not equal to chosen torrent
			oldInfoHash := ti.InfoHash
			if oldInfoHash != infoHash {
				oldTorrent := s.GetTorrentByHash(oldInfoHash)
				if oldTorrent != nil {
					oldTorrent.DBItem.ID = 0
					oldTorrent.DBItem.ShowID = 0
				}
			}
		}

		database.GetStorm().AddTorrentLink(tmdbID, infoHash, metadata, false)

		// TODO: if we will pass media type and season/episode number to this func, then we also can
		// update torrent's DBItem in queue so it will be used in "found in active torrents" dialog in runtime
		// torrent.DBItem.ID/ShowID/Season/Episode = tmdbInt/...
		// but this will make things uglier and it does not give much value

		ctx.JSON(200, nil)
	}
}

// InTorrentsMap asks to reuse the torrent chosen earlier for tmdbID; a declined torrent is also dropped from the search cache under cacheKey
func InTorrentsMap(xbmcHost *xbmc.XBMCHost, tmdbID, cacheKey string) *bittorrent.TorrentFile {
	if !config.Get().UseCacheSelection || tmdbID == "" {
		return nil
	}

	defer perf.ScopeTimer()()

	tmdbInt, _ := strconv.Atoi(tmdbID)
	var ti database.TorrentAssignItem
	var tm database.TorrentAssignMetadata
	if err := database.GetStormDB().One("TmdbID", tmdbInt, &ti); err != nil {
		return nil
	}
	if err := database.GetStormDB().One("InfoHash", ti.InfoHash, &tm); err != nil {
		return nil
	}

	torrent := &bittorrent.TorrentFile{}
	if tm.Metadata[0] == '{' {
		torrent.UnmarshalJSON(tm.Metadata)
	} else {
		torrent.LoadFromBytes(tm.Metadata)
	}

	if len(torrent.URI) > 0 {
		if config.Get().SilentStreamStart {
			return torrent
		}
		// Unanswered counts as declined.
		if yes, _ := ui.For(xbmcHost).Confirm(context.Background(), ui.Question{Title: "Elementum", Message: fmt.Sprintf("LOCALIZE[30260];;[B]%s[/B]", torrent.Title), Style: ui.ConfirmFocused, Default: true}); yes {
			return torrent
		}
	}

	database.GetStormDB().DeleteStruct(&ti)
	database.GetStorm().CleanupTorrentLink(ti.InfoHash)

	// Otherwise auto-play picks the declined (often dead) torrent from cached results again
	if cached, err := providers.GetCachedTorrents(cacheKey); err == nil && len(cached) > 0 {
		kept := slices.DeleteFunc(cached, func(t *bittorrent.TorrentFile) bool { return t.InfoHash == ti.InfoHash })
		if len(kept) != len(cached) {
			providers.SetCachedTorrents(cacheKey, kept)
		}
	}

	return nil
}

// InTorrentsHistory ...
func InTorrentsHistory(infohash string) *bittorrent.TorrentFile {
	if !config.Get().UseTorrentHistory || infohash == "" {
		return nil
	}

	defer perf.ScopeTimer()()

	var th database.TorrentHistory
	if err := database.GetStormDB().One("InfoHash", infohash, &th); err != nil {
		return nil
	}

	if len(infohash) > 0 && len(th.Metadata) > 0 {
		torrent := &bittorrent.TorrentFile{}
		if th.Metadata[0] == '{' {
			torrent.UnmarshalJSON(th.Metadata)
		} else {
			torrent.LoadFromBytes(th.Metadata)
		}

		if len(torrent.URI) > 0 {
			return torrent
		}
	}

	return nil
}

// ListTorrents ...
func ListTorrents(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrents := s.GetTorrents()
		items := make(xbmc.ListItems, 0, len(torrents))
		if len(torrents) == 0 {
			ctx.JSON(200, xbmc.NewViewFor(ctx, "", items))
			return
		}

		// Each Translate is a JSON-RPC round trip to Kodi, so do it once per status, not per torrent
		translated := map[int]string{}

		for _, t := range torrents {
			if t == nil || t.Closer.IsSet() || s.Closer.IsSet() {
				continue
			}

			torrentName := t.Name()
			progress := t.GetProgress()
			statusCode := t.GetSmartState()
			status, ok := translated[statusCode]
			if !ok {
				status = ui.Translate(ui.LanguageOf(xbmcHost), bittorrent.StatusStrings[statusCode])
				translated[statusCode] = status
			}

			torrentAction := []string{"LOCALIZE[30231]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/pause/%s", t.InfoHash()))}
			sessionAction := []string{"LOCALIZE[30233]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/pause"))}

			if s.IsPaused() {
				sessionAction = []string{"LOCALIZE[30234]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/resume"))}
			} else if t.GetPaused() {
				torrentAction = []string{"LOCALIZE[30235]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/resume/%s", t.InfoHash()))}
			}

			color := "white"
			switch statusCode {
			case bittorrent.StatusPaused, bittorrent.StatusFinished:
				color = "grey"
			case bittorrent.StatusSeeding:
				color = "green"
			case bittorrent.StatusBuffering:
				color = "blue"
			case bittorrent.StatusFinding:
				color = "orange"
			case bittorrent.StatusChecking:
				color = "teal"
			case bittorrent.StatusAllocating:
				color = "black"
			case bittorrent.StatusStalled:
				color = "red"
			}

			playURL := t.GetPlayURL("")

			item := xbmc.ListItem{
				Label: fmt.Sprintf("%.2f%% - %s - %s", progress, util.ApplyColor(status, color), torrentName),
				Path:  playURL,
				Info: &xbmc.ListItemInfo{
					Title: torrentName,
				},
			}

			item.ContextMenu = [][]string{
				{"LOCALIZE[30230]", fmt.Sprintf("PlayMedia(%s)", playURL)},
				torrentAction,
				sessionAction,
			}

			if !t.IsMemoryStorage() {
				downloadAllAction := []string{"LOCALIZE[30531]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/downloadall/%s", t.InfoHash()))}
				if !t.HasAvailableFiles() {
					downloadAllAction = []string{"LOCALIZE[30532]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/undownloadall/%s", t.InfoHash()))}
				}

				item.ContextMenu = append(item.ContextMenu,
					[]string{"LOCALIZE[30573]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/selectfile/%s", t.InfoHash()))},
					[]string{"LOCALIZE[30612]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/downloadfile/%s", t.InfoHash()))},
					downloadAllAction,
					[]string{"LOCALIZE[30308]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/move/%s", t.InfoHash()))},
					[]string{"LOCALIZE[30714]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/recheck/%s", t.InfoHash()))},
				)
			}

			item.ContextMenu = append(item.ContextMenu, []string{"LOCALIZE[30232]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC("/torrents/delete/%s?confirmation=true", t.InfoHash()))})

			item.IsPlayable = true
			items = append(items, &item)
		}

		ctx.JSON(200, xbmc.NewViewFor(ctx, "", items))
	}
}

// ListTorrentsWeb ...
func ListTorrentsWeb(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		if s.Closer.IsSet() {
			return
		}

		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrents := s.GetTorrents()
		items := make([]*TorrentsWeb, 0, len(torrents))
		if len(torrents) == 0 {
			ctx.JSON(200, items)
			return
		}

		seedTimeLimit := config.Get().SeedTimeLimit
		translated := map[int]string{}

		for _, t := range torrents {
			if !t.HasMetadata() || t.Closer.IsSet() || s.Closer.IsSet() {
				continue
			}

			torrentStatus := t.GetStatus()

			torrentName := torrentStatus.Name
			addedTime := t.GetAddedTime().Unix()
			progress := torrentStatus.Progress * 100

			infoHash := t.InfoHash()

			statusCode := t.GetSmartState()
			status := bittorrent.StatusStrings[statusCode]
			if !config.Get().ServerMode {
				if tr, ok := translated[statusCode]; ok {
					status = tr
				} else {
					status = ui.Translate(ui.LanguageOf(xbmcHost), status)
					translated[statusCode] = status
				}
			}

			ratio := float64(0)
			allTimeDownload := float64(torrentStatus.AllTimeDownload)
			allTimeUpload := float64(torrentStatus.AllTimeUpload)
			if allTimeDownload > 0 {
				ratio = allTimeUpload / allTimeDownload
			}

			timeRatio := float64(0)
			finishedTime := float64(torrentStatus.FinishedTime)
			downloadTime := float64(torrentStatus.ActiveTime) - finishedTime
			if downloadTime > 1 {
				timeRatio = finishedTime / downloadTime
			}
			seedingTime := time.Duration(torrentStatus.SeedingTime) * time.Second
			if progress == 100 && seedingTime == 0 {
				seedingTime = time.Duration(finishedTime) * time.Second
			}

			sizeBytes := t.GetSelectedSize()
			size := humanize.Bytes(uint64(sizeBytes))

			downloadRate := float64(torrentStatus.DownloadPayloadRate) / 1024
			uploadRate := float64(torrentStatus.UploadPayloadRate) / 1024

			seeders, seedersTotal, peers, peersTotal := t.GetConnections()

			ti := &TorrentsWeb{
				ID:            infoHash,
				Name:          torrentName,
				AddedTime:     addedTime,
				Size:          size,
				SizeBytes:     sizeBytes,
				Status:        status,
				StatusCode:    statusCode,
				Progress:      progress,
				Ratio:         ratio,
				TimeRatio:     timeRatio,
				SeedingTime:   seedingTime.String(),
				SeedTime:      seedingTime.Seconds(),
				SeedTimeLimit: seedTimeLimit,
				DownloadRate:  downloadRate,
				UploadRate:    uploadRate,
				TotalDownload: allTimeDownload,
				TotalUpload:   allTimeUpload,
				Seeders:       seeders,
				SeedersTotal:  seedersTotal,
				Peers:         peers,
				PeersTotal:    peersTotal,
			}
			items = append(items, ti)
		}

		ctx.JSON(200, items)
	}
}

// ListTorrentFilesWeb lists files of a torrent and whether they are set to be downloaded
func ListTorrentFilesWeb(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		torrent, err := GetTorrentFromParam(s, ctx.Params.ByName("torrentId"))
		if err != nil {
			ctx.String(404, err.Error())
			return
		}

		files := torrent.GetFiles()
		downloading := map[int]bool{}
		for _, f := range torrent.DownloadingFiles() {
			downloading[f.Index] = true
		}

		ret := TorrentFilesWeb{Switchable: !torrent.IsMemoryStorage(), Files: make([]*TorrentFileWeb, 0, len(files))}
		for _, f := range files {
			ret.Files = append(ret.Files, &TorrentFileWeb{Index: f.Index, Path: f.Path, Size: f.Size, Download: downloading[f.Index]})
		}
		slices.SortFunc(ret.Files, func(a, b *TorrentFileWeb) int { return strings.Compare(a.Path, b.Path) })

		ctx.JSON(200, ret)
	}
}

// SwitchFileTorrent starts or stops downloading of one file, chosen by its index in the torrent
func SwitchFileTorrent(s *bittorrent.Service, download bool) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrent, err := GetTorrentFromParam(s, ctx.Params.ByName("torrentId"))
		if err != nil {
			ctx.String(404, err.Error())
			return
		}

		index, err := strconv.Atoi(ctx.Params.ByName("file"))
		file := torrent.GetFileByIndex(index)
		if err != nil || file == nil {
			ctx.String(404, "File not found")
			return
		}
		if torrent.IsMemoryStorage() {
			ctx.String(409, "Files of a torrent in memory storage cannot be switched")
			return
		}

		if download {
			torrent.DownloadFile(file)
		} else {
			torrent.UnDownloadFile(file)
		}
		torrent.SaveDBFiles()

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// PauseSession ...
func PauseSession(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		s.Pause()

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// ResumeSession ...
func ResumeSession(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		s.Resume()

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// AddTorrent adds a torrent and selects what to download. With external=1, when there are several files to
// choose from, no dialog is shown: the response is the torrent's id and the client chooses files itself.
func AddTorrent(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		uri := ctx.Request.FormValue("uri")
		file, header, fileError := ctx.Request.FormFile("file")
		allFiles := ctx.Request.FormValue("all")

		if file != nil && header != nil && fileError == nil {
			t, err := saveTorrentFile(file, header)
			if err == nil && t != "" {
				uri = t
			}
		}

		if uri == "" {
			torrentsLog.Errorf("Torrent file/magnet url is empty")
			ctx.String(404, "Missing torrent URI")
			return
		}
		torrentsLog.Infof("Adding torrent from %s", uri)

		var t *bittorrent.Torrent
		var resume string
		if t = s.GetTorrentByURI(uri); t == nil {
			//try to get hash so we can try to find torrent by hash later
			torrent := bittorrent.NewTorrentFile(uri)
			if err := torrent.Resolve(); err == nil {
				resume = torrent.InfoHash
			}
		}

		if resume != "" {
			t = s.GetTorrentByHash(resume)
		}

		if t == nil {
			var err error
			t, err = s.AddTorrent(xbmcHost, bittorrent.AddOptions{URI: uri, Paused: false, DownloadStorage: config.Get().DownloadStorage, FirstTime: true, AddedTime: time.Now()})
			if err != nil {
				ctx.String(404, err.Error())
				return
			}
		}

		// Create initial BTItem entry
		database.GetStorm().UpdateBTItem(t.InfoHash(), 0, "", []string{}, t.Name(), 0, 0, 0)

		torrentsLog.Infof("Downloading %s", uri)
		if allFiles == "1" {
			// Selecting all files
			torrentsLog.Infof("Selecting all files for download")
			t.DownloadAllFiles()
			t.SaveDBFiles()
		} else if choices, _, err := t.GetCandidateFiles(nil); ctx.Request.FormValue("external") != "" && (err != nil || len(choices) > 1) {
			// Files already downloading stay selected if nothing is chosen
			for _, f := range t.DownloadingFiles() {
				f.Selected = true
			}
			t.SaveDBFiles()

			xbmcHost.Refresh()
			ctx.String(200, t.InfoHash())
			return
		} else {
			file, _, err := t.ChooseFile(nil, ui.For(xbmcHost))
			if err == nil && file != nil {
				t.DownloadFile(file)
				t.SaveDBFiles()
			} else {
				torrentsLog.Errorf("File was not selected")
			}
		}

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// ResumeTorrent ...
func ResumeTorrent(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrentID := ctx.Params.ByName("torrentId")
		torrent, err := GetTorrentFromParam(s, torrentID)
		if err != nil {
			ctx.Error(fmt.Errorf("Unable to resume torrent with index %s", torrentID))
			return
		}

		torrent.Resume()

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// MoveTorrent ...
func MoveTorrent(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrentID := ctx.Params.ByName("torrentId")
		torrent, err := GetTorrentFromParam(s, torrentID)
		if err != nil {
			ctx.Error(fmt.Errorf("Unable to move torrent with index %s", torrentID))
			return
		}

		torrentsLog.Infof("Marking %s to be moved...", torrent.Name())
		torrent.IsMarkedToMove.Store(true)

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// PauseTorrent ...
func PauseTorrent(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrentID := ctx.Params.ByName("torrentId")
		torrent, err := GetTorrentFromParam(s, torrentID)
		if err != nil {
			ctx.Error(fmt.Errorf("Unable to pause torrent with index %s", torrentID))
			return
		}

		torrent.Pause()

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// RecheckTorrent re-checks torrent's data
func RecheckTorrent(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrentID := ctx.Params.ByName("torrentId")
		torrent, err := GetTorrentFromParam(s, torrentID)
		if err != nil {
			ctx.Error(fmt.Errorf("Unable to re-check torrent with index %s", torrentID))
			return
		}

		torrent.ForceRecheck()

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// RemoveTorrent ...
func RemoveTorrent(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		deleteTorrent := ctx.DefaultQuery("torrent", "false")
		deleteFiles := ctx.DefaultQuery("files", "false")
		confirmation := ctx.DefaultQuery("confirmation", "false")

		torrentID := ctx.Params.ByName("torrentId")
		torrent, err := GetTorrentFromParam(s, torrentID)
		if err != nil {
			ctx.Error(fmt.Errorf("Unable to remove torrent with index %s", torrentID))
			return
		}

		s.RemoveTorrent(ui.For(xbmcHost), torrent, bittorrent.RemoveOptions{
			ForceConfirmation: confirmation == "true",
			ForceDrop:         deleteTorrent == "true",
			ForceDelete:       deleteFiles == "true",
		})

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// DownloadAllTorrent ...
func DownloadAllTorrent(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrentID := ctx.Params.ByName("torrentId")
		torrent, err := GetTorrentFromParam(s, torrentID)
		if err != nil {
			ctx.Error(fmt.Errorf("Unable to download all files for torrent with index %s", torrentID))
			return
		}

		torrent.DownloadAllFiles()
		torrent.SaveDBFiles()

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// UnDownloadAllTorrent ...
func UnDownloadAllTorrent(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrentID := ctx.Params.ByName("torrentId")
		torrent, err := GetTorrentFromParam(s, torrentID)
		if err != nil {
			ctx.Error(fmt.Errorf("Unable to undownload all files for torrent with index %s", torrentID))
			return
		}

		torrent.UnDownloadAllFiles()
		torrent.SaveDBFiles()

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// SelectFileTorrent ...
func SelectFileTorrent(s *bittorrent.Service, isPlay bool) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

		torrentID := ctx.Params.ByName("torrentId")
		torrent, err := GetTorrentFromParam(s, torrentID)
		if err != nil {
			ctx.Error(fmt.Errorf("Unable to select files for torrent with index %s", torrentID))
			return
		}

		file, choice, err := torrent.ChooseFile(nil, ui.For(xbmcHost))
		if err == nil && file != nil {
			if isPlay {
				url := torrent.GetPlayURL(strconv.Itoa(choice))
				log.Infof("Triggering play for: %s", url)
				xbmcHost.PlayURL(url)
			} else {
				log.Infof("Triggering download for: %s", file.Path)
				torrent.DownloadFile(file)
				torrent.SaveDBFiles()
				xbmcHost.Refresh()
			}
			return
		}

		xbmcHost.Refresh()
		ctx.String(200, "")
	}
}

// Versions ...
func Versions(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		type Versions struct {
			Version   string `json:"version"`
			UserAgent string `json:"user-agent"`
		}
		versions := Versions{
			Version:   ident.GetVersion(),
			UserAgent: s.UserAgent,
		}
		ctx.JSON(200, versions)
	}
}

// GetTorrentFromParam ...
func GetTorrentFromParam(s *bittorrent.Service, param string) (*bittorrent.Torrent, error) {
	if len(param) == 0 {
		return nil, errors.New("Empty param")
	}

	defer perf.ScopeTimer()()

	t := s.GetTorrentByHash(param)
	if t == nil {
		return nil, errors.New("Torrent not found")
	}
	return t, nil
}

func saveTorrentFile(file multipart.File, header *multipart.FileHeader) (string, error) {
	if file == nil || header == nil {
		return "", fmt.Errorf("Not a valid file entry")
	}

	defer perf.ScopeTimer()()

	var err error
	path := filepath.Join(config.Get().TorrentsPath, filepath.Base(header.Filename))
	log.Debugf("Saving incoming torrent file to: %s", path)

	if _, err = os.Stat(path); err == nil {
		err = os.Remove(path)
		if err != nil {
			return "", fmt.Errorf("Could not remove the file: %s", err)
		}
	}

	out, err := os.Create(path)
	if err != nil {
		return "", fmt.Errorf("Could not create file: %s", err)
	}
	defer out.Close()
	if _, err = io.Copy(out, file); err != nil {
		return "", fmt.Errorf("Could not write file content: %s", err)
	}

	return path, nil
}
