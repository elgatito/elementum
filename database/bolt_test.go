package database

import (
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Reading an expired key returns an error and leaves the cache usable for the next write.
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
		if _, err := d.GetCachedBytes(bucket, "expired"); err == nil {
			t.Error("GetCachedBytes returned an expired key without error")
		}
		done <- d.SetCachedBytes(bucket, 60, "expired", []byte("fresh"))
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cache access after reading an expired key did not return")
	}

	if v, err := d.GetCachedBytes(bucket, "expired"); err != nil || string(v) != "fresh" {
		t.Errorf("GetCachedBytes=%q, %v, want fresh", v, err)
	}
}
