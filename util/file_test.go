package util

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReplaceFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "settings.json")
	if err := ReplaceFile(p, []byte("one"), 0600, true); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	// Simulated failure: the target is a non-empty directory, so the rename fails.
	bad := filepath.Join(dir, "d")
	os.MkdirAll(filepath.Join(bad, "x"), 0700)
	if err := ReplaceFile(bad, []byte("two"), 0600, false); err == nil {
		t.Fatal("expected error")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	if b, _ := os.ReadFile(p); string(b) != "one" {
		t.Fatalf("original changed: %s", b)
	}
}

func TestSubstitutePaths(t *testing.T) {
	const local = "/data/library/Movies/A (2020)/A (2020).strm"
	for _, c := range []struct{ kodi, separator, want string }{
		{"/storage/library", "/", "/storage/library/Movies/A (2020)/A (2020).strm"},
		{"/storage/library/", "/", "/storage/library/Movies/A (2020)/A (2020).strm"},
		{`C:\Library`, `\`, `C:\Library\Movies\A (2020)\A (2020).strm`},
		{`C:\Library`, "/", `C:\Library\Movies\A (2020)\A (2020).strm`},
		{`Z:\`, `\`, `Z:\Movies\A (2020)\A (2020).strm`},
		{`\\nas\library`, `\`, `\\nas\library\Movies\A (2020)\A (2020).strm`},
		{"smb://nas/library", "/", "smb://nas/library/Movies/A (2020)/A (2020).strm"},
		{"smb://nas/library/", `\`, "smb://nas/library/Movies/A (2020)/A (2020).strm"}, // Kodi on Windows
		{"nfs://192.168.0.40/library", "/", "nfs://192.168.0.40/library/Movies/A (2020)/A (2020).strm"},
	} {
		for _, to := range []string{"/data/library", "/data/library/"} {
			substitutions := map[string]string{c.kodi: to}
			got := SubstitutePathToFrom(local, &substitutions, c.separator)
			if got != c.want {
				t.Errorf("%s|%s, separator %s: got %s, want %s", c.kodi, to, c.separator, got, c.want)
			}
			if back := SubstitutePathFromTo(c.want, &substitutions); back != local {
				t.Errorf("%s|%s: %s is %s, want %s", c.kodi, to, c.want, back, local)
			}
		}
	}
}
