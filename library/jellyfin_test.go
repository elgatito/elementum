package library

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/jellyfin"
	"github.com/elgatito/elementum/xbmc"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0755)
	if err := os.WriteFile(p, []byte(s), 0644); err != nil {
		t.Fatal(err)
	}
}

func setupMirror(t *testing.T) (src, dst string) {
	c := config.Get()
	oldL, oldJ, oldInfo := c.LibraryPath, c.JellyfinLibraryPath, c.Info
	t.Cleanup(func() { c.LibraryPath, c.JellyfinLibraryPath, c.Info = oldL, oldJ, oldInfo })
	root := t.TempDir()
	src, dst = filepath.Join(root, "lib"), filepath.Join(root, "jf")
	c.LibraryPath, c.JellyfinLibraryPath, c.Info = src, dst, &xbmc.AddonInfo{ID: "plugin.video.elementum"}
	return
}

func TestSyncJellyfin(t *testing.T) {
	src, dst := setupMirror(t)
	const pre = "plugin://plugin.video.elementum"
	write(t, src+"/Movies/M (2000)/M (2000).strm", pre+"/library/movie/play/603")
	write(t, src+"/Movies/M (2000)/M (2000).nfo", "<movie/>")
	write(t, src+"/Shows/S/S S01E02.strm", pre+"/library/show/play/1399/1/2?x=1")
	write(t, src+"/Shows/S/tvshow.nfo", "<tvshow/>")
	write(t, src+"/Shows/S/other.strm", "http://example.com/video")
	write(t, src+"/Shows/S/poster.jpg", "img")

	if n := len(SyncJellyfin()); n != 4 {
		t.Fatalf("first sync changed %d files, want 4", n)
	}
	got := func(p string) string { b, _ := os.ReadFile(filepath.Join(dst, p)); return string(b) }
	if got("Movies/M (2000)/M (2000).strm") != jellyfin.PlayURL(jellyfin.BaseURL(), jellyfin.MoviePath(603)) ||
		got("Shows/S/S S01E02.strm") != jellyfin.PlayURL(jellyfin.BaseURL(), jellyfin.EpisodePath(1399, 1, 2)) ||
		got("Shows/S/tvshow.nfo") != "<tvshow/>" {
		t.Error("wrong mirror content")
	}
	for _, p := range []string{"Shows/S/other.strm", "Shows/S/poster.jpg"} {
		if _, err := os.Stat(filepath.Join(dst, p)); err == nil {
			t.Errorf("%s was mirrored", p)
		}
	}
	if u := SyncJellyfin(); len(u) != 0 {
		t.Errorf("unchanged library rewrote %v", u)
	}

	// A new address rewrites the .strm files only.
	config.Get().JellyfinElementumURL = "http://nas:65220"
	defer func() { config.Get().JellyfinElementumURL = "" }()
	if u := SyncJellyfin(); len(u) != 2 || u[0].UpdateType != "Modified" {
		t.Errorf("address change: %v", u)
	}

	// Stale files go, a foreign file and its folder stay.
	write(t, dst+"/Movies/Old/Old.strm", "x")
	write(t, dst+"/Movies/Old/Old.nfo", "x")
	write(t, dst+"/Movies/Mine/cover.jpg", "x")
	write(t, dst+"/Movies/Mine/gone.strm", "x")
	os.MkdirAll(dst+"/Movies/Empty", 0755)
	os.RemoveAll(src + "/Shows")
	SyncJellyfin()
	for _, p := range []string{"Movies/Old", "Movies/Empty", "Shows", "Movies/Mine/gone.strm"} {
		if _, err := os.Stat(filepath.Join(dst, p)); err == nil {
			t.Errorf("%s was not removed", p)
		}
	}
	for _, p := range []string{"Movies/Mine/cover.jpg", "Movies/M (2000)/M (2000).strm"} {
		if _, err := os.Stat(filepath.Join(dst, p)); err != nil {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestSyncJellyfinRefuses(t *testing.T) {
	src, dst := setupMirror(t)
	write(t, src+"/Movies/a.strm", "plugin://plugin.video.elementum/library/movie/play/1")
	write(t, dst+"/stale.strm", "x")
	c := config.Get()
	for _, j := range []string{"", src, filepath.Join(src, "mirror"), filepath.Dir(src)} {
		c.JellyfinLibraryPath = j
		if u := SyncJellyfin(); len(u) != 0 {
			t.Errorf("synced into %q", j)
		}
	}
	if _, err := os.Stat(dst + "/stale.strm"); err != nil {
		t.Error("a refused sync deleted files")
	}
}

func TestSyncJellyfinKeepsMirrorOfUnreadableLibrary(t *testing.T) {
	src, dst := setupMirror(t)
	write(t, src+"/Movies/a/a.strm", "plugin://plugin.video.elementum/library/movie/play/1")
	if u := SyncJellyfin(); len(u) != 1 {
		t.Fatalf("first sync: %v", u)
	}
	// An offline share looks like a missing folder: the mirror must not be emptied.
	if err := os.Rename(src, src+".offline"); err != nil {
		t.Fatal(err)
	}
	if u := SyncJellyfin(); len(u) != 0 {
		t.Errorf("synced a missing library: %v", u)
	}
	if _, err := os.Stat(dst + "/Movies/a/a.strm"); err != nil {
		t.Error("the mirror lost its files while the library was missing")
	}
}

// Only files as new as the newest one of the last sync are read again, unless that sync could not write everything.
func TestSyncJellyfinReadsNewFilesOnly(t *testing.T) {
	src, dst := setupMirror(t)
	old := time.Now().Add(-time.Hour)
	put := func(name, text string, at time.Time) {
		write(t, filepath.Join(src, name), text)
		os.Chtimes(filepath.Join(src, name), at, at)
	}
	got := func(name string) string { b, _ := os.ReadFile(filepath.Join(dst, name)); return string(b) }
	put("a.nfo", "a", old)
	put("b.nfo", "b", old.Add(time.Minute))
	SyncJellyfin()

	put("a.nfo", "not read", old)
	put("b.nfo", "b2", old.Add(time.Minute)) // changed in the same moment as the last file
	os.Remove(filepath.Join(dst, "a.nfo"))
	if u := SyncJellyfin(); len(u) != 2 || got("a.nfo") != "not read" || got("b.nfo") != "b2" {
		t.Errorf("a file that is gone from the mirror, and a changed one: %v, %q, %q", u, got("a.nfo"), got("b.nfo"))
	}
	put("a.nfo", "a3", old)
	if u := SyncJellyfin(); len(u) != 0 {
		t.Errorf("an old file was read again: %v", u)
	}

	// The mirror file can't be written: the next sync reads everything.
	put("c.nfo", "c", old.Add(2*time.Minute))
	os.MkdirAll(filepath.Join(dst, "c.nfo"), 0755)
	SyncJellyfin()
	os.Remove(filepath.Join(dst, "c.nfo"))
	if SyncJellyfin(); got("a.nfo") != "a3" || got("c.nfo") != "c" {
		t.Errorf("after a failed write: %q, %q", got("a.nfo"), got("c.nfo"))
	}
}
