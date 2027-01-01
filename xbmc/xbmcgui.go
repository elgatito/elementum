package xbmc

import (
	"strconv"
	"time"
)

// DialogProgress ...
type DialogProgress struct {
	Host *XBMCHost
	hWnd string
}

// DialogProgressBG ...
type DialogProgressBG struct {
	Host *XBMCHost
	hWnd string
}

// OverlayStatus ...
type OverlayStatus struct {
	Host *XBMCHost
	hWnd string
}

// DialogInsert ...
func (h *XBMCHost) DialogInsert() map[string]string {
	var retVal map[string]string
	h.executeJSONRPCEx("DialogInsert", &retVal, nil)
	return retVal
}

// NewDialogProgress ...
func (h *XBMCHost) NewDialogProgress(title, line1, line2, line3 string) *DialogProgress {
	retVal := ""
	// Python side does not translate, same as in Update
	h.executeJSONRPCExTimeout("DialogProgress_Create", &retVal, Args{h.TranslateText(title), h.TranslateText(line1), h.TranslateText(line2), h.TranslateText(line3)}, dialogCreateTimeout)
	if len(retVal) <= 0 {
		return nil
	}
	return &DialogProgress{
		Host: h,
		hWnd: retVal,
	}
}

// Update ...
func (dp *DialogProgress) Update(percent int, line1, line2, line3 string) {
	retVal := -1
	dp.Host.executeJSONRPCExTimeout("DialogProgress_Update", &retVal, Args{dp.hWnd, percent, dp.Host.TranslateText(line1), dp.Host.TranslateText(line2), dp.Host.TranslateText(line3)}, dialogRPCTimeout)
}

// IsCanceled ...
func (dp *DialogProgress) IsCanceled() bool {
	retVal := 0
	dp.Host.executeJSONRPCExTimeout("DialogProgress_IsCanceled", &retVal, Args{dp.hWnd}, dialogRPCTimeout)
	return retVal != 0
}

// Close ...
func (dp *DialogProgress) Close() {
	retVal := -1
	dp.Host.executeJSONRPCExTimeout("DialogProgress_Close", &retVal, Args{dp.hWnd}, dialogRPCTimeout)
}

// DialogProgressBGCleanup ...
func (h *XBMCHost) DialogProgressBGCleanup() {
	retVal := -1
	h.executeJSONRPCEx("DialogProgressBG_Cleanup", &retVal, Args{})
}

// NewDialogProgressBG ...
func (h *XBMCHost) NewDialogProgressBG(title, message string, translations ...string) *DialogProgressBG {
	retVal := ""
	h.executeJSONRPCEx("DialogProgressBG_Create", &retVal, Args{title, message, translations})
	if len(retVal) <= 0 {
		return nil
	}
	return &DialogProgressBG{
		Host: h,
		hWnd: retVal,
	}
}

// Update ...
func (dp *DialogProgressBG) Update(percent int, heading string, message string) {
	retVal := -1
	dp.Host.executeJSONRPCEx("DialogProgressBG_Update", &retVal, Args{dp.hWnd, percent, dp.Host.TranslateText(heading), dp.Host.TranslateText(message)})
}

// IsFinished ...
func (dp *DialogProgressBG) IsFinished() bool {
	retVal := 0
	dp.Host.executeJSONRPCEx("DialogProgressBG_IsFinished", &retVal, Args{dp.hWnd})
	return retVal != 0
}

// Close ...
func (dp *DialogProgressBG) Close() {
	retVal := -1
	dp.Host.executeJSONRPCEx("DialogProgressBG_Close", &retVal, Args{dp.hWnd})
}

// NewOverlayStatus ...
func (h *XBMCHost) NewOverlayStatus() *OverlayStatus {
	retVal := ""
	h.executeJSONRPCExTimeout("OverlayStatus_Create", &retVal, Args{}, dialogCreateTimeout)
	if len(retVal) <= 0 {
		return nil
	}
	return &OverlayStatus{
		Host: h,
		hWnd: retVal,
	}
}

// Update ...
func (ov *OverlayStatus) Update(percent int, line1, line2, line3 string) {
	if ov == nil {
		return
	}

	retVal := -1
	ov.Host.executeJSONRPCExTimeout("OverlayStatus_Update", &retVal, Args{ov.hWnd, percent, ov.Host.TranslateText(line1), ov.Host.TranslateText(line2), ov.Host.TranslateText(line3)}, dialogRPCTimeout)
}

// Show ...
func (ov *OverlayStatus) Show() {
	if ov == nil {
		return
	}

	retVal := -1
	ov.Host.executeJSONRPCExTimeout("OverlayStatus_Show", &retVal, Args{ov.hWnd}, dialogRPCTimeout)
}

// Hide ...
func (ov *OverlayStatus) Hide() {
	if ov == nil {
		return
	}

	retVal := -1
	ov.Host.executeJSONRPCExTimeout("OverlayStatus_Hide", &retVal, Args{ov.hWnd}, dialogRPCTimeout)
}

// Close ...
func (ov *OverlayStatus) Close() {
	if ov == nil {
		return
	}

	retVal := -1
	ov.Host.executeJSONRPCExTimeout("OverlayStatus_Close", &retVal, Args{ov.hWnd}, dialogRPCTimeout)
}

// Notify ...
func (h *XBMCHost) Notify(header string, message string, image string) {
	var retVal string
	h.executeJSONRPCEx("Notify", &retVal, Args{header, message, image})
}

// InfoLabels ...
func (h *XBMCHost) InfoLabels(labels ...string) map[string]string {
	var retVal map[string]string
	h.executeJSONRPC("XBMC.GetInfoLabels", &retVal, Args{labels})
	return retVal
}

// InfoBooleans tells which of Kodi's boolean conditions are true. All are missing if there is no answer.
func (h *XBMCHost) InfoBooleans(conditions ...string) (ret map[string]bool) {
	if !h.askKodi("XBMC.GetInfoBooleans", &ret, Args{conditions}) {
		h.executeJSONRPCExTimeout("GetInfoBooleans", &ret, Args{conditions}, jsonRPCTimeout)
	}
	return
}

// InfoLabel ...
func (h *XBMCHost) InfoLabel(label string) string {
	labels := h.InfoLabels(label)
	return labels[label]
}

// GetWindowProperty ...
func (h *XBMCHost) GetWindowProperty(key string) string {
	var retVal string
	h.executeJSONRPCEx("GetWindowProperty", &retVal, Args{key})
	return retVal
}

// SetWindowProperty ...
func (h *XBMCHost) SetWindowProperty(key string, value string) {
	var retVal string
	h.executeJSONRPCEx("SetWindowProperty", &retVal, Args{key, value})
}

// Keyboard ...
func (h *XBMCHost) Keyboard(args ...any) (text string, confirmed bool) {
	var retVal *string // null when it was cancelled
	h.executeJSONRPCEx("Keyboard", &retVal, args)
	if retVal == nil {
		return "", false
	}
	return *retVal, true
}

// Dialog ...
func (h *XBMCHost) Dialog(title string, message string) bool {
	retVal := 0
	h.executeJSONRPCEx("Dialog", &retVal, Args{title, message})
	return retVal != 0
}

// DialogConfirmNonTimed is a regular Yes/No dialog, without time limitation applied.
func (h *XBMCHost) DialogConfirmNonTimed(title string, message string) bool {
	retVal := 0
	h.executeJSONRPCEx("Dialog_Confirm", &retVal, Args{title, message})
	return retVal != 0
}

// DialogConfirm ...
func (h *XBMCHost) DialogConfirm(title string, message string) bool {
	return h.dialogConfirmRunner(title, message, false)
}

// DialogConfirmFocused ...
func (h *XBMCHost) DialogConfirmFocused(title string, message string) bool {
	return h.dialogConfirmRunner(title, message, true)
}

func (h *XBMCHost) dialogConfirmRunner(title, message string, focused bool) bool {
	c1 := make(chan bool, 1)
	go func() {
		// Python side focuses "Yes" when focused is true
		retVal := 0
		h.executeJSONRPCEx("Dialog_Confirm_With_Timeout", &retVal, Args{title, message, focused, DialogAutoclose})
		c1 <- retVal != 0
	}()

	select {
	case res := <-c1:
		return res
	case <-time.After(time.Duration(DialogAutoclose) * time.Second):
		h.CloseAllConfirmDialogs()
		return focused
	}
}

// DialogText ...
func (h *XBMCHost) DialogText(title string, text string) bool {
	retVal := 0
	h.executeJSONRPCEx("Dialog_Text", &retVal, Args{title, text})
	return retVal != 0
}

// DialogTextModal shows text and returns when the viewer is closed
func (h *XBMCHost) DialogTextModal(title string, text string) {
	h.executeJSONRPCEx("Dialog_Text_Modal", nil, Args{title, text})
}

// ListDialog ...
func (h *XBMCHost) ListDialog(title string, items ...string) int {
	retVal := -1
	h.executeJSONRPCEx("Dialog_Select", &retVal, Args{title, items})
	return retVal
}

// ListDialogWithOptions adds autoclose and preselect to a dialog
func (h *XBMCHost) ListDialogWithOptions(autoclose, preselect int, title string, items ...string) int {
	retVal := -1
	h.executeJSONRPCEx("Dialog_Select_With_Options", &retVal, Args{title, items, autoclose, preselect})
	return retVal
}

// DialogMultiSelect returns selected indexes, or nil if the dialog was canceled
func (h *XBMCHost) DialogMultiSelect(title string, items []string, preselect []int) []int {
	var retVal []int
	if preselect == nil {
		preselect = []int{} // null is refused by Kodi's multiselect
	}
	h.executeJSONRPCEx("Dialog_MultiSelect", &retVal, Args{title, items, preselect})
	return retVal
}

// ListDialogLarge ...
func (h *XBMCHost) ListDialogLarge(title string, subject string, items ...string) int {
	retVal := -1
	h.executeJSONRPCEx("Dialog_Select_Large", &retVal, Args{title, subject, items})
	return retVal
}

// PlayerGetPlayingFile ...
func (h *XBMCHost) PlayerGetPlayingFile() string {
	retVal := ""
	h.executeJSONRPCEx("Player_GetPlayingFile", &retVal, nil)
	return retVal
}

// PlayerIsPlaying ...
func (h *XBMCHost) PlayerIsPlaying() bool {
	const isPlaying = "Player.HasMedia"
	var states map[string]bool
	if h.askKodi("XBMC.GetInfoBooleans", &states, Args{[]string{isPlaying}}) {
		return states[isPlaying]
	}
	retVal := 0
	h.executeJSONRPCExTimeout("Player_IsPlaying", &retVal, nil, jsonRPCTimeout)
	return retVal != 0
}

// PlayerSeek ...
func (h *XBMCHost) PlayerSeek(position float64) (ret string) {
	if position <= 0 {
		return
	}

	h.executeJSONRPCEx("Player_Seek", &ret, Args{position})
	return
}

// PlayerGetSubtitles ...
func (h *XBMCHost) PlayerGetSubtitles() (ret []string) {
	h.executeJSONRPCEx("Player_GetSubtitles", &ret, nil)
	return
}

// PlayerSetSubtitles ...
func (h *XBMCHost) PlayerSetSubtitles(urls []string) {
	h.executeJSONRPCEx("Player_SetSubtitles", nil, Args{urls})
}

// kodiTime is a time in Kodi's JSON-RPC
type kodiTime struct{ Hours, Minutes, Seconds, Milliseconds int }

func (t kodiTime) seconds() float64 {
	return float64(t.Hours*3600+t.Minutes*60+t.Seconds) + float64(t.Milliseconds)/1000
}

// GetWatchTimes returns the position in the playing file and its duration, in seconds. It is not ok if nothing plays.
func (h *XBMCHost) GetWatchTimes() (watched, duration float64, ok bool) {
	var times struct{ Time, TotalTime kodiTime }
	// 1 is the video player. For another one, as for a song, Kodi answers with an error and the add-on is asked.
	if h.askKodi("Player.GetProperties", &times, Object{"playerid": 1, "properties": []string{"time", "totaltime"}}) {
		watched, duration = times.Time.seconds(), times.TotalTime.seconds()
		return watched, duration, watched > 0 || duration > 0
	}

	var ret struct{ WatchedTime, VideoDuration, Error string }
	if h.executeJSONRPCEx("Player_WatchTimes", &ret, nil) != nil || ret.Error != "" {
		return 0, 0, false
	}
	watched, _ = strconv.ParseFloat(ret.WatchedTime, 64)
	duration, _ = strconv.ParseFloat(ret.VideoDuration, 64)
	return watched, duration, true
}

// CloseAllConfirmDialogs ...
func (h *XBMCHost) CloseAllConfirmDialogs() bool {
	retVal := 0
	h.executeJSONRPCEx("Dialog_CloseAllConfirms", &retVal, nil)
	return retVal != 0
}

// DetailItem is a line of a details list: Label on top, Label2 smaller below it (a value, a description),
// and an icon beside them.
type DetailItem struct {
	Label, Label2, Icon string
}

func detailArgs(items []DetailItem) [][]string {
	out := make([][]string, len(items))
	for i, it := range items {
		out[i] = []string{it.Label, it.Label2, it.Icon}
	}
	return out
}

// plainLines are details items as single lines, for an add-on without the details dialogs.
func plainLines(items []DetailItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		if out[i] = it.Label; it.Label2 != "" {
			out[i] += ": " + it.Label2
		}
	}
	return out
}

// ListDialogDetails is ListDialog with a second line and an icon for each choice; -1 when cancelled.
func (h *XBMCHost) ListDialogDetails(title string, items []DetailItem, preselect int) int {
	retVal := -1
	if err := h.executeJSONRPCEx("Dialog_Select_Details", &retVal, Args{title, detailArgs(items), preselect}); err != nil {
		return h.ListDialog(title, plainLines(items)...)
	}
	return retVal
}

// DialogMultiSelectDetails is DialogMultiSelect with a second line and an icon for each choice; nil when
// cancelled.
func (h *XBMCHost) DialogMultiSelectDetails(title string, items []DetailItem, preselect []int) []int {
	var retVal []int
	if preselect == nil {
		preselect = []int{} // null is refused by Kodi's multiselect
	}
	if err := h.executeJSONRPCEx("Dialog_MultiSelect_Details", &retVal, Args{title, detailArgs(items), preselect}); err != nil {
		return h.DialogMultiSelect(title, plainLines(items), preselect)
	}
	return retVal
}
