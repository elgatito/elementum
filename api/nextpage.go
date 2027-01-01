package api

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/errgroup"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/util/reqapi"
)

// nextPageParallel is how many items of the next page are loaded at once: a page the user opens meanwhile needs the rate
// limits of the services for itself.
const nextPageParallel = 8

// nextPage loads what the page after the shown one needs, for it to open at once.
var nextPage = pageLoader{delay: 500 * time.Millisecond}

// pageLoader works only while the user waits for nothing: a new request stops it, and it starts after the last answer.
// What it is loading at that moment is not asked for again, the new request waits for it if it needs the same.
type pageLoader struct {
	delay time.Duration // for Kodi to show the page and get its images

	mu     sync.Mutex
	active int             // requests the user waits for
	page   func() []func() // gives what to do for each item of the page to load
	stop   context.CancelFunc

	loading sync.WaitGroup // for the tests
}

// userFirst is a middleware for everything the user opens.
func (l *pageLoader) userFirst(ctx *gin.Context) {
	l.mu.Lock()
	l.active++
	l.page = nil
	if l.stop != nil {
		l.stop()
	}
	l.mu.Unlock()

	defer l.answered()
	ctx.Next()
}

func (l *pageLoader) set(page func() []func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.page = page
}

func (l *pageLoader) answered() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active--
	if l.active > 0 || l.page == nil {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	page, start := l.page, time.After(l.delay)
	l.page, l.stop = nil, stop

	l.loading.Go(func() {
		defer stop()
		select {
		case <-ctx.Done():
			return
		case <-start:
		}
		var g errgroup.Group
		g.SetLimit(nextPageParallel)
		for _, load := range page() {
			// fanart.tv allows the images of five lists in ten seconds, and the user can be faster than that
			for reqapi.FanartAPI.RateLimiter.HalfUsed() && ctx.Err() == nil {
				time.Sleep(100 * time.Millisecond)
			}
			g.Go(func() error {
				if ctx.Err() == nil {
					load()
				}
				return nil
			})
		}
		g.Wait()
	})
}

// loadNextPage has the entries fetch returns loaded, once the page that is being answered now has reached the user.
func loadNextPage[T any](fetch func() []*T) {
	nextPage.set(func() (loads []func()) {
		for _, e := range fetch() {
			if e != nil {
				loads = append(loads, func() { loadDetails(e) })
			}
		}
		return loads
	})
}

// loadDetails gets what the list item of the entry is made of.
func loadDetails(entry any) {
	language := config.Get().Language
	switch e := entry.(type) {
	case *tmdb.Movie:
		tmdb.ListedMovieWithArt(e.ID, language)
	case *tmdb.Show:
		tmdb.ListedShowWithArt(e.ID, language)
	case *trakt.Movie:
		if e.IDs != nil && e.IDs.TMDB != 0 {
			tmdb.ListedMovieWithArt(e.IDs.TMDB, language)
		}
	case *trakt.Show:
		if e.IDs != nil && e.IDs.TMDB != 0 {
			tmdb.ListedShowWithArt(e.IDs.TMDB, language)
		}
	case *trakt.CalendarMovie:
		if e.Movie != nil {
			loadDetails(e.Movie)
		}
	case *trakt.CalendarShow:
		if e.Show != nil && e.Show.IDs != nil && e.Show.IDs.TMDB != 0 && e.Episode != nil {
			tmdb.ListedEpisodeWithShow(e.Show.IDs.TMDB, e.Episode.Season, e.Episode.Number, language)
		}
	}
}

// tmdbList reads a page of a TMDB list, and the length of the list.
type tmdbList[T any] func(language string, page, perPage int, opts ...tmdb.ListOption) ([]*T, int)

func showMovies(ctx *gin.Context, list tmdbList[tmdb.Movie]) { showList(ctx, list, renderMovies) }
func showShows(ctx *gin.Context, list tmdbList[tmdb.Show])   { showList(ctx, list, renderShows) }

// showList shows the page of a list Kodi asks for.
func showList[T any](ctx *gin.Context, list tmdbList[T], render func(ctx *gin.Context, entries []*T, page, total int, nameSort bool)) {
	page, _ := strconv.Atoi(ctx.DefaultQuery("page", "1"))
	page = max(page, 1)
	language, perPage := config.Get().Language, config.Get().ResultsPerPage
	entries, total := list(language, page, perPage)
	render(ctx, entries, page, total, false)
	if page*perPage < total {
		loadNextPage(func() []*T {
			entries, _ := list(language, page+1, perPage, tmdb.OnlyIDs)
			return entries
		})
	}
}

// discoverFilters reads the filter that is a part of the address of a list.
func discoverFilters(ctx *gin.Context) tmdb.DiscoverFilters {
	f := tmdb.DiscoverFilters{Genre: ctx.Param("genre"), Language: ctx.Param("language"), Country: ctx.Param("country")}
	if f.Genre == "0" {
		f.Genre = ""
	}
	return f
}
