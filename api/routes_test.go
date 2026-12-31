package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elgatito/elementum/config"

	"github.com/gin-gonic/gin"
)

func TestSameSiteAndCORS(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CORS(), SameSite())
	ok := func(c *gin.Context) { c.String(http.StatusOK, "ok") }
	r.GET("/shutdown", ok)
	r.GET("/web/", ok)
	r.GET("/api/system/info", ok)
	r.GET("/api/settings", ok)
	r.GET("/api/iptv/sources", ok)
	r.GET("/webui/torrents", ok)

	call := func(method, path string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Host = "192.168.1.10:65220"
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	for name, c := range map[string]struct {
		path    string
		headers map[string]string
		want    int
	}{
		"Kodi and scripts send no browser headers": {"/shutdown", nil, http.StatusOK},
		"the Web UI calls its own server":          {"/shutdown", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		"typed in the address bar":                 {"/web/", map[string]string{"Sec-Fetch-Site": "none"}, http.StatusOK},
		"another service on the same machine":      {"/shutdown", map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusOK},
		"a page on the internet":                   {"/shutdown", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		"an old browser with a foreign Origin":     {"/shutdown", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		"an old browser on the same host":          {"/shutdown", map[string]string{"Origin": "http://192.168.1.10:65220"}, http.StatusOK},
		"a sandboxed page":                         {"/shutdown", map[string]string{"Origin": "null"}, http.StatusForbidden},
		"the JSON API is for other apps":           {"/api/system/info", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "file://"}, http.StatusOK},
		"the Web UI's copy of the API is not":      {"/webui/torrents", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		"settings are not for other web sites":     {"/api/settings", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, http.StatusForbidden},
		"nor are IPTV playlists":                   {"/api/iptv/sources", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, http.StatusForbidden},
		"nor for a sandboxed page":                 {"/api/settings", map[string]string{"Origin": "null", "User-Agent": "Mozilla/5.0 (X11; Linux x86_64)"}, http.StatusForbidden},
		"nor for a web page on a TV":               {"/api/settings", map[string]string{"Origin": "https://evil.example", "User-Agent": "Mozilla/5.0 (SMART-TV; Tizen 6.0)"}, http.StatusForbidden},
		"but for the TV app":                       {"/api/settings", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "file://", "User-Agent": "Mozilla/5.0 (SMART-TV; Tizen 6.0)"}, http.StatusOK},
	} {
		if w := call(http.MethodGet, c.path, c.headers); w.Code != c.want {
			t.Errorf("%s: %d, want %d", name, w.Code, c.want)
		}
	}

	// CORS only on the JSON API
	if w := call(http.MethodGet, "/api/system/info", nil); w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Error("no CORS on the API")
	}
	if w := call(http.MethodOptions, "/api/system/info", nil); w.Code != http.StatusNoContent {
		t.Errorf("API preflight: %d", w.Code)
	}
	if w := call(http.MethodGet, "/shutdown", nil); w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS on a Kodi route")
	}
}

// The login or the password alone is enough to set.
func TestAuth(t *testing.T) {
	args := config.Args
	defer func() { config.Args = args }()
	r := gin.New()
	r.Use(Auth())
	r.GET("/info", func(*gin.Context) {})
	r.GET("/api/x", func(*gin.Context) {}) // the JSON API checks it itself

	for _, c := range []struct {
		login, password, path, gotLogin, gotPassword string
		want                                         int
	}{
		{"", "", "/info", "", "", 200},
		{"me", "secret", "/info", "me", "secret", 200},
		{"me", "secret", "/info", "me", "wrong", 401},
		{"me", "secret", "/info", "", "", 401},
		{"me", "secret", "/api/x", "", "", 200},
		{"", "secret", "/info", "", "secret", 200},
		{"", "secret", "/info", "", "wrong", 401},
		{"me", "", "/info", "me", "", 200},
	} {
		config.Args.LocalLogin, config.Args.LocalPassword = c.login, c.password
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		if c.gotLogin+c.gotPassword != "" {
			req.SetBasicAuth(c.gotLogin, c.gotPassword)
		}
		w := httptest.NewRecorder()
		if r.ServeHTTP(w, req); w.Code != c.want || (w.Code == 401) != (w.Header().Get("WWW-Authenticate") != "") {
			t.Errorf("%+v: got %d, %v", c, w.Code, w.Header())
		}
	}
}
