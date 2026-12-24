package jsonapi

import (
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/jellyfin"
)

// Play URLs (the Jellyfin .strm files) start and wait for a playback session, then redirect to its stream link.
// Their sessions are never polled: reading the stream keeps them alive (see keepAlive), and a longer idle
// timeout than for API sessions covers a paused player.

const (
	playIdle = 10 * time.Minute
	playPoll = 250 * time.Millisecond
)

var (
	playMu sync.Mutex // one find-or-start at a time, so concurrent requests for an item share its session

	notFoundStream = failed(http.StatusNotFound, ErrorCodeNotFound, "no stream found")
	playFailed     = failed(http.StatusServiceUnavailable, ErrorCodePlaybackFailed, "the torrent could not be played")
	playTimeout    = failed(http.StatusServiceUnavailable, ErrorCodePlaybackFailed, "the torrent was not ready in time")
)

// PlayMovie plays a movie for a signed play URL.
func (Server) PlayMovie(c *gin.Context, id TmdbIdParam, p PlayMovieParams) {
	play(c, jellyfin.MoviePath(id), p.Token, &PlaybackRequest{Type: PlaybackTypeMovie, TmdbId: id}, movieSearch(c, id))
}

// PlayEpisode plays an episode for a signed play URL.
func (Server) PlayEpisode(c *gin.Context, id TmdbIdParam, season SeasonParam, episode EpisodeParam, p PlayEpisodeParams) {
	play(c, jellyfin.EpisodePath(id, season, episode), p.Token,
		&PlaybackRequest{Type: PlaybackTypeEpisode, TmdbId: id, Season: &season, Episode: &episode}, episodeSearch(c, id, season, episode))
}

func play(c *gin.Context, path, token string, req *PlaybackRequest, search searchFunc) {
	if !jellyfin.ValidToken(path, token) {
		fail(c, forbidden)
		return
	}
	if req.TmdbId < 1 || (req.Season != nil && *req.Season < 0) || (req.Episode != nil && *req.Episode < 1) {
		fail(c, bad("invalid id"))
		return
	}
	sess, f := playSession(c, req, search)
	if f != nil {
		playFail(c, f)
		return
	}

	// Buffering ends with the buffer timeout or the stall watch; this is the outer bound.
	deadline := time.NewTimer(2 * time.Duration(max(config.Get().BufferTimeout, 60)) * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(playPoll)
	defer tick.Stop()
	for {
		sessions.Lock()
		if sess.state != PlaybackStateStopped {
			sess.seen = time.Now() // nobody polls this session
		}
		state, stream := sess.state, ""
		if state == PlaybackStateReady {
			stream = streamURL(c.Request.Host, sess.id, sess.file.Index, time.Now().Add(linkTTL).Unix())
		}
		next := sessions.active // a request that chose the file replaced the session
		sessions.Unlock()

		switch {
		case state == PlaybackStateReady:
			c.Redirect(http.StatusFound, stream)
			return
		case state == PlaybackStateError:
			playFail(c, playFailed)
			return
		case state == PlaybackStateChoosingFile:
			if sess, f = playSession(c, req, search); f != nil {
				playFail(c, f)
				return
			}
			continue
		case state == PlaybackStateStopped:
			if next == nil || next.item != sess.item {
				playFail(c, playFailed)
				return
			}
			sess = next
			continue
		}
		select {
		case <-c.Request.Context().Done():
			return // the client is gone; the session stays for its retry
		case <-deadline.C:
			playFail(c, playTimeout)
			return
		case <-tick.C:
		}
	}
}

// playFail answers the error and shows the reason on the Jellyfin clients, since the player only says "failed".
func playFail(c *gin.Context, f *failure) {
	fail(c, f)
	if c.Request.Context().Err() == nil {
		jellyfin.Notify("Elementum", f.body.Error.Message)
	}
}

// playSession returns the active session for the request's item, or starts one with the first search result, the
// choice of Kodi's automatic play. A session choosing its file is restarted with the largest candidate (a season
// pack's episode file is the only candidate), like picking in the Kodi dialog; the torrent is kept.
func playSession(c *gin.Context, req *PlaybackRequest, search searchFunc) (*session, *failure) {
	playMu.Lock()
	defer playMu.Unlock()

	r := *req
	sessions.Lock()
	cur := sessions.active
	if cur != nil && cur.item == item(&r) && cur.state != PlaybackStateStopped && cur.state != PlaybackStateError {
		if cur.state != PlaybackStateChoosingFile {
			sessions.Unlock()
			return cur, nil
		}
		r = cur.req
		i := largest(cur.files)
		r.FileIndex = &i
		sessions.Unlock()
	} else {
		sessions.Unlock()
		torrents, f := findStreams(c, cacheKey(&r), search)
		switch {
		case f != nil:
			return nil, f
		case len(torrents) == 0:
			return nil, notFoundStream
		}
		r.Uri = &torrents[0].URI
	}

	sess, f := startPlayback(&r, nil)
	if f != nil {
		return nil, f
	}
	sessions.Lock()
	sess.idle = playIdle
	sessions.Unlock()
	return sess, nil
}

// largest is the torrent file index of the biggest file.
func largest(files []PlaybackFile) int {
	best := files[0]
	for _, f := range files {
		if f.SizeBytes > best.SizeBytes {
			best = f
		}
	}
	return best.Index
}
