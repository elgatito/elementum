package proxy

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"
)

// TestProxyStartStop covers runtime enable/disable: the proxy must bind only
// once, keep serving on repeated starts, and free the port after stopping.
func TestProxyStartStop(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "ua=%s", r.UserAgent())
	}))
	defer target.Close()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	oldPort := ProxyPort
	ProxyPort = listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	defer func() { ProxyPort = oldPort }()

	proxyURL, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", ProxyPort))
	client := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}

	get := func() error {
		req, _ := http.NewRequest("GET", target.URL, nil)
		req.Header.Set("User-Agent", "SomeBot/1.0")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		return nil
	}

	StartProxy()
	first := activeProxy.Load()
	if first == nil || GetProxyClient() != proxyClient {
		t.Fatal("proxy did not start")
	}
	if StartProxy(); activeProxy.Load() != first {
		t.Fatal("second start replaced the running proxy")
	}
	if err := get(); err != nil {
		t.Fatalf("request through running proxy: %s", err)
	}

	StopProxy()
	if err := get(); err == nil {
		t.Fatal("proxy still reachable after stop")
	}

	if StartProxy(); activeProxy.Load() == nil {
		t.Fatal("proxy did not restart")
	}
	if err := get(); err != nil {
		t.Fatalf("request through restarted proxy: %s", err)
	}
	StopProxy()

	// Another program has the port: requests do not go there
	other, err := net.Listen("tcp", ip.HostPort("", ProxyPort))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if StartProxy(); GetProxyClient() != directClient {
		t.Error("requests go to the port of another program")
	}
}

// The proxy has no password.
func TestProxyIsLocal(t *testing.T) {
	xbmc.AddXBMCHost("1.0.0.9")
	remote := config.Args.RemoteHost
	defer func() { config.Args.RemoteHost = remote }()
	config.Args.RemoteHost = "1.0.0.10"
	h := localOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for from, want := range map[string]int{
		"127.0.0.1:5": 200, "[::1]:5": 200, "192.168.1.5:5": 200, "[fe80::1%eth0]:5": 200, "[::ffff:10.0.0.1]:5": 200,
		"100.64.0.1:5": 200, "1.0.0.8:5": 403, "[2a00:1450::1]:5": 403, "": 403,
		"1.0.0.9:5": 200, "1.0.0.10:5": 200, // Kodi
	} {
		r := httptest.NewRequest(http.MethodGet, "http://site.example/", nil)
		r.RemoteAddr = from
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code != want {
			t.Errorf("%q: %d, want %d", from, w.Code, want)
		}
	}
}

// A request must not go around a proxy that can't be used.
func TestChosenProxy(t *testing.T) {
	c := config.Get()
	old := *c
	defer func() { *c = old; Reload() }()
	for address, want := range map[string]string{"": "", "http://u:p%23@192.0.2.1:3128": "http://u:p%23@192.0.2.1:3128", "http://u:p#@192.0.2.1:3128": "error"} {
		c.ProxyUseHTTP, c.ProxyURL, c.InternalProxyEnabled, c.InternalDNSEnabled = true, address, false, false
		Reload()
		got := ""
		if u, err := chosenProxy(nil); err != nil {
			got = "error"
		} else if u != nil {
			got = u.String()
		}
		if got != want {
			t.Errorf("%q: %q, want %q", address, got, want)
		}
	}
}
