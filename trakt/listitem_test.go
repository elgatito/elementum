package trakt

import (
	"testing"

	"github.com/elgatito/elementum/config"
)

// Kodi sorts a list by "date", so an item without it ends up in the order of its title.
func TestListItemDates(t *testing.T) {
	cfg := config.Get()
	old := cfg.ForceUseTrakt
	cfg.ForceUseTrakt = true
	t.Cleanup(func() { cfg.ForceUseTrakt = old })

	movie := &Movie{Object: Object{Title: "Movie", Year: 2026, IDs: &IDs{}}, Released: "2026-12-18"}
	if info := movie.ToListItem().Info; info.Date != "2026-12-18" || info.Premiered != "2026-12-18" {
		t.Errorf("movie: date %q, premiered %q", info.Date, info.Premiered)
	}

	for _, c := range []struct {
		firstAired, zone, want string
		year                   int
	}{
		{"2027-01-01T02:00:00.000Z", "", "2027-01-01", 2027},
		{"2027-01-01T02:00:00.000Z", "America/New_York", "2026-12-31", 2026}, // still the evening before there
		{"2026-12-31T16:00:00.000Z", "Asia/Seoul", "2027-01-01", 2027},
		{"2027-01-01T02:00:00.000Z", "Nowhere/Land", "2027-01-01", 2027},
		{"", "America/New_York", "", 0},
	} {
		show := &Show{Object: Object{Title: "Show", Year: 2026, IDs: &IDs{}}, FirstAired: c.firstAired, Airs: &Airs{Timezone: c.zone}}
		if info := show.ToListItem().Info; info.Date != c.want || info.Premiered != c.want || info.Aired != c.want {
			t.Errorf("show %+v: date %q, premiered %q, aired %q", c, info.Date, info.Premiered, info.Aired)
		}
		episode := &Episode{Title: "Episode", Season: 1, Number: 1, FirstAired: c.firstAired, IDs: &IDs{}}
		if info := episode.ToListItem(show).Info; info.Date != c.want || info.Aired != c.want || info.Year != c.year {
			t.Errorf("episode %+v: date %q, aired %q, year %d", c, info.Date, info.Aired, info.Year)
		}
	}
}
