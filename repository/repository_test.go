package repository

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestUnzip(t *testing.T) {
	archive := func(names ...string) []byte {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		for _, name := range names {
			f, err := w.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if name[len(name)-1] != '/' {
				f.Write([]byte("new"))
			}
		}
		w.Close()
		return b.Bytes()
	}

	dest := filepath.Join(t.TempDir(), "addons")
	old := filepath.Join(dest, "repository.x", "addon.xml")
	if err := os.MkdirAll(filepath.Dir(old), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("a longer old file"), 0666); err != nil {
		t.Fatal(err)
	}
	if err := unzip(archive("repository.x/", "repository.x/addon.xml", "repository.x/resources/icon.png"), dest); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"addon.xml", "resources/icon.png"} {
		if b, err := os.ReadFile(filepath.Join(dest, "repository.x", name)); string(b) != "new" {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}

	if err := unzip(archive("../outside.txt"), dest); err == nil {
		t.Error("a file outside of the folder was accepted")
	}
	if _, err := os.Stat(filepath.Join(dest, "..", "outside.txt")); err == nil {
		t.Error("a file outside of the folder was written")
	}
	// A file that can't be written is an error, not a crash
	if err := unzip(archive("repository.x/addon.xml/child"), dest); err == nil {
		t.Error("no error for a file below a file")
	}
}
