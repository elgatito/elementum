package database

import (
	"strconv"
	"time"

	"github.com/anacrolix/sync"
	"github.com/asdine/storm/v3"
	"github.com/op/go-logging"
	bolt "go.etcd.io/bbolt"
)

// Database ...
type Database struct {
	// mu is held exclusively only to replace or close the file. Reads and writes share it: bolt keeps them apart
	// itself, and reads don't wait for a write.
	mu sync.RWMutex

	IsClosed  bool
	isCaching bool

	quit chan struct{}

	fileName         string
	filePath         string
	backupFilePath   string
	compressFilePath string

	savedID int // of the last change that the backup has
}

// StormDatabase ...
type StormDatabase struct {
	Database
	db *storm.DB
}

// BoltDatabase ...
type BoltDatabase struct {
	Database
	db *bolt.DB
}

// BTItem ...
type BTItem struct {
	InfoHash string   `json:"infoHash" storm:"id"`
	ID       int      `json:"id"`
	State    int      `json:"state"`
	Type     string   `json:"type"`
	Files    []string `json:"files"`
	ShowID   int      `json:"showid"`
	Season   int      `json:"season"`
	Episode  int      `json:"episode"`
	Query    string   `json:"query"`
}

// LibraryItem ...
type LibraryItem struct {
	// TMDB IDs of movies, shows and episodes overlap, so the key includes the media type
	Key       string `storm:"id"`
	ID        int    `storm:"index"`
	MediaType int    `storm:"index"`
	State     int    `storm:"index"`
	ShowID    int    `storm:"index"`
}

// LibraryItemKey returns the LibraryItem key for a TMDB ID of given media type
func LibraryItemKey(mediaType, id int) string {
	return strconv.Itoa(mediaType) + "_" + strconv.Itoa(id)
}

// WatchedItem is the watched state of a movie or an episode, as Elementum holds it
type WatchedItem struct {
	Key       string    `storm:"id"`
	MediaType int       `json:",omitzero"`
	TMDB      int       // of the movie or the show
	Season    int       `json:",omitzero"`
	Episode   int       `json:",omitzero"`
	Watched   bool      `json:",omitzero"`
	WatchedAt time.Time `json:",omitzero"` // zero if the date is not known
	ChangedAt time.Time // when Elementum got to know this state
	Tracker   bool      `json:",omitzero"` // state last seen on the tracker
	Sent      int       `json:",omitzero"` // whether the tracker got this state from Elementum, but did not show it yet
}

// QueryHistory ...
type QueryHistory struct {
	ID    string    `storm:"id"`
	Type  string    `storm:"index"`
	Query string    `storm:"index"`
	Dt    time.Time `storm:"index"`
}

// TorrentAssignMetadata ...
type TorrentAssignMetadata struct {
	InfoHash string `storm:"id"`
	Metadata []byte
}

// TorrentAssignItem ...
type TorrentAssignItem struct {
	Pk       int    `storm:"id,increment"`
	InfoHash string `storm:"index"`
	TmdbID   int    `storm:"unique"`
}

// TorrentHistory ...
type TorrentHistory struct {
	InfoHash string `storm:"id"`
	Name     string
	Dt       time.Time `storm:"index"`
	// Dt       int64 `storm:"index"`
	Metadata []byte
}

var (
	stormFileName = "storm.db"
	cacheFileName = "cache.db"

	log = logging.MustGetLogger("database")

	cacheDatabase *BoltDatabase
	stormDatabase *StormDatabase
)

const (
	// StateDeleted ...
	StateDeleted = iota
	// StateActive ...
	StateActive
)

const episodeType = 3 // library.EpisodeType

const (
	historyMaxSize = 50

	backupPeriod  = 5 * time.Hour // not more often: a Raspberry Pi writes it to a slow microSD card
	cleanupPeriod = 24 * time.Hour
)

var (
	// CommonBucket ...
	CommonBucket = []byte("Common")
)

// CacheBuckets represents buckets in Cache database
var CacheBuckets = [][]byte{
	CommonBucket,
}

const (
	// BTItemBucket ...
	BTItemBucket = "BTItem"

	// TorrentHistoryBucket ...
	TorrentHistoryBucket = "TorrentHistory"

	// TorrentAssignMetadataBucket ...
	TorrentAssignMetadataBucket = "TorrentAssignMetadata"
	// TorrentAssignItemBucket ...
	TorrentAssignItemBucket = "TorrentAssignItem"

	// QueryHistoryBucket ...
	QueryHistoryBucket = "QueryHistory"
)
