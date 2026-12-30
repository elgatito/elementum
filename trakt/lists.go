package trakt

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/jmcvetta/napping"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util/reqapi"
)

func (l *List) Username() string {
	if l.User != nil && l.User.Ids.Slug != "" {
		return l.User.Ids.Slug
	}
	return l.User.Username
}

func (l *List) ID() int {
	return l.IDs.Trakt
}

// listURL is where a user's list is read. Trakt's own ("Official") public lists belong to no user.
func listURL(user, listID string) string {
	if user == "Trakt" {
		return "lists/" + listID
	}
	return fmt.Sprintf("users/%s/lists/%s", user, listID)
}

// listChanged reports whether a user's list was updated since its media (movies or shows) were read.
func listChanged(user, listID, media string) bool {
	store := cache.NewDBStore()
	key := fmt.Sprintf(cache.TraktListActivitiesKey, user, listID, media)
	var previous, current List
	_ = store.Get(key, &previous)

	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         listURL(user, listID),
		Header:      GetAvailableHeader(),
		Params:      napping.Params{}.AsUrlValues(),
		Result:      &current,
		Description: "user list information",
	}
	if err := req.Do(); err != nil {
		return true
	}
	_ = store.Set(key, &current, cache.TraktListActivitiesExpire)
	return previous.CreatedAt.IsZero() || current.CreatedAt.IsZero() || current.UpdatedAt.After(previous.UpdatedAt)
}

// pick returns what of finds in every entry that has it.
func pick[T, M any](entries []*T, of func(*T) *M) []*M {
	ret := make([]*M, 0, len(entries))
	for _, e := range entries {
		if e == nil {
			continue
		}
		if m := of(e); m != nil {
			ret = append(ret, m)
		}
	}
	return ret
}

func (i *ListItem) movie() *Movie        { return i.Movie }
func (i *ListItem) show() *Show          { return i.Show }
func (i *ListItem) listed() time.Time    { return i.ListedAt }
func (i *ListItem) collected() time.Time { return i.CollectedAt }

// mediaList reads all pages of a list of movies or shows. With date the latest come first, without it Trakt's order stays.
func mediaList[M any](endPoint string, limit int, refresh bool, expire time.Duration, date func(*ListItem) time.Time, media func(*ListItem) *M) ([]*M, error) {
	defer perf.ScopeTimer()()

	entries, err := PaginatedRequest[ListItem](endPoint, napping.Params{"limit": strconv.Itoa(limit), "extended": "full"}, refresh, expire)
	if date != nil {
		slices.SortFunc(entries, func(a, b *ListItem) int { return date(b).Compare(date(a)) })
	}
	return pick(entries, media), err
}

// topList reads a page of a chart of movies or shows, and the length of the chart.
func topList[M any](media, chart string, page, perPage int, of func(*ListItem) *M) (items []*M, total int, err error) {
	defer perf.ScopeTimer()()

	endPoint := media + "/" + chart
	if chart == "recommendations" {
		endPoint = chart + "/" + media
	}

	var entries []*ListItem
	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         endPoint,
		Header:      GetAvailableHeader(),
		Params:      pageParams(page, perPage),
		Result:      &entries,
		Description: "list " + media,

		Cache:       true,
		CacheExpire: cache.CacheExpireMedium,
		CacheStale:  cache.CacheStaleKeep,
		AllowStale:  true,
	}
	// These two list the movies or shows themselves, without the chart's numbers around each
	plain := chart == "popular" || chart == "recommendations"
	if plain {
		req.Result = &items
	}
	if err = req.Do(); err != nil {
		return nil, 0, err
	}
	if !plain {
		items = pick(entries, of)
	}
	return items, getPagination(req.ResponseHeader).ItemCount, nil
}

// IsMyCalendar tells the account's own calendars from those of everyone.
func IsMyCalendar(path string) bool { return strings.HasPrefix(path, "my/") }

// calendar reads a page of a calendar, and its length. A change in one of the buckets makes the cached page outdated.
func calendar[T any](path string, page int, expire time.Duration, buckets ...tracker.Bucket) (items []*T, total int, err error) {
	defer perf.ScopeTimer()()

	header := GetAvailableHeader()
	if IsMyCalendar(path) { // needs the login, also when nothing has confirmed yet that it works
		header = GetAuthenticatedHeader()
	}
	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         "calendars/" + path,
		Header:      header,
		Params:      pageParams(page, config.Get().ResultsPerPage),
		Result:      &items,
		Description: "calendar",

		Cache:            true,
		CacheExpire:      expire,
		CacheForceExpire: len(buckets) > 0 && tracker.Changed(NewProvider(), fmt.Sprintf("calendar.%s.%d", path, page), buckets...),
	}
	if err = req.Do(); err != nil {
		return nil, 0, err
	}
	return items, getPagination(req.ResponseHeader).ItemCount, nil
}

func pageParams(page, perPage int) url.Values {
	return napping.Params{"page": strconv.Itoa(page), "limit": strconv.Itoa(perPage), "extended": "full"}.AsUrlValues()
}

// Userlists ...
func Userlists() (lists []*List, err error) {
	defer perf.ScopeTimer()()

	traktUsername := config.Get().TraktUsername
	if traktUsername == "" || config.Get().TraktToken == "" || !config.Get().TraktAuthorized {
		return nil, tracker.ErrNotAuthorized
	}
	endPoint := fmt.Sprintf("users/%s/lists", traktUsername)

	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         endPoint,
		Header:      GetAvailableHeader(),
		Params:      napping.Params{}.AsUrlValues(),
		Result:      &lists,
		Description: "user list movies",
	}

	if err = req.Do(); err != nil {
		return nil, err
	}

	slices.SortFunc(lists, func(a, b *List) int {
		return cmp.Compare(a.Name, b.Name)
	})

	return lists, nil
}

// Likedlists ...
func Likedlists() (lists []*List) {
	defer perf.ScopeTimer()()

	traktUsername := config.Get().TraktUsername
	if traktUsername == "" || config.Get().TraktToken == "" {
		ui.Toast("LOCALIZE[30149]")
		return lists
	}

	inputLists := []*ListContainer{}
	req := &reqapi.Request{
		API:         reqapi.TraktAPI,
		URL:         "users/likes/lists",
		Header:      GetAvailableHeader(),
		Params:      napping.Params{}.AsUrlValues(),
		Result:      &inputLists,
		Description: "user list likes",
	}

	if err := req.Do(); err != nil {
		ui.Toast(err.Error())
		log.Error(err)
		return lists
	}

	lists = pick(inputLists, func(l *ListContainer) *List { return l.List })

	slices.SortFunc(lists, func(a, b *List) int {
		return cmp.Compare(a.Name, b.Name)
	})

	return lists
}

// TopLists ...
func TopLists(page string) (lists []*ListContainer, hasNext bool) {
	defer perf.ScopeTimer()()

	pageInt, _ := strconv.Atoi(page)

	req := &reqapi.Request{
		API:    reqapi.TraktAPI,
		URL:    "lists/popular",
		Header: GetAvailableHeader(),
		Params: napping.Params{
			"page":  page,
			"limit": strconv.Itoa(ListsPerPage),
		}.AsUrlValues(),
		Result:      &lists,
		Description: "popular lists",
	}

	if err := req.Do(); err != nil {
		ui.Toast(err.Error())
		log.Error(err)
		return lists, hasNext
	}

	p := getPagination(req.ResponseHeader)
	hasNext = p.PageCount > pageInt

	return lists, hasNext
}
