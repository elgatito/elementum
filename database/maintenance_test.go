package database

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asdine/storm/v3"
	"github.com/asdine/storm/v3/q"
	bolt "go.etcd.io/bbolt"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util"
)

func newCache(t *testing.T) *BoltDatabase {
	d := &BoltDatabase{Database: newDatabase(t.TempDir(), cacheFileName, true)}
	d.reopen(t)
	t.Cleanup(func() { d.db.Close() })
	return d
}

func (d *BoltDatabase) reopen(t *testing.T) {
	t.Helper()
	db, err := d.open()
	if err != nil {
		t.Fatal(err)
	}
	d.db = db
}

func newStorm(t *testing.T) *StormDatabase {
	d := &StormDatabase{Database: newDatabase(t.TempDir(), stormFileName, false)}
	d.reopen(t)
	t.Cleanup(func() { d.db.Close() })
	return d
}

func (d *StormDatabase) reopen(t *testing.T) {
	t.Helper()
	db, err := d.open()
	if err != nil {
		t.Fatal(err)
	}
	if d.db, err = storm.Open(d.filePath, storm.UseDB(db)); err != nil {
		t.Fatal(err)
	}
}

func (d *StormDatabase) backupNow() {
	d.backup(d.db.Bolt, func(tx *bolt.Tx, path string) error { return tx.CopyFile(path, 0600) })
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

		s := newStorm(t)
		s.compressFilePath = d.compressFilePath
		s.db.Save(&BTItem{InfoHash: "a"})
		if err := s.Compress(); (err != nil) != fail {
			t.Errorf("fail %t: %v", fail, err)
		}
		if s.GetBTItem("a") == nil {
			t.Errorf("fail %t: the torrent is lost after the compaction", fail)
		}
	}
}

func TestCacheCleanup(t *testing.T) {
	d := newCache(t)
	d.SetCachedBytes(CommonBucket, -10, "expired", []byte("value"))
	d.SetCachedBytes(CommonBucket, 60, "fresh", []byte("value"))
	// These have no date, and nothing they could be loaded from again
	d.SetObject(CommonBucket, "MovieMenu", map[string]string{"name": "MovieMenu"})
	d.SetBytes(CommonBucket, "jellyfin.play_key", bytes.Repeat([]byte{200}, 32))
	check := func(when string, want map[string]bool) {
		t.Helper()
		for key, want := range want {
			if v, _ := d.GetBytes(CommonBucket, key); (v != nil) != want {
				t.Errorf("%s: %s is there: %t, want %t", when, key, v != nil, want)
			}
		}
	}
	d.cleanup()
	check("cleanup", map[string]bool{"expired": false, "fresh": true, "MovieMenu": true, "jellyfin.play_key": true})
	if err := d.Clear(CommonBucket); err != nil {
		t.Fatal(err)
	}
	check("clear", map[string]bool{"fresh": false, "MovieMenu": true, "jellyfin.play_key": true})

	// Values that get replaced while the cleanup runs stay
	for i := range 2000 {
		d.SetCachedBytes(CommonBucket, -10, strconv.Itoa(i), []byte("old"))
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.cleanup()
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

// All has expired, for example during a vacation: the file gets small again.
func TestCleanupShrinks(t *testing.T) {
	d := newCache(t)
	d.SetCachedBytes(CommonBucket, 60, "fresh", []byte("value"))
	d.update(CommonBucket, func(b *bolt.Bucket) error {
		for i := range 70 {
			b.Put([]byte(strconv.Itoa(i)), append([]byte("1000000000|"), make([]byte, 1<<20)...))
		}
		return nil
	})
	d.cleanup()
	if fi, err := os.Stat(d.filePath); err != nil || fi.Size() > 1<<20 {
		t.Errorf("the file has %d bytes, %v", fi.Size(), err)
	}
	if v, err := d.GetCachedBytes(CommonBucket, "fresh"); string(v) != "value" {
		t.Errorf("read %q, %v", v, err)
	}
}

func TestBackup(t *testing.T) {
	// Of the cache only what is needed
	c := newCache(t)
	c.SetCachedBytes(CommonBucket, 60, "resume", []byte("value"))
	c.SetCachedBytes(CommonBucket, -10, "expired", []byte("value"))
	c.SetCachedBytes(CommonBucket, 60, "com.tmdb.reqapi.https://api", []byte("value"))
	c.SetBytes(CommonBucket, "MovieMenu", []byte(`{"name":"MovieMenu"}`))
	c.backup(c.db, copyWorthKeeping)
	b, err := openBolt(c.backupFilePath)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	(&BoltDatabase{db: b}).view(CommonBucket, func(b *bolt.Bucket) error {
		return b.ForEach(func(k, _ []byte) error { keys = append(keys, string(k)); return nil })
	})
	b.Close()
	if !slices.Equal(keys, []string{"MovieMenu", "resume"}) {
		t.Errorf("the backup has %v", keys)
	}

	// Only if something has changed
	d := newStorm(t)
	read := func() []byte { b, _ := os.ReadFile(d.backupFilePath); return b }
	d.db.Save(&BTItem{InfoHash: "a"})
	d.backupNow()
	good := read()
	os.WriteFile(d.backupFilePath, []byte("untouched"), 0600)
	if d.backupNow(); string(read()) != "untouched" {
		t.Error("backup without a change")
	}
	os.WriteFile(d.backupFilePath, good, 0600)

	// A damaged database does not replace a good backup, and one that can't be read neither
	d.db.Save(&BTItem{InfoHash: "b"})
	f, _ := os.OpenFile(d.filePath, os.O_RDWR, 0)
	fi, _ := f.Stat()
	f.WriteAt(make([]byte, fi.Size()-8192), 8192)
	f.Close()
	if d.backupNow(); !bytes.Equal(read(), good) {
		t.Error("the damaged database replaced the good backup")
	}
	d.db.Close()
	if d.backupNow(); !bytes.Equal(read(), good) {
		t.Error("the closed database replaced the good backup")
	}
	if util.FileExists(d.backupFilePath + ".tmp") {
		t.Error("the unfinished backup is left")
	}
}

// What a power cut can do to a file. Elementum starts, with the backup if there is one.
func TestDamaged(t *testing.T) {
	const page = 4096
	every := func(n int, f func(p int, b []byte)) func(b []byte) []byte {
		return func(b []byte) []byte {
			for p := 2; (p+1)*page <= len(b); p += n {
				f(p, b[p*page:(p+1)*page])
			}
			return b
		}
	}
	zero := func(_ int, b []byte) { clear(b) }
	garbage := func(p int, b []byte) {
		for i := range b {
			b[i] = byte(i*7 + p)
		}
	}
	value := strings.Repeat("v", 300)
	s, c := newStorm(t), newCache(t)
	tx, err := s.db.Begin(true)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		tx.Save(&BTItem{InfoHash: strconv.Itoa(i), Query: value})
		c.SetCachedBytes(CommonBucket, 600, strconv.Itoa(i), []byte(value))
	}
	tx.Commit()
	s.backupNow()
	c.backup(c.db, copyWorthKeeping)
	s.db.Close()
	c.db.Close()

	for name, damage := range map[string]func(b []byte) []byte{
		"empty":          func([]byte) []byte { return nil },
		"no first pages": func(b []byte) []byte { clear(b[:2*page]); return b },
		"cut to a half":  func(b []byte) []byte { return b[:len(b)/2] },
		"cut to 8 KB":    func(b []byte) []byte { return b[:2*page] },
		"cut to 100":     func(b []byte) []byte { return b[:100] },
		"zeroed pages":   every(3, zero),
		"zeroed":         every(1, zero),
		"garbage pages":  every(3, garbage),
		"garbage":        func(b []byte) []byte { garbage(0, b); return b },
		"wrong positions": every(1, func(_ int, b []byte) {
			if b[8] == 1 || b[8] == 2 { // branch and leaf pages: their keys are outside of the file now
				copy(b[16:], bytes.Repeat([]byte{0x31}, page-16))
			}
		}),
		"halves of pages": every(1, func(_ int, b []byte) { clear(b[page/2:]) }),
	} {
		for _, backup := range []string{"good", "none", "damaged"} {
			t.Run(name+", backup "+backup, func(t *testing.T) {
				// A copy of the files, damaged
				place := func(from, to *Database) {
					for src, dst := range map[string]string{from.filePath: to.filePath, from.backupFilePath: to.backupFilePath} {
						b, err := os.ReadFile(src)
						if err != nil {
							t.Fatal(err)
						}
						if dst == to.filePath || backup == "damaged" {
							b = damage(b)
						} else if backup == "none" {
							continue
						}
						os.WriteFile(dst, b, 0600)
					}
				}

				s2 := &StormDatabase{Database: newDatabase(t.TempDir(), stormFileName, false)}
				place(&s.Database, &s2.Database)
				s2.reopen(t)
				defer func() { s2.db.Close() }()
				if got := s2.GetBTItem("7") != nil; got != (backup == "good") {
					t.Errorf("the torrent is there: %t", got)
				}
				if err := s2.db.Save(&BTItem{InfoHash: "new"}); err != nil || s2.GetBTItem("new") == nil {
					t.Errorf("not usable: %v", err)
				}

				c2 := &BoltDatabase{Database: newDatabase(t.TempDir(), cacheFileName, true)}
				place(&c.Database, &c2.Database)
				c2.reopen(t)
				defer func() { c2.db.Close() }()
				c2.cleanup() // runs at the start, and finds what the opening did not
				// A value can be damaged where nothing notices it. That is fine for the cache: it can't be decoded then.
				for i := range 300 {
					c2.GetCachedBytes(CommonBucket, strconv.Itoa(i))
				}
				if v, _ := c2.GetCachedBytes(CommonBucket, "7"); backup == "good" && string(v) != value {
					t.Errorf("the cached value is lost: %q", v)
				}
				if err := c2.SetBytes(CommonBucket, "new", []byte("value")); err != nil {
					t.Errorf("the cache is not usable: %v", err)
				}
			})
		}
	}
}

// After a proper end the start does not read the whole file. That counts once, and only for the file that was closed.
func TestClosedProperly(t *testing.T) {
	d := newStorm(t)
	d.db.Save(&BTItem{InfoHash: "a"})
	d.backupNow()
	checked := func() bool { // a broken item shows whether it was checked: then the backup is used up
		b, err := os.ReadFile(d.filePath)
		if err != nil {
			t.Fatal(err)
		}
		backup, _ := os.ReadFile(d.backupFilePath)
		defer func() {
			d.db.Close()
			os.WriteFile(d.filePath, b, 0600)
			os.WriteFile(d.backupFilePath, backup, 0600)
			d.reopen(t)
		}()
		os.WriteFile(d.filePath, bytes.ReplaceAll(b, []byte(`"infoHash"`), []byte(`xinfoHash"`)), 0600)
		d.reopen(t)
		return !util.FileExists(d.backupFilePath)
	}

	d.db.Close()
	if !checked() {
		t.Error("not checked after a crash")
	}
	d.Close()
	if checked() {
		t.Error("checked after a proper end")
	}
	d.db.Close()
	if !checked() {
		t.Error("not checked after a proper end, a start and a crash")
	}

	// Another file in its place, or an older Elementum that has used it meanwhile
	d.Close()
	note, _ := os.ReadFile(d.filePath + ".closed")
	d.reopen(t)
	d.db.Save(&BTItem{InfoHash: "b"})
	d.db.Close()
	os.WriteFile(d.filePath+".closed", note, 0600)
	if len(note) == 0 || !checked() {
		t.Errorf("not checked after a change, the note was %q", note)
	}
}

// Only free pages are missing. bolt opens that, but on Linux it could not make a backup of it anymore.
func TestCutFreeSpace(t *testing.T) {
	d := newStorm(t)
	d.db.Save(&BTItem{InfoHash: "a"})
	d.backupNow()
	d.db.Save(&BTItem{InfoHash: "big", Query: strings.Repeat("x", 200000)})
	d.db.DeleteStruct(&BTItem{InfoHash: "big"})
	d.db.Close()
	fi, _ := os.Stat(d.filePath)
	os.Truncate(d.filePath, fi.Size()-20*4096)
	d.reopen(t)
	if d.GetBTItem("a") == nil {
		t.Error("the torrent is lost")
	}
	d.db.Save(&BTItem{InfoHash: "b"})
	saved := d.savedID
	if d.backupNow(); d.savedID == saved {
		t.Error("no backup")
	}
}

// The cache is not checked when it opens: damage shows up when a value is read.
func TestCacheRepairs(t *testing.T) {
	d := newCache(t)
	for i := range 300 {
		d.SetCachedBytes(CommonBucket, 60, strconv.Itoa(i), []byte(strings.Repeat("v", 300)))
	}
	d.backup(d.db, copyWorthKeeping)
	var leaves []int64
	d.db.View(func(tx *bolt.Tx) error {
		for i := 0; ; i++ {
			p, err := tx.Page(i)
			if err != nil || p == nil {
				return err
			}
			if p.Type == "leaf" && p.Count > 1 { // not the root, which has only the bucket
				leaves = append(leaves, int64(i))
			}
		}
	})
	d.db.Close()
	f, _ := os.OpenFile(d.filePath, os.O_RDWR, 0)
	for _, p := range leaves {
		f.WriteAt(make([]byte, 4096), p*4096)
	}
	f.Close()
	d.reopen(t)

	if !util.FileExists(d.backupFilePath) {
		t.Fatal("the test did not damage what it should")
	}
	if v, err := d.GetBytes(CommonBucket, "7"); err == nil {
		t.Errorf("read %q from a damaged page", v)
	}
	if v, err := d.GetCachedBytes(CommonBucket, "7"); len(v) != 300 {
		t.Errorf("the backup is not used: %q, %v", v, err)
	}
	if err := d.SetBytes(CommonBucket, "new", []byte("value")); err != nil {
		t.Error(err)
	}
}

// Another Elementum is still running: its database is not damaged.
func TestLocked(t *testing.T) {
	defer func(d time.Duration) { lockTimeout = d }(lockTimeout)
	lockTimeout = 100 * time.Millisecond
	d := newStorm(t)
	d.db.Save(&BTItem{InfoHash: "a"})
	d.backupNow()
	if db, err := d.open(); err == nil || errors.Is(err, errDamaged) {
		t.Errorf("opened %v, %v", db, err)
	}
	if !util.FileExists(d.backupFilePath) || d.GetBTItem("a") == nil {
		t.Error("the backup replaced a database in use")
	}
}

// The newest searches stay, not the first ones in the alphabet.
func TestSearchHistory(t *testing.T) {
	d := newStorm(t)
	d.AddSearchHistory("shows", "other")
	for i := range historyMaxSize {
		query := fmt.Sprintf("m%02d", i)
		d.db.Save(&QueryHistory{ID: "movies|" + query, Type: "movies", Query: query, Dt: time.Now().Add(time.Duration(i-100) * time.Minute)})
	}
	d.AddSearchHistory("movies", "m00")   // again
	d.AddSearchHistory("movies", "zorro") // replaces m01
	d.RemoveSearchHistory("movies", "m30")
	var got []QueryHistory
	d.db.Select(q.Eq("Type", "movies")).OrderBy("Dt").Find(&got)
	var queries []string
	for _, h := range got {
		queries = append(queries, h.Query)
	}
	if len(got) != historyMaxSize-1 || queries[0] != "m02" || !slices.Contains(queries, "m00") || !slices.Contains(queries, "zorro") {
		t.Errorf("%d searches: %v", len(got), queries)
	}
	d.CleanSearchHistory("movies")
	d.db.All(&got)
	if len(got) != 1 || got[0].Query != "other" {
		t.Errorf("after clearing the movies: %d searches", len(got))
	}
}

// The history keeps the newest torrents, each once, in the order they were used.
func TestTorrentHistory(t *testing.T) {
	c := config.Get()
	enabled, size := c.UseTorrentHistory, c.TorrentHistorySize
	defer func() { c.UseTorrentHistory, c.TorrentHistorySize = enabled, size }()
	c.UseTorrentHistory, c.TorrentHistorySize = true, 5
	d := newStorm(t)
	db := d.db

	for _, i := range []int{1, 2, 3, 4, 5, 6, 7, 3, 8, 6, 9} {
		d.AddTorrentHistory(fmt.Sprint(i), "name", []byte("torrent"))
		time.Sleep(time.Millisecond) // the clock of Windows is not finer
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
