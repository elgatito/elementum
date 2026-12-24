package api

import (
	"testing"

	"github.com/elgatito/elementum/config"
)

func TestWebUISettingsRules(t *testing.T) {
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
