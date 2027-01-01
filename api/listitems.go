package api

import (
	"fmt"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/xbmc"
)

// What the lists of movies, shows and episodes for Kodi have in common.

// listItems builds the list items at the same time and keeps their order, without the entries toItem returns nil for.
// An entry that breaks toItem is left out.
func listItems[T any](entries []*T, toItem func(*T) *xbmc.ListItem) xbmc.ListItems {
	items := make(xbmc.ListItems, len(entries))
	var wg sync.WaitGroup
	for n, e := range entries {
		if e != nil {
			wg.Go(func() {
				defer logPanic("Could not show an entry of the list")
				items[n] = toItem(e)
			})
		}
	}
	wg.Wait()
	return slices.DeleteFunc(items, func(i *xbmc.ListItem) bool { return i == nil })
}

// logPanic is for defer in a goroutine: outside of the request's own one a panic stops the whole program.
func logPanic(what string) {
	if r := recover(); r != nil {
		log.Errorf("%s: %v\n%s", what, r, debug.Stack())
	}
}

// pageIDs returns the ids of a page.
func pageIDs(ids []int, page, perPage int) []int {
	start := (page - 1) * perPage
	if start < 0 || start >= len(ids) { // below 0 also for a page that is too big for an int
		return nil
	}
	return ids[start:min(start+perPage, len(ids))]
}

// FilterList lists the genres, languages or countries of movies or shows. Each opens what is popular, its menu has what
// is new.
func FilterList(mediaType, field string) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		ids, names := advancedSearchOptions(mediaType, field)
		items := make(xbmc.ListItems, 0, len(ids))
		view := "menus_movies_genres"
		if mediaType == "shows" {
			view = "menus_tvshows_genres"
		}
		for i, id := range ids {
			item := &xbmc.ListItem{Label: names[i], Path: URLForXBMC("/%s/popular/%s/%s", mediaType, field, id)}
			if field == "genre" {
				genre, _ := strconv.Atoi(id)
				item.Thumbnail = config.AddonResource("img", fmt.Sprintf("genre_%s.png", genreSlugs[genre]))
			}
			if mediaType == "shows" {
				item.ContextMenu = [][]string{
					containerUpdate("LOCALIZE[30237]", "/shows/recent/shows/%s/%s", field, id),
					containerUpdate("LOCALIZE[30238]", "/shows/recent/episodes/%s/%s", field, id),
					runPlugin("30145", "/setviewmode/%s", view),
				}
			} else {
				item.ContextMenu = [][]string{
					containerUpdate("LOCALIZE[30236]", "/movies/recent/%s/%s", field, id),
					runPlugin("30144", "/setviewmode/%s", view),
				}
			}
			items = append(items, item)
		}
		ctx.JSON(200, xbmc.NewViewFor(ctx, view, items))
	}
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

// playURLs returns the address that plays what is at path the way the user wants, and the menu entry for the other way.
// auto tells whether the first found torrent is played without choosing.
func playURLs(path, title string, auto bool) (string, []string) {
	action, other, label := "links", "play", playLabel
	if auto {
		action, other, label = other, action, linksLabel
	}
	to := func(action string) string { return URLForXBMC("%s/", path) + action + "/" + url.PathEscape(title) }
	return to(action), []string{label, fmt.Sprintf("PlayMedia(%s)", to(other))}
}

// setMovieItem completes the item of a movie: how it plays, where it was stopped and its context menu.
func setMovieItem(xbmcHost *xbmc.XBMCHost, item *xbmc.ListItem, id, year int) *xbmc.ListItem {
	path := fmt.Sprintf("/movie/%d", id)
	address, play := playURLs(path, fmt.Sprintf("%s (%d)", item.Info.OriginalTitle, year), autoPlay(movieType))
	item.Path, item.IsPlayable = address, true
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
	address, play := playURLs(path, fmt.Sprintf("%s S%02dE%02d", showTitle, season, episode), autoPlay(showType))
	item.Path, item.IsPlayable = address, true
	setEpisodeItemProgress(xbmcHost, item.Path, showID, season, episode)

	menu := append([][]string{play, watchedAction(path, item.Info.PlayCount > 0)}, extra...)
	item.ContextMenu = oldKodiMenu(append(menu, setDefaultView("episodes")))
}
