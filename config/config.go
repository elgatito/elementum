package config

import (
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/elgatito/elementum/exit"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/xbmc"

	"github.com/anacrolix/sync"
	"github.com/dustin/go-humanize"
	"github.com/goccy/go-json"
	"github.com/op/go-logging"
	"github.com/pbnjay/memory"
	"github.com/sanity-io/litter"
	"github.com/spf13/cast"
	"gopkg.in/yaml.v3"
)

var (
	log          = logging.MustGetLogger("config")
	privacyRegex = regexp.MustCompile(`(?i)(pass|password|token|login|user|key): "(.+?)"`)

	isUpdating atomic.Bool
)

const (
	maxMemorySize                = 400 * 1024 * 1024
	defaultAutoMemorySize        = 40 * 1024 * 1024
	defaultTraktSyncFrequencyMin = 5
	defaultEndBufferSize         = 1 * 1024 * 1024
	defaultDiskCacheSize         = 12 * 1024 * 1024

	// TraktAPIClientID used make requests to Trakt API (both with and without auth)
	TraktAPIClientID = "66f7807c55e9fec2d6627846baf8bc667a5e82620b6e037a044034c64e3cb5e2"
	// TraktAPIClientSecret used to make requests to Trakt API (both with and without auth)
	TraktAPIClientSecret = "5d37802b559c17a8dc10daaf96c55b196b1c86a723e6667310556288b3cac7fb"
	// SimklAPIClientID is a public AUTH V2 client id, device flow needs no secret
	SimklAPIClientID = "a45eaeb959fbd964b3a5dc97292882242e111c5c02d19c93fdde931aaaa3813b"
	// MDBListAPIClientID is a public device code client id, device flow needs no secret
	MDBListAPIClientID = "noNZ1RiQ799r5f7TdCBGEUDCjvzgMg6iX6Qhb4qr"
)

// TrackerProviders maps tracker_provider enum index to tracker id; new trackers are appended, never inserted.
var TrackerProviders = []string{"none", "trakt", "simkl", "mdblist", "scrob"}

// deviceTrackers are the trackers logging in with a device code; their credentials are in TrackerCredentials.
var deviceTrackers = []string{"trakt", "simkl", "mdblist", "scrob"}

func loadTrackerCredentials(s XbmcSettings, dst map[string]*TrackerCredentials) {
	for _, id := range deviceTrackers {
		dst[id] = &TrackerCredentials{
			Token:        s.ToString(id + "_token"),
			RefreshToken: s.ToString(id + "_refresh_token"),
			TokenExpiry:  s.ToInt64(id + "_token_expiry"),
			Username:     s.ToString(id + "_username"),
		}
	}
}

// TrackerCredentials holds OAuth credentials of a tracker, stored in <id>_token, <id>_refresh_token, <id>_token_expiry, <id>_username settings.
type TrackerCredentials struct {
	Token        string
	RefreshToken string
	TokenExpiry  int64
	Username     string
}

// Configuration ...
type Configuration struct {
	DownloadPath                string
	TorrentsPath                string
	LibraryPath                 string
	JellyfinLibraryPath         string // mirror of the library with .strm files Jellyfin plays, empty: off
	JellyfinURL                 string // Jellyfin server, told to rescan the mirror, empty: not told
	JellyfinAPIKey              string
	JellyfinUser                string // Jellyfin user whose watched state is synced, empty: the first administrator
	JellyfinElementumURL        string // Elementum's address as Jellyfin's clients reach it, empty: the LAN address
	Info                        *xbmc.AddonInfo
	Platform                    *xbmc.Platform
	Language                    string
	SecondLanguage              string
	InterfaceLanguage           string // of Kodi's interface, for the texts Elementum shows there
	Region                      string
	TemporaryPath               string
	ProfilePath                 string
	HomePath                    string
	XbmcPath                    string
	SpoofUserAgent              int
	DownloadFileStrategy        int
	FilmConversion              int
	KeepDownloading             int
	KeepFilesPlaying            int
	KeepFilesFinished           int
	UseTorrentHistory           bool
	TorrentHistorySize          int
	UseFanartTv                 bool
	DisableBgProgress           bool
	DisableBgProgressPlayback   bool
	ForceUseTrakt               bool
	UseCacheSelection           bool
	UseCacheSearch              bool
	UseCacheTorrents            bool
	CacheSearchDuration         int
	ShowFilesWatched            bool
	ResultsPerPage              int
	GreetingEnabled             bool
	EnableOverlayStatus         bool
	SilentStreamStart           bool
	AutoYesEnabled              bool
	AutoYesTimeout              int
	ChooseStreamAutoMovie       bool
	ChooseStreamAutoShow        bool
	ChooseStreamAutoSearch      bool
	ForceLinkType               bool
	AddSpecials                 bool
	AddEpisodeNumbers           bool
	ShowUnairedSeasons          bool
	ShowUnairedEpisodes         bool
	ShowEpisodesOnReleaseDay    bool
	ShowUnwatchedEpisodesNumber bool
	ShowSeasonsAll              bool
	ShowSeasonsOrder            int
	ShowSeasonsSpecials         bool
	SmartEpisodeStart           bool
	SmartEpisodeMatch           bool
	SmartEpisodeChoose          bool
	LibraryReadOnly             bool
	LibraryEnabled              bool
	LibrarySyncEnabled          bool
	LibrarySyncPlaybackEnabled  bool
	LibraryUpdate               int
	LibrarySyncKodiRemovals     bool
	StrmLanguage                string
	LibraryNFOMovies            bool
	LibraryNFOShows             bool
	PlaybackPercent             int
	DownloadStorage             int
	SkipBurstSearch             bool
	SkipRepositorySearch        bool
	AutoMemorySize              bool
	AutoKodiBufferSize          bool
	AutoAdjustMemorySize        bool
	AutoMemorySizeStrategy      int
	MemorySize                  int
	MemoryPlayedBuffer          int
	AutoAdjustBufferSize        bool
	MinCandidateSize            int64
	MinCandidateShowSize        int64
	BufferTimeout               int
	BufferSize                  int
	EndBufferSize               int
	KodiBufferSize              int
	UploadRateLimit             int
	DownloadRateLimit           int
	AutoloadTorrents            bool
	AutoloadTorrentsPaused      bool
	LimitAfterBuffering         bool
	ConnectionsLimit            int
	ConnTrackerLimit            int
	ConnTrackerLimitAuto        bool
	SessionSave                 int

	SeedForever        bool
	ShareRatioLimit    int
	SeedTimeRatioLimit int
	SeedTimeLimit      int

	DisableUpload            bool
	DisableLSD               bool
	DisableDHT               bool
	DisableTCP               bool
	DisableUTP               bool
	DisableUPNP              bool
	DisableNATPMP            bool
	EncryptionPolicy         int
	ListenPortMin            int
	ListenPortMax            int
	ListenInterfaces         string
	ListenAutoDetectIP       bool
	ListenAutoDetectPort     bool
	OutgoingInterfaces       string
	TunedStorage             bool
	DiskCacheSize            int
	UseLibtorrentConfig      bool
	UseLibtorrentLogging     bool
	UseLibtorrentDeadlines   bool
	UseLibtorrentPauseResume bool
	LibtorrentProfile        int
	MagnetResolveTimeout     int
	AddExtraTrackers         int
	RemoveOriginalTrackers   bool
	ModifyTrackersStrategy   int
	ValidateHTTPSTrackers    bool
	Scrobble                 bool

	TrackerProvider    string
	TrackerCredentials map[string]*TrackerCredentials
	MDBListAPIKey      string
	ScrobURL           string
	ScrobAPIKey        string

	TraktAuthorized                bool
	TraktUsername                  string
	TraktToken                     string
	TraktRefreshToken              string
	TraktTokenExpiry               int64
	TraktSyncEnabled               bool
	TraktSyncPlaybackEnabled       bool
	TraktSyncFrequencyMin          int
	TraktSyncCollections           bool
	TraktSyncWatchlist             bool
	TraktSyncUserlists             bool
	TraktSyncUserlistsIDs          string
	TraktSyncPlaybackProgress      bool
	TraktSyncHidden                bool
	TraktSyncWatched               bool
	TraktSyncWatchedBack           bool
	TraktSyncAddedMovies           bool
	TraktSyncAddedMoviesLocation   int
	TraktSyncAddedMoviesList       int
	TraktSyncAddedShows            bool
	TraktSyncAddedShowsLocation    int
	TraktSyncAddedShowsList        int
	TraktSyncRemovedMovies         bool
	TraktSyncRemovedMoviesBack     bool
	TraktSyncRemovedMoviesLocation int
	TraktSyncRemovedMoviesList     int
	TraktSyncRemovedShows          bool
	TraktSyncRemovedShowsBack      bool
	TraktSyncRemovedShowsLocation  int
	TraktSyncRemovedShowsList      int
	TraktProgressHideUnaired       bool
	TraktProgressSort              int
	TraktProgressDateFormat        string
	TraktProgressColorDate         string
	TraktProgressColorShow         string
	TraktProgressColorEpisode      string
	TraktProgressColorUnaired      string
	TraktCalendarsHideWatched      bool
	TraktCalendarsDateFormat       string
	TraktCalendarsColorDate        string
	TraktCalendarsColorShow        string
	TraktCalendarsColorEpisode     string
	TraktCalendarsColorUnaired     string
	TraktUseLowestReleaseDate      bool

	UpdateFrequency                int
	UpdateDelay                    int
	UpdateAutoScan                 bool
	PlayResumeAction               int
	PlayResumeBack                 int
	TMDBApiKey                     string
	TMDBShowUseProdCompanyAsStudio bool
	TMDBImagesQuality              int

	OSDBToken              string
	OSDBTokenExpiry        int64
	OSDBUser               string
	OSDBPass               string
	OSDBLanguage           string
	OSDBAutoLanguage       bool
	OSDBAutoLoad           bool
	OSDBAutoLoadCount      int
	OSDBAutoLoadDelete     bool
	OSDBAutoLoadSkipExists bool
	OSDBIncludedEnabled    bool
	OSDBIncludedSkipExists bool

	SortingModeMovies           int
	SortingModeShows            int
	ResolutionPreferenceMovies  int
	ResolutionPreferenceShows   int
	PercentageAdditionalSeeders int

	CustomProviderTimeoutEnabled bool
	CustomProviderTimeout        int
	ProviderUseLowestReleaseDate bool
	ProvidersSource              int // 0 auto, 1 built-in, 2 Kodi add-ons, 3 both; see providers.Source*

	InternalDNSEnabled        bool
	InternalDNSSkipIPv6       bool
	InternalDNSServer         string
	InternalDNSServerCustom   string
	InternalDNSOpenNICUse     bool
	InternalDNSOpenNICRegular bool

	InternalProxyEnabled     bool
	InternalProxyAppRequests bool
	InternalProxyLogging     bool
	InternalProxyLoggingBody bool

	ProxyURL         string
	ProxyType        int
	ProxyEnabled     bool
	ProxyHost        string
	ProxyPort        int
	ProxyLogin       string
	ProxyPassword    string
	ProxyUseHTTP     bool
	ProxyUseTracker  bool
	ProxyUseDownload bool
	ProxyForce       bool

	AntizapretEnabled bool
	AntizapretPacUrl  string

	CompletedMove       bool
	CompletedMoviesPath string
	CompletedShowsPath  string
	CompletedRename     bool

	LocalOnlyClient bool
	LocalDiscovery  bool
	LogLevel        int

	ServerMode bool
}

// Addon ...
type Addon struct {
	ID      string
	Name    string
	Version string
	Enabled bool
}

type XbmcSettings map[string]any

var (
	config          = &Configuration{}
	lock            = sync.RWMutex{}
	settingsWarning = ""

	proxyTypes = []string{
		"Socks4",
		"Socks5",
		"HTTP",
		"HTTPS",
	}

	LibrarySubstitutions = map[string]string{}
)

var (
	// Args for cli arguments parsing
	Args = struct {
		EnableRequestTracing  bool `help:"Enable ReqAPI tracing"`
		EnableDatabaseTracing bool `help:"Enable database tracing"`
		EnableCacheTracing    bool `help:"Enable cache tracing"`

		DisableParentProcessWatcher bool `help:"Disable functionality that checks whether parent process is alive"`
		DisableCache                bool `help:"Disable caching for get/set methods"`
		DisableCacheGet             bool `help:"Disable caching for get methods"`
		DisableCacheSet             bool `help:"Disable caching for set methods"`
		DisableBackup               bool `help:"Disable database backup"`
		DisableLibrarySync          bool `help:"Disable library sync (local strm updates and Trakt sync process)"`

		ListenInterfaces   []string `help:"List of interfaces/IPs to use for libtorrent listen_interfaces"`
		OutgoingInterfaces []string `help:"List of interfaces/IPs to use for libtorrent outgoing_interfaces"`

		RemoteHost string `help:"Kodi host IP or Hostname, when Kodi with plugin.video.elementum runs on another machine"`
		RemotePort int    `help:"Kodi host Port, when Kodi with plugin.video.elementum runs on another machine"`

		ServerExternalIP string `help:"Set to external IP if you run server behind NAT (e.g. in container with NAT network), so elementum will use this IP in replies and will not try to identify Kodi's IP based on client's IP"`

		LocalHost     string `help:"IP the Elementum HTTP server listens on (JSON API, Kodi add-on routes, Web UI, streams)"`
		LocalPort     int    `help:"Port the Elementum HTTP server listens on"`
		LocalLogin    string `help:"Login required from every client of the HTTP server (API clients and the Kodi add-on); empty login and password mean no authentication"`
		LocalPassword string `help:"Password required from every client of the HTTP server"`

		LogPath string `help:"Log file location path"`

		ConfigPath     string `help:"Settings file (Yaml or JSON) to run without Kodi settings; created with defaults when missing (settings-file-v1: polled, write-back; env ELEMENTUM_CONFIG_PATH is used when this is empty)"`
		AddonPath      string `help:"Custom path to addon folder (where Kodi stored files, coming with addon zip)"`
		ProfilePath    string `help:"Custom path to addon files folder (where Elementum will write data)"`
		TempPath       string `help:"Custom path to temp folder (where Elementum will write temporary files)"`
		LibraryPath    string `help:"Custom path to addon library folder"`
		TorrentsPath   string `help:"Custom path to addon torrent files folder"`
		DownloadsPath  string `help:"Custom path to addon downloads folder"`
		MoveMoviesPath string `help:"Custom path to addon folder, used for moving completed Movie downloads"`
		MoveShowsPath  string `help:"Custom path to addon folder, used for moving completed Show downloads"`

		ExportConfig string `help:"Export current configuration, taken from Kodi into a file. Should end with json or yml suffix"`

		LibrarySubstitutions []string `help:"Define substitutions to perform for Kodi library paths in format: from|to. Can be used to operate cross-platform paths."`
	}{
		RemotePort: 65221,
		LocalPort:  65220,
	}
)

func Init() error {
	// Convert library substitutions into ready-to-use map
	if len(Args.LibrarySubstitutions) > 0 {
		for _, p := range Args.LibrarySubstitutions {
			args := strings.SplitN(p, "|", 2)
			if len(args) < 2 {
				return fmt.Errorf("wrong librarySubstitution defined, should be `from|to`, is %s", p)
			}

			LibrarySubstitutions[strings.TrimSpace(args[0])] = strings.TrimSpace(args[1])
		}
	}

	return nil
}

// Get ...
func Get() *Configuration {
	lock.RLock()
	defer lock.RUnlock()
	return config
}

// URLForXBMC is the address of a page of this add-on, as Kodi opens it
func URLForXBMC(pattern string, args ...any) string {
	path := fmt.Sprintf(pattern, args...)
	if u, err := url.Parse(path); err == nil {
		path = u.String()
	}
	return "plugin://" + Get().Info.ID + path
}

// Update changes the running configuration. The change is made in a copy that replaces it, as others read it without a
// lock; a map has to be replaced too.
func Update(change func(c *Configuration)) {
	lock.Lock()
	defer lock.Unlock()
	c := *config
	change(&c)
	config = &c
}

// Reload ...
func Reload() (ret *Configuration, err error) {
	// Avoid running multiple reloads at once.
	if !isUpdating.CompareAndSwap(false, true) {
		return Get(), errors.New("config is already reloading")
	}
	defer isUpdating.Store(false)

	log.Info("Reloading configuration...")

	// Reloading RPC Hosts
	var xbmcHost *xbmc.XBMCHost
	if strconv.Itoa(Args.RemotePort) != xbmc.XBMCExJSONRPCPort {
		xbmc.XBMCExJSONRPCPort = strconv.Itoa(Args.RemotePort)
	}
	if Args.RemoteHost != "" {
		log.Infof("Setting remote address to %s:%d", Args.RemoteHost, Args.RemotePort)
		xbmcHost, err = xbmc.AddLocalXBMCHost(Args.RemoteHost)
	} else {
		xbmcHost, err = xbmc.GetLocalXBMCHost()
	}

	if Args.LocalLogin != "" || Args.LocalPassword != "" {
		log.Infof("Setting authentication for remote connections (login %q, password %s)", Args.LocalLogin, maskSecret(Args.LocalPassword))
	}

	if len(LibrarySubstitutions) > 0 {
		log.Infof("Using library substitutions: %v", LibrarySubstitutions)
	}

	defer func() {
		if r := recover(); r != nil {
			// File mode: settings come from the file, so no Kodi dialog and no restart; the caller keeps the old config.
			if Args.ConfigPath != "" {
				log.Warningf("Settings file is not usable: %#v", r)
				ret, err = nil, fmt.Errorf("Could not reload configuration")
				return
			}
			if xbmcHost != nil && xbmcHost.Ping() {
				log.Warningf("Addon settings not properly set, opening settings window: %#v", r)

				message := "LOCALIZE[30314]"
				if settingsWarning != "" {
					message = settingsWarning
				}

				xbmcHost.AddonSettings("plugin.video.elementum")
				xbmcHost.Dialog("Elementum", message)

				xbmcHost.WaitForSettingsClosed()
			} else {
				log.Warningf("Addon settings not properly set: %#v", r)
			}

			err = fmt.Errorf("Could not reload configuration")
			exit.PanicWithCode(err, exit.ExitCodeRestart)
		}
	}()

	configBundle, err := fetchConfiguration(xbmcHost)
	if err != nil {
		log.Warningf("Could not get configurations: %s", err)
		return nil, err
	}

	// Apply custom addon paths
	if Args.AddonPath != "" {
		log.Infof("Setting custom addon path to: %s", Args.AddonPath)
		configBundle.Info.Path = Args.AddonPath
	} else {
		configBundle.Info.Path = WindowsToWSLPath(configBundle.Info.Path)
	}
	if Args.ProfilePath != "" {
		log.Infof("Setting custom profile path to: %s", Args.ProfilePath)
		configBundle.Info.Profile = Args.ProfilePath
	} else {
		configBundle.Info.Profile = WindowsToWSLPath(configBundle.Info.Profile)
	}
	if Args.TempPath != "" {
		log.Infof("Setting custom temp path to: %s", Args.TempPath)
		configBundle.Info.TempPath = Args.TempPath
	} else {
		configBundle.Info.TempPath = WindowsToWSLPath(configBundle.Info.TempPath)
	}

	if Args.ExportConfig != "" {
		configBundle.KodiBufferSize = getKodiBufferSize(xbmcHost)
		if err := exportConfig(Args.ExportConfig, configBundle); err != nil {
			log.Errorf("Could not export current configuration: %s", err)
		}
	}

	info := configBundle.Info
	platform := configBundle.Platform
	settings := configBundle.Settings

	// If it's Windows and it's installed from Store - we should try to find real path
	// and change addon settings accordingly
	if platform != nil && strings.ToLower(platform.OS) == "windows" && strings.Contains(info.Xbmc, "XBMCFoundation") {
		path := findExistingPath([]string{
			filepath.Join(os.Getenv("LOCALAPPDATA"), "/Packages/XBMCFoundation.Kodi_4n2hpmxwrvr6p/LocalCache/Roaming/Kodi/"),
			filepath.Join(os.Getenv("APPDATA"), "/kodi/"),
		}, "/userdata/addon_data/"+info.ID)

		if path != "" {
			info.Path = strings.Replace(info.Path, info.Home, "", 1)
			info.Profile = strings.Replace(info.Profile, info.Home, "", 1)
			info.TempPath = strings.Replace(info.TempPath, info.Home, "", 1)
			info.Icon = strings.Replace(info.Icon, info.Home, "", 1)

			info.Path = filepath.Join(path, info.Path)
			info.Profile = filepath.Join(path, info.Profile)
			info.TempPath = filepath.Join(path, info.TempPath)
			info.Icon = filepath.Join(path, info.Icon)

			info.Home = path
		}
	}

	cleanTemp(info.TempPath)
	if err := os.MkdirAll(info.TempPath, 0777); err != nil {
		log.Infof("Could not create temporary directory: %#v", err)
	}

	// For Android try to use legacy path, but only if specific path was not applied
	if platform.OS == "android" && Args.ProfilePath == "" {
		legacyPath := strings.Replace(info.Path, "/storage/emulated/0", "/storage/emulated/legacy", 1)
		if _, err := os.Stat(legacyPath); err == nil {
			info.Path = legacyPath
			info.Profile = strings.Replace(info.Profile, "/storage/emulated/0", "/storage/emulated/legacy", 1)
			log.Info("Using /storage/emulated/legacy path.")
		}
	}

	if !util.PathExists(info.Profile) {
		log.Infof("Profile path does not exist, creating it at: %s", info.Profile)
		if err := os.MkdirAll(info.Profile, 0777); err != nil {
			log.Errorf("Could not create profile directory: %#v", err)
		}
	}
	if !util.PathExists(filepath.Join(info.Profile, "libtorrent.config")) {
		filePath := filepath.Join(info.Profile, "libtorrent.config")
		log.Infof("Creating libtorrent.config to further usage at: %s", filePath)
		if err := os.WriteFile(filePath, nil, 0666); err == nil {
			os.Chmod(filePath, 0666)
		}
	}

	// File mode never asks Kodi for paths: the file holds absolute ones.
	pathHost := xbmcHost
	if Args.ConfigPath != "" {
		pathHost = nil
	}
	openLogFile(pathHost, settings, info.Profile) // first, so that the problems below are in it
	downloadPath := WindowsToWSLPath(TranslatePath(pathHost, settings.ToString("download_path")))
	torrentsPath := WindowsToWSLPath(TranslatePath(pathHost, settings.ToString("torrents_path")))
	libraryKodiPath, libraryPath := translatePath(pathHost, settings.ToString("library_path"))
	jellyfinLibraryPath := settings.ToString("jellyfin_library_path")
	if jellyfinLibraryPath != "" {
		_, jellyfinLibraryPath = translatePath(pathHost, jellyfinLibraryPath)
	}
	libraryPath = WindowsToWSLPath(libraryPath)
	// Kodi still needs Windows path to scan the library, so map it back unless user defined own substitution
	if _, exists := LibrarySubstitutions[libraryKodiPath]; !exists && libraryPath != libraryKodiPath && Args.LibraryPath == "" {
		LibrarySubstitutions[libraryKodiPath] = libraryPath
		log.Infof("Using library substitution: %s|%s", libraryKodiPath, libraryPath)
	}
	downloadStorage := settings.ToInt("download_storage")
	if downloadStorage > 1 {
		downloadStorage = StorageMemory
	}

	log.Noticef("Paths translated by Kodi: Download: %s , Library: %s , Torrents: %s , Profile: %s , Default Storage: %s", downloadPath, libraryPath, torrentsPath, info.Profile, Storages[downloadStorage])

	// Apply custom Library/Torrents folders
	if Args.LibraryPath != "" {
		libraryPath = Args.LibraryPath
	}
	if Args.TorrentsPath != "" {
		torrentsPath = Args.TorrentsPath
	}
	if Args.DownloadsPath != "" {
		downloadPath = Args.DownloadsPath
	}
	if downloadStorage != StorageMemory {
		if downloadPath == "." {
			err = fmt.Errorf("Can't continue because download path is empty")
			settingsWarning = "LOCALIZE[30113]"
			exit.PanicCovered(err)
			return nil, err
		} else if err := util.IsWritablePath(downloadPath); err != nil {
			err = fmt.Errorf("Cannot write to download location '%s': %#v", downloadPath, err)
			settingsWarning = err.Error()
			exit.PanicCovered(err)
			return nil, err
		}
	}
	log.Infof("Using download path: %s", downloadPath)

	libraryReadOnly := Args.DisableLibrarySync || libraryIsReadOnly(xbmcHost, libraryPath)
	if libraryReadOnly {
		log.Info("Running in a library read-only mode")
	} else {
		if libraryPath == "." {
			err = fmt.Errorf("Cannot use library location '%s'", libraryPath)
			settingsWarning = "LOCALIZE[30220]"
			exit.PanicCovered(err)
			return nil, err
		} else if strings.Contains(libraryPath, "elementum_library") {
			if err := os.MkdirAll(libraryPath, 0777); err != nil {
				err = fmt.Errorf("Could not create temporary library directory: %#v", err)
				settingsWarning = err.Error()
				exit.PanicCovered(err)
				return nil, err
			}
		}
		if err := util.IsWritablePath(libraryPath); err != nil {
			err = fmt.Errorf("Cannot write to library location '%s': %#v", libraryPath, err)
			settingsWarning = err.Error()
			exit.PanicCovered(err)
			return nil, err
		}
		log.Infof("Using library path: %s", libraryPath)
	}

	if torrentsPath == "." {
		torrentsPath = filepath.Join(downloadPath, "Torrents")
	} else if strings.Contains(torrentsPath, "elementum_torrents") {
		if err := os.MkdirAll(torrentsPath, 0777); err != nil {
			err = fmt.Errorf("Could not create temporary torrents directory: %#v", err)
			settingsWarning = err.Error()
			exit.PanicCovered(err)
			return nil, err
		}
	}
	if err := util.IsWritablePath(torrentsPath); err != nil {
		err = fmt.Errorf("Cannot write to location '%s': %#v", torrentsPath, err)
		settingsWarning = err.Error()
		exit.PanicCovered(err)
		return nil, err
	}
	log.Infof("Using torrents path: %s", torrentsPath)

	serverMode := false
	if Args.ConfigPath != "" || Args.DisableParentProcessWatcher {
		serverMode = true
		log.Infof("Elementum is running in server mode")
	}

	// Enabled by default, also for older addons that do not have this setting yet.
	internalProxyAppRequests := true
	if _, ok := settings["internal_proxy_app_requests"]; ok {
		internalProxyAppRequests = settings.ToBool("internal_proxy_app_requests")
	}

	newConfig := Configuration{
		DownloadPath:                downloadPath,
		LibraryPath:                 libraryPath,
		JellyfinLibraryPath:         jellyfinLibraryPath,
		JellyfinURL:                 strings.TrimRight(strings.TrimSpace(settings.ToString("jellyfin_url")), "/"),
		JellyfinAPIKey:              strings.TrimSpace(settings.ToString("jellyfin_api_key")),
		JellyfinUser:                strings.TrimSpace(settings.ToString("jellyfin_user")),
		JellyfinElementumURL:        strings.TrimRight(strings.TrimSpace(settings.ToString("jellyfin_elementum_url")), "/"),
		TorrentsPath:                torrentsPath,
		Info:                        info,
		Platform:                    platform,
		Language:                    configBundle.Language,
		SecondLanguage:              configBundle.SecondLanguage,
		InterfaceLanguage:           cmp.Or(configBundle.InterfaceLanguage, configBundle.Language),
		Region:                      configBundle.Region,
		TemporaryPath:               info.TempPath,
		ProfilePath:                 info.Profile,
		HomePath:                    info.Home,
		XbmcPath:                    info.Xbmc,
		DownloadStorage:             settings.ToInt("download_storage"),
		SkipBurstSearch:             settings.ToBool("skip_burst_search"),
		SkipRepositorySearch:        settings.ToBool("skip_repository_search"),
		AutoMemorySize:              settings.ToBool("auto_memory_size"),
		AutoAdjustMemorySize:        settings.ToBool("auto_adjust_memory_size"),
		AutoMemorySizeStrategy:      settings.ToInt("auto_memory_size_strategy"),
		MemorySize:                  settings.ToInt("memory_size") * 1024 * 1024,
		MemoryPlayedBuffer:          settings.ToInt("memory_played_buffer"),
		AutoKodiBufferSize:          settings.ToBool("auto_kodi_buffer_size"),
		AutoAdjustBufferSize:        settings.ToBool("auto_adjust_buffer_size"),
		MinCandidateSize:            int64(settings.ToInt("min_candidate_size") * 1024 * 1024),
		MinCandidateShowSize:        int64(settings.ToInt("min_candidate_show_size") * 1024 * 1024),
		BufferTimeout:               settings.ToInt("buffer_timeout"),
		BufferSize:                  settings.ToInt("buffer_size") * 1024 * 1024,
		EndBufferSize:               settings.ToInt("end_buffer_size") * 1024 * 1024,
		UploadRateLimit:             settings.ToInt("max_upload_rate") * 1024,
		DownloadRateLimit:           settings.ToInt("max_download_rate") * 1024,
		AutoloadTorrents:            settings.ToBool("autoload_torrents"),
		AutoloadTorrentsPaused:      settings.ToBool("autoload_torrents_paused"),
		SpoofUserAgent:              settings.ToInt("spoof_user_agent"),
		LimitAfterBuffering:         settings.ToBool("limit_after_buffering"),
		DownloadFileStrategy:        settings.ToInt("download_file_strategy"),
		FilmConversion:              settings.ToInt("film_conversion"),
		KeepDownloading:             settings.ToInt("keep_downloading"),
		KeepFilesPlaying:            settings.ToInt("keep_files_playing"),
		KeepFilesFinished:           settings.ToInt("keep_files_finished"),
		UseTorrentHistory:           settings.ToBool("use_torrent_history"),
		TorrentHistorySize:          settings.ToInt("torrent_history_size"),
		UseFanartTv:                 settings.ToBool("use_fanart_tv"),
		DisableBgProgress:           settings.ToBool("disable_bg_progress"),
		DisableBgProgressPlayback:   settings.ToBool("disable_bg_progress_playback"),
		ForceUseTrakt:               settings.ToBool("force_use_trakt"),
		UseCacheSelection:           settings.ToBool("use_cache_selection"),
		UseCacheSearch:              settings.ToBool("use_cache_search"),
		UseCacheTorrents:            settings.ToBool("use_cache_torrents"),
		CacheSearchDuration:         settings.ToInt("cache_search_duration"),
		ResultsPerPage:              settings.ToInt("results_per_page"),
		ShowFilesWatched:            settings.ToBool("show_files_watched"),
		GreetingEnabled:             settings.ToBool("greeting_enabled"),
		EnableOverlayStatus:         settings.ToBool("enable_overlay_status"),
		SilentStreamStart:           settings.ToBool("silent_stream_start"),
		AutoYesEnabled:              settings.ToBool("autoyes_enabled"),
		AutoYesTimeout:              settings.ToInt("autoyes_timeout"),
		ChooseStreamAutoMovie:       settings.ToBool("choose_stream_auto_movie"),
		ChooseStreamAutoShow:        settings.ToBool("choose_stream_auto_show"),
		ChooseStreamAutoSearch:      settings.ToBool("choose_stream_auto_search"),
		ForceLinkType:               settings.ToBool("force_link_type"),
		AddSpecials:                 settings.ToBool("add_specials"),
		AddEpisodeNumbers:           settings.ToBool("add_episode_numbers"),
		ShowUnairedSeasons:          settings.ToBool("unaired_seasons"),
		ShowUnairedEpisodes:         settings.ToBool("unaired_episodes"),
		ShowEpisodesOnReleaseDay:    settings.ToBool("show_episodes_on_release_day"),
		ShowUnwatchedEpisodesNumber: settings.ToBool("show_unwatched_episodes_number"),
		ShowSeasonsAll:              settings.ToBool("seasons_all"),
		ShowSeasonsOrder:            settings.ToInt("seasons_order"),
		ShowSeasonsSpecials:         settings.ToBool("seasons_specials"),
		PlaybackPercent:             settings.ToInt("playback_percent"),
		SmartEpisodeStart:           settings.ToBool("smart_episode_start"),
		SmartEpisodeMatch:           settings.ToBool("smart_episode_match"),
		SmartEpisodeChoose:          settings.ToBool("smart_episode_choose"),
		LibraryReadOnly:             libraryReadOnly,
		LibraryEnabled:              settings.ToBool("library_enabled"),
		LibrarySyncEnabled:          settings.ToBool("library_sync_enabled"),
		LibrarySyncPlaybackEnabled:  settings.ToBool("library_sync_playback_enabled"),
		LibraryUpdate:               settings.ToInt("library_update"),
		LibrarySyncKodiRemovals:     settings.ToBool("library_sync_kodi_removals"),
		StrmLanguage:                settings.ToString("strm_language"),
		LibraryNFOMovies:            settings.ToBool("library_nfo_movies"),
		LibraryNFOShows:             settings.ToBool("library_nfo_shows"),
		SeedForever:                 settings.ToBool("seed_forever"),
		ShareRatioLimit:             settings.ToInt("share_ratio_limit"),
		SeedTimeRatioLimit:          settings.ToInt("seed_time_ratio_limit"),
		SeedTimeLimit:               settings.ToInt("seed_time_limit") * 3600,
		DisableUpload:               settings.ToBool("disable_upload"),
		DisableLSD:                  settings.ToBool("disable_lsd"),
		DisableDHT:                  settings.ToBool("disable_dht"),
		DisableTCP:                  settings.ToBool("disable_tcp"),
		DisableUTP:                  settings.ToBool("disable_utp"),
		DisableUPNP:                 settings.ToBool("disable_upnp"),
		DisableNATPMP:               settings.ToBool("disable_natpmp"),
		EncryptionPolicy:            settings.ToInt("encryption_policy"),
		ListenPortMin:               settings.ToInt("listen_port_min"),
		ListenPortMax:               settings.ToInt("listen_port_max"),
		ListenInterfaces:            settings.ToString("listen_interfaces"),
		ListenAutoDetectIP:          settings.ToBool("listen_autodetect_ip"),
		ListenAutoDetectPort:        settings.ToBool("listen_autodetect_port"),
		OutgoingInterfaces:          settings.ToString("outgoing_interfaces"),
		TunedStorage:                settings.ToBool("tuned_storage"),
		DiskCacheSize:               settings.ToInt("disk_cache_size") * 1024 * 1024,
		UseLibtorrentConfig:         settings.ToBool("use_libtorrent_config"),
		UseLibtorrentLogging:        settings.ToBool("use_libtorrent_logging"),
		UseLibtorrentDeadlines:      settings.ToBool("use_libtorrent_deadline"),
		UseLibtorrentPauseResume:    settings.ToBool("use_libtorrent_pauseresume"),
		LibtorrentProfile:           settings.ToInt("libtorrent_profile"),
		MagnetResolveTimeout:        settings.ToInt("magnet_resolve_timeout"),
		AddExtraTrackers:            settings.ToInt("add_extra_trackers"),
		RemoveOriginalTrackers:      settings.ToBool("remove_original_trackers"),
		ModifyTrackersStrategy:      settings.ToInt("modify_trackers_strategy"),
		ValidateHTTPSTrackers:       settings.ToBool("validate_https_trackers"),
		ConnectionsLimit:            settings.ToInt("connections_limit"),
		ConnTrackerLimit:            settings.ToInt("conntracker_limit"),
		ConnTrackerLimitAuto:        settings.ToBool("conntracker_limit_auto"),
		SessionSave:                 settings.ToInt("session_save"),
		Scrobble:                    settings.ToBool("trakt_scrobble"),

		TrackerProvider:    trackerProvider(&settings),
		TrackerCredentials: map[string]*TrackerCredentials{},
		MDBListAPIKey:      settings.ToString("mdblist_api_key"),
		ScrobURL:           strings.TrimSpace(settings.ToString("scrob_url")),
		ScrobAPIKey:        settings.ToString("scrob_api_key"),

		TraktUsername:                  settings.ToString("trakt_username"),
		TraktToken:                     settings.ToString("trakt_token"),
		TraktRefreshToken:              settings.ToString("trakt_refresh_token"),
		TraktTokenExpiry:               settings.ToInt64("trakt_token_expiry"),
		TraktSyncEnabled:               settings.ToBool("trakt_sync_enabled"),
		TraktSyncPlaybackEnabled:       settings.ToBool("trakt_sync_playback_enabled"),
		TraktSyncFrequencyMin:          settings.ToInt("trakt_sync_frequency_min"),
		TraktSyncCollections:           settings.ToBool("trakt_sync_collections"),
		TraktSyncWatchlist:             settings.ToBool("trakt_sync_watchlist"),
		TraktSyncUserlists:             settings.ToBool("trakt_sync_userlists"),
		TraktSyncUserlistsIDs:          settings.ToString("trakt_sync_userlists_ids"),
		TraktSyncPlaybackProgress:      settings.ToBool("trakt_sync_playback_progress"),
		TraktSyncHidden:                settings.ToBool("trakt_sync_hidden"),
		TraktSyncWatched:               settings.ToBool("trakt_sync_watched"),
		TraktSyncWatchedBack:           settings.ToBool("trakt_sync_watchedback"),
		TraktSyncAddedMovies:           settings.ToBool("trakt_sync_added_movies"),
		TraktSyncAddedMoviesLocation:   settings.ToInt("trakt_sync_added_movies_location"),
		TraktSyncAddedMoviesList:       settings.ToInt("trakt_sync_added_movies_list"),
		TraktSyncAddedShows:            settings.ToBool("trakt_sync_added_shows"),
		TraktSyncAddedShowsLocation:    settings.ToInt("trakt_sync_added_shows_location"),
		TraktSyncAddedShowsList:        settings.ToInt("trakt_sync_added_shows_list"),
		TraktSyncRemovedMovies:         settings.ToBool("trakt_sync_removed_movies"),
		TraktSyncRemovedMoviesBack:     settings.ToBool("trakt_sync_removed_movies_back"),
		TraktSyncRemovedMoviesLocation: settings.ToInt("trakt_sync_removed_movies_location"),
		TraktSyncRemovedMoviesList:     settings.ToInt("trakt_sync_removed_movies_list"),
		TraktSyncRemovedShows:          settings.ToBool("trakt_sync_removed_shows"),
		TraktSyncRemovedShowsBack:      settings.ToBool("trakt_sync_removed_shows_back"),
		TraktSyncRemovedShowsLocation:  settings.ToInt("trakt_sync_removed_shows_location"),
		TraktSyncRemovedShowsList:      settings.ToInt("trakt_sync_removed_shows_list"),
		TraktProgressHideUnaired:       settings.ToBool("trakt_progress_hide_unaired"),
		TraktProgressSort:              settings.ToInt("trakt_progress_sort"),
		TraktProgressDateFormat:        settings.ToString("trakt_progress_date_format"),
		TraktProgressColorDate:         settings.ToString("trakt_progress_color_date"),
		TraktProgressColorShow:         settings.ToString("trakt_progress_color_show"),
		TraktProgressColorEpisode:      settings.ToString("trakt_progress_color_episode"),
		TraktProgressColorUnaired:      settings.ToString("trakt_progress_color_unaired"),
		TraktCalendarsHideWatched:      settings.ToBool("trakt_calendars_hide_watched"),
		TraktCalendarsDateFormat:       settings.ToString("trakt_calendars_date_format"),
		TraktCalendarsColorDate:        settings.ToString("trakt_calendars_color_date"),
		TraktCalendarsColorShow:        settings.ToString("trakt_calendars_color_show"),
		TraktCalendarsColorEpisode:     settings.ToString("trakt_calendars_color_episode"),
		TraktCalendarsColorUnaired:     settings.ToString("trakt_calendars_color_unaired"),
		TraktUseLowestReleaseDate:      settings.ToBool("trakt_use_lowest_release_date"),

		UpdateFrequency:                settings.ToInt("library_update_frequency"),
		UpdateDelay:                    settings.ToInt("library_update_delay"),
		PlayResumeAction:               settings.ToInt("play_resume_action"),
		PlayResumeBack:                 settings.ToInt("play_resume_back"),
		TMDBApiKey:                     settings.ToString("tmdb_api_key"),
		TMDBShowUseProdCompanyAsStudio: settings.ToBool("tmdb_show_use_prod_company_as_studio"),
		TMDBImagesQuality:              settings.ToInt("tmdb_images_quality"),

		OSDBToken:              settings.ToString("opensubtitles_token"),
		OSDBTokenExpiry:        settings.ToInt64("opensubtitles_token_expiry"),
		OSDBUser:               settings.ToString("opensubtitles_user"),
		OSDBPass:               settings.ToString("opensubtitles_pass"),
		OSDBLanguage:           settings.ToString("osdb_language"),
		OSDBAutoLanguage:       settings.ToBool("osdb_auto_language"),
		OSDBAutoLoad:           settings.ToBool("osdb_auto_load"),
		OSDBAutoLoadCount:      settings.ToInt("osdb_auto_load_count"),
		OSDBAutoLoadDelete:     settings.ToBool("osdb_auto_load_delete"),
		OSDBAutoLoadSkipExists: settings.ToBool("osdb_auto_load_skipexists"),
		OSDBIncludedEnabled:    settings.ToBool("osdb_included_enabled"),
		OSDBIncludedSkipExists: settings.ToBool("osdb_included_skipexists"),

		SortingModeMovies:           settings.ToInt("sorting_mode_movies"),
		SortingModeShows:            settings.ToInt("sorting_mode_shows"),
		ResolutionPreferenceMovies:  settings.ToInt("resolution_preference_movies"),
		ResolutionPreferenceShows:   settings.ToInt("resolution_preference_shows"),
		PercentageAdditionalSeeders: settings.ToInt("percentage_additional_seeders"),

		CustomProviderTimeoutEnabled: settings.ToBool("custom_provider_timeout_enabled"),
		CustomProviderTimeout:        settings.ToInt("custom_provider_timeout"),
		ProviderUseLowestReleaseDate: settings.ToBool("provider_use_lowest_release_date"),
		ProvidersSource:              providersSource(settings),

		InternalDNSEnabled:        settings.ToBool("internal_dns_enabled"),
		InternalDNSSkipIPv6:       settings.ToBool("internal_dns_skip_ipv6"),
		InternalDNSOpenNICUse:     settings.ToBool("internal_dns_opennic_use"),
		InternalDNSOpenNICRegular: settings.ToBool("internal_dns_opennic_regular"),

		InternalProxyEnabled:     settings.ToBool("internal_proxy_enabled"),
		InternalProxyAppRequests: internalProxyAppRequests,
		InternalProxyLogging:     settings.ToBool("internal_proxy_logging"),
		InternalProxyLoggingBody: settings.ToBool("internal_proxy_logging_body"),

		ProxyType:        settings.ToInt("proxy_type"),
		ProxyEnabled:     settings.ToBool("proxy_enabled"),
		ProxyHost:        settings.ToString("proxy_host"),
		ProxyPort:        settings.ToInt("proxy_port"),
		ProxyLogin:       settings.ToString("proxy_login"),
		ProxyPassword:    settings.ToString("proxy_password"),
		ProxyUseHTTP:     settings.ToBool("use_proxy_http"),
		ProxyUseTracker:  settings.ToBool("use_proxy_tracker"),
		ProxyUseDownload: settings.ToBool("use_proxy_download"),
		ProxyForce:       settings.ToBool("proxy_force"),

		AntizapretEnabled: settings.ToBool("antizapret_enabled"),
		AntizapretPacUrl:  settings.ToString("antizapret_pac_url"),

		CompletedMove:       settings.ToBool("completed_move"),
		CompletedMoviesPath: WindowsToWSLPath(settings.ToString("completed_movies_path")),
		CompletedShowsPath:  WindowsToWSLPath(settings.ToString("completed_shows_path")),
		CompletedRename:     settings.ToBool("completed_rename"),

		LocalOnlyClient: settings.ToBool("local_only_client"),
		LocalDiscovery:  settings.ToBool("local_discovery"),
		LogLevel:        settings.ToInt("log_level"),

		ServerMode: serverMode,
	}

	// Use custom Move locations provided by CLI
	if Args.MoveMoviesPath != "" {
		newConfig.CompletedMoviesPath = Args.MoveMoviesPath
	}
	if Args.MoveShowsPath != "" {
		newConfig.CompletedShowsPath = Args.MoveShowsPath
	}

	// Use custom interfaces
	if len(Args.ListenInterfaces) > 0 {
		newConfig.ListenInterfaces = strings.Join(Args.ListenInterfaces, ",")
		newConfig.ListenAutoDetectIP = false
	}
	if len(Args.OutgoingInterfaces) > 0 {
		newConfig.OutgoingInterfaces = strings.Join(Args.OutgoingInterfaces, ",")
	}

	// Internal DNS setup
	newConfig.InternalDNSServer = settings.ToString("internal_dns_server")
	newConfig.InternalDNSServerCustom = settings.ToString("internal_dns_server_custom")

	updateLoggingLevel(newConfig.LogLevel)

	// Fallback for old configuration with additional storage variants
	if newConfig.DownloadStorage > 1 {
		newConfig.DownloadStorage = StorageMemory
	}

	// For memory storage we are changing configuration
	// 	to stop downloading after playback has stopped and so on
	if newConfig.DownloadStorage == StorageMemory {
		// TODO: Do we need this?
		// newConfig.SeedTimeLimit = 24 * 60 * 60
		// newConfig.SeedTimeRatioLimit = 10000
		// newConfig.ShareRatioLimit = 10000

		// Calculate possible memory size, depending of selected strategy
		if newConfig.AutoMemorySize {
			if newConfig.AutoMemorySizeStrategy == 0 {
				newConfig.MemorySize = defaultAutoMemorySize
			} else {
				totalMemory := memory.TotalMemory()

				pct := uint64(8)
				if newConfig.AutoMemorySizeStrategy == 2 {
					pct = 15
				}

				mem := totalMemory / 100 * pct
				if mem > 0 {
					newConfig.MemorySize = int(mem)
				}
				log.Debugf("Total system memory: %s\n", humanize.Bytes(totalMemory))
				log.Debugf("Automatically selected memory size: %s\n", humanize.Bytes(uint64(newConfig.MemorySize)))
				if newConfig.MemorySize > maxMemorySize {
					log.Debugf("Selected memory size (%s) is bigger than maximum for auto-select (%s), so we decrease memory size to maximum allowed: %s", humanize.Bytes(uint64(mem)), humanize.Bytes(uint64(maxMemorySize)), humanize.Bytes(uint64(maxMemorySize)))
					newConfig.MemorySize = maxMemorySize
				}
			}
		}
	}

	loadTrackerCredentials(settings, newConfig.TrackerCredentials)

	// Set default Trakt Frequency
	if newConfig.TraktToken != "" && newConfig.TraktSyncFrequencyMin == 0 {
		newConfig.TraktSyncFrequencyMin = defaultTraktSyncFrequencyMin
	}

	// Setup OSDB language
	if newConfig.OSDBAutoLanguage || newConfig.OSDBLanguage == "" {
		newConfig.OSDBLanguage = newConfig.Language
	}

	// Collect proxy settings
	if newConfig.ProxyEnabled && newConfig.ProxyHost != "" {
		newConfig.ProxyURL = proxyURL(&newConfig)
	}
	// Do not download torrent's data through Antizapret proxy
	if newConfig.AntizapretEnabled {
		newConfig.ProxyUseDownload = false
	}

	// Reading Kodi's advancedsettings file for MemorySize variable to avoid waiting for playback
	// after Elementum's buffer is finished.
	newConfig.KodiBufferSize = getKodiBufferSize(pathHost)
	if Args.ConfigPath != "" {
		newConfig.KodiBufferSize = configBundle.KodiBufferSize
	}
	if newConfig.AutoKodiBufferSize && newConfig.KodiBufferSize > newConfig.BufferSize {
		newConfig.BufferSize = newConfig.KodiBufferSize
		log.Debugf("Adjusting buffer size according to Kodi advancedsettings.xml configuration to %s", humanize.Bytes(uint64(newConfig.BufferSize)))
	}
	if newConfig.EndBufferSize < defaultEndBufferSize {
		newConfig.EndBufferSize = defaultEndBufferSize
	}

	// Read Strm Language settings and cut-off ISO value
	if strings.Contains(newConfig.StrmLanguage, " | ") {
		tokens := strings.Split(newConfig.StrmLanguage, " | ")
		if strings.Contains(strings.ToLower(newConfig.StrmLanguage), "original") {
			newConfig.StrmLanguage = ""
		} else if len(tokens) == 2 {
			newConfig.StrmLanguage = tokens[1]
		} else {
			newConfig.StrmLanguage = newConfig.Language
		}
	} else {
		if !strings.Contains(strings.ToLower(newConfig.StrmLanguage), "original") {
			newConfig.StrmLanguage = newConfig.Language
		} else {
			newConfig.StrmLanguage = ""
		}
	}

	if newConfig.SessionSave == 0 {
		newConfig.SessionSave = 10
	}

	if newConfig.DiskCacheSize == 0 {
		newConfig.DiskCacheSize = defaultDiskCacheSize
	}

	if newConfig.AutoYesEnabled {
		xbmc.DialogAutoclose = newConfig.AutoYesTimeout
	} else {
		xbmc.DialogAutoclose = 1200
	}

	lock.Lock()
	config = &newConfig
	lock.Unlock()
	setRawSettings(settings, true)

	// Replacing passwords with asterisks
	configOutput := litter.Sdump(&newConfig)
	configOutput = maskSecrets(configOutput)

	log.Infof("Using configuration: %s", configOutput)

	return &newConfig, nil
}

var (
	tempCleaned bool // guarded by isUpdating
	tempFileRe  = regexp.MustCompile(`^[0-9a-fA-F]{40}(-[0-9a-f]{8})?\.torrent`)
)

// cleanTemp removes what the last run left, once: later the torrents of open search results are there. A folder the user
// chose can hold anything, like /tmp, so only our files go there.
func cleanTemp(dir string) {
	if tempCleaned {
		return
	}
	tempCleaned = true
	if Args.TempPath == "" && filepath.Base(dir) == "elementum" { // our own one, in Kodi's or the system's temp folder
		os.RemoveAll(dir)
		return
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if tempFileRe.MatchString(e.Name()) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// AddonIcon ...
func AddonIcon() string {
	return Get().Info.Icon
}

// AddonResource returns a special:// path, so each Kodi client resolves it in its own install, not the daemon machine's path
func AddonResource(args ...string) string {
	return "special://home/addons/" + Get().Info.ID + "/resources/" + strings.Join(args, "/")
}

// TranslatePath ...
func TranslatePath(xbmcHost *xbmc.XBMCHost, path string) string {
	_, local := translatePath(xbmcHost, path)
	return local
}

// translatePath returns the directory as Kodi sees it and as this process can open it.
// They differ only under WSL, where Kodi reports a Windows path.
func translatePath(xbmcHost *xbmc.XBMCHost, path string) (kodi, local string) {
	if xbmcHost == nil {
		// Kodi translates an unset folder to ".", which the "not set" checks test for
		path = filepath.Clean(path)
		return path, path
	}

	// Special case for temporary path in Kodi
	if strings.HasPrefix(path, "special://temp/") {
		dir := strings.Replace(path, "special://temp/", "", 1)
		kodiDir := WindowsToWSLPath(xbmcHost.TranslatePath("special://temp"))
		pathDir := filepath.Join(kodiDir, dir)

		if util.PathExists(pathDir) {
			return pathDir, pathDir
		}
		if err := os.MkdirAll(pathDir, 0777); err != nil {
			log.Errorf("Could not create temporary directory: %#v", err)
			return path, path
		}

		return pathDir, pathDir
	}

	// Do not translate nfs/smb path
	// if strings.HasPrefix(path, "nfs:") || strings.HasPrefix(path, "smb:") {
	// 	if !strings.HasSuffix(path, "/") {
	// 		path += "/"
	// 	}
	// 	return path
	// }
	return splitKodiDir(xbmcHost.TranslatePath(path), osExists)
}

func osExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// splitKodiDir converts Kodi's answer before filepath.Dir (which does not understand
// `D:\` on Linux and returns "."), and keeps the Windows dir as the key Kodi understands.
func splitKodiDir(raw string, exists func(string) bool) (kodi, local string) {
	w := windowsToWSLPath(raw, exists)
	local = filepath.Dir(w)
	if w == raw {
		return local, local
	}
	return strings.TrimRight(raw, `\/`), local
}

func findExistingPath(paths []string, addon string) string {
	// We add plugin folder to avoid getting dummy path, we should take care only for real folder
	for _, v := range paths {
		p := filepath.Join(v, addon)
		if _, err := os.Stat(p); err != nil {
			continue
		}

		return v
	}

	return ""
}

func getKodiBufferSize(xbmcHost *xbmc.XBMCHost) int {
	if xbmcHost == nil {
		return 0
	}

	xmlFile, err := os.Open(filepath.Join(WindowsToWSLPath(xbmcHost.TranslatePath("special://userdata")), "advancedsettings.xml"))
	if err != nil {
		return 0
	}

	defer xmlFile.Close()

	b, _ := io.ReadAll(xmlFile)

	var as *xbmc.AdvancedSettings
	if err = xml.Unmarshal(b, &as); err != nil || as == nil {
		return 0
	}

	if as.Cache.MemorySizeLegacy > 0 {
		return as.Cache.MemorySizeLegacy
	} else if as.Cache.MemorySize > 0 {
		return as.Cache.MemorySize
	}

	return 0
}

// proxyURL is the address of the user's proxy. Its login and password can have any characters.
func proxyURL(c *Configuration) string {
	host := strings.Trim(c.ProxyHost, "[]") // of an IPv6 address
	u := url.URL{Scheme: proxyTypes[min(max(c.ProxyType, 0), len(proxyTypes)-1)], Host: net.JoinHostPort(host, strconv.Itoa(c.ProxyPort))}
	if c.ProxyLogin != "" || c.ProxyPassword != "" {
		u.User = url.UserPassword(c.ProxyLogin, c.ProxyPassword)
	}
	return u.String()
}

// openLogFile puts the log in the chosen folder, or in the profile without one: there it stays when a container is recreated.
func openLogFile(pathHost *xbmc.XBMCHost, settings XbmcSettings, profile string) {
	if Args.LogPath != "" {
		return // open since the start
	}
	fallback := filepath.Join(profile, "logs")
	dir, _ := settings["logs_path"].(string) // older add-ons and settings files do not have it
	if dir != "" {
		dir = WindowsToWSLPath(TranslatePath(pathHost, dir))
	}
	// "/" is what resetting a path stores; a network or special:// path that Kodi did not translate is not absolute
	if dir == "/" || !filepath.IsAbs(dir) {
		dir = fallback
	}
	err := LogFile.Open(filepath.Join(dir, "elementum.log"), 2)
	if err != nil && dir != fallback {
		log.Warningf("Could not write the log to %s, using %s: %s", dir, fallback, err)
		err = LogFile.Open(filepath.Join(fallback, "elementum.log"), 2)
	}
	if err != nil {
		log.Warningf("Could not write the log to a file: %s", err)
		return
	}
	log.Infof("Using log file: %s", LogFile.Path())
}

func updateLoggingLevel(level int) {
	if level == 0 {
		logging.SetLevel(logging.CRITICAL, "")
	} else if level == 1 {
		logging.SetLevel(logging.ERROR, "")
	} else if level == 2 {
		logging.SetLevel(logging.INFO, "")
	} else if level == 3 {
		logging.SetLevel(logging.DEBUG, "")
	}

}

// trackerProvider falls back to Trakt when the add-on has no tracker_provider setting yet, to keep existing Trakt users working.
func trackerProvider(settings *XbmcSettings) string {
	if _, ok := (*settings)["tracker_provider"]; !ok {
		return "trakt"
	}
	if i := settings.ToInt("tracker_provider"); i >= 0 && i < len(TrackerProviders) {
		return TrackerProviders[i]
	}
	return "none"
}

func (s *XbmcSettings) ToString(key string) (ret string) {
	if _, ok := (*s)[key]; !ok {
		log.Errorf("Setting '%s' not found!", key)
		return ""
	}

	var err error
	if ret, err = cast.ToStringE((*s)[key]); err != nil {
		log.Errorf("Error casting property '%s' with value '%s' to 'string': %s", key, (*s)[key], err)
	}
	return
}

func (s *XbmcSettings) ToInt(key string) (ret int) {
	if _, ok := (*s)[key]; !ok {
		log.Errorf("Setting '%s' not found!", key)
		return 0
	}

	var err error
	if ret, err = cast.ToIntE((*s)[key]); err != nil {
		log.Errorf("Error casting property '%s' with value '%s' to 'int': %s", key, (*s)[key], err)
	}
	return
}

func (s *XbmcSettings) ToInt64(key string) (ret int64) {
	if _, ok := (*s)[key]; !ok {
		log.Errorf("Setting '%s' not found!", key)
		return 0
	}

	var err error
	if ret, err = cast.ToInt64E((*s)[key]); err != nil {
		log.Errorf("Error casting property '%s' with value '%s' to 'int64': %s", key, (*s)[key], err)
	}
	return
}

func (s *XbmcSettings) ToBool(key string) (ret bool) {
	if _, ok := (*s)[key]; !ok {
		log.Errorf("Setting '%s' not found!", key)
		return false
	}

	var err error
	if ret, err = cast.ToBoolE((*s)[key]); err != nil {
		log.Errorf("Error casting property '%s' with value '%s' to 'bool': %s", key, (*s)[key], err)
	}
	return
}

func exportConfig(path string, bundle *ConfigBundle) (err error) {
	log.Infof("Exporting active configuration to a file at: %s", path)
	format := detectConfigFormat(path)
	if format == "" {
		return fmt.Errorf("Configuration file %s is not of Yaml or Json format", path)
	}

	out := *bundle
	out.Version = SettingsFileVersion

	var content []byte
	if format == JSONConfigFormat {
		content, err = json.MarshalIndent(out, "", "    ")
	} else if format == YamlConfigFormat {
		content, err = yaml.Marshal(out)
	}

	if err != nil {
		return err
	}

	return util.ReplaceFile(path, content, 0600, true)
}

func importConfig(path string) (*ConfigBundle, error) {
	log.Infof("Importing configuration from a file at: %s", path)
	format := detectConfigFormat(path)
	if format == "" {
		return nil, fmt.Errorf("Configuration file %s is not of Yaml or Json format", path)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	bundle := ConfigBundle{}
	if format == JSONConfigFormat {
		err = json.Unmarshal(content, &bundle)
	} else if format == YamlConfigFormat {
		err = yaml.Unmarshal(content, &bundle)
	}

	if err != nil {
		return nil, err
	}
	if err := validateBundle(&bundle); err != nil {
		return nil, fmt.Errorf("invalid configuration file %s: %w", path, err)
	}
	return &bundle, nil
}

func detectConfigFormat(path string) ConfigFormat {
	path = strings.ToLower(path)

	if strings.HasSuffix(path, ".json") {
		return JSONConfigFormat
	} else if strings.HasSuffix(path, ".yaml") || strings.HasSuffix(path, ".yml") {
		return YamlConfigFormat
	}

	return ""
}

func fetchConfiguration(xbmcHost *xbmc.XBMCHost) (*ConfigBundle, error) {
	// Read configuration from config file
	if Args.ConfigPath != "" {
		return loadSettingsFile(Args.ConfigPath)
	}

	if xbmcHost == nil {
		return nil, fmt.Errorf("Could not get addon information from Kodi due to missing connection to Kodi")
	}

	info := xbmcHost.GetAddonInfo()
	if info == nil || info.ID == "" {
		log.Warningf("Can't continue because addon info is empty")
		settingsWarning = "LOCALIZE[30113]"
		return nil, fmt.Errorf("Could not get addon information from Kodi")
	}

	info.Path = xbmcHost.TranslatePath(info.Path)
	info.Profile = xbmcHost.TranslatePath(info.Profile)
	info.Home = xbmcHost.TranslatePath(info.Home)
	info.Xbmc = xbmcHost.TranslatePath(info.Xbmc)
	info.TempPath = filepath.Join(WindowsToWSLPath(xbmcHost.TranslatePath("special://temp")), "elementum")

	platform := xbmcHost.GetPlatform()

	// Read configuration from Kodi
	xbmcSettings := xbmcHost.GetAllSettings()
	settings := XbmcSettings{}
	for _, setting := range xbmcSettings {
		settings[setting.Key] = castDefault(setting.Type, setting.Option, setting.Value)
	}

	language, secondLanguage := getLanguages(xbmcHost, settings)

	return &ConfigBundle{
		Info:              info,
		Platform:          platform,
		Settings:          settings,
		Language:          language,
		SecondLanguage:    secondLanguage,
		InterfaceLanguage: cmp.Or(xbmcHost.GetLanguage(xbmc.Iso639_1, true), xbmcHost.GetLanguageISO639_1()),
		Region:            xbmcHost.GetRegion(),
	}, nil
}

func getLanguages(xbmcHost *xbmc.XBMCHost, settings XbmcSettings) (language string, secondLanguage string) {
	languageSetttings := settings.ToString("language")
	secondLanguageSettings := settings.ToString("second_language")

	// Define main language
	if languageSetttings == "" || !strings.Contains(languageSetttings, " | ") {
		language = xbmcHost.GetLanguageISO639_1()
	} else {
		language = strings.Split(languageSetttings, " | ")[1]
	}

	// Define second language
	if secondLanguageSettings == "" || !strings.Contains(secondLanguageSettings, " | ") {
		secondLanguage = "en"
	} else {
		secondLanguage = strings.Split(secondLanguageSettings, " | ")[1]
	}

	// They should not be the same
	if strings.HasPrefix(language, secondLanguage) || strings.HasPrefix(secondLanguage, language) {
		secondLanguage = ""
	}

	return
}

func GetStrmLanguage() string {
	c := Get()
	if c.StrmLanguage != "" {
		return c.StrmLanguage
	}

	return c.Language
}

// libraryIsReadOnly asks Kodi as before. With no Kodi at all in file mode there is nobody else filling a library,
// so Elementum's own library files are writable (in Kodi mode a nil host stays read-only, as it always was).
func libraryIsReadOnly(xbmcHost *xbmc.XBMCHost, libraryPath string) bool {
	if xbmcHost == nil && Args.ConfigPath != "" {
		return false
	}
	return isLibraryReadOnly(xbmcHost, libraryPath)
}

// isLibraryReadOnly is checking whether we run on a Kodi that has no file sources, but having something in a library.
// That would mean we are not on the master device and should not write library files and run Kodi sync on this host.
func isLibraryReadOnly(xbmcHost *xbmc.XBMCHost, libraryPath string) bool {
	if xbmcHost == nil {
		return true
	}

	sources, err := xbmcHost.FilesGetSources()
	if err != nil {
		log.Warningf("Could not get Kodi video sources: %s", err)
	} else if len(sources.Sources) > 0 {
		return false
	}

	// Files.GetSources returns only sources.xml entries, but on Android content is often set directly on auto-detected drives,
	// so having library items under our own library path means this Kodi is the one that fills the library.
	if libraryPath != "" && libraryPath != "." {
		libraryKodiPath := util.GetKodiPath(libraryPath, &LibrarySubstitutions, xbmcHost.GetPlatform())
		if hasMovies, _ := xbmcHost.VideoLibraryHasMovies(libraryKodiPath); hasMovies {
			return false
		}
		if hasShows, _ := xbmcHost.VideoLibraryHasShows(libraryKodiPath); hasShows {
			return false
		}
	}

	hasMovies, _ := xbmcHost.VideoLibraryHasMovies("")
	hasShows, _ := xbmcHost.VideoLibraryHasShows("")

	// If library DOES NOT have sources but has something - then it means library is filled on another Kodi,
	// or outside of Kodi and we should not modify it
	return hasMovies || hasShows
}

// WindowsToWSLPath converts Windows path, like "C:\Kodi\", to WSL mount path "/mnt/c/Kodi/",
// for running Elementum in WSL with Kodi on Windows. Returns path unchanged if it is not available.
func WindowsToWSLPath(path string) string {
	return windowsToWSLPath(path, osExists)
}

func windowsToWSLPath(path string, exists func(string) bool) string {
	if runtime.GOOS != "linux" || len(path) < 3 || path[1] != ':' || (path[2] != '\\' && path[2] != '/') {
		return path
	}

	wslPath := "/mnt/" + strings.ToLower(path[:1]) + strings.ReplaceAll(path[2:], "\\", "/")
	if !exists(wslPath) {
		return path
	}

	log.Infof("Using WSL path %s for Windows path %s", wslPath, path)
	return wslPath
}

// providersSource reads providers_source; settings that do not have it yet mean 0 (auto), without the
// missing-setting warning.
func providersSource(settings XbmcSettings) int {
	if _, ok := settings["providers_source"]; !ok {
		return 0
	}
	return settings.ToInt("providers_source")
}

var wslDriveRe = regexp.MustCompile(`^/mnt/([a-zA-Z])(/.*)?$`)

// KodiPath returns a local file path as Kodi can open it: through the library substitutions, else, when
// Elementum runs in WSL next to a Kodi on Windows, as the Windows path of a /mnt/<drive>/ path. Elsewhere
// both see the same path.
func KodiPath(local string) string {
	if local == "" {
		return local
	}
	var platform *xbmc.Platform
	if c := Get(); c != nil {
		platform = c.Platform
	}
	if p := util.GetKodiPath(local, &LibrarySubstitutions, platform); p != local {
		return p
	}
	if runtime.GOOS != "linux" || platform == nil || !strings.EqualFold(platform.OS, "windows") {
		return local
	}
	return wslToWindowsPath(local)
}

// wslToWindowsPath is the reverse of windowsToWSLPath: "/mnt/c/Kodi/x.png" is "C:\Kodi\x.png".
func wslToWindowsPath(path string) string {
	m := wslDriveRe.FindStringSubmatch(path)
	if m == nil {
		return path
	}
	return strings.ToUpper(m[1]) + `:\` + strings.ReplaceAll(strings.TrimPrefix(m[2], "/"), "/", `\`)
}
