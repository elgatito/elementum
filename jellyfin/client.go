package jellyfin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/elgatito/elementum/config"
)

// Update is one changed path of the mirror, UpdateType is "Created", "Modified" or "Deleted".
type Update struct {
	Path       string `json:"Path"`
	UpdateType string `json:"UpdateType"`
}

var httpClient = &http.Client{Timeout: 10 * time.Second}

// MediaUpdated tells Jellyfin which paths of the mirror changed, so it rescans just them.
// It does nothing when Jellyfin is not configured.
func MediaUpdated(updates []Update) {
	c := config.Get()
	if len(updates) == 0 || c.JellyfinURL == "" || c.JellyfinAPIKey == "" {
		return
	}
	body, _ := json.Marshal(map[string]any{"Updates": updates})
	req, err := http.NewRequest(http.MethodPost, c.JellyfinURL+"/Library/Media/Updated", bytes.NewReader(body))
	if err != nil {
		log.Warningf("Jellyfin update request: %s", err)
		return
	}
	req.Header.Set("Authorization", fmt.Sprintf("MediaBrowser Token=%q", c.JellyfinAPIKey))
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		log.Warningf("Could not tell Jellyfin about %d changes: %s", len(updates), err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		log.Warningf("Jellyfin answered %s to the update of %d paths", resp.Status, len(updates))
	}
}
