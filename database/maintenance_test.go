package database

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/asdine/storm/v3"
	bolt "go.etcd.io/bbolt"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util"
)

func newCache(t *testing.T) *BoltDatabase {
	dir := t.TempDir()
	path := filepath.Join(dir, "cache.db")
	db, err := CreateBoltDB(nil, path, path+".backup")
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckBucket(db, CommonBucket); err != nil {
		t.Fatal(err)
	}
	d := &BoltDatabase{db: db, filePath: path, backupFilePath: path + ".backup", compressFilePath: path + ".compress"}
	t.Cleanup(func() { d.db.Close() })
	return d
}

// A list opens while the answers for another one are being saved.
func TestReadDuringWrite(t *testing.T) {
	d := newCache(t)
	d.SetBytes(CommonBucket, "key", []byte("value"))

	tx, err := d.db.Begin(true) // the next write waits for this one
	if err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() { written <- d.SetBytes(CommonBucket, "other", []byte("value")) }()
	time.Sleep(50 * time.Millisecond)

	read := make(chan string, 1)
	go func() {
		v, _ := d.GetBytes(CommonBucket, "key")
		read <- string(v)
	}()
	select {
	case v := <-read:
		if v != "value" {
			t.Errorf("read %q", v)
		}
	case <-time.After(5 * time.Second):
		t.Error("the read waits for the write")
	}
	tx.Rollback()
	if err := <-written; err != nil {
		t.Error(err)
	}
}

// The database works after the compaction, also when that one failed.
func TestCompress(t *testing.T) {
	for _, fail := range []bool{false, true} {
		d := newCache(t)
		d.SetBytes(CommonBucket, "key", []byte("value"))
		if fail {
			d.compressFilePath = filepath.Join(t.TempDir(), "missing folder", "compress.db")
		}
		if err := d.Compress(); (err != nil) != fail {
			t.Errorf("fail %t: %v", fail, err)
		}
		if v, err := d.GetBytes(CommonBucket, "key"); string(v) != "value" {
			t.Errorf("fail %t: read %q, %v after the compaction", fail, v, err)
		}
		if err := d.SetBytes(CommonBucket, "key", []byte("new")); err != nil {
			t.Errorf("fail %t: write after the compaction: %v", fail, err)
		}

		path := filepath.Join(t.TempDir(), "storm.db")
		db, err := CreateStormDB(nil, path, path+".backup")
		if err != nil {
			t.Fatal(err)
		}
		s := &StormDatabase{db: db, filePath: path, backupFilePath: path + ".backup", compressFilePath: d.compressFilePath}
		s.db.Save(&BTItem{InfoHash: "a"})
		if err := s.Compress(); (err != nil) != fail {
			t.Errorf("fail %t: %v", fail, err)
		}
		if s.GetBTItem("a") == nil {
			t.Errorf("fail %t: the torrent is lost after the compaction", fail)
		}
		s.db.Close()
	}
}

func TestCacheCleanup(t *testing.T) {
	d := newCache(t)
	d.SetCachedBytes(CommonBucket, -10, "expired", []byte("value"))
	d.SetCachedBytes(CommonBucket, 60, "fresh", []byte("value"))
	d.SetBytes(CommonBucket, "invalid", []byte("x"))
	CacheCleanup(d.db)
	for key, want := range map[string]bool{"expired": false, "invalid": false, "fresh": true} {
		if v, _ := d.GetBytes(CommonBucket, key); (v != nil) != want {
			t.Errorf("%s is there: %t, want %t", key, v != nil, want)
		}
	}

	// Values that get replaced while the cleanup runs stay
	for i := range 2000 {
		d.SetCachedBytes(CommonBucket, -10, strconv.Itoa(i), []byte("old"))
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		CacheCleanup(d.db)
	}()
	for i := range 2000 {
		d.SetCachedBytes(CommonBucket, 60, strconv.Itoa(i), []byte("new"))
	}
	<-done
	for i := range 2000 {
		if v, err := d.GetCachedBytes(CommonBucket, strconv.Itoa(i)); string(v) != "new" {
			t.Fatalf("the new value %d is lost: %q, %v", i, v, err)
		}
	}
}

// A backup that can't be written leaves the last good one.
func TestBackupKeepsLastGood(t *testing.T) {
	d := newCache(t)
	d.SetBytes(CommonBucket, "key", []byte("value"))
	old := time.Now().Add(-2 * backupPeriod)
	backup := func() { os.Chtimes(d.backupFilePath, old, old); CreateBackup(d.db, d.backupFilePath) }
	backup()
	good, err := os.ReadFile(d.backupFilePath)
	if err != nil || len(good) == 0 {
		t.Fatalf("no backup: %v", err)
	}

	d.db.Close()
	backup()
	if now, _ := os.ReadFile(d.backupFilePath); !slices.Equal(now, good) {
		t.Error("the good backup is gone")
	}
	if util.FileExists(d.backupFilePath + ".tmp") {
		t.Error("the unfinished backup is left")
	}

	b, err := bolt.Open(d.backupFilePath, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if v, _ := (&BoltDatabase{db: b}).GetBytes(CommonBucket, "key"); string(v) != "value" {
		t.Errorf("the backup has %q", v)
	}
}

// The history keeps the newest torrents, each once, in the order they were used.
func TestTorrentHistory(t *testing.T) {
	c := config.Get()
	enabled, size := c.UseTorrentHistory, c.TorrentHistorySize
	defer func() { c.UseTorrentHistory, c.TorrentHistorySize = enabled, size }()
	c.UseTorrentHistory, c.TorrentHistorySize = true, 5
	db, err := storm.Open(filepath.Join(t.TempDir(), "storm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := &StormDatabase{db: db}

	for _, i := range []int{1, 2, 3, 4, 5, 6, 7, 3, 8, 6, 9} {
		d.AddTorrentHistory(fmt.Sprint(i), "name", []byte("torrent"))
	}
	want := []string{"9", "6", "8", "3", "7"}
	check := func(when string) {
		var byDate, all []TorrentHistory
		if err := errors.Join(db.AllByIndex("Dt", &byDate, storm.Reverse()), db.All(&all)); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range byDate {
			got = append(got, h.InfoHash)
		}
		if !slices.Equal(got, want) || len(all) != len(want) {
			t.Errorf("%s: history %v and %d records, want %v", when, got, len(all), want)
		}
	}
	check("as saved")
	if err := db.ReIndex(&TorrentHistory{}); err != nil {
		t.Fatal(err)
	}
	check("with a new index") // the index was right without it
}
