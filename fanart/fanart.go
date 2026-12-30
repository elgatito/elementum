package fanart

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/util/reqapi"

	"github.com/anacrolix/missinggo/perf"
	"github.com/jmcvetta/napping"
)

//go:generate go tool msgp -o msgp.go -io=false -tests=false
//msgp:tag json
//msgp:limit arrays:100000 maps:100000
//msgp:tuple Disk Image Movie Show ShowImage
//msgp:ignore Art

const (
	// ClientID ...
	ClientID = "decb307ca800170b833c3061863974f3"
	// APIVersion ...
	APIVersion = "v3"
)

// Movie ...
type Movie struct {
	Name            string   `json:"name"`
	TmdbID          string   `json:"tmdb_id"`
	ImdbID          string   `json:"imdb_id"`
	HDMovieClearArt []*Image `json:"hdmovieclearart"`
	HDMovieLogo     []*Image `json:"hdmovielogo"`
	MoviePoster     []*Image `json:"movieposter"`
	MovieBackground []*Image `json:"moviebackground"`
	MovieDisc       []*Disk  `json:"moviedisc"`
	MovieThumb      []*Image `json:"moviethumb"`
	MovieArt        []*Image `json:"movieart"`
	MovieClearArt   []*Image `json:"movieclearart"`
	MovieLogo       []*Image `json:"movielogo"`
	MovieBanner     []*Image `json:"moviebanner"`
}

// Show ...
type Show struct {
	Name           string       `json:"name"`
	TvdbID         string       `json:"thetvdb_id"`
	HDClearArt     []*ShowImage `json:"hdclearart"`
	HdtvLogo       []*ShowImage `json:"hdtvlogo"`
	ClearLogo      []*ShowImage `json:"clearlogo"`
	ClearArt       []*ShowImage `json:"clearart"`
	TVPoster       []*ShowImage `json:"tvposter"`
	TVBanner       []*ShowImage `json:"tvbanner"`
	TVThumb        []*ShowImage `json:"tvthumb"`
	ShowBackground []*ShowImage `json:"showbackground"`
	SeasonPoster   []*ShowImage `json:"seasonposter"`
	SeasonThumb    []*ShowImage `json:"seasonthumb"`
	SeasonBanner   []*ShowImage `json:"seasonbanner"`
	CharacterArt   []*ShowImage `json:"characterart"`
}

// ShowImage ...
type ShowImage struct {
	Image
	Season string `json:"season"`
}

// Image ...
type Image struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Lang  string `json:"lang"`
	Likes string `json:"likes"`
}

// Disk ...
type Disk struct {
	Image
	Disc     string `json:"disc"`
	DiscType string `json:"disc_type"`
}

func GetHeader() http.Header {
	return http.Header{
		"Content-type": []string{"application/json"},
		"api-key":      []string{ClientID},
		"api-version":  []string{APIVersion},
	}
}

// GetMovie returns the images of a movie, nil when fanart.tv has none.
func GetMovie(tmdbID int) *Movie {
	return get[Movie]("movies", tmdbID, "movie fanart")
}

// GetShow returns the images of a show, nil when fanart.tv has none.
func GetShow(tvdbID int) *Show {
	return get[Show]("tv", tvdbID, "show fanart")
}

func get[T any](kind string, id int, description string) (result *T) {
	if id == 0 {
		return nil
	}

	defer perf.ScopeTimer()()

	req := reqapi.Request{
		API:         reqapi.FanartAPI,
		URL:         fmt.Sprintf("/%s/%d", kind, id),
		Header:      GetHeader(),
		Params:      napping.Params{}.AsUrlValues(),
		Result:      &result,
		Description: description,

		Cache:       true,
		CacheExpire: cache.CacheExpireLong,
		CacheStale:  cache.CacheStaleKeep,
		AllowStale:  true,
	}

	req.Do()
	return
}

// Art is the images of a title by their kind, the better lists first and each of them by its likes.
type Art struct {
	Poster, Banner, Background, ClearArt, ClearLogo, Landscape, DiscArt []*Image
}

// Art returns the images of the movie.
func (fa *Movie) Art() (art Art) {
	if fa == nil {
		return
	}
	for _, disc := range fa.MovieDisc {
		if disc != nil {
			art.DiscArt = append(art.DiscArt, &disc.Image)
		}
	}
	art.Poster = fa.MoviePoster
	art.Banner = fa.MovieBanner
	art.Background = fa.MovieBackground
	art.ClearArt = slices.Concat(fa.HDMovieClearArt, fa.MovieClearArt)
	art.ClearLogo = slices.Concat(fa.HDMovieLogo, fa.MovieLogo)
	art.Landscape = fa.MovieThumb
	return
}

// Art returns the images of the show itself.
func (fa *Show) Art() (art Art) {
	if fa == nil {
		return
	}
	return Art{
		Poster:     images(fa.TVPoster),
		Banner:     images(fa.TVBanner),
		Background: images(fa.ShowBackground),
		ClearArt:   images(fa.HDClearArt, fa.ClearArt),
		ClearLogo:  images(fa.HdtvLogo, fa.ClearLogo),
		Landscape:  images(fa.TVThumb),
	}
}

// SeasonArt returns only the images made for the season.
func (fa *Show) SeasonArt(season int) (art Art) {
	if fa == nil {
		return
	}
	other := func(i *ShowImage) bool { return i == nil || i.Season != strconv.Itoa(season) }
	return Art{
		Poster:    images(slices.DeleteFunc(slices.Clone(fa.SeasonPoster), other)),
		Banner:    images(slices.DeleteFunc(slices.Clone(fa.SeasonBanner), other)),
		Landscape: images(slices.DeleteFunc(slices.Clone(fa.SeasonThumb), other)),
	}
}

func images(lists ...[]*ShowImage) (res []*Image) {
	for _, list := range lists {
		for _, i := range list {
			if i != nil {
				res = append(res, &i.Image)
			}
		}
	}
	return
}

// Language is the ISO 639-1 language of the image, empty for one without text.
func (i *Image) Language() string {
	switch i.Lang {
	case "00", "xx":
		return ""
	case "cz":
		return "cs"
	case "ua":
		return "uk"
	}
	return i.Lang
}
