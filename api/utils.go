package api

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"
)

// type contextMenu []*contextMenuItem
//
// type contextMenuItem []string
//
// // contextMenuRequest ...
// type contextMenuRequest struct {
// }
//
// func makeContextMenu(r contextMenuRequest) *contextMenu {
// 	m := &contextMenu{}
//
// }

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

func contextPlayURL(f string, title string, forced bool) string {
	action := "links"
	if strings.Contains(f, "movie") && config.Get().ChooseStreamAutoMovie {
		action = "play"
	} else if strings.Contains(f, "show") && config.Get().ChooseStreamAutoShow {
		action = "play"
	} else if strings.Contains(f, "search") && config.Get().ChooseStreamAutoSearch {
		action = "play"
	}

	if forced {
		action = "force" + action
	}

	return fmt.Sprintf(f, action, url.PathEscape(title))
}

func contextPlayOppositeURL(f string, title string, forced bool) string {
	action := "links"
	if strings.Contains(f, "movie") && !config.Get().ChooseStreamAutoMovie {
		action = "play"
	} else if strings.Contains(f, "show") && !config.Get().ChooseStreamAutoShow {
		action = "play"
	} else if strings.Contains(f, "search") && !config.Get().ChooseStreamAutoSearch {
		action = "play"
	}
	if forced {
		action = "force" + action
	}

	return fmt.Sprintf(f, action, url.PathEscape(title))
}

func detectPlayAction(action, media string) string {
	if !strings.Contains(action, "force") && !strings.Contains(action, "download") && (action == "" || config.Get().ForceLinkType) {
		if media == movieType && config.Get().ChooseStreamAutoMovie {
			return "play"
		} else if media == showType && config.Get().ChooseStreamAutoShow {
			return "play"
		} else if media == searchType && config.Get().ChooseStreamAutoSearch {
			return "play"
		} else {
			return "links"
		}
	}

	return action
}
