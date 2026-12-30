package bittorrent

import (
	"sync/atomic"
	"time"
)

const (
	movieType   = "movie"
	showType    = "show"
	episodeType = "episode"
	searchType  = "search"
)

const (
	// DownloadFilePlaying ...
	DownloadFilePlaying int = iota
	// DownloadFileSeason ...
	DownloadFileSeason
	// DownloadFileAll ...
	DownloadFileAll
)

const (
	// StatusQueued ...
	StatusQueued = iota
	// StatusChecking ...
	StatusChecking
	// StatusFinding ...
	StatusFinding
	// StatusDownloading ...
	StatusDownloading
	// StatusFinished ...
	StatusFinished
	// StatusSeeding ...
	StatusSeeding
	// StatusAllocating ...
	StatusAllocating
	// StatusStalled ...
	StatusStalled
	// StatusPaused ...
	StatusPaused
	// StatusBuffering ...
	StatusBuffering
	// StatusPlaying ...
	StatusPlaying
)

// StatusStrings ...
var StatusStrings = []string{
	"LOCALIZE[30621]",
	"LOCALIZE[30622]",
	"LOCALIZE[30623]",
	"LOCALIZE[30624]",
	"LOCALIZE[30625]",
	"LOCALIZE[30626]",
	"LOCALIZE[30627]",
	"LOCALIZE[30628]",
	"LOCALIZE[30629]",
	"LOCALIZE[30630]",
	"LOCALIZE[30631]",
}

const (
	profileDefault = iota
	profileMinMemory
	profileHighSpeed
)

const (
	addExtraTrackersNone = iota
	addExtraTrackersAll
	addExtraTrackersBest
	addExtraTrackersMinimum
)

const (
	modifyTrackersFirstTime = iota
	modifyTrackersEveryTime
)

// Completed downloads move retries
const (
	moveAttempts   = 3
	moveRetryDelay = 10 * time.Second
	// flushFilesTimeout is how long libtorrent may take to write its cache or to rename files for a move
	flushFilesTimeout = time.Minute
)

// extractedDir is the folder an archive is unpacked to, next to it
const extractedDir = "extracted"

var dhtBootstrapNodes = []string{
	"router.bittorrent.com:6881",
	"router.utorrent.com:6881",
	"dht.transmissionbt.com:6881",
	"dht.aelitis.com:6881",     // Vuze
	"dht.libtorrent.org:25401", // Libtorrent
}

var (
	extraTrackersURLTemplate = "https://ngosang.github.io/trackerslist/trackers_%s.txt"
	addExtraTrackersMap      = map[int]string{
		addExtraTrackersAll:  "all",
		addExtraTrackersBest: "best"}
	defaultTrackers = []string{
		"http://bt4.t-ru.org/ann",
		"http://tracker.internetwarriors.net:1337/announce",

		"udp://tracker.opentrackr.org:1337/announce",
		"udp://explodie.org:6969",
		"udp://46.148.18.250:2710",
	}
	// extraTrackers holds a []string, which is replaced as a whole while torrents are added
	extraTrackers atomic.Value
)

const (
	// ProxyTypeNone ...
	ProxyTypeNone = iota
	// ProxyTypeSocks4 ...
	ProxyTypeSocks4
	// ProxyTypeSocks5 ...
	ProxyTypeSocks5
	// ProxyTypeSocks5Password ...
	ProxyTypeSocks5Password
	// ProxyTypeSocksHTTP ...
	ProxyTypeSocksHTTP
	// ProxyTypeSocksHTTPPassword ...
	ProxyTypeSocksHTTPPassword
	// ProxyTypeI2PSAM ...
	ProxyTypeI2PSAM
)

const (
	storedResumeExpiration      = 60 * 60 * 60 * 24
	storedWatchedFileExpiration = 60 * 60 * 60 * 24
)

// AddOptions is setting options for different torrent add procedures
type AddOptions struct {
	URI             string
	Paused          bool
	DownloadStorage int
	FirstTime       bool
	AddedTime       time.Time

	Cancel     <-chan struct{} // stops waiting for metadata, nil waits until the timeout
	Cancelable bool            // the user waits for this torrent: metadata progress is a dialog with a Cancel button
}

// RemoveOptions is setting options for different torrent removal procedures
type RemoveOptions struct {
	ForceKeepTorrentData bool
	ForceDrop            bool
	ForceDelete          bool
	ForceConfirmation    bool
	IsWatched            bool
}
