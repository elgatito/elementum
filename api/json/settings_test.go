package jsonapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/xbmc"
)

func TestSettingsRules(t *testing.T) {
	for in, want := range map[string]string{
		"RunPlugin(plugin://plugin.video.elementum/cmd/reset_path/download)":         "/cmd/reset_path/download",
		"RunPlugin(plugin://plugin.video.elementum/tracker/authorize?tracker=trakt)": "/tracker/authorize?tracker=trakt",
		"RunPlugin(plugin://plugin.video.elementum/cmd/open_path/download)":          "", // opens a Kodi window
		"ActivateWindow(Videos,plugin://plugin.video.elementum/cmd/storage,return)":  "",
		"RunPlugin(plugin://plugin.video.elementumevil/x)":                           "",
	} {
		if got := actionRoute(in); got != want {
			t.Errorf("actionRoute(%q) = %q, want %q", in, got, want)
		}
	}
	for id, want := range map[string]bool{"remote_password": true, "tmdb_api_key": true, "opensubtitles_pass": true, "remote_login": false, "download_path": false} {
		if got := secret(config.SettingDef{ID: id}); got != want {
			t.Errorf("secret(%s) = %v", id, got)
		}
	}
	enum := config.SettingDef{ID: "e", Type: "enum", LValues: "1|2|3"}
	slider := config.SettingDef{ID: "s", Type: "slider", Range: "1,1,120"}
	sel := config.SettingDef{ID: "p", Type: "select", Values: "Auto|linux_x64"}
	for _, c := range []struct {
		d  config.SettingDef
		v  string
		ok bool
	}{
		{config.SettingDef{Type: "bool"}, "true", true}, {config.SettingDef{Type: "bool"}, "yes", false},
		{enum, "2", true}, {enum, "3", false}, {enum, "-1", false},
		{slider, "120", true}, {slider, "0", false}, {slider, "x", false},
		{sel, "linux_x64", true}, {sel, "linux", false},
		{config.SettingDef{Type: "number"}, "12", true}, {config.SettingDef{Type: "number"}, "1.5", false},
	} {
		if err := validSetting(c.d, c.v); (err == nil) != c.ok {
			t.Errorf("%s %q: %v", c.d.Type, c.v, err)
		}
	}
	if editable(config.SettingDef{ID: "info_1", Type: "text", Enable: "false"}) || editable(config.SettingDef{ID: "t", Type: "text", Visible: "false"}) ||
		editable(config.SettingDef{ID: "a", Type: "action"}) || !editable(config.SettingDef{ID: "x", Type: "folder"}) {
		t.Error("editable")
	}
}

func TestSettingsAPI(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	Register(r, nil)
	ran := ""
	r.GET("/cmd/reset_path/download", func(c *gin.Context) { ran = c.GetHeader(xbmc.UIClientHeader) })
	call := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	var got Settings // the answer matches the spec
	if w := call(http.MethodGet, "/api/settings?lang=de-DE", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Categories) == 0 {
		t.Fatalf("%d: %.200s", w.Code, w.Body)
	}
	for body, want := range map[string]int{
		`{"client_id":"tab","action":"/cmd/reset_path/download"}`: http.StatusNoContent,
		`{"client_id":"tab","action":"/shutdown"}`:                http.StatusBadRequest, // not a button
		`{"client_id":"a b","action":"/cmd/reset_path/download"}`: http.StatusBadRequest,
	} {
		if w := call(http.MethodPost, "/api/settings/action", body); w.Code != want {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if ran != "tab" {
		t.Errorf("the action ran for %q", ran)
	}
	for _, body := range []string{`{}`, `{"values":{"no_such_setting":"1"}}`, `{"values":{"action_restart":"1"}}`} {
		if w := call(http.MethodPut, "/api/settings", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, w.Code)
		}
	}
}

func TestKodiButtonsNeedKodi(t *testing.T) {
	actions := func(kodi bool) (found []string) {
		out, err := buildSettings("en", kodi)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(out)
		for _, a := range append([]string{"/cmd/reset_path/download"}, kodiActions...) {
			if strings.Contains(string(b), a) {
				found = append(found, a)
			}
		}
		return found
	}
	if got := actions(true); len(got) != 1+len(kodiActions) {
		t.Errorf("with Kodi: %q", got)
	}
	if got := actions(false); len(got) != 1 {
		t.Errorf("without Kodi: %q", got)
	}
}
