package bittorrent

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	config.Args.LocalPort = 1 // nothing listens there
	config.Args.LogPath = filepath.Join(t.TempDir(), "elementum.log")
	if err := os.WriteFile(config.Args.LogPath, []byte("too old"+strings.Repeat("x", maxOwnLog-4)+"last"), 0o600); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/debug/bundle", nil)
	DebugBundle(nil)(ctx)
	if b := w.Body.String(); !strings.HasSuffix(b, "xlast") || strings.Contains(b, "too old") {
		t.Errorf("%d bytes, ending in %q", len(b), b[max(0, len(b)-20):])
	}
}
