package library

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	strmID = regexp.MustCompile(`/(?:movie|show)/play/(\d+)`)

	addedMu sync.Mutex
	added   = map[string]addedItem{} // by the item's directory
)

type addedItem struct {
	id int
	at time.Time
}

// AddedDates returns when the movies (MovieType) or shows (ShowType) were added to the library, by TMDB id: the
// date of the item's first .strm file, which Elementum writes once. An item without files has no date.
// shortcut: an item removed and added again keeps its old date until a restart; store the date in LibraryItem if that matters.
func AddedDates(mediaType int) map[int]time.Time {
	root := MoviesLibraryPath()
	if mediaType == ShowType {
		root = ShowsLibraryPath()
	}
	addedMu.Lock()
	defer addedMu.Unlock()

	dirs, _ := os.ReadDir(root)
	found := make([]addedItem, len(dirs))
	limit := make(chan struct{}, 16) // the library can be on a slow or network disk
	var wg sync.WaitGroup
	for n, d := range dirs {
		dir := filepath.Join(root, d.Name())
		if item, ok := added[dir]; ok || !d.IsDir() {
			found[n] = item
			continue
		}
		wg.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			found[n] = readAdded(dir)
		})
	}
	wg.Wait()

	dates := make(map[int]time.Time, len(dirs))
	for n, item := range found {
		if item.id == 0 {
			continue
		}
		added[filepath.Join(root, dirs[n].Name())] = item
		if at, ok := dates[item.id]; !ok || item.at.Before(at) {
			dates[item.id] = item.at
		}
	}
	return dates
}

// readAdded reads the id and date of the first .strm file in dir, for a show its first episode's.
func readAdded(dir string) (item addedItem) {
	files, _ := os.ReadDir(dir) // sorted by name
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".strm") {
			continue
		}
		link, err := os.ReadFile(filepath.Join(dir, f.Name()))
		info, statErr := f.Info()
		if m := strmID.FindSubmatch(link); err == nil && statErr == nil && m != nil {
			item.id, _ = strconv.Atoi(string(m[1]))
			item.at = info.ModTime()
		}
		return
	}
	return
}
