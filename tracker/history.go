package tracker

import "time"

// ByType splits items into the movies and shows arrays of a request body. Seasons and episodes are sent within their show.
func ByType[T any](items []*Item, conv func(*Item) T) map[string][]T {
	ret := map[string][]T{}
	for _, i := range items {
		key := "shows"
		if i.Type == MovieType {
			key = "movies"
		}
		ret[key] = append(ret[key], conv(i))
	}
	return ret
}

// HistoryEntry is an item of a history request, with the ids as the tracker wants them. Without seasons it is the whole
// movie or show, without episodes the whole season.
type HistoryEntry[ID any] struct {
	IDs       ID              `json:"ids"`
	WatchedAt string          `json:"watched_at,omitempty"`
	Seasons   []HistoryNumber `json:"seasons,omitempty"`
}

// HistoryNumber is a season or an episode. Number is always sent, as season 0 has the specials.
type HistoryNumber struct {
	Number    int             `json:"number"`
	WatchedAt string          `json:"watched_at,omitempty"`
	Episodes  []HistoryNumber `json:"episodes,omitempty"`
}

// HistoryBody is the request body for watched items, episodes are grouped under their show and season.
// Items have a date only when it is known, so sending a library again never creates duplicate plays.
func HistoryBody[ID any](items []*WatchedItem, ids func(IDs) ID) map[string][]*HistoryEntry[ID] {
	date := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}

	body := map[string][]*HistoryEntry[ID]{}
	shows := map[string]*HistoryEntry[ID]{}
	for _, i := range items {
		if i.Type == MovieType {
			body["movies"] = append(body["movies"], &HistoryEntry[ID]{IDs: ids(i.IDs), WatchedAt: date(i.LastWatchedAt)})
			continue
		}

		key := (&Item{Type: ShowType, IDs: i.IDs}).Key()
		show, ok := shows[key]
		if !ok {
			show = &HistoryEntry[ID]{IDs: ids(i.IDs)}
			shows[key] = show
			body["shows"] = append(body["shows"], show)
		}
		switch i.Type {
		case ShowType:
			show.WatchedAt = date(i.LastWatchedAt)
		case SeasonType:
			show.Seasons = append(show.Seasons, HistoryNumber{Number: i.Season})
		case EpisodeType:
			ep := HistoryNumber{Number: i.Episode, WatchedAt: date(i.LastWatchedAt)}
			found := false
			for n := range show.Seasons {
				if show.Seasons[n].Number == i.Season && len(show.Seasons[n].Episodes) > 0 {
					show.Seasons[n].Episodes = append(show.Seasons[n].Episodes, ep)
					found = true
					break
				}
			}
			if !found {
				show.Seasons = append(show.Seasons, HistoryNumber{Number: i.Season, Episodes: []HistoryNumber{ep}})
			}
		}
	}
	return body
}
