package api

import (
	"context"
	"fmt"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library"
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
func AddMovie(ctx *gin.Context) { addToLibrary(ctx, library.MovieType) }

// AddShow ...
func AddShow(ctx *gin.Context) { addToLibrary(ctx, library.ShowType) }

// addToLibrary adds the movie or show of the address.
func addToLibrary(ctx *gin.Context, mediaType int) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	tmdbID := util.StrInterfaceToInt(ctx.Params.ByName("tmdbId"))
	force := ctx.Query("force") == trueType

	title, err := library.Add(mediaType, tmdbID, force)
	if err == library.ErrVideoRemoved && confirmOn(xbmcHost, ui.ConfirmFocused, "LOCALIZE[30279];;"+title) {
		title, err = library.Add(mediaType, tmdbID, true)
	}
	if err == library.ErrDuplicate {
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30287];;"+title)
	}
	if err != nil {
		log.Warningf("Could not add %s (TMDB %d) to the library: %s", title, tmdbID, err)
		ctx.String(200, err.Error())
		return
	}
	go library.SyncTracker(mediaType, tmdbID, true)

	label, done := "LOCALIZE[30277]", "added"
	if force {
		label, done = "LOCALIZE[30286]", "merged"
	}
	log.Noticef("%s (%d) %s to library", title, tmdbID, done)

	if config.Get().LibraryUpdate == 0 || (config.Get().LibraryUpdate == 1 && confirmKodi(xbmcHost, ui.ConfirmFocused, label+";;"+title)) {
		lh := libraryHost(xbmcHost)
		lh.VideoLibraryScanDirectory(util.GetKodiPath(library.Path(mediaType), &config.LibrarySubstitutions, lh.GetPlatform()), true)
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
func RemoveMovie(ctx *gin.Context) { removeFromLibrary(ctx, library.MovieType) }

// RemoveShow ...
func RemoveShow(ctx *gin.Context) { removeFromLibrary(ctx, library.ShowType) }

// removeFromLibrary removes the movie or show of the address, and asks whether to remove it from Kodi's own library too.
func removeFromLibrary(ctx *gin.Context, mediaType int) {
	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)
	if xbmcHost == nil {
		return
	}

	tmdbID := util.StrInterfaceToInt(ctx.Params.ByName("tmdbId"))
	title, paths, err := library.Remove(mediaType, tmdbID, false)
	if err != nil {
		ctx.String(200, err.Error())
	}
	go library.SyncTracker(mediaType, tmdbID, false)

	// Without files Kodi can still have it. Files that could not be removed would bring it back.
	if (err == nil || err == library.ErrNoFiles) && confirmKodi(xbmcHost, ui.ConfirmFocused, "LOCALIZE[30278];;"+title) {
		library.RemoveFromKodi(libraryHost(xbmcHost), mediaType, tmdbID, paths)
	} else {
		library.ClearPageCache(xbmcHost)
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
