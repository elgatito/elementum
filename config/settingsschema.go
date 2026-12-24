package config

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"

	"github.com/elgatito/elementum/xbmc"
)

// SettingsCategory is a category of the add-on's settings.xml.
type SettingsCategory struct {
	Label    string       `xml:"label,attr" json:"label"`
	Settings []SettingDef `xml:"setting" json:"settings"`
}

// SettingDef is one <setting> of settings.xml. Its Visible and Enable conditions name setting ids
// ("eq(download_storage,1)"), not Kodi's offsets in the category ("eq(-3,1)").
type SettingDef struct {
	ID         string `xml:"id,attr" json:"id,omitempty"`
	Type       string `xml:"type,attr" json:"type"`
	Label      string `xml:"label,attr" json:"label"`
	Default    string `xml:"default,attr" json:"default,omitempty"`
	Values     string `xml:"values,attr" json:"values,omitempty"`
	LValues    string `xml:"lvalues,attr" json:"lvalues,omitempty"`
	Option     string `xml:"option,attr" json:"option,omitempty"`
	Range      string `xml:"range,attr" json:"range,omitempty"`
	Action     string `xml:"action,attr" json:"action,omitempty"`
	Visible    string `xml:"visible,attr" json:"visible,omitempty"`
	Enable     string `xml:"enable,attr" json:"enable,omitempty"`
	Subsetting bool   `xml:"subsetting,attr" json:"subsetting,omitempty"`
}

var offsetRe = regexp.MustCompile(`(eq|gt|lt)\((-?\d+),`)

// SettingsSchema reads the add-on's settings.xml (the built-in copy without the add-on).
func SettingsSchema() ([]SettingsCategory, error) {
	src := embeddedSettingsXML
	if c := Get(); c != nil && c.Info != nil && c.Info.Path != "" {
		if b, err := os.ReadFile(filepath.Join(c.Info.Path, "resources", "settings.xml")); err == nil {
			src = b
		}
	}
	return parseSettingsSchema(bytes.NewReader(src))
}

func parseSettingsSchema(r io.Reader) ([]SettingsCategory, error) {
	var doc struct {
		Categories []SettingsCategory `xml:"category"`
	}
	if err := xml.NewDecoder(r).Decode(&doc); err != nil {
		return nil, err
	}
	for _, c := range doc.Categories {
		for i := range c.Settings {
			absolute := func(cond string) string {
				return offsetRe.ReplaceAllStringFunc(cond, func(m string) string {
					sub := offsetRe.FindStringSubmatch(m)
					n, _ := strconv.Atoi(sub[2])
					if j := i + n; j >= 0 && j < len(c.Settings) && c.Settings[j].ID != "" {
						return sub[1] + "(" + c.Settings[j].ID + ","
					}
					return m // Kodi ignores such a condition too
				})
			}
			c.Settings[i].Visible, c.Settings[i].Enable = absolute(c.Settings[i].Visible), absolute(c.Settings[i].Enable)
		}
	}
	return doc.Categories, nil
}

var (
	rawMu       sync.Mutex
	rawSettings XbmcSettings
)

// RawSettings returns the values of the settings as Elementum last read them, with the ones stored since.
func RawSettings() XbmcSettings {
	rawMu.Lock()
	defer rawMu.Unlock()
	return maps.Clone(rawSettings)
}

func setRawSettings(s XbmcSettings, replace bool) {
	rawMu.Lock()
	defer rawMu.Unlock()
	if replace || rawSettings == nil {
		rawSettings = XbmcSettings{}
	}
	maps.Copy(rawSettings, s)
}

// SetSettings stores several settings at once, as the Web UI saves them: into the settings file in file mode,
// and into the Kodi Elementum reads its settings from in one call, after which the caller reloads Elementum.
// reload is false when Kodi does it: an add-on without that call gets the settings one by one.
func SetSettings(values map[string]string) (reload bool, err error) {
	h, _ := xbmc.GetLocalXBMCHost()
	if Args.ConfigPath == "" && (h == nil || !h.Ping()) {
		return false, errors.New("Kodi does not answer, settings cannot be saved")
	}
	if Args.ConfigPath != "" {
		file := make(map[string]any, len(values))
		for k, v := range values {
			file[k] = v
		}
		if err := updateSettingsFile(Args.ConfigPath, file); err != nil {
			return false, fmt.Errorf("could not save settings to %s: %w", Args.ConfigPath, err)
		}
		reload = true
	}
	if Args.ConfigPath == "" || KodiConnected() {
		if err := h.SetSettings(values); err != nil {
			log.Warningf("The add-on cannot save several settings at once (%s), saving them one by one", err)
			for k, v := range values {
				h.SetSetting(k, v)
			}
		} else {
			reload = true
		}
	}
	raw := XbmcSettings{}
	for k, v := range values {
		raw[k] = v
	}
	setRawSettings(raw, false)
	return reload, nil
}
