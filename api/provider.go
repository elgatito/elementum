package api

import (
	"fmt"
	"strconv"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/xbmc"

	"github.com/gin-gonic/gin"
	"github.com/goccy/go-json"
)

type providerDebugResponse struct {
	Payload any `json:"payload"`
	Results any `json:"results"`
}

// ProviderGetMovie ...
func ProviderGetMovie(ctx *gin.Context) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	tmdbID := ctx.Params.ByName("tmdbId")
	provider := ctx.Params.ByName("provider")
	log.Infof("Searching links for: %s", tmdbID)
	movie := tmdb.GetMovieByID(tmdbID, config.Get().Language)
	if movie == nil {
		ctx.Error(fmt.Errorf("Unable to get movie %s", tmdbID))
		return
	}
	log.Infof("Resolved %s to %s", tmdbID, movie.GetTitle())

	searcher := providers.NewAddonSearcher(xbmcHost, providers.CallbackHost(ctx, xbmcHost), provider)
	torrents := searcher.SearchMovieLinks(movie)
	answerProvider(ctx, xbmcHost, provider, searcher.GetMovieSearchObject(movie), torrents)
}

// ProviderGetEpisode ...
func ProviderGetEpisode(ctx *gin.Context) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	provider := ctx.Params.ByName("provider")
	showID, _ := strconv.Atoi(ctx.Params.ByName("showId"))
	seasonNumber, _ := strconv.Atoi(ctx.Params.ByName("season"))
	episodeNumber, _ := strconv.Atoi(ctx.Params.ByName("episode"))

	log.Infof("Searching links for TMDB Id: %d", showID)

	show := tmdb.GetShow(showID, config.Get().Language)
	if show == nil {
		ctx.Error(fmt.Errorf("Unable to get show %d", showID))
		return
	}

	season := tmdb.GetSeason(showID, seasonNumber, config.Get().Language, true)
	if season == nil {
		ctx.Error(fmt.Errorf("Unable to get season %d", seasonNumber))
		return
	} else if !season.HasEpisode(episodeNumber) {
		ctx.Error(fmt.Errorf("Unable to get episode %d", episodeNumber))
		return
	}

	episode := season.GetEpisode(episodeNumber)

	log.Infof("Resolved %d to %s", showID, show.GetName())

	searcher := providers.NewAddonSearcher(xbmcHost, providers.CallbackHost(ctx, xbmcHost), provider)
	torrents := searcher.SearchEpisodeLinks(show, season, episode)
	answerProvider(ctx, xbmcHost, provider, searcher.GetEpisodeSearchObject(show, season, episode), torrents)
}

// answerProvider shows what the provider was asked and what it found.
func answerProvider(ctx *gin.Context, xbmcHost *xbmc.XBMCHost, provider string, payload any, torrents []*bittorrent.TorrentFile) {
	if ctx.Query("resolve") == "true" {
		for _, torrent := range torrents {
			torrent.Resolve()
		}
	}
	data, err := json.MarshalIndent(providerDebugResponse{Payload: payload, Results: torrents}, "", "    ")
	if err != nil {
		xbmcHost.AddonFailure(provider)
		ctx.Error(err)
		return
	}
	ctx.Data(200, "application/json", data)
}
