package bittorrent

import (
	"bufio"
	"fmt"
	"slices"
	"strings"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/proxy"
)

func getExtraTrackers() []string {
	trackers, _ := extraTrackers.Load().([]string)
	return trackers
}

// UpdateDefaultTrackers fetches extra trackers from predefined page
func UpdateDefaultTrackers() {
	trackers := []string{}
	defer func() { extraTrackers.Store(trackers) }()

	if config.Get().AddExtraTrackers == addExtraTrackersNone {
		return
	}
	// add Minimum set by default
	trackers = append(trackers, defaultTrackers...)
	if config.Get().AddExtraTrackers == addExtraTrackersMinimum {
		return
	}

	resp, err := proxy.GetAPIClient().Get(fmt.Sprintf(extraTrackersURLTemplate, addExtraTrackersMap[config.Get().AddExtraTrackers]))
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return
	}

	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		tracker := strings.TrimSpace(scanner.Text())
		if !slices.Contains(trackers, tracker) {
			trackers = append(trackers, tracker)
		}
	}
}
