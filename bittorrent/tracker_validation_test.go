package bittorrent

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	lt "github.com/ElementumOrg/libtorrent-go"
)

func TestTrackerValidation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("CA certificates are looked up on Linux only")
	}
	defer func(f []string) { caFiles = f }(caFiles)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	caFiles = []string{ca + ".missing", ca}

	for _, c := range []struct {
		validate  bool
		env, want string
	}{
		{false, "", ca}, // the setting can be enabled later in the same session
		{true, "", ca},
		{true, "/user/choice.pem", "/user/choice.pem"},
	} {
		t.Setenv("SSL_CERT_FILE", c.env)
		settings := lt.DefaultSettings()
		setTrackerValidation(settings, c.validate)
		if got := settings.GetBool("validate_https_trackers"); got != c.validate {
			t.Errorf("validation %v, want %v", got, c.validate)
		}
		if got := os.Getenv("SSL_CERT_FILE"); got != c.want {
			t.Errorf("CA file %q, want %q", got, c.want)
		}
		lt.DeleteSettingsPack(settings)
	}
}
