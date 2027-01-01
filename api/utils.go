package api

import (
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"
)

func filterListItems(l xbmc.ListItems) xbmc.ListItems {
	// Trakt-only entries (progress, calendars, recommendations, history) need Trakt as the active tracker
	t := tracker.IsActive("trakt")

	ret := make(xbmc.ListItems, 0)
	for _, i := range l {
		if i.TraktAuth && !t {
			continue
		}

		ret = append(ret, i)
	}

	return ret
}

// URLForXBMC is config.URLForXBMC under a short name for the many lists here
func URLForXBMC(pattern string, args ...any) string { return config.URLForXBMC(pattern, args...) }

// URLQuery is util.URLQuery under a short name for the many lists here
func URLQuery(route string, query ...string) string { return util.URLQuery(route, query...) }

// playRedirect redirects to rURL (built with URLQuery), keeping the caller's resolution_token so the plugin can report failed resolution
func playRedirect(ctx *gin.Context, rURL string) {
	if token := ctx.Query("resolution_token"); token != "" {
		rURL += "&" + url.Values{"resolution_token": {token}}.Encode()
	}
	ctx.Redirect(302, rURL)
}

// autoPlay reports whether the user wants the first found torrent to play without choosing.
func autoPlay(media string) bool {
	switch media {
	case movieType:
		return config.Get().ChooseStreamAutoMovie
	case showType:
		return config.Get().ChooseStreamAutoShow
	}
	return config.Get().ChooseStreamAutoSearch
}

// detectPlayAction returns what a route does: play, links or download. The settings decide, unless the action is forced.
func detectPlayAction(action, media string) string {
	if forced, ok := strings.CutPrefix(action, "force"); ok {
		return forced
	}
	if action == "download" || (action != "" && !config.Get().ForceLinkType) {
		return action
	}
	if autoPlay(media) {
		return "play"
	}
	return "links"
}
