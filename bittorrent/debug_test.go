package bittorrent

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/xbmc"
)

func TestDebugBundleWithoutKodi(t *testing.T) {
	args, local := config.Args, xbmc.XBMCLocalHost
	defer func() { config.Args, xbmc.XBMCLocalHost = args, local }()
	xbmc.XBMCLocalHost = nil
	useServer(t)
	useLog(t, "too old"+strings.Repeat("x", maxOwnLog-4)+"last")

	if b := debugBundle(false, "?tail=1"); !strings.HasSuffix(b, "xlast") || strings.Contains(b, "too old") {
		t.Errorf("%d bytes, ending in %q", len(b), b[max(0, len(b)-20):])
	}
	if b := debugBundle(true, ""); !strings.HasSuffix(b, "xlast") || !strings.Contains(b, "too old") {
		t.Errorf("a download has the whole log: %d bytes", len(b))
	}
}

func TestDebugBundleChoosesTheLog(t *testing.T) {
	args, local, port := config.Args, xbmc.XBMCLocalHost, xbmc.XBMCExJSONRPCPort
	defer func() { config.Args, xbmc.XBMCLocalHost, xbmc.XBMCExJSONRPCPort = args, local, port }()
	useServer(t)
	useLog(t, "own line")

	// The add-on in Kodi: it has the log at a path that is not on this machine
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var req struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
				}
				if json.NewDecoder(c).Decode(&req) != nil {
					return
				}
				result := any("/no/such/kodi.log")
				if req.Method == "GetKodiLog" {
					result = []byte("kodi line")
				}
				json.NewEncoder(c).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
			}()
		}
	}()
	_, xbmc.XBMCExJSONRPCPort, _ = net.SplitHostPort(l.Addr().String())
	xbmc.XBMCLocalHost = &xbmc.XBMCHost{Host: "127.0.0.1"}

	for _, c := range []struct {
		name      string
		ownLog    bool
		logPath   string
		own, kodi bool
	}{
		{"Kodi's log has Elementum's lines", false, "", false, true},
		{"unless they go only to a file", false, "set", true, true},
		{"only Elementum's log", true, "", true, false},
	} {
		config.Args.LogPath = c.logPath
		b := debugBundle(c.ownLog, "?tail=1")
		if own, kodi := strings.Contains(b, "own line"), strings.Contains(b, "kodi line"); own != c.own || kodi != c.kodi {
			t.Errorf("%s: own log %v, Kodi's %v", c.name, own, kodi)
		}
	}
}

// useServer answers the pages of the bundle: a closed port takes 30 s to fail on some machines.
func useServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	host, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	config.Args.LocalHost = host
	config.Args.LocalPort, _ = strconv.Atoi(port)
}

func useLog(t *testing.T, content string) {
	path := filepath.Join(t.TempDir(), "elementum.log")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.LogFile.Open(path, 1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(config.LogFile.Close)
}

func debugBundle(ownLog bool, query string) string {
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/debug/bundle"+query, nil)
	DebugBundle(nil, ownLog)(ctx)
	return w.Body.String()
}
