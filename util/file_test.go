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
