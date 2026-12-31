package tmdb

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/missinggo/perf"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library/playcount"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"
)

// GetEpisode ...
func GetEpisode(showID int, seasonNumber int, episodeNumber int, language string) *Episode {
	return getEpisode(showID, seasonNumber, episodeNumber, language, false)
}

// ListedEpisode is GetEpisode for an item of a list: an expired episode is returned at once and refreshed in the background.
func ListedEpisode(showID int, seasonNumber int, episodeNumber int, language string) *Episode {
	return getEpisode(showID, seasonNumber, episodeNumber, language, true)
}

// ListedEpisodeWithShow gets an item of a list with its show and season. The season has all its episodes: only one without
// a name or an overview is asked for, to get them in another language.
func ListedEpisodeWithShow(showID int, seasonNumber int, episodeNumber int, language string) (show *Show, season *Season, episode *Episode) {
	var wg sync.WaitGroup
	wg.Go(func() {
		if show = ListedShow(showID, language); show != nil {
			show.artSource()
		}
	})
	if season = ListedSeason(showID, seasonNumber, language); season != nil {
		episode = season.GetEpisode(episodeNumber)
	}
	if episode == nil || episode.Name == "" || episode.Overview == "" {
		episode = cmp.Or(ListedEpisode(showID, seasonNumber, episodeNumber, language), episode)
	}
	wg.Wait()
	return
}

func getEpisode(showID int, seasonNumber int, episodeNumber int, language string, stale bool) *Episode {
	defer perf.ScopeTimer()()

	return details[Episode](fmt.Sprintf("/tv/%d/season/%d/episode/%d", showID, seasonNumber, episodeNumber), "episode", language, "", stale)
}

// ToListItems ...
func (episodes EpisodeList) ToListItems(show *Show, season *Season) []*xbmc.ListItem {
	defer perf.ScopeTimer()()

	items := make([]*xbmc.ListItem, 0, len(episodes))
	if len(episodes) == 0 {
		return items
	}

	for _, episode := range episodes {
		if episode == nil {
			continue
		}

		if !config.Get().ShowUnairedEpisodes && !episode.isAired() {
			continue
		}

		item := episode.ToListItem(show, season)

		items = append(items, item)
	}
	return items
}

func (episode *Episode) isAired() bool {
	if episode.AirDate == "" {
		return false
	}
	_, isAired := util.AirDateWithAiredCheck(episode.AirDate, time.DateOnly, config.Get().ShowEpisodesOnReleaseDay)
	return isAired
}

// SetArt sets artworks for episode
func (episode *Episode) SetArt(show *Show, season *Season, item *xbmc.ListItem) {
	if item.Art == nil {
		item.Art = &xbmc.ListItemArt{}
	}

	// Episode only have Still aka Thumbnail, thus we take other artworks from the season/show
	if season != nil {
		season.SetArt(show, item)
	}

	quality := GetImageQualities().Thumbnail
	if still := ImageURL(episode.StillPath, quality); still != "" {
		item.Art.Thumbnail = still

		// Last resort: if show and season does not have Poster/FanArt - we use Still
		item.Art.Poster = cmp.Or(item.Art.Poster, still)
		item.Art.FanArt = cmp.Or(item.Art.FanArt, still)
	}
	if episode.Images != nil && len(episode.Images.Stills) > 0 {
		if item.Art.AvailableArtworks == nil {
			item.Art.AvailableArtworks = &xbmc.Artworks{}
		}
		stills := &gallery{}
		for _, i := range episode.Images.Stills {
			stills.add(i.FilePath, 0)
		}
		item.Art.AvailableArtworks.Thumbnail = stills.urls(quality)
	}

	item.Thumbnail = item.Art.Thumbnail
}

// ToListItem ...
func (episode *Episode) ToListItem(show *Show, season *Season) *xbmc.ListItem {
	defer perf.ScopeTimer()()

	year, _ := strconv.Atoi(strings.Split(episode.AirDate, "-")[0])

	episodeLabel := episode.GetName(show)
	if config.Get().AddEpisodeNumbers {
		episodeLabel = fmt.Sprintf("%dx%02d %s", episode.SeasonNumber, episode.EpisodeNumber, episode.GetName(show))
	}

	runtime := episode.Runtime * 60
	if runtime == 0 && len(show.EpisodeRunTime) > 0 {
		runtime = show.EpisodeRunTime[len(show.EpisodeRunTime)-1] * 60
	}

	item := &xbmc.ListItem{
		Label:  episodeLabel,
		Label2: fmt.Sprintf("%f", episode.VoteAverage),
		Info: &xbmc.ListItemInfo{
			Year:          year,
			Date:          episode.AirDate,
			Aired:         episode.AirDate,
			Count:         rand.Int(),
			Title:         episodeLabel,
			OriginalTitle: episode.GetName(show),
			Season:        episode.SeasonNumber,
			Episode:       episode.EpisodeNumber,
			TVShowTitle:   show.GetName(),
			Plot:          episode.overview(show),
			PlotOutline:   episode.overview(show),
			Rating:        episode.VoteAverage,
			Votes:         strconv.Itoa(episode.VoteCount),
			Duration:      runtime,
			PlayCount:     playcount.GetWatchedEpisodeByTMDB(show.ID, episode.SeasonNumber, episode.EpisodeNumber).Int(),
			MPAA:          show.mpaa(),
			DBTYPE:        "episode",
			Mediatype:     "episode",
			Genre:         show.GetGenres(),
			Studio:        show.GetStudios(),
			Country:       show.GetCountries(),
		},
		UniqueIDs: &xbmc.UniqueIDs{
			TMDB: strconv.Itoa(episode.ID),
		},
		Properties: &xbmc.ListItemProperties{
			ShowTMDBId: strconv.Itoa(show.ID),
		},
	}
	if show.ExternalIDs != nil {
		item.Info.Code = show.ExternalIDs.IMDBId
		item.Info.IMDBNumber = show.ExternalIDs.IMDBId
	}

	var resume *uid.Resume
	if ls, err := uid.GetShowByTMDB(show.ID); ls != nil && err == nil {
		if le := ls.GetEpisode(episode.SeasonNumber, episode.EpisodeNumber); le != nil {
			item.Info.DBID = le.UIDs.Kodi
			resume = le.Resume
		}
	}
	uid.EpisodeResumeOrTracker(resume, show.ID, episode.SeasonNumber, episode.EpisodeNumber, item.Info.Duration).SetProperties(item.Properties)

	episode.SetArt(show, season, item)

	SetTrailer(&episode.Entity, item)

	if season != nil && episode.Credits == nil && season.Credits != nil {
		episode.Credits = season.Credits
	}
	if episode.Credits == nil && show.Credits != nil {
		episode.Credits = show.Credits
	}
	if episode.Credits != nil {
		item.CastMembers = episode.Credits.GetCastMembers()
		item.Info.Director = episode.Credits.GetDirectors()
		item.Info.Writer = episode.Credits.GetWriters()
	}

	return item
}

func (episode *Episode) GetSearchTitle(show *Show) string {
	if episode.AirDate != "" {
		if dt, _ := util.AirDateWithAiredCheck(episode.AirDate, time.DateOnly, config.Get().ShowEpisodesOnReleaseDay); !dt.IsZero() {
			return fmt.Sprintf("%s S%02dE%02d (%d)", show.GetName(), episode.SeasonNumber, episode.EpisodeNumber, dt.Year())
		}
	}

	return fmt.Sprintf("%s S%02dE%02d", show.GetName(), episode.SeasonNumber, episode.EpisodeNumber)
}

func (episode *Episode) GetName(show *Show) string {
	return episode.translated(episode.Name, show.OriginalLanguage, translatedName)
}

func (episode *Episode) overview(show *Show) string {
	return episode.translated(episode.Overview, show.OriginalLanguage, translatedOverview)
}

func (episode *Episode) GetLowestAirDate(airDate string, airDateFormat string) (newAirDate string, newAirDateFormat string) {
	newAirDate = episode.AirDate
	newAirDateFormat = time.DateOnly

	if config.Get().TraktUseLowestReleaseDate {
		airDateParsed, err1 := time.Parse(airDateFormat, airDate)
		tmdbAirDateParsed, err2 := time.Parse(time.DateOnly, episode.AirDate)
		if err1 == nil && err2 == nil && airDateParsed.Before(tmdbAirDateParsed) {
			newAirDate = airDate
			newAirDateFormat = airDateFormat
		}
	}

	return
}
