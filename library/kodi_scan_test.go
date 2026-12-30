package library

import (
	"testing"

	"github.com/elgatito/elementum/library/uid"
	"github.com/elgatito/elementum/xbmc"
	"github.com/elgatito/elementum/xbmc/xbmctest"
)

type kodiRequest = xbmctest.Request

// fakeKodi answers every JSON-RPC request with result, which can be a func of the request, and returns its port.
func fakeKodi(t *testing.T, result any) string {
	return xbmctest.Serve(t, func(req kodiRequest) any {
		if f, ok := result.(func(kodiRequest) any); ok {
			return f(req)
		}
		return result
	})
}

// A scan whose end was not notified must not block library updates forever.
func TestCheckKodiScan(t *testing.T) {
	l := uid.Get()
	oldPort, oldExPort, oldHost := xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort, xbmc.XBMCLocalHost
	t.Cleanup(func() {
		xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort, xbmc.XBMCLocalHost = oldPort, oldExPort, oldHost
		resetStatus(&l.Running, &l.Pending)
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
		xbmc.XBMCJSONRPCPort, xbmc.XBMCExJSONRPCPort = c.port, "1"
		resetStatus(&l.Pending)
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
		resetStatus(&l.Running, &l.Pending)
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
