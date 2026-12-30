package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A temp folder that the user chose keeps the user's files, and the torrents of a running Elementum stay.
func TestCleanTemp(t *testing.T) {
	was := Args.TempPath
	defer func() { Args.TempPath, tempCleaned = was, false }()
	hash := strings.Repeat("a1", 20)
	ours := []string{hash + ".torrent", hash + "-0123abcd.torrent", hash + ".torrent.123.tmp"}
	others := []string{"photo.jpg", "my.torrent", hash + ".mkv", "Subtitles"}
	fill := func(dir string) {
		os.MkdirAll(dir, 0755)
		for _, name := range append(ours, others...) {
			os.WriteFile(filepath.Join(dir, name), nil, 0600)
		}
	}
	left := func(dir string) int { files, _ := os.ReadDir(dir); return len(files) }

	dir := t.TempDir()
	fill(dir)
	Args.TempPath, tempCleaned = dir, false
	if cleanTemp(dir); left(dir) != len(others) {
		t.Errorf("the user's folder has %d files, want %d", left(dir), len(others))
	}
	fill(dir)
	if cleanTemp(dir); left(dir) != len(ours)+len(others) {
		t.Errorf("a change of settings removed files, %d are left", left(dir))
	}

	own := filepath.Join(t.TempDir(), "elementum")
	fill(own)
	Args.TempPath, tempCleaned = "", false
	if cleanTemp(own); left(own) != 0 {
		t.Errorf("our own folder has %d files left", left(own))
	}
}
