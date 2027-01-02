package library

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/anacrolix/sync"
	"github.com/asdine/storm/v3"
	"github.com/asdine/storm/v3/q"
	"github.com/op/go-logging"
	bolt "go.etcd.io/bbolt"

	"github.com/elgatito/elementum/cache"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/event"
	"github.com/elgatito/elementum/xbmc"
)

const (
	// MovieType ...
	MovieType = iota
	// ShowType ...
	ShowType
	// SeasonType ...
	SeasonType
	// EpisodeType ...
	EpisodeType
)

const (
	// StateDeleted ...
	StateDeleted = iota
	// StateActive ...
	StateActive
)

const (
	// ActionUpdate ...
	ActionUpdate = iota
	// ActionSafeDelete ...
	ActionSafeDelete
)

var (
	ItemTypes = []string{
		"Movie",
		"Show",
		"Season",
		"Episode",
	}
)

var (
	closer = event.Event{}

	log = logging.MustGetLogger("library")

	cacheStore *cache.DBStore

	initialized  atomic.Bool
	isJobStarted atomic.Bool // by startPending

	resolveRegexp = regexp.MustCompile(`^plugin://plugin.video.elementum.*?(\d+)(\W|$)`)

	pendingShows  = map[int]bool{} // to be read again from Kodi, by their Kodi ID
	pendingMovies = map[int]bool{}

	lock = sync.Mutex{}

	ErrVideoRemoved    = errors.New("Video is marked as removed")
	ErrLibraryReadOnly = errors.New("Library is in readonly mode")
	ErrUnknown         = errors.New("Not found on TMDB")
	ErrDuplicate       = errors.New("Already in the Kodi library")
	ErrNoFiles         = errors.New("LOCALIZE[30282]")
)

// InitDB ...
func InitDB() {
	cacheStore = cache.NewDBStore()

	states.mu.Lock()
	defer states.mu.Unlock()
	states.load()
}

// Init makes preparations on program start
func Init() {
	kodiInitDone.Store(false) // shared-library mode can start again in the same process
	InitDB()

	RequestJellyfinSync()
	go jellyfinWatchedLoop()

	InitKodi()
}

var kodiInitDone atomic.Bool

// InitKodi runs the Kodi-dependent part of Init once; it is a no-op without a local Kodi,
// so it can be called again when Kodi shows up later.
func InitKodi() {
	xbmcHost, _ := xbmc.GetLocalXBMCHost()
	if xbmcHost == nil || !kodiInitDone.CompareAndSwap(false, true) {
		return
	}

	if !waitForPaths(time.Minute) {
		return
	}

	// Restoring UID library state
	uid.Get().Restore()

	go func() {
		defer util.LogPanic("Could not load the library")
		defer initialized.Store(true)

		// Give time to Kodi to start its JSON-RPC service
		time.Sleep(5 * time.Second)

		// After re-configure check Trakt authorization
		if config.Get().TraktToken != "" && !config.Get().TraktAuthorized {
			trakt.GetLastActivities()
		}

		RefreshLocal()
		Refresh()
	}()

	updateDelay := config.Get().UpdateDelay
	if updateDelay > 0 {
		if updateDelay < 5 {
			// Give time to Elementum to update its cache of libraryMovies, libraryShows and libraryEpisodes
			updateDelay = 5
		}
		go func() {
			select {
			case <-closer.C():
			case <-time.After(time.Duration(updateDelay) * time.Second):
				PlanTrackerUpdate()
				PlanKodiShowsUpdate()
			}
		}()
	}

	// Not in the loop below, as an unreachable Kodi can hold the request up
	go func() {
		ticker := time.NewTicker(kodiScanCheckInterval)
		defer ticker.Stop()
		closing := closer.C()
		for {
			select {
			case <-ticker.C:
				checkKodiScan()
			case <-closing:
				return
			}
		}
	}()

	updateFrequency := max(1, config.Get().UpdateFrequency)
	traktFrequency := max(1, config.Get().TraktSyncFrequencyMin)

	updateTicker := time.NewTicker(time.Duration(updateFrequency) * time.Hour)
	traktSyncTicker := time.NewTicker(time.Duration(traktFrequency) * time.Minute)
	watcherTicker := time.NewTicker(1 * time.Second)

	defer updateTicker.Stop()
	defer traktSyncTicker.Stop()
	defer watcherTicker.Stop()

	closing := closer.C()

	for {
		select {
		case <-watcherTicker.C:
			startPending(xbmcHost)
		case <-updateTicker.C:
			if config.Get().UpdateFrequency > 0 && config.Get().LibraryEnabled && config.Get().LibrarySyncEnabled {
				// Waits for the end of playback, if synchronization is disabled during it
				PlanKodiShowsUpdate()
			}
		case <-traktSyncTicker.C:
			PlanTrackerUpdate()
		case <-closing:
			return
		}
	}
}

// startPending starts the next planned job, if there is none at work. A job counts as running only once Kodi has told whether
// it plays something: with a slow one the same job was started each second, and all of them read the whole library.
func startPending(xbmcHost *xbmc.XBMCHost) {
	l := uid.Get()
	if !initialized.Load() || !l.Pending.IsAny() || l.Running.IsAny() || !isJobStarted.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer util.LogPanic("A job of the library failed") // else the same data ends the program after each start
		defer isJobStarted.Store(false)
		switch {
		case l.Pending.IsKodi.Load():
			RefreshKodi()
		case l.Pending.IsTracker.Load():
			RefreshTracker()
		case l.Pending.IsOverall.Load() && isSyncEnabled(): // before those below, which it includes
			Refresh()
		case l.Pending.IsMovies.Load():
			RefreshMovies()
		case l.Pending.IsMovie.Load():
			refreshPendingMovies()
		case l.Pending.IsShows.Load():
			RefreshShows()
		case l.Pending.IsEpisodes.Load():
			RefreshEpisodes()
		case l.Pending.IsKodiShows.Load():
			updateLibraryShows(xbmcHost)
		}
	}()
}

// Path returns the folder for the .strm files of the movies or shows.
func Path(mediaType int) string {
	if mediaType == MovieType {
		return filepath.Join(config.Get().LibraryPath, "Movies")
	}
	return filepath.Join(config.Get().LibraryPath, "Shows")
}

// Library updates
func updateLibraryShows(xbmcHost *xbmc.XBMCHost) error {
	l := uid.Get()
	if !config.Get().LibraryEnabled || config.Get().LibraryReadOnly {
		l.Pending.IsKodiShows.Store(false)
		l.Running.IsKodiShows.Store(false)
		return nil
	} else if !canReadKodi(xbmcHost) || !l.Running.IsKodiShows.CompareAndSwap(false, true) {
		return nil
	}

	l.Pending.IsKodiShows.Store(false)

	defer func() {
		l.Running.IsKodiShows.Store(false)
	}()

	if err := checkPath(ShowType); err != nil {
		return err
	}

	begin := time.Now()

	var lis []database.LibraryItem
	if err := database.GetStormDB().Select(q.Eq("MediaType", ShowType), q.Eq("State", StateActive)).Find(&lis); err != nil && err != storm.ErrNotFound {
		log.Infof("Could not get list of library items: %s", err)
	}

	forEach(lis, func(i database.LibraryItem) {
		if closer.IsSet() || i.ID == 0 || i.ShowID == 0 {
			return
		}
		if err := writeShowStrm(i.ShowID, false); err != nil {
			log.Errorf("Error updating show: %s", err)
		}
	})
	if closer.IsSet() {
		return nil
	}

	log.Infof("Library updated in %s", time.Since(begin))
	PlanKodiUpdate()
	return nil
}

// Path checks
func checkLibraryPath() error {
	libraryPath := config.Get().LibraryPath
	if libraryPath == "" || libraryPath == "." {
		log.Warningf("Library path is not initialized")
		return errors.New("LOCALIZE[30220]")
	}
	if info, err := os.Stat(libraryPath); err != nil {
		log.Warningf("Library path is invalid: %s", err)
		return errors.New("Invalid library path")
	} else if !info.IsDir() {
		log.Warningf("Library path is not a directory")
		return errors.New("Library path is not a directory")
	}
	return nil
}

// checkPath makes the folder of the movies or shows, if the library is there.
func checkPath(mediaType int) error {
	if err := checkLibraryPath(); err != nil {
		return err
	}
	return makeDir(Path(mediaType), false)
}

// makeDir makes a folder that is not there. With force one that is there gets a new time, for Kodi to scan it.
func makeDir(path string, force bool) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(path, 0755); err != nil {
			log.Error(err)
			return err
		}
	} else if force {
		now := time.Now()
		os.Chtimes(path, now, now)
	}
	return nil
}

// waitForPaths returns when the folders of the library are there: a drive can be mounted after Elementum has started.
// It returns false if Elementum is closed before.
func waitForPaths(retry time.Duration) bool {
	for isFirst := true; ; isFirst = false {
		err := checkPath(MovieType)
		if err == nil {
			err = checkPath(ShowType)
		}
		if err == nil {
			return true
		}
		if isFirst {
			ui.Toast(err.Error())
		}
		select {
		case <-closer.C():
			return false
		case <-time.After(retry):
		}
	}
}

//
// Writers
//

func writeMovieStrm(movieID int, force bool) error {
	defer perf.ScopeTimer()()

	if config.Get().LibraryReadOnly {
		return ErrLibraryReadOnly
	}

	// We should not write strm files for movies that are marked as deleted
	if wasRemoved(movieID, MovieType) && !force {
		return ErrVideoRemoved
	}

	movie := tmdb.GetMovie(movieID, config.GetStrmLanguage())
	if movie == nil {
		return errors.New("Can't find the movie")
	}

	moviePath, movieStrm := GetMovieLibraryPath(movie)
	if err := makeDir(moviePath, force); err != nil {
		return err
	}

	movieStrmPath := filepath.Join(moviePath, fmt.Sprintf("%s.strm", movieStrm))
	if config.Get().LibraryNFOMovies {
		writeMovieNFO(movie, filepath.Join(moviePath, fmt.Sprintf("%s.nfo", movieStrm)))
	}

	playLink := config.URLForXBMC("/library/movie/play/%d", movieID)
	if !force && hasContent(movieStrmPath) {
		// log.Debugf("Movie strm file already exists at %s", movieStrmPath)
		// return fmt.Errorf("LOCALIZE[30287];;%s", movie.Title)
		return nil
	}
	if err := os.WriteFile(movieStrmPath, []byte(playLink), 0644); err != nil {
		log.Errorf("Could not write strm file: %s", err)
		return err
	}

	return nil
}

// hasContent reports whether a file of the library is there. A power failure can leave an empty one, to be written again.
func hasContent(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Size() > 0
}

// writtenStrm returns the names of the .strm files in a folder that hasContent.
func writtenStrm(dir string) map[string]bool {
	written := map[string]bool{}
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".strm") {
			continue
		}
		if info, err := f.Info(); err == nil && info.Size() > 0 {
			written[f.Name()] = true
		}
	}
	return written
}

func writeMovieNFO(m *tmdb.Movie, p string) error {
	out := `<?xml version="1.0" encoding="UTF-8" standalone="yes" ?>
<movie>
	<uniqueid type="unknown" default="false">%v</uniqueid>
	<uniqueid type="elementum" default="false">%v</uniqueid>
	<uniqueid type="tmdb" default="true">%v</uniqueid>
	<uniqueid type="imdb" default="false">%v</uniqueid>
	<uniqueid type="tvdb" default="false">%v</uniqueid>
</movie>
https://www.themoviedb.org/movie/%v
`

	if m.ExternalIDs == nil {
		m.ExternalIDs = &tmdb.ExternalIDs{}
	}

	out = fmt.Sprintf(out,
		m.ID,
		m.ID,
		m.ID,
		m.ExternalIDs.IMDBId,
		m.ExternalIDs.TVDBID,
		m.ID,
	)

	if m.ExternalIDs.IMDBId != "" {
		out += fmt.Sprintf("https://www.imdb.com/title/%s/\n", m.ExternalIDs.IMDBId)
	}

	return writeNFO(p, out)
}

func writeShowStrm(showID int, force bool) error {
	defer perf.ScopeTimer()()

	if config.Get().LibraryReadOnly {
		return ErrLibraryReadOnly
	}

	// We should not write strm files for shows that are marked as deleted
	if wasRemoved(showID, ShowType) && !force {
		return ErrVideoRemoved
	}

	show := tmdb.GetShow(showID, config.GetStrmLanguage())
	if show == nil {
		return fmt.Errorf("Unable to get show (%d)", showID)
	}

	showPath, showStrm := GetShowLibraryPath(show)
	if err := makeDir(showPath, force); err != nil {
		return err
	}

	if config.Get().LibraryNFOShows {
		nfoPath := filepath.Join(showPath, "tvshow.nfo")
		if force || !hasContent(nfoPath) {
			writeShowNFO(show, nfoPath)
		}
	}

	addSpecials := config.Get().AddSpecials
	written := writtenStrm(showPath)
	strmName := func(season, episode int) string { return fmt.Sprintf("%s S%02dE%02d.strm", showStrm, season, episode) }
	isThere := func(season, episode int) bool {
		return !force && (written[strmName(season, episode)] || uid.IsDuplicateEpisode(showID, season, episode))
	}

	running := runningSeason(show)
	for _, season := range show.Seasons {
		if season.EpisodeCount == 0 {
			continue
		}
		if !config.Get().ShowUnairedSeasons {
			if _, isAired := util.AirDateWithAiredCheck(season.AirDate, time.DateOnly, config.Get().ShowEpisodesOnReleaseDay); !isAired {
				continue
			}
		}
		if !addSpecials && season.Season == 0 {
			continue
		}

		// Most seasons have ended and are written: no need to read them, or to request those that are expired
		isComplete := season.Season != 0 && season.Season != running
		for n := 1; isComplete && n <= season.EpisodeCount; n++ {
			isComplete = isThere(season.Season, n)
		}
		if isComplete {
			continue
		}

		seasonTMDB := tmdb.GetSeason(showID, season.Season, config.Get().Language, false)
		if seasonTMDB == nil {
			continue
		}
		episodes := seasonTMDB.Episodes

		for _, episode := range episodes {
			if episode == nil {
				continue
			}

			if !config.Get().ShowUnairedEpisodes {
				if episode.AirDate == "" {
					continue
				}
				if _, isAired := util.AirDateWithAiredCheck(episode.AirDate, time.DateOnly, config.Get().ShowEpisodesOnReleaseDay); !isAired {
					continue
				}
			}

			if isThere(season.Season, episode.EpisodeNumber) {
				continue
			}

			episodeStrmPath := filepath.Join(showPath, strmName(season.Season, episode.EpisodeNumber))
			playLink := config.URLForXBMC("/library/show/play/%d/%d/%d", showID, season.Season, episode.EpisodeNumber)
			if err := os.WriteFile(episodeStrmPath, []byte(playLink), 0644); err != nil {
				log.Error(err)
				return err
			}
		}
	}

	return nil
}

// runningSeason returns the season that began last, which can get episodes its count does not have yet.
func runningSeason(show *tmdb.Show) (number int) {
	today, began := time.Now().Format(time.DateOnly), ""
	for _, s := range show.Seasons {
		if s.Season != 0 && s.AirDate <= today && s.AirDate >= began {
			number, began = s.Season, s.AirDate
		}
	}
	return
}

// writeNFO spares the disk, and Kodi a changed folder, when the file is the same.
func writeNFO(path, content string) error {
	if old, err := os.ReadFile(path); err == nil && string(old) == content {
		return nil
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		log.Errorf("Could not write NFO file: %s", err)
		return err
	}
	return nil
}

func writeShowNFO(s *tmdb.Show, p string) error {
	out := `<?xml version="1.0" encoding="UTF-8" standalone="yes" ?>
<tvshow>
	<uniqueid type="unknown" default="false">%v</uniqueid>
	<uniqueid type="elementum" default="false">%v</uniqueid>
	<uniqueid type="tmdb" default="true">%v</uniqueid>
	<uniqueid type="imdb" default="false">%v</uniqueid>
	<uniqueid type="tvdb" default="false">%v</uniqueid>
%s</tvshow>
https://www.themoviedb.org/tv/%v
`

	if s.ExternalIDs == nil {
		s.ExternalIDs = &tmdb.ExternalIDs{}
	}

	tvdbID := ""
	if id := util.StrInterfaceToInt(s.ExternalIDs.TVDBID); id > 0 {
		tvdbID = strconv.Itoa(id)
	}

	// Mixed NFO tags override scraped ones, and Kodi 18 scrapers can't read a JSON episodeguide.
	episodeGuide := ""
	if xbmc.KodiVersion >= 19 {
		ids := map[string]string{"tmdb": strconv.Itoa(s.ID)}
		if s.ExternalIDs.IMDBId != "" {
			ids["imdb"] = s.ExternalIDs.IMDBId
		}
		if tvdbID != "" {
			ids["tvdb"] = tvdbID
		}
		guide, _ := json.Marshal(ids)
		episodeGuide = fmt.Sprintf("\t<episodeguide>%s</episodeguide>\n", guide)
	}

	out = fmt.Sprintf(out,
		s.ID,
		s.ID,
		s.ID,
		s.ExternalIDs.IMDBId,
		tvdbID,
		episodeGuide,
		s.ID,
	)

	if s.ExternalIDs.IMDBId != "" {
		out += fmt.Sprintf("https://www.imdb.com/title/%v/\n", s.ExternalIDs.IMDBId)
	}
	if tvdbID != "" {
		out += fmt.Sprintf("https://www.thetvdb.com/?tab=series&id=%v&lid=7\n", tvdbID)
	}

	return writeNFO(p, out)
}

//
// Removers
//

// Remove removes a movie or show from the library. It returns the title, "" when TMDB does not know it, and the folders its
// files were in. ErrNoFiles can be for one that Kodi still has.
func Remove(mediaType, tmdbID int, purge bool) (title string, paths []string, err error) {
	if err := checkPath(mediaType); err != nil {
		return "", nil, err
	}
	defer deleteDBItem(tmdbID, mediaType, true, purge)

	if config.Get().LibraryReadOnly {
		return "", nil, ErrLibraryReadOnly
	}

	var inKodi, names []string
	if mediaType == MovieType {
		movie := tmdb.GetMovie(tmdbID, config.GetStrmLanguage())
		if movie == nil {
			return "", nil, ErrUnknown
		}
		title = movie.GetTitle()
		names = []string{titleWithYear(movie.Title, movie.ReleaseDate), titleWithYear(movie.OriginalTitle, movie.ReleaseDate)}
		if m := uid.GetMovieByTMDB(tmdbID); m != nil {
			inKodi = []string{m.File}
		}
	} else {
		show := tmdb.GetShow(tmdbID, config.GetStrmLanguage())
		if show == nil {
			return "", nil, ErrUnknown
		}
		title = show.GetName()
		names = []string{titleWithYear(show.Name, show.FirstAirDate), titleWithYear(show.OriginalName, show.FirstAirDate)}
		inKodi = episodeFiles(uid.GetShowByTMDB(tmdbID))
	}

	files, folders := strmFiles(inKodi, Path(mediaType), names...)
	if len(files) == 0 && len(folders) == 0 {
		log.Warningf("Cannot find directories with strm files")
		return title, nil, ErrNoFiles
	}
	if paths, err = removeStrm(files, folders); err != nil {
		return title, nil, err
	}

	log.Warningf("%s removed from library", title)
	return title, paths, nil
}

// RemoveFromKodi removes a movie or show from Kodi's own library, after Remove, which gives its paths.
func RemoveFromKodi(h *xbmc.XBMCHost, mediaType, tmdbID int, paths []string) {
	content, remove := "", func() {}
	// Found before Kodi cleans: that refreshes our copy of its library
	if mediaType == MovieType {
		content = "movies"
		if m := uid.GetMovieByTMDB(tmdbID); m != nil {
			remove = func() { h.VideoLibraryRemoveMovie(m.UIDs.Kodi) }
		}
	} else {
		content = "tvshows"
		if s := uid.GetShowByTMDB(tmdbID); s != nil {
			remove = func() { h.VideoLibraryRemoveTVShow(s.UIDs.Kodi) }
		}
	}
	for _, path := range paths {
		h.VideoLibraryCleanDirectory(path, content, false)
	}
	remove()
}

//
// Database updates
//

func updateDBItem(tmdbID int, state int, mediaType int, showID int) error {
	if tmdbID <= 0 {
		return fmt.Errorf("Cannot update DBItem due to missing TMDB ID")
	}

	return updateBatchDBItem([]int{tmdbID}, state, mediaType, showID)
}

// updateBatchDBItem saves only what is different from the database, that is nothing for most items at a start.
func updateBatchDBItem(tmdbIds []int, state int, mediaType int, showID int) error {
	defer perf.ScopeTimer()()
	defer RequestJellyfinSync()

	changed := []*database.LibraryItem{}
	read, err := database.GetStormDB().Begin(false)
	if err != nil {
		return err
	}
	for _, id := range tmdbIds {
		li := database.LibraryItem{
			Key:       database.LibraryItemKey(mediaType, id),
			ID:        id,
			MediaType: mediaType,
			ShowID:    showID,
			State:     state,
		}
		// Show rows reference themselves, readers skip shows with ShowID == 0
		if mediaType == ShowType {
			li.ShowID = id
		}
		var saved database.LibraryItem
		if read.One("Key", li.Key, &saved) != nil || saved != li {
			changed = append(changed, &li)
		}
	}
	read.Rollback()
	if len(changed) == 0 {
		return nil
	}

	tx, err := database.GetStormDB().Begin(true)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, li := range changed {
		if err := tx.Save(li); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func deleteDBItem(tmdbID int, mediaType int, removal bool, purge bool) error {
	defer perf.ScopeTimer()()
	defer RequestJellyfinSync()

	var li database.LibraryItem
	if err := database.GetStormDB().One("Key", database.LibraryItemKey(mediaType, tmdbID), &li); err != nil {
		log.Debugf("Cannot find deleted item: %s", err)
		return err
	}

	state := StateActive
	if removal {
		state = StateDeleted
	}

	if !purge {
		if li.State == state {
			return nil
		}
		li.State = state
		if err := database.GetStormDB().Save(&li); err != nil {
			log.Debugf("Cannot update deleted item: %s", err)
			return err
		}
	} else {
		if err := database.GetStormDB().DeleteStruct(&li); err != nil {
			log.Debugf("Cannot purge deleted item: %s", err)
			return err
		}
	}

	return nil
}

// hasState tells whether the database has the movie or show with that state.
func hasState(id, mediaType, state int) bool {
	defer perf.ScopeTimer()()

	var li database.LibraryItem
	err := database.GetStormDB().One("Key", database.LibraryItemKey(mediaType, id), &li)
	return err == nil && li.ID != 0 && li.State == state
}

func wasRemoved(id int, mediaType int) bool {
	if !hasState(id, mediaType, StateDeleted) {
		return false
	}
	log.Debugf("mediaType=%s id=%d marked as removed in database", ItemTypes[mediaType], id)
	return true
}

// activeIDs are the last answers of ActiveIDs. Each list of the Web UI asks for them, and all rows have to be read.
var activeIDs struct {
	sync.Mutex
	db  *storm.DB // another one after Compress
	tx  int       // the last change of the database before they were read
	ids map[int][]int
}

// ActiveIDs returns the TMDB ids of the active movies (MovieType) or shows (ShowType) in the
// Elementum library, in storage order. Shows whose row has no ShowID are skipped, as the library views do.
func ActiveIDs(mediaType int) []int {
	activeIDs.Lock()
	defer activeIDs.Unlock()

	db, tx := database.GetStormDB(), 0
	db.Bolt.View(func(t *bolt.Tx) error {
		tx = t.ID()
		return nil
	})
	if activeIDs.db != db || activeIDs.tx != tx {
		activeIDs.db, activeIDs.tx, activeIDs.ids = db, tx, map[int][]int{}
	}
	if ids, ok := activeIDs.ids[mediaType]; ok {
		return slices.Clone(ids)
	}

	field := "ID"
	if mediaType == ShowType {
		field = "ShowID"
	}
	var lis []database.LibraryItem
	if err := db.Select(q.Eq("MediaType", mediaType), q.Eq("State", StateActive), q.Not(q.Eq(field, "0"))).Find(&lis); err != nil && err != storm.ErrNotFound {
		log.Infof("Could not get list of library items: %s", err)
		return nil
	}

	ids := make([]int, 0, len(lis))
	for _, i := range lis {
		if i.ID != 0 && (mediaType != ShowType || i.ShowID != 0) {
			ids = append(ids, i.ID)
		}
	}
	activeIDs.ids[mediaType] = ids
	return slices.Clone(ids)
}

// IsInLibrary checks for LibraryItem in Elementum database
func IsInLibrary(id int, mediaType int) bool {
	return hasState(id, mediaType, StateActive)
}

//
// Maintenance
//

// CloseLibrary ...
func CloseLibrary() {
	log.Info("Closing library...")
	closer.Set()
}

// ClearPageCache deletes cached page listings
func ClearPageCache(xbmcHost *xbmc.XBMCHost) { clearCache(xbmcHost, "page.") }

// ClearTraktCache deletes cached trakt data
func ClearTraktCache(xbmcHost *xbmc.XBMCHost) { clearCache(xbmcHost, cache.TraktKey) }

// ClearTmdbCache deletes cached tmdb data
func ClearTmdbCache(xbmcHost *xbmc.XBMCHost) { clearCache(xbmcHost, cache.TMDBKey) }

func clearCache(xbmcHost *xbmc.XBMCHost, prefix string) {
	if cacheDB := database.GetCache(); cacheDB != nil {
		cacheDB.DeleteWithPrefix(database.CommonBucket, []byte(prefix))
	}
	if xbmcHost != nil {
		xbmcHost.Refresh()
	}
}

// ClearCacheKey deletes specific key
func ClearCacheKey(key string) {
	cacheDB := database.GetCache()
	if cacheDB != nil {
		log.Debugf("Removing cache key: %s", key)
		if err := cacheDB.Delete(database.CommonBucket, key); err != nil {
			log.Debugf("Error removing key from cache: %#v", err)
		}
	}
}

//
// Movie internals
//

// trackerContainers maps a list id to its library containers for movies and shows.
var trackerContainers = map[string][2]uid.ContainerType{
	"watchlist":  {uid.WatchlistedMoviesContainer, uid.WatchlistedShowsContainer},
	"collection": {uid.CollectedMoviesContainer, uid.CollectedShowsContainer},
	"":           {uid.UserlistedMoviesContainer, uid.UserlistedShowsContainer},
}

// SyncList syncs a list of movies or shows of the active tracker into the library.
func SyncList(listID string, t tracker.MediaType, updating, isUpdateNeeded bool) error {
	started := time.Now()
	defer func() {
		log.Debugf("Tracker sync of list %s (%s) finished in %s", listID, ItemTypes[t], time.Since(started))
	}()

	p := tracker.Active()
	if p == nil {
		return tracker.ErrNotAuthorized
	}

	kind, containers := tracker.KindList, trackerContainers[""]
	// Empty selection means all lists are synced
	ids := config.Get().TraktSyncUserlistsIDs
	label, addEnabled := "LOCALIZE[30263]", config.Get().TraktSyncUserlists && (ids == "" || slices.Contains(strings.Split(ids, ","), listID))
	switch listID {
	case "watchlist":
		kind, containers = tracker.KindWatchlist, trackerContainers[listID]
		label, addEnabled = "LOCALIZE[30254]", config.Get().TraktSyncWatchlist
	case "collection":
		kind, containers = tracker.KindCollection, trackerContainers[listID]
		label, addEnabled = "LOCALIZE[30257]", config.Get().TraktSyncCollections
	}

	mediaType, container, add := MovieType, containers[0], SyncMoviesListAdded
	removeEnabled := config.Get().TraktSyncRemovedMoviesBack
	if t != tracker.MovieType {
		mediaType, container, add = ShowType, containers[1], SyncShowsListAdded
		// Trackers remove a whole show from the watchlist once any episode is watched
		removeEnabled = config.Get().TraktSyncRemovedShowsBack && kind != tracker.KindWatchlist
	}

	previous, current, err := tracker.FetchList(p, kind, listID, t, isUpdateNeeded)
	if err == tracker.ErrUnsupported {
		return nil
	} else if err != nil {
		// Never diff against a failed fetch, it would remove everything from the library
		return err
	}
	ItemsToUID(container, current)

	if err := checkPath(mediaType); err != nil || config.Get().LibraryReadOnly {
		return err
	}

	// For first run we will try to write all items, not only the delta
	added, removed := current, []*tracker.Item(nil)
	if IsTrackerInitialized {
		added = DiffTrackerItems(previous, current)
		removed = DiffTrackerItems(current, previous)
	}

	done := current
	if addEnabled && len(added) > 0 {
		failed, err := add(added, updating, isUpdateNeeded, label, listID)
		if err != nil {
			log.Warningf("Could not sync items added to list %s (%s): %s", listID, ItemTypes[t], err)
			failed = added
		}
		done = without(current, func(i *tracker.Item) bool { return slices.Contains(failed, i) })
	}

	// Sync back removed items, meaning removing them from Kodi library.
	if removeEnabled && len(removed) > 0 {
		if err := removeBack(mediaType, removed); err != nil {
			log.Warningf("Could not sync back items removed from list %s (%s): %s", listID, ItemTypes[t], err)
		}
		log.Infof("List %s (%s) removed %d items", listID, ItemTypes[t], len(removed))
	}

	return tracker.SaveList(p, kind, listID, t, done)
}

// SyncMoviesListAdded updates added movies and returns those it could not write. It must not change them: their keys
// are compared with the next answer of the tracker.
func SyncMoviesListAdded(movies []*tracker.Item, updating, isUpdateNeeded bool, label, listID string) (failed []*tracker.Item, err error) {
	var movieIDs []int
	for _, movie := range movies {
		if movie == nil {
			continue
		}

		id := movie.IDs.TMDB
		// Try to resolve TMDB id through IMDB id, if provided
		if id == 0 && len(movie.IDs.IMDB) > 0 {
			id = tmdb.FindID(movie.IDs.IMDB, true)
		}

		if id == 0 {
			log.Warningf("Missing TMDB ID for %s", movie.Title)
			failed = append(failed, movie)
			continue
		}

		if uid.IsDuplicate(uid.MovieType, id) {
			continue
		}

		if err := writeMovieStrm(id, false); err == ErrVideoRemoved {
			continue
		} else if err != nil {
			log.Warningf("Could not write movie %s: %s", movie.Title, err)
			failed = append(failed, movie)
			continue
		}

		movieIDs = append(movieIDs, id)
	}

	if err := updateBatchDBItem(movieIDs, StateActive, MovieType, 0); err != nil {
		return nil, err
	}

	if !updating && len(movieIDs) > 0 {
		log.Infof("Movies list (%s) added %d items", listID, len(movieIDs))
		requestLibraryScan(fmt.Sprintf("LOCALIZE[30277];;%s", label))
	}

	return failed, nil
}

//
// Shows internals
//

// SyncShowsListAdded is SyncMoviesListAdded for shows.
func SyncShowsListAdded(shows []*tracker.Item, updating, isUpdateNeeded bool, label, listID string) (failed []*tracker.Item, err error) {
	cacheStore := cache.NewDBStore()
	showsLastUpdates := map[string]time.Time{}

	// Keep tracking of processed shows to avoid re-writing and checking all of them again.
	cacheStore.Get(cache.LibraryShowsLastUpdatesKey, &showsLastUpdates)
	defer func() {
		cacheStore.Set(cache.LibraryShowsLastUpdatesKey, &showsLastUpdates, cache.LibraryShowsLastUpdatesExpire)
	}()

	var showIDs []int
	for _, show := range shows {
		if show == nil {
			continue
		}

		id := show.IDs.TMDB
		// Try to resolve TMDB id through IMDB id, if provided
		if id == 0 && len(show.IDs.IMDB) > 0 {
			id = tmdb.FindID(show.IDs.IMDB, false)
		}
		if id == 0 && show.IDs.TVDB != 0 {
			r := tmdb.Find(strconv.Itoa(show.IDs.TVDB), "tvdb_id")
			if r != nil && len(r.TVResults) > 0 {
				id = r.TVResults[0].ID
			}
		}

		if id == 0 {
			log.Warningf("Missing TMDB ID for %s", show.Title)
			failed = append(failed, show)
			continue
		}

		if t, ok := showsLastUpdates[show.Key()]; ok && uid.IsDuplicate(uid.ShowType, id) && t.After(show.UpdatedAt) {
			continue
		}
		showsLastUpdates[show.Key()] = show.UpdatedAt

		if !updating && !isUpdateNeeded && uid.IsDuplicate(uid.ShowType, id) {
			continue
		}

		if err := writeShowStrm(id, false); err == ErrVideoRemoved {
			continue
		} else if err != nil {
			log.Warningf("Could not write show %s: %s", show.Title, err)
			failed = append(failed, show)
			continue
		}

		showIDs = append(showIDs, id)
	}

	// Cleanup unused map items
	listed := make(map[string]struct{}, len(shows))
	for _, s := range shows {
		if s != nil {
			listed[s.Key()] = struct{}{}
		}
	}
	for k := range showsLastUpdates {
		if _, ok := listed[k]; !ok {
			delete(showsLastUpdates, k)
		}
	}

	if err := updateBatchDBItem(showIDs, StateActive, ShowType, 0); err != nil {
		return nil, err
	}

	if !updating && len(showIDs) > 0 {
		log.Infof("Shows list (%s) added %d items", listID, len(showIDs))
		requestLibraryScan(fmt.Sprintf("LOCALIZE[30277];;%s", label))
	}

	return failed, nil
}

// DiffTrackerItems returns items of current missing in previous.
func DiffTrackerItems(previous, current []*tracker.Item) []*tracker.Item {
	known := make(map[string]struct{}, len(previous))
	for _, pr := range previous {
		if pr != nil {
			known[pr.Key()] = struct{}{}
		}
	}

	ret := make([]*tracker.Item, 0, len(current))
	for _, ce := range current {
		if ce == nil {
			continue
		}

		if _, found := known[ce.Key()]; !found {
			ret = append(ret, ce)
		}
	}

	return ret
}

//
// External handlers
//

// Title returns the title of a movie or show, "" when TMDB does not know it.
func Title(mediaType, tmdbID int) string {
	if mediaType == MovieType {
		if m := tmdb.GetMovie(tmdbID, config.Get().Language); m != nil && m.ID != 0 {
			return cmp.Or(m.GetTitle(), m.OriginalTitle)
		}
	} else if s := tmdb.GetShow(tmdbID, config.Get().Language); s != nil && s.ID != 0 {
		return cmp.Or(s.GetName(), s.OriginalName)
	}
	return ""
}

// Add adds a movie or show to the library, and returns its title. Without force it is not added when Kodi has it
// (ErrDuplicate), or when it was removed from the library before (ErrVideoRemoved).
func Add(mediaType, tmdbID int, force bool) (title string, err error) {
	if err := checkPath(mediaType); err != nil {
		return "", err
	}

	if title = Title(mediaType, tmdbID); title == "" {
		return "", ErrUnknown
	}
	if !force && uid.IsDuplicate(uid.MediaItemType(mediaType), tmdbID) {
		return title, ErrDuplicate
	}

	write := writeShowStrm
	if mediaType == MovieType {
		write = writeMovieStrm
	}
	if err := write(tmdbID, force); err != nil {
		return title, err
	}
	if err := updateDBItem(tmdbID, StateActive, mediaType, 0); err != nil {
		return title, err
	}

	log.Noticef("%s added to library", title)
	return title, nil
}

func GetMoviePathTitle(movie *tmdb.Movie) string {
	if movie == nil {
		return ""
	}
	if config.Get().StrmLanguage != "" && movie.Title != "" {
		return titleWithYear(movie.Title, movie.ReleaseDate)
	}
	return titleWithYear(movie.OriginalTitle, movie.ReleaseDate)
}

// GetMovieLibraryPath returns the folder of a movie and the name of its file, without the extension. Those of a movie that
// Kodi has already are its own, to avoid having duplicates: the folder can have other movies too.
func GetMovieLibraryPath(movie *tmdb.Movie) (moviePath, movieStrm string) {
	if m := uid.GetMovieByTMDB(movie.ID); m != nil {
		if f := localStrm(m.File); f != "" {
			return filepath.Dir(f), strings.TrimSuffix(filepath.Base(f), ".strm")
		}
	}
	movieStrm = GetMoviePathTitle(movie)
	return filepath.Join(Path(MovieType), movieStrm), movieStrm
}

func GetShowPathTitle(show *tmdb.Show) string {
	if show == nil {
		return ""
	}
	if config.Get().StrmLanguage != "" && show.Name != "" {
		return titleWithYear(show.Name, show.FirstAirDate)
	}
	return titleWithYear(show.OriginalName, show.FirstAirDate)
}

// GetShowLibraryPath returns the folder of a show and its name, which the files of the episodes begin with. For a show that
// Kodi has already it is the folder of its first episode, to avoid having duplicates.
func GetShowLibraryPath(show *tmdb.Show) (showPath, showStrm string) {
	kodiShow := uid.GetShowByTMDB(show.ID)
	for _, e := range episodeFiles(kodiShow) {
		if f := localStrm(e); f != "" {
			showPath = filepath.Dir(f)
			return showPath, filepath.Base(showPath)
		}
	}
	showStrm = GetShowPathTitle(show)
	return filepath.Join(Path(ShowType), showStrm), showStrm
}

// localStrm returns the path of a file of Kodi on this machine, empty if it is not a .strm or cannot be reached here.
func localStrm(file string) string {
	if !strings.HasSuffix(file, ".strm") || util.IsNetworkPath(file) {
		return ""
	}
	if file = util.GetRealPath(file, &config.LibrarySubstitutions); !util.IsValidPath(file) {
		return ""
	}
	return file
}

// titleWithYear is the name of the folder that a movie or show has in the library.
func titleWithYear(title, date string) string {
	year, _, _ := strings.Cut(date, "-")
	return util.ToFileName(fmt.Sprintf("%s (%s)", title, year))
}

// episodeFiles returns the files that Kodi has for a show, which can be nil.
func episodeFiles(s *uid.Show) (files []string) {
	if s == nil {
		return nil
	}
	mu := uid.Get().GetMutex(uid.ShowsMutex)
	mu.RLock()
	defer mu.RUnlock()
	for _, e := range s.Episodes {
		if e != nil {
			files = append(files, e.File)
		}
	}
	return files
}

// strmFiles returns the .strm files to remove for a movie or show, and its own folders in the library. In these it is all of
// the files, as Kodi may not know the new ones yet. Any other folder can have those of other items, so there it is only the
// ones that Kodi has for it. names are its folders in the library, for when Kodi has none.
func strmFiles(inKodi []string, library string, names ...string) (files, folders []string) {
	root, _ := os.Stat(library)
	for _, f := range inKodi {
		if f = localStrm(f); f == "" {
			continue
		}
		files = append(files, f)
		dir := filepath.Dir(f)
		if slices.Contains(folders, dir) {
			continue
		}
		// Kodi can have another path to the same library, like /sdcard for /storage/emulated/0
		if parent, _ := os.Stat(filepath.Dir(dir)); os.SameFile(root, parent) {
			folders = append(folders, dir)
		}
	}
	if len(files) == 0 {
		for _, name := range names {
			dir := filepath.Join(library, name)
			if _, err := os.Stat(dir); err == nil {
				folders = append(folders, dir)
			}
		}
	}
	for _, dir := range folders {
		strms, _ := filesOnly(dir, ".strm")
		files = append(files, strms...)
	}
	slices.Sort(files)
	return slices.Compact(files), folders
}

// filesOnly returns the files of a folder with the extension, and whether it has nothing else.
func filesOnly(dir, ext string) (files []string, only bool) {
	entries, err := os.ReadDir(dir)
	only = err == nil
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ext {
			only = false
			continue
		}
		files = append(files, filepath.Join(dir, e.Name()))
	}
	return
}

// removeStrm removes .strm files with their .nfo, and returns the folders they were in. A folder is removed when nothing
// else is left in it: a downloaded movie can be moved into the same folder, and one outside of the library can have any
// files. folders are the library's own, where a .nfo that is left is of no use.
func removeStrm(files, folders []string) ([]string, error) {
	for _, f := range files {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Error(err)
			return nil, err
		}
		os.Remove(strings.TrimSuffix(f, ".strm") + ".nfo")
	}
	for _, dir := range folders {
		if nfos, only := filesOnly(dir, ".nfo"); only {
			for _, f := range nfos {
				os.Remove(f)
			}
		}
	}
	dirs := slices.Clone(folders)
	for _, f := range files {
		if dir := filepath.Dir(f); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range dirs {
		if os.Remove(dir) == nil { // only an empty one
			log.Warningf("Directory %s removed from disk", dir)
		}
	}
	return dirs, nil
}

func GetDuplicateStats() (movies, shows, episodes int, err error) {
	// Fetch Movie duplicates
	if moviesDuplicates, err := findMovieDuplicates(); err != nil {
		return movies, shows, episodes, err
	} else {
		movies = len(moviesDuplicates)
	}

	// Fetch Season duplicates
	if showsDuplicates, err := findShowDuplicates(); err != nil {
		return movies, shows, episodes, err
	} else {
		shows = len(showsDuplicates)
	}

	// Fetch Episode duplicates
	if episodeDuplicates, err := findEpisodeDuplicates(); err != nil {
		return movies, shows, episodes, err
	} else {
		episodes = len(episodeDuplicates)
	}

	return
}

func findMovieDuplicates() ([]*uid.Movie, error) {
	l := uid.Get()

	mu := l.GetMutex(uid.MoviesMutex)
	mu.RLock()
	defer mu.RUnlock()

	seen := map[int]struct{}{}
	duplicates := []*uid.Movie{}

	// Real video files go first, so .strm of an already downloaded movie becomes a duplicate
	for _, m := range l.Movies {
		if m != nil && m.UIDs != nil && m.UIDs.TMDB != 0 && m.File != "" && !strings.HasSuffix(m.File, ".strm") {
			seen[m.UIDs.TMDB] = struct{}{}
		}
	}

	for _, m := range l.Movies {
		if m == nil || m.UIDs == nil || m.XbmcUIDs == nil || m.XbmcUIDs.Elementum == "" || !strings.HasSuffix(m.File, ".strm") {
			continue
		}

		if _, ok := seen[m.UIDs.TMDB]; ok {
			duplicates = append(duplicates, m)
		} else {
			seen[m.UIDs.TMDB] = struct{}{}
		}
	}

	return duplicates, nil
}

func findShowDuplicates() ([]*uid.Show, error) {
	l := uid.Get()

	mu := l.GetMutex(uid.ShowsMutex)
	mu.RLock()
	defer mu.RUnlock()

	seen := map[int]struct{}{}
	duplicates := []*uid.Show{}

	for _, s := range l.Shows {
		if s == nil || s.UIDs == nil || s.XbmcUIDs == nil || s.XbmcUIDs.Elementum == "" {
			continue
		}

		if _, ok := seen[s.UIDs.TMDB]; ok {
			duplicates = append(duplicates, s)
		} else {
			seen[s.UIDs.TMDB] = struct{}{}
		}
	}

	return duplicates, nil
}

func findEpisodeDuplicates() ([]*uid.Episode, error) {
	l := uid.Get()

	mu := l.GetMutex(uid.ShowsMutex)
	mu.RLock()
	defer mu.RUnlock()

	seen := map[string]struct{}{}
	duplicates := []*uid.Episode{}
	id := ""

	// Real video files go first, so .strm of an already downloaded episode becomes a duplicate
	for _, s := range l.Shows {
		if s == nil || s.UIDs == nil || s.UIDs.TMDB == 0 {
			continue
		}
		for _, e := range s.Episodes {
			if e != nil && e.File != "" && !strings.HasSuffix(e.File, ".strm") {
				seen[fmt.Sprintf("%d.%d.%d", s.UIDs.TMDB, e.Season, e.Episode)] = struct{}{}
			}
		}
	}

	for _, s := range l.Shows {
		if s == nil || s.UIDs == nil || s.Episodes == nil || s.XbmcUIDs == nil || s.XbmcUIDs.Elementum == "" {
			continue
		}

		for _, e := range s.Episodes {
			if e == nil || e.UIDs == nil || !strings.HasSuffix(e.File, ".strm") {
				continue
			}

			id = fmt.Sprintf("%d.%d.%d", s.UIDs.TMDB, e.Season, e.Episode)
			if _, ok := seen[id]; ok {
				duplicates = append(duplicates, e)
			} else {
				seen[id] = struct{}{}
			}
		}
	}

	return duplicates, nil
}

func RemoveDuplicates() error {
	xbmcHost, err := xbmc.GetLocalXBMCHost()
	if xbmcHost == nil || err != nil || config.Get().LibraryReadOnly {
		return err
	}

	var movies, shows, episodes int

	if movies, err = removeMovieDuplicates(xbmcHost); err != nil {
		log.Warningf("Could not remove movie duplicates: %s", err)
		return err
	}

	if shows, err = removeShowDuplicates(xbmcHost); err != nil {
		log.Warningf("Could not remove show duplicates: %s", err)
		return err
	}

	if episodes, err = removeEpisodeDuplicates(xbmcHost); err != nil {
		log.Warningf("Could not remove episode duplicates: %s", err)
		return err
	}

	if movies > 0 || shows > 0 || episodes > 0 {
		log.Debugf("Removed duplicate stats. Movies: %d, Shows: %d, Episodes: %d", movies, shows, episodes)
		PlanOverallUpdate()

		ui.Toast(fmt.Sprintf("LOCALIZE[30684];;%d;;%d;;%d", movies, shows, episodes))
	}

	return nil
}

func removeMovieDuplicates(xbmcHost *xbmc.XBMCHost) (int, error) {
	count := 0
	movies, err := findMovieDuplicates()
	if err != nil {
		return count, err
	}

	for _, m := range movies {
		if m.XbmcUIDs == nil || !strings.HasSuffix(m.File, ".strm") {
			continue
		}

		strmPath := util.GetRealPath(m.File, &config.LibrarySubstitutions)
		log.Debugf("Removing duplicate movie '%s' from '%s'", m.Title, strmPath)

		if _, err := removeStrm([]string{strmPath}, nil); err != nil {
			continue
		}

		xbmcHost.VideoLibraryCleanDirectory(m.File, "movies", false)
		xbmcHost.VideoLibraryRemoveMovie(m.XbmcUIDs.Kodi)

		count++
	}

	return count, nil
}

func removeShowDuplicates(xbmcHost *xbmc.XBMCHost) (int, error) {
	count := 0
	shows, err := findShowDuplicates()
	if err != nil {
		return count, err
	}

	for _, s := range shows {
		if s.XbmcUIDs == nil || len(s.Episodes) == 0 || !strings.HasSuffix(s.Episodes[0].File, ".strm") {
			continue
		}

		log.Debugf("Removing duplicate show '%s' from '%s'", s.Title, filepath.Dir(s.Episodes[0].File))

		if _, err := removeStrm(strmFiles(episodeFiles(s), Path(ShowType))); err != nil {
			continue
		}

		for _, e := range s.Episodes {
			xbmcHost.VideoLibraryCleanDirectory(e.File, "tvshows", false)
		}

		xbmcHost.VideoLibraryRemoveTVShow(s.XbmcUIDs.Kodi)

		count++
	}

	return count, nil
}

func removeEpisodeDuplicates(xbmcHost *xbmc.XBMCHost) (int, error) {
	count := 0
	episodes, err := findEpisodeDuplicates()
	if err != nil {
		return count, err
	}

	for _, e := range episodes {
		if e.XbmcUIDs == nil || !strings.HasSuffix(e.File, ".strm") {
			continue
		}

		log.Debugf("Removing duplicate episode '%s' from '%s'", e.Title, e.File)

		if _, err := removeStrm([]string{util.GetRealPath(e.File, &config.LibrarySubstitutions)}, nil); err != nil {
			continue
		}

		xbmcHost.VideoLibraryCleanDirectory(e.File, "tvshows", false)
		xbmcHost.VideoLibraryRemoveEpisode(e.XbmcUIDs.Kodi)

		count++
	}

	return count, nil
}
