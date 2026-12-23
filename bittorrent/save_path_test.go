package bittorrent

import (
	"testing"

	lt "github.com/ElementumOrg/libtorrent-go"
	"github.com/elgatito/elementum/config"
)

func TestTorrentSavePath(t *testing.T) {
	s := &Service{config: &config.Configuration{TemporaryPath: t.TempDir()}}
	if got := s.torrentSavePath(config.StorageFile); got != "" {
		t.Fatalf("file storage unexpectedly redirected to %q", got)
	}
	s.config.DownloadPath = "." // an unset folder, as config.Reload leaves it
	if got := s.torrentSavePath(config.StorageMemory); got != s.config.TemporaryPath {
		t.Fatalf("memory storage with an unset folder: got %q, want the temporary directory", got)
	}
	if got := s.torrentSavePath(config.StorageFile); got != "." {
		t.Fatalf("file storage unexpectedly redirected to %q", got)
	}
	s.config.DownloadPath = t.TempDir()
	for _, storage := range []int{config.StorageFile, config.StorageMemory} {
		if got := s.torrentSavePath(storage); got != s.config.DownloadPath {
			t.Fatalf("storage %d ignored configured path: %q", storage, got)
		}
	}
}

func TestMemoryTorrentWithoutDownloadPath(t *testing.T) {
	s := &Service{config: &config.Configuration{TemporaryPath: t.TempDir()}}
	settings := lt.NewSettingsPack()
	defer lt.DeleteSettingsPack(settings)
	settings.SetStr("listen_interfaces", "127.0.0.1:0")
	for _, key := range []string{"enable_dht", "enable_lsd", "enable_upnp", "enable_natpmp"} {
		settings.SetBool(key, false)
	}
	session, err := lt.NewSession(settings, lt.WrappedSessionHandleAddDefaultPlugins)
	if err != nil {
		t.Fatal(err)
	}
	defer lt.DeleteSession(session)
	handle, err := session.GetHandle()
	if err != nil {
		t.Fatal(err)
	}
	params := lt.NewAddTorrentParams()
	defer lt.DeleteAddTorrentParams(params)
	params.SetMemoryStorage(32 << 20)
	ec := lt.NewErrorCode()
	defer lt.DeleteErrorCode(ec)
	lt.ParseMagnetUri("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", params, ec)
	if ec.Failed() {
		t.Fatal(ec.Message())
	}
	path := s.torrentSavePath(config.StorageMemory)
	params.SetSavePath(path)
	th, err := handle.AddTorrent(params, ec)
	if err != nil {
		t.Fatal(err)
	}
	if ec.Failed() || !th.IsValid() {
		t.Fatalf("AddTorrent with save_path %q: %v", path, ec.Message())
	}
	if path != s.config.TemporaryPath {
		t.Fatalf("expected Elementum temporary directory, got %q", path)
	}
}
