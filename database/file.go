package database

import (
	"bytes"
	"cmp"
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

// check goes through the whole database. Nobody may write to it meanwhile.
func check(db *bolt.DB) error {
	return db.View(func(tx *bolt.Tx) (err error) {
		if fi, err := os.Stat(db.Path()); err != nil {
			return err
		} else if fi.Size() < tx.Size() {
			return fmt.Errorf("%w: a part of the file is missing", errDamaged)
		}
		// Before bolt's own check: that one runs in a goroutine, where guard can't stop a crash
		if err := guard(func() error { return tx.ForEach(walk) }); err != nil {
			return err
		}
		for e := range tx.Check() {
			err = cmp.Or(err, fmt.Errorf("%w: %w", errDamaged, e))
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
			return fmt.Errorf("%w: item %q in %q", errDamaged, key, name)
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
	if err := guard(func() error {
		if d.isCaching {
			return createBuckets(db) // it can be too big to check it at each start, see BoltDatabase.use
		}
		if d.wasClosed(db) {
			return nil
		}
		// Read from the start to the end first: bolt gets it page by page, on a cold start that takes many times longer
		if f, err := os.Open(d.filePath); err == nil {
			io.Copy(io.Discard, f)
			f.Close()
		}
		return check(db)
	}); err != nil {
		db.Close()
		return nil, err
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
	cleanup() // first, so that the backup has only what is needed
	if fi, err := os.Stat(d.backupFilePath); err != nil || time.Since(fi.ModTime()) >= backupPeriod {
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
	d.IsClosed = true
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
