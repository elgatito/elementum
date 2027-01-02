package xbmc

// AddonInfo ...
type AddonInfo struct {
	Author      string `xml:"id,attr"`
	Changelog   string
	Description string
	Disclaimer  string
	Fanart      string
	Home        string
	Icon        string
	ID          string
	Name        string
	Path        string
	Profile     string
	TempPath    string
	Stars       string
	Summary     string
	Type        string
	Version     string
	Xbmc        string
}

// Setting ...
type Setting struct {
	Key    string `json:"key"`
	Type   string `json:"type"`
	Value  string `json:"value"`
	Option string `json:"option"`
}

// GetAddonInfo ...
func (h *XBMCHost) GetAddonInfo() *AddonInfo {
	retVal := AddonInfo{}
	h.executeJSONRPCEx("GetAddonInfo", &retVal, nil)
	return &retVal
}

// AddonSettings ...
func (h *XBMCHost) AddonSettings(addonID string) (retVal string) {
	h.executeJSONRPCEx("AddonSettings", &retVal, Args{addonID})
	return
}

// AddonSettingsOpened ...
func (h *XBMCHost) AddonSettingsOpened() bool {
	retVal := 0
	h.executeJSONRPCEx("AddonSettingsOpened", &retVal, nil)
	return retVal != 0
}

// AddonFailure ...
func (h *XBMCHost) AddonFailure(addonID string) (failures int) {
	h.executeJSONRPCEx("AddonFailure", &failures, Args{addonID})
	return
}

// AddonCheck ...
func (h *XBMCHost) AddonCheck(addonID string) (failures int) {
	h.executeJSONRPCEx("AddonCheck", &failures, Args{addonID})
	return
}

// GetAllSettings ...
func (h *XBMCHost) GetAllSettings() (retVal []*Setting) {
	h.executeJSONRPCEx("GetAllSettings", &retVal, nil)
	return
}

// GetSettingString ...
func (h *XBMCHost) GetSettingString(id string) (retVal string) {
	h.executeJSONRPCEx("GetSetting", &retVal, Args{id})
	return
}

// SetSetting ...
func (h *XBMCHost) SetSetting(id string, value any) {
	retVal := 0
	h.executeJSONRPCExTimeout("SetSetting", &retVal, Args{id, value}, jsonRPCTimeout) // no reload can start before a login is saved
}

// SetSettings stores several settings at once, without Kodi reloading Elementum for them. It fails with an
// add-on older than this call.
func (h *XBMCHost) SetSettings(values map[string]string) error {
	var ok bool
	return h.executeJSONRPCEx("SetSettings", &ok, Args{values})
}

// SetAddonSettings changes settings of another add-on, those it has. It fails if the add-on is missing or disabled.
func (h *XBMCHost) SetAddonSettings(addonID string, values map[string]string) error {
	var ok bool
	return h.executeJSONRPCEx("SetAddonSettings", &ok, Args{addonID, values})
}

// GetCurrentView ...
func (h *XBMCHost) GetCurrentView() (viewMode string) {
	h.executeJSONRPCEx("GetCurrentView", &viewMode, nil)
	return
}

// OpenDirectory ...
func (h *XBMCHost) OpenDirectory(path string) {
	retVal := 0
	h.executeJSONRPCEx("OpenDirectory", &retVal, Args{path})
}

// Ping ...
func (h *XBMCHost) Ping() bool {
	retVal := false
	h.executeJSONRPCEx("Ping", &retVal, nil)
	return retVal
}
