package database

import (
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Reading an expired key deletes it, which must not wait for the read lock the reader itself holds.
func TestGetCachedBytesExpiredKey(t *testing.T) {
	db, err := bolt.Open(filepath.Join(t.TempDir(), "cache.db"), 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	bucket := []byte("test")
	if err := db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucket(bucket)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	d := &BoltDatabase{db: db}
	if err := d.SetCachedBytes(bucket, -10, "expired", []byte("value")); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := d.GetCachedBytes(bucket, "expired")
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Error("GetCachedBytes returned an expired key without error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GetCachedBytes of an expired key did not return")
	}

	if v, _ := d.GetBytes(bucket, "expired"); v != nil {
		t.Errorf("expired key was not deleted: %q", v)
	}
}
