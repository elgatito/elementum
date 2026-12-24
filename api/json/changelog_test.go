package jsonapi

import (
	"reflect"
	"strings"
	"testing"

	"github.com/elgatito/elementum/config"
)

func TestParseWhatsnew(t *testing.T) {
	text := "[COLOR springgreen]Elementum:[/COLOR]\n    - It is driven by community.\n\n" +
		"[B][COLOR red]0.1.2[/COLOR][/B] - 2026-12-24 \r\n    - [B][COLOR red]Big[/COLOR][/B] change [ie. this]\n    - Second\n\n" +
		"[B][COLOR red]v0.1.1-0.1.20[/COLOR][/B] - 2019-03-10\n    - Old\n[B][COLOR red]0.0.1[/COLOR][/B] - 2018-01-01\n    - Older\n"
	want := []ChangelogRelease{
		{Version: "0.1.2", Date: "2026-12-24", Changes: []string{"Big change [ie. this]", "Second"}},
		{Version: "0.1.1-0.1.20", Date: "2019-03-10", Changes: []string{"Old"}},
	}
	if got := parseWhatsnew(text, 2); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	// The real file: every release has its changes.
	all := parseWhatsnew(config.Whatsnew, 1000)
	if n := strings.Count(config.Whatsnew, "\n[B][COLOR red]"); len(all) < n-1 { // one is the introduction's title
		t.Errorf("%d releases of %d", len(all), n-1)
	}
	for _, r := range all {
		if len(r.Changes) == 0 {
			t.Errorf("no changes in %s", r.Version)
		}
	}
}
