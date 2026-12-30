package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/xbmc"
)

func TestTopComponent(t *testing.T) {
	for in, want := range map[string]string{
		"movie.mkv":        "movie.mkv",
		"Show/S01/e01.mkv": "Show",
		".abcdef.parts":    ".abcdef.parts",
	} {
		if got := topComponent(in); got != want {
			t.Errorf("topComponent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEntrySizeAndRoot(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(dir, "a", "x"), make([]byte, 10), 0o644)
	os.WriteFile(filepath.Join(dir, "a", "b", "y"), make([]byte, 5), 0o644)

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Allocated size rounds up to filesystem blocks
	a := entrySize(root.FS(), "a")
	if a < 15 {
		t.Errorf("entrySize = %d, want at least 15", a)
	}
	os.WriteFile(filepath.Join(dir, "c"), []byte("1"), 0o644)
	c := entrySize(root.FS(), "c")
	if total, leftovers := downloadPathUsage(root.FS(), map[string]bool{"a": true}); total != a+c || leftovers != c {
		t.Errorf("downloadPathUsage = %d, %d, want %d, %d", total, leftovers, a+c, c)
	}
	if err := root.RemoveAll("../outside"); err == nil {
		t.Error("RemoveAll escaped the download root")
	}
}

func TestUnownedPath(t *testing.T) {
	owned := map[string]bool{"Movie": true}
	for name, want := range map[string]string{
		"old.mkv": "old.mkv", "Show/S01/": "Show/S01", "Movies": "Movies",
		"": "", ".": "", "/": "", "..": "", "../x": "", "a/../..": "", "/etc": "", "Movie": "", "Movie/a.mkv": "", "x/../Movie": "", "./Movie": "",
	} {
		if got, err := unownedPath(owned, name); got != want || (err == nil) != (want != "") {
			t.Errorf("unownedPath(%q) = %q, %v, want %q", name, got, err, want)
		}
	}
}

func TestElementumDirsAreNoLeftovers(t *testing.T) {
	d := filepath.Join(t.TempDir(), "downloads")
	if err := config.LogFile.Open(filepath.Join(d, "elementum.log"), 1); err != nil {
		t.Fatal(err)
	}
	defer config.LogFile.Close()
	got := elementumDirs(&config.Configuration{
		DownloadPath: d, TorrentsPath: filepath.Join(d, "elementum", "torrents"), LibraryPath: filepath.Join(d, "library"),
		CompletedMoviesPath: filepath.Join(d, "movies"), CompletedShowsPath: filepath.Join(d, "shows", "all"),
		Info: &xbmc.AddonInfo{Profile: filepath.Dir(d), TempPath: d + "-temp"},
	})
	if len(got) != 6 || !got["movies"] || !got["shows"] || !got["elementum"] || !got["library"] || !got["elementum.log"] || !got["elementum.log.crash"] {
		t.Errorf("got %v", got)
	}
}

func TestNoLeftoversWhileTorrentsLoad(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "movie.mkv")
	os.WriteFile(file, []byte("x"), 0o644)
	defer func(p string) { config.Get().DownloadPath = p }(config.Get().DownloadPath)
	config.Get().DownloadPath = dir

	s := &bittorrent.Service{}
	r := gin.New()
	r.GET("/list", LeftoversWeb(s))
	r.POST("/delete", LeftoversWebDelete(s))
	for _, req := range []*http.Request{
		httptest.NewRequest("GET", "/list", nil),
		httptest.NewRequest("POST", "/delete?path=movie.mkv", nil),
	} {
		w := httptest.NewRecorder()
		if r.ServeHTTP(w, req); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s = %d %q", req.URL, w.Code, w.Body.String())
		}
	}
	if _, err := os.Stat(file); err != nil {
		t.Error(err)
	}
}

func TestLeftoversFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a #1.mkv"), []byte("0123456789"), 0o644)
	os.WriteFile(filepath.Join(filepath.Dir(dir), "secret"), []byte("x"), 0o644)
	config.Get().DownloadPath = dir

	r := gin.New()
	r.GET("/cmd/leftovers/files/*path", LeftoversFile)
	get := func(target, rng string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", target, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	if w := get("/cmd/leftovers/files/a%20%231.mkv", "bytes=2-4"); w.Code != http.StatusPartialContent || w.Body.String() != "234" {
		t.Errorf("range request = %d %q", w.Code, w.Body.String())
	}
	if w := get("/cmd/leftovers/files/a%20%231.mkv", ""); w.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Error("a downloaded page would run as one of Elementum's own")
	}
	if w := get("/cmd/leftovers/files/..%2fsecret", ""); w.Code == http.StatusOK {
		t.Errorf("escaped download path: %d %q", w.Code, w.Body.String())
	}
}
