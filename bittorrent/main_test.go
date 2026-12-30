package bittorrent

import (
	"os"
	"testing"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/xbmc"
)

// TestMain opens a real database and sets the folders that adding a torrent needs.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "bittorrent-test")
	if err != nil {
		panic(err)
	}
	info := &xbmc.AddonInfo{Profile: dir, TempPath: dir}
	if _, err := database.InitStormDB(&config.Configuration{Info: info}); err != nil {
		panic(err)
	}
	config.Get().Info = info
	config.Get().MagnetResolveTimeout = 10
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
