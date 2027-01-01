package jsonapi

import (
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/ui"
)

// Torrents go through the same Service and Torrent calls as the Kodi /torrents routes (api/torrents.go),
// minus the Kodi list items and dialogs.

var (
	hashRe        = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	badHash       = bad("info_hash must be 40 hex characters")
	torrentAbsent = failed(http.StatusNotFound, ErrorCodeNotFound, "torrent not found")

	// Indexed by bittorrent.Status*.
	torrentStates = []TorrentState{
		TorrentStateQueued, TorrentStateChecking, TorrentStateFinding, TorrentStateDownloading, TorrentStateFinished,
		TorrentStateSeeding, TorrentStateAllocating, TorrentStateStalled, TorrentStatePaused, TorrentStateBuffering, TorrentStatePlaying,
	}
)

// torrentInfo is what the DTO needs from a running torrent, so the mapping can be tested without libtorrent.
type torrentInfo struct {
	hash, name             string
	size                   int64
	percent                float64 // 0-100, as Torrent.GetProgress
	state                  int     // bittorrent.Status*
	paused                 bool
	down, up, seeds, peers int
	added                  time.Time
	stats                  torrentStats
	db                     *database.BTItem
	players                int32
}

// torrentStats are the totals of a torrent, from libtorrent's counters.
type torrentStats struct {
	downloaded, uploaded                           int64
	seedsTotal, peersTotal                         int
	activeSeconds, finishedSeconds, seedingSeconds int
}

func toTorrent(i torrentInfo) Torrent {
	t := Torrent{
		InfoHash: strings.ToLower(i.hash), Name: i.name, SizeBytes: i.size,
		Progress: min(max(i.percent/100, 0), 1), DownloadRate: i.down, UploadRate: i.up, Seeds: i.seeds, Peers: i.peers,
		State: TorrentStateQueued, Paused: i.paused, AddedAt: i.added.Unix(), HasPlayer: i.players > 0,
	}
	s := i.stats
	t.DownloadedBytes, t.UploadedBytes, t.SeedsTotal, t.PeersTotal, t.SeedingTimeS = s.downloaded, s.uploaded, s.seedsTotal, s.peersTotal, s.seedingSeconds
	if s.downloaded > 0 {
		t.Ratio = float64(s.uploaded) / float64(s.downloaded)
	}
	if active := s.activeSeconds - s.finishedSeconds; active > 1 {
		t.TimeRatio = float64(s.finishedSeconds) / float64(active)
	}
	if t.Progress == 1 && t.SeedingTimeS == 0 {
		t.SeedingTimeS = s.finishedSeconds
	}
	if i.state >= 0 && i.state < len(torrentStates) {
		t.State = torrentStates[i.state]
	}
	if t.Name == "" { // a magnet without metadata
		t.Name = t.InfoHash
	}
	if d := i.db; d != nil {
		switch {
		case d.Type == "movie" && d.ID > 0:
			t.TmdbId, t.MediaType = ptr(d.ID), ptr(TorrentMediaTypeMovie)
		case (d.Type == "show" || d.Type == "episode") && d.ShowID > 0: // the show's id: the torrent is for one of its episodes
			t.TmdbId, t.MediaType, t.Season, t.Episode = ptr(d.ShowID), ptr(TorrentMediaTypeEpisode), ptr(d.Season), positive(d.Episode)
		}
	}
	return t
}

func (Server) ListTorrents(c *gin.Context) {
	torrents := sessions.bts.GetTorrents()
	out := make([]Torrent, 0, len(torrents))
	for _, t := range torrents {
		if t == nil || t.Closer.IsSet() || sessions.bts.Closer.IsSet() {
			continue
		}
		st, state := t.FreshStatus(), t.GetSmartState()
		_, seedsTotal, _, peersTotal := t.GetConnections()
		out = append(out, toTorrent(torrentInfo{
			hash: t.InfoHash(), name: t.Name(), size: t.Length(), percent: t.GetProgress(), state: state,
			// state is paused for the Kodi-wide "pause all" too, so the flag follows it
			paused: st.Paused || state == bittorrent.StatusPaused, down: st.DownloadRate, up: st.UploadRate, seeds: st.NumSeeds, peers: st.NumPeers,
			added: t.GetAddedTime(), db: t.GetDBItem(), players: t.PlayerAttached.Load(),
			stats: torrentStats{
				downloaded: int64(st.AllTimeDownload), uploaded: int64(st.AllTimeUpload), seedsTotal: seedsTotal, peersTotal: peersTotal,
				activeSeconds: int(st.ActiveTime), finishedSeconds: int(st.FinishedTime), seedingSeconds: int(st.SeedingTime),
			},
		}))
	}
	c.JSON(http.StatusOK, out)
}

// findTorrent validates the hash and looks the torrent up; exactly one of the results is set.
func findTorrent(hash string) (*bittorrent.Torrent, *failure) {
	if !hashRe.MatchString(hash) {
		return nil, badHash
	}
	if t := sessions.bts.GetTorrentByHash(strings.ToLower(hash)); t != nil {
		return t, nil
	}
	return nil, torrentAbsent
}

// torrentAction runs do on the torrent and answers 204, or the lookup's failure.
func torrentAction(c *gin.Context, hash string, do func(*bittorrent.Torrent)) {
	t, f := findTorrent(hash)
	if f != nil {
		fail(c, f)
		return
	}
	do(t)
	c.Status(http.StatusNoContent)
}

func (Server) PauseTorrent(c *gin.Context, hash InfoHashParam) {
	torrentAction(c, hash, (*bittorrent.Torrent).Pause)
}

func (Server) ResumeTorrent(c *gin.Context, hash InfoHashParam) {
	torrentAction(c, hash, func(t *bittorrent.Torrent) {
		if sessions.bts.IsPaused() { // Kodi's "pause all" would keep the torrent paused
			sessions.bts.Resume()
		}
		t.Resume()
	})
}

func (Server) RecheckTorrent(c *gin.Context, hash InfoHashParam) {
	torrentAction(c, hash, (*bittorrent.Torrent).ForceRecheck)
}

// addWait is how long AddTorrent waits for a magnet's metadata before it answers.
const addWait = 20 * time.Second

// AddTorrent adds a torrent to download, as api.AddTorrent does for Kodi and the Web UI.
func (Server) AddTorrent(c *gin.Context) {
	b := body[TorrentNew](c)
	if b == nil {
		return
	}
	var cached []*bittorrent.TorrentFile
	if i := b.Item; i != nil {
		if f := checkItem(i); f != nil {
			fail(c, f)
			return
		}
		switch {
		case i.MediaType == TorrentItemMediaTypeMovie:
			cached, _ = providers.GetCachedTorrents(strconv.Itoa(i.TmdbId))
		case i.Episode != nil:
			cached, _ = providers.GetCachedTorrents(providers.EpisodeCacheKey(i.TmdbId, *i.Season, *i.Episode))
		}
	}
	uri, hash, ok := playableURI(b.Uri, cached, config.Get().TemporaryPath)
	if !ok {
		fail(c, bad("uri must be a magnet or a result of the item's stream search"))
		return
	}
	old, allFiles := sessions.bts.GetTorrentByHash(hash), derefOr(b.AllFiles)
	if old != nil && old.IsMemoryStorage() {
		fail(c, bad("the torrent plays from memory now and is not kept: add it after the playback"))
		return
	}
	if old != nil && (!old.HasMetadata() || b.Item == nil && !allFiles) {
		c.JSON(http.StatusCreated, TorrentAdded{InfoHash: hash, Status: TorrentAddedStatusExists})
		return
	}
	if config.Get().DownloadPath == "." {
		fail(c, bad("the download folder is not set"))
		return
	}
	var id int
	var item database.BTItem
	if b.Item != nil {
		if id, item = assignedItem(b.Item); id == 0 {
			fail(c, tmdbNotFound)
			return
		}
	}

	// Its own goroutine: a client that leaves does not stop the download it asked for
	type result struct {
		added TorrentAdded
		err   error
	}
	done := make(chan result, 1)
	go func(bts *bittorrent.Service) {
		added, err := addTorrent(bts, old, uri, id, item, allFiles)
		if err != nil {
			log.Errorf("Could not add torrent: %s", err)
		}
		done <- result{added, err}
	}(sessions.bts)

	select {
	case r := <-done:
		if r.err != nil {
			fail(c, failed(http.StatusInternalServerError, ErrorCodeInternalError, "could not add the torrent"))
			return
		}
		c.JSON(http.StatusCreated, r.added)
	case <-time.After(addWait):
		c.JSON(http.StatusCreated, TorrentAdded{InfoHash: hash, Status: TorrentAddedStatusResolving})
	case <-c.Request.Context().Done():
	}
}

// addTorrent adds the torrent to file storage, unless t is given, and chooses what more of it to download; id 0 when it is
// for nothing known.
func addTorrent(bts *bittorrent.Service, t *bittorrent.Torrent, uri string, id int, item database.BTItem, allFiles bool) (TorrentAdded, error) {
	if t == nil {
		var err error
		if t, err = bts.AddTorrent(nil, bittorrent.AddOptions{URI: uri, DownloadStorage: config.StorageFile, FirstTime: true, AddedTime: time.Now()}); err != nil {
			return TorrentAdded{}, err
		}
	}
	// A removal or the shutdown ends the wait for metadata without an error
	if t.Closer.IsSet() || !t.HasMetadata() {
		return TorrentAdded{}, errors.New("closed before its metadata came")
	}
	// Before the files are chosen, which are saved to this entry
	hash := t.InfoHash()
	if id != 0 || database.GetStorm().GetBTItem(hash) == nil {
		if err := assign(bts, t, id, item); err != nil {
			log.Errorf("Could not save torrent %s: %s", hash, err)
		}
	}

	status := TorrentAddedStatusDownloading
	if allFiles {
		t.DownloadAllFiles()
	} else if file, err := t.ChooseFileFor(id, item); err == nil && file != nil {
		t.DownloadFile(file)
	} else {
		log.Infof("No file of %s is chosen: %v", t.Name(), err)
		status = TorrentAddedStatusChooseFiles
		// Resume data of an earlier download keeps its files selected
		for _, f := range t.DownloadingFiles() {
			f.Selected = true
		}
	}
	t.SaveDBFiles()
	if status == TorrentAddedStatusDownloading {
		t.Resume() // one that was here can be paused, also by a seeding limit
	}
	return TorrentAdded{InfoHash: hash, Status: status}, nil
}

// assign saves what the torrent is for, and keeps its files and the search it was found by.
func assign(bts *bittorrent.Service, t *bittorrent.Torrent, id int, item database.BTItem) error {
	hash, files, query := t.InfoHash(), []string{}, t.Name()
	if old := database.GetStorm().GetBTItem(hash); old != nil {
		files, query = old.Files, old.Query
	}
	if id != 0 {
		bts.LinkTorrent(id, hash, t.GetMetadata())
	}
	err := database.GetStorm().UpdateBTItem(hash, id, item.Type, files, query, item.ShowID, item.Season, item.Episode)
	t.FetchDBItem()
	return err
}

// checkItem validates what a torrent is said to be for.
func checkItem(b *TorrentItem) *failure {
	episode := b.MediaType == TorrentItemMediaTypeEpisode
	f := checkParams(nil, nil, b.MediaType)
	switch {
	case f != nil:
	case b.TmdbId < 1:
		f = bad("tmdb_id must be 1 or more")
	case episode && (b.Season == nil || *b.Season < 0):
		f = bad("season is required for an episode")
	case episode && b.Episode != nil && *b.Episode < 1:
		f = bad("episode must be 1 or more")
	}
	return f
}

// AssignTorrent also changes what the torrent is known to be for, which its files are played, listed and moved by.
func (Server) AssignTorrent(c *gin.Context, hash InfoHashParam) {
	b := body[TorrentItem](c)
	if b == nil {
		return
	}
	f := checkItem(b)
	var t *bittorrent.Torrent
	if f == nil {
		t, f = findTorrent(hash)
	}
	if f != nil {
		fail(c, f)
		return
	}
	if !t.HasMetadata() { // nothing to keep for playing it later
		fail(c, bad("the torrent has no metadata yet"))
		return
	}
	id, item := assignedItem(b)
	if id == 0 {
		fail(c, tmdbNotFound)
		return
	}
	if err := assign(sessions.bts, t, id, item); err != nil {
		log.Errorf("Could not assign torrent %s: %s", t.InfoHash(), err)
		fail(c, failed(http.StatusInternalServerError, ErrorCodeInternalError, "could not save"))
		return
	}
	c.Status(http.StatusNoContent)
}

// assignedItem looks up the TMDB id of the movie, season or episode; 0 when there is none.
func assignedItem(b *TorrentItem) (id int, item database.BTItem) {
	lang := config.Get().Language
	item.Type = string(b.MediaType)
	switch {
	case b.MediaType == TorrentItemMediaTypeMovie:
		if m := tmdb.GetMovie(b.TmdbId, lang); m != nil {
			id = m.ID
		}
		return
	case b.Episode == nil:
		if s := tmdb.GetSeason(b.TmdbId, *b.Season, lang, false); s != nil {
			id = s.ID
		}
	default:
		if e := tmdb.GetEpisode(b.TmdbId, *b.Season, *b.Episode, lang); e != nil {
			id = e.ID
		}
		item.Episode = *b.Episode
	}
	item.ShowID, item.Season = b.TmdbId, *b.Season
	return
}

// PauseAllTorrents pauses the whole session, as Kodi's "pause all" does; a torrent's own state is kept.
func (Server) PauseAllTorrents(c *gin.Context) {
	sessions.bts.Pause()
	c.Status(http.StatusNoContent)
}

func (Server) ResumeAllTorrents(c *gin.Context) {
	sessions.bts.Resume()
	c.Status(http.StatusNoContent)
}

func (Server) ListTorrentFiles(c *gin.Context, hash InfoHashParam) {
	t, f := findTorrent(hash)
	if f != nil {
		fail(c, f)
		return
	}
	downloading := map[int]bool{}
	for _, file := range t.DownloadingFiles() {
		downloading[file.Index] = true
	}
	out := TorrentFiles{Switchable: !t.IsMemoryStorage(), Files: []TorrentFile{}}
	for _, file := range t.GetFiles() {
		out.Files = append(out.Files, TorrentFile{Index: file.Index, Path: file.Path, SizeBytes: file.Size, Download: downloading[file.Index]})
	}
	slices.SortFunc(out.Files, func(a, b TorrentFile) int { return strings.Compare(a.Path, b.Path) })
	c.JSON(http.StatusOK, out)
}

// SetTorrentFile starts or stops downloading of one file.
func (Server) SetTorrentFile(c *gin.Context, hash InfoHashParam, index int) {
	b := body[TorrentFileChange](c)
	if b == nil {
		return
	}
	t, f := findTorrent(hash)
	if f != nil {
		fail(c, f)
		return
	}
	file := t.GetFileByIndex(index)
	switch {
	case file == nil:
		fail(c, failed(http.StatusNotFound, ErrorCodeNotFound, "file not found"))
		return
	case t.IsMemoryStorage():
		fail(c, bad("files of a torrent in memory storage cannot be switched"))
		return
	case b.Download:
		t.DownloadFile(file)
	default:
		t.UnDownloadFile(file)
	}
	t.SaveDBFiles()
	c.Status(http.StatusNoContent)
}

// RemoveTorrent drops the torrent with no Kodi host, so nothing is asked: the data goes only with delete_files.
// A playback session on the torrent is stopped after the removal (not before: the player's own Close would
// remove the torrent first, by the keep-files settings, and ignore delete_files).
func (Server) RemoveTorrent(c *gin.Context, hash InfoHashParam, p RemoveTorrentParams) {
	torrentAction(c, hash, func(t *bittorrent.Torrent) {
		deleteFiles := p.DeleteFiles != nil && *p.DeleteFiles
		sessions.bts.RemoveTorrent(ui.For(nil), t, bittorrent.RemoveOptions{ForceDrop: true, ForceDelete: deleteFiles, ForceKeepTorrentData: !deleteFiles})

		stopSessions(func(sess *session) bool {
			return sess.hash == t.InfoHash() || (sess.state != PlaybackStateResolving && sess.player != nil && sess.player.GetTorrent() == t)
		})
	})
}

// stopSessions stops and forgets the sessions for which uses is true.
func stopSessions(uses func(*session) bool) {
	sessions.Lock()
	defer sessions.Unlock()
	for id, sess := range sessions.byID {
		if uses(sess) {
			sess.stop()
			delete(sessions.byID, id)
		}
	}
}
