package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/xbmc"
)

// The Web UI uses the history with no Kodi connected.
func TestHistoryWithoutKodi(t *testing.T) {
	db, err := database.InitStormDB(&config.Configuration{Info: &xbmc.AddonInfo{Profile: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := config.Get()
	enabled, size := c.UseTorrentHistory, c.TorrentHistorySize
	defer func() { c.UseTorrentHistory, c.TorrentHistorySize = enabled, size }()
	c.UseTorrentHistory, c.TorrentHistorySize = true, 10

	r := gin.New()
	r.GET("/history/list", HistoryWeb)
	r.GET("/history/uri", HistoryURI)
	r.GET("/history/remove", HistoryRemove)
	r.GET("/history/clear", HistoryClear)
	get := func(target string) (int, string) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		return w.Code, w.Body.String()
	}
	list := func() string { _, body := get("/history/list"); return body }

	hash := func(c string) string { return strings.Repeat(c, 40) }
	for _, h := range []string{"a", "b", "c"} {
		database.GetStorm().AddTorrentHistory(hash(h), "name "+h, []byte(`{"uri": "magnet:?xt=urn:btih:`+hash(h)+`"}`))
	}
	if body := list(); strings.Index(body, "name c") > strings.Index(body, "name a") || !strings.Contains(body, "name b") {
		t.Errorf("list, newest first = %s", body)
	}
	if code, body := get("/history/uri?infohash=" + hash("a")); code != http.StatusOK || !strings.HasPrefix(body, "magnet:?xt=urn:btih:"+hash("a")) {
		t.Errorf("uri = %d %s", code, body)
	}
	get("/history/remove?infohash=" + hash("a"))
	if body := list(); strings.Contains(body, "name a") || !strings.Contains(body, "name b") {
		t.Errorf("list after remove = %s", body)
	}
	if code, _ := get("/history/uri?infohash=" + hash("a")); code != http.StatusNotFound {
		t.Errorf("uri after remove = %d", code)
	}
	get("/history/clear")
	if body := list(); strings.Contains(body, "name") {
		t.Errorf("list after clear = %s", body)
	}
}
