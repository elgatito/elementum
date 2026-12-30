package tmdb

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jmcvetta/napping"
)

// Search with filters: title=dead&year=2000-2010&genre=28&genre=12&country=US&language=en&cast=287&sort=rating
var yearRangeRe = regexp.MustCompile(`^(\d{4})?\s*(-)?\s*(\d{4})?$`)

// ParseYearRange accepts "2010", "2000-2010", "2010-" and "-2010", a zero bound means open-ended
func ParseYearRange(s string) (from, to int, ok bool) {
	m := yearRangeRe.FindStringSubmatch(strings.TrimSpace(s))
	// reject "", "-" and two years without a dash
	if m == nil || (m[1] == "" && m[3] == "") || (m[2] == "" && m[1] != "" && m[3] != "") {
		return 0, 0, false
	}
	from, _ = strconv.Atoi(m[1])
	to, _ = strconv.Atoi(m[3])
	if m[2] == "" {
		to = from
	}
	if from > 0 && to > 0 && to < from {
		from, to = to, from
	}
	return from, to, true
}

// entryID returns the id of an "id:name" or "id" cast value
func entryID(entry string) string {
	id, _, _ := strings.Cut(entry, ":")
	return id
}

func entryIDs(entries []string) string {
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, entryID(e))
	}
	return strings.Join(ids, ",")
}

func findParams(mediaType string, filters url.Values) napping.Params {
	dateField, titleField := "primary_release_date", "title"
	if mediaType == "shows" {
		dateField, titleField = "first_air_date", "name"
	}

	p := napping.Params{"sort_by": "popularity.desc"}
	if from, to, ok := ParseYearRange(filters.Get("year")); ok {
		if from > 0 {
			p[dateField+".gte"] = fmt.Sprintf("%d-01-01", from)
		}
		if to > 0 {
			p[dateField+".lte"] = fmt.Sprintf("%d-12-31", to)
		}
	}
	switch filters.Get("sort") {
	case "rating":
		p["sort_by"] = "vote_average.desc"
		// otherwise titles with a couple of 10/10 votes come first
		p["vote_count.gte"] = "100"
	case "votes":
		p["sort_by"] = "vote_count.desc"
	case "newest":
		p["sort_by"] = dateField + ".desc"
		// skip announced titles without a release yet
		if _, ok := p[dateField+".lte"]; !ok {
			p[dateField+".lte"] = time.Now().UTC().Format(time.DateOnly)
		}
	case "oldest":
		p["sort_by"] = dateField + ".asc"
	case "title":
		p["sort_by"] = titleField + ".asc"
	}
	// Comma means AND, pipe means OR in TMDB discover.
	if v := filters["genre"]; len(v) > 0 {
		p["with_genres"] = strings.Join(v, ",")
	}
	if v := filters["country"]; len(v) > 0 {
		p["with_origin_country"] = strings.Join(v, "|")
	}
	if v := filters["language"]; len(v) > 0 {
		p["with_original_language"] = strings.Join(v, "|")
	}
	if v := filters["cast"]; len(v) > 0 && mediaType == "movies" {
		p["with_cast"] = entryIDs(v)
	}
	return p
}

// titleSearchMaxPages caps how many TMDB search pages are filtered locally.
// shortcut: matches past the first 100 search results are never shown, raise if broad titles miss results.
const titleSearchMaxPages = 5

// titleSearchItem holds what discover params are checked against for one search result
type titleSearchItem struct {
	entity     *Entity
	date       string
	title      string
	countries  []string
	popularity float64
	index      int
}

// movieSearchItem uses production countries, as Movie has no origin_country
func movieSearchItem(m *Movie) titleSearchItem {
	countries := make([]string, 0, len(m.ProductionCountries))
	for _, c := range m.ProductionCountries {
		countries = append(countries, c.Iso31661)
	}
	return titleSearchItem{entity: &m.Entity, date: m.ReleaseDate, title: m.Title, countries: countries, popularity: m.Popularity}
}

func showSearchItem(s *Show) titleSearchItem {
	return titleSearchItem{entity: &s.Entity, date: s.FirstAirDate, title: s.Name, countries: s.OriginCountry, popularity: s.Popularity}
}

func containsAll(have, want []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

// matches checks discover params from findParams against a search result
func (it titleSearchItem) matches(p napping.Params) bool {
	e := it.entity
	for k, v := range p {
		ok := true
		switch {
		case strings.HasSuffix(k, "_date.gte"):
			ok = it.date != "" && it.date >= v
		case strings.HasSuffix(k, "_date.lte"):
			ok = it.date != "" && it.date <= v
		case k == "vote_count.gte":
			n, _ := strconv.Atoi(v)
			ok = e.VoteCount >= n
		case k == "with_genres":
			genres := make([]string, 0, len(e.Genres))
			for _, g := range e.Genres {
				genres = append(genres, strconv.Itoa(g.ID))
			}
			ok = containsAll(genres, strings.Split(v, ","))
		case k == "with_cast":
			cast := []string{}
			if e.Credits != nil {
				for _, c := range e.Credits.Cast {
					cast = append(cast, strconv.Itoa(c.ID))
				}
			}
			ok = containsAll(cast, strings.Split(v, ","))
		case k == "with_origin_country":
			ok = slices.ContainsFunc(strings.Split(v, "|"), func(c string) bool { return slices.Contains(it.countries, c) })
		case k == "with_original_language":
			ok = slices.Contains(strings.Split(v, "|"), e.OriginalLanguage)
		}
		if !ok {
			return false
		}
	}
	return true
}

func sortTitleSearch(items []titleSearchItem, sortBy string) {
	field, dir, _ := strings.Cut(sortBy, ".")
	slices.SortStableFunc(items, func(a, b titleSearchItem) int {
		var c int
		switch field {
		case "popularity":
			c = cmp.Compare(a.popularity, b.popularity)
		case "vote_average":
			c = cmp.Compare(a.entity.VoteAverage, b.entity.VoteAverage)
		case "vote_count":
			c = cmp.Compare(a.entity.VoteCount, b.entity.VoteCount)
		case "title", "name":
			c = cmp.Compare(strings.ToLower(a.title), strings.ToLower(b.title))
		default: // release or first air date
			c = cmp.Compare(a.date, b.date)
		}
		if dir == "desc" {
			return -c
		}
		return c
	})
}

// titleSearch runs TMDB text search and applies discover params locally, as search endpoints only take a query
func titleSearch[T any](search func(page int) ([]*T, int), describe func(*T) titleSearchItem, p napping.Params, page, perPage int) ([]*T, int) {
	var all []*T
	for pg := 1; pg <= titleSearchMaxPages; pg++ {
		results, total := search(pg)
		all = append(all, results...)
		if pg*TMDBResultsPerPage >= total { // total is -1 after an error
			break
		}
	}

	items := make([]titleSearchItem, 0, len(all))
	for i, r := range all {
		if r == nil {
			continue
		}
		it := describe(r)
		it.index = i
		if it.matches(p) {
			items = append(items, it)
		}
	}
	sortTitleSearch(items, p["sort_by"])

	start := min(max(page-1, 0)*perPage, len(items))
	end := min(start+perPage, len(items))
	ret := make([]*T, 0, end-start)
	for _, it := range items[start:end] {
		ret = append(ret, all[it.index])
	}
	return ret, len(items)
}

// FindMovies runs TMDB discover, or its text search when title is set, with the filters.
func FindMovies(filters url.Values, language string, page, perPage int, opts ...ListOption) (Movies, int) {
	params := findParams("movies", filters)
	if title := filters.Get("title"); title != "" {
		if slices.Contains(opts, OnlyIDs) {
			return nil, 0 // the search has loaded all its pages already
		}
		return titleSearch(func(pg int) ([]*Movie, int) { return SearchMovies(title, language, pg, TMDBResultsPerPage) }, movieSearchItem, params, page, perPage)
	}
	return DiscoverMovies(params, language, page, perPage, opts...)
}

// FindShows is FindMovies for shows.
func FindShows(filters url.Values, language string, page, perPage int, opts ...ListOption) (Shows, int) {
	params := findParams("shows", filters)
	if title := filters.Get("title"); title != "" {
		if slices.Contains(opts, OnlyIDs) {
			return nil, 0
		}
		return titleSearch(func(pg int) ([]*Show, int) { return SearchShows(title, language, pg, TMDBResultsPerPage) }, showSearchItem, params, page, perPage)
	}
	return DiscoverShows(params, language, page, perPage, opts...)
}

// randomPoolSize is how many most popular titles random lists pick from, so picks stay well known
const randomPoolSize = 1000

// randomPage picks a random results page within randomPoolSize
func randomPage(perPage int) int {
	return rand.IntN(max(1, randomPoolSize/perPage)) + 1
}

// RandomMovies returns one page of well-known movies, others on each call.
func RandomMovies(language string, perPage int, opts ...ListOption) (Movies, int) {
	movies, total := PopularMovies(DiscoverFilters{}, language, randomPage(perPage), perPage, opts...)
	rand.Shuffle(len(movies), func(i, j int) { movies[i], movies[j] = movies[j], movies[i] })
	return movies, min(total, len(movies)) // total is negative when TMDB failed
}

// RandomShows is RandomMovies for shows.
func RandomShows(language string, perPage int, opts ...ListOption) (Shows, int) {
	shows, total := PopularShows(DiscoverFilters{}, language, randomPage(perPage), perPage, opts...)
	rand.Shuffle(len(shows), func(i, j int) { shows[i], shows[j] = shows[j], shows[i] })
	return shows, min(total, len(shows))
}
