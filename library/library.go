package library

import (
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

const (
	// TVDBScraper ...
	TVDBScraper = iota
	// TMDBScraper ...
	TMDBScraper
	// TraktScraper ...
	TraktScraper
	// IMDBScraper ...
	IMDBScraper
)

const (
	// Active ...
	Active = iota
	// Deleted ...
	Deleted
)
const (
	// Delete ...
	Delete = iota
	// Update ...
	Update
	// Batch ...
	Batch
	// BatchDelete ...
	BatchDelete
	// DeleteTorrent ...
	DeleteTorrent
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

	initialized atomic.Bool

	resolveRegexp = regexp.MustCompile(`^plugin://plugin.video.elementum.*?(\d+)(\W|$)`)

	pendingShows  = map[int]bool{} // to be read again from Kodi, by their Kodi ID
	pendingMovies = map[int]bool{}

	lock = sync.Mutex{}

	ErrVideoRemoved    = errors.New("Video is marked as removed")
	ErrLibraryReadOnly = errors.New("Library is in readonly mode")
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

	if err := checkMoviesPath(); err != nil {
		ui.Toast(err.Error())
		return
	}
	if err := checkShowsPath(); err != nil {
		ui.Toast(err.Error())
		return
	}

	// Restoring UID library state
	uid.Get().Restore()

	go func() {
		// Give time to Kodi to start its JSON-RPC service
		time.Sleep(5 * time.Second)

		// After re-configure check Trakt authorization
		if config.Get().TraktToken != "" && !config.Get().TraktAuthorized {
			trakt.GetLastActivities()
		}

		RefreshLocal()
		Refresh()
		initialized.Store(true)
	}()

	updateDelay := config.Get().UpdateDelay
	if updateDelay > 0 {
		if updateDelay < 5 {
			// Give time to Elementum to update its cache of libraryMovies, libraryShows and libraryEpisodes
			updateDelay = 5
		}
		go func() {
			time.Sleep(time.Duration(updateDelay) * time.Second)
			closing := closer.C()

			select {
			case <-closing:
				return
			default:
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

	l := uid.Get()
	for {
		select {
		case <-watcherTicker.C:
			if !initialized.Load() || l.Running.IsAny() {
				continue
			} else if l.Pending.IsKodi.Load() {
				go RefreshKodi()
			} else if l.Pending.IsTracker.Load() {
				go RefreshTracker()
			} else if l.Pending.IsOverall.Load() && isSyncEnabled() { // before those below, which it includes
				go Refresh()
			} else if l.Pending.IsMovies.Load() {
				go RefreshMovies()
			} else if l.Pending.IsMovie.Load() {
				go refreshPendingMovies()
			} else if l.Pending.IsShows.Load() {
				go RefreshShows()
			} else if l.Pending.IsEpisodes.Load() {
				go RefreshEpisodes()
			} else if l.Pending.IsKodiShows.Load() {
				go updateLibraryShows(xbmcHost)
			}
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

// MoviesLibraryPath contains calculated path for saving Movies strm files
func MoviesLibraryPath() string {
	return filepath.Join(config.Get().LibraryPath, "Movies")
}

// ShowsLibraryPath contains calculated path for saving Shows strm files
func ShowsLibraryPath() string {
	return filepath.Join(config.Get().LibraryPath, "Shows")
}

// Library updates
func updateLibraryShows(xbmcHost *xbmc.XBMCHost) error {
	l := uid.Get()
	if !config.Get().LibraryEnabled || config.Get().LibraryReadOnly {
		l.Pending.IsKodiShows.Store(false)
		l.Running.IsKodiShows.Store(false)
		return nil
	} else if l.Running.IsKodiShows.Load() || !canReadKodi(xbmcHost) {
		return nil
	}

	l.Pending.IsKodiShows.Store(false)
	l.Running.IsKodiShows.Store(true)

	defer func() {
		l.Running.IsKodiShows.Store(false)
	}()

	if err := checkShowsPath(); err != nil {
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
	if fileInfo, err := os.Stat(libraryPath); err != nil {
		if fileInfo == nil {
			log.Warningf("Library path is invalid")
			return errors.New("Invalid library path")
		}
		if !fileInfo.IsDir() {
			log.Warningf("Library path is not a directory")
			return errors.New("Library path is not a directory")
		}

		log.Warningf("Error getting Library path: %v", err)
		return err
	}
	return nil
}

func checkMoviesPath() error {
	if err := checkLibraryPath(); err != nil {
		return err
	}

	moviesLibraryPath := MoviesLibraryPath()
	if _, err := os.Stat(moviesLibraryPath); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(moviesLibraryPath, 0755); err != nil {
			log.Error(err)
			return err
		}
	}
	return nil
}

func checkShowsPath() error {
	if err := checkLibraryPath(); err != nil {
		return err
	}

	showsLibraryPath := ShowsLibraryPath()
	if _, err := os.Stat(showsLibraryPath); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(showsLibraryPath, 0755); err != nil {
			log.Error(err)
			return err
		}
	}
	return nil
}

//
// Writers
//

func writeMovieStrm(tmdbID string, force bool) error {
	defer perf.ScopeTimer()()

	if config.Get().LibraryReadOnly {
		return ErrLibraryReadOnly
	}

	// We should not write strm files for movies that are marked as deleted
	ID, _ := strconv.Atoi(tmdbID)
	if wasRemoved(ID, MovieType) && !force {
		return ErrVideoRemoved
	}

	movie := tmdb.GetMovieByID(tmdbID, config.GetStrmLanguage())
	if movie == nil {
		return errors.New("Can't find the movie")
	}

	moviePath, movieStrm := GetMovieLibraryPath(movie)
	if movieStrm == "" {
		return errors.New("Can't find movie path")
	}

	if _, err := os.Stat(moviePath); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(moviePath, 0755); err != nil {
			log.Error(err)
			return err
		}
	} else if force {
		os.Chtimes(moviePath, time.Now().Local(), time.Now().Local())
	}

	movieStrmPath := filepath.Join(moviePath, fmt.Sprintf("%s.strm", movieStrm))
	if config.Get().LibraryNFOMovies {
		writeMovieNFO(movie, filepath.Join(moviePath, fmt.Sprintf("%s.nfo", movieStrm)))
	}

	playLink := config.URLForXBMC("/library/movie/play/%s", tmdbID)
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
	if showStrm == "" {
		return errors.New("Can't find show path")
	}

	if _, err := os.Stat(showPath); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(showPath, 0755); err != nil {
			log.Error(err)
			return err
		}
	} else if force {
		os.Chtimes(showPath, time.Now().Local(), time.Now().Local())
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

// RemoveMovie removes movie from the library
func RemoveMovie(tmdbID int, purge bool) (*tmdb.Movie, []string, error) {
	if err := checkMoviesPath(); err != nil {
		return nil, nil, err
	}
	defer func() {
		deleteDBItem(tmdbID, MovieType, true, purge)
	}()

	if config.Get().LibraryReadOnly {
		return nil, nil, ErrLibraryReadOnly
	}

	ID := strconv.Itoa(tmdbID)
	movie := tmdb.GetMovieByID(ID, config.GetStrmLanguage())
	if movie == nil {
		return nil, nil, errors.New("Can't resolve movie")
	}

	var inKodi []string
	if m, err := uid.GetMovieByTMDB(movie.ID); err == nil && m != nil {
		inKodi = append(inKodi, m.File)
	}
	files, folders := strmFiles(inKodi, MoviesLibraryPath(), titleWithYear(movie.Title, movie.ReleaseDate), titleWithYear(movie.OriginalTitle, movie.ReleaseDate))

	if len(files) == 0 && len(folders) == 0 {
		log.Warningf("Cannot find directories with strm files")
		return movie, nil, errors.New("LOCALIZE[30282]")
	}
	paths, err := removeStrm(files, folders)
	if err != nil {
		return movie, nil, err
	}

	log.Warningf("%s removed from library", movie.GetTitle())
	return movie, paths, nil
}

// RemoveShow removes show from the library
func RemoveShow(tmdbID string, purge bool) (*tmdb.Show, []string, error) {
	if err := checkShowsPath(); err != nil {
		return nil, nil, err
	}
	ID, _ := strconv.Atoi(tmdbID)
	defer func() {
		deleteDBItem(ID, ShowType, true, purge)
	}()

	if config.Get().LibraryReadOnly {
		return nil, nil, ErrLibraryReadOnly
	}

	show := tmdb.GetShow(ID, config.GetStrmLanguage())

	if show == nil {
		return nil, nil, errors.New("Unable to find show to remove")
	}

	kodiShow, _ := uid.GetShowByTMDB(show.ID)
	files, folders := strmFiles(episodeFiles(kodiShow), ShowsLibraryPath(), titleWithYear(show.Name, show.FirstAirDate), titleWithYear(show.OriginalName, show.FirstAirDate))

	if len(files) == 0 && len(folders) == 0 {
		log.Warningf("Cannot find directories with strm files")
		return show, nil, errors.New("LOCALIZE[30282]")
	}
	paths, err := removeStrm(files, folders)
	if err != nil {
		return show, nil, err
	}

	log.Warningf("%s removed from library", show.GetName())

	return show, paths, nil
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

// ActiveIDs returns the TMDB ids of the active movies (MovieType) or shows (ShowType) in the
// Elementum library, in storage order. Shows whose row has no ShowID are skipped, as the library views do.
func ActiveIDs(mediaType int) []int {
	field := "ID"
	if mediaType == ShowType {
		field = "ShowID"
	}
	var lis []database.LibraryItem
	if err := database.GetStormDB().Select(q.Eq("MediaType", mediaType), q.Eq("State", StateActive), q.Not(q.Eq(field, "0"))).Find(&lis); err != nil && err != storm.ErrNotFound {
		log.Infof("Could not get list of library items: %s", err)
	}

	ids := make([]int, 0, len(lis))
	for _, i := range lis {
		if i.ID != 0 && (mediaType != ShowType || i.ShowID != 0) {
			ids = append(ids, i.ID)
		}
	}
	return ids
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
func ClearPageCache(xbmcHost *xbmc.XBMCHost) {
	cacheDB := database.GetCache()
	if cacheDB != nil {
		cacheDB.DeleteWithPrefix(database.CommonBucket, []byte("page."))
	}
	xbmcHost.Refresh()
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

// ClearTraktCache deletes cached trakt data
func ClearTraktCache(xbmcHost *xbmc.XBMCHost) {
	cacheDB := database.GetCache()
	if cacheDB != nil {
		cacheDB.DeleteWithPrefix(database.CommonBucket, []byte(cache.TraktKey))
	}
	if xbmcHost != nil {
		xbmcHost.Refresh()
	}
}

// ClearTmdbCache deletes cached tmdb data
func ClearTmdbCache(xbmcHost *xbmc.XBMCHost) {
	cacheDB := database.GetCache()
	if cacheDB != nil {
		cacheDB.DeleteWithPrefix(database.CommonBucket, []byte(cache.TMDBKey))
	}
	if xbmcHost != nil {
		xbmcHost.Refresh()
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

	container, checkPath, add, removeBack := containers[0], checkMoviesPath, SyncMoviesListAdded, syncMoviesRemovedBack
	removeEnabled := config.Get().TraktSyncRemovedMoviesBack
	if t != tracker.MovieType {
		container, checkPath, add, removeBack = containers[1], checkShowsPath, SyncShowsListAdded, syncShowsRemovedBack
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

	if err := checkPath(); err != nil || config.Get().LibraryReadOnly {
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
		if err := removeBack(removed); err != nil {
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

		tmdbID := strconv.Itoa(id)

		if uid.IsDuplicateMovie(tmdbID) {
			continue
		}

		if err := writeMovieStrm(tmdbID, false); err == ErrVideoRemoved {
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

		tmdbID := strconv.Itoa(id)
		if t, ok := showsLastUpdates[show.Key()]; ok && uid.IsDuplicateShow(tmdbID) && t.After(show.UpdatedAt) {
			continue
		}
		showsLastUpdates[show.Key()] = show.UpdatedAt

		if !updating && !isUpdateNeeded && uid.IsDuplicateShow(tmdbID) {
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

// AddMovie is adding movie to the library
func AddMovie(tmdbID string, force bool) (*tmdb.Movie, error) {
	if err := checkMoviesPath(); err != nil {
		return nil, err
	}

	movie := tmdb.GetMovieByID(tmdbID, config.Get().Language)
	if movie == nil {
		return nil, fmt.Errorf("Movie with TMDB %s not found", tmdbID)
	}

	if !force && uid.IsDuplicateMovie(tmdbID) {
		ui.Toast(fmt.Sprintf("LOCALIZE[30287];;%s", movie.GetTitle()))
		return nil, fmt.Errorf("Movie already added")
	}

	if err := writeMovieStrm(tmdbID, force); err != nil {
		return movie, err
	}

	ID, _ := strconv.Atoi(tmdbID)
	if err := updateDBItem(ID, StateActive, MovieType, 0); err != nil {
		return movie, err
	}

	log.Noticef("%s added to library", movie.GetTitle())
	return movie, nil
}

// AddShow is adding show to the library
func AddShow(tmdbID string, force bool) (*tmdb.Show, error) {
	if err := checkShowsPath(); err != nil {
		return nil, err
	}

	ID, _ := strconv.Atoi(tmdbID)
	show := tmdb.GetShowByID(tmdbID, config.Get().Language)

	if !force && uid.IsDuplicateShow(tmdbID) {
		if show != nil {
			ui.Toast(fmt.Sprintf("LOCALIZE[30287];;%s", show.GetName()))
		}
		return show, fmt.Errorf("Show already added")
	}

	if !force && wasRemoved(ID, ShowType) { // before the row turns active, which hides the removal from writeShowStrm
		return show, ErrVideoRemoved
	}

	if err := updateDBItem(ID, StateActive, ShowType, ID); err != nil {
		return show, err
	}

	if err := writeShowStrm(ID, force); err != nil {
		log.Errorf("Error writing strm for a show: %s", err)
		return show, err
	}

	return show, nil
}

func GetMoviePathTitle(movie *tmdb.Movie) string {
	if movie == nil {
		return ""
	}

	movieName := movie.OriginalTitle
	if config.Get().StrmLanguage != "" && movie.Title != "" {
		movieName = movie.Title
	}

	return util.ToFileName(fmt.Sprintf("%s (%s)", movieName, strings.Split(movie.ReleaseDate, "-")[0]))
}

func GetMovieLibraryPath(movie *tmdb.Movie) (moviePath, movieStrm string) {
	// If this movie already uses any directory - we should write there, to avoid having duplicates
	paths := getMoviePathsByTMDB(movie.ID)
	if len(paths) != 0 {
		for path := range paths {
			moviePath = path
			break
		}
	}

	movieStrm = GetMoviePathTitle(movie)
	if movieStrm == "" {
		return "", ""
	}

	if moviePath == "" {
		moviePath = filepath.Join(MoviesLibraryPath(), movieStrm)
	} else {
		movieStrm = filepath.Base(strings.ReplaceAll(moviePath, "\\", "/"))
	}

	return
}

func GetShowPathTitle(show *tmdb.Show) string {
	if show == nil {
		return ""
	}

	showName := show.OriginalName
	if config.Get().StrmLanguage != "" && show.Name != "" {
		showName = show.Name
	}

	return util.ToFileName(fmt.Sprintf("%s (%s)", showName, strings.Split(show.FirstAirDate, "-")[0]))
}

func GetShowLibraryPath(show *tmdb.Show) (showPath, showStrm string) {
	// If this show already uses any directory - we should write there, to avoid having duplicates
	paths := getShowPathsByTMDB(show.ID)
	if len(paths) != 0 {
		for path := range paths {
			showPath = path
			break
		}
	}

	showStrm = GetShowPathTitle(show)
	if showStrm == "" {
		return "", ""
	}

	if showPath == "" {
		showPath = filepath.Join(ShowsLibraryPath(), showStrm)
	} else {
		showStrm = filepath.Base(strings.ReplaceAll(showPath, "\\", "/"))
	}

	return
}

func getMoviePathsByTMDB(id int) (ret map[string]bool) {
	ret = map[string]bool{}

	if m, err := uid.GetMovieByTMDB(id); err == nil {
		if m != nil && m.File != "" && !util.IsNetworkPath(m.File) && strings.HasSuffix(m.File, ".strm") {
			filePath := util.GetRealPath(m.File, &config.LibrarySubstitutions)
			if util.IsValidPath(filePath) {
				ret[filepath.Dir(filePath)] = true
			}
		}
	}

	return
}

func getShowPathsByTMDB(id int) (ret map[string]bool) {
	ret = map[string]bool{}

	if s, err := uid.GetShowByTMDB(id); err == nil {
		for _, e := range s.Episodes {
			if e != nil && e.File != "" && !util.IsNetworkPath(e.File) && strings.HasSuffix(e.File, ".strm") {
				filePath := util.GetRealPath(e.File, &config.LibrarySubstitutions)
				if util.IsValidPath(filePath) {
					ret[filepath.Dir(filePath)] = true
				}
			}
		}
	}

	return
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
		if !strings.HasSuffix(f, ".strm") || util.IsNetworkPath(f) {
			continue
		}
		if f = util.GetRealPath(f, &config.LibrarySubstitutions); !util.IsValidPath(f) {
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

		if _, err := removeStrm(strmFiles(episodeFiles(s), ShowsLibraryPath())); err != nil {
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
