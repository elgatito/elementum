package api

import (
	"fmt"
	"sync"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/xbmc"
)

// The menu is edited while other requests read it, and is there again after a restart.
func TestCustomMenu(t *testing.T) {
	db, err := database.InitCacheDB(&config.Configuration{Info: &xbmc.AddonInfo{Profile: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	m := &Menu{Name: "TestMenu"}
	var wg sync.WaitGroup
	for i := range 20 {
		item := &MenuItem{Name: "list", Link: fmt.Sprint("plugin://", i)}
		wg.Go(func() { m.Add(item); m.Add(item) })
		wg.Go(func() {
			for _, i := range m.Items() {
				_ = i.Link
			}
		})
	}
	wg.Wait()
	before := m.Items()
	for i := range 19 {
		wg.Go(func() { m.Remove(&MenuItem{Link: fmt.Sprint("plugin://", i)}) })
	}
	wg.Wait()
	if len(before) != 20 || before[0] == nil || before[19] == nil {
		t.Errorf("the list of an earlier request was changed: %v", before)
	}

	loaded := &Menu{Name: "TestMenu"}
	loaded.Load()
	for _, menu := range []*Menu{m, loaded} {
		if items := menu.Items(); len(items) != 1 || !menu.Contains("plugin://19") || menu.Contains("plugin://1") {
			t.Errorf("menu: %d items", len(items))
		}
	}
}
