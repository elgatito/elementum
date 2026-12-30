package util

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	data := bytes.Repeat([]byte("0123456789"), 1<<20) // more than one step
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CopyFile(src, dst, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dst); err != nil || !bytes.Equal(b, data) {
		t.Errorf("copy has %d bytes, %v", len(b), err)
	}

	// A stopped copy leaves nothing that could be taken for the file
	steps, errStop := 0, errors.New("stop")
	err := CopyFile(src, dst, func() error {
		if steps++; steps == 3 {
			return errStop
		}
		return nil
	})
	if err != errStop || FileExists(dst) || !FileExists(src) {
		t.Errorf("stopped: %v, copy there: %v, source there: %v", err, FileExists(dst), FileExists(src))
	}
}
