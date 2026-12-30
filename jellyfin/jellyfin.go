// Package jellyfin connects Elementum to a Jellyfin server: the play URLs its .strm files hold, signed so that
// only links Elementum wrote start torrents, and the server it tells about library changes.
package jellyfin

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"

	"github.com/op/go-logging"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/util/ip"
)

var log = logging.MustGetLogger("jellyfin")

const keyName = "jellyfin.play_key"

// key signs play URLs. It is kept in the database: the .strm files hold the signatures across restarts.
var key = sync.OnceValue(func() []byte {
	db := database.GetCache()
	if db != nil {
		if k, err := db.GetBytes(database.CommonBucket, keyName); err == nil && len(k) == 32 {
			return k
		}
	}
	k := make([]byte, 32)
	rand.Read(k)
	if db != nil {
		if err := db.SetBytes(database.CommonBucket, keyName, k); err != nil {
			log.Warningf("Could not store the play URL key, links break on restart: %s", err)
		}
	}
	return k
})

// MoviePath is the play path of a movie.
func MoviePath(tmdbID int) string { return fmt.Sprintf("/api/play/movies/%d", tmdbID) }

// EpisodePath is the play path of an episode, by the show's TMDB id.
func EpisodePath(showID, season, episode int) string {
	return fmt.Sprintf("/api/play/shows/%d/seasons/%d/episodes/%d", showID, season, episode)
}

// Token signs a play path.
func Token(path string) string {
	m := hmac.New(sha256.New, key())
	m.Write([]byte(path))
	return hex.EncodeToString(m.Sum(nil))
}

// ValidToken tells whether token signs path.
func ValidToken(path, token string) bool {
	return hmac.Equal([]byte(Token(path)), []byte(token))
}

// BaseURL is Elementum's address as Jellyfin's clients reach it: the configured one, else the LAN address.
func BaseURL() string {
	if u := config.Get().JellyfinElementumURL; u != "" {
		return u
	}
	return ip.GetHTTPHost(nil)
}

// PlayURL is the signed URL of a play path, for a .strm file. base is BaseURL(), which can look up our address.
func PlayURL(base, path string) string {
	return base + path + "?token=" + Token(path)
}
