package api

import (
	"cmp"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/ui"
)

// webSetting is a setting of settings.xml as the Web UI shows it: labels translated, the options of a list,
// its current value, and the daemon route of an action.
type webSetting struct {
	config.SettingDef
	Options  []string `json:"options,omitempty"`
	Value    string   `json:"value"`
	Secret   bool     `json:"secret,omitempty"`    // the value is never sent, HasValue tells whether there is one
	HasValue bool     `json:"has_value,omitempty"` //
}

type webCategory struct {
	Label    string       `json:"label"`
	Settings []webSetting `json:"settings"`
}

type webSettings struct {
	Source     string        `json:"source"` // where they are saved: "kodi" or "file"
	Categories []webCategory `json:"categories"`
}

// Values the Web UI can set; actions run their route, an always disabled text is a note.
var editableTypes = []string{"bool", "enum", "number", "slider", "text", "folder", "select"}

var (
	secretRe = regexp.MustCompile(`(?i)password|_pass$|api_key|secret|token`)
	numberRe = regexp.MustCompile(`^-?\d+$`)
)

const pluginAction = "RunPlugin(plugin://plugin.video.elementum"

func shown(d config.SettingDef) bool { return d.Visible != "false" }

func editable(d config.SettingDef) bool {
	return d.ID != "" && shown(d) && d.Enable != "false" && slices.Contains(editableTypes, d.Type)
}

func secret(d config.SettingDef) bool { return d.Option == "hidden" || secretRe.MatchString(d.ID) }

// actionRoute is the daemon route a settings button runs, "" for buttons that open Kodi's own windows.
func actionRoute(action string) string {
	if !strings.HasPrefix(action, pluginAction+"/") || !strings.HasSuffix(action, ")") || strings.Contains(action, "/cmd/open_path/") {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(action, pluginAction), ")")
}

// options lists the choices of an enum (indexes) or a select (the values themselves).
func options(lang string, d config.SettingDef) []string {
	if d.LValues != "" {
		out := strings.Split(d.LValues, "|")
		for i, l := range out {
			out[i] = label(lang, l)
		}
		return out
	}
	if d.Values != "" {
		return strings.Split(d.Values, "|")
	}
	return nil
}

func label(lang, l string) string {
	if numberRe.MatchString(l) {
		return ui.Plain(ui.Translate(lang, "LOCALIZE["+l+"]"))
	}
	return l
}

func buildWebSettings(lang string) (*webSettings, error) {
	schema, err := config.SettingsSchema()
	if err != nil {
		return nil, err
	}
	raw := config.RawSettings()
	out := &webSettings{Source: config.SettingsSource(), Categories: make([]webCategory, 0, len(schema))}
	for _, c := range schema {
		wc := webCategory{Label: label(lang, c.Label), Settings: make([]webSetting, 0, len(c.Settings))}
		for _, d := range c.Settings {
			if !shown(d) {
				continue
			}
			if d.Type == "action" {
				if d.Action = actionRoute(d.Action); d.Action == "" {
					continue
				}
			}
			ws := webSetting{SettingDef: d, Options: options(lang, d)}
			ws.Label, ws.LValues, ws.Values = label(lang, d.Label), "", ""
			if v, ok := raw[d.ID]; ok && d.ID != "" {
				ws.Value = fmt.Sprint(v)
			}
			if secret(d) {
				ws.Secret, ws.HasValue, ws.Value, ws.Default = true, ws.Value != "", "", ""
			}
			wc.Settings = append(wc.Settings, ws)
		}
		out.Categories = append(out.Categories, wc)
	}
	return out, nil
}

// validSetting checks a value the Web UI sends, in Kodi's text form.
func validSetting(d config.SettingDef, v string) error {
	switch d.Type {
	case "bool":
		if v != "true" && v != "false" {
			return fmt.Errorf("%s must be true or false", d.ID)
		}
	case "enum":
		n, err := strconv.Atoi(v)
		if count := len(strings.Split(cmp.Or(d.LValues, d.Values), "|")); err != nil || n < 0 || n >= count {
			return fmt.Errorf("%s must be an option index below %d", d.ID, count)
		}
	case "select":
		if !slices.Contains(strings.Split(d.Values, "|"), v) {
			return fmt.Errorf("%s is not one of its options", d.ID)
		}
	case "number":
		if !numberRe.MatchString(v) {
			return fmt.Errorf("%s must be a whole number", d.ID)
		}
	case "slider":
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("%s must be a number", d.ID)
		}
		if r := strings.Split(d.Range, ","); len(r) == 3 {
			lo, _ := strconv.ParseFloat(r[0], 64)
			hi, _ := strconv.ParseFloat(r[2], 64)
			if f < lo || f > hi {
				return fmt.Errorf("%s must be between %s and %s", d.ID, r[0], r[2])
			}
		}
	default: // text, folder
		if len(v) > 4096 {
			return fmt.Errorf("%s is too long", d.ID)
		}
	}
	return nil
}

func webLang(ctx *gin.Context) string { return cmp.Or(ctx.Query("lang"), ui.InterfaceLanguage()) }

// WebUISettings returns Elementum's settings for the Web UI: settings.xml with the current values.
func WebUISettings(ctx *gin.Context) {
	out, err := buildWebSettings(webLang(ctx))
	if err != nil {
		ctx.String(http.StatusInternalServerError, "Could not read the settings: %s", err)
		return
	}
	ctx.JSON(http.StatusOK, out)
}

// SaveWebUISettings stores the settings the Web UI changed, where Elementum reads its settings from, reloads
// Elementum and returns the settings as they are now.
func SaveWebUISettings(s *bittorrent.Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		var body struct {
			Values map[string]string `json:"values"`
		}
		if err := ctx.ShouldBindJSON(&body); err != nil || len(body.Values) == 0 {
			ctx.String(http.StatusBadRequest, "values are missing")
			return
		}
		schema, err := config.SettingsSchema()
		if err != nil {
			ctx.String(http.StatusInternalServerError, "Could not read the settings: %s", err)
			return
		}
		defs := map[string]config.SettingDef{}
		for _, c := range schema {
			for _, d := range c.Settings {
				if editable(d) {
					defs[d.ID] = d
				}
			}
		}
		for id, v := range body.Values {
			d, ok := defs[id]
			if !ok {
				ctx.String(http.StatusBadRequest, "%s cannot be changed", id)
				return
			}
			if err := validSetting(d, v); err != nil {
				ctx.String(http.StatusBadRequest, err.Error())
				return
			}
		}
		reload, err := config.SetSettings(body.Values)
		if err != nil {
			ctx.String(http.StatusServiceUnavailable, err.Error())
			return
		}
		if reload && !config.WriteBackOnlyChange() {
			s.Reconfigure()
			library.RequestJellyfinSync()
		}
		WebUISettings(ctx)
	}
}
