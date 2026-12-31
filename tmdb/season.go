package tmdb

import (
	"cmp"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"

	"github.com/anacrolix/missinggo/perf"
	"github.com/anacrolix/sync"
)

// GetSeason returns a season. With fillEpisodes its episodes have a name and an overview also when TMDB does not have them
// in the language.
func GetSeason(showID int, seasonNumber int, language string, fillEpisodes bool) *Season {
	season := getSeason(showID, seasonNumber, language, false)
	if season != nil && fillEpisodes {
		season.fillEpisodes(showID, language)
	}
	return season
}

// ListedSeason is GetSeason for an item of a list: an expired season is returned at once and refreshed in the background.
func ListedSeason(showID int, seasonNumber int, language string) *Season {
	return getSeason(showID, seasonNumber, language, true)
}

func getSeason(showID int, seasonNumber int, language string, stale bool) *Season {
	defer perf.ScopeTimer()()

	season := details[Season](fmt.Sprintf("/tv/%d/season/%d", showID, seasonNumber), "season", language, "", stale)
	if season != nil {
		season.EpisodeCount = len(season.Episodes)
	}
	return season
}

// fillEpisodes takes missing names and overviews of the episodes from the season in the other languages of the user,
// then in the original one. Asking for each episode instead makes a request per episode.
func (season *Season) fillEpisodes(showID int, language string) {
	missing := func(e *Episode) bool {
		return e != nil && (e.Name == "" || e.Overview == "") && (config.Get().ShowUnairedEpisodes || e.isAired())
	}
	fill := func(language string) {
		other := getSeason(showID, season.Season, language, true)
		if other == nil {
			return
		}
		for _, e := range season.Episodes {
			if !missing(e) {
				continue
			}
			if o := other.GetEpisode(e.EpisodeNumber); o != nil {
				e.Name, e.Overview = cmp.Or(e.Name, o.Name), cmp.Or(e.Overview, o.Overview)
			}
		}
	}

	languages := userLanguages(language)
	for _, l := range languages[1:] {
		if !slices.ContainsFunc(season.Episodes, missing) {
			return
		}
		fill(l)
	}
	if !slices.ContainsFunc(season.Episodes, missing) {
		return
	}
	if show := ListedShow(showID, language); show != nil && show.OriginalLanguage != "" && !slices.Contains(languages, show.OriginalLanguage) {
		fill(show.OriginalLanguage)
	}
}

// ToListItems ...
func (seasons SeasonList) ToListItems(show *Show) []*xbmc.ListItem {
	defer perf.ScopeTimer()()

	items := make([]*xbmc.ListItem, 0, len(seasons))
	specials := make(xbmc.ListItems, 0)

	slices.SortFunc(seasons, func(a, b *Season) int {
		if a == nil || b == nil {
			return 0
		}
		if config.Get().ShowSeasonsOrder == 0 {
			return cmp.Compare(a.Season, b.Season)
		}
		return cmp.Compare(b.Season, a.Season)
	})

	// The seasons of a show have no episodes, translations and images
	seasons.load(show.ID, func(season *Season) bool { return season.Translations == nil })

	for _, season := range seasons {
		if season == nil || season.EpisodeCount == 0 {
			continue
		}

		if !config.Get().ShowUnairedSeasons {
			if _, isAired := util.AirDateWithAiredCheck(season.AirDate, time.DateOnly, config.Get().ShowEpisodesOnReleaseDay); !isAired {
				continue
			}
		}
		if !config.Get().ShowSeasonsSpecials && season.Season <= 0 {
			continue
		}

		item := season.ToListItem(show)

		if season.Season <= 0 {
			specials = append(specials, item)
		} else {
			items = append(items, item)
		}
	}

	return append(items, specials...)
}

// load replaces the seasons that need it with ones that have everything, all at the same time. One that TMDB does not
// give stays as it is.
func (seasons SeasonList) load(showID int, needed func(*Season) bool) {
	loaded := make([]*Season, len(seasons))
	var wg sync.WaitGroup
	for i, season := range seasons {
		if season != nil && len(season.Episodes) == 0 && needed(season) {
			wg.Go(func() { loaded[i] = ListedSeason(showID, season.Season, config.Get().Language) })
		}
	}
	wg.Wait()
	for i, season := range loaded {
		if season != nil {
			seasons[i] = season
		}
	}
}

// SetArt sets artworks for season
func (season *Season) SetArt(show *Show, item *xbmc.ListItem) {
	sources := []artSource{{Entity: &season.Entity}}
	if show != nil { // Use the show's artwork as a fallback
		source := show.artSource()
		sources[0].fanart = show.FanArt.SeasonArt(season.Season)
		sources = append(sources, source)
	}
	setArt(item, sources...)
	item.Art.TvShowPoster = item.Art.Poster
}

// ToListItem ...
func (season *Season) ToListItem(show *Show) *xbmc.ListItem {
	defer perf.ScopeTimer()()

	name := fmt.Sprintf("Season %d", season.Season)
	if season.GetName(show) != "" {
		name = season.GetName(show)
	}
	if season.Season == 0 {
		name = "Specials"
	}

	if config.Get().ShowUnwatchedEpisodesNumber {
		season.EpisodeCount = season.CountEpisodesNumber(show)
	}

	year, _ := strconv.Atoi(strings.Split(season.AirDate, "-")[0])

	item := &xbmc.ListItem{
		Label: name,
		Info: &xbmc.ListItemInfo{
			Year:          year,
			Date:          season.AirDate,
			Aired:         season.AirDate,
			Count:         rand.Int(),
			Title:         name,
			OriginalTitle: name,
			Season:        season.Season,
			TVShowTitle:   show.GetName(),
			Plot:          season.overview(show),
			PlotOutline:   season.overview(show),
			MPAA:          show.mpaa(),
			DBTYPE:        "season",
			Mediatype:     "season",
			PlayCount:     playcount.GetWatchedSeasonByTMDB(show.ID, season.Season).Int(),
			Genre:         show.GetGenres(),
			Studio:        show.GetStudios(),
		},
		Properties: &xbmc.ListItemProperties{
			TotalEpisodes: strconv.Itoa(season.EpisodeCount),
			ShowTMDBId:    strconv.Itoa(show.ID),
		},
		UniqueIDs: &xbmc.UniqueIDs{
			TMDB: strconv.Itoa(season.ID),
		},
	}
	if show.ExternalIDs != nil {
		item.Info.Code = show.ExternalIDs.IMDBId
		item.Info.IMDBNumber = show.ExternalIDs.IMDBId
	}

	if ls, err := uid.GetShowByTMDB(show.ID); ls != nil && err == nil {
		if lse := ls.GetSeason(season.Season); lse != nil {
			item.Info.DBID = lse.UIDs.Kodi
		}
	}

	if config.Get().ShowUnwatchedEpisodesNumber && item.Properties != nil {
		watchedEpisodes := season.CountWatchedEpisodesNumber(show)
		item.Properties.WatchedEpisodes = strconv.Itoa(watchedEpisodes)
		item.Properties.UnWatchedEpisodes = strconv.Itoa(season.EpisodeCount - watchedEpisodes)
	}

	season.SetArt(show, item)

	SetTrailer(&season.Entity, item)

	if show.Credits != nil && (season.Credits == nil || len(season.Credits.Cast) == 0) {
		season.Credits = show.Credits
	}
	if season.Credits != nil {
		item.CastMembers = season.Credits.GetCastMembers()
		item.Info.Director = season.Credits.GetDirectors()
		item.Info.Writer = season.Credits.GetWriters()
	}

	return item
}

func (season *Season) GetName(show *Show) string {
	return season.translated(season.Name, show.OriginalLanguage, translatedName)
}

func (season *Season) overview(show *Show) string {
	return season.translated(season.Overview, show.OriginalLanguage, translatedOverview)
}

// isPartlyAired tells that only the list of its episodes shows which ones of the season have to be counted.
func (season *Season) isPartlyAired(show *Show) bool {
	c := config.Get()
	if c.ShowUnairedEpisodes || (season.Season <= 0 && !c.ShowSeasonsSpecials) || show.IsSeasonAired(season.Season) {
		return false
	}
	if show.LastEpisodeToAir != nil && show.LastEpisodeToAir.SeasonNumber == season.Season {
		return false
	}
	// Nothing of a season that starts later has aired
	starts, err := time.Parse(time.DateOnly, season.AirDate)
	return err != nil || starts.Before(time.Now().AddDate(0, 0, 1))
}

// countedEpisodes returns numbers of the episodes that count: aired ones, or all when the settings ask for it.
func (season *Season) countedEpisodes(show *Show) (numbers []int) {
	if show == nil || (season.Season <= 0 && !config.Get().ShowSeasonsSpecials) {
		return nil
	}

	count := season.EpisodeCount
	if season.isPartlyAired(show) {
		if s := show.EnsureSeason(season.Season); s != nil && s.Episodes != nil {
			for _, episode := range s.Episodes {
				if episode != nil && episode.isAired() {
					numbers = append(numbers, episode.EpisodeNumber)
				}
			}
			return numbers
		}
	} else if !config.Get().ShowUnairedEpisodes && !show.IsSeasonAired(season.Season) {
		count = 0
		if show.LastEpisodeToAir != nil && show.LastEpisodeToAir.SeasonNumber == season.Season {
			count = show.LastEpisodeToAir.EpisodeNumber
		}
	}
	for i := range count {
		numbers = append(numbers, i+1)
	}
	return numbers
}

// CountWatchedEpisodesNumber returns number of watched episodes
func (season *Season) CountWatchedEpisodesNumber(show *Show) (watchedEpisodes int) {
	numbers := season.countedEpisodes(show)
	if len(numbers) > 0 && playcount.GetWatchedSeasonByTMDB(show.ID, season.Season) {
		return len(numbers)
	}
	for _, number := range numbers {
		if playcount.GetWatchedEpisodeByTMDB(show.ID, season.Season, number) {
			watchedEpisodes++
		}
	}
	return
}

// CountEpisodesNumber returns number of episodes
func (season *Season) CountEpisodesNumber(show *Show) int {
	return len(season.countedEpisodes(show))
}

// HasEpisode checks if episode with specific number is available in the episodes list
func (season *Season) HasEpisode(episode int) bool {
	if len(season.Episodes) <= 0 {
		return false
	}

	for _, e := range season.Episodes {
		if e != nil && e.EpisodeNumber == episode {
			return true
		}
	}
	return false
}

// GetEpisode gets episode with specific number from Episodes list
func (season *Season) GetEpisode(episode int) *Episode {
	if len(season.Episodes) <= 0 {
		return nil
	}

	for _, e := range season.Episodes {
		if e != nil && e.EpisodeNumber == episode {
			return e
		}
	}
	return nil
}

func (season *Season) GetSearchTitle(show *Show) string {
	if season.AirDate != "" {
		if dt, _ := util.AirDateWithAiredCheck(season.AirDate, time.DateOnly, config.Get().ShowEpisodesOnReleaseDay); !dt.IsZero() {
			return fmt.Sprintf("%s Season %d (%d)", show.GetName(), season.Season, dt.Year())
		}
	}

	return fmt.Sprintf("%s Season %d", show.GetName(), season.Season)
}

// GetFirstEpisodeNumber returns the episode number of the first episode in the season.
func (season *Season) GetFirstEpisodeNumber() int {
	if len(season.Episodes) == 0 || season.Episodes[0] == nil {
		return -1
	}

	return season.Episodes[0].EpisodeNumber
}

// GetShowSeasonEpisode loads a show with one of its seasons and a numbered episode, failing when any is missing.
func GetShowSeasonEpisode(showID, seasonNumber, episodeNumber int, language string) (*Show, *Season, *Episode, error) {
	if episodeNumber <= 0 {
		return nil, nil, nil, errors.New("Wrong episode number")
	}

	var show *Show
	var wg sync.WaitGroup
	wg.Go(func() { show = GetShow(showID, language) })
	season := GetSeason(showID, seasonNumber, language, true)
	wg.Wait()
	if show == nil {
		return nil, nil, nil, errors.New("Unable to find show")
	}
	if season == nil {
		return nil, nil, nil, errors.New("Unable to find season")
	}

	episode := season.GetEpisode(episodeNumber)
	if episode == nil {
		return nil, nil, nil, errors.New("Unable to find episode")
	}

	return show, season, episode, nil
}
