package proxy

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
		ap.Detect(t.Context(), "203.0.113.1")
	}
	wg.Wait()
	if ap.config.Load() == nil {
		t.Fatal("the list was not read")
	}
	for host, want := range map[string]string{"192.0.2.7": "http://proxy.test:3128", "203.0.113.1": ""} {
		if got := ap.Detect(t.Context(), host); got != want {
			t.Errorf("%s: proxy %q, want %q", host, got, want)
		}
	}

	// The server is gone and the list is old: it still counts, also after a restart
	srv.Close()
	saved := getCacheFilePath()
	_config.CreatedAt = time.Now().Add(-2 * CACHE_TTL)
	if err := saveConfigToFile(saved, _config); err != nil {
		t.Fatal(err)
	}
	_config, ap = nil, &AntizapretProxy{}
	ap.Update()
	if got := ap.Detect(t.Context(), "192.0.2.7"); got == "" {
		t.Error("an old list is not used")
	}
}

// Looking up a host for each request makes lists slow.
func TestAntizapretRemembersHosts(t *testing.T) {
	c := config.Get()
	old := *c
	defer func() { *c = old }()
	c.InternalDNSEnabled = true
	var lookups atomic.Int32
	site := answering("192.0.2.7", 0)
	r, _ := site.make()
	dial := r.Dial
	r.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		lookups.Add(1)
		return dial(ctx, network, address)
	}
	defer commonResolvers.Store(commonResolvers.Swap(&resolvers{&resolver{make: func() (*net.Resolver, error) { return &net.Resolver{PreferGo: true, Dial: r.Dial}, nil }}}))

	ap := &AntizapretProxy{}
	list := func(netaddr string) *AntizapretConfig {
		return &AntizapretConfig{ProxyURL: "http://proxy.test:3128", ThreePartSuffixesPattern: `\.co\.uk$`, Special: []SpecialEntry{{netaddr, 24}}}
	}
	ap.config.Store(list("192.0.2.0"))
	first := int32(0)
	for range 5 {
		if ap.Detect(t.Context(), "site.example") == "" {
			t.Fatal("not sent through the proxy")
		}
		if first == 0 {
			first = lookups.Load()
		}
	}
	if n := lookups.Load(); n == 0 || n != first {
		t.Errorf("%d lookups after the first request, %d after five", first, n)
	}
	ap.config.Store(list("198.51.100.0"))
	if got := ap.Detect(t.Context(), "site.example"); got != "" {
		t.Errorf("a new list does not count, still %q", got)
	}
}
