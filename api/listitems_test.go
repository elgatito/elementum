package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/xbmc"
)

func setResultsPerPage(t *testing.T, n int) {
	old := config.Get().ResultsPerPage
	config.Get().ResultsPerPage = n
	t.Cleanup(func() { config.Get().ResultsPerPage = old })
}

func TestPageOf(t *testing.T) {
	setResultsPerPage(t, 2)

	all := []*int{new(int), new(int), new(int)}
	for _, c := range []struct {
		entries     []*int
		total, page int
		want        []*int
		next        bool
	}{
		{all, -1, 0, all, false},
		{all, -1, 1, all[:2], true},
		{all, -1, 2, all[2:], false},
		{all, -1, 9, nil, false},       // past the end
		{all[:2], -1, 2, nil, false},   // what was on the second page is gone
		{all[:2], 3, 1, all[:2], true}, // Trakt sent only the page
	} {
		if got, next := pageOf(c.entries, c.total, c.page); !slices.Equal(got, c.want) || next != c.next {
			t.Errorf("page %d of %d: %d entries, next %v", c.page, c.total, len(got), next)
		}
	}
}

func TestListItemsKeepOrder(t *testing.T) {
	var ids []*int
	for n := range 200 {
		ids = append(ids, &n)
	}
	ids[7] = nil
	items := listItems(ids, func(n *int) *xbmc.ListItem {
		if *n%2 == 1 {
			return nil
		}
		return &xbmc.ListItem{Info: &xbmc.ListItemInfo{Count: *n}}
	})
	if len(items) != 100 || !slices.IsSortedFunc(items, func(a, b *xbmc.ListItem) int { return a.Info.Count - b.Info.Count }) {
		t.Errorf("%d items, or out of order", len(items))
	}
}

// One entry that breaks must neither stop the program nor hide the others.
func TestListItemsSkipsBrokenEntry(t *testing.T) {
	items := listItems([]*int{new(1), nil, new(2), new(3)}, func(i *int) *xbmc.ListItem {
		if *i == 2 {
			panic("broken")
		}
		return &xbmc.ListItem{Label: fmt.Sprint(*i)}
	})
	if len(items) != 2 || items[0].Label != "1" || items[1].Label != "3" {
		t.Errorf("%d items: %v", len(items), items)
	}
}
