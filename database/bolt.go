package database

import (
	"bytes"
	"errors"
	"strconv"

	"github.com/anacrolix/missinggo/perf"
	"github.com/goccy/go-json"
	bolt "go.etcd.io/bbolt"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util"
)

// GetCache returns Cache database
func GetCache() *BoltDatabase {
	return cacheDatabase
}

// InitCacheDB ...
func InitCacheDB(conf *config.Configuration) (*BoltDatabase, error) {
	d := &BoltDatabase{Database: newDatabase(conf.Info.Profile, cacheFileName, true)}
	db, err := d.open()
	if err != nil {
		return nil, err
	}
	d.db = db
	cacheDatabase = d
	return d, nil
}

func createBuckets(db *bolt.DB) error {
	return db.Update(func(tx *bolt.Tx) error {
		for _, bucket := range CacheBuckets {
			if _, err := tx.CreateBucketIfNotExists(bucket); err != nil {
				return err
			}
		}
		return nil
	})
}

// Close ...
func (d *BoltDatabase) Close() {
	if d == nil {
		return
	}

	log.Info("Closing Bolt Database")
	d.stop()

	d.mu.Lock()
	defer d.mu.Unlock()
	d.markClosed(d.db)
	d.db.Close()
}

// use runs f with the database, which is not closed or replaced meanwhile. A damaged one must not take Elementum down
// at each start: it is replaced.
func (d *BoltDatabase) use(f func(db *bolt.DB) error) error {
	if d == nil {
		return nil
	}

	d.mu.RLock()
	db := d.db
	err := guard(func() error { return f(db) })
	d.mu.RUnlock()

	if errors.Is(err, errDamaged) {
		d.repair(db, err)
	}
	return err
}

func (d *BoltDatabase) repair(damaged *bolt.DB, reason error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.db != damaged {
		return // somebody else was first
	}

	damaged.Close()
	err := d.restore(reason)
	if err == nil {
		damaged, err = d.open()
	}
	if err != nil {
		log.Errorf("There is no cache until the next start: %s", err)
		return
	}
	d.db = damaged
}

func (d *BoltDatabase) view(bucket []byte, f func(b *bolt.Bucket) error) error {
	return d.use(func(db *bolt.DB) error {
		return db.View(func(tx *bolt.Tx) error { return f(tx.Bucket(bucket)) })
	})
}

func (d *BoltDatabase) update(bucket []byte, f func(b *bolt.Bucket) error) error {
	return d.use(func(db *bolt.DB) error {
		return db.Update(func(tx *bolt.Tx) error { return f(tx.Bucket(bucket)) })
	})
}

// Clear removes what is cached. Values without a date stay: they are kept here, but are no copy of anything.
func (d *BoltDatabase) Clear(bucket []byte) error {
	return d.use(func(db *bolt.DB) error {
		return db.Update(func(tx *bolt.Tx) error {
			keep := map[string][]byte{}
			tx.Bucket(bucket).ForEach(func(key, value []byte) error {
				if expire, _ := ParseCacheItem(value); expire == 0 {
					keep[string(key)] = bytes.Clone(value)
				}
				return nil
			})
			if err := tx.DeleteBucket(bucket); err != nil {
				return err
			}
			b, err := tx.CreateBucket(bucket)
			if err != nil {
				return err
			}
			for key, value := range keep {
				if err := b.Put([]byte(key), value); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

// MaintenanceRefreshHandler ...
func (d *BoltDatabase) MaintenanceRefreshHandler() {
	d.maintain(d.cleanup, func() {
		d.use(func(db *bolt.DB) error {
			d.backup(db, copyWorthKeeping)
			return nil
		})
	})
}

// copyWorthKeeping copies the cache without what is expired, and without the answers of servers: these are nearly all
// of it, and can be requested again.
func copyWorthKeeping(from *bolt.Tx, path string) error {
	dst, err := openBolt(path)
	if err != nil {
		return err
	}
	defer dst.Close()

	now := util.NowInt64()
	return dst.Update(func(to *bolt.Tx) error {
		for _, bucket := range CacheBuckets {
			b, err := to.CreateBucketIfNotExists(bucket)
			if err != nil {
				return err
			}
			if err := from.Bucket(bucket).ForEach(func(key, value []byte) error {
				if isExpired(value, now) || bytes.Contains(key, []byte("reqapi.")) {
					return nil
				}
				return b.Put(key, value)
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// cleanup removes what is expired, and the space it took.
func (d *BoltDatabase) cleanup() {
	defer perf.ScopeTimer()()

	now := util.NowInt64()
	for _, bucket := range CacheBuckets {
		d.remove(bucket, nil, func(value []byte) bool { return isExpired(value, now) })
	}

	// bolt never makes the file smaller, and writes the list of its free pages with each change: with a gigabyte of them,
	// for example when all has expired during a vacation, each write took 10 times longer.
	// shortcut: a cache with more than 32 MB in use is not compacted, on a microSD card that would block all reads for too long.
	var used, free int64
	d.use(func(db *bolt.DB) error {
		return db.View(func(tx *bolt.Tx) error {
			free = int64(db.Stats().FreeAlloc)
			used = tx.Size() - free
			return nil
		})
	})
	if free > 64<<20 && used <= 32<<20 {
		if err := d.Compress(); err != nil {
			log.Errorf("Could not compact the cache: %s", err)
		}
	}
}

// remove deletes the items with the prefix whose value matches. The keys are sorted: only those are read from the disk.
func (d *BoltDatabase) remove(bucket, prefix []byte, match func(value []byte) bool) {
	var keys [][]byte
	d.view(bucket, func(b *bolt.Bucket) error {
		c := b.Cursor()
		for key, value := c.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, value = c.Next() {
			if match(value) {
				keys = append(keys, bytes.Clone(key))
			}
		}
		return nil
	})
	if len(keys) == 0 {
		return
	}

	log.Debugf("Removing %d items from cache", len(keys))
	if err := d.update(bucket, func(b *bolt.Bucket) error {
		for _, key := range keys {
			// It can have got a new value meanwhile
			if value := b.Get(key); value != nil && match(value) {
				if err := b.Delete(key); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		log.Errorf("Could not remove items from cache: %s", err)
	}
}

// DeleteWithPrefix ...
func (d *BoltDatabase) DeleteWithPrefix(bucket []byte, prefix []byte) {
	d.remove(bucket, prefix, func([]byte) bool { return true })
}

//
// Cache operations
//

// ParseCacheItem returns when an item expires, 0 if it has no date, and its value.
func ParseCacheItem(item []byte) (int64, []byte) {
	if len(item) < 10 {
		return 0, nil
	}

	expire, _ := strconv.ParseInt(string(item[0:10]), 10, 64)
	return expire, item[min(11, len(item)):]
}

// isExpired is false for a value without a date: that is no copy of anything, like the menus and the Jellyfin key.
func isExpired(value []byte, now int64) bool {
	expire, _ := ParseCacheItem(value)
	return expire > 0 && expire < now
}

// GetCachedBytes ...
func (d *BoltDatabase) GetCachedBytes(bucket []byte, key string) ([]byte, error) {
	value, err := d.GetBytes(bucket, key)
	if err != nil || len(value) == 0 {
		return nil, err
	}

	// Expired and invalid keys are left to cleanup, deleting here could delete the value that replaces them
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
	err = d.view(bucket, func(b *bolt.Bucket) error {
		value = bytes.Clone(b.Get([]byte(key))) // a copy, as bolt's value is only valid inside the transaction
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
	return d.SetBytes(bucket, key, append([]byte(strconv.Itoa(util.NowPlusSecondsInt(seconds))+"|"), value...))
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
	return d.update(bucket, func(b *bolt.Bucket) error { return b.Put([]byte(key), value) })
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
	return d.update(bucket, func(b *bolt.Bucket) error { return b.Delete([]byte(key)) })
}

// Compress ...
func (d *BoltDatabase) Compress() error {
	if d == nil {
		return nil
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	db, err := d.compress(d.db)
	if db != nil {
		d.db = db
	}
	return err
}
