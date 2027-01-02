package jsonapi

import (
	"cmp"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/xbmc"
)

// settingView is a setting of settings.xml as the clients show it: labels translated, the options of a list,
// its current value, and the daemon route of an action.
type settingView struct {
	config.SettingDef
	Options  []string `json:"options,omitempty"`
	Value    string   `json:"value"`
	Secret   bool     `json:"secret,omitempty"`    // the value is never sent, HasValue tells whether there is one
	HasValue bool     `json:"has_value,omitempty"` //
}

type categoryView struct {
	Label    string        `json:"label"`
	Settings []settingView `json:"settings"`
}

type settingsView struct {
	Source     string         `json:"source"` // where they are saved: "kodi" or "file"
	Categories []categoryView `json:"categories"`
}

// Values a client can set; actions run their route, an always disabled text is a note.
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

// kodiActions are the buttons that work on Kodi itself: its library, its provider add-ons and its log.
var kodiActions = []string{"/library/unduplicate", "/providers/diagnose", "/providers/builtin/import", "/providers/builtin/export", "/cmd/paste/bundle"}

// options lists the choices of an enum (indexes) or a select (the values themselves).
func options(lang string, d config.SettingDef) []string {
	if d.LValues != "" {
		out := strings.Split(d.LValues, "|")
		for i, l := range out {
			out[i] = settingLabel(lang, l)
		}
		return out
	}
	if d.Values != "" {
		return strings.Split(d.Values, "|")
	}
	return nil
}

func settingLabel(lang, l string) string {
	if numberRe.MatchString(l) {
		return ui.Plain(ui.Translate(lang, "LOCALIZE["+l+"]"))
	}
	return l
}

func buildSettings(lang string, kodi bool) (*settingsView, error) {
	schema, err := config.SettingsSchema()
	if err != nil {
		return nil, err
	}
	raw := config.RawSettings()
	out := &settingsView{Source: config.SettingsSource(), Categories: make([]categoryView, 0, len(schema))}
	for _, c := range schema {
		wc := categoryView{Label: settingLabel(lang, c.Label), Settings: make([]settingView, 0, len(c.Settings))}
		for _, d := range c.Settings {
			if !shown(d) {
				continue
			}
			if d.Type == "action" {
				if d.Action = actionRoute(d.Action); d.Action == "" || !kodi && slices.Contains(kodiActions, d.Action) {
					continue
				}
			}
			ws := settingView{SettingDef: d, Options: options(lang, d)}
			ws.Label, ws.LValues, ws.Values = settingLabel(lang, d.Label), "", ""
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

// validSetting checks a value a client sends, in Kodi's text form.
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

// GetSettings returns settings.xml with the current values.
func (Server) GetSettings(c *gin.Context, p GetSettingsParams) {
	if lang, f := settingsLang(p.Lang); f != nil {
		fail(c, f)
	} else {
		answerSettings(c, lang)
	}
}

func settingsLang(lang *string) (string, *failure) {
	if lang == nil {
		return ui.InterfaceLanguage(), nil
	}
	return langArg(lang)
}

func answerSettings(c *gin.Context, lang string) {
	kodi, _ := xbmc.GetXBMCHostWithContext(c)
	out, err := buildSettings(lang, kodi != nil)
	if err != nil {
		fail(c, settingsUnread(err))
		return
	}
	c.JSON(http.StatusOK, out)
}

func settingsUnread(err error) *failure {
	log.Errorf("Could not read the settings: %v", err)
	return failed(http.StatusInternalServerError, ErrorCodeInternalError, "could not read the settings")
}

// SaveSettings stores the changed settings where Elementum reads its settings from, reloads Elementum and
// returns the settings as they are now.
func (Server) SaveSettings(c *gin.Context, p SaveSettingsParams) {
	b := body[SettingsChange](c)
	if b == nil {
		return
	}
	lang, f := settingsLang(p.Lang)
	if f == nil && len(b.Values) == 0 {
		f = bad("values are missing")
	}
	if f != nil {
		fail(c, f)
		return
	}
	schema, err := config.SettingsSchema()
	if err != nil {
		fail(c, settingsUnread(err))
		return
	}
	defs := map[string]config.SettingDef{}
	for _, cat := range schema {
		for _, d := range cat.Settings {
			if editable(d) {
				defs[d.ID] = d
			}
		}
	}
	for id, v := range b.Values {
		d, ok := defs[id]
		if !ok {
			fail(c, bad(id+" cannot be changed"))
			return
		}
		if err := validSetting(d, v); err != nil {
			fail(c, bad(err.Error()))
			return
		}
	}
	reload, err := config.SetSettings(b.Values)
	if err != nil {
		fail(c, failed(http.StatusServiceUnavailable, ErrorCodeInternalError, err.Error()))
		return
	}
	if reload && !config.WriteBackOnlyChange() {
		sessions.bts.Reconfigure()
		library.RequestJellyfinSync()
	}
	answerSettings(c, lang)
}

// RunSettingAction runs the route of a settings button in this process, for the client that asked: its dialogs
// go to that client. Only the routes settings.xml names can run.
func (Server) RunSettingAction(c *gin.Context) {
	b := body[SettingAction](c)
	if b == nil {
		return
	}
	if !ui.ClientIDRe.MatchString(b.ClientId) {
		fail(c, badClientID)
		return
	}
	schema, err := config.SettingsSchema()
	if err != nil {
		fail(c, settingsUnread(err))
		return
	}
	if !hasAction(schema, b.Action) {
		fail(c, bad("unknown action"))
		return
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, b.Action, nil)
	if err != nil {
		fail(c, bad("unknown action"))
		return
	}
	// The address and cookies choose the Kodi, as for a request of the client's own.
	req.RemoteAddr, req.Host = c.Request.RemoteAddr, c.Request.Host
	for _, k := range c.Request.Cookies() {
		req.AddCookie(k)
	}
	req.Header.Set(xbmc.UIClientHeader, b.ClientId)
	req.SetBasicAuth(config.Args.LocalLogin, config.Args.LocalPassword) // this request is already authorized
	w := &routeResult{header: http.Header{}, status: http.StatusOK}
	routes.ServeHTTP(w, req)
	if w.status >= http.StatusBadRequest {
		log.Warningf("Settings action %s answered %d", b.Action, w.status)
		fail(c, failed(http.StatusBadGateway, ErrorCodeInternalError, "the action failed"))
		return
	}
	c.Status(http.StatusNoContent)
}

func hasAction(schema []config.SettingsCategory, route string) bool {
	return route != "" && slices.ContainsFunc(schema, func(cat config.SettingsCategory) bool {
		return slices.ContainsFunc(cat.Settings, func(d config.SettingDef) bool {
			return d.Type == "action" && shown(d) && actionRoute(d.Action) == route
		})
	})
}

// routeResult keeps the status of a route run in-process; its body is meant for Kodi.
type routeResult struct {
	header http.Header
	status int
}

func (r *routeResult) Header() http.Header         { return r.header }
func (r *routeResult) Write(b []byte) (int, error) { return len(b), nil }
func (r *routeResult) WriteHeader(status int)      { r.status = status }
