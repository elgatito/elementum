package proxy

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
)

// Lists send many requests at once, which must not need a new TLS connection each time.
func TestDirectClientReusesConnections(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(10 * time.Millisecond)
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	for range 5 {
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				resp, err := directClient.Get(srv.URL)
				if err != nil {
					t.Error(err)
					return
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			})
		}
		wg.Wait()
	}
	if n := conns.Load(); n > 40 {
		t.Errorf("100 requests opened %d connections", n)
	}
}

// Requests of a list to one service share a connection, and still go through what the settings ask for.
func TestAPIClientUsesHTTP2(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("request came over %s", r.Proto)
		}
	}))
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	get := func() {
		resp, err := GetAPIClient().Get(srv.URL)
		if err != nil {
			t.Error(err)
			return
		}
		resp.Body.Close()
	}
	get() // the page of a list comes before its items
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(get)
	}
	wg.Wait()
	if n := conns.Load(); n != 1 {
		t.Errorf("41 requests opened %d connections", n)
	}

	c := config.Get()
	old := *c
	defer func() { *c = old }()
	c.InternalProxyEnabled, c.InternalProxyAppRequests = true, true
	if GetAPIClient() != proxyClient {
		t.Error("the internal proxy is skipped")
	}
}
