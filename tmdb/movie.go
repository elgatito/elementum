package tmdb

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/fanart"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/xbmc"

	"github.com/anacrolix/missinggo/perf"
	"github.com/jmcvetta/napping"
)

// GetMovie ...
func GetMovie(tmdbID int, language string) *Movie {
	return GetMovieByID(strconv.Itoa(tmdbID), language)
}

// GetMovieByID ...
func GetMovieByID(movieID string, language string) *Movie {
	return getMovie(movieID, language, false)
}

// ListedMovie is GetMovie for an item of a list: an expired movie is returned at once and refreshed in the background.
func ListedMovie(tmdbID int, language string) *Movie {
	return getMovie(strconv.Itoa(tmdbID), language, true)
}

// ListedMovieWithArt is ListedMovie for Kodi, which also needs the images of fanart.tv: both are asked for at the same time.
func ListedMovieWithArt(tmdbID int, language string) *Movie {
	var art *fanart.Movie
	var wg sync.WaitGroup
	if config.Get().UseFanartTv {
		wg.Go(func() { art = fanart.GetMovie(tmdbID) })
	}
	movie := ListedMovie(tmdbID, language)
	wg.Wait()
	if movie != nil {
		movie.FanArt = art
	}
	return movie
}

func getMovie(movieID string, language string, stale bool) *Movie {
	defer perf.ScopeTimer()()

	movie := details[Movie]("/movie/"+movieID, "movie", language, ",alternative_titles,release_dates", stale)
	if movie == nil {
		return nil
	}
	movie.Popularity = parsePopularity(movie.RawPopularity)
	return movie
}

// GetMovies ...
func GetMovies(tmdbIds []int, language string) Movies {
	defer perf.ScopeTimer()()

	return getMany(tmdbIds, func(tmdbID int) *Movie { return ListedMovie(tmdbID, language) })
}

// MoviesByID gets the movies of a list for Kodi.
func MoviesByID(ids []int, language string, opts ...ListOption) []*Movie {
	return getMany(ids, func(id int) *Movie {
		if slices.Contains(opts, OnlyIDs) {
			return &Movie{Entity: Entity{ID: id}}
		}
		return ListedMovieWithArt(id, language)
	})
}

// GetMovieGenres ...
func GetMovieGenres(language string) []*Genre {
	return getGenres("movie", language)
}

// SearchMovies ...
func SearchMovies(query string, language string, page int) (Movies, int) {
	defer perf.ScopeTimer()()

	ids, total := searchIDs("movie", query, language, page)
	if len(ids) == 0 {
		return nil, 0
	}
	return MoviesByID(ids, language), total
}

// SearchMoviesPerPage is SearchMovies re-sliced into perPage results per page, like the lists.
func SearchMoviesPerPage(query string, language string, page int, perPage int, opts ...ListOption) (Movies, int) {
	return listMovies("search/movie", napping.Params{"query": query, "language": language, "include_adult": "false"}, page, perPage, opts...)
}

func listMovies(endpoint string, params napping.Params, page int, perPage int, opts ...ListOption) (Movies, int) {
	return listEntities(endpoint, params, page, perPage, "list movies", cache.CacheExpireShort, GetMovieGenres, ListedMovieWithArt,
		func(e *Entity, g map[int]string) *Movie { return &Movie{Entity: *e.lite(g)} }, opts)
}

// PopularMovies ...
func PopularMovies(params DiscoverFilters, language string, page int, perPage int, opts ...ListOption) (Movies, int) {
	p := params.narrow(napping.Params{
		"language":                 language,
		"sort_by":                  "popularity.desc",
		"primary_release_date.lte": time.Now().UTC().Format(time.DateOnly),
	}, "with_origin_country")

	if params.Year != "" {
		p["primary_release_year"] = params.Year
	}

	return listMovies("discover/movie", p, page, perPage, opts...)
}

// RecentMovies ...
func RecentMovies(params DiscoverFilters, language string, page int, perPage int, opts ...ListOption) (Movies, int) {
	p := params.narrow(napping.Params{
		"language":                 language,
		"sort_by":                  "primary_release_date.desc",
		"vote_count.gte":           "10",
		"primary_release_date.lte": time.Now().UTC().Format(time.DateOnly),
	}, "region")

	return listMovies("discover/movie", p, page, perPage, opts...)
}

// DiscoverMovies runs /discover/movie with caller-built filters and sorting
func DiscoverMovies(params napping.Params, language string, page int, perPage int, opts ...ListOption) (Movies, int) {
	params["language"] = language
	return listMovies("discover/movie", params, page, perPage, opts...)
}

// TopRatedMovies ...
func TopRatedMovies(genre string, language string, page int, perPage int, opts ...ListOption) (Movies, int) {
	return listMovies("movie/top_rated", napping.Params{"language": language}, page, perPage, opts...)
}

// TrendingMovies ...
func TrendingMovies(language string, page int, perPage int, opts ...ListOption) (Movies, int) {
	return listMovies("trending/movie/week", napping.Params{"language": language}, page, perPage, opts...)
}

// UpcomingMovies ...
func UpcomingMovies(language string, page int, perPage int, opts ...ListOption) (Movies, int) {
	return listMovies("movie/upcoming", napping.Params{"language": language}, page, perPage, opts...)
}

// MostVotedMovies ...
func MostVotedMovies(genre string, language string, page int, perPage int, opts ...ListOption) (Movies, int) {
	p := DiscoverFilters{Genre: genre}.narrow(napping.Params{
		"language":                 language,
		"sort_by":                  "vote_count.desc",
		"primary_release_date.lte": time.Now().UTC().Format(time.DateOnly),
	}, "")
	return listMovies("discover/movie", p, page, perPage, opts...)
}

// Year returns year of the movie
func (movie *Movie) Year() int {
	year, _ := strconv.Atoi(strings.Split(movie.ReleaseDate, "-")[0])
	return year
}

// SetArt sets artworks for movie
func (movie *Movie) SetArt(item *xbmc.ListItem) {
	if config.Get().UseFanartTv && movie.FanArt == nil {
		movie.FanArt = fanart.GetMovie(movie.ID)
	}
	setArt(item, artSource{&movie.Entity, movie.FanArt.Art()})
}

// ToListItem ...
func (movie *Movie) ToListItem() *xbmc.ListItem {
	defer perf.ScopeTimer()()

	title := movie.GetTitle()

	item := &xbmc.ListItem{
		Label:  title,
		Label2: fmt.Sprintf("%f", movie.VoteAverage),
		Info: &xbmc.ListItemInfo{
			Year:          movie.Year(),
			Date:          movie.ReleaseDate,
			Premiered:     movie.ReleaseDate, // Kodi drops "year" when it restores a cached listing, but reads it from "premiered"
			Count:         rand.Int(),
			Title:         title,
			OriginalTitle: movie.OriginalTitle,
			Plot:          movie.overview(),
			PlotOutline:   movie.overview(),
			TagLine:       movie.tagline(),
			Duration:      movie.Runtime * 60,
			Code:          movie.IMDBId,
			IMDBNumber:    movie.IMDBId,
			Votes:         strconv.Itoa(movie.VoteCount),
			Rating:        movie.VoteAverage,
			PlayCount:     playcount.GetWatchedMovieByTMDB(movie.ID).Int(),
			MPAA:          movie.mpaa(),
			DBTYPE:        "movie",
			Mediatype:     "movie",
			Genre:         movie.GetGenres(),
			Studio:        movie.GetStudios(),
			Country:       movie.GetCountries(),
		},
		Properties: &xbmc.ListItemProperties{},
		UniqueIDs: &xbmc.UniqueIDs{
			TMDB: strconv.Itoa(movie.ID),
		},
	}

	var resume *uid.Resume
	if lm, err := uid.GetMovieByTMDB(movie.ID); lm != nil && err == nil {
		item.Info.DBID = lm.UIDs.Kodi
		resume = lm.Resume
	}
	uid.MovieResumeOrTracker(resume, movie.ID, item.Info.Duration).SetProperties(item.Properties)

	movie.SetArt(item)

	SetTrailer(&movie.Entity, item)

	for _, language := range movie.SpokenLanguages {
		item.StreamInfo = &xbmc.StreamInfo{
			Audio: &xbmc.StreamInfoEntry{
				Language: language.Iso639_1,
			},
		}
		break
	}

	if movie.Credits != nil {
		item.CastMembers = movie.Credits.GetCastMembers()
		item.Info.Director = movie.Credits.GetDirectors()
		item.Info.Writer = movie.Credits.GetWriters()
	}

	return item
}

func (movie *Movie) mpaa() string {
	if movie.ReleaseDates == nil || len(movie.ReleaseDates.Results) == 0 {
		return ""
	}

	region := config.Get().Region
	for _, r := range movie.ReleaseDates.Results {
		if len(r.ReleaseDates) == 0 || strings.ToUpper(r.Iso3166_1) != region {
			continue
		}

		for _, rd := range r.ReleaseDates {
			if rd.Certification != "" {
				return rd.Certification
			}
		}
	}

	return ""
}

func (movie *Movie) GetSearchTitle() string {
	if year := movie.Year(); year > 0 {
		return fmt.Sprintf("%s (%d)", movie.GetTitle(), year)
	}
	return movie.GetTitle()
}

func (movie *Movie) GetTitle() string {
	return movie.translatedTitle(movie.Title, movie.OriginalTitle, func(d *TranslationData) string { return d.Title })
}

func (movie *Movie) overview() string {
	return movie.translated(movie.Overview, movie.OriginalLanguage, translatedOverview)
}

func (movie *Movie) tagline() string {
	return movie.translated(movie.TagLine, movie.OriginalLanguage, translatedTagLine)
}

// GetCountries returns list of countries
func (movie *Movie) GetCountries() []string {
	return names(movie.ProductionCountries, countryName)
}

// GetStudios returns list of studios
func (movie *Movie) GetStudios() []string {
	return names(movie.ProductionCompanies, logoName)
}

// GetGenres returns list of genres
func (movie *Movie) GetGenres() []string {
	return names(movie.Genres, idName)
}
