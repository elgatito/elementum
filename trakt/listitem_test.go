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

	for firstAired, want := range map[string]string{"2026-12-18T02:00:00.000Z": "2026-12-18", "": ""} {
		show := &Show{Object: Object{Title: "Show", Year: 2026, IDs: &IDs{}}, FirstAired: firstAired}
		if info := show.ToListItem().Info; info.Date != want || info.Premiered != want || info.Aired != want {
			t.Errorf("show aired %q: date %q, premiered %q, aired %q", firstAired, info.Date, info.Premiered, info.Aired)
		}
	}
}
