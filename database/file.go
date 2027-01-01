package database

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/anacrolix/missinggo/perf"
	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/elgatito/elementum/config"
)

// The files are not synced with each write, that takes 10 to 100 times longer. The price: a power cut can damage them.
// So the main database is checked at the start if it was not closed properly, and there is a backup, which is synced and
// checked before it replaces the last one. All that has to be cheap on a Raspberry Pi with its microSD card too.

// errDamaged is a file that the backup has to replace, unlike one that is locked or can't be read.
var errDamaged = errors.New("the database is damaged")

// lockTimeout is how long another Elementum, that is still closing, can hold the file.
var lockTimeout = 15 * time.Second

func newDatabase(dir, name string, isCaching bool) Database {
	base := filepath.Join(dir, strings.TrimSuffix(name, ".db"))
	return Database{
		isCaching: isCaching,

		quit: make(chan struct{}, 5),

		fileName:         name,
		filePath:         base + ".db",
		backupFilePath:   base + "-backup.db",
		compressFilePath: base + "-compress.db",
	}
}

// guard runs f and turns a crash into an error: bolt does that on damaged pages, and on missing ones.
func guard(f func() error) (err error) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", errDamaged, r)
		}
	}()
	return f()
}

func openBolt(path string) (db *bolt.DB, err error) {
	if fi, err := os.Stat(path); err == nil && fi.Size() == 0 {
		return nil, fmt.Errorf("%w: %s is empty", errDamaged, path) // bolt would start a new one in it
	}

	var file *os.File
	err = guard(func() (err error) {
		db, err = bolt.Open(path, 0600, &bolt.Options{
			Timeout: lockTimeout,
			NoSync:  true,
			OpenFile: func(name string, flag int, mode os.FileMode) (_ *os.File, err error) {
				file, err = os.OpenFile(name, flag, mode)
				return file, err
			},
		})
		return err
	})
	if err == nil {
		return db, nil
	}
	var errno syscall.Errno
	if errors.Is(err, errDamaged) {
		file.Close() // after a crash it is still open and locked
	} else if !errors.Is(err, bolterrors.ErrTimeout) && !errors.As(err, &errno) {
		err = fmt.Errorf("%w: %w", errDamaged, err)
	}
	return nil, err
}

// check reads the whole database. Nobody may write to it meanwhile.
func check(db *bolt.DB) error {
	return db.View(func(tx *bolt.Tx) error {
		if fi, err := os.Stat(db.Path()); err != nil {
			return err
		} else if fi.Size() < tx.Size() {
			return fmt.Errorf("%w: a part of the file is missing", errDamaged)
		}
		return guard(func() error {
			if err := checkTree(tx); err != nil {
				return err
			}
			return tx.ForEach(walk)
		})
	})
}

// checkTree follows the links from the first page to all others, without reading the items. A page that did not get to
// the disk still has its old content there. bolt believes it: links in a circle, or an item with a length of gigabytes,
// fill the memory, and nothing can stop that.
func checkTree(tx *bolt.Tx) error {
	f, err := os.Open(tx.DB().Path())
	if err != nil {
		return err
	}
	defer f.Close()

	const branch, leaf, bucket = 1, 2, 1
	number := binary.NativeEndian
	size := uint64(tx.DB().Info().PageSize)
	pages := uint64(tx.Size()) / size
	seen := map[uint64]bool{}
	var visit func(page uint64) bool
	visit = func(page uint64) bool {
		if page >= pages || seen[page] {
			return false
		}
		seen[page] = true

		// The page: number (8 bytes), type (2), count of items (2), count of pages that belong to it (4)
		head := make([]byte, 16)
		if _, err := f.ReadAt(head, int64(page*size)); err != nil {
			return false
		}
		kind, count, more := number.Uint16(head[8:]), number.Uint16(head[10:]), uint64(number.Uint32(head[12:]))
		if number.Uint64(head) != page || page+more >= pages || kind != leaf && (kind != branch || count == 0) {
			return false
		}
		items := make([]byte, 16*int(count))
		if _, err := f.ReadAt(items, int64(page*size)+16); err != nil {
			return false
		}
		for i := range uint64(count) {
			// A link: position of the key (4), its length (4), page (8). Or an item: type (4), position of the key and
			// the value (4), their lengths (4 + 4). The position counts from here.
			item := items[16*i:]
			a, b, c, d := uint64(number.Uint32(item)), uint64(number.Uint32(item[4:])), uint64(number.Uint32(item[8:])), uint64(number.Uint32(item[12:]))
			start, room := 16+16*i, (1+more)*size
			if kind == branch {
				if start+a+b > room || !visit(number.Uint64(item[8:])) {
					return false
				}
				continue
			}
			if start+b+c+d > room {
				return false
			}
			if a == bucket {
				root := make([]byte, 8) // 0 for a small one, its items are in the value
				if _, err := f.ReadAt(root, int64(page*size+start+b+c)); err != nil || number.Uint64(root) != 0 && !visit(number.Uint64(root)) {
					return false
				}
			}
		}
		return true
	}
	if !visit(uint64(tx.Cursor().Bucket().Root())) {
		return fmt.Errorf("%w: wrong pages", errDamaged)
	}
	return nil
}

// checkPages is bolt's own check. What it finds in a file that passed check, like lost free pages, is no reason to go
// back to a backup: compact copies all the data into a sound file. It must not run before checkTree: it reads in
// another goroutine, where guard can't stop a crash.
func checkPages(db *bolt.DB) error {
	return db.View(func(tx *bolt.Tx) (err error) {
		for e := range tx.Check() {
			err = cmp.Or(err, e)
		}
		return err
	})
}

// walk finds each key of a bucket again, and reads the values.
func walk(name []byte, b *bolt.Bucket) error {
	return b.ForEach(func(key, value []byte) error {
		if value == nil {
			return walk(key, b.Bucket(key))
		}
		found := b.Get(key)
		// The items of storm are JSON. A single broken one makes the queries of all fail.
		if !bytes.Equal(found, value) || len(value) > 0 && value[0] == '{' && !json.Valid(value) {
			return fmt.Errorf("%w: item %q in %q", errDamaged, key[:min(len(key), 50)], name)
		}
		return nil
	})
}

// checkFile checks a file that is not in use, and makes sure it is on the disk.
func checkFile(path string) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	db, err := openBolt(path)
	if err != nil {
		return err
	}
	return cmp.Or(check(db), db.Sync(), db.Close())
}

// open opens the file. If it is damaged, the backup takes its place, or an empty database if there is no good one.
func (d *Database) open() (*bolt.DB, error) {
	db, err := d.tryOpen()
	if errors.Is(err, errDamaged) {
		if err = d.restore(err); err == nil {
			db, err = d.tryOpen()
		}
	}
	return db, err
}

func (d *Database) tryOpen() (*bolt.DB, error) {
	db, err := openBolt(d.filePath)
	if err != nil {
		return nil, err
	}
	// The cache grows by 16 MB at a time, a microSD card needs seconds to sync that and all wait. Only for the cache: on
	// old Android kernels a file can lose its end after a power cut without it.
	db.NoGrowSync = d.isCaching
	var pages error
	if err := guard(func() error {
		closed := d.wasClosed(db)
		if d.isCaching { // it can be too big to read all the values, see BoltDatabase.use for the other damage
			if !closed {
				if err := db.View(checkTree); err != nil {
					return err
				}
				if err := checkPages(db); err != nil { // with a wrong list of free pages, a write destroys others
					return fmt.Errorf("%w: %w", errDamaged, err)
				}
			}
			return createBuckets(db)
		}
		if closed {
			return nil
		}
		// Read from the start to the end first: bolt gets it page by page, on a cold start that takes many times longer
		if f, err := os.Open(d.filePath); err == nil {
			io.Copy(io.Discard, f)
			f.Close()
		}
		if err := check(db); err != nil {
			return err
		}
		if pages = checkPages(db); pages != nil {
			log.Warningf("Rebuilding %s, its data is fine: %s", d.filePath, pages)
		}
		return nil
	}); err != nil {
		db.Close()
		return nil, err
	}
	if pages != nil {
		db.Close()
		if err := d.compact(); err != nil {
			log.Errorf("Could not rebuild %s: %s", d.filePath, err)
		}
		return openBolt(d.filePath)
	}
	return db, nil
}

func lastChange(db *bolt.DB) (id string) {
	db.View(func(tx *bolt.Tx) error {
		id = strconv.Itoa(tx.ID())
		return nil
	})
	return id
}

// markClosed syncs the file and notes that, the next start needs no check then.
func (d *Database) markClosed(db *bolt.DB) {
	if err := db.Sync(); err != nil {
		log.Errorf("Could not sync %s: %s", d.filePath, err)
		return
	}
	os.WriteFile(d.filePath+".closed", []byte(lastChange(db)), 0600)
}

// wasClosed tells whether nothing has changed since markClosed. The note is used up: from now on writes are not synced.
func (d *Database) wasClosed(db *bolt.DB) bool {
	f, err := os.OpenFile(d.filePath+".closed", os.O_RDWR, 0600)
	if err != nil {
		return false
	}
	defer f.Close()
	id, _ := io.ReadAll(f)
	return cmp.Or(f.Truncate(0), f.Sync()) == nil && string(id) == lastChange(db)
}

// restore replaces the damaged file, which must be closed. The backup is moved: that needs no space and is done at once
// or not at all. The next backup is made right after the start.
func (d *Database) restore(reason error) error {
	log.Errorf("Could not use %s: %s", d.filePath, reason)
	err := checkFile(d.backupFilePath)
	if err == nil {
		if err = os.Rename(d.backupFilePath, d.filePath); err == nil {
			log.Warningf("Restored the backup of %s", d.filePath)
		}
		return err
	}
	log.Errorf("There is no good backup of %s, starting with an empty one: %s", d.filePath, err)
	if d.isCaching {
		return os.Remove(d.filePath)
	}
	return os.Rename(d.filePath, d.filePath+".damaged")
}

// backup replaces the backup, if something has changed since the last one. copyTo writes the new one.
func (d *Database) backup(db *bolt.DB, copyTo func(tx *bolt.Tx, path string) error) {
	if config.Args.DisableBackup {
		return
	}

	defer perf.ScopeTimer()()

	id, tmp := 0, d.backupFilePath+".tmp"
	err := db.View(func(tx *bolt.Tx) error {
		if id = tx.ID(); id == d.savedID {
			return nil
		}
		os.Remove(tmp)
		return copyTo(tx, tmp)
	})
	if err == nil && id == d.savedID {
		return
	}
	if err == nil {
		err = checkFile(tmp)
	}
	if err == nil {
		err = os.Rename(tmp, d.backupFilePath)
	}
	if err != nil {
		os.Remove(tmp)
		log.Errorf("Could not save database backup at %s: %s", d.backupFilePath, err)
		return
	}
	d.savedID = id
	log.Infof("Database backup saved at: %s", d.backupFilePath)
}

// maintain runs until the database is closed.
func (d *Database) maintain(cleanup, backup func()) {
	// Not at each start: both read all of a cache, which can have a gigabyte, while the first lists are opened
	if fi, err := os.Stat(d.backupFilePath); err != nil || time.Since(fi.ModTime()) >= backupPeriod {
		cleanup() // first, so that the backup has only what is needed
		backup()
	}

	tickerBackup := time.NewTicker(backupPeriod)
	tickerCleanup := time.NewTicker(cleanupPeriod)
	defer tickerBackup.Stop()
	defer tickerCleanup.Stop()

	for {
		select {
		case <-tickerBackup.C:
			backup()
		case <-tickerCleanup.C:
			cleanup()
		case <-d.quit:
			return
		}
	}
}

// compress removes the free space from the file and opens it again. That one is opened also after a failure, for
// example on a full disk: then it is the old one.
func (d *Database) compress(db *bolt.DB) (*bolt.DB, error) {
	db.Close()
	err := d.compact()
	d.savedID = 0 // the numbers start anew
	db, errOpen := d.open()
	return db, cmp.Or(err, errOpen)
}

func (d *Database) compact() (err error) {
	started := time.Now()
	os.Remove(d.compressFilePath)
	defer func() {
		if err != nil {
			os.Remove(d.compressFilePath) // it can have filled the disk
		}
	}()

	src, err := openBolt(d.filePath)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := check(src); err != nil {
		return err
	}
	dst, err := openBolt(d.compressFilePath)
	if err != nil {
		return err
	}
	dst.NoGrowSync = d.isCaching
	err = bolt.Compact(dst, src, 8<<20)
	if !d.isCaching { // the cache repairs itself, and everybody waits for it now
		err = cmp.Or(err, dst.Sync())
	}
	if err := cmp.Or(err, dst.Close(), src.Close()); err != nil {
		return err
	}

	before, _ := os.Stat(d.filePath)
	after, err := os.Stat(d.compressFilePath)
	if err != nil {
		return err
	}
	// Replaced at once, without a moment when there is none
	if err := os.Rename(d.compressFilePath, d.filePath); err != nil {
		return err
	}
	log.Infof("Compacted %s from %d to %d bytes in %s", d.filePath, before.Size(), after.Size(), time.Since(started))
	return nil
}

// stop ends the maintenance and gives running tasks a moment to finish.
func (d *Database) stop() {
	d.IsClosed.Store(true)
	d.quit <- struct{}{}
	time.Sleep(100 * time.Millisecond)
}

// GetFilename returns the name of the database file
func (d *Database) GetFilename() string {
	if d == nil {
		return ""
	}

	return d.fileName
}
