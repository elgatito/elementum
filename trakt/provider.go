package trakt

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util/ident"
)

// Provider adapts the trakt package to tracker.Provider.
type Provider struct{}

var _ tracker.AuthCustomizer = (*Provider)(nil)

// NewProvider returns the Trakt tracker.
func NewProvider() *Provider { return &Provider{} }

func (p *Provider) ID() string                     { return "trakt" }
func (p *Provider) Name() string                   { return "Trakt" }
func (p *Provider) MinSyncInterval() time.Duration { return time.Minute }
func (p *Provider) Authorized() bool               { return config.Get().TraktToken != "" }
func (p *Provider) Authorize() error {
	if config.Args.ConfigPath != "" && !config.KodiConnected() {
		return errors.New("Trakt device authorization needs Kodi to show the code")
	}
	return tracker.RunDeviceAuth(p, deviceFlow{})
}
func (p *Provider) StartAuth() (*tracker.DeviceCode, error) {
	return tracker.StartDeviceAuth(p, deviceFlow{})
}
func (p *Provider) Deauthorize() error { return tracker.DeauthorizeDevice(p, deviceFlow{}) }

// RefreshToken renews the token 90 minutes before its 24h expiry, see https://github.com/trakt/api-help/discussions/495
func (p *Provider) RefreshToken() error {
	return tracker.RefreshDeviceToken(p, deviceFlow{}, 90*time.Minute)
}

// AuthStrings keeps the Trakt texts Kodi users know.
func (p *Provider) AuthStrings() tracker.AuthStrings {
	return tracker.AuthStrings{Title: 30646, Steps: 30649, Authorized: 30650, Failed: 30651, Deauthorized: 30652, Reauthorize: 30576, NoName: true}
}

// AuthChanged mirrors the credentials into the Trakt* config fields read by the rest of the package.
func (p *Provider) AuthChanged(c *config.TrackerCredentials, refresh bool) {
	config.Update(func(cfg *config.Configuration) {
		cfg.TraktToken, cfg.TraktRefreshToken, cfg.TraktTokenExpiry, cfg.TraktUsername = c.Token, c.RefreshToken, c.TokenExpiry, c.Username
		cfg.TraktAuthorized = cfg.TraktAuthorized && c.Token != ""
	})
	if refresh {
		return
	}
	if c.Token != "" {
		config.Reload()
	}
}

func (p *Provider) LastActivities() (*tracker.Activities, error) {
	a, err := GetLastActivities()
	if err == ErrLocked {
		go NotifyLocked()
		return nil, tracker.ErrLocked
	} else if err != nil {
		return nil, err
	}

	ret := tracker.NewActivities()
	ret.Set(a.Movies.WatchedAt, tracker.MoviesWatched)
	ret.Set(a.Movies.CollectedAt, tracker.MoviesCollected)
	ret.Set(a.Movies.WatchlistedAt, tracker.MoviesWatchlisted)
	ret.Set(a.Movies.PausedAt, tracker.MoviesPaused)
	ret.Set(a.Movies.HiddenAt, tracker.MoviesHidden)
	ret.Set(a.Episodes.WatchedAt, tracker.EpisodesWatched)
	ret.Set(a.Episodes.CollectedAt, tracker.EpisodesCollected)
	ret.Set(a.Episodes.WatchlistedAt, tracker.EpisodesWatchlisted)
	ret.Set(a.Episodes.PausedAt, tracker.EpisodesPaused)
	ret.Set(a.Shows.WatchlistedAt, tracker.ShowsWatchlisted)
	ret.Set(a.Shows.HiddenAt, tracker.ShowsHidden)
	ret.Set(a.Seasons.WatchlistedAt, tracker.SeasonsWatchlisted)
	ret.Set(a.Seasons.HiddenAt, tracker.SeasonsHidden)
	ret.Set(a.Lists.UpdatedAt, tracker.ListsUpdated)
	return ret, nil
}

// items reads the movies or the shows of a list as tracker items.
func items(t tracker.MediaType, movies func() ([]*Movie, error), shows func() ([]*Show, error)) ([]*tracker.Item, error) {
	if t == tracker.MovieType {
		list, err := movies()
		return pick(list, movieItem), err
	}
	list, err := shows()
	return pick(list, showItem), err
}

func (p *Provider) Watchlist(t tracker.MediaType, refresh bool) ([]*tracker.Item, error) {
	return items(t, func() ([]*Movie, error) { return WatchlistMovies(refresh) }, func() ([]*Show, error) { return WatchlistShows(refresh) })
}

func (p *Provider) Collection(t tracker.MediaType, refresh bool) ([]*tracker.Item, error) {
	return items(t, func() ([]*Movie, error) { return CollectionMovies(refresh) }, func() ([]*Show, error) { return CollectionShows(refresh) })
}

func (p *Provider) ListItems(listID string, t tracker.MediaType, _ bool) ([]*tracker.Item, error) {
	user := config.Get().TraktUsername
	return items(t, func() ([]*Movie, error) { return ListItemsMovies(user, listID) }, func() ([]*Show, error) { return ListItemsShows(user, listID) })
}

func (p *Provider) Watched(t tracker.MediaType, refresh bool) ([]*tracker.WatchedItem, error) {
	if t == tracker.MovieType {
		movies, err := WatchedMovies(refresh)
		return pick(movies, func(m *WatchedMovie) *tracker.WatchedItem {
			i := movieItem(m.Movie)
			if i == nil {
				return nil
			}
			return &tracker.WatchedItem{Item: *i, Plays: m.Plays, LastWatchedAt: m.LastWatchedAt}
		}), err
	}

	shows, err := WatchedShows(refresh)
	return pick(shows, func(s *WatchedShow) *tracker.WatchedItem {
		i := showItem(s.Show)
		if i == nil {
			return nil
		}
		w := &tracker.WatchedItem{Item: *i, Plays: s.Plays, LastWatchedAt: s.LastWatchedAt}
		for _, season := range s.Seasons {
			if season == nil {
				continue
			}
			for _, e := range season.Episodes {
				if e != nil {
					w.Episodes = append(w.Episodes, tracker.WatchedEpisode{Season: season.Number, Number: e.Number, Plays: e.Plays, LastWatchedAt: e.LastWatchedAt})
				}
			}
		}
		return w
	}), err
}

func (p *Provider) Paused(t tracker.MediaType, refresh bool) ([]*tracker.PausedItem, error) {
	if t == tracker.MovieType {
		movies, err := PausedMovies(refresh)
		return pick(movies, func(m *PausedMovie) *tracker.PausedItem {
			i := movieItem(m.Movie)
			if i == nil {
				return nil
			}
			return &tracker.PausedItem{Item: *i, Progress: m.Progress, Runtime: m.Movie.Runtime * 60, PausedAt: m.PausedAt}
		}), err
	}

	episodes, err := PausedShows(refresh)
	return pick(episodes, func(e *PausedEpisode) *tracker.PausedItem {
		i := episodeItem(e.Show, e.Episode)
		if i == nil {
			return nil
		}
		return &tracker.PausedItem{Item: *i, Progress: e.Progress, Runtime: e.Episode.Runtime * 60, PausedAt: e.PausedAt}
	}), err
}

func (p *Provider) Lists() ([]*tracker.List, error) {
	lists, err := Userlists()
	if err != nil {
		return nil, err
	}
	return pick(lists, func(l *List) *tracker.List {
		if l.IDs == nil {
			return nil
		}
		return &tracker.List{ID: strconv.Itoa(l.IDs.Trakt), Name: l.Name, ItemCount: l.ItemCount, UpdatedAt: l.UpdatedAt}
	}), nil
}

// Progress returns the next episode of shows in progress. The Trakt progress menu keeps its own view;
// this makes the progress entry appear in the tracker menu.
func (p *Provider) Progress(refresh bool) ([]*tracker.Item, error) {
	shows, err := WatchedShowsProgress(refresh)
	return pick(shows, func(s *ProgressShow) *tracker.Item { return episodeItem(s.Show, s.Episode) }), err
}

func (p *Provider) Hidden(section string, refresh bool) ([]*tracker.Item, error) {
	shows, err := HiddenShows(section, refresh)
	return pick(shows, showItem), err
}

func (p *Provider) Add(loc tracker.Location, listID string, items []*tracker.Item) error {
	return writeList(loc, listID, items, "")
}

func (p *Provider) Remove(loc tracker.Location, listID string, items []*tracker.Item) error {
	return writeList(loc, listID, items, "/remove")
}

// writeList adds items to a list, or removes them with the action "/remove".
func writeList(loc tracker.Location, listID string, items []*tracker.Item, action string) error {
	var endPoint string
	switch loc {
	case tracker.LocationCollection:
		endPoint = "sync/collection"
	case tracker.LocationWatchlist:
		endPoint = "sync/watchlist"
	case tracker.LocationList:
		endPoint = fmt.Sprintf("users/%s/lists/%s/items", config.Get().TraktUsername, listID)
	default:
		return tracker.ErrUnsupported
	}
	if len(items) == 0 {
		return nil
	}

	body := map[string][]any{}
	for _, i := range items {
		media := mediaKey(i.Type)
		body[media] = append(body[media], map[string]any{"ids": tmdbRef{i.IDs.TMDB}})
	}
	return post(endPoint+action, body, nil)
}

// tmdbRef names a movie, show or episode in a request body.
type tmdbRef struct {
	TMDB int `json:"tmdb"`
}

// mediaKey is the request body key for items of type t: seasons and episodes are sent within their show.
func mediaKey(t tracker.MediaType) string {
	if t == tracker.MovieType {
		return "movies"
	}
	return "shows"
}

// watchedEntry is an item of a history request. Without seasons it is the whole movie or show, without episodes the whole season.
type watchedEntry struct {
	IDs       tmdbRef         `json:"ids"`
	WatchedAt string          `json:"watched_at,omitempty"`
	Seasons   []watchedNumber `json:"seasons,omitempty"`
}

// watchedNumber is a season or an episode. Number is always sent, as season 0 has the specials.
type watchedNumber struct {
	Number    int             `json:"number"`
	WatchedAt string          `json:"watched_at,omitempty"`
	Episodes  []watchedNumber `json:"episodes,omitempty"`
}

func newWatchedEntry(i *tracker.WatchedItem) watchedEntry {
	watchedAt := i.LastWatchedAt
	if watchedAt.IsZero() {
		watchedAt = time.Now()
	}
	at := watchedAt.UTC().Format("20060102-15:04:05.000") // without a zone, Trakt takes it as UTC

	entry := watchedEntry{IDs: tmdbRef{i.IDs.TMDB}}
	switch i.Type {
	case tracker.MovieType:
		entry.WatchedAt = at
	case tracker.SeasonType:
		entry.Seasons = []watchedNumber{{Number: i.Season, WatchedAt: at}}
	case tracker.EpisodeType:
		entry.Seasons = []watchedNumber{{Number: i.Season, Episodes: []watchedNumber{{Number: i.Episode, WatchedAt: at}}}}
	}
	return entry
}

func (p *Provider) SetWatched(items []*tracker.WatchedItem, watched bool) error {
	endPoint := "sync/history"
	if !watched {
		endPoint = "sync/history/remove"
	}

	body := map[string][]watchedEntry{}
	for _, i := range items {
		media := mediaKey(i.Type)
		body[media] = append(body[media], newWatchedEntry(i))
	}
	for _, media := range []string{"movies", "shows"} {
		if len(body[media]) == 0 {
			continue
		}
		var stats HistoryResponse
		if err := post(endPoint, map[string]any{media: body[media]}, &stats); err != nil {
			log.Warningf("Error setting the watched state: %s", err)
			return err
		}
		log.Infof("Statistics for watch state at %s for %d %s: Added: %#v, Deleted: %#v", endPoint, len(body[media]), media, stats.Added, stats.Deleted)
	}
	return nil
}

func (p *Provider) Scrobble(action tracker.ScrobbleAction, item *tracker.Item, progress float64) error {
	media, id := "movie", item.IDs.TMDB
	switch item.Type {
	case tracker.MovieType:
	case tracker.EpisodeType:
		media, id = "episode", item.EpisodeTMDB
	default:
		return tracker.ErrUnsupported
	}

	log.Noticef("%s %s: %f%%", action, media, progress)
	// 201 and 409 tell that it was already scrobbled
	return post("scrobble/"+string(action), map[string]any{
		media:         map[string]any{"ids": tmdbRef{id}},
		"progress":    progress,
		"app_version": ident.GetVersion(),
	}, nil, http.StatusCreated, http.StatusConflict)
}

func traktIDs(ids *IDs) tracker.IDs {
	return tracker.IDs{TMDB: ids.TMDB, IMDB: ids.IMDB, TVDB: ids.TVDB, Trakt: ids.Trakt, Native: strconv.Itoa(ids.Trakt)}
}

// movieItem, showItem and episodeItem return nil for an entry without ids.

func movieItem(m *Movie) *tracker.Item {
	if m == nil || m.IDs == nil {
		return nil
	}
	return &tracker.Item{Type: tracker.MovieType, IDs: traktIDs(m.IDs), Title: m.Title, Year: m.Year, UpdatedAt: m.UpdatedAt}
}

func showItem(s *Show) *tracker.Item {
	if s == nil || s.IDs == nil {
		return nil
	}
	return &tracker.Item{Type: tracker.ShowType, IDs: traktIDs(s.IDs), Title: s.Title, Year: s.Year, UpdatedAt: s.UpdatedAt}
}

func episodeItem(s *Show, e *Episode) *tracker.Item {
	i := showItem(s)
	if i == nil || e == nil {
		return nil
	}
	i.Type, i.Season, i.Episode = tracker.EpisodeType, e.Season, e.Number
	if e.IDs != nil {
		i.EpisodeTMDB = e.IDs.TMDB
	}
	return i
}

// The Kodi views show Trakt's types, so the items of the other trackers become minimal ones: the views look them up at TMDB.

func object(i *tracker.Item) Object {
	return Object{Title: i.Title, Year: i.Year, IDs: &IDs{TMDB: i.IDs.TMDB, IMDB: i.IDs.IMDB, TVDB: i.IDs.TVDB}}
}

// MoviesOf ...
func MoviesOf(items []*tracker.Item) []*Movie {
	return pick(items, func(i *tracker.Item) *Movie { return &Movie{Object: object(i)} })
}

// ShowsOf ...
func ShowsOf(items []*tracker.Item) []*Show {
	return pick(items, func(i *tracker.Item) *Show { return &Show{Object: object(i)} })
}

// ProgressOf ...
func ProgressOf(items []*tracker.Item) []*ProgressShow {
	return pick(items, func(i *tracker.Item) *ProgressShow {
		return &ProgressShow{Show: &Show{Object: object(i)}, Episode: &Episode{Season: i.Season, Number: i.Episode, IDs: &IDs{TMDB: i.EpisodeTMDB}}}
	})
}
