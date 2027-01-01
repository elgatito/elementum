package bittorrent

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/xbmc"
)

func useTempPath(t *testing.T) {
	c := config.Get()
	oldInfo, oldProxy := c.Info, c.InternalProxyEnabled
	c.Info, c.InternalProxyEnabled = &xbmc.AddonInfo{TempPath: t.TempDir()}, false
	t.Cleanup(func() { c.Info, c.InternalProxyEnabled = oldInfo, oldProxy })
}

// A search downloads many .torrent files at once, each must keep its own content.
func TestParallelDownloads(t *testing.T) {
	useTempPath(t)
	content := func(path string) []byte { return bytes.Repeat([]byte(path), 10_000) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(content(r.URL.Path))
	}))
	defer srv.Close()

	got := make([][]byte, 100)
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() {
			var err error
			if got[i], err = (&TorrentFile{URI: fmt.Sprintf("%s/%02d", srv.URL, i)}).Download(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for i, b := range got {
		if !bytes.Equal(b, content(fmt.Sprintf("/%02d", i))) {
			t.Fatalf("download %d has the content of another one", i)
		}
	}
}

// Providers return anything, a broken torrent must be an error and not a panic.
func TestMalformedTorrents(t *testing.T) {
	useTempPath(t)
	for _, in := range []string{"", "d4:infodee", "d4:infoi1ee", "d4:infod4:name1:a7:private1:1ee"} {
		(&TorrentFile{}).LoadFromBytes([]byte(in))
	}
	NewTorrentFile("magnet:?xt=urn:btih:\x7f%zz")
	NewTorrentFile("magnet:?")
}

// The second search finds the .torrent that the first one has downloaded, by the link of the provider.
func TestResolveKeepsDownloadedTorrent(t *testing.T) {
	useTempPath(t)
	c := config.Get()
	oldCache := c.UseCacheTorrents
	c.UseCacheTorrents = true
	defer func() { c.UseCacheTorrents = oldCache }()

	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Write([]byte("d8:announce11:http://a/an4:infod6:lengthi5e4:name1:a12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaaee"))
	}))
	defer srv.Close()

	for i := range 2 {
		f := &TorrentFile{URI: srv.URL + "/file.torrent"}
		if err := f.Resolve(); err != nil {
			t.Fatal(err)
		}
		if f.InfoHash == "" || f.Name != "a" {
			t.Errorf("torrent %d: hash %q, name %q", i+1, f.InfoHash, f.Name)
		}
	}
	if requests != 1 {
		t.Errorf("got %d downloads, want 1", requests)
	}
}

// The database has torrents of older versions, and records without one.
func TestTorrentFromMetadata(t *testing.T) {
	useTempPath(t)
	saved := 0
	for in, want := range map[string]string{
		"": "", "{": "", "junk": "", "d4:name1:ae": "",
		`{"uri":"magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567"}`:              "0123456789abcdef0123456789abcdef01234567",
		"d4:infod6:lengthi5e4:name1:a12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaaee": "d0d24694da2b8aa2fb5978c5a9f0ded040b4fb36",
		// Not in the order of the alphabet, as some programs write it: the hash is of the info as it is
		"d4:infod4:name1:a6:lengthi5e12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaae8:url-list1:xe": "e63fd68b74c6ba345a2343bf975fc5dd98b2db69",
	} {
		if f := fromMetadata([]byte(in), (*TorrentFile).parse); (f != nil) != (want != "") || f != nil && f.InfoHash != want {
			t.Errorf("%q: read %+v, want the hash %q", in, f, want)
		} else if files, _ := os.ReadDir(config.Get().Info.TempPath); len(files) != saved {
			t.Errorf("%q: reading it has saved a file", in)
		}
		got := ""
		if f := TorrentFromMetadata([]byte(in)); f != nil {
			if got = f.InfoHash; !f.IsMagnet() {
				saved++
			}
		}
		if got != want {
			t.Errorf("%q: hash %q, want %q", in, got, want)
		}
	}
}

// One torrent found by many providers at once is one file, which is never seen half written.
func TestSaveSameTorrentAtOnce(t *testing.T) {
	useTempPath(t)
	content := func(i int) []byte { return bytes.Repeat([]byte{byte('a' + i)}, 200_000) }
	path := filepath.Join(config.Get().Info.TempPath, "a.torrent")
	saveTorrentFile(path, content(0))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 20 {
				if err := saveTorrentFile(path, content(i)); err != nil {
					t.Error(err)
				}
				if b, err := os.ReadFile(path); err != nil || len(b) != 200_000 || !bytes.Equal(b, content(int(b[0]-'a'))) {
					t.Errorf("read a mixed or unfinished file of %d bytes, %v", len(b), err)
				}
			}
		})
	}
	wg.Wait()
	if files, _ := os.ReadDir(filepath.Dir(path)); len(files) != 1 {
		t.Errorf("%d files are left, want 1", len(files))
	}
}
