package tracker

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/database"
)

// StateExpire is how long activities and list snapshots are kept as diff base.
const StateExpire = 30 * 24 * time.Hour

func cacheKey(p Provider, parts ...any) string {
	return fmt.Sprintf("com.tracker.%s.", p.ID()) + fmt.Sprint(parts...)
}

// ClearState drops every activity snapshot and list snapshot of a tracker, forcing a full sync.
func ClearState(id string) {
	database.GetCache().DeleteWithPrefix(database.CommonBucket, []byte(fmt.Sprintf("com.tracker.%s.", id)))
}

// ActivityState compares the current activities of a tracker with the ones saved by the last successful sync.
type ActivityState struct {
	key      string
	Previous *Activities
	Current  *Activities
}

// A page shows several lists at once, and each asks whether it changed: they share one answer.
var activityCalls singleflight.Group

// GetActivities reads the current activities of p. A non-empty source saves them right away,
// an empty source (the library sync) saves them only through Save, after the sync succeeded.
func GetActivities(p Provider, source string) (*ActivityState, error) {
	s := &ActivityState{
		key:      cacheKey(p, "activities.", source),
		Previous: NewActivities(),
	}
	_ = cache.NewDBStore().Get(s.key, s.Previous)

	current, err, _ := activityCalls.Do(p.ID(), func() (any, error) { return p.LastActivities() })
	s.Current, _ = current.(*Activities)
	if err == nil && source != "" {
		err = s.Save()
	}
	return s, err
}

// Save stores the current activities as the base for the next comparison.
func (s *ActivityState) Save() error {
	if s.Current == nil || (s.HasPrevious() && maps.EqualFunc(s.Current.Buckets, s.Previous.Buckets, time.Time.Equal)) {
		return nil // each opened page asks for it
	}
	return cache.NewDBStore().Set(s.key, s.Current, StateExpire)
}

// HasPrevious reports whether a previous sync stored activities.
func (s *ActivityState) HasPrevious() bool {
	return s.Previous != nil && len(s.Previous.Buckets) > 0
}

// Changed reports whether bucket b moved since the last sync. Unknown state counts as changed.
func (s *ActivityState) Changed(b Bucket) bool {
	if !s.HasPrevious() || s.Current == nil {
		return true
	}
	return s.Current.Buckets[b].After(s.Previous.Buckets[b])
}

// ProgressView is the source of everything that reads the progress of shows: what one has read again is new for the others.
const ProgressView = "view.progress"

// Changed reports whether one of the buckets of p moved since source asked before. Unknown state counts as changed.
func Changed(p Provider, source string, buckets ...Bucket) bool {
	activities, err := GetActivities(p, source)
	return err != nil || slices.ContainsFunc(buckets, activities.Changed)
}

// Any reports whether any bucket moved since the last sync.
func (s *ActivityState) Any() bool {
	if !s.HasPrevious() || s.Current == nil {
		return true
	}
	for b := range s.Current.Buckets {
		if s.Changed(b) {
			return true
		}
	}
	return false
}

// ListKind selects which list FetchList reads.
type ListKind string

const (
	KindWatchlist  ListKind = "watchlist"
	KindCollection ListKind = "collection"
	KindList       ListKind = "list"
)

// readList reads one list kind from the provider; ErrUnsupported when it lacks the kind.
func readList(p Provider, kind ListKind, listID string, t MediaType, refresh bool) ([]*Item, error) {
	switch kind {
	case KindWatchlist:
		return p.Watchlist(t, refresh)
	case KindCollection:
		if c, ok := p.(Collector); ok {
			return c.Collection(t, refresh)
		}
	case KindList:
		if l, ok := p.(ListReader); ok {
			return l.ListItems(listID, t, refresh)
		}
	default:
		return nil, fmt.Errorf("unknown list kind %q", kind)
	}
	return nil, ErrUnsupported
}

// FetchList returns the list as SaveList stored it and the current one.
// Callers must not diff against a failed fetch.
func FetchList(p Provider, kind ListKind, listID string, t MediaType, refresh bool) (prev, cur []*Item, err error) {
	_ = cache.NewDBStore().Get(snapshotKey(p, kind, listID, t), &prev)
	cur, err = readList(p, kind, listID, t, refresh)
	return
}

// SaveList stores the items of a list that are dealt with, as the base for the next comparison. The others are new again.
func SaveList(p Provider, kind ListKind, listID string, t MediaType, items []*Item) error {
	return cache.NewDBStore().Set(snapshotKey(p, kind, listID, t), items, StateExpire)
}

func snapshotKey(p Provider, kind ListKind, listID string, t MediaType) string {
	return cacheKey(p, "snapshot.", kind, ".", listID, ".", int(t))
}

// ViewItems reads a watchlist, collection or user list for display. It refreshes the list when bucket moved
// since its last view. When p lacks the kind it returns no items and the activities error, if any.
// It does not touch the snapshot of FetchList, so it never moves the library sync's diff base.
func ViewItems(p Provider, kind ListKind, listID string, t MediaType, bucket Bucket) (items []*Item, err error) {
	activities, err := GetActivities(p, fmt.Sprintf("view.%s.%s.%d", kind, listID, t))
	refresh := err != nil || activities.Changed(bucket)

	if got, rerr := readList(p, kind, listID, t, refresh); rerr != ErrUnsupported {
		items, err = got, rerr
	}
	return
}
