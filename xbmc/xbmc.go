package xbmc

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/anacrolix/missinggo/perf"
)

func (h *XBMCHost) lang() string {
	if h == nil {
		return ""
	}
	return h.Lang
}

// UpdateAddonRepos ...
func (h *XBMCHost) UpdateAddonRepos() (retVal string) {
	h.executeJSONRPCEx("UpdateAddonRepos", &retVal, nil)
	return
}

// ResetRPC ...
func (h *XBMCHost) ResetRPC() (retVal string) {
	h.executeJSONRPCEx("Reset", &retVal, nil)
	return
}

// Refresh ...
func (h *XBMCHost) Refresh() (retVal string) {
	h.executeJSONRPCEx("Refresh", &retVal, nil)
	return
}

// VideoLibraryScan ...
func (h *XBMCHost) VideoLibraryScan() (retVal string) {
	h.executeJSONRPC("VideoLibrary.Scan", &retVal, nil)
	return
}

// VideoLibraryScanDirectory ...
func (h *XBMCHost) VideoLibraryScanDirectory(directory string, showDialogs bool) (retVal string) {
	h.executeJSONRPC("VideoLibrary.Scan", &retVal, Args{directory, showDialogs})
	return
}

// VideoLibraryCleanDirectory initiates Kodi library cleanup for specific removed directory
func (h *XBMCHost) VideoLibraryCleanDirectory(directory string, content string, showDialogs bool) (retVal string) {
	params := map[string]any{
		"showdialogs": showDialogs,
		"directory":   directory,
		"content":     content,
	}
	h.executeJSONRPC("VideoLibrary.Clean", &retVal, params)
	return
}

func movieProperties() []string {
	list := []string{"imdbnumber", "playcount", "file", "dateadded", "resume"}
	if KodiVersion > 16 {
		list = append(list, "uniqueid", "year", "lastplayed")
	}
	return list
}

// VideoLibraryGetMovie returns one movie, by its ID in Kodi
func (h *XBMCHost) VideoLibraryGetMovie(id int) (*VideoLibraryMovieItem, error) {
	var ret struct {
		Movie *VideoLibraryMovieItem `json:"moviedetails"`
	}
	err := h.executeJSONRPC("VideoLibrary.GetMovieDetails", &ret, Object{"movieid": id, "properties": movieProperties()})
	if err == nil && ret.Movie == nil {
		err = fmt.Errorf("Kodi has no movie %d", id)
	}
	return ret.Movie, err
}

// getLibrary returns a big list of Kodi's library. Kodi can be too busy to answer, so it is asked up to three times.
func getLibrary[T any](h *XBMCHost, method string, properties []string, pause time.Duration) (list *T, err error) {
	for tries := 1; ; tries++ {
		if err = h.executeJSONRPC(method, &list, Object{"properties": properties}); err == nil && list != nil || tries == 3 {
			return
		}
		time.Sleep(time.Duration(tries) * pause)
	}
}

// VideoLibraryGetMovies ...
func (h *XBMCHost) VideoLibraryGetMovies() (movies *VideoLibraryMovies, err error) {
	defer perf.ScopeTimer()()

	return getLibrary[VideoLibraryMovies](h, "VideoLibrary.GetMovies", movieProperties(), 2*time.Second)
}

// ElementumMovies returns the TMDB IDs of the movies in Kodi's library that Elementum added, by title.
func (h *XBMCHost) ElementumMovies() ([]int, error) {
	return h.elementumIDs("VideoLibrary.GetMovies", "title")
}

// ElementumShows returns the TMDB IDs of the shows in Kodi's library that Elementum added, by title.
func (h *XBMCHost) ElementumShows() ([]int, error) {
	return h.elementumIDs("VideoLibrary.GetTVShows", "tvshowtitle")
}

func (h *XBMCHost) elementumIDs(method, sort string) (ids []int, err error) {
	defer perf.ScopeTimer()()

	type item struct {
		UniqueIDs UniqueIDs `json:"uniqueid"`
	}
	var ret struct {
		Movies []item `json:"movies"`
		Shows  []item `json:"tvshows"`
	}
	if err := h.executeJSONRPC(method, &ret, Object{"properties": []string{"uniqueid"}, "sort": Object{"method": sort}}); err != nil {
		log.Errorf("Error getting the library with %s: %s", method, err)
		return nil, err
	}
	for _, i := range append(ret.Movies, ret.Shows...) {
		if id, err := strconv.Atoi(i.UniqueIDs.Elementum); err == nil {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// VideoLibraryRemoveMovie ...
func (h *XBMCHost) VideoLibraryRemoveMovie(id int) (retVal string) {
	h.executeJSONRPC("VideoLibrary.RemoveMovie", &retVal, Args{id})
	return
}

// VideoLibraryRemoveTVShow ...
func (h *XBMCHost) VideoLibraryRemoveTVShow(id int) (retVal string) {
	h.executeJSONRPC("VideoLibrary.RemoveTVShow", &retVal, Args{id})
	return
}

// VideoLibraryRemoveEpisode ...
func (h *XBMCHost) VideoLibraryRemoveEpisode(id int) (retVal string) {
	h.executeJSONRPC("VideoLibrary.RemoveEpisode", &retVal, Args{id})
	return
}

// PlayerGetActive ...
func (h *XBMCHost) PlayerGetActive() int {
	params := map[string]any{}
	items := ActivePlayers{}
	h.executeJSONRPC("Player.GetActivePlayers", &items, params)
	for _, v := range items {
		if v.Type == "video" {
			return v.ID
		}
	}

	return -1
}

// PlayerGetItem ...
func (h *XBMCHost) PlayerGetItem(playerid int) (item *PlayerItemInfo) {
	params := map[string]any{
		"playerid": playerid,
	}
	h.executeJSONRPC("Player.GetItem", &item, params)
	return
}

// VideoLibraryGetShows ...
func (h *XBMCHost) VideoLibraryGetShows() (shows *VideoLibraryShows, err error) {
	defer perf.ScopeTimer()()

	list := []string{"imdbnumber", "episode", "dateadded", "playcount"}
	if KodiVersion > 16 {
		list = append(list, "uniqueid", "year", "lastplayed")
	}
	return getLibrary[VideoLibraryShows](h, "VideoLibrary.GetTVShows", list, 500*time.Millisecond)
}

var seasonProperties = []string{"tvshowid", "season", "episode", "playcount"}

// VideoLibraryGetAllSeasons ...
func (h *XBMCHost) VideoLibraryGetAllSeasons(shows []int) (seasons *VideoLibrarySeasons, err error) {
	defer perf.ScopeTimer()()

	if KodiVersion > 16 {
		return getLibrary[VideoLibrarySeasons](h, "VideoLibrary.GetSeasons", seasonProperties, 500*time.Millisecond)
	}

	seasons = &VideoLibrarySeasons{}
	for _, s := range shows {
		var res VideoLibrarySeasons
		if err := h.executeJSONRPC("VideoLibrary.GetSeasons", &res, Object{"tvshowid": s, "properties": seasonProperties}); err != nil {
			log.Errorf("Error getting seasons: %#v", err)
			continue
		}
		seasons.Seasons = append(seasons.Seasons, res.Seasons...)
	}

	return
}

// VideoLibraryGetEpisodes ...
func (h *XBMCHost) VideoLibraryGetEpisodes(tvshowID int) (episodes *VideoLibraryEpisodes, err error) {
	defer perf.ScopeTimer()()

	list := []any{
		"tvshowid",
		"uniqueid",
		"season",
		"episode",
		"playcount",
		"file",
		"dateadded",
		"resume",
	}
	if KodiVersion > 16 {
		list = append(list, "lastplayed")
	}

	params := map[string]any{"tvshowid": tvshowID, "properties": list}
	err = h.executeJSONRPC("VideoLibrary.GetEpisodes", &episodes, params)
	if err != nil {
		log.Errorf("Error getting episodes: %#v", err)
	}
	return
}

// lastPlayed is a local time, as Kodi saves it without a time zone.
func lastPlayed(at time.Time) string { return at.Local().Format(time.DateTime) }

// Playcount, Watched and Progress are what SetMovieDetails and SetEpisodeDetails can change. Watched starts the next
// playback from the beginning.
func Playcount(playcount int, at time.Time) Object {
	return Object{"playcount": playcount, "lastplayed": lastPlayed(at)}
}

func Watched(playcount int, at time.Time) Object {
	return Object{"playcount": playcount, "resume": Object{"position": 0, "total": 0}, "lastplayed": lastPlayed(at)}
}

func Progress(position, total int, at time.Time) Object {
	return Object{"resume": Object{"position": position, "total": total}, "lastplayed": lastPlayed(at)}
}

// SetMovieDetails changes a movie of Kodi's library.
func (h *XBMCHost) SetMovieDetails(id int, details Object) (ret string) {
	details["movieid"] = id
	h.executeJSONRPC("VideoLibrary.SetMovieDetails", &ret, details)
	return
}

// SetEpisodeDetails changes an episode of Kodi's library.
func (h *XBMCHost) SetEpisodeDetails(id int, details Object) (ret string) {
	details["episodeid"] = id
	h.executeJSONRPC("VideoLibrary.SetEpisodeDetails", &ret, details)
	return
}

// SetFileProgress sets file progress in Kodi library
// Note: Setting a valid lastplayed without a playcount will force playcount to 1.
// since we just set progress, we do not set lastplayed or playcount.
func (h *XBMCHost) SetFileProgress(file string, position int, total int) (ret string) {
	params := map[string]any{
		"file":  file,
		"media": "video",
		"resume": map[string]any{
			"position": position,
			"total":    total,
		},
	}
	h.executeJSONRPC("Files.SetFileDetails", &ret, params)
	return
}

// Translate ...
func (h *XBMCHost) Translate(str string) (retVal string) {
	if t := localize(h.lang(), str); !strings.Contains(t, "LOCALIZE[") {
		return t // no round trip to the add-on for what Elementum can translate itself
	}
	h.executeJSONRPCEx("Translate", &retVal, Args{str})
	return
}

// TranslateText ...
func (h *XBMCHost) TranslateText(str string) (retVal string) {
	if t := localize(h.lang(), str); !strings.Contains(t, "LOCALIZE[") {
		return t
	}
	h.executeJSONRPCEx("TranslateText", &retVal, Args{str})
	return
}

// TranslatePath ...
func (h *XBMCHost) TranslatePath(path string) (retVal string) {
	h.executeJSONRPCEx("TranslatePath", &retVal, Args{path})
	return
}

// UpdatePath ...
func (h *XBMCHost) UpdatePath(path string) (retVal string) {
	h.executeJSONRPCEx("Update", &retVal, Args{path})
	return
}

// PlaylistClear ...
func (h *XBMCHost) PlaylistClear() (retVal int) {
	h.executeJSONRPCExTimeout("Playlist_Clear", &retVal, Args{}, dialogRPCTimeout)
	return
}

// PlayURL ...
func (h *XBMCHost) PlayURL(url string) {
	retVal := ""
	h.executeJSONRPCEx("Player_Open", &retVal, Args{url})
}

// PlayURLWithTimeout ...
func (h *XBMCHost) PlayURLWithTimeout(url string) {
	retVal := ""
	go h.executeJSONRPCEx("Player_Open_With_Timeout", &retVal, Args{url})
}

const (
	// Iso639_1 ...
	Iso639_1 = iota
	// Iso639_2 ...
	Iso639_2
	// EnglishName ...
	EnglishName
)

// ConvertLanguage ...
func (h *XBMCHost) ConvertLanguage(language string, format int) string {
	retVal := ""
	h.executeJSONRPCEx("ConvertLanguage", &retVal, Args{language, format})
	return retVal
}

// FilesGetSources ...
func (h *XBMCHost) FilesGetSources() (*FileSources, error) {
	params := map[string]any{
		"media": "video",
	}
	items := &FileSources{}
	err := h.executeJSONRPC("Files.GetSources", items, params)

	return items, err
}

// GetLanguage ...
func (h *XBMCHost) GetLanguage(format int, withRegion bool) string {
	retVal := ""
	h.executeJSONRPCEx("GetLanguage", &retVal, Args{format, withRegion})
	return retVal
}

// GetRegion ...
func (h *XBMCHost) GetRegion() string {
	region := h.GetLanguage(Iso639_1, true)
	if _, after, ok := strings.Cut(region, "-"); ok {
		region = after
	}

	if region == "" {
		region = "us"
	}
	return strings.ToUpper(region)
}

// GetLanguageISO639_1 ...
func (h *XBMCHost) GetLanguageISO639_1() string {
	language := h.GetLanguage(Iso639_1, false)
	english := strings.ToLower(h.GetLanguage(EnglishName, false))

	for k, v := range languageMappings {
		if strings.HasPrefix(english, strings.ToLower(k)) {
			return v
		}
	}

	if language == "" {
		language = "en"
	}
	return language
}

// SettingsGetSettingValue ...
func (h *XBMCHost) SettingsGetSettingValue(setting string) string {
	params := map[string]any{
		"setting": setting,
	}
	resp := SettingValue{}

	h.executeJSONRPC("Settings.GetSettingValue", &resp, params)
	return resp.Value
}

// ToggleWatched toggles watched/unwatched status for Videos
func (h *XBMCHost) ToggleWatched() {
	retVal := ""
	h.executeJSONRPCEx("ToggleWatched", &retVal, nil)
}

func (h *XBMCHost) WaitForSettingsClosed() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		<-ticker.C
		if !h.AddonSettingsOpened() {
			return
		}
	}
}

// VideoLibraryHas tells whether Kodi's library has any movie or show, located under pathPrefix if it is not empty.
func (h *XBMCHost) VideoLibraryHas(pathPrefix string) bool {
	params := Object{"limits": Object{"start": 0, "end": 1}}
	if pathPrefix != "" {
		params["filter"] = Object{"field": "path", "operator": "startswith", "value": pathPrefix}
	}
	for _, method := range []string{"VideoLibrary.GetMovies", "VideoLibrary.GetTVShows"} {
		var ret struct {
			Limits VideoLibraryLimits `json:"limits"`
		}
		if err := h.executeJSONRPC(method, &ret, params); err != nil {
			log.Errorf("Error getting the library with %s: %s", method, err)
		} else if ret.Limits.Total != 0 {
			return true
		}
	}
	return false
}
