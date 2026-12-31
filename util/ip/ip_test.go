package ip

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/xbmc"
	"github.com/gin-gonic/gin"
)

func TestLocalIPFor(t *testing.T) {
	if got, err := LocalIPFor("127.0.0.1"); err != nil || !got.IsLoopback() {
		t.Errorf("got %v, %v, want loopback", got, err)
	}
}

func TestLocalIPIsNotKodis(t *testing.T) {
	if got, _ := LocalIP(&xbmc.XBMCHost{Host: "127.0.0.1"}); !got.IsLoopback() {
		t.Errorf("local Kodi: got %v, want loopback", got)
	}
	// Remote Kodi (TEST-NET-1): the URL must point to us, not back to Kodi
	if got, _ := LocalIP(&xbmc.XBMCHost{Host: "192.0.2.1"}); got.String() == "192.0.2.1" {
		t.Errorf("remote Kodi: got Kodi's own address %v", got)
	}
}

func TestURLs(t *testing.T) {
	args := config.Args
	defer func() { config.Args = args }()

	for host, want := range map[string]string{
		"": "http://127.0.0.1:65220", "0.0.0.0": "http://127.0.0.1:65220", "::": "http://127.0.0.1:65220",
		"192.168.1.5": "http://192.168.1.5:65220", "::1": "http://[::1]:65220", "[::1]": "http://[::1]:65220", "nas": "http://nas:65220",
	} {
		config.Args.LocalHost, config.Args.LocalPort = host, 65220
		if got := LocalURL(); got != want {
			t.Errorf("listening on %q: %s, want %s", host, got, want)
		}
	}

	for _, c := range []struct {
		name, from, to, external, kodi, want string
	}{
		{"from this machine", "127.0.0.1:5", "127.0.0.1", "", "", "http://127.0.0.1:65220"},
		{"from this machine, IPv6", "[::1]:5", "::1", "", "", "http://[::1]:65220"},
		{"with an external IP", "127.0.0.1:5", "127.0.0.1", "203.0.113.9", "", "http://127.0.0.1:65220"},
		{"from another one", "10.9.8.7:5", "10.9.8.1", "", "", "http://10.9.8.1:65220"},
		{"from another one, IPv6", "[2001:db8::7]:5", "2001:db8::1", "", "", "http://[2001:db8::1]:65220"},
		{"from behind NAT", "10.9.8.7:5", "10.9.8.1", "203.0.113.9", "", "http://203.0.113.9:65220"},
		{"for a remote Kodi", "127.0.0.1:5", "127.0.0.1", "203.0.113.9", "192.0.2.1", "http://203.0.113.9:65220"},
	} {
		config.Args.ServerExternalIP, config.Args.RemoteHost = c.external, c.kodi
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = c.from
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP(c.to), Port: 65220}))
		if got := GetContextHTTPHost(&gin.Context{Request: r}); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
