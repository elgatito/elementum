package library

import (
	"encoding/json"
	"net"
	"testing"

	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/xbmc"
)

type kodiRequest struct {
	ID     uint64
	Method string
	Params json.RawMessage
}

// fakeKodi answers every JSON-RPC request with result, which can be a func of the request, and returns its port.
func fakeKodi(t *testing.T, result any) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			var req kodiRequest
			if json.NewDecoder(c).Decode(&req) == nil {
				result := result
				if f, ok := result.(func(kodiRequest) any); ok {
					result = f(req)
				}
				json.NewEncoder(c).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
			}
			c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

// A scan whose end was not notified must not block library updates forever.
func TestCheckKodiScan(t *testing.T) {
	l := uid.Get()
	oldPort, oldHost := xbmc.XBMCExJSONRPCPort, xbmc.XBMCLocalHost
	t.Cleanup(func() {
		xbmc.XBMCExJSONRPCPort, xbmc.XBMCLocalHost = oldPort, oldHost
		l.Running, l.Pending = uid.Status{}, uid.Status{}
	})
	xbmc.XBMCLocalHost = &xbmc.XBMCHost{Host: "127.0.0.1"}

	for name, c := range map[string]struct {
		port string
		want bool // still scanning
	}{
		"Kodi is scanning":       {fakeKodi(t, map[string]bool{kodiScanning: true}), true},
		"Kodi is not scanning":   {fakeKodi(t, map[string]bool{kodiScanning: false}), false},
		"Kodi does not answer":   {"1", true},
		"Kodi answers otherwise": {fakeKodi(t, map[string]bool{}), true},
	} {
		xbmc.XBMCExJSONRPCPort = c.port
		l.Pending = uid.Status{}
		MarkKodiRefresh()
		checkKodiScan()
		if l.Running.IsKodi.Load() != c.want || l.Pending.IsOverall.Load() == c.want {
			t.Errorf("%s: running %v, refresh planned %v; want running %v", name, l.Running.IsKodi.Load(), l.Pending.IsOverall.Load(), c.want)
		}
	}
}

// A scan request that did not reach Kodi is sent again later.
func TestRefreshKodiRetries(t *testing.T) {
	l := uid.Get()
	oldPort, oldHost := xbmc.XBMCJSONRPCPort, xbmc.XBMCLocalHost
	t.Cleanup(func() {
		if kodiScanRetry != nil {
			kodiScanRetry.Stop()
		}
		kodiScanRetry = nil
		xbmc.XBMCJSONRPCPort, xbmc.XBMCLocalHost = oldPort, oldHost
		l.Running, l.Pending = uid.Status{}, uid.Status{}
	})
	xbmc.XBMCLocalHost = &xbmc.XBMCHost{Host: "127.0.0.1"}

	for _, c := range []struct {
		port string
		want bool
	}{{fakeKodi(t, "OK"), false}, {"1", true}} {
		xbmc.XBMCJSONRPCPort = c.port
		PlanKodiUpdate()
		RefreshKodi()
		if got := kodiScanRetry != nil; got != c.want || l.Running.IsKodi.Load() {
			t.Errorf("port %s: retry planned %v, want %v; running %v", c.port, got, c.want, l.Running.IsKodi.Load())
		}
	}
}
