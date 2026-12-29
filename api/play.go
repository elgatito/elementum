package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"
	"github.com/sanity-io/litter"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"
)

// Download ...
func Download(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		values := ctx.Request.URL.Query()
		values.Set("background", "true")
		ctx.Redirect(302, URLForXBMC("/play")+"?"+values.Encode())
	}
}

// Play ...
func Play(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		// Index is the file index to automatically select.
		// Starts with 0, -1 or empty means - not defined.
		// OIndex is the original file index to automatically select.
		// 		Order is just like in the torrent file, without changes.
		// NIndex is the file next to download
		// NOIndex is the original torrent file next to download
		index := ctx.Query("index")
		oindex := ctx.Query("oindex")
		nindex := ctx.Query("nindex")
		noindex := ctx.Query("noindex")

		uri := ctx.Query("uri")
		resume := ctx.Query("resume")
		doresume := ctx.DefaultQuery("doresume", "")
		query := ctx.Query("query")
		contentType := ctx.Query("type")
		tmdb := ctx.Query("tmdb")
		show := ctx.Query("show")
		season := ctx.Query("season")
		episode := ctx.Query("episode")
		background := ctx.DefaultQuery("background", "false")
		fileMatch := ctx.Query("file_match")
		skipFileDialog := ctx.DefaultQuery("skip_file_dialog", "false")
		minSize := ctx.DefaultQuery("min_size", "-1")
		sizeAtStart := ctx.DefaultQuery("size_at_start", "false")
		position := ctx.Query("position")
		upnextOff := ctx.DefaultQuery("upnext_off", "false")

		if uri == "" && resume == "" {
			return
		}

		resumePlayback := bittorrent.ResumeEmpty
		if doresume == "true" {
			resumePlayback = bittorrent.ResumeYes
		} else if doresume == "false" {
			resumePlayback = bittorrent.ResumeNo
		} else if doresume == "never" {
			resumePlayback = bittorrent.ResumeNever
		}

		fileIndex := strToInt(index, -1)
		originalIndex := strToInt(oindex, -1)

		nextFileIndex := strToInt(nindex, -1)
		nextOriginalIndex := strToInt(noindex, -1)

		tmdbID := strToInt(tmdb, 0)
		showID := strToInt(show, 0)
		seasonNumber := strToInt(season, 0)
		episodeNumber := strToInt(episode, 0)

		params := bittorrent.PlayerParams{
			URI:               uri,
			OriginalIndex:     originalIndex,
			FileIndex:         fileIndex,
			FileMatch:         fileMatch,
			SkipFileDialog:    skipFileDialog == "true",
			MinSize:           strToInt64(minSize, -1),
			SizeAtStart:       sizeAtStart == "true",
			NextOriginalIndex: nextOriginalIndex,
			NextFileIndex:     nextFileIndex,
			ResumeHash:        resume,
			ResumePlayback:    resumePlayback,
			KodiPosition:      strToInt(position, -1),
			ContentType:       contentType,
			TMDBId:            tmdbID,
			ShowID:            showID,
			Season:            seasonNumber,
			Episode:           episodeNumber,
			Query:             query,
			Background:        background == "true",
			UpNextOff:         upnextOff == "true",
		}

		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost == nil {
			return
		}

		// Requested outside of Kodi (e.g. web UI), so ask Kodi to open the same URL and play it
		if ctx.Query("external") != "" {
			values := ctx.Request.URL.Query()
			values.Del("external")
			xbmcHost.PlayURL(URLForXBMC("/play") + "?" + values.Encode())
			return
		}

		player := bittorrent.NewPlayer(s, params, xbmcHost)
		log.Infof("Playing item: %s", litter.Sdump(params))

		if uri != "" {
			if t := s.GetTorrentByURI(uri); t != nil {
				player.Params().ResumeHash = t.InfoHash()
				player.SetTorrent(t)
			} else {
				// try to get hash so we can try to find torrent by hash later
				torrent := bittorrent.NewTorrentFile(uri)
				if err := torrent.Resolve(); err == nil {
					resume = torrent.InfoHash
					player.Params().ResumeHash = resume
				}
			}
		}

		if resume != "" && player.GetTorrent() == nil {
			if t := s.GetTorrentByHash(resume); t != nil {
				player.SetTorrent(t)
			} else {
				// wrong "resume" was provided by user or "resume" from url not in the queue
				player.Params().ResumeHash = ""
			}
		}

		// Kodi stops the add-on's script when the user backs out of opening an item, which closes the request
		stopWatching := func() bool { return true }
		if !player.Params().Background {
			stopWatching = context.AfterFunc(ctx.Request.Context(), player.Cancel)
		}
		err := player.Buffer()
		stopWatching()

		if errors.Is(err, bittorrent.ErrCancelled) {
			go player.Close() // may ask the user about the files, Kodi should not wait for that
			// Kodi skips an item that did not open and plays the next one of its playlist, so cancelling
			// an episode would start buffering the next episode. A playlist that is playing is left alone.
			if ctx.Request.Context().Err() == nil && !xbmcHost.PlayerIsPlaying() {
				xbmcHost.PlaylistClear()
			}
			return
		}
		if err != nil || !player.HasChosenFile() || player.Params().Background {
			player.Close()
			return
		}

		rURL, _ := url.Parse(fmt.Sprintf("%s/files/%s", ip.GetContextHTTPHost(ctx), player.PlayURL()))
		ctx.Redirect(302, rURL.String())
	}
}

// PlayTorrent ...
func PlayTorrent(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	retval := xbmcHost.DialogInsert()
	if retval["path"] == "" {
		log.Errorf("No path from insert dialog: %#v", retval)
		return
	}
	xbmcHost.PlayURLWithTimeout(URLQuery(URLForXBMC("/play"), "uri", retval["path"]))

	ctx.String(200, "")
}

// PlayURI ...
func PlayURI(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
		if xbmcHost == nil {
			return
		}

		uri := ctx.Request.FormValue("uri")
		file, header, fileError := ctx.Request.FormFile("file")

		if file != nil && header != nil && fileError == nil {
			t, err := saveTorrentFile(file, header)
			if err == nil && t != "" {
				uri = t
			}
		}

		index := ctx.Query("index")
		resume := ctx.Query("resume")

		if uri == "" && resume == "" {
			return
		}

		if uri != "" {
			xbmcHost.PlayURL(URLQuery(URLForXBMC("/play"), "uri", uri, "index", index))
		} else {
			var (
				tmdb        string
				show        string
				season      string
				episode     string
				query       string
				contentType string
			)
			t := s.GetTorrentByHash(resume)

			if t != nil {
				infoHash := t.InfoHash()
				dbItem := database.GetStorm().GetBTItem(infoHash)
				if dbItem != nil && dbItem.Type != "" {
					contentType = dbItem.Type
					if contentType == movieType {
						tmdb = strconv.Itoa(dbItem.ID)
					} else {
						show = strconv.Itoa(dbItem.ShowID)
						season = strconv.Itoa(dbItem.Season)
						episode = strconv.Itoa(dbItem.Episode)
					}
					query = dbItem.Query
				}
			}
			xbmcHost.PlayURL(URLQuery(URLForXBMC("/play"),
				"resume", resume,
				"index", index,
				"tmdb", tmdb,
				"show", show,
				"season", season,
				"episode", episode,
				"query", query,
				"type", contentType))
		}
		ctx.String(200, "")
	}
}

// strToInt parses string to int, and returning default value is no int found
func strToInt(str string, def int) int {
	if str != "" {
		if i, err := strconv.Atoi(str); err == nil && i >= 0 {
			return i
		}
	}

	return def
}

// strToInt64 parses string to int64, and returning default value if no int found
func strToInt64(str string, def int64) int64 {
	if str != "" {
		if i, err := strconv.ParseInt(str, 10, 64); err == nil && i >= 0 {
			return i
		}
	}
	return def
}
