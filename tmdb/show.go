package tmdb

import (
	"cmp"
	"fmt"
	"maps"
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
	"github.com/elgatito/elementum/tvdb"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/reqapi"
	"github.com/elgatito/elementum/xbmc"

	"github.com/anacrolix/missinggo/perf"
	"github.com/jmcvetta/napping"
)

// GetShowByID ...
func GetShowByID(tmdbID string, language string) *Show {
	id, _ := strconv.Atoi(tmdbID)
	return GetShow(id, language)
}

// GetShow ...
func GetShow(showID int, language string) *Show {
	return getShow(showID, language, false)
}

// ListedShow is GetShow for an item of a list: an expired show is returned at once and refreshed in the background.
func ListedShow(showID int, language string) *Show {
	return getShow(showID, language, true)
}

// ListedShowWithArt is ListedShow for Kodi, which also needs the images of fanart.tv and the number of aired episodes.
func ListedShowWithArt(showID int, language string) *Show {
	show := ListedShow(showID, language)
	if show == nil {
		return nil
	}
	var wg sync.WaitGroup
	wg.Go(func() { show.artSource() })
	if config.Get().ShowUnwatchedEpisodesNumber {
		show.loadPartlyAired()
	}
	wg.Wait()
	return show
}

func getShow(showID int, language string, stale bool) (show *Show) {
	if showID == 0 {
		return
	}

	defer perf.ScopeTimer()()

	show = details[Show](fmt.Sprintf("/tv/%d", showID), "show", language, ",alternative_titles,content_ratings", stale)
	if show == nil {
		return nil
	}
	show.Popularity = parsePopularity(show.RawPopularity)
	return show
}

// GetShows ...
func GetShows(showIds []int, language string) Shows {
	defer perf.ScopeTimer()()

	return getMany(showIds, func(showID int) *Show { return ListedShow(showID, language) })
}

// ShowsByID gets the shows of a list for Kodi.
func ShowsByID(ids []int, language string, opts ...ListOption) []*Show {
	return getMany(ids, func(id int) *Show {
		if slices.Contains(opts, OnlyIDs) {
			return &Show{Entity: Entity{ID: id}}
		}
		return ListedShowWithArt(id, language)
	})
}

// SearchShows ...
func SearchShows(query string, language string, page int, perPage int, opts ...ListOption) (Shows, int) {
	return listShows("search/tv", napping.Params{"query": query, "language": language, "include_adult": "false"}, page, perPage, opts...)
}

func listShows(endpoint string, params napping.Params, page int, perPage int, opts ...ListOption) (Shows, int) {
	return listEntities(endpoint, params, page, perPage, "list shows", cache.CacheExpireMedium, GetTVGenres, ListedShowWithArt,
		func(e *Entity, g map[int]string) *Show { return &Show{Entity: *e.lite(g)} }, opts)
}

// PopularShows ...
func PopularShows(params DiscoverFilters, language string, page int, perPage int, opts ...ListOption) (Shows, int) {
	p := params.narrow(napping.Params{
		"language":           language,
		"sort_by":            "popularity.desc",
		"first_air_date.lte": time.Now().UTC().Format(time.DateOnly),
	}, "with_origin_country")

	if params.Year != "" {
		p["first_air_date_year"] = params.Year
	}

	return listShows("discover/tv", p, page, perPage, opts...)
}

// PersonShows returns ids of shows a person played in or worked on, the ones with most episodes first,
// as TMDB popularity would put one-episode guest roles in hit shows on top.
func PersonShows(personID int) []int {
	type credit struct {
		ID           int     `json:"id"`
		GenreIDs     []int   `json:"genre_ids"`
		EpisodeCount int     `json:"episode_count"`
		Popularity   float64 `json:"popularity"`
	}
	var results struct {
		Cast []credit `json:"cast"`
		Crew []credit `json:"crew"`
	}

	req := reqapi.Request{
		API:         reqapi.TMDBAPI,
		URL:         fmt.Sprintf("/person/%d/tv_credits", personID),
		Params:      napping.Params{"api_key": apiKey}.AsUrlValues(),
		Result:      &results,
		Description: "person tv credits",

		Cache:       true,
		CacheExpire: cache.CacheExpireMedium,
	}

	if err := req.Do(); err != nil {
		return nil
	}

	episodes := map[int]int{}
	popularity := map[int]float64{}
	for _, c := range append(results.Cast, results.Crew...) {
		// News, Reality and Talk shows are mostly guest appearances as themselves
		if slices.ContainsFunc(c.GenreIDs, func(g int) bool { return g == 10763 || g == 10764 || g == 10767 }) {
			continue
		}
		episodes[c.ID] += c.EpisodeCount
		popularity[c.ID] = c.Popularity
	}

	ids := slices.Collect(maps.Keys(episodes))
	slices.SortFunc(ids, func(a, b int) int {
		return cmp.Or(cmp.Compare(episodes[b], episodes[a]), cmp.Compare(popularity[b], popularity[a]))
	})
	return ids
}

// RecentShows ...
func RecentShows(params DiscoverFilters, language string, page int, perPage int, opts ...ListOption) (Shows, int) {
	p := params.narrow(napping.Params{
		"language":           language,
		"sort_by":            "first_air_date.desc",
		"first_air_date.lte": time.Now().UTC().Format(time.DateOnly),
	}, "region")

	return listShows("discover/tv", p, page, perPage, opts...)
}

// RecentEpisodes ...
func RecentEpisodes(params DiscoverFilters, language string, page int, perPage int, opts ...ListOption) (Shows, int) {
	p := params.narrow(napping.Params{
		"language":           language,
		"air_date.gte":       time.Now().UTC().AddDate(0, 0, -3).Format(time.DateOnly),
		"first_air_date.lte": time.Now().UTC().Format(time.DateOnly),
	}, "region")

	return listShows("discover/tv", p, page, perPage, opts...)
}

// DiscoverShows runs /discover/tv with caller-built filters and sorting
func DiscoverShows(params napping.Params, language string, page int, perPage int, opts ...ListOption) (Shows, int) {
	params["language"] = language
	return listShows("discover/tv", params, page, perPage, opts...)
}

// TopRatedShows ...
func TopRatedShows(genre string, language string, page int, perPage int, opts ...ListOption) (Shows, int) {
	return listShows("tv/top_rated", napping.Params{"language": language}, page, perPage, opts...)
}

// TrendingShows ...
func TrendingShows(language string, page int, perPage int, opts ...ListOption) (Shows, int) {
	return listShows("trending/tv/week", napping.Params{"language": language}, page, perPage, opts...)
}

// MostVotedShows ...
func MostVotedShows(genre string, language string, page int, perPage int, opts ...ListOption) (Shows, int) {
	return listShows("discover/tv", napping.Params{
		"language":           language,
		"sort_by":            "vote_count.desc",
		"first_air_date.lte": time.Now().UTC().Format(time.DateOnly),
		"with_genres":        genre,
	}, page, perPage, opts...)
}

// GetTVGenres ...
func GetTVGenres(language string) []*Genre {
	return getGenres("tv", language)
}

// GetSeasonEpisodes ...
func (show *Show) GetSeasonEpisodes(season int) int {
	if len(show.Seasons) == 0 {
		return 0
	}

	for _, s := range show.Seasons {
		if s != nil && s.Season == season {
			return s.EpisodeCount
		}
	}

	return 0
}

// IsAnime ...
func (show *Show) IsAnime() bool {
	if show == nil || show.OriginCountry == nil || show.Genres == nil {
		return false
	}

	countryIsJP := slices.Contains(show.OriginCountry, "JP")
	genreIsAnim := false
	for _, genre := range show.Genres {
		if genre.ID == 16 {
			genreIsAnim = true
			break
		}
	}

	return countryIsJP && genreIsAnim
}

// ShowInfo returns absolute episode number and show title
func (show *Show) ShowInfo(episode *Episode) (an int, st string) {
	if tvdbShow, err := tvdb.GetShow(show.ExternalIDs.TVDB(), config.Get().Language); err == nil {
		return show.ShowInfoWithTVDBShow(episode, tvdbShow)
	}

	return
}

// ShowInfoWithTVDBShow ...
func (show *Show) ShowInfoWithTVDBShow(episode *Episode, tvdbShow *tvdb.Show) (an int, st string) {
	if tvdbShow != nil && episode != nil && episode.SeasonNumber > 0 && len(tvdbShow.Seasons) >= episode.SeasonNumber {
		if tvdbSeason := tvdbShow.GetSeason(episode.SeasonNumber); tvdbSeason != nil && len(tvdbSeason.Episodes) >= episode.EpisodeNumber {
			if tvdbEpisode := tvdbSeason.GetEpisode(episode.EpisodeNumber); tvdbEpisode != nil && tvdbEpisode.AbsoluteNumber > 0 {
				an = tvdbEpisode.AbsoluteNumber
			} else if episode.SeasonNumber == 1 {
				an = episode.EpisodeNumber
			}

			st = tvdbShow.SeriesName
		}
	}

	return
}

// SetArt sets artworks for show
func (show *Show) SetArt(item *xbmc.ListItem) {
	setArt(item, show.artSource())
	item.Art.TvShowPoster = item.Art.Poster
}

func (show *Show) artSource() artSource {
	if config.Get().UseFanartTv && show.FanArt == nil && show.ExternalIDs != nil {
		show.FanArt = fanart.GetShow(show.ExternalIDs.TVDB())
	}
	return artSource{&show.Entity, show.FanArt.Art()}
}

// ToListItem ...
func (show *Show) ToListItem() *xbmc.ListItem {
	defer perf.ScopeTimer()()

	year, _ := strconv.Atoi(strings.Split(show.FirstAirDate, "-")[0])

	name := show.GetName()

	if config.Get().ShowUnwatchedEpisodesNumber {
		// Get all seasons information for this show, it is required to get Air dates
		show.NumberOfEpisodes = show.CountEpisodesNumber()
	}

	item := &xbmc.ListItem{
		Label: name,
		Info: &xbmc.ListItemInfo{
			Year:          year,
			Aired:         show.FirstAirDate,
			Count:         rand.Int(),
			Title:         name,
			OriginalTitle: show.OriginalName,
			Plot:          show.overview(),
			PlotOutline:   show.overview(),
			TagLine:       show.tagline(),
			Date:          show.FirstAirDate,
			Votes:         strconv.Itoa(show.VoteCount),
			Rating:        show.VoteAverage,
			TVShowTitle:   show.OriginalName,
			Premiered:     show.FirstAirDate,
			PlayCount:     playcount.GetWatchedShowByTMDB(show.ID).Int(),
			MPAA:          show.mpaa(),
			DBTYPE:        "tvshow",
			Mediatype:     "tvshow",
			Genre:         show.GetGenres(),
			Studio:        show.GetStudios(),
			Country:       show.GetCountries(),
		},
		Properties: &xbmc.ListItemProperties{
			TotalSeasons:  strconv.Itoa(show.CountRealSeasons()),
			TotalEpisodes: strconv.Itoa(show.NumberOfEpisodes),
		},
		UniqueIDs: &xbmc.UniqueIDs{
			TMDB: strconv.Itoa(show.ID),
		},
	}
	if show.ExternalIDs != nil {
		item.Info.Code = show.ExternalIDs.IMDBId
		item.Info.IMDBNumber = show.ExternalIDs.IMDBId
	}
	if len(show.EpisodeRunTime) > 0 {
		item.Info.Duration = show.EpisodeRunTime[len(show.EpisodeRunTime)-1] * 60 * show.NumberOfEpisodes
	}

	if ls, err := uid.GetShowByTMDB(show.ID); ls != nil && err == nil {
		item.Info.DBID = ls.UIDs.Kodi
	}

	show.SetArt(item)

	SetTrailer(&show.Entity, item)

	if config.Get().ShowUnwatchedEpisodesNumber {
		watchedEpisodes := show.CountWatchedEpisodesNumber()
		item.Properties.WatchedEpisodes = strconv.Itoa(watchedEpisodes)
		item.Properties.UnWatchedEpisodes = strconv.Itoa(show.NumberOfEpisodes - watchedEpisodes)
	}

	if show.InProduction {
		item.Info.Status = "Continuing"
	} else {
		item.Info.Status = "Discontinued"
	}

	for _, language := range show.SpokenLanguages {
		item.StreamInfo = &xbmc.StreamInfo{
			Audio: &xbmc.StreamInfoEntry{
				Language: language.Iso639_1,
			},
		}
		break
	}

	if show.Credits != nil {
		item.CastMembers = show.Credits.GetCastMembers()
		item.Info.Director = show.Credits.GetDirectors()
		item.Info.Writer = show.Credits.GetWriters()
	}

	return item
}

func (show *Show) mpaa() string {
	if show.ContentRatings == nil || len(show.ContentRatings.Ratings) == 0 {
		return ""
	}

	region := config.Get().Region
	for _, r := range show.ContentRatings.Ratings {
		if strings.ToUpper(r.Iso3166_1) != region {
			continue
		}

		if r.Rating != "" {
			return r.Rating
		}
	}

	return ""
}

func (show *Show) GetName() string {
	return show.translatedTitle(show.Name, show.OriginalName, translatedName)
}

func (show *Show) overview() string {
	return show.translated(show.Overview, show.OriginalLanguage, translatedOverview)
}

func (show *Show) tagline() string {
	return show.translated(show.TagLine, show.OriginalLanguage, translatedTagLine)
}

// CountWatchedEpisodesNumber returns number of watched episodes
func (show *Show) CountWatchedEpisodesNumber() (watchedEpisodes int) {
	if playcount.GetWatchedShowByTMDB(show.ID) {
		watchedEpisodes = show.NumberOfEpisodes
	} else {
		for _, season := range show.Seasons {
			if season == nil {
				continue
			}
			watchedEpisodes += season.CountWatchedEpisodesNumber(show)
		}
	}
	return
}

// loadPartlyAired gets the episodes of the seasons that cannot be counted without them.
func (show *Show) loadPartlyAired() {
	show.Seasons.load(show.ID, func(season *Season) bool { return season.isPartlyAired(show) })
}

// CountEpisodesNumber returns number of episodes taking into account unaired and special
func (show *Show) CountEpisodesNumber() (episodes int) {
	show.loadPartlyAired()
	for _, season := range show.Seasons {
		if season == nil {
			continue
		}
		episodes += season.CountEpisodesNumber(show)
	}

	return
}

// EpisodesTillSeason counts how many episodes exist before this season.
func (show *Show) EpisodesTillSeason(season int) int {
	if len(show.Seasons) < season {
		return 0
	}

	ret := 0
	for _, s := range show.Seasons {
		if s != nil && s.Season > 0 && s.Season < season {
			ret += s.EpisodeCount
		}
	}
	return ret
}

// NextEpisode returns the first aired episode that is not watched, without specials. When all are watched, it is the first
// one of the show.
func (show *Show) NextEpisode() (season, episode int) {
	seasons := slices.DeleteFunc(slices.Clone(show.Seasons), func(s *Season) bool { return s == nil || s.Season <= 0 })
	slices.SortFunc(seasons, func(a, b *Season) int { return cmp.Compare(a.Season, b.Season) })

	for _, s := range seasons {
		// One that is still running can have new episodes since it was watched
		if bool(playcount.GetWatchedSeasonByTMDB(show.ID, s.Season)) && show.IsSeasonAired(s.Season) {
			continue
		}
		for _, e := range show.EnsureSeason(s.Season).Episodes {
			if e != nil && e.isAired() && !bool(playcount.GetWatchedEpisodeByTMDB(show.ID, s.Season, e.EpisodeNumber)) {
				return s.Season, e.EpisodeNumber
			}
		}
	}
	if len(seasons) > 0 {
		return seasons[0].Season, 1
	}
	return 1, 1
}

// GetSeasonByRealNumber returns season object corresponding to real season number.
func (show *Show) GetSeasonByRealNumber(season int) *Season {
	if len(show.Seasons) <= 0 {
		return nil
	}

	for _, s := range show.Seasons {
		if s != nil && s.Season == season {
			return s
		}
	}
	return nil
}

// CountRealSeasons counts real seasons, meaning without specials.
func (show *Show) CountRealSeasons() int {
	if len(show.Seasons) <= 0 {
		return 0
	}

	c := config.Get()

	ret := 0
	for _, s := range show.Seasons {
		if s == nil {
			continue
		}

		if !c.ShowUnairedSeasons {
			if _, isAired := util.AirDateWithAiredCheck(s.AirDate, time.DateOnly, c.ShowEpisodesOnReleaseDay); !isAired {
				continue
			}
		}
		if !c.ShowSeasonsSpecials && s.Season <= 0 {
			continue
		}

		ret++
	}
	return ret
}

// GetCountries returns list of countries
func (show *Show) GetCountries() []string {
	return names(show.ProductionCountries, countryName)
}

// GetStudios returns list of studios
func (show *Show) GetStudios() []string {
	if config.Get().TMDBShowUseProdCompanyAsStudio {
		studios := show.GetProductionCompanies()
		if len(studios) != 0 {
			return studios
		} else {
			return show.GetNetworks()
		}
	} else {
		studios := show.GetNetworks()
		if len(studios) != 0 {
			return studios
		} else {
			return show.GetProductionCompanies()
		}
	}
}

// GetProductionCompanies returns list of production companies
func (show *Show) GetProductionCompanies() []string {
	return names(show.ProductionCompanies, logoName)
}

// GetNetworks returns list of networks
func (show *Show) GetNetworks() []string {
	return names(show.Networks, logoName)
}

// GetGenres returns list of genres
func (show *Show) GetGenres() []string {
	return names(show.Genres, idName)
}

func (show *Show) EnsureSeason(season int) *Season {
	if show.Seasons == nil {
		return nil
	}

	for idx, s := range show.Seasons {
		if s == nil || s.Season != season {
			continue
		}

		if len(s.Episodes) == 0 {
			if loaded := ListedSeason(show.ID, season, config.Get().Language); loaded != nil {
				show.Seasons[idx] = loaded
			}
		}
		return show.Seasons[idx]
	}

	return nil
}

func (show *Show) GetSeasonAirDate(season int) time.Time {
	if season <= 0 {
		return time.Time{}
	}

	for _, s := range show.Seasons {
		if s == nil || s.Season != season {
			continue
		}

		if aired, err := time.Parse(time.DateOnly, s.AirDate); err == nil {
			return aired
		}

		return time.Time{}
	}

	return time.Time{}
}

func (show *Show) IsSeasonAired(season int) bool {
	if season <= 0 {
		return false
	}

	// If Last aired episode is from newer season - then everything older is considered aired
	if show.LastEpisodeToAir != nil && show.LastEpisodeToAir.SeasonNumber > season {
		return true
	}

	// If next season is aired - then everything older is considered aired
	nextSeasonAired := show.GetSeasonAirDate(season + 1)
	return !nextSeasonAired.IsZero() && nextSeasonAired.Before(time.Now())
}
