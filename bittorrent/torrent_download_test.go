package bittorrent

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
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
