package api

import (
	"cmp"
	"context"
	"fmt"
	"strconv"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"
)

// confirmOn asks the request's host; Kodi's timeout answer is true only for the focused dialog.
func confirmOn(h *xbmc.XBMCHost, style ui.ConfirmStyle, msg string) bool {
	yes, _ := ui.For(h).Confirm(context.Background(), ui.Question{Title: "Elementum", Message: msg, Style: style, Default: style == ui.ConfirmFocused})
	return yes
}

// confirmKodi is confirmOn for a question about Kodi's own library (rescan, clean, its duplicates): only that Kodi is asked.
func confirmKodi(h *xbmc.XBMCHost, style ui.ConfirmStyle, msg string) bool {
	yes, _ := ui.Kodi(h).Confirm(context.Background(), ui.Question{Title: "Elementum", Message: msg, Style: style, Default: style == ui.ConfirmFocused})
	return yes
}

const (
	playLabel  = "LOCALIZE[30023]"
	linksLabel = "LOCALIZE[30202]"

	trueType  = "true"
	falseType = "false"

	movieType   = "movie"
	showType    = "show"
	seasonType  = "season"
	episodeType = "episode"
	searchType  = "search"

	multiType = "\nmulti"
)

// libraryHost returns the Kodi that scans our library files: the local one (as background library code does),
// since with a shared (MySQL) library a remote Kodi may not see these paths. Falls back to the requester.
func libraryHost(xbmcHost *xbmc.XBMCHost) *xbmc.XBMCHost {
	if h, _ := xbmc.GetLocalXBMCHost(); h != nil {
		return h
	}
	return xbmcHost
}

// AddMovie ...
func AddMovie(ctx *gin.Context) {
	addToLibrary(ctx, library.MovieType, library.MoviesLibraryPath, func(tmdbID string, force bool) (string, error) {
		movie, err := library.AddMovie(tmdbID, force)
		if movie == nil {
			return "", err
		}
		return movie.GetTitle(), err
	})
}

// AddShow ...
func AddShow(ctx *gin.Context) {
	addToLibrary(ctx, library.ShowType, library.ShowsLibraryPath, func(tmdbID string, force bool) (string, error) {
		show, err := library.AddShow(tmdbID, force)
		if show == nil {
			return "", err
		}
		return show.GetName(), err
	})
}

// addToLibrary adds the movie or show of the address. add returns its title, empty for an unknown one.
func addToLibrary(ctx *gin.Context, mediaType int, path func() string, add func(tmdbID string, force bool) (string, error)) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	tmdbID := ctx.Params.ByName("tmdbId")
	force := ctx.Query("force") == trueType

	title, err := add(tmdbID, force)
	if err == library.ErrVideoRemoved && title != "" && confirmOn(xbmcHost, ui.ConfirmFocused, "LOCALIZE[30279];;"+title) {
		title, err = add(tmdbID, true)
	}
	if err != nil {
		ctx.String(200, err.Error())
		return
	}
	go library.SyncTracker(mediaType, util.StrInterfaceToInt(tmdbID), true)

	label, done := "LOCALIZE[30277]", "added"
	if force {
		label, done = "LOCALIZE[30286]", "merged"
	}
	title = cmp.Or(title, tmdbID)
	log.Noticef("%s (%s) %s to library", title, tmdbID, done)

	if config.Get().LibraryUpdate == 0 || (config.Get().LibraryUpdate == 1 && confirmKodi(xbmcHost, ui.ConfirmFocused, label+";;"+title)) {
		lh := libraryHost(xbmcHost)
		lh.VideoLibraryScanDirectory(util.GetKodiPath(path(), &config.LibrarySubstitutions, lh.GetPlatform()), true)
	} else {
		library.ClearPageCache(xbmcHost)
	}
}

// AddMoviesList ...
func AddMoviesList(ctx *gin.Context) { addList(ctx, tracker.MovieType) }

// AddShowsList ...
func AddShowsList(ctx *gin.Context) { addList(ctx, tracker.ShowType) }

func addList(ctx *gin.Context, t tracker.MediaType) {
	defer perf.ScopeTimer()()

	updating := ctx.DefaultQuery("updating", falseType) != falseType
	library.SyncList(ctx.Params.ByName("listId"), t, updating, updating)
}

// RemoveMovie ...
func RemoveMovie(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	tmdbID, _ := strconv.Atoi(ctx.Params.ByName("tmdbId"))
	tmdbStr := ctx.Params.ByName("tmdbId")
	movie, paths, err := library.RemoveMovie(tmdbID, false)
	if err != nil {
		ctx.String(200, err.Error())
	}
	go library.SyncTracker(library.MovieType, util.StrInterfaceToInt(tmdbStr), false)

	if ctx != nil {
		if movie != nil && confirmKodi(xbmcHost, ui.ConfirmFocused, fmt.Sprintf("LOCALIZE[30278];;%s", movie.GetTitle())) {
			lh := libraryHost(xbmcHost)
			for _, path := range paths {
				lh.VideoLibraryCleanDirectory(path, "movies", false)
			}
			if m, err := uid.GetMovieByTMDB(movie.ID); err == nil && m != nil {
				lh.VideoLibraryRemoveMovie(m.XbmcUIDs.Kodi)
			}
		} else {
			ctx.Abort()
			library.ClearPageCache(xbmcHost)
		}
	}

}

// RemoveShow ...
func RemoveShow(ctx *gin.Context) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	tmdbID := ctx.Params.ByName("tmdbId")
	show, paths, err := library.RemoveShow(tmdbID, false)
	if err != nil {
		ctx.String(200, err.Error())
	}
	go library.SyncTracker(library.ShowType, util.StrInterfaceToInt(tmdbID), false)

	if ctx != nil {
		if show != nil && paths != nil && confirmKodi(xbmcHost, ui.ConfirmFocused, fmt.Sprintf("LOCALIZE[30278];;%s", show.GetName())) {
			lh := libraryHost(xbmcHost)
			for _, path := range paths {
				lh.VideoLibraryCleanDirectory(path, "tvshows", false)
			}
			if s, err := uid.GetShowByTMDB(show.ID); err == nil && s != nil {
				lh.VideoLibraryRemoveTVShow(s.XbmcUIDs.Kodi)
			}
		} else {
			ctx.Abort()
			library.ClearPageCache(xbmcHost)
		}
	}
}

// UpdateLibrary ...
func UpdateLibrary(ctx *gin.Context) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

	if err := library.Refresh(); err != nil {
		ctx.String(200, err.Error())
	}
	if xbmcHost == nil { // no Kodi library to scan
		return
	}
	if config.Get().LibraryUpdate == 0 || (config.Get().LibraryUpdate == 1 && confirmKodi(xbmcHost, ui.ConfirmFocused, "LOCALIZE[30288]")) {
		libraryHost(xbmcHost).VideoLibraryScan()
	}
}

// UpdateTracker runs a full sync with the active tracker
func UpdateTracker(ctx *gin.Context) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

	ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30358]")
	ctx.String(200, "")
	go func() {
		library.ResyncTracker()
		if xbmcHost == nil { // no Kodi library to scan
			return
		}
		if config.Get().LibraryUpdate == 0 || (config.Get().LibraryUpdate == 1 && confirmKodi(xbmcHost, ui.ConfirmFocused, "LOCALIZE[30288]")) {
			libraryHost(xbmcHost).VideoLibraryScan()
		}
	}()
}

// UnduplicateLibrary ...
func UnduplicateLibrary(ctx *gin.Context) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	movies, shows, episodes, err := library.GetDuplicateStats()
	if err != nil {
		ctx.String(200, err.Error())
		return
	}

	answer := confirmKodi(xbmcHost, ui.ConfirmNonTimed, fmt.Sprintf("LOCALIZE[30681];;%d;;%d;;%d", movies, shows, episodes))
	if answer {
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30683]")

		go library.RemoveDuplicates()
	}
	ctx.String(200, "")
}
