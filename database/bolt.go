package database

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/goccy/go-json"
	bolt "go.etcd.io/bbolt"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/exit"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
)

// GetCache returns Cache database
func GetCache() *BoltDatabase {
	return cacheDatabase
}

// InitCacheDB ...
func InitCacheDB(conf *config.Configuration) (*BoltDatabase, error) {
	databasePath := filepath.Join(conf.Info.Profile, cacheFileName)
	backupPath := filepath.Join(conf.Info.Profile, backupCacheFileName)
	compressPath := filepath.Join(conf.Info.Profile, compressCacheFileName)

	db, err := CreateBoltDB(conf, databasePath, backupPath)
	if err != nil || db == nil {
		return nil, errors.New("database not created")
	}

	cacheDatabase = &BoltDatabase{
		db:        db,
		isCaching: true,

		quit: make(chan struct{}, 5),

		fileName: cacheFileName,
		filePath: databasePath,

		backupFileName: backupCacheFileName,
		backupFilePath: backupPath,

		compressFilePath: compressPath,
	}

	cacheDatabase.mu.Lock()
	defer cacheDatabase.mu.Unlock()

	for _, bucket := range CacheBuckets {
		if err = CheckBucket(cacheDatabase.db, bucket); err != nil {
			ui.Toast(err.Error())
			log.Error(err)
			return cacheDatabase, err
		}
	}

	return cacheDatabase, nil
}

// CreateBoltDB ...
func CreateBoltDB(conf *config.Configuration, databasePath, backupPath string) (*bolt.DB, error) {
	defer func() {
		if r := recover(); r != nil {
			log.Errorf("Got critical error while creating Bolt: %v", r)
			RestoreBackup(databasePath, backupPath)
			exit.Exit(exit.ExitCodeError)
		}
	}()

	db, err := bolt.Open(databasePath, 0600, &bolt.Options{
		ReadOnly: false,
		Timeout:  15 * time.Second,
	})
	if err != nil {
		log.Warningf("Could not open database at %s: %#v", databasePath, err)
		return nil, err
	}
	db.NoSync = true

	return db, nil
}

// CompressBoltDB ...
func CompressBoltDB(conf *config.Configuration, databasePath, compressPath string) (err error) {
	if util.FileExists(compressPath) {
		if err := os.Remove(compressPath); err != nil {
			log.Errorf("Could not remove file %s: %s", compressPath, err)
			return err
		}
	}

	// Ensure source file exists.
	fi, err := os.Stat(databasePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	initialSize := fi.Size()

	started := time.Now()
	defer func() {
		if err != nil {
			os.Remove(compressPath) // it can have filled the disk
		}
		log.Infof("Database compress finished in %s", time.Since(started))
	}()

	// Open source database.
	src, err := bolt.Open(databasePath, 0444, &bolt.Options{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() {
		if src != nil {
			src.Close()
		}
	}()

	// Open destination database.
	dst, err := bolt.Open(compressPath, fi.Mode(), nil)
	if err != nil {
		return err
	}
	defer func() {
		if dst != nil {
			dst.Close()
		}
	}()

	// Run compaction.
	if err := bolt.Compact(dst, src, 65536); err != nil {
		return err
	}

	// Report stats on new size.
	fi, err = os.Stat(compressPath)
	if err != nil {
		return err
	} else if fi.Size() == 0 {
		return fmt.Errorf("zero db size")
	}
	log.Infof("Database %s compessed to %s with %d -> %d bytes (gain=%.2fx)\n",
		databasePath, compressPath, initialSize, fi.Size(), float64(initialSize)/float64(fi.Size()))

	src.Close()
	dst.Close()

	// Replace database with compact version, without a moment when there is none
	if err := os.Rename(compressPath, databasePath); err != nil {
		log.Errorf("Could not rename old database file '%s' into '%s': %s", compressPath, databasePath, err)
		return err
	}

	return nil
}

// GetFilename returns bolt filename
func (d *BoltDatabase) GetFilename() string {
	if d == nil {
		return ""
	}

	return d.fileName
}

// Close ...
func (d *BoltDatabase) Close() {
	if d == nil {
		return
	}

	log.Info("Closing Bolt Database")

	d.IsClosed = true
	d.quit <- struct{}{}

	// Let it sleep to keep up all the active tasks
	time.Sleep(100 * time.Millisecond)

	d.mu.Lock()
	defer d.mu.Unlock()

	d.db.Close()
}

// CheckBucket ...
func CheckBucket(db *bolt.DB, bucket []byte) error {
	return db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists(bucket)
		return err
	})
}

// BucketExists checks if bucket already exists in the database
func BucketExists(db *bolt.DB, bucket []byte) (res bool) {
	db.View(func(tx *bolt.Tx) error {
		res = tx.Bucket(bucket) != nil
		return nil
	})

	return
}

// RecreateBucket ...
func (d *BoltDatabase) RecreateBucket(bucket []byte) error {
	if d == nil {
		return nil
	}

	return d.db.Update(func(tx *bolt.Tx) error {
		errDrop := tx.DeleteBucket(bucket)
		if errDrop != nil {
			return errDrop
		}

		_, errCreate := tx.CreateBucketIfNotExists(bucket)
		return errCreate
	})
}

// MaintenanceRefreshHandler ...
func (d *BoltDatabase) MaintenanceRefreshHandler() {
	CreateBackup(d.db, d.backupFilePath)
	CacheCleanup(d.db)

	tickerBackup := time.NewTicker(backupPeriod)
	tickerCleanup := time.NewTicker(cleanupPeriod)

	defer tickerBackup.Stop()
	defer tickerCleanup.Stop()
	defer close(d.quit)

	for {
		select {
		case <-tickerBackup.C:
			go CreateBackup(d.db, d.backupFilePath)
		case <-tickerCleanup.C:
			go CacheCleanup(d.db)
		case <-d.quit:
			return
		}
	}
}

// CreateBackup ...
func CreateBackup(db *bolt.DB, backupPath string) {
	if config.Args.DisableBackup {
		return
	}
	if stat, err := os.Stat(backupPath); err == nil && time.Since(stat.ModTime()) < backupPeriod {
		log.Infof("Skipping backup due to newer modification date of %s", backupPath)
		return
	}

	defer perf.ScopeTimer()()

	// Replaced as a whole: an unfinished copy must not take the place of a good backup
	tmp := backupPath + ".tmp"
	err := db.View(func(tx *bolt.Tx) error { return tx.CopyFile(tmp, 0600) })
	if err == nil {
		err = os.Rename(tmp, backupPath)
	}
	if err != nil {
		os.Remove(tmp)
		log.Errorf("Could not save database backup at %s: %s", backupPath, err)
		return
	}
	log.Infof("Database backup saved at: %s", backupPath)
}

// RestoreBackup ...
func RestoreBackup(databasePath string, backupPath string) {
	log.Warningf("Restoring backup from '%s' to '%s'", backupPath, databasePath)

	// Remove existing library.db if needed
	if _, err := os.Stat(databasePath); err == nil {
		if err := os.Remove(databasePath); err != nil {
			log.Warningf("Could not delete existing library file (%s): %s", databasePath, err)
			return
		}
	}

	// Restore backup if exists
	if _, err := os.Stat(backupPath); err == nil {
		errorMsg := fmt.Sprintf("Could not restore backup from '%s' to '%s': ", backupPath, databasePath)

		srcFile, err := os.Open(backupPath)
		if err != nil {
			log.Warning(errorMsg, err)
			return
		}
		defer srcFile.Close()

		destFile, err := os.Create(databasePath)
		if err != nil {
			log.Warning(errorMsg, err)
			return
		}
		defer destFile.Close()

		if _, err := io.Copy(destFile, srcFile); err != nil {
			log.Warning(errorMsg, err)
			return
		}

		if err := destFile.Sync(); err != nil {
			log.Warning(errorMsg, err)
			return
		}

		log.Warningf("Restored backup to %s", databasePath)
	}
}

// CacheCleanup ...
func CacheCleanup(db *bolt.DB) {
	defer perf.ScopeTimer()()

	now := util.NowInt64()
	for _, bucket := range CacheBuckets {
		if !BucketExists(db, bucket) {
			continue
		}

		expired := func(value []byte) bool {
			expire, _ := ParseCacheItem(value)
			return expire < now
		}
		toRemove := []string{}
		ForEach(db, bucket, func(key []byte, value []byte) error {
			if expired(value) {
				toRemove = append(toRemove, string(key))
			}

			return nil
		})

		if len(toRemove) > 0 {
			log.Debugf("Removing %d invalidated items from cache", len(toRemove))
			db.Update(func(tx *bolt.Tx) error {
				b := tx.Bucket(bucket)
				for _, key := range toRemove {
					// It can have got a new value meanwhile
					if value := b.Get([]byte(key)); value != nil && expired(value) {
						b.Delete([]byte(key))
					}
				}
				return nil
			})
		}
	}
}

// DeleteWithPrefix ...
func (d *BoltDatabase) DeleteWithPrefix(bucket []byte, prefix []byte) {
	if d == nil {
		return
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	toRemove := []string{}
	ForEach(d.db, bucket, func(key []byte, v []byte) error {
		if bytes.HasPrefix(key, prefix) {
			toRemove = append(toRemove, string(key))
		}

		return nil
	})

	if len(toRemove) > 0 {
		log.Debugf("Deleting %d items from cache", len(toRemove))
		BatchDelete(d.db, bucket, toRemove)
	}
}

//
//	Callback operations
//

// ForEach ...
func ForEach(db *bolt.DB, bucket []byte, callback callBackWithError) error {
	return db.View(func(tx *bolt.Tx) error {
		tx.Bucket(bucket).ForEach(callback)
		return nil
	})
}

//
// Cache operations
//

// ParseCacheItem ...
func ParseCacheItem(item []byte) (int64, []byte) {
	if len(item) < 11 {
		return 0, nil
	}

	expire, _ := strconv.ParseInt(string(item[0:10]), 10, 64)
	return expire, item[11:]
}

// GetCachedBytes ...
func (d *BoltDatabase) GetCachedBytes(bucket []byte, key string) (cacheValue []byte, err error) {
	if d == nil {
		return nil, nil
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	var value []byte
	err = d.db.View(func(tx *bolt.Tx) error {
		// A copy, as bolt's value is only valid inside the transaction
		value = bytes.Clone(tx.Bucket(bucket).Get([]byte(key)))
		return nil
	})

	if err != nil || len(value) == 0 {
		return
	}

	// Expired and invalid keys are left to CacheCleanup: deleting here would need the write lock while this read lock is held
	expire, v := ParseCacheItem(value)
	if expire > 0 && expire < util.NowInt64() {
		return nil, errors.New("Key Expired")
	} else if expire == 0 {
		return nil, errors.New("Invalid Key")
	}

	return v, nil
}

// GetCachedBool ...
func (d *BoltDatabase) GetCachedBool(bucket []byte, key string) (bool, error) {
	if d == nil {
		return false, nil
	}

	value, err := d.GetCachedBytes(bucket, key)
	if err != nil {
		return false, err
	}

	return strconv.ParseBool(string(value))
}

// GetCachedObject ...
func (d *BoltDatabase) GetCachedObject(bucket []byte, key string, item any) (err error) {
	if d == nil {
		return nil
	}

	v, err := d.GetCachedBytes(bucket, key)
	if err != nil || len(v) == 0 {
		return err
	}

	if err = json.Unmarshal(v, &item); err != nil {
		log.Warningf("Could not unmarshal object for key: '%s', in bucket '%s': %s; Value: %#v", key, bucket, err, string(v))
		return err
	}

	return
}

//
// Get/Set operations
//

// GetBytes ...
func (d *BoltDatabase) GetBytes(bucket []byte, key string) (value []byte, err error) {
	if d == nil {
		return
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	err = d.db.View(func(tx *bolt.Tx) error {
		// A copy, as bolt's value is only valid inside the transaction
		value = bytes.Clone(tx.Bucket(bucket).Get([]byte(key)))
		return nil
	})

	return
}

// GetObject ...
func (d *BoltDatabase) GetObject(bucket []byte, key string, item any) (err error) {
	if d == nil {
		return
	}

	v, err := d.GetBytes(bucket, key)
	if err != nil {
		return err
	}

	if len(v) == 0 {
		return errors.New("Bytes empty")
	}

	if err = json.Unmarshal(v, &item); err != nil {
		log.Warningf("Could not unmarshal object for key: '%s', in bucket '%s': %s", key, bucket, err)
		return err
	}

	return
}

// SetCachedBytes ...
func (d *BoltDatabase) SetCachedBytes(bucket []byte, seconds int, key string, value []byte) error {
	if d == nil {
		return nil
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.db.Update(func(tx *bolt.Tx) error {
		value = append([]byte(strconv.Itoa(util.NowPlusSecondsInt(seconds))+"|"), value...)
		return tx.Bucket(bucket).Put([]byte(key), value)
	})
}

// SetCachedBool ...
func (d *BoltDatabase) SetCachedBool(bucket []byte, seconds int, key string, value bool) error {
	if d == nil {
		return nil
	}

	return d.SetCachedBytes(bucket, seconds, key, []byte(strconv.FormatBool(value)))
}

// SetCachedObject ...
func (d *BoltDatabase) SetCachedObject(bucket []byte, seconds int, key string, item any) error {
	if d == nil {
		return nil
	}

	if buf, err := json.Marshal(item); err != nil {
		return err
	} else if err := d.SetCachedBytes(bucket, seconds, key, buf); err != nil {
		return err
	}

	return nil
}

// SetBytes ...
func (d *BoltDatabase) SetBytes(bucket []byte, key string, value []byte) error {
	if d == nil {
		return nil
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucket).Put([]byte(key), value)
	})
}

// SetObject ...
func (d *BoltDatabase) SetObject(bucket []byte, key string, item any) error {
	if d == nil {
		return nil
	}

	if buf, err := json.Marshal(item); err != nil {
		return err
	} else if err := d.SetBytes(bucket, key, buf); err != nil {
		return err
	}

	return nil
}

// Delete ...
func (d *BoltDatabase) Delete(bucket []byte, key string) error {
	if d == nil {
		return nil
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucket).Delete([]byte(key))
	})
}

// BatchDelete ...
func BatchDelete(db *bolt.DB, bucket []byte, keys []string) error {
	return db.Batch(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucket)
		for _, key := range keys {
			b.Delete([]byte(key))
		}
		return nil
	})
}

// Compress ...
func (d *BoltDatabase) Compress() (err error) {
	if d == nil {
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	d.db.Close()

	err = CompressBoltDB(config.Get(), d.filePath, d.compressFilePath)

	// Also after a failure, for example on a full disk: the old file is still there
	db, errOpen := CreateBoltDB(config.Get(), d.filePath, d.backupFilePath)
	if errOpen == nil {
		d.db = db
	}
	return cmp.Or(err, errOpen)
}
