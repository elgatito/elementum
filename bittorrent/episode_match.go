package bittorrent

import (
	"regexp"
	"strconv"
	"strings"
)

// Digits only: the folder may say Season, Сезон, Staffel or nothing at all.
// 01 is season 1, 11 is season 11.
var numberPattern = regexp.MustCompile(`\d+`)

// matchSeasonFolderEpisode reports whether a parent directory contains the
// season number and the file name matches the episode pattern.
// The nearest directory with digits must contain exactly one run of digits.
// Multiple numbers are ambiguous, so do not fall back to a parent directory.
func matchSeasonFolderEpisode(path string, season int, episodeRE *regexp.Regexp) bool {
	if path == "" || season < 0 {
		return false
	}

	parts := strings.Split(strings.ReplaceAll(path, "\\", "/"), "/")
	if len(parts) < 2 || !episodeRE.MatchString(parts[len(parts)-1]) {
		return false
	}

	for i := len(parts) - 2; i >= 0; i-- {
		dir := parts[i]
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

func countSeasonFolderMatches(choices []*CandidateFile, season int, episodeRE *regexp.Regexp) (index, found int) {
	index = -1
	for i, choice := range choices {
		if choice != nil && matchSeasonFolderEpisode(choice.Path, season, episodeRE) {
			index = i
			found++
		}
	}
	return
}
