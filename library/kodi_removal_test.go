package library

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/xbmc"
)

// A show the user removed from Kodi goes, one that Kodi only refreshed stays, however it is known. TMDB does not answer,
// except for the show from the cache.
func TestShowRemovedFromKodi(t *testing.T) {
	strm := filepath.Join(t.TempDir(), "e.strm")
	os.WriteFile(strm, []byte("plugin://plugin.video.elementum/library/show/play/501/1/1"), 0644)
	other := kodiItem{"tvshowid": 1, "uniqueid": kodiItem{"tmdb": "777"}}

	for _, tc := range []struct {
		name  string
		shows any
		files []kodiItem
		keep  bool
	}{
		{"removed", []kodiItem{other}, nil, false},
		{"no shows left", nil, nil, false},
		{"back with its TMDB ID", []kodiItem{other, {"tvshowid": 2, "uniqueid": kodiItem{"tmdb": "501"}}}, nil, true},
		{"back with another ID", []kodiItem{other, {"tvshowid": 2, "uniqueid": kodiItem{"tvdb": "55501"}}}, nil, true},
		{"back, known by its episodes", []kodiItem{other, {"tvshowid": 2}}, []kodiItem{{"episodeid": 3, "file": strm}}, true},
		{"another one without IDs", []kodiItem{{"tvshowid": 2}}, []kodiItem{{"episodeid": 3, "file": "/tv/own.mkv"}}, false},
		{"Kodi does not answer", "error", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, isDown := listWorld(t)
			if _, err := writeShowStrm(testShow, true, true); err != nil {
				t.Fatal(err)
			}
			updateDBItem(testShow, StateActive, ShowType, testShow)
			dir := filepath.Join(ShowsLibraryPath(), "M501 (2000)")
			if _, err := os.Stat(dir); err != nil {
				t.Fatal(err)
			}
			*isDown = true
			config.Get().LibrarySyncKodiRemovals = true
			xbmc.XBMCJSONRPCPort = fakeKodi(t, func(req kodiRequest) any {
				if req.Method == "VideoLibrary.GetEpisodes" {
					return kodiItem{"episodes": tc.files}
				} else if tc.shows == "error" {
					return nil
				}
				return kodiItem{"tvshows": tc.shows}
			})

			removeKodiRemoved(uid.UniqueIDs{TMDB: testShow, TVDB: 55501}, ShowType)
			if _, err := os.Stat(dir); (err == nil) != tc.keep || IsInLibrary(testShow, ShowType) != tc.keep {
				t.Errorf("folder kept %v, in the library %v, want %v", err == nil, IsInLibrary(testShow, ShowType), tc.keep)
			}
		})
	}
}
