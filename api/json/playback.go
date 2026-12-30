package jsonapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/ui"
)

// Playback sessions drive a bittorrent.Player in External mode: no Kodi dialogs or player callbacks; its
// questions go to the client that plays (PlayerParams.UIClient).
// One session is active at a time, and its file is served by getStream behind an HMAC-signed link.

const (
	idleTimeout = 60 * time.Second
	linkTTL     = 12 * time.Hour
)

var (
	// linkKey signs stream links. It lives as long as the process, like the sessions it signs for.
	linkKey = func() []byte { k := make([]byte, 32); rand.Read(k); return k }()

	forbidden       = failed(http.StatusForbidden, ErrorCodeForbidden, "forbidden")
	sessionNotFound = failed(http.StatusNotFound, ErrorCodeNotFound, "session not found")
)

type session struct {
	id     string
	item   string          // what it plays, to reuse it for the same item (see item and playSession)
	req    PlaybackRequest // what started it, to restart it with a file chosen
	idle   time.Duration   // reaped after this long unseen; 0 means idleTimeout
	player *bittorrent.Player
	hash   string // info hash, to find the torrent while the player still adds it; "" when unknown
	state  PlaybackState
	files  []PlaybackFile   // set in choosing_file
	file   *bittorrent.File // set in ready
	resume *float64         // set in ready
	seen   time.Time        // last status or progress call
	stall  stall            // buffering progress watch
}

// stall detects a buffering torrent that makes no progress: Buffer itself has no timeout once the
// metadata is in, so a torrent without peers would stay in buffering forever.
type stall struct {
	progress float64
	since    time.Time
}

// update records the latest progress and reports whether none was made for timeout.
func (s *stall) update(progress float64, rate int, now time.Time, timeout time.Duration) bool {
	if s.since.IsZero() || progress > s.progress || rate > 0 {
		s.progress, s.since = progress, now
	}
	return now.Sub(s.since) > timeout
}

var (
	sessions = struct {
		sync.Mutex
		bts    *bittorrent.Service
		byID   map[string]*session
		active *session
	}{byID: map[string]*session{}}
	reaper sync.Once
)

// CreatePlayback validates the uri, stops the active session and starts buffering in the background.
func (Server) CreatePlayback(c *gin.Context) {
	b := body[PlaybackRequest](c)
	if b == nil {
		return
	}
	f := checkParams(nil, nil, b.Type)
	switch {
	case f != nil:
	case b.TmdbId < 1 || (b.FileIndex != nil && *b.FileIndex < 0):
		f = bad("tmdb_id must be 1 or more, file_index 0 or more")
	case b.Type == PlaybackTypeEpisode && (b.Season == nil || b.Episode == nil || *b.Season < 0 || *b.Episode < 1):
		f = bad("season (0 or more) and episode (1 or more) are required for an episode")
	case b.ClientId != nil && !ui.ClientIDRe.MatchString(*b.ClientId):
		f = bad("invalid client_id")
	case b.Uri == nil && b.ClientId == nil:
		f = bad("uri or client_id is required")
	}
	if f != nil {
		fail(c, f)
		return
	}
	var known *bittorrent.TorrentFile
	if b.Uri == nil {
		if known = knownTorrent(c.Request.Context(), b); known == nil {
			c.Status(http.StatusNoContent)
			return
		}
		b.Uri = &known.URI
	}
	sess, f := startPlayback(b, known)
	if f != nil {
		fail(c, f)
		return
	}
	sessions.Lock()
	view := sess.view(c.Request.Host)
	sessions.Unlock()
	c.JSON(http.StatusCreated, view)
}

// item identifies what a request plays, to reuse the session for the same item.
func item(b *PlaybackRequest) string { return string(b.Type) + "/" + cacheKey(b) }

// cacheKey is the key of the stream search results of the request's movie or episode.
func cacheKey(b *PlaybackRequest) string {
	if b.Type == PlaybackTypeEpisode {
		return providers.EpisodeCacheKey(b.TmdbId, *b.Season, *b.Episode)
	}
	return strconv.Itoa(b.TmdbId)
}

// knownTorrent offers the torrents Kodi's play routes offer before a search: an active one, then the one chosen
// earlier. nil means search. A request that chooses the file of the active session gets that session's torrent.
func knownTorrent(ctx context.Context, b *PlaybackRequest) *bittorrent.TorrentFile {
	magnet := func(hash string) *bittorrent.TorrentFile {
		return &bittorrent.TorrentFile{URI: "magnet:?xt=urn:btih:" + hash, InfoHash: hash}
	}
	if b.FileIndex != nil {
		sessions.Lock()
		defer sessions.Unlock()
		if cur := sessions.active; cur != nil && cur.item == item(b) && cur.hash != "" {
			return magnet(cur.hash)
		}
		return nil
	}

	id := b.TmdbId
	var active *bittorrent.Torrent
	if b.Type == PlaybackTypeEpisode {
		e := tmdb.GetEpisode(b.TmdbId, *b.Season, *b.Episode, config.Get().Language)
		if e == nil {
			return nil
		}
		id = e.ID
		active = sessions.bts.HasTorrentByEpisode(b.TmdbId, *b.Season, *b.Episode)
	} else {
		active = sessions.bts.HasTorrentByID(id)
	}
	host := ui.ForClient(*b.ClientId)
	if active != nil {
		// As in Kodi, nothing to ask about a torrent that plays already or was prepared as the next episode.
		yes := config.Get().SilentStreamStart || active.IsPlaying.Load() || (active.IsNextFile.Load() && config.Get().SmartEpisodeChoose)
		if !yes {
			yes, _ = host.Confirm(ctx, ui.Question{Title: "Elementum", Message: fmt.Sprintf("LOCALIZE[30608];;[B]%s[/B]", active.Title()), Style: ui.ConfirmFocused, Default: true})
		}
		if yes {
			return magnet(active.InfoHash())
		}
	}
	if ctx.Err() != nil {
		return nil // the client left, so its silence declines nothing
	}
	return providers.InTorrentsMap(ctx, host, strconv.Itoa(id), cacheKey(b))
}

// startPlayback starts a session for a validated request, stopping the active one, and buffers in the background.
// known is the torrent of b.Uri when it comes from Elementum's own records instead of the client.
func startPlayback(b *PlaybackRequest, known *bittorrent.TorrentFile) (*session, *failure) {
	// Same params as the Kodi /play route; for an episode TMDBId is the episode's id and ShowID the show's.
	params := bittorrent.PlayerParams{
		External: true, ContentType: string(b.Type), TMDBId: b.TmdbId, UIClient: derefOr(b.ClientId),
		OriginalIndex: -1, FileIndex: -1, NextOriginalIndex: -1, NextFileIndex: -1, MinSize: -1, KodiPosition: -1,
	}
	if b.ClientId == nil {
		params.ResumePlayback = bittorrent.ResumeYes // nobody to ask: play URLs and older apps
	}
	key := cacheKey(b)
	if b.Type == PlaybackTypeEpisode {
		params.ShowID, params.Season, params.Episode = b.TmdbId, *b.Season, *b.Episode
	}
	if b.FileIndex != nil {
		params.OriginalIndex = *b.FileIndex
	}

	cached, _ := providers.GetCachedTorrents(key)
	if known != nil {
		cached = []*bittorrent.TorrentFile{known}
	}
	uri, hash, ok := playableURI(derefOr(b.Uri), cached, config.Get().TemporaryPath)
	if !ok {
		return nil, bad("uri is not a playable stream")
	}
	params.URI = uri

	if b.Type == PlaybackTypeEpisode {
		params.TMDBId = 0 // no scrobbling without the episode id
		if e := tmdb.GetEpisode(b.TmdbId, *b.Season, *b.Episode, config.Get().Language); e != nil {
			params.TMDBId = e.ID
		}
	}

	player := bittorrent.NewPlayer(sessions.bts, params, nil)
	// Reuse a running torrent like the Kodi /play route; this is also how a re-POST from choosing_file keeps it.
	var t *bittorrent.Torrent
	if hash != "" {
		t = sessions.bts.GetTorrentByHash(hash)
	} else {
		t = sessions.bts.GetTorrentByURI(uri)
	}
	if t != nil {
		player.Params().ResumeHash = t.InfoHash()
		player.SetTorrent(t) // before the old session stops, so it doesn't remove the shared torrent
	}

	sess := &session{id: rand.Text(), item: item(b), req: *b, player: player, hash: hash, state: PlaybackStateResolving, seen: time.Now()}
	sessions.Lock()
	sess.activate()
	sessions.Unlock()

	reaper.Do(func() { go reapLoop() })
	go run(sess, t)
	return sess, nil
}

// run buffers the session's file and records the outcome.
func run(sess *session, reused *bittorrent.Torrent) {
	p := sess.player
	if reused != nil && !reused.HasMetadata() {
		reused.WaitForMetadata(ui.For(nil), reused.InfoHash())
	}
	err := p.Buffer()
	var files []PlaybackFile
	if errors.Is(err, bittorrent.ErrChooseFile) {
		files = candidates(p)
	}

	sessions.Lock()
	defer sessions.Unlock()
	if sess.state == PlaybackStateStopped || sess.state == PlaybackStateError {
		return // stop closed the player, or the stall watchdog failed the session
	}
	sess.settle(err, p.ChosenFile(), files, resumePoint(p.Params()))
	if sess.state == PlaybackStateError {
		go p.Close() // like the Kodi /play route after a failed Buffer
	}
}

// settle moves a resolving session to its state after Buffer returned err.
func (sess *session) settle(err error, file *bittorrent.File, files []PlaybackFile, resume *float64) {
	switch {
	case err == nil && file != nil:
		sess.state, sess.file, sess.resume = PlaybackStateReady, file, resume
	case errors.Is(err, bittorrent.ErrChooseFile) && len(files) > 0:
		sess.state, sess.files = PlaybackStateChoosingFile, files
	default:
		log.Warningf("Playback session %s failed: %v", sess.id, err)
		sess.state = PlaybackStateError
	}
}

// candidates lists the files the Kodi picker would offer; Index is the torrent file index (OriginalIndex).
func candidates(p *bittorrent.Player) []PlaybackFile {
	t := p.GetTorrent()
	choices, _, err := t.GetCandidateFiles(p)
	if err != nil {
		return nil
	}
	all := t.GetFiles()
	files := make([]PlaybackFile, 0, len(choices))
	for _, c := range choices {
		f := all[c.Index]
		files = append(files, PlaybackFile{Index: f.Index, Name: c.DisplayName, SizeBytes: f.Size})
	}
	return files
}

// resumePoint is the position the Kodi player would seek to: the stored resume, else the Kodi library or
// tracker progress that GetIdent found. None when the user turned Elementum's resume off ("by Kodi") or chose to
// start over.
func resumePoint(p *bittorrent.PlayerParams) *float64 {
	if config.Get().PlayResumeAction == 0 || p.ResumePlayback == bittorrent.ResumeNo {
		return nil
	}
	v := p.ResumePosition()
	if v < 0 {
		return nil
	}
	return &v
}

// activate makes sess the one active session, stopping the previous one; sessions must be locked.
func (sess *session) activate() {
	if old := sessions.active; old != nil {
		old.stop()
	}
	sessions.active = sess
	sessions.byID[sess.id] = sess
}

// stop ends the session; sessions must be locked. Close removes the torrent the way Kodi's stop does,
// following the keep/delete settings ("ask" asks the client that plays, and means keep when it is gone).
func (sess *session) stop() {
	if sess.state == PlaybackStateStopped {
		return
	}
	sess.state = PlaybackStateStopped
	if sessions.active == sess {
		sessions.active = nil
	}
	if sess.player != nil {
		go sess.player.Close()
	}
}

func reapLoop() {
	for now := range time.Tick(5 * time.Second) {
		reap(now)
	}
}

// reap stops and forgets sessions without a status or progress call for idleTimeout.
func reap(now time.Time) {
	sessions.Lock()
	defer sessions.Unlock()
	for id, sess := range sessions.byID {
		if now.Sub(sess.seen) > max(sess.idle, idleTimeout) {
			sess.stop()
			delete(sessions.byID, id)
		} else if sess.state == PlaybackStateResolving {
			sess.checkStall(now)
		}
	}
}

// stallLimit is how long a buffering torrent may make no progress; 0 means do not watch (the buffer timeout is
// off, or libtorrent is checking files, which shows no download).
func stallLimit(bufferTimeout, torrentState int) time.Duration {
	if bufferTimeout <= 0 || torrentState == bittorrent.StatusChecking {
		return 0
	}
	return max(time.Duration(bufferTimeout)*time.Second, 60*time.Second)
}

// checkStall fails a session whose torrent has its metadata but stopped making buffering progress; sessions
// must be locked. The closed player makes Buffer return, and the error stays. A session without a known info
// hash (an HTTP .torrent link) can't be found before Buffer returns, so it is not watched.
func (sess *session) checkStall(now time.Time) {
	t := sess.torrent()
	if t == nil || !t.HasMetadata() {
		return
	}
	limit := stallLimit(config.Get().BufferTimeout, t.GetState())
	if limit == 0 || sess.player.Asking() {
		sess.stall = stall{}
		return
	}
	if sess.stall.update(t.GetBufferProgress(), int(t.GetStatus().DownloadPayloadRate), now, limit) {
		log.Warningf("Playback session %s made no buffering progress for %s", sess.id, limit)
		sess.state = PlaybackStateError
		go sess.player.Close()
	}
}

func (sess *session) view(host string) PlaybackSession {
	v := PlaybackSession{Id: sess.id, State: sess.state, ResumeS: sess.resume}
	switch sess.state {
	case PlaybackStateChoosingFile:
		v.Files = &sess.files
	case PlaybackStateError:
		v.Error = &ErrorBody{Code: ErrorCodePlaybackFailed, Message: "the torrent could not be played"}
	case PlaybackStateReady:
		v.BufferProgress = 100
		u := streamURL(host, sess.id, sess.file.Index, time.Now().Add(linkTTL).Unix())
		v.StreamUrl = &u
	}
	if t := sess.torrent(); t != nil {
		st := t.GetStatus()
		v.DownloadRate, v.Seeds, v.Peers = int64(st.DownloadPayloadRate), int32(st.NumSeeds), int32(st.NumPeers)
		if v.State == PlaybackStateResolving && t.HasMetadata() {
			v.State = PlaybackStateBuffering
		}
		if v.State == PlaybackStateBuffering {
			v.BufferProgress = float32(min(max(t.GetBufferProgress(), 0), 100))
		}
	}
	return v
}

// torrent finds the session's running torrent, nil when there is none (yet).
func (sess *session) torrent() *bittorrent.Torrent {
	switch {
	case sess.player == nil || sess.state == PlaybackStateStopped || sess.state == PlaybackStateError:
		return nil
	case sess.hash != "":
		return sessions.bts.GetTorrentByHash(sess.hash)
	case sess.state != PlaybackStateResolving:
		return sess.player.GetTorrent() // Buffer has returned, so this no longer races
	}
	return nil
}

// GetPlayback reports the session state and keeps it alive.
func (Server) GetPlayback(c *gin.Context, id SessionIdParam) {
	sessions.Lock()
	sess := sessions.byID[id]
	var view PlaybackSession
	if sess != nil {
		if sess.state != PlaybackStateStopped {
			sess.seen = time.Now()
		}
		view = sess.view(c.Request.Host)
	}
	sessions.Unlock()
	if sess == nil {
		fail(c, sessionNotFound)
		return
	}
	c.JSON(http.StatusOK, view)
}

// DeletePlayback stops the session and removes its torrent.
func (Server) DeletePlayback(c *gin.Context, id SessionIdParam) {
	sessions.Lock()
	sess := sessions.byID[id]
	if sess != nil {
		sess.stop()
		delete(sessions.byID, id)
	}
	sessions.Unlock()
	if sess == nil {
		fail(c, sessionNotFound)
		return
	}
	c.Status(http.StatusNoContent)
}

// ReportPlaybackProgress keeps the session alive and, once playing, stores the resume point and scrobbles.
func (Server) ReportPlaybackProgress(c *gin.Context, id SessionIdParam) {
	b := body[PlaybackProgress](c)
	if b == nil {
		return
	}
	if b.PositionS < 0 || b.DurationS < 0 {
		fail(c, bad("position_s and duration_s must be 0 or more"))
		return
	}
	sessions.Lock()
	sess := sessions.byID[id]
	found := sess != nil && sess.state != PlaybackStateStopped
	if found {
		sess.seen = time.Now()
		if sess.state == PlaybackStateReady && sess.player != nil {
			sess.player.UpdateExternal(b.PositionS, b.DurationS, b.Paused)
		}
	}
	sessions.Unlock()
	if !found {
		fail(c, sessionNotFound)
		return
	}
	c.Status(http.StatusNoContent)
}

// sign is hex(HMAC-SHA256(key, id + "/" + file_index + "/" + exp)).
func sign(id string, fileIndex int, exp int64) string {
	m := hmac.New(sha256.New, linkKey)
	fmt.Fprintf(m, "%s/%d/%d", id, fileIndex, exp)
	return hex.EncodeToString(m.Sum(nil))
}

// streamURL is the signed getStream link on the host the client used to reach the API.
func streamURL(host, id string, fileIndex int, exp int64) string {
	return fmt.Sprintf("http://%s/api/stream/%s/%d?exp=%d&sig=%s", host, id, fileIndex, exp, sign(id, fileIndex, exp))
}

// keepAlive marks the session seen while ctx (an open stream request) lives, and once more when it ends.
func keepAlive(ctx context.Context, sess *session) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		sessions.Lock()
		if sess.state != PlaybackStateStopped {
			sess.seen = time.Now()
		}
		sessions.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// streamFS is the file system GetStream serves from: the torrents, as for /files/.
var streamFS = func(r *http.Request) http.FileSystem { return bittorrent.NewTorrentFS(sessions.bts, r) }

// videoTypes are set explicitly: Go's MIME table lacks most video types and sniffing calls Matroska "video/webm".
var videoTypes = map[string]string{
	".mkv": "video/x-matroska", ".mp4": "video/mp4", ".m4v": "video/x-m4v", ".avi": "video/x-msvideo",
	".webm": "video/webm", ".ts": "video/mp2t", ".m2ts": "video/mp2t", ".mov": "video/quicktime",
	".wmv": "video/x-ms-wmv", ".mpg": "video/mpeg", ".mpeg": "video/mpeg", ".flv": "video/x-flv",
}

// GetStream serves the session's chosen file to a valid signed link, with the same Range-capable handler as
// /files/ (GET and HEAD). Every rejection is the same 403.
func (Server) GetStream(c *gin.Context, id SessionIdParam, fileIndex int, p GetStreamParams) {
	var path string
	var seen *session
	if hmac.Equal([]byte(p.Sig), []byte(sign(id, fileIndex, p.Exp))) && time.Now().Unix() <= p.Exp {
		sessions.Lock()
		if sess := sessions.byID[id]; sess != nil && sess.state == PlaybackStateReady && sess.file.Index == fileIndex {
			path, seen = sess.file.Path, sess
		}
		sessions.Unlock()
	}
	if path == "" {
		fail(c, forbidden)
		return
	}
	// Players of play URLs never poll the session, so reading the stream is what keeps it alive.
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	go keepAlive(ctx, seen)
	if ct := videoTypes[strings.ToLower(filepath.Ext(path))]; ct != "" {
		c.Header("Content-Type", ct) // else FileServer picks one by extension or content
	}
	c.Header("Connection", "close") // as /files/
	r := c.Request.Clone(c.Request.Context())
	r.URL.Path, r.URL.RawPath = "/"+filepath.ToSlash(path), ""
	http.FileServer(streamFS(r)).ServeHTTP(c.Writer, r)
}

var torrentFileName = regexp.MustCompile(`^([0-9a-f]{40})(-[0-9a-f]{8})?\.torrent$`) // see TorrentFile.GenerateFileName

// playableURI checks the client's uri, a trust boundary: adding a torrent reads any local path and fetches
// any http URL (including "|header=value" suffixes). A uri from the stream search cache is used as is; a
// magnet is rebuilt from its info hash, keeping only its name and udp/http(s) trackers; a local path must be a .torrent
// Elementum saved in its temp folder. Anything else is refused. It returns the uri to add and its info hash
// ("" when unknown).
func playableURI(uri string, cached []*bittorrent.TorrentFile, tempPath string) (string, string, bool) {
	hash := magnetHash(uri)
	for _, t := range cached {
		if t.URI == uri || (hash != "" && strings.EqualFold(t.InfoHash, hash)) {
			return t.URI, strings.ToLower(t.InfoHash), true
		}
	}
	if hash != "" {
		u, _ := url.Parse(uri) // magnetHash parsed it already
		q, keep := u.Query(), url.Values{}
		if dn := q.Get("dn"); dn != "" {
			keep.Set("dn", dn)
		}
		for _, tr := range q["tr"] {
			if scheme, _, _ := strings.Cut(tr, "://"); scheme == "udp" || scheme == "http" || scheme == "https" {
				keep.Add("tr", tr)
			}
		}
		magnet := "magnet:?xt=urn:btih:" + hash
		if len(keep) > 0 {
			magnet += "&" + keep.Encode()
		}
		return magnet, hash, true
	}
	if m := torrentFileName.FindStringSubmatch(filepath.Base(uri)); tempPath != "" && m != nil && uri == filepath.Join(tempPath, m[0]) {
		return uri, m[1], true
	}
	return "", "", false
}

// magnetHash returns the lower-case hex info hash of a magnet with exactly one valid btih, else "".
func magnetHash(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "magnet" {
		return ""
	}
	xt := u.Query()["xt"]
	if len(xt) != 1 || !strings.HasPrefix(xt[0], "urn:btih:") {
		return ""
	}
	h := strings.TrimPrefix(xt[0], "urn:btih:")
	if b, err := hex.DecodeString(h); err == nil && len(b) == 20 {
		return hex.EncodeToString(b)
	}
	if b, err := base32.StdEncoding.DecodeString(strings.ToUpper(h)); err == nil && len(b) == 20 {
		return hex.EncodeToString(b)
	}
	return ""
}
