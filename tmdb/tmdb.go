package tmdb

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/event"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"

	"github.com/anacrolix/missinggo/perf"
	"github.com/anacrolix/sync"
	"github.com/jmcvetta/napping"
	"github.com/op/go-logging"
	"golang.org/x/text/cases"
	xlanguage "golang.org/x/text/language"
)

const (
	// TMDBResultsPerPage reflects TMDB number of results on the page. It's statically set to 20, so we should work with that
	TMDBResultsPerPage = 20
	// TMDBMaxPages is the last page TMDB serves for any list or search; later pages are a 400
	TMDBMaxPages = 500

	imageEndpoint = "https://image.tmdb.org/t/p/"
)

var (
	log = logging.MustGetLogger("tmdb")

	apiKeys = []string{
		"8cf43ad9c085135b9479ad5cf6bbcbda",
		"ae4bd1b6fce2a5648671bfc171d15ba4",
		"29a551a65eef108dd01b46e27eb0554a",
	}
	apiKey = apiKeys[rand.IntN(len(apiKeys))]

	WarmingUp = event.Event{}

	//                                                  Original    High    Medium  Low
	ImageQualitiesPoster    = []ImageQualityIdentifier{"original", "w780", "w500", "w342"}
	ImageQualitiesFanArt    = []ImageQualityIdentifier{"original", "w1280", "w1280", "w780"}
	ImageQualitiesLogo      = []ImageQualityIdentifier{"original", "w500", "w500", "w300"}
	ImageQualitiesThumbnail = []ImageQualityIdentifier{"original", "w1280", "w780", "w500"}
	ImageQualitiesLandscape = []ImageQualityIdentifier{"original", "w1280", "w780", "w500"}
)

// CheckAPIKey ...
func CheckAPIKey() {
	log.Info("Checking TMDB API key...")

	if !tmdbCheckDomain() {
		log.Error("No valid TMDB API endpoint found")
		ui.Toast("LOCALIZE[30705]")

		return
	}

	customAPIKey := config.Get().TMDBApiKey
	if customAPIKey != "" {
		log.Infof("Using custom TMDB API key %.7s", customAPIKey)
		apiKeys = append(apiKeys, customAPIKey)
		apiKey = customAPIKey
	}

	result := false
	for index, apiKey0 := range slices.Backward(apiKeys) {
		result = tmdbCheck(apiKey)
		if result {
			log.Noticef("TMDB API key check passed, using key %.7s ...", apiKey)
			break
		} else {
			log.Warningf("TMDB API key check failed for key %.7s ...", apiKey)
			if apiKey == apiKey0 {
				apiKeys = append(apiKeys[:index], apiKeys[index+1:]...)
			}
			if len(apiKeys) > 0 {
				apiKey = apiKeys[rand.IntN(len(apiKeys))]
			} else {
				result = false
				break
			}
		}
	}

	if !result {
		log.Error("No valid TMDB API key found")
		ui.Toast("LOCALIZE[30704]")
	}
}

func tmdbCheck(key string) bool {
	var result *Entity

	req := reqapi.Request{
		API: reqapi.TMDBAPI,
		URL: "/movie/550",
		Params: napping.Params{
			"api_key": key,
		}.AsUrlValues(),
		Result:      &result,
		Description: "tmdb api key check",
	}

	if err := req.Do(); err != nil {
		log.Error(err.Error())
		return false
	}

	return true
}

func tmdbCheckDomain() bool {
	for _, endpoint := range []string{reqapi.TMDBAPI.Endpoint, "https://api.tmdb.org/3"} {
		req := reqapi.Request{
			API:         reqapi.TMDBAPI,
			URL:         endpoint,
			Params:      napping.Params{}.AsUrlValues(),
			Description: "tmdb api domain check",
		}

		if req.Do(); req.ResponseStatusCode == 204 {
			reqapi.TMDBAPI.Endpoint = endpoint
			return true
		}
	}

	return false
}

// ImageURL ...
func ImageURL(uri string, size ImageQualityIdentifier) (imageURL string) {
	if uri == "" {
		return ""
	}

	imageURL, _ = url.JoinPath(imageEndpoint, string(size), uri)
	return
}

// getMany fetches items for ids concurrently, keeping their order.
func getMany[T any](ids []int, fetch func(int) *T) []*T {
	items := make([]*T, len(ids))
	var wg sync.WaitGroup
	wg.Add(len(ids))

	for i, id := range ids {
		go func() {
			defer wg.Done()
			items[i] = fetch(id)
		}()
	}

	wg.Wait()
	return items
}

// details gets a movie, show, season or episode with all that its list item shows. stale allows an expired one, which
// is then refreshed in the background.
func details[T any](path, description, language, extra string, stale bool) (result *T) {
	languages := GetUserLanguages(language)
	req := reqapi.Request{
		API: reqapi.TMDBAPI,
		URL: path,
		Params: napping.Params{
			"api_key":                apiKey,
			"append_to_response":     "credits,images,videos,translations,external_ids" + extra,
			"include_image_language": languages,
			"include_video_language": languages,
			"language":               language,
		}.AsUrlValues(),
		Result:      &result,
		Description: description,

		Cache:       true,
		CacheExpire: cache.CacheExpireLong,
		CacheStale:  cache.CacheStaleKeep,
		AllowStale:  stale,
	}

	req.Do()
	return result
}

// parsePopularity reads a number TMDB sometimes sends as a string.
func parsePopularity(raw any) float64 {
	switch t := raw.(type) {
	case string:
		popularity, _ := strconv.ParseFloat(t, 64)
		return popularity
	case float64:
		return t
	}
	return 0
}

// searchIDs returns ids of the movies ("movie") or shows ("tv") found by the text and how many there are in total.
func searchIDs(kind, query, language string, page int) (ids []int, total int) {
	var results EntityList
	req := reqapi.Request{
		API: reqapi.TMDBAPI,
		URL: "/search/" + kind,
		Params: napping.Params{
			"api_key":       apiKey,
			"query":         query,
			"page":          strconv.Itoa(page),
			"language":      language,
			"include_adult": "false",
		}.AsUrlValues(),
		Result:      &results,
		Description: "search " + kind,
	}

	if err := req.Do(); err != nil {
		return nil, 0
	}
	for _, e := range results.Results {
		ids = append(ids, e.ID)
	}
	return ids, results.TotalResults
}

// getGenres returns the genres of movies ("movie") or shows ("tv") by name.
func getGenres(kind, language string) []*Genre {
	defer perf.ScopeTimer()()

	genres := GenreList{}
	// Some languages TMDB has, like Catalan, come with empty names
	for _, l := range []string{language, "en-US"} {
		req := reqapi.Request{
			API: reqapi.TMDBAPI,
			URL: "/genre/" + kind + "/list",
			Params: napping.Params{
				"api_key":  apiKey,
				"language": l,
			}.AsUrlValues(),
			Result:      &genres,
			Description: kind + " genres",

			Cache:       true,
			CacheExpire: cache.CacheExpireLong,
			CacheStale:  cache.CacheStaleKeep,
			AllowStale:  true,
		}
		if err := req.Do(); err != nil {
			return genres.Genres
		}
		if len(genres.Genres) == 0 || genres.Genres[0].Name != "" {
			break
		}
	}

	for _, i := range genres.Genres {
		i.Name = cases.Title(xlanguage.Make(language), cases.NoLower).String(i.Name)
	}
	slices.SortFunc(genres.Genres, func(a, b *Genre) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return genres.Genres
}

// narrow adds the chosen genre, country or language to the parameters of a discover request.
func (f DiscoverFilters) narrow(params napping.Params, countryParam string) napping.Params {
	switch {
	case f.Genre != "":
		params["with_genres"] = f.Genre
	case f.Country != "":
		params[countryParam] = f.Country
	case f.Language != "":
		params["with_original_language"] = f.Language
	}
	return params
}

// names returns the names of the genres, countries, companies and so on.
func names[T any](entries []*T, name func(*T) string) []string {
	res := make([]string, 0, len(entries))
	for _, e := range entries {
		if e != nil {
			res = append(res, name(e))
		}
	}
	return res
}

func idName(e *IDName) string       { return e.Name }
func logoName(e *IDNameLogo) string { return e.Name }
func countryName(e *Country) string { return e.Name }

// Find ...
func Find(externalID string, externalSource string) *FindResult {
	var result *FindResult

	req := reqapi.Request{
		API: reqapi.TMDBAPI,
		URL: fmt.Sprintf("/find/%s", externalID),
		Params: napping.Params{
			"api_key":         apiKey,
			"external_source": externalSource,
		}.AsUrlValues(),
		Result:      &result,
		Description: "find",

		Cache:       true,
		CacheExpire: cache.CacheExpireLong,
	}

	req.Do()

	return result
}

// FindID returns the TMDB id of the first movie (or show) matching an IMDB id, 0 when none.
func FindID(imdbID string, movie bool) int {
	res := Find(imdbID, "imdb_id")
	if res == nil {
		return 0
	}
	found := res.TVResults
	if movie {
		found = res.MovieResults
	}
	if len(found) > 0 && found[0] != nil {
		return found[0].ID
	}
	return 0
}

// GetCountries ...
func GetCountries(language string) []*Country {
	countries := CountryList{}

	req := reqapi.Request{
		API: reqapi.TMDBAPI,
		URL: "/configuration/countries",
		Params: napping.Params{
			"api_key":  apiKey,
			"language": language,
		}.AsUrlValues(),
		Result:      &countries,
		Description: "countries",

		Cache:       true,
		CacheExpire: cache.CacheExpireLong,
	}

	if err := req.Do(); err == nil {
		for _, c := range countries {
			if c.NativeName != "" {
				c.EnglishName = c.NativeName
			}
		}

		slices.SortFunc(countries, func(a, b *Country) int {
			return cmp.Compare(a.EnglishName, b.EnglishName)
		})
	}
	return countries
}

// SearchPeople returns people matching the name, most popular first
func SearchPeople(query string, language string) []*IDName {
	var results struct {
		Results []*IDName `json:"results"`
	}

	req := reqapi.Request{
		API: reqapi.TMDBAPI,
		URL: "/search/person",
		Params: napping.Params{
			"api_key":       apiKey,
			"query":         query,
			"language":      language,
			"include_adult": "false",
		}.AsUrlValues(),
		Result:      &results,
		Description: "search person",
	}

	if err := req.Do(); err != nil {
		return nil
	}
	return results.Results
}

// PopularPeople returns a page of TMDB popular people, Cast carries the id, name and profile_path they have
func PopularPeople(language string, page int) (people []*Cast, totalPages int) {
	var results struct {
		Results    []*Cast `json:"results"`
		TotalPages int     `json:"total_pages"`
	}

	req := reqapi.Request{
		API: reqapi.TMDBAPI,
		URL: "/person/popular",
		Params: napping.Params{
			"api_key":  apiKey,
			"language": language,
			"page":     strconv.Itoa(page),
		}.AsUrlValues(),
		Result:      &results,
		Description: "popular people",

		Cache:       true,
		CacheExpire: cache.CacheExpireShort,
	}

	if err := req.Do(); err != nil {
		return nil, 0
	}
	// TMDB reports more pages than it serves, requests past page 500 fail
	return results.Results, min(results.TotalPages, 500)
}

// GetLanguages ...
func GetLanguages(language string) []*Language {
	languages := []*Language{}

	req := reqapi.Request{
		API: reqapi.TMDBAPI,
		URL: "/configuration/languages",
		Params: napping.Params{
			"api_key":  apiKey,
			"language": language,
		}.AsUrlValues(),
		Result:      &languages,
		Description: "languages",

		Cache:       true,
		CacheExpire: cache.CacheExpireLong,
	}

	if err := req.Do(); err == nil {
		for _, l := range languages {
			if l.Name == "" {
				l.Name = l.EnglishName
			}
		}

		slices.SortFunc(languages, func(a, b *Language) int {
			return cmp.Compare(a.Name, b.Name)
		})
	}
	return languages
}

// GetCastMembers returns formatted cast members
func (credits *Credits) GetCastMembers() []xbmc.ListItemCastMember {
	res := make([]xbmc.ListItemCastMember, 0)
	for _, cast := range credits.Cast {
		res = append(res, xbmc.ListItemCastMember{
			Name:      cast.Name,
			Role:      cast.Character,
			Thumbnail: ImageURL(cast.ProfilePath, "w500"),
			Order:     cast.Order,
		})
	}
	return res
}

// GetDirectors returns list of directors
func (credits *Credits) GetDirectors() []string {
	directors := make([]string, 0)
	for _, crew := range credits.Crew {
		if crew == nil {
			continue
		}

		if crew.Job == "Director" {
			directors = append(directors, crew.Name)
		}
	}
	return directors
}

// GetWriters returns list of writers
func (credits *Credits) GetWriters() []string {
	writers := make([]string, 0)
	for _, crew := range credits.Crew {
		if crew.Department == "Writing" {
			writers = append(writers, crew.Name)
		}
	}
	return writers
}

func GetImageQualities() (imageQualities ImageQualityBundle) {
	return ImageQualityBundle{
		Poster:    ImageQualitiesPoster[config.Get().TMDBImagesQuality],
		FanArt:    ImageQualitiesFanArt[config.Get().TMDBImagesQuality],
		Logo:      ImageQualitiesLogo[config.Get().TMDBImagesQuality],
		Thumbnail: ImageQualitiesThumbnail[config.Get().TMDBImagesQuality],
		Landscape: ImageQualitiesLandscape[config.Get().TMDBImagesQuality],
	}
}

func SetTrailer(entity *Entity, item *xbmc.ListItem) {
	if entity.Videos != nil {
		for _, trailer := range entity.Videos.Videos {
			if trailer.Type == "Trailer" && trailer.Site == "YouTube" {
				item.Info.Trailer = util.TrailerURL(trailer.Key)
				break
			}
		}
	}
}

// ListOption changes how the list fetchers build their items; the Kodi callers pass none.
type ListOption int

// Lite builds items from the list response alone, without a detail fetch per item. They carry only what
// the list gives: ids, titles, overview, images, rating and genres. Overviews missing in the
// requested language are filled from the same list page in en-US (one more cached request per page). This is best-effort: search pages can rank differently in en-US,
// so some overviews may stay empty.
const Lite ListOption = 1

// OnlyIDs is for loading the items later: they have what the list gives, without genres and with nothing filled in.
const OnlyIDs ListOption = 2

// liteGenres returns the genre names by id when opts has Lite, else nil.
func liteGenres(opts []ListOption, fetch func() []*Genre) map[int]string {
	if !slices.Contains(opts, Lite) {
		return nil
	}
	gs := fetch()
	if gs == nil { // genres unavailable: fall back to detail fetches
		return nil
	}
	names := map[int]string{}
	for _, g := range gs {
		if g != nil {
			names[g.ID] = g.Name
		}
	}
	return names
}

// lite copies a list entry, replacing its genre ids with named genres.
func (e *Entity) lite(names map[int]string) *Entity {
	c := *e
	c.Genres = nil
	for _, id := range e.GenreIDs {
		if n, ok := names[id]; ok {
			c.Genres = append(c.Genres, &IDName{ID: id, Name: n})
		}
	}
	c.GenreIDs = nil
	return &c
}

// listCacheKey is the cache key of a list request. A limit of "today" is kept as that word: with the date itself
// the lists would have a new key each day, and yesterday's page could not be shown while it is refreshed.
func listCacheKey(endpoint string, params napping.Params, now time.Time) string {
	key := maps.Clone(params)
	for name, value := range key {
		if !strings.HasSuffix(name, ".lte") && !strings.HasSuffix(name, ".gte") {
			continue
		}
		for _, days := range []int{0, -3} { // the relative dates the lists use
			if value == now.AddDate(0, 0, days).Format(time.DateOnly) {
				key[name] = fmt.Sprintf("today%+d", days)
			}
		}
	}
	return reqapi.TMDBAPI.CacheKey(reqapi.TMDBAPI.GetURL("/"+endpoint), key.AsUrlValues())
}

// fillOverviews fills empty overviews of a list page from the same page in en-US, as the detail mapping falls back
// to the English translation. It makes one cached request, and only when something is missing.
func fillOverviews(endpoint string, pageParams napping.Params, entities []*Entity, expire time.Duration) {
	missing := false
	for _, e := range entities {
		missing = missing || (e != nil && e.Overview == "")
	}
	if !missing || strings.HasPrefix(pageParams["language"], "en") {
		return
	}
	en := napping.Params{"language": "en-US"}
	maps.Copy(en, pageParams)
	en["language"] = "en-US"
	var results *EntityList
	req := reqapi.Request{
		API: reqapi.TMDBAPI, URL: fmt.Sprintf("/%s", endpoint), Params: en.AsUrlValues(), Result: &results,
		Description: "list overviews", Cache: true, CacheExpire: expire, CacheStale: cache.CacheStaleKeep, AllowStale: true,
		CacheKey: listCacheKey(endpoint, en, time.Now().UTC()),
	}
	if err := req.Do(); err != nil || results == nil {
		return
	}
	byID := map[int]string{}
	for _, e := range results.Results {
		if e != nil {
			byID[e.ID] = e.Overview
		}
	}
	for _, e := range entities {
		if e != nil && e.Overview == "" {
			e.Overview = byID[e.ID]
		}
	}
}

// listEntities fetches a discover/list endpoint page range, as lite items when ListOption asks for it, else full details.
func listEntities[T any](endpoint string, params napping.Params, page int, perPage int, desc string, expire time.Duration,
	genreList func(string) []*Genre, get func(int, string) *T, lite func(*Entity, map[int]string) *T, opts []ListOption) ([]*T, int) {
	defer perf.ScopeTimer()()

	params["api_key"] = apiKey
	totalResults := -1
	var totalOnce sync.Once // pages are fetched concurrently; the first one sets the total

	requestLimitStart := (page - 1) * perPage
	requestLimitEnd := page*perPage - 1

	pageStart := requestLimitStart / TMDBResultsPerPage
	pageEnd := min(requestLimitEnd/TMDBResultsPerPage, TMDBMaxPages-1)

	items := make([]*T, perPage)
	genres := liteGenres(opts, func() []*Genre { return genreList(params["language"]) })

	wg := sync.WaitGroup{}
	for p := pageStart; p <= pageEnd; p++ {
		wg.Add(1)
		go func(currentPage int) {
			defer wg.Done()
			var results *EntityList
			pageParams := napping.Params{
				"page": strconv.Itoa(currentPage + 1),
			}
			maps.Copy(pageParams, params)

			req := reqapi.Request{
				API:         reqapi.TMDBAPI,
				URL:         fmt.Sprintf("/%s", endpoint),
				Params:      pageParams.AsUrlValues(),
				Result:      &results,
				Description: desc,

				Cache:       true,
				CacheKey:    listCacheKey(endpoint, pageParams, time.Now().UTC()),
				CacheExpire: expire,
				CacheStale:  cache.CacheStaleKeep,
				AllowStale:  true,
			}

			if err := req.Do(); err != nil || results == nil {
				return
			}

			totalOnce.Do(func() { totalResults = results.TotalResults })
			if genres != nil {
				fillOverviews(endpoint, pageParams, results.Results, expire)
			}

			var wgItems sync.WaitGroup
			wgItems.Add(len(results.Results))
			for i, entity := range results.Results {
				rindex := currentPage*TMDBResultsPerPage - requestLimitStart + i
				if entity == nil || rindex >= len(items) || rindex < 0 {
					wgItems.Done()
					continue
				}

				if genres != nil || slices.Contains(opts, OnlyIDs) {
					items[rindex] = lite(entity, genres)
					wgItems.Done()
					continue
				}

				go func(rindex int, tmdbId int) {
					defer wgItems.Done()
					items[rindex] = get(tmdbId, params["language"])
				}(rindex, entity.ID)
			}
			wgItems.Wait()
		}(p)
	}
	wg.Wait()

	return items, totalResults
}
