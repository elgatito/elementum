package jsonapi

import (
	"cmp"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/reqapi"
)

func (Server) ListLibraryMovies(c *gin.Context, p ListLibraryMoviesParams) {
	libraryPage(c, library.MovieType, p)
}

func (Server) ListLibraryShows(c *gin.Context, p ListLibraryShowsParams) {
	libraryPage(c, library.ShowType, ListLibraryMoviesParams(p))
}

func libraryPage(c *gin.Context, mediaType int, p ListLibraryMoviesParams) {
	pg, lim, lng, f := args(p.Page, p.Limit, p.Lang, p.Sort, p.Order, p.State)
	if f != nil {
		fail(c, f)
		return
	}
	ids := library.ActiveIDs(mediaType)
	src := librarySource{mediaType: mediaType, lang: lng, ids: ids}
	ids = src.sort(src.filter(ids, p), p.Sort, p.Order)
	refs := []ref{}
	for _, id := range window(ids, pg, lim) {
		refs = append(refs, ref{tmdb: id})
	}
	c.JSON(http.StatusOK, listPage(mediaItems(refs, mediaType == library.MovieType, lng), len(ids), pg, lim))
}

func (Server) ListLibraryFilters(c *gin.Context, media MediaParam, p ListLibraryFiltersParams) {
	_, _, lng, f := args(nil, nil, p.Lang, media)
	if f != nil {
		fail(c, f)
		return
	}
	mediaType := library.MovieType
	if media == MediaKindShows {
		mediaType = library.ShowType
	}
	genres, countries, languages := map[string]int{}, map[string]int{}, map[string]int{}
	for _, m := range libraryIndex(mediaType, library.ActiveIDs(mediaType), lng) {
		for _, g := range m.Genres {
			genres[g]++
		}
		for _, code := range m.Countries {
			countries[code]++
		}
		if m.Language != "" {
			languages[m.Language]++
		}
	}
	names := map[string]string{}
	for _, country := range tmdb.GetCountries(lng) {
		names[country.Iso31661] = country.EnglishName // native_name when TMDB has it, see GetCountries
	}
	out := LibraryFilters{Genres: filterOptions(genres, nil), Countries: filterOptions(countries, names)}
	names = map[string]string{}
	for _, l := range tmdb.GetLanguages(lng) {
		names[l.Iso639_1] = l.Name
	}
	out.Languages = filterOptions(languages, names)
	c.JSON(http.StatusOK, out)
}

// filterOptions lists the values with their names, the most frequent first.
func filterOptions(counts map[string]int, names map[string]string) []LibraryFilterOption {
	out := make([]LibraryFilterOption, 0, len(counts))
	for v, n := range counts {
		out = append(out, LibraryFilterOption{Value: v, Name: cmp.Or(names[v], v), Count: n})
	}
	slices.SortFunc(out, func(a, b LibraryFilterOption) int {
		return cmp.Or(b.Count-a.Count, strings.Compare(a.Name, b.Name))
	})
	return out
}

// libraryMeta is what the library is filtered and sorted by. TMDB's full details of a whole library take long to
// read, so these are kept apart from them.
type libraryMeta struct {
	At        time.Time `json:"at"` // when it was read
	Title     string    `json:"title"`
	Date      string    `json:"date"`
	Rating    float32   `json:"rating"`
	Genres    []string  `json:"genres"`
	Countries []string  `json:"countries"`
	Language  string    `json:"language"`
}

const (
	metaExpire = 30 * 24 * time.Hour
	metaKeep   = 3 * metaExpire
	metaRetry  = time.Hour // for what TMDB didn't return
	metaBatch  = 100       // details are big: this many are in memory at once
)

var (
	metaMu sync.Mutex // held while an index is built, so that two requests don't read the same details
	metas  = map[string]map[int]libraryMeta{}
)

// libraryIndex returns the metadata of ids. The first call for a language reads it all from TMDB; what has expired later
// stays in use while it is read again. Don't change the result.
func libraryIndex(mediaType int, ids []int, lang string) map[int]libraryMeta {
	metaMu.Lock()
	defer metaMu.Unlock()

	key := "library.index." + strconv.Itoa(mediaType) + "." + lang
	store := cache.NewDBStore()
	old, ok := metas[key]
	if !ok {
		_ = store.Get(key, &old)
	}
	index := make(map[int]libraryMeta, len(ids))
	var missing, expired []int
	for _, id := range ids {
		m, ok := old[id]
		switch {
		case !ok:
			missing = append(missing, id)
		case time.Since(m.At) >= metaExpire:
			expired = append(expired, id)
		default:
			index[id] = m
			continue
		}
		m.At = time.Now().Add(metaRetry - metaExpire) // the next calls don't read it too
		index[id] = m
	}
	for batch := range slices.Chunk(missing, metaBatch) {
		maps.Copy(index, readMeta(mediaType, batch, lang))
	}
	metas[key] = index
	if len(missing) > 0 {
		_ = store.Set(key, index, metaKeep)
	}
	if len(expired) > 0 {
		go func() {
			defer util.LogPanic("Could not refresh the library index")
			fresh := map[int]libraryMeta{}
			for batch := range slices.Chunk(expired, 10) {
				for reqapi.TMDBAPI.RateLimiter.HalfUsed() { // the rest is for what the user opens
					time.Sleep(100 * time.Millisecond)
				}
				maps.Copy(fresh, readMeta(mediaType, batch, lang))
			}
			metaMu.Lock()
			defer metaMu.Unlock()
			index := maps.Clone(metas[key]) // others read it
			maps.Copy(index, fresh)
			metas[key] = index
			_ = store.Set(key, index, metaKeep)
		}()
	}
	return index
}

// readMeta reads the metadata of ids from TMDB, without the ones it didn't return.
func readMeta(mediaType int, ids []int, lang string) map[int]libraryMeta {
	metas := map[int]libraryMeta{}
	if mediaType == library.MovieType {
		for _, m := range tmdb.GetMovies(ids, lang) {
			if m != nil && m.ID != 0 {
				meta := toLibraryMeta(&m.Entity, m.Title, m.ReleaseDate)
				for _, country := range m.ProductionCountries {
					meta.Countries = append(meta.Countries, country.Iso31661)
				}
				metas[m.ID] = meta
			}
		}
		return metas
	}
	for _, s := range tmdb.GetShows(ids, lang) {
		if s != nil && s.ID != 0 {
			meta := toLibraryMeta(&s.Entity, s.Name, s.FirstAirDate)
			meta.Countries = s.OriginCountry
			metas[s.ID] = meta
		}
	}
	return metas
}

func toLibraryMeta(e *tmdb.Entity, title, date string) libraryMeta {
	m := libraryMeta{At: time.Now(), Title: title, Date: date, Rating: e.VoteAverage, Language: e.OriginalLanguage}
	for _, g := range e.Genres {
		if g != nil {
			m.Genres = append(m.Genres, g.Name)
		}
	}
	return m
}

// librarySource reads what a filter or an order needs, only when it needs it.
type librarySource struct {
	mediaType int
	lang      string
	ids       []int // the whole library
}

func (s librarySource) index() map[int]libraryMeta { return libraryIndex(s.mediaType, s.ids, s.lang) }

// watchedDates returns when the linked tracker saw each item last, by TMDB id.
func (s librarySource) watchedDates() map[int]time.Time {
	dates := map[int]time.Time{}
	p, t := tracker.Active(), tracker.MovieType
	if p == nil {
		return dates
	}
	if s.mediaType == library.ShowType {
		t = tracker.ShowType
	}
	items, err := p.Watched(t, false)
	if err != nil {
		log.Warningf("Could not get watched items of %s: %s", p.Name(), err)
	}
	for _, i := range items {
		if i != nil && i.IDs.TMDB != 0 {
			dates[i.IDs.TMDB] = i.LastWatchedAt
		}
	}
	return dates
}

func (s librarySource) watched(id int) bool {
	if s.mediaType == library.MovieType {
		return bool(playcount.GetWatchedMovieByTMDB(id))
	}
	return bool(playcount.GetWatchedShowByTMDB(id))
}

func (s librarySource) filter(ids []int, p ListLibraryMoviesParams) []int {
	keep := func(ok func(id int) bool) {
		ids = slices.DeleteFunc(slices.Clone(ids), func(id int) bool { return !ok(id) })
	}
	if p.Genre != nil || p.Country != nil || p.Language != nil {
		index := s.index()
		keep(func(id int) bool {
			m := index[id]
			return (p.Genre == nil || slices.Contains(m.Genres, *p.Genre)) &&
				(p.Country == nil || slices.Contains(m.Countries, *p.Country)) &&
				(p.Language == nil || m.Language == *p.Language)
		})
	}
	if p.State == nil {
		return ids
	}
	switch *p.State {
	case LibraryStateWatched:
		keep(s.watched)
	case LibraryStateUnwatched:
		keep(func(id int) bool { return !s.watched(id) })
	case LibraryStateStarted:
		var seen map[int]time.Time
		stopped := map[int]bool{} // all at once: GetMovieByTMDB goes through the library for each movie
		if s.mediaType == library.ShowType {
			seen = s.watchedDates()
		} else {
			mu := uid.Get().GetMutex(uid.MoviesMutex)
			mu.RLock()
			for _, m := range uid.Get().Movies {
				if m != nil && fraction(m.Resume) != nil {
					stopped[m.UIDs.TMDB] = true
				}
			}
			mu.RUnlock()
		}
		keep(func(id int) bool {
			if s.watched(id) {
				return false
			}
			if s.mediaType == library.ShowType {
				_, ok := seen[id]
				return ok
			}
			return stopped[id] || storedResume(bittorrent.TMDBResumeKey(false, id, 0, 0)) != nil
		})
	}
	return ids
}

// sort orders a copy of ids; items without the value come last either way, and ties keep the storage order.
func (s librarySource) sort(ids []int, by *LibrarySort, order *LibraryOrder) []int {
	if by == nil {
		return ids
	}
	var compare func(a, b int) int
	var has func(id int) bool
	byDate := func(dates map[int]time.Time) {
		compare = func(a, b int) int { return dates[a].Compare(dates[b]) }
		has = func(id int) bool { return !dates[id].IsZero() }
	}
	switch *by {
	case LibrarySortAdded:
		byDate(library.AddedDates(s.mediaType))
	case LibrarySortWatched:
		byDate(s.watchedDates())
	default:
		index := s.index()
		key := func(id int) string { return index[id].Date }
		if *by == LibrarySortTitle {
			titles := make(map[int]string, len(ids))
			for _, id := range ids {
				titles[id] = strings.ToLower(index[id].Title)
			}
			key = func(id int) string { return titles[id] }
		}
		compare = func(a, b int) int { return strings.Compare(key(a), key(b)) }
		has = func(id int) bool { return key(id) != "" }
		if *by == LibrarySortRating {
			compare = func(a, b int) int { return cmp.Compare(index[a].Rating, index[b].Rating) }
			has = func(id int) bool { return index[id].Rating > 0 }
		}
	}
	sign := 1
	if (order == nil && *by != LibrarySortTitle) || (order != nil && *order == LibraryOrderDesc) {
		sign = -1
	}
	ids = slices.Clone(ids)
	slices.SortStableFunc(ids, func(a, b int) int {
		if ha, hb := has(a), has(b); ha != hb {
			if ha {
				return -1
			}
			return 1
		}
		return sign * compare(a, b)
	})
	return ids
}
