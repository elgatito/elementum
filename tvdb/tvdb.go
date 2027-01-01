package tvdb

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/proxy"
)

const (
	apiKey = "1D62F2F90030C444"
)

var endpoint = "https://thetvdb.com/api"

// SeasonList ...
type SeasonList []*Season

// EpisodeList ...
type EpisodeList []*Episode

// Episode ...
type Episode struct {
	ID            string `xml:"id"`
	Director      string `xml:"Director"`
	EpisodeName   string `xml:"EpisodeName"`
	EpisodeNumber int    `xml:"EpisodeNumber"`
	FirstAired    string `xml:"FirstAired"`
	GuestStars    string `xml:"GuestStars"`
	ImdbID        string `xml:"IMDB_ID"`
	Language      string `xml:"Language"`
	Overview      string `xml:"Overview"`
	Rating        string `xml:"Rating"`
	RatingCount   string `xml:"RatingCount"`
	SeasonNumber  int    `xml:"SeasonNumber"`
	Writer        string `xml:"Writer"`
	FileName      string `xml:"filename"`
	LastUpdated   string `xml:"lastupdated"`
	SeasonID      string `xml:"seasonid"`
	SeriesID      string `xml:"seriesid"`
	ThumbHeight   string `xml:"thumb_height"`
	ThumbWidth    string `xml:"thumb_width"`

	AbsoluteNumber       int    `xml:"-"`
	AbsoluteNumberString string `xml:"absolute_number"`
}

// Show ...
type Show struct {
	ID            int    `xml:"id"`
	ActorsSimple  string `xml:"Actors"`
	AirsDayOfWeek string `xml:"Airs_DayOfWeek"`
	AirsTime      string `xml:"Airs_Time"`
	ContentRating string `xml:"ContentRating"`
	FirstAired    string `xml:"FirstAired"`
	Genre         string `xml:"Genre"`
	ImdbID        string `xml:"IMDB_ID"`
	Language      string `xml:"Language"`
	Network       string `xml:"Network"`
	NetworkID     string `xml:"NetworkID"`
	Overview      string `xml:"Overview"`
	Rating        string `xml:"Rating"`
	RatingCount   string `xml:"RatingCount"`
	RuntimeString string `xml:"Runtime"`
	SeriesID      string `xml:"SeriesID"`
	SeriesName    string `xml:"SeriesName"`
	Status        string `xml:"Status"`
	Banner        string `xml:"banner"`
	FanArt        string `xml:"fanart"`
	LastUpdated   int    `xml:"lastupdated"`
	Poster        string `xml:"poster"`

	Runtime int `xml:"-"`

	Seasons SeasonList `xml:"-"`
	Banners []*Banner  `xml:"-"`
	Actors  []*Actor   `xml:"-"`
}

// Season ...
type Season struct {
	Season   int
	Episodes EpisodeList
}

// Banner ...
type Banner struct {
	ID            string `xml:"id"`
	BannerPath    string `xml:"BannerPath"`
	BannerType    string `xml:"BannerType"`
	BannerType2   string `xml:"BannerType2"`
	Colors        string `xml:"Colors"`
	Language      string `xml:"Language"`
	Rating        string `xml:"Rating"`
	RatingCount   int    `xml:"RatingCount"`
	SeriesName    string `xml:"SeriesName"`
	ThumbnailPath string `xml:"ThumbnailPath"`
	VignettePath  string `xml:"VignettePath"`
	Season        int    `xml:"Season,omitempty"`
}

// Actor ...
type Actor struct {
	ID        string `xml:"id"`
	Image     string `xml:"Image"`
	Name      string `xml:"Name"`
	Role      string `xml:"Role"`
	SortOrder int    `xml:"SortOrder"`
}

func getShow(tvdbID int, language string) (*Show, error) {
	var serie struct {
		Serie    *Show      `xml:"Series"`
		Episodes []*Episode `xml:"Episode"`
	}
	var banners struct {
		Banners []*Banner `xml:"Banner"`
	}
	var actors struct {
		Actors []*Actor `xml:"Actor"`
	}

	resp, err := proxy.GetAPIClient().Get(fmt.Sprintf("%s/%s/series/%d/all/%s.zip", endpoint, apiKey, tvdbID, language))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("TVDB answered %s for show %d", resp.Status, tvdbID)
	}

	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}

	br := bytes.NewReader(b)
	zipReader, err := zip.NewReader(br, int64(br.Len()))
	if err != nil {
		return nil, err
	}
	for _, file := range zipReader.File {
		f, err := file.Open()
		if err != nil {
			return nil, err
		}
		defer f.Close()
		decoder := xml.NewDecoder(f)
		switch file.Name {
		case language + ".xml":
			if err := decoder.Decode(&serie); err != nil {
				return nil, err
			}
		case "banners.xml":
			if err := decoder.Decode(&banners); err != nil {
				return nil, err
			}
		case "actors.xml":
			if err := decoder.Decode(&actors); err != nil {
				return nil, err
			}
		}
	}

	show := serie.Serie
	if show == nil {
		return nil, fmt.Errorf("TVDB has no show %d in %q", tvdbID, language)
	}
	show.Actors = actors.Actors
	show.Banners = banners.Banners
	show.Seasons = make([]*Season, 0)

	slices.SortFunc(banners.Banners, func(a, b *Banner) int {
		aRating, _ := strconv.ParseFloat(a.Rating, 32)
		bRating, _ := strconv.ParseFloat(b.Rating, 32)
		return cmp.Compare(bRating, aRating)
	})
	slices.SortFunc(serie.Episodes, func(a, b *Episode) int {
		return cmp.Or(cmp.Compare(a.SeasonNumber, b.SeasonNumber), cmp.Compare(a.EpisodeNumber, b.EpisodeNumber))
	})

	if rt, err := strconv.Atoi(show.RuntimeString); err == nil {
		show.Runtime = rt
	}

	curSeasonNumber := -1
	for _, episode := range serie.Episodes {
		// Fill gaps so that Seasons[n] is season n
		for ; curSeasonNumber < episode.SeasonNumber; curSeasonNumber++ {
			show.Seasons = append(show.Seasons, &Season{
				Season:   curSeasonNumber + 1,
				Episodes: make([]*Episode, 0),
			})
		}
		season := show.Seasons[curSeasonNumber]
		if an, err := strconv.Atoi(episode.AbsoluteNumberString); err == nil {
			episode.AbsoluteNumber = an
		}
		season.Episodes = append(season.Episodes, episode)
	}

	return show, nil
}

// GetSeason ...
func (s *Show) GetSeason(number int) *Season {
	if len(s.Seasons) == 0 {
		return nil
	}

	for _, season := range s.Seasons {
		if season.Season == number {
			return season
		}
	}

	return nil
}

// GetEpisode ...
func (s *Season) GetEpisode(number int) *Episode {
	if len(s.Episodes) == 0 {
		return nil
	}

	for _, episode := range s.Episodes {
		if episode.EpisodeNumber == number {
			return episode
		}
	}

	return nil
}

// GetShow ...
func GetShow(tvdbID int, language string) (*Show, error) {
	if tvdbID <= 0 {
		return nil, errors.New("the show has no TVDB id")
	}

	var show *Show
	cacheStore := cache.NewDBStore()
	key := fmt.Sprintf(cache.TVDBShowByIDKey, tvdbID, language)
	if err := cacheStore.Get(key, &show); err != nil {
		newShow, err := getShow(tvdbID, language)
		if err != nil {
			return nil, err
		}
		if newShow != nil {
			cacheStore.Set(key, newShow, cache.TVDBShowByIDExpire)
		}
		show = newShow
	}
	return show, nil
}
