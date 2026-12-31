package api

import (
	"fmt"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/xbmc"
)

// What the lists of movies, shows and episodes for Kodi have in common.

// listItems builds the list items at the same time and keeps their order, without the entries toItem returns nil for.
// An entry that breaks toItem is left out: outside of the request's goroutine a panic stops the whole program.
func listItems[T any](entries []*T, toItem func(*T) *xbmc.ListItem) xbmc.ListItems {
	items := make(xbmc.ListItems, len(entries))
	var wg sync.WaitGroup
	for n, e := range entries {
		if e != nil {
			wg.Go(func() {
				defer func() {
					if r := recover(); r != nil {
						log.Errorf("Could not show an entry of the list: %v\n%s", r, debug.Stack())
					}
				}()
				items[n] = toItem(e)
			})
		}
	}
	wg.Wait()
	return slices.DeleteFunc(items, func(i *xbmc.ListItem) bool { return i == nil })
}

// pageOf returns the entries of a page and whether another page follows. total is the length of the whole list, -1 when
// entries has all of it; an entries that is a page already stays as it is. Page 0 has everything.
func pageOf[T any](entries []*T, total, page int) ([]*T, bool) {
	if page <= 0 {
		return entries, false
	}
	perPage := config.Get().ResultsPerPage
	if total == -1 {
		total = len(entries)
	}
	if len(entries) > perPage {
		start := min((page-1)*perPage, len(entries))
		entries = entries[start:min(start+perPage, len(entries))]
	}
	return entries, page*perPage < total
}

func nextPageItem(ctx *gin.Context, page int) *xbmc.ListItem {
	query := ctx.Request.URL.Query()
	query.Set("page", strconv.Itoa(page+1))
	return &xbmc.ListItem{
		Label:      "LOCALIZE[30415];;" + strconv.Itoa(page+1),
		Path:       URLForXBMC("%s", ctx.Request.URL.Path+"?"+query.Encode()),
		Thumbnail:  config.AddonResource("img", "nextpage.png"),
		Properties: &xbmc.ListItemProperties{SpecialSort: "bottom"},
	}
}

func runPlugin(label, pattern string, args ...any) []string {
	return []string{"LOCALIZE[" + label + "]", fmt.Sprintf("RunPlugin(%s)", URLForXBMC(pattern, args...))}
}

func containerUpdate(label, pattern string, args ...any) []string {
	return []string{label, fmt.Sprintf("Container.Update(%s)", URLForXBMC(pattern, args...))}
}

// watchedAction offers to change whether the movie, show or episode at path was watched.
func watchedAction(path string, watched bool) []string {
	if watched {
		return runPlugin("30668", "%s/unwatched", path)
	}
	return runPlugin("30667", "%s/watched", path)
}

// oldKodiMenu adds the entries Kodi has by itself since version 17.
func oldKodiMenu(menu [][]string) [][]string {
	if config.Get().Platform.Kodi < 17 {
		menu = append(menu, []string{"LOCALIZE[30203]", "Action(Info)"}, []string{"LOCALIZE[30268]", "Action(ToggleWatched)"})
	}
	return menu
}

// setDefaultView offers to open all lists of this type like the shown one. contentType is the one of the list.
func setDefaultView(contentType string) []string {
	label := map[string]string{"movies": "30034", "tvshows": "30035", "episodes": "30037"}[contentType]
	return runPlugin(label, "/setviewmode/%s", contentType)
}

// mediaMenu is the context menu of a movie or show, in a list of contentType. watched is its watched action, extra goes
// before the view mode.
func mediaMenu(media string, id int, contentType string, watched []string, extra ...[]string) [][]string {
	tmdbID := strconv.Itoa(id)
	inLibrary := false
	inWatchlist, inCollection := inMoviesWatchlist, inMoviesCollection
	home := containerUpdate("LOCALIZE[30619];;LOCALIZE[30214]", "/movies/")
	if media == movieType {
		inLibrary = uid.IsDuplicateMovie(tmdbID) || library.IsInLibrary(id, library.MovieType)
	} else {
		inLibrary = uid.IsDuplicateShow(tmdbID) || library.IsInLibrary(id, library.ShowType)
		inWatchlist, inCollection = inShowsWatchlist, inShowsCollection
		home = containerUpdate("LOCALIZE[30619];;LOCALIZE[30215]", "/shows/")
	}

	libraryActions := [][]string{runPlugin("30252", "/library/%s/add/%d", media, id)}
	if inLibrary {
		libraryActions = [][]string{
			runPlugin("30283", "/library/%s/add/%d?force=true", media, id),
			runPlugin("30253", "/library/%s/remove/%d", media, id),
		}
	}
	watchlist := runPlugin("30255", "/%s/%d/watchlist/add", media, id)
	if inWatchlist(id) {
		watchlist = runPlugin("30256", "/%s/%d/watchlist/remove", media, id)
	}
	collection := runPlugin("30258", "/%s/%d/collection/add", media, id)
	if inCollection(id) {
		collection = runPlugin("30259", "/%s/%d/collection/remove", media, id)
	}

	menu := append([][]string{home, watched, watchlist, collection}, extra...)
	return oldKodiMenu(append(libraryActions, trackerContextMenu(append(menu, setDefaultView(contentType)))...))
}

// setPlayable makes item play the movie or episode at path, and returns the menu entry for the other way to
// choose a stream: auto tells whether the best one is played at once.
func setPlayable(item *xbmc.ListItem, path, title string, auto bool) []string {
	url := URLForXBMC("%s/", path) + "%s/%s"
	item.Path = contextPlayURL(url, title, false)
	item.IsPlayable = true

	label := playLabel
	if auto {
		label = linksLabel
	}
	return []string{label, fmt.Sprintf("PlayMedia(%s)", contextPlayOppositeURL(url, title, false))}
}

// setMovieItem completes the item of a movie: how it plays, where it was stopped and its context menu.
func setMovieItem(xbmcHost *xbmc.XBMCHost, item *xbmc.ListItem, id, year int) *xbmc.ListItem {
	path := fmt.Sprintf("/movie/%d", id)
	play := setPlayable(item, path, fmt.Sprintf("%s (%d)", item.Info.OriginalTitle, year), config.Get().ChooseStreamAutoMovie)
	setMovieItemProgress(xbmcHost, item.Path, id)
	item.ContextMenu = append([][]string{play}, mediaMenu(movieType, id, "movies", watchedAction(path, item.Info.PlayCount > 0))...)
	return item
}

// setShowItem completes the item of a show: it opens the seasons and has a context menu.
func setShowItem(item *xbmc.ListItem, id int) *xbmc.ListItem {
	path := fmt.Sprintf("/show/%d", id)
	item.Path = URLForXBMC("%s/seasons", path)
	item.ContextMenu = mediaMenu(showType, id, "tvshows", watchedAction(path, item.Info.PlayCount > 0))
	return item
}

// setEpisodeItem completes the item of an episode like setMovieItem. extra goes before the view mode of the context menu.
func setEpisodeItem(xbmcHost *xbmc.XBMCHost, item *xbmc.ListItem, showID, season, episode int, showTitle string, extra ...[]string) {
	path := fmt.Sprintf("/show/%d/season/%d/episode/%d", showID, season, episode)
	play := setPlayable(item, path, fmt.Sprintf("%s S%02dE%02d", showTitle, season, episode), config.Get().ChooseStreamAutoShow)
	setEpisodeItemProgress(xbmcHost, item.Path, showID, season, episode)

	menu := append([][]string{play, watchedAction(path, item.Info.PlayCount > 0)}, extra...)
	item.ContextMenu = oldKodiMenu(append(menu, setDefaultView("episodes")))
}
