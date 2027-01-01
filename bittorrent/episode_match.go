package bittorrent

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tvdb"
)

// episodeMatcher is an expression that ends with an episode number. A pack can have a thousand files for each of its
// episodes: names without the number are skipped first, and the expression is only made when one has it.
type episodeMatcher struct {
	number string
	re     func() *regexp.Regexp
}

// newEpisodeMatcher takes the numbers of the pattern, the one of the episode is the last.
func newEpisodeMatcher(pattern string, numbers ...any) episodeMatcher {
	return episodeMatcher{
		number: fmt.Sprint(numbers[len(numbers)-1]),
		re:     sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(fmt.Sprintf(pattern, numbers...)) }),
	}
}

func (m episodeMatcher) MatchString(name string) bool {
	for i := 0; ; i++ {
		found := strings.Index(name[i:], m.number)
		if found < 0 {
			return false
		}
		i += found
		// The patterns want something that is no digit after the number
		if end := i + len(m.number); end < len(name) && (name[end] < '0' || name[end] > '9') {
			return m.re().MatchString(name)
		}
	}
}

func (m episodeMatcher) matchFile(c *CandidateFile) bool { return m.MatchString(c.Filename) }

// lastMatch returns the last file that matches, -1 if none does, and how many do.
func lastMatch(choices []*CandidateFile, matches func(*CandidateFile) bool) (index, found int) {
	index = -1
	for i, choice := range choices {
		if matches(choice) {
			index = i
			found++
		}
	}
	return
}

// eachMatchedEpisode calls f with each episode of the wanted seasons that exactly one of the files has.
func eachMatchedEpisode(p *PlayerParams, choices []*CandidateFile, wanted func(season int) bool, f func(episode *tmdb.Episode, index int)) {
	language := config.Get().Language
	show := tmdb.GetShow(p.ShowID, language)
	if show == nil {
		return
	}

	var tvdbShow *tvdb.Show
	// If show is Anime, we will need Tvdb Show entry for getting absolute numbers for episodes
	if show.IsAnime() {
		tvdbShow, _ = tvdb.GetShow(show.ExternalIDs.TVDB(), language)
	}
	isSingleSeason := show.CountRealSeasons() == 1

	for _, season := range show.Seasons {
		if season == nil || season.EpisodeCount == 0 || !wanted(season.Season) {
			continue
		}
		tmdbSeason := tmdb.GetSeason(p.ShowID, season.Season, language, false)
		if tmdbSeason == nil {
			continue
		}
		for _, episode := range tmdbSeason.Episodes {
			if episode == nil {
				continue
			}
			if index, found := MatchEpisodeFilename(season.Season, episode.EpisodeNumber, isSingleSeason, p.Season, show, episode, tvdbShow, choices); found == 1 {
				f(episode, index)
			}
		}
	}
}

// MatchEpisodeFilename returns the last file of an episode, -1 if there is none, and how many it has.
func MatchEpisodeFilename(s, e int, isSingleSeason bool, activeSeason int, show *tmdb.Show, episode *tmdb.Episode, tvdbShow *tvdb.Show, choices []*CandidateFile) (index, found int) {
	byNumber := newEpisodeMatcher(singleEpisodeMatchRegex, e)

	index, found = lastMatch(choices, newEpisodeMatcher(episodeMatchRegex, s, e).matchFile)
	if found == 0 { // A season folder can distinguish identical episode numbers across seasons.
		index, found = lastMatch(choices, func(c *CandidateFile) bool { return matchSeasonFolderEpisode(c.Path, s, byNumber) })
	}
	if found == 0 && isSingleSeason {
		index, found = lastMatch(choices, byNumber.matchFile)
	}
	if found == 0 && show.IsAnime() {
		if an, _ := show.ShowInfoWithTVDBShow(episode, tvdbShow); an != 0 {
			index, found = lastMatch(choices, newEpisodeMatcher(singleEpisodeMatchRegex, an).matchFile)
		}
	}
	if found == 0 && activeSeason == s {
		index, found = lastMatch(choices, byNumber.matchFile)
	}
	return
}

// Digits only: the folder may say Season, Сезон, Staffel or nothing at all.
// 01 is season 1, 11 is season 11.
var numberPattern = regexp.MustCompile(`\d+`)

// matchSeasonFolderEpisode reports whether a parent directory contains the
// season number and the file name matches the episode pattern.
// The nearest directory with digits must contain exactly one run of digits.
// Multiple numbers are ambiguous, so do not fall back to a parent directory.
func matchSeasonFolderEpisode(path string, season int, episode episodeMatcher) bool {
	slash := strings.LastIndexAny(path, `/\`)
	if slash < 0 || season < 0 || !episode.MatchString(path[slash+1:]) {
		return false
	}

	for _, dir := range slices.Backward(strings.Split(strings.ReplaceAll(path[:slash], `\`, "/"), "/")) {
		if dir == "" || dir == "." {
			continue
		}
		numbers := numberPattern.FindAllString(dir, 2)
		if len(numbers) == 0 {
			continue
		}
		if len(numbers) > 1 {
			return false
		}
		number, err := strconv.Atoi(numbers[0])
		return err == nil && number == season
	}

	return false
}
