package library

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/jellyfin"
	"github.com/elgatito/elementum/util"
)

const jellyfinDebounce = 10 * time.Second

var (
	jellyfinTimerMu sync.Mutex // guards the timer only: a request must not wait for a running sync
	jellyfinTimer   *time.Timer
	jellyfinSyncMu  sync.Mutex // one sync at a time
	jellyfinLast    mirrorRun  // guarded by jellyfinSyncMu

	strmMovieRe   = regexp.MustCompile(`^/library/movie/play/(\d+)`)
	strmEpisodeRe = regexp.MustCompile(`^/library/show/play/(\d+)/(\d+)/(\d+)`)
)

// mirrorRun is a sync that wrote all it had to. The next one reads only what is as new as the newest file then. Times
// are compared with each other and not with our clock: the library can be on another computer.
type mirrorRun struct {
	src, dst, base string
	newest         time.Time
}

// RequestJellyfinSync mirrors the library to Jellyfin soon: calls within the debounce window make one sync.
func RequestJellyfinSync() {
	if config.Get().JellyfinLibraryPath == "" {
		return
	}
	jellyfinTimerMu.Lock()
	defer jellyfinTimerMu.Unlock()
	if jellyfinTimer != nil {
		jellyfinTimer.Stop()
	}
	jellyfinTimer = time.AfterFunc(jellyfinDebounce, func() {
		jellyfin.MediaUpdated(SyncJellyfin())
	})
}

// jellyfinStrm turns the content of a Kodi .strm into the play URL Jellyfin uses, "" if it is not an Elementum link.
func jellyfinStrm(base, content string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(content), "plugin://"+config.Get().Info.ID)
	if !ok {
		return ""
	}
	if m := strmMovieRe.FindStringSubmatch(rest); m != nil {
		id, _ := strconv.Atoi(m[1])
		return jellyfin.PlayURL(base, jellyfin.MoviePath(id))
	}
	if m := strmEpisodeRe.FindStringSubmatch(rest); m != nil {
		show, _ := strconv.Atoi(m[1])
		season, _ := strconv.Atoi(m[2])
		episode, _ := strconv.Atoi(m[3])
		return jellyfin.PlayURL(base, jellyfin.EpisodePath(show, season, episode))
	}
	return ""
}

// inside tells whether path is dir or lies under it.
func inside(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// SyncJellyfin makes JellyfinLibraryPath a mirror of LibraryPath: same folders and .nfo files, .strm files with
// play URLs. It writes only what differs and deletes only .strm and .nfo files, and returns what changed.
func SyncJellyfin() (updates []jellyfin.Update) {
	jellyfinSyncMu.Lock()
	defer jellyfinSyncMu.Unlock()

	src, dst := config.Get().LibraryPath, config.Get().JellyfinLibraryPath
	if dst == "" || src == "" {
		return nil
	}
	src, dst = filepath.Clean(src), filepath.Clean(dst)
	if inside(src, dst) || inside(dst, src) {
		log.Warningf("Jellyfin library %s must be a separate folder, not the library %s or inside it: not syncing", dst, src)
		return nil
	}

	// Deleting follows from what the walk saw: a library it could not read fully (an offline share) would empty
	// the mirror, and Jellyfin would drop the items with their watched state. So an unreadable folder stops the sync.
	want := map[string]bool{}
	last, run := jellyfinLast, mirrorRun{src: src, dst: dst, base: jellyfin.BaseURL()}
	jellyfinLast = mirrorRun{}
	same, failed := last.src == src && last.dst == dst && last.base == run.base, false
	walkErr := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		ext := filepath.Ext(p)
		if d.IsDir() || (ext != ".strm" && ext != ".nfo") {
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if st, err := os.Stat(p); err == nil {
			if st.ModTime().After(run.newest) {
				run.newest = st.ModTime()
			}
			if same && st.ModTime().Before(last.newest) && util.FileExists(out) {
				want[out] = true
				return nil
			}
		}
		data, err := os.ReadFile(p)
		if err != nil {
			want[out], failed = true, true // keep its mirror copy
			log.Warningf("Jellyfin mirror: cannot read %s: %s", p, err)
			return nil
		}
		if ext == ".strm" {
			url := jellyfinStrm(run.base, string(data))
			if url == "" {
				log.Debugf("Jellyfin mirror: %s is not an Elementum link, skipped", p)
				return nil
			}
			data = []byte(url)
		}
		want[out] = true
		old, err := os.ReadFile(out)
		if err == nil && bytes.Equal(old, data) {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
			failed = true
			log.Warningf("Jellyfin mirror: %s", err)
			return nil
		}
		if err := os.WriteFile(out, data, 0644); err != nil {
			failed = true
			log.Warningf("Jellyfin mirror: %s", err)
			return nil
		}
		kind := "Modified"
		if err != nil {
			kind = "Created"
		}
		updates = append(updates, jellyfin.Update{Path: out, UpdateType: kind})
		return nil
	})

	if walkErr != nil {
		log.Warningf("Jellyfin mirror: cannot read the library, not syncing: %s", walkErr)
		return updates
	}
	if !failed {
		jellyfinLast = run
	}

	var dirs []string
	filepath.WalkDir(dst, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
		} else if ext := filepath.Ext(p); (ext == ".strm" || ext == ".nfo") && !want[p] {
			if os.Remove(p) == nil {
				updates = append(updates, jellyfin.Update{Path: p, UpdateType: "Deleted"})
			}
		}
		return nil
	})
	slices.Reverse(dirs)
	for _, d := range dirs {
		if d != dst {
			os.Remove(d) // only succeeds on an empty folder
		}
	}

	if len(updates) > 0 {
		log.Infof("Jellyfin mirror: %d files changed", len(updates))
	}
	return updates
}
