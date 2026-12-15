package jellyfin

import (
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/ui"
)

const (
	sessionWindow = 10 * time.Minute
	userIDTTL     = time.Minute
	messageMs     = 5000
)

var userCache struct {
	sync.Mutex
	id string
	at time.Time
}

func init() {
	// Package init runs before main, so the notifier exists before any toast.
	// Toasts may hold LOCALIZE[...] keys, which only Kodi resolves itself.
	ui.AddNotifier(func(n ui.Notice) {
		lang := ui.InterfaceLanguage()
		Notify(ui.Translate(lang, n.Title), ui.Translate(lang, n.Message))
	})
}

// Notify shows a message on the Jellyfin clients of the synced user. It never blocks the caller and does nothing
// when Jellyfin is not configured.
func Notify(title, text string) {
	if c := config.Get(); c.JellyfinURL == "" || c.JellyfinAPIKey == "" {
		return
	}
	go notify(title, text)
}

func cachedUserID() (string, error) {
	userCache.Lock()
	defer userCache.Unlock()
	if userCache.id != "" && time.Since(userCache.at) < userIDTTL {
		return userCache.id, nil
	}
	id, err := UserID()
	if err == nil {
		userCache.id, userCache.at = id, time.Now()
	}
	return id, err
}

func notify(title, text string) {
	uid, err := cachedUserID()
	if err != nil {
		log.Debugf("Jellyfin message: no user: %s", err)
		return
	}
	var sessions []struct {
		ID                    string
		SupportsRemoteControl bool
	}
	q := url.Values{"controllableByUserId": {uid}, "activeWithinSeconds": {strconv.Itoa(int(sessionWindow.Seconds()))}}
	if err := request(http.MethodGet, "/Sessions?"+q.Encode(), nil, &sessions); err != nil {
		log.Debugf("Jellyfin message: listing sessions: %s", err)
		return
	}
	msg := map[string]any{"Header": title, "Text": text, "TimeoutMs": messageMs}
	for _, s := range sessions {
		if !s.SupportsRemoteControl {
			continue
		}
		if err := request(http.MethodPost, "/Sessions/"+url.PathEscape(s.ID)+"/Message", msg, nil); err != nil {
			log.Debugf("Jellyfin message to session %s: %s", s.ID, err)
		}
	}
}
