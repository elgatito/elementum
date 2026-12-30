package proxy

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/xbmc"
)

// The list comes from a server, and is read in the background: what is wrong in it must not stop Elementum.
func TestAntizapretCutOffList(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// 60000 letters of names are announced, the packed ones are a few
		fmt.Fprintf(w, `domains = {
"test":{3:60000},
};
var d_ipaddr = "1 2";
var special = [
["10.0.0.0", 8],["192.0.2.0", 24]
];
var domains_lzp = "%s";
var mask_lzp = "%s";
var patterns = {'!': 'info'};
var patterns = {'!': '????'};
if (/\.co\.uk$/.test(host)) {}
return "PROXY proxy.test:3128; DIRECT";`, b64("abcdefghi"), b64("\x00\x00"))
	}))
	defer srv.Close()
	c := config.Get()
	old := *c
	c.Info, c.AntizapretPacUrl = &xbmc.AddonInfo{Profile: t.TempDir()}, srv.URL
	_config = nil
	defer func() { *c, _config = old, nil }()

	ap := &AntizapretProxy{}
	var wg sync.WaitGroup
	wg.Go(ap.Update) // while requests ask for a proxy
	for range 100 {
		ap.Detect("203.0.113.1")
	}
	wg.Wait()
	if ap.config.Load() == nil {
		t.Fatal("the list was not read")
	}
	for host, want := range map[string]string{"192.0.2.7": "http://proxy.test:3128", "203.0.113.1": ""} {
		if got := ap.Detect(host); got != want {
			t.Errorf("%s: proxy %q, want %q", host, got, want)
		}
	}
}
