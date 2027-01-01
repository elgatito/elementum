package database

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/asdine/storm/v3"
	"github.com/asdine/storm/v3/q"

	bolt "go.etcd.io/bbolt"

	"github.com/elgatito/elementum/config"
)

// GetStorm returns common database
func GetStorm() *StormDatabase {
	return stormDatabase
}

// GetStormDB returns common database
func GetStormDB() *storm.DB {
	if stormDatabase == nil {
		return nil
	}
	return stormDatabase.db
}

// InitStormDB ...
func InitStormDB(conf *config.Configuration) (*StormDatabase, error) {
	d := &StormDatabase{Database: newDatabase(conf.Info.Profile, stormFileName, false)}
	db, err := d.open()
	if err != nil {
		return nil, err
	}
	if d.db, err = storm.Open(d.filePath, storm.UseDB(db)); err != nil {
		db.Close()
		return nil, err
	}

	if err := migrateLibraryItems(d.db); err != nil {
		log.Warningf("Could not migrate library items: %s", err)
	}

	stormDatabase = d
	return d, nil
}

// migrateLibraryItems re-keys LibraryItem rows, stored by TMDB ID only, to LibraryItemKey.
// Rows of different media types that already overwrote each other cannot be restored.
// It drops the rows of episodes too: nothing reads them, while each list of the library went through all of them.
func migrateLibraryItems(db *storm.DB) error {
	var first, episode LibraryItem
	if err := db.Select().First(&first); err != nil {
		return nil
	}
	if first.Key != "" && db.One("MediaType", episodeType, &episode) != nil {
		return nil
	}

	tx, err := db.Begin(true)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var items []LibraryItem
	if err := tx.All(&items); err != nil {
		return err
	}
	if err := tx.Drop(&LibraryItem{}); err != nil {
		return err
	}
	items = slices.DeleteFunc(items, func(i LibraryItem) bool { return i.MediaType == episodeType })
	for i := range items {
		items[i].Key = LibraryItemKey(items[i].MediaType, items[i].ID)
		if err := tx.Save(&items[i]); err != nil {
			return err
		}
	}

	log.Infof("Migrated %d library items", len(items))
	return tx.Commit()
}

// MaintenanceRefreshHandler ...
func (d *StormDatabase) MaintenanceRefreshHandler() {
	if d == nil || d.db == nil {
		return
	}

	d.maintain(func() {}, func() {
		d.mu.RLock()
		defer d.mu.RUnlock()
		d.backup(d.db.Bolt, func(tx *bolt.Tx, path string) error { return tx.CopyFile(path, 0600) })
	})
}

// Close ...
func (d *StormDatabase) Close() {
	if d == nil || d.db == nil {
		return
	}

	log.Info("Closing Storm Database")
	d.stop()

	d.mu.Lock()
	defer d.mu.Unlock()
	d.markClosed(d.db.Bolt) // synced, as the power is often switched off right after
	d.db.Close()
}

// AddSearchHistory adds query to search history, according to media type
func (d *StormDatabase) AddSearchHistory(historyType, query string) {
	if d == nil || d.db == nil {
		return
	}

	defer perf.ScopeTimer()()

	d.db.Save(&QueryHistory{
		ID:    fmt.Sprintf("%s|%s", historyType, query),
		Dt:    time.Now(),
		Type:  historyType,
		Query: query,
	})

	var old []QueryHistory
	d.db.Select(q.Eq("Type", historyType)).OrderBy("Dt").Reverse().Skip(historyMaxSize).Find(&old)
	for _, qh := range old {
		d.db.DeleteStruct(&qh)
	}
}

// CleanSearchHistory cleans search history for selected media type
func (d *StormDatabase) CleanSearchHistory(historyType string) {
	if d == nil || d.db == nil {
		return
	}

	defer perf.ScopeTimer()()

	var qs []QueryHistory
	d.db.Select(q.Eq("Type", historyType)).Find(&qs)
	for _, q := range qs {
		d.db.DeleteStruct(&q)
	}
}

// RemoveSearchHistory removes query from the history
func (d *StormDatabase) RemoveSearchHistory(historyType, query string) {
	if d == nil || d.db == nil {
		return
	}

	defer perf.ScopeTimer()()

	var qs []QueryHistory
	d.db.Select(q.Eq("Type", historyType), q.Eq("Query", query)).Find(&qs)
	for _, q := range qs {
		d.db.DeleteStruct(&q)
	}
}

// CleanupTorrentLink deletes the metadata of a torrent without links.
func (d *StormDatabase) CleanupTorrentLink(infoHash string) {
	if d == nil || d.db == nil {
		return
	}

	defer perf.ScopeTimer()()

	cleanupTorrentLink(d.db, infoHash)
}

func cleanupTorrentLink(db storm.Node, infoHash string) {
	if err := db.One("InfoHash", infoHash, &TorrentAssignItem{}); err == nil {
		return
	}
	if err := db.Delete(TorrentAssignMetadataBucket, infoHash); err != nil {
		log.Errorf("Could not delete old torrent metadata: %s", err)
	}
}

// AddTorrentLink saves that these movies and episodes are in the torrent. All at once: a pack has many episodes, and
// each write takes time on a microSD card.
func (d *StormDatabase) AddTorrentLink(infoHash string, b []byte, force bool, tmdbIDs ...int) {
	if d == nil || d.db == nil {
		return
	}

	// Dummy check if infohash is real
	if len(infoHash) == 0 || infoHash == "0000000000000000000000000000000000000000" {
		return
	}

	defer perf.ScopeTimer()()

	log.Debugf("Saving torrent entry for TMDB %v with infohash %s", tmdbIDs, infoHash)

	tx, err := d.db.Begin(true)
	if err != nil {
		log.Errorf("Could not save torrent info: %s", err)
		return
	}
	defer tx.Rollback()

	changed := force || tx.One("InfoHash", infoHash, &TorrentAssignMetadata{}) != nil
	if changed {
		if err := tx.Save(&TorrentAssignMetadata{InfoHash: infoHash, Metadata: b}); err != nil {
			log.Errorf("Could not save torrent metadata: %s", err)
		}
	}

	replaced := map[string]bool{}
	for _, id := range tmdbIDs {
		if id == 0 { // played without a movie or an episode, nobody can ask for it
			continue
		}
		ti := TorrentAssignItem{TmdbID: id}
		tx.One("TmdbID", id, &ti)
		if ti.InfoHash == infoHash {
			continue
		}
		if ti.InfoHash != "" {
			log.Infof("Update torrent info, old %s, new %s", ti.InfoHash, infoHash)
			replaced[ti.InfoHash] = true
		}
		ti.InfoHash = infoHash
		if err := tx.Save(&ti); err != nil {
			log.Errorf("Could not save torrent info: %s", err)
		}
		changed = true
	}

	for old := range replaced {
		cleanupTorrentLink(tx, old)

		// make old torrent disappear from "found in active torrents" dialog after restart
		item := BTItem{}
		if tx.One("InfoHash", old, &item) == nil {
			item.ID, item.ShowID = 0, 0
			if err := tx.Save(&item); err != nil {
				log.Errorf("Could not update old BTItem: %s", err)
			}
		}
	}

	if changed {
		if err := tx.Commit(); err != nil {
			log.Errorf("Could not save torrent info: %s", err)
		}
	}
}

// UpdateTorrentMetadata updates bytes for specific InfoHash
func (d *StormDatabase) UpdateTorrentMetadata(infoHash string, b []byte) {
	if d == nil || d.db == nil {
		return
	}

	// Dummy check if infohash is real
	if len(infoHash) == 0 || infoHash == "0000000000000000000000000000000000000000" {
		return
	}

	defer perf.ScopeTimer()()

	log.Debugf("Updating torrent metadata for infohash %s", infoHash)

	var tm TorrentAssignMetadata
	if err := d.db.One("InfoHash", infoHash, &tm); err != nil {
		tm = TorrentAssignMetadata{
			InfoHash: infoHash,
			Metadata: b,
		}
		d.db.Save(&tm)
	} else {
		tm = TorrentAssignMetadata{
			InfoHash: infoHash,
			Metadata: b,
		}
		d.db.Update(&tm)
	}
}

// Bittorrent Database handlers

// GetBTItem ...
func (d *StormDatabase) GetBTItem(infoHash string) *BTItem {
	if d == nil || d.db == nil {
		return nil
	}

	defer perf.ScopeTimer()()

	item := &BTItem{}
	if err := d.db.One("InfoHash", infoHash, item); err != nil {
		return nil
	}

	return item
}

// UpdateBTItem ...
func (d *StormDatabase) UpdateBTItem(infoHash string, mediaID int, mediaType string, files []string, query string, infos ...int) error {
	if d == nil || d.db == nil {
		return errors.New("Database not initialized")
	}

	defer perf.ScopeTimer()()

	item := BTItem{
		ID:       mediaID,
		Type:     mediaType,
		InfoHash: infoHash,
		State:    StateActive,
		Files:    files,
		Query:    query,
	}

	if len(infos) >= 3 {
		item.ShowID = infos[0]
		item.Season = infos[1]
		item.Episode = infos[2]
	}

	var oldItem BTItem
	if err := d.db.One("InfoHash", infoHash, &oldItem); err == nil {
		d.db.DeleteStruct(&oldItem)
	}
	if err := d.db.Save(&item); err != nil {
		log.Debugf("UpdateBTItem failed: %s", err)
	}

	return nil
}

// UpdateBTItemFiles ...
func (d *StormDatabase) UpdateBTItemFiles(infoHash string, files []string) error {
	if d == nil || d.db == nil {
		return errors.New("Database not initialized")
	}

	defer perf.ScopeTimer()()

	item := BTItem{}
	if err := d.db.One("InfoHash", infoHash, &item); err != nil {
		return err
	}

	item.Files = files
	return d.db.Update(&item)
}

// DeleteBTItem ...
func (d *StormDatabase) DeleteBTItem(infoHash string) error {
	if d == nil || d.db == nil {
		return errors.New("Database not initialized")
	}

	defer perf.ScopeTimer()()

	return d.db.Delete(BTItemBucket, infoHash)
}

// AddTorrentHistory saves last used torrent
func (d *StormDatabase) AddTorrentHistory(infoHash, name string, b []byte) {
	if d == nil || d.db == nil {
		return
	}

	defer perf.ScopeTimer()()

	if !config.Get().UseTorrentHistory {
		return
	}

	log.Debugf("Saving torrent %s with infohash %s to the history", name, infoHash)

	var oldItem TorrentHistory
	if err := d.db.One("InfoHash", infoHash, &oldItem); err == nil {
		oldItem.Dt = time.Now()
		if err := d.db.Update(&oldItem); err != nil {
			log.Warningf("Error updating item in the history: %s", err)
		}

		return
	}

	item := TorrentHistory{
		InfoHash: infoHash,
		Name:     name,
		Dt:       time.Now(),
		Metadata: b,
	}

	if err := d.db.Save(&item); err != nil {
		log.Warningf("Error inserting item to the history: %s", err)
		return
	}

	var ths []TorrentHistory
	d.db.AllByIndex("Dt", &ths, storm.Reverse(), storm.Skip(config.Get().TorrentHistorySize))
	for _, th := range ths {
		d.db.DeleteStruct(&th)
	}
}

// Compress ...
func (d *StormDatabase) Compress() error {
	if d == nil || d.db == nil {
		return errors.New("Database not initialized")
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	db, err := d.compress(d.db.Bolt)
	if db == nil {
		return err
	}
	opened, errOpen := storm.Open(d.filePath, storm.UseDB(db))
	if errOpen == nil {
		d.db = opened
	}
	return cmp.Or(err, errOpen)
}
