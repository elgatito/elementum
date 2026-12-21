package jellyfin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

// request calls the Jellyfin API: body (if any) goes out as JSON, a JSON answer goes into out (if any).
func request(method, path string, body, out any) error {
	c := config.Get()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.JellyfinURL+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", fmt.Sprintf("MediaBrowser Token=%q", c.JellyfinAPIKey))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("Jellyfin answered %s", resp.Status)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// MediaUpdated tells Jellyfin which paths of the mirror changed, so it rescans just them.
// It does nothing when Jellyfin is not configured.
func MediaUpdated(updates []Update) {
	c := config.Get()
	if len(updates) == 0 || c.JellyfinURL == "" || c.JellyfinAPIKey == "" {
		return
	}
	if err := request(http.MethodPost, "/Library/Media/Updated", map[string]any{"Updates": updates}, nil); err != nil {
		log.Warningf("Could not tell Jellyfin about %d changes: %s", len(updates), err)
	}
}
