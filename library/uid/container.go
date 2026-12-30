package uid

import (
	"fmt"
	"maps"
	"sync"

	"github.com/cespare/xxhash/v2"
)

// LibraryContainer is a set of library items, by all their IDs. It is safe for concurrent use.
type LibraryContainer struct {
	mu sync.RWMutex

	// Items is exported for Library.Store and Restore only
	Items map[uint64]struct{}
}

func NewLibraryContainer() *LibraryContainer {
	return &LibraryContainer{
		Items: map[uint64]struct{}{},
	}
}

// Add adds an item: a season has its number in ids, an episode the season and its number.
func (c *LibraryContainer) Add(media MediaItemType, uids *UniqueIDs, ids ...int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, key := range itemKeys(media, uids, ids...) {
		c.Items[key] = struct{}{}
	}
}

// Remove removes an item, by the IDs that uids has.
func (c *LibraryContainer) Remove(media MediaItemType, uids *UniqueIDs, ids ...int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, key := range itemKeys(media, uids, ids...) {
		delete(c.Items, key)
	}
}

// Has reports whether any of the item's IDs is in the container.
func (c *LibraryContainer) Has(media MediaItemType, uids *UniqueIDs, ids ...int) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	for _, key := range itemKeys(media, uids, ids...) {
		if _, ok := c.Items[key]; ok {
			return true
		}
	}
	return false
}

func (c *LibraryContainer) IsEmpty() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return len(c.Items) == 0
}

// Keys returns a copy of all keys, a TMDB one is the same as playcount.Key.
func (c *LibraryContainer) Keys() map[uint64]struct{} {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return maps.Clone(c.Items)
}

// Replace puts the items of other, which must not be used anymore, in place of the current ones.
func (c *LibraryContainer) Replace(other *LibraryContainer) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.Items = other.Items
}

func itemKeys(media MediaItemType, uids *UniqueIDs, ids ...int) (keys []uint64) {
	suffix := ""
	for _, id := range ids {
		suffix += fmt.Sprintf("_%d", id)
	}
	if uids.Trakt != 0 {
		keys = append(keys, xxhash.Sum64String(fmt.Sprintf("%d_%d_%d%s", media, TraktScraper, uids.Trakt, suffix)))
	}
	if uids.TMDB != 0 {
		keys = append(keys, xxhash.Sum64String(fmt.Sprintf("%d_%d_%d%s", media, TMDBScraper, uids.TMDB, suffix)))
	}
	if uids.IMDB != "" {
		keys = append(keys, xxhash.Sum64String(fmt.Sprintf("%d_%d_%s%s", media, IMDBScraper, uids.IMDB, suffix)))
	}
	return
}

// InContainer reports whether the TMDB ID of the given type is in the container.
func InContainer(c ContainerType, t MediaItemType, tmdbID int) bool {
	return Get().GetContainer(c).Has(t, &UniqueIDs{TMDB: tmdbID})
}

// SetInContainer marks a movie or show as listed or not, until the next tracker sync refills the container.
func SetInContainer(c ContainerType, t MediaItemType, tmdbID int, listed bool) {
	container, item := Get().GetContainer(c), &UniqueIDs{TMDB: tmdbID}
	if listed {
		container.Add(t, item)
	} else {
		container.Remove(t, item)
	}
}
