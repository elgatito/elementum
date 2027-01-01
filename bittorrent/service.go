package bittorrent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/anacrolix/sync"
	"github.com/cespare/xxhash/v2"
	"github.com/dustin/go-humanize"
	"github.com/gin-gonic/gin"
	natpmp "github.com/jackpal/go-nat-pmp"
	"github.com/radovskyb/watcher"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/zeebo/bencode"

	lt "github.com/ElementumOrg/libtorrent-go"

	"github.com/elgatito/elementum/broadcast"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/diskusage"
	"github.com/elgatito/elementum/proxy"
	"github.com/elgatito/elementum/tmdb"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/event"
	"github.com/elgatito/elementum/util/ident"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"
)

// goroutinesCloseTimeout is how long CloseSession waits for the service loops, a var so tests can shorten it
var goroutinesCloseTimeout = 15 * time.Second

type PortMapping struct {
	Gateway net.IP
	Client  *natpmp.Client
	Port    int
	// Request is the port asked for, 0 for any. Renewals repeat it: ProtonVPN takes another one for a new mapping.
	Request int
}

// Service ...
type Service struct {
	config *config.Configuration
	q      *Queue
	mu     sync.Mutex
	wg     sync.WaitGroup

	muRemove sync.Mutex // serialises find+delete+drop in RemoveTorrent

	Session       lt.SessionHandle
	SessionGlobal lt.Session
	PackSettings  lt.SettingsPack
	// muSession blocks session deletion while calls are running, use withSession()
	muSession sync.RWMutex
	// muSettings serializes PackSettings changes, settings_pack is not thread-safe, use applySettings()
	muSettings sync.Mutex

	// updatingInterfaces guards the listen state below
	updatingInterfaces sync.Mutex
	// listen_interfaces / outgoing_interfaces set last
	listenSettings   []string
	outgoingSettings []string
	// listenKey of the settings listenPort and the mappings are for
	listenKey string
	// listenPort is used where NAT-PMP maps no port, and asked from gateways first
	listenPort int
	// mappedPorts holds NAT-PMP mappings by local IP
	mappedPorts sync.Map

	players []*Player // the newest one is the last
	// dropping holds the torrents that are being removed from the session, by info hash
	dropping stdsync.Map
	// moving is set while a finished torrent is moved
	moving atomic.Bool
	// keepSeedsUntil is a Unix time, 0 when connections to seeds are closed as usual. Set with muSettings held
	keepSeedsUntil atomic.Int64
	// paused is set by Pause: asking libtorrent waits for its thread, and lists need it for each torrent
	paused atomic.Bool

	UserAgent   string
	PeerID      string
	ListenIP    string
	ListenIPv6  string
	ListenPort  int
	DisableIPv6 bool

	dialogProgressBG ui.ProgressHandle

	alertsBroadcaster *broadcast.Broadcaster[*Alert]
	Closer            event.Event
	reconfiguring     stdsync.Mutex // serializes Reconfigure
	torrentsLoaded    atomic.Bool
	CloserNotifier    event.Event
	isShutdown        bool
}

type activeTorrent struct {
	torrentName  string
	downloadRate float64
	uploadRate   float64
	progress     int
}

// NewService ...
func NewService() *Service {
	now := time.Now()
	defer func() {
		log.Infof("Service started in %s", time.Since(now))
	}()

	s := &Service{
		config: config.Get(),

		alertsBroadcaster: broadcast.New[*Alert](),
	}

	s.q = NewQueue(s)

	proxy.Reload()
	s.configure()
	if s.Session == nil || s.Session.Swigcptr() == 0 {
		log.Error("Could not start Session")
		return s
	}

	s.wg.Add(5)
	go s.onAlertsConsumer()
	go s.logAlerts()

	go s.startServices()

	go s.watchConfig()
	go s.onSaveResumeDataConsumer()
	go s.onSaveResumeDataWriter()
	go s.networkRefresh()

	go tmdb.CheckAPIKey()

	go func() {
		UpdateDefaultTrackers()
		s.loadTorrentFiles()
		s.torrentsLoaded.Store(true)
	}()
	go s.onDownloadProgress()

	s.wg.Add(2)
	go s.updateStatusLoop()
	go s.prioritizeLoop()

	return s
}

// Close ...
func (s *Service) Close(isShutdown bool) {
	now := time.Now()
	defer func() {
		log.Infof("Closed service in %s", time.Since(now))
	}()

	s.isShutdown = isShutdown
	s.Closer.Set()

	log.Info("Stopping Libtorrent Services...")
	s.stopServices()
	// Gracefully clean all the port mappings
	s.deletePortMappings()

	log.Info("Stopping Libtorrent session...")
	s.CloseSession()

	s.CloserNotifier.Set()
}

// CloseSession tries to close libtorrent session with a timeout,
// because it takes too much to close and Kodi hangs.
func (s *Service) CloseSession() {
	log.Infof("Waiting for completion of all goroutines")
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(goroutinesCloseTimeout):
		// A loop stuck in a call to Kodi that never answers must not keep the daemon from exiting and being restarted
		log.Warningf("Not all goroutines finished in %s, closing session anyway", goroutinesCloseTimeout)
	}

	now := time.Now()
	defer func() {
		log.Infof("Closed session in %s", time.Since(now))
	}()

	// Wait for running session calls and refuse new ones
	s.muSession.Lock()
	session := s.SessionGlobal
	s.Session, s.SessionGlobal = nil, nil
	s.muSession.Unlock()

	// Deleting the session frees all torrents, so wait for running handle calls and block new ones
	for _, t := range s.q.All() {
		t.Closer.Set()
		t.muHandle.Lock()
		t.muHandle.Unlock()
	}

	log.Info("Closing Session")
	if session != nil {
		session.Abort()

		if err := lt.DeleteSession(session); err != nil {
			log.Errorf("Could not delete libtorrent session: %s", err)
		}
	}
}

// withSession runs f with the session handle only while the session is alive.
// f must not call withSession again: a nested RLock deadlocks once CloseSession() is waiting.
func (s *Service) withSession(f func(session lt.SessionHandle)) (ok bool) {
	s.muSession.RLock()
	defer s.muSession.RUnlock()

	if s.Session == nil || s.Session.Swigcptr() == 0 {
		return false
	}

	// libtorrent exceptions are turned into Go panics by SWIG
	defer func() {
		if r := recover(); r != nil {
			log.Errorf("Recovered libtorrent session call: %v", r)
			ok = false
		}
	}()

	f(s.Session)
	return true
}

// applySettings changes shared settings pack with f and applies it to the session
func (s *Service) applySettings(f func(settings lt.SettingsPack)) {
	s.muSettings.Lock()
	defer s.muSettings.Unlock()

	if s.PackSettings == nil {
		return
	}

	f(s.PackSettings)
	s.withSession(func(session lt.SessionHandle) {
		session.ApplySettings(s.PackSettings)
	})
}

// GetSettingStr returns a string setting from the shared settings pack
func (s *Service) GetSettingStr(name string) (ret string) {
	s.muSettings.Lock()
	defer s.muSettings.Unlock()

	if s.PackSettings != nil {
		ret = s.PackSettings.GetStr(name)
	}
	return
}

// IsPaused returns whether the whole session is paused
func (s *Service) IsPaused() bool { return s.paused.Load() }

// Pause pauses the whole session
func (s *Service) Pause() {
	s.withSession(func(session lt.SessionHandle) {
		session.Pause()
		s.paused.Store(true)
	})
}

// Resume resumes the whole session
func (s *Service) Resume() {
	s.withSession(func(session lt.SessionHandle) {
		session.Resume()
		s.paused.Store(false)
	})
}

// Reconfigure fired every time addon configuration has changed
// and Kodi sent a notification about that.
// Should reassemble Service configuration and restart everything.
// For non-memory storage it should also load old torrent files.
func (s *Service) Reconfigure() {
	s.reconfiguring.Lock()
	defer s.reconfiguring.Unlock()

	s.stopServices()

	config.Reload()
	proxy.Reload()
	UpdateDefaultTrackers()

	s.config = config.Get()
	s.configure()
	// The folder that a torrent could not be moved to may be right now
	for _, t := range s.q.All() {
		t.moveFailed.Store(false)
	}
	// Maps ports for changed settings or new local IPs, the mapped ones stay
	go s.updateInterfaces(true)

	s.startServices()

	// After re-configure check Trakt authorization
	if config.Get().TraktToken != "" && !config.Get().TraktAuthorized {
		trakt.GetLastActivities()
	}
}

// configure builds the settings and applies them, creating the session on the first call
func (s *Service) configure() {
	// configure replaces session and settings, so it must not overlap with interface updates
	s.updatingInterfaces.Lock()
	defer s.updatingInterfaces.Unlock()

	log.Info("Configuring client...")

	if _, err := os.Stat(s.config.TorrentsPath); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(s.config.TorrentsPath, 0755); err != nil {
			log.Error("Unable to create Torrents folder")
		}
	}

	// Start from defaults, so settings removed from config are reset on reload
	settings := lt.DefaultSettings()

	log.Info("Applying session settings...")

	s.PeerID, s.UserAgent = ident.GetUserAndPeer()
	log.Infof("UserAgent: %s, PeerID: %s", s.UserAgent, s.PeerID)
	settings.SetStr("user_agent", s.UserAgent)
	settings.SetStr("peer_fingerprint", s.PeerID)

	// Bools
	settings.SetBool("announce_to_all_tiers", true)
	settings.SetBool("announce_to_all_trackers", true)
	settings.SetBool("apply_ip_filter_to_trackers", false)
	settings.SetBool("no_atime_storage", true)
	settings.SetBool("no_connect_privileged_ports", false)
	settings.SetBool("prioritize_partial_pieces", false)
	settings.SetBool("rate_limit_ip_overhead", false)
	settings.SetBool("smooth_connects", false)
	settings.SetBool("strict_end_game_mode", true)
	settings.SetBool("upnp_ignore_nonrouters", true)
	settings.SetBool("use_dht_as_fallback", false)
	settings.SetBool("use_parole_mode", true)

	// Enable TCP and uTP in case if they were disabled and then enabled again without restarting Kodi
	settings.SetBool("enable_outgoing_tcp", true)
	settings.SetBool("enable_incoming_tcp", true)
	settings.SetBool("enable_outgoing_utp", true)
	settings.SetBool("enable_incoming_utp", true)

	// Disabling services, as they are enabled by default in libtorrent
	settings.SetBool("enable_upnp", false)
	settings.SetBool("enable_natpmp", false)
	settings.SetBool("enable_lsd", false)
	settings.SetBool("enable_dht", false)

	// settings.SetInt("peer_tos", ipToSLowCost)
	// settings.SetInt("torrent_connect_boost", 20)
	// settings.SetInt("torrent_connect_boost", 100)
	// settings.SetInt("torrent_connect_boost", 0)
	settings.SetInt("aio_threads", runtime.NumCPU()*4)
	settings.SetInt("cache_size", -1)
	settings.SetInt("mixed_mode_algorithm", int(lt.SettingsPackPreferTcp))

	// Intervals and Timeouts
	settings.SetInt("auto_scrape_interval", 1200)
	settings.SetInt("auto_scrape_min_interval", 900)
	settings.SetInt("min_announce_interval", 30)
	settings.SetInt("dht_announce_interval", 60)
	// settings.SetInt("peer_connect_timeout", 5)
	// settings.SetInt("request_timeout", 2)
	settings.SetInt("stop_tracker_timeout", 1)

	// Ratios
	settings.SetInt("seed_time_limit", 0)
	settings.SetInt("seed_time_ratio_limit", 0)
	settings.SetInt("share_ratio_limit", 0)

	// Algorithms
	settings.SetInt("choking_algorithm", int(lt.SettingsPackFixedSlotsChoker))
	settings.SetInt("seed_choking_algorithm", int(lt.SettingsPackFastestUpload))

	// Sizes
	settings.SetInt("request_queue_time", 2)
	settings.SetInt("max_out_request_queue", 5000)
	settings.SetInt("max_allowed_in_request_queue", 5000)
	// settings.SetInt("max_out_request_queue", 60000)
	// settings.SetInt("max_allowed_in_request_queue", 25000)
	// settings.SetInt("listen_queue_size", 2000)
	// settings.SetInt("unchoke_slots_limit", 20)
	settings.SetInt("max_peerlist_size", 50000)
	settings.SetInt("dht_upload_rate_limit", 50000)
	settings.SetInt("max_pex_peers", 200)
	settings.SetInt("max_suggest_pieces", 50)
	settings.SetInt("whole_pieces_threshold", 10)
	// settings.SetInt("aio_threads", 8)

	settings.SetInt("send_buffer_low_watermark", 10*1024)
	settings.SetInt("send_buffer_watermark", 500*1024)
	settings.SetInt("send_buffer_watermark_factor", 50)

	settings.SetInt("download_rate_limit", 0)
	settings.SetInt("upload_rate_limit", 0)

	// For Android external storage / OS-mounted NAS setups
	if s.config.TunedStorage && !s.IsMemoryStorage() {
		settings.SetBool("use_read_cache", true)
		settings.SetBool("coalesce_reads", true)
		settings.SetBool("coalesce_writes", true)
		settings.SetInt("max_queued_disk_bytes", s.config.DiskCacheSize)
	}

	if s.config.ConnectionsLimit > 0 {
		settings.SetInt("connections_limit", s.config.ConnectionsLimit)
	} else {
		settings.SetInt("connections_limit", getPlatformSpecificConnectionLimit())
	}

	if s.config.ConnTrackerLimitAuto || s.config.ConnTrackerLimit == 0 {
		settings.SetInt("connection_speed", 250)
	} else {
		settings.SetInt("connection_speed", s.config.ConnTrackerLimit)
	}

	if !s.config.LimitAfterBuffering {
		if s.config.DownloadRateLimit > 0 {
			log.Infof("Rate limiting download to %s", humanize.Bytes(uint64(s.config.DownloadRateLimit)))
			settings.SetInt("download_rate_limit", s.config.DownloadRateLimit)
		}
		if s.config.UploadRateLimit > 0 {
			log.Infof("Rate limiting upload to %s", humanize.Bytes(uint64(s.config.UploadRateLimit)))
			// With an upload limit, unchoke only as many peers as the upload rate serves well (libtorrent 1.2 dropped bittyrant)
			settings.SetInt("upload_rate_limit", s.config.UploadRateLimit)
			settings.SetInt("choking_algorithm", int(lt.SettingsPackRateBasedChoker))
		}
	}

	// TODO: Enable when it's working!
	// if s.config.DisableUpload {
	// 	s.Session.AddUploadExtension()
	// }

	if !s.config.SeedForever {
		if s.config.ShareRatioLimit > 0 {
			settings.SetInt("share_ratio_limit", s.config.ShareRatioLimit)
		}
		if s.config.SeedTimeRatioLimit > 0 {
			settings.SetInt("seed_time_ratio_limit", s.config.SeedTimeRatioLimit)
		}
		if s.config.SeedTimeLimit > 0 {
			settings.SetInt("seed_time_limit", s.config.SeedTimeLimit)
		}
	}

	log.Info("Applying encryption settings...")
	settings.SetInt("allowed_enc_level", int(lt.SettingsPackPeRc4))
	settings.SetBool("prefer_rc4", true)

	if s.config.EncryptionPolicy > 0 {
		policy := int(lt.SettingsPackPeDisabled)
		level := int(lt.SettingsPackPeBoth)
		preferRc4 := false

		if s.config.EncryptionPolicy == 2 {
			policy = int(lt.SettingsPackPeForced)
			level = int(lt.SettingsPackPeRc4)
			preferRc4 = true
		}

		settings.SetInt("out_enc_policy", policy)
		settings.SetInt("in_enc_policy", policy)
		settings.SetInt("allowed_enc_level", level)
		settings.SetBool("prefer_rc4", preferRc4)
	}

	settings.SetInt("proxy_type", ProxyTypeNone)
	setTrackerValidation(settings, s.config.ValidateHTTPSTrackers)

	if s.config.ProxyEnabled && s.config.ProxyHost != "" {
		log.Info("Applying proxy settings...")
		if s.config.ProxyType == 0 {
			settings.SetInt("proxy_type", ProxyTypeSocks4)
		} else if s.config.ProxyType == 1 {
			settings.SetInt("proxy_type", ProxyTypeSocks5)
			if s.config.ProxyLogin != "" || s.config.ProxyPassword != "" {
				settings.SetInt("proxy_type", ProxyTypeSocks5Password)
			}
		} else if s.config.ProxyType == 2 {
			settings.SetInt("proxy_type", ProxyTypeSocksHTTP)
			if s.config.ProxyLogin != "" || s.config.ProxyPassword != "" {
				settings.SetInt("proxy_type", ProxyTypeSocksHTTPPassword)
			}
		} else if s.config.ProxyType == 3 {
			settings.SetInt("proxy_type", ProxyTypeI2PSAM)
			settings.SetInt("i2p_port", s.config.ProxyPort)
			settings.SetStr("i2p_hostname", s.config.ProxyHost)
			settings.SetBool("allow_i2p_mixed", true)
		}

		settings.SetInt("proxy_port", s.config.ProxyPort)
		settings.SetStr("proxy_hostname", s.config.ProxyHost)
		settings.SetStr("proxy_username", s.config.ProxyLogin)
		settings.SetStr("proxy_password", s.config.ProxyPassword)

		// Proxy files downloads
		settings.SetBool("proxy_peer_connections", config.Get().ProxyUseDownload)
		settings.SetBool("proxy_hostnames", config.Get().ProxyUseDownload)

		// Proxy Tracker connections
		settings.SetBool("proxy_tracker_connections", config.Get().ProxyUseTracker)

		// ensure no leakage, this may break download: libtorrent 1.2 always uses the proxy (force_proxy is gone),
		// what is left of force_proxy is to not announce us outside of it (startServices does not start them either)
		if s.proxyForced() {
			settings.SetBool("enable_lsd", false)
			settings.SetBool("enable_upnp", false)
			settings.SetBool("enable_natpmp", false)
		}
	}

	// Set alert_mask here so it also applies on reconfigure...
	settings.SetInt("alert_mask", int(
		lt.AlertStatusNotification|
			lt.AlertStorageNotification|
			lt.AlertErrorNotification|
			lt.AlertPerformanceWarning|
			lt.AlertTrackerNotification))

	if s.config.UseLibtorrentLogging {
		settings.SetInt("alert_mask", int(lt.AlertAllCategories))
		settings.SetInt("alert_queue_size", 2500)
	}

	log.Infof("DownloadStorage: %s", config.Storages[s.config.DownloadStorage])
	if s.IsMemoryStorage() {
		needSize := s.config.BufferSize + int(s.config.EndBufferSize) + 8*1024*1024

		if config.Get().MemorySize < needSize {
			log.Noticef("Raising memory size (%d) to fit all the buffer (%d)", config.Get().MemorySize, needSize)
			config.Update(func(c *config.Configuration) { c.MemorySize = needSize })
		}

		// Set Memory storage specific settings
		settings.SetInt("share_ratio_limit", 0)
		settings.SetInt("seed_time_ratio_limit", 0)
		settings.SetInt("seed_time_limit", 0)

		settings.SetInt("active_downloads", -1)
		settings.SetInt("active_seeds", -1)
		settings.SetInt("active_limit", -1)
		settings.SetInt("active_tracker_limit", -1)
		settings.SetInt("active_dht_limit", -1)
		settings.SetInt("active_lsd_limit", -1)
		// settings.SetInt("read_cache_line_size", 0)
		// settings.SetInt("unchoke_slots_limit", 0)

		// settings.SetInt("request_timeout", 10)
		// settings.SetInt("peer_connect_timeout", 10)

		settings.SetInt("max_out_request_queue", 100000)
		settings.SetInt("max_allowed_in_request_queue", 100000)

		// settings.SetInt("initial_picker_threshold", 20)
		// settings.SetInt("share_mode_target", 1)
		settings.SetBool("use_read_cache", false)
		settings.SetBool("auto_sequential", false)

		// settings.SetInt("tick_interval", 300)
		// settings.SetBool("strict_end_game_mode", false)

		// settings.SetInt("disk_io_write_mode", 2)
		// settings.SetInt("disk_io_read_mode", 2)

		// Adjust timeouts to avoid disconnect due to idling connections
		settings.SetInt("inactivity_timeout", 60*30)
		settings.SetInt("peer_timeout", 60*10)
		settings.SetInt("min_reconnect_time", 20)
	}

	// Known ports and mappings, without NAT-PMP requests: the same values as before do not reopen the sockets
	var errInterface error
	if s.listenSettings, s.outgoingSettings, errInterface = s.availableInterfaces(false, false); errInterface != nil {
		log.Errorf(noInterface, errInterface)
	}
	setInterfaceSettings(settings, s.listenSettings, s.outgoingSettings)

	// Profile settings go on top of the ones above
	if config.Get().LibtorrentProfile == profileMinMemory {
		log.Info("Setting Libtorrent profile settings to MinimalMemory")
		profile := lt.MinMemoryUsage()
		settings.Merge(profile)
		lt.DeleteSettingsPack(profile)
	} else if config.Get().LibtorrentProfile == profileHighSpeed {
		log.Info("Setting Libtorrent profile settings to HighSpeed")
		profile := lt.HighPerformanceSeed()
		settings.Merge(profile)
		lt.DeleteSettingsPack(profile)
	}

	// After the profile, which has other values for some
	if s.IsMemoryStorage() {
		setMemoryStorageSettings(settings)
	}

	if !s.setSessionSettings(settings) {
		return
	}

	if !s.config.LimitAfterBuffering {
		s.RestoreLimits()
	}

	s.applyCustomSettings()
}

// setMemoryStorageSettings sets what a playback from memory hangs without, as memory drops pieces that are needed again.
func setMemoryStorageSettings(settings lt.SettingsPack) {
	settings.SetBool("close_redundant_connections", false)
	// Seeds close the connection once they were told of each piece. Pieces that memory had no more room for are still
	// needed then: the end of a video, which is loaded first, or what a seek goes back to.
	settings.SetBool("send_redundant_have", false)
	// In blocks of 16 KB. With 0 libtorrent stops reading from a peer after almost each block until all are written, and
	// over uTP the peer often sends nothing for 10-20 seconds after such a stop.
	settings.SetInt("cache_size", 256)
}

// keepSeedsDuration is the time a new torrent may need to get its metadata and for the user to choose a file
const keepSeedsDuration = 3 * time.Minute

// keepSeeds stops libtorrent from closing connections to seeds for a while. No file of a new torrent is selected at first, so
// it counts as finished and does not need them. The one a magnet got its metadata from would be connected again after a minute.
func (s *Service) keepSeeds() {
	s.applySettings(func(settings lt.SettingsPack) {
		s.keepSeedsUntil.Store(time.Now().Add(keepSeedsDuration).Unix())
		settings.SetBool("close_redundant_connections", false)
	})
}

// stopKeepingSeeds ends keepSeeds when its time is up. Seeds of finished torrents would only take up connections.
func (s *Service) stopKeepingSeeds(now time.Time) {
	until := s.keepSeedsUntil.Load()
	if until == 0 || now.Unix() < until {
		return
	}
	s.applySettings(func(settings lt.SettingsPack) {
		if s.keepSeedsUntil.CompareAndSwap(until, 0) {
			settings.SetBool("close_redundant_connections", !s.IsMemoryStorage())
		}
	})
}

// setSessionSettings replaces settings pack and creates the session on first call.
// On reload settings are applied to the existing session, a new one would orphan active torrents.
func (s *Service) setSessionSettings(settings lt.SettingsPack) bool {
	s.muSettings.Lock()
	defer s.muSettings.Unlock()
	s.muSession.Lock()
	defer s.muSession.Unlock()

	// Config watcher can fire after CloseSession(), do not create a new session then
	if s.Closer.IsSet() {
		lt.DeleteSettingsPack(settings)
		return false
	}

	if old := s.PackSettings; old != nil {
		defer lt.DeleteSettingsPack(old)
	}
	disableDeniedNotifier(settings)
	s.PackSettings = settings

	if s.SessionGlobal != nil {
		s.Session.ApplySettings(settings)
		return true
	}

	var err error
	s.SessionGlobal, err = lt.NewSession(settings, lt.WrappedSessionHandleAddDefaultPlugins)
	if err != nil {
		log.Errorf("Could not create libtorrent session: %s", err)
		return false
	}

	s.Session, err = s.SessionGlobal.GetHandle()
	if err != nil {
		log.Errorf("Could not create libtorrent session handle: %s", err)
		return false
	}

	return true
}

func (s *Service) startServices() {
	s.applySettings(func(settings lt.SettingsPack) {
		if s.config.DisableTCP {
			log.Info("Disabling TCP...")
			settings.SetBool("enable_outgoing_tcp", false)
			settings.SetBool("enable_incoming_tcp", false)
		}
		if s.config.DisableUTP {
			log.Info("Disabling UTP...")
			settings.SetBool("enable_outgoing_utp", false)
			settings.SetBool("enable_incoming_utp", false)
		}

		if !s.config.DisableLSD && !s.proxyForced() {
			log.Info("Starting LSD...")
			settings.SetBool("enable_lsd", true)
		}

		if !s.config.DisableDHT {
			log.Info("Starting DHT...")
			settings.SetStr("dht_bootstrap_nodes", strings.Join(dhtBootstrapNodes, ","))
			settings.SetBool("enable_dht", true)
		}

		if !s.config.DisableUPNP && !s.proxyForced() {
			log.Info("Starting UPNP...")
			settings.SetBool("enable_upnp", true)
		}
	})
}

// proxyForced is true when all the traffic has to go through the proxy
func (s *Service) proxyForced() bool {
	return s.config.ProxyEnabled && s.config.ProxyHost != "" && config.Get().ProxyForce
}

func (s *Service) stopServices() {
	// TODO: cleanup these messages after windows hang is fixed
	// Don't need to execute RPC calls when Kodi is closing
	if s.dialogProgressBG != nil {
		log.Infof("Closing existing Dialog")
		s.dialogProgressBG.Close()
	}
	s.dialogProgressBG = nil

	// Try to clean dialogs in background to avoid getting deadlock because of already closed Kodi
	if !s.isShutdown {
		go func() {
			xbmcHost, err := xbmc.GetLocalXBMCHost()
			if err != nil || xbmcHost == nil {
				return
			}

			log.Infof("Cleaning up all DialogBG")
			xbmcHost.DialogProgressBGCleanup()

			log.Infof("Resetting RPC")
			xbmcHost.ResetRPC()
		}()
	}

	s.applySettings(func(settings lt.SettingsPack) {
		if !s.config.DisableLSD {
			log.Info("Stopping LSD...")
			settings.SetBool("enable_lsd", false)
		}

		if !s.config.DisableDHT {
			log.Info("Stopping DHT...")
			settings.SetBool("enable_dht", false)
		}

		if !s.config.DisableUPNP {
			log.Info("Stopping UPNP...")
			settings.SetBool("enable_upnp", false)
		}
	})
}

// CheckAvailableSpace ...
func (s *Service) checkAvailableSpace(xbmcHost *xbmc.XBMCHost, t *Torrent) bool {
	// For memory storage we don't need to check available space
	if t.IsMemoryStorage() {
		return true
	}

	sizeLeft, availableSpace, err := s.getSpaceStatus(t)
	if err != nil {
		log.Warning(err)
		return false
	}

	if availableSpace < sizeLeft {
		log.Errorf("Unsufficient free space on %s. Has %d, needs %d.", config.Get().DownloadPath, availableSpace, sizeLeft)
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30207]")

		log.Infof("Pausing torrent %s", t.Name())
		t.Pause()
		return false
	}

	return true
}

// getSpaceStatus returns bytes left to download for selected files and free space on download path
func (s *Service) getSpaceStatus(t *Torrent) (sizeLeft, availableSpace int64, err error) {
	diskStatus, err := diskusage.DiskUsage(config.Get().DownloadPath)
	if err != nil {
		return 0, 0, fmt.Errorf("Unable to retrieve the free space for %s: %w", config.Get().DownloadPath, err)
	}

	// Fresh status, so file priorities set right before are counted
	t.UpdateStatus(0)
	status := t.GetStatus()
	if !status.HasMetadata {
		return 0, 0, errors.New("Missing torrent info to check available space")
	}

	// Wanted covers only pieces of selected files, not the whole torrent
	sizeLeft = status.TotalWanted - status.TotalWantedDone
	availableSpace = diskStatus.Free

	log.Infof("Checking for sufficient space on %s...", status.SavePath)
	log.Infof("Total size of selected files: %s", humanize.Bytes(uint64(status.TotalWanted)))
	log.Infof("All time download: %s", humanize.Bytes(uint64(status.AllTimeDownload)))
	log.Infof("Size of selected files done: %s", humanize.Bytes(uint64(status.TotalWantedDone)))
	log.Infof("Size left to download: %s", humanize.Bytes(uint64(sizeLeft)))
	log.Infof("Available space: %s", humanize.Bytes(uint64(availableSpace)))

	return sizeLeft, availableSpace, nil
}

const noInterface = "Torrents have no connection until the chosen network interface is there: %s"

// updateInterfaces renews the NAT-PMP mappings (scanAll: also searches gateways for local IPs without one)
// and gives libtorrent the listen and outgoing interfaces when they changed. False means that a chosen one is missing.
func (s *Service) updateInterfaces(scanAll bool) bool {
	s.updatingInterfaces.Lock()
	defer s.updatingInterfaces.Unlock()
	// A refresh racing Close() would map ports again after Close() deleted them
	if s.Closer.IsSet() {
		return true
	}

	listenInterfaces, outgoingInterfaces, err := s.availableInterfaces(true, scanAll)
	if slices.Equal(listenInterfaces, s.listenSettings) && slices.Equal(outgoingInterfaces, s.outgoingSettings) {
		return err == nil
	}

	if err != nil {
		log.Errorf(noInterface, err)
	}
	s.listenSettings, s.outgoingSettings = listenInterfaces, outgoingInterfaces
	s.applySettings(func(settings lt.SettingsPack) {
		setInterfaceSettings(settings, listenInterfaces, outgoingInterfaces)
	})
	return err == nil
}

func (s *Service) torrentSavePath(storage int) string {
	// libtorrent 1.2 requires a non-empty save_path even for memory storage. An unset folder is "." (see
	// config.Reload): the daemon's working directory, so memory torrents get the temporary directory instead.
	if storage == config.StorageMemory && (s.config.DownloadPath == "" || s.config.DownloadPath == ".") {
		return s.config.TemporaryPath
	}
	return s.config.DownloadPath
}

// AddTorrent ...
func (s *Service) AddTorrent(xbmcHost *xbmc.XBMCHost, options AddOptions) (_ *Torrent, retErr error) {
	defer perf.ScopeTimer()()

	// libtorrent exceptions are turned into Go panics by SWIG, new handle is used directly below
	defer func() {
		if r := recover(); r != nil {
			log.Errorf("Recovered libtorrent call while adding torrent: %v", r)
			retErr = fmt.Errorf("Could not add torrent: %v", r)
		}
	}()

	// To make sure no spaces coming from Web UI
	options.URI = strings.TrimSpace(options.URI)

	log.Infof("Adding torrent with options: %#v", options)

	if options.DownloadStorage != config.StorageMemory && s.config.DownloadPath == "." {
		log.Warningf("Cannot add torrent since download path is not set")
		ui.ToastOn(ui.For(xbmcHost), "LOCALIZE[30113]")
		return nil, fmt.Errorf("Download path empty")
	}

	if options.FirstTime {
		s.keepSeeds()
	}

	torrentParams := lt.NewAddTorrentParams()
	defer lt.DeleteAddTorrentParams(torrentParams)

	if options.DownloadStorage == config.StorageMemory {
		torrentParams.SetMemoryStorage(withPlayedBuffer(s.GetMemorySize()))
	}

	torrentParams.SetMaxConnections(getPlatformSpecificConnectionLimit())

	var err error
	var th lt.TorrentHandle
	var infoHash string
	var originalTrackers []string
	var originalTrackersSize int
	var private bool
	// shortcut: a magnet does not tell how many files there are, and one above this number is downloaded without being
	// selected. libtorrent-go would need to offer default_dont_download.
	numFiles := 20000

	// Dummy check if torrent file is a file containing a magnet link
	if _, err := os.Stat(options.URI); err == nil {
		dat, err := os.ReadFile(options.URI)
		if err == nil && bytes.HasPrefix(dat, []byte("magnet:")) {
			options.URI = string(dat)
		}
	}

	errorCode := lt.NewErrorCode()
	defer lt.DeleteErrorCode(errorCode)

	if strings.HasPrefix(options.URI, "magnet:") {
		// Remove all spaces in magnet
		options.URI = strings.ReplaceAll(options.URI, " ", "")

		lt.ParseMagnetUri(options.URI, torrentParams, errorCode)
		if errorCode.Failed() {
			return nil, errors.New(errorCode.Message().(string))
		}

		originalTrackersSize = int(torrentParams.GetTrackers().Size())
		for i := 0; i < originalTrackersSize; i++ {
			url := torrentParams.GetTrackers().Get(i)
			originalTrackers = append(originalTrackers, url)
		}
		log.Debugf("Magnet has %d trackers", originalTrackersSize)

		shaHash := torrentParams.GetInfoHash().ToString()
		infoHash = hex.EncodeToString([]byte(shaHash))
	} else {
		if strings.HasPrefix(options.URI, "http") {
			torrent := NewTorrentFile(options.URI)

			if err = torrent.Resolve(); err != nil {
				log.Warningf("Could not resolve torrent %s: %s", options.URI, err)
				return nil, err
			}
			options.URI = torrent.URI
		}

		if _, err := os.Stat(options.URI); err != nil {
			log.Warningf("Cannot open torrent file at %s: %s", options.URI, err)
			return nil, err
		}

		log.Debugf("Adding torrent: %#v", options.URI)

		info := lt.NewTorrentInfo(options.URI, errorCode)
		if errorCode.Failed() {
			return nil, errors.New(errorCode.Message().(string))
		}

		private = info.Priv()
		numFiles = info.NumFiles()
		defer lt.DeleteTorrentInfo(info)
		torrentParams.SetTorrentInfo(info)

		originalTrackersSize = int(torrentParams.GetTorrentInfo().Trackers().Size())
		if !private {
			for i := 0; i < originalTrackersSize; i++ {
				announceEntry := torrentParams.GetTorrentInfo().Trackers().Get(i)
				url := announceEntry.GetUrl()
				originalTrackers = append(originalTrackers, url)
			}
		}
		log.Debugf("Torrent file has %d trackers", originalTrackersSize)

		shaHash := info.InfoHash().ToString()
		infoHash = hex.EncodeToString([]byte(shaHash))
	}

	savePath := s.torrentSavePath(options.DownloadStorage)
	log.Infof("Setting save path to %s", savePath)
	torrentParams.SetSavePath(savePath)

	skipPriorities := false
	if options.DownloadStorage != config.StorageMemory {
		log.Infof("Checking for fast resume data in %s.fastresume", infoHash)
		fastResumeFile := filepath.Join(s.config.TorrentsPath, fmt.Sprintf("%s.fastresume", infoHash))
		if _, err := os.Stat(fastResumeFile); err == nil {
			log.Info("Found fast resume data")
			fastResumeData, err := os.ReadFile(fastResumeFile)
			if err != nil {
				return nil, err
			}

			// A moved file can be deleted by the user, or be on a disk that is not mounted yet. libtorrent would download it
			// into the completed folder again.
			missing := missingMovedFile(fastResumeData)
			if missing != "" && options.FirstTime {
				log.Infof("Downloading anew, moved file is not there: %s", missing)
			} else {
				fastResumeVector := lt.NewStdVectorChar()
				defer lt.DeleteStdVectorChar(fastResumeVector)
				for _, c := range fastResumeData {
					fastResumeVector.Add(c)
				}
				// currently we don't need to merge trackers from resume data
				// but we can with smth like torrentParams.SetFlags(uint64(lt.AddTorrentParamsFlagMergeResumeTrackers))
				torrentParams.SetResumeData(fastResumeVector)

				skipPriorities = true
				if missing != "" {
					log.Warningf("Torrent stays paused, its moved file is not there: %s", missing)
					options.Paused = true
					torrentParams.SetFlags(torrentParams.GetFlags()&^lt.GetTorrentFlagsAutoManaged() | lt.GetTorrentFlagsPaused())
				}
			}
		}
	}

	if !skipPriorities {
		// Setting default priorities to 0 to avoid downloading non-wanted files
		filesPriorities := lt.NewStdVectorDownloadPriority()
		defer lt.DeleteStdVectorDownloadPriority(filesPriorities)
		for range numFiles {
			filesPriorities.Add(0)
		}
		torrentParams.SetFilePriorities(filesPriorities)
	}

	// The removal of the same torrent still runs in the background, and would take the new one with its files
	if old, ok := s.dropping.Load(infoHash); ok {
		old.(*Torrent).dropped.Wait()
	}

	// Call torrent creation
	if !s.withSession(func(session lt.SessionHandle) {
		th, err = session.AddTorrent(torrentParams, errorCode)
	}) {
		return nil, errors.New("Session is closed")
	}
	if err != nil {
		return nil, err
	} else if errorCode.Failed() || !th.IsValid() {
		if th.Swigcptr() != 0 {
			defer lt.DeleteWrappedTorrentHandle(th)
		}
		return nil, errors.New(errorCode.Message().(string))
	}

	if !options.Paused {
		th.Resume()
	}

	// modify trackers
	log.Debugf("Loaded torrent has %d trackers", trackersCount(th)) // from *.fastresume
	if ((config.Get().ModifyTrackersStrategy == modifyTrackersFirstTime && options.FirstTime) || config.Get().ModifyTrackersStrategy == modifyTrackersEveryTime) && !private {
		if config.Get().RemoveOriginalTrackers {
			log.Debug("Remove original trackers from torrent")
			trackers := lt.NewStdVectorAnnounceEntry()
			defer lt.DeleteStdVectorAnnounceEntry(trackers)
			th.ReplaceTrackers(trackers)
			originalTrackersSize = 0
		} else {
			// replace previous state with original trackers
			trackers := lt.NewStdVectorAnnounceEntry()
			defer lt.DeleteStdVectorAnnounceEntry(trackers)

			for _, tracker := range originalTrackers {
				announceEntry := lt.NewAnnounceEntry(tracker)
				defer lt.DeleteAnnounceEntry(announceEntry)
				trackers.Add(announceEntry)
			}

			th.ReplaceTrackers(trackers)
		}

		if extra := getExtraTrackers(); len(extra) > 0 && config.Get().AddExtraTrackers != addExtraTrackersNone {
			for _, tracker := range extra {
				if tracker == "" {
					continue
				}

				announceEntry := lt.NewAnnounceEntry(tracker)
				defer lt.DeleteAnnounceEntry(announceEntry)
				th.AddTracker(announceEntry)
			}

			newTrackersSize := trackersCount(th)
			log.Debugf("Added %d extra trackers", newTrackersSize-originalTrackersSize)
		}
		log.Debugf("After modifications loaded torrent has %d trackers", trackersCount(th))
	}

	log.Infof("Setting sequential download to: %v", options.DownloadStorage != config.StorageMemory)
	if options.DownloadStorage != config.StorageMemory {
		th.SetFlags(lt.GetTorrentFlagsSequentialDownload())
	} else {
		th.UnsetFlags(lt.GetTorrentFlagsSequentialDownload())
	}

	log.Infof("Adding new torrent item with url: %s", options.URI)
	t := NewTorrent(s, th, th.TorrentFile(), options.URI, options.DownloadStorage)

	if options.DownloadStorage == config.StorageMemory {
		t.MemorySize = s.GetMemorySize()
	}

	t.addedTime = options.AddedTime
	s.q.Add(t)

	// The alert for metadata that came before this finds no torrent
	t.UpdateStatus(0)
	if !t.HasMetadata() {
		if err := t.waitForMetadata(ui.For(xbmcHost), infoHash, options.Cancel, options.Cancelable); err != nil {
			// A torrent added twice is queued once: do not take it from the one that added it first
			if s.GetTorrentByHash(infoHash) == t && t.PlayerAttached.Load() == 0 {
				log.Infof("Auto removing torrent %s after not getting metadata", infoHash)
				s.RemoveTorrent(ui.For(xbmcHost), t, RemoveOptions{})
			}
			return nil, err
		}
	}

	// Saving torrent file
	t.onMetadataReceived()
	t.init()

	go t.Watch()

	return t, nil
}

// RemoveTorrent ...
func (s *Service) RemoveTorrent(host ui.Host, t *Torrent, flags RemoveOptions) bool {
	if t == nil {
		return false
	}
	log.Infof("Removing torrent: %s", t.Name())

	t = s.q.FindByHash(t.InfoHash())
	if t == nil {
		return false
	}

	configKeepDownloading := config.Get().KeepDownloading
	configKeepFilesFinished := config.Get().KeepFilesFinished
	configKeepFilesPlaying := config.Get().KeepFilesPlaying

	if t.IsMemoryStorage() {
		configKeepDownloading = 2
		configKeepFilesPlaying = 2
		configKeepFilesFinished = 2
	}

	ctx := context.Background()
	keepDownloading := false
	if flags.ForceConfirmation { // action came from menu
		// if user said no - we do not delete torrent file
		if yes, answered := host.Confirm(ctx, ui.Question{Title: "Elementum", Message: fmt.Sprintf("LOCALIZE[30711];;%s", t.Name()), Style: ui.ConfirmNonTimed}); answered && !yes {
			keepDownloading = true
		}
	} else { // action came from playback
		if flags.ForceDrop || configKeepDownloading == 2 || len(t.ChosenFiles()) == 0 {
			keepDownloading = false
		} else if configKeepDownloading == 0 {
			keepDownloading = true
		} else if yes, answered := host.Confirm(ctx, ui.Question{Title: "Elementum", Message: fmt.Sprintf("LOCALIZE[30146];;%s", t.Name()), Style: ui.ConfirmFocused, Default: true}); answered {
			keepDownloading = yes
		} else {
			keepDownloading = configKeepDownloading == 1
		}
	}

	keepSetting := configKeepFilesPlaying
	if flags.IsWatched {
		keepSetting = configKeepFilesFinished
	}

	deleteTorrentFiles := false
	deleteTorrentData := false

	if !keepDownloading {
		if flags.ForceConfirmation { // action came from menu
			// if user said yes - we delete torrent data
			if yes, answered := host.Confirm(ctx, ui.Question{Title: "Elementum", Message: fmt.Sprintf("LOCALIZE[30269];;%s", t.Name()), Style: ui.ConfirmNonTimed}); answered && yes {
				deleteTorrentData = true
			}
		} else { // action came from playback
			if flags.ForceKeepTorrentData {
				deleteTorrentData = false
			} else if flags.ForceDelete || len(t.ChosenFiles()) == 0 {
				deleteTorrentData = true
			} else if keepSetting == 0 {
				deleteTorrentData = false
			} else if keepSetting == 2 {
				deleteTorrentData = true
			} else if yes, answered := host.Confirm(ctx, ui.Question{Title: "Elementum", Message: fmt.Sprintf("LOCALIZE[30269];;%s", t.Name()), Style: ui.ConfirmTimed}); answered && yes {
				deleteTorrentData = true
			}
		}
	}

	if !keepDownloading || t.IsMemoryStorage() {
		deleteTorrentFiles = true
	}

	if !keepDownloading {
		// Lock only now, dialogs above may wait for the user. Re-check: a concurrent removal may have won.
		s.muRemove.Lock()
		defer s.muRemove.Unlock()
		if s.q.FindByHash(t.InfoHash()) != t {
			return false
		}

		defer func() {
			database.GetStorm().DeleteBTItem(t.InfoHash())
		}()

		s.q.Delete(t)

		t.Drop(deleteTorrentFiles, deleteTorrentData)
	}

	return true
}

func (s *Service) getTorrentByHandle(th lt.TorrentHandle) *Torrent {
	for _, t := range s.q.All() {
		if t.th != nil && th.Equal(t.th) {
			return t
		}
	}
	return nil
}

// GetTorrentByHash ...
func (s *Service) GetTorrentByHash(hash string) *Torrent {
	return s.q.FindByHash(hash)
}

// GetTorrentByURI ...
func (s *Service) GetTorrentByURI(uri string) *Torrent {
	return s.q.FindByURI(uri)
}

func (s *Service) onSaveResumeDataWriter() {
	defer s.wg.Done()

	saveResumeWait := time.NewTicker(time.Duration(s.config.SessionSave) * time.Second)
	closing := s.Closer.C()
	defer saveResumeWait.Stop()

	for {
		select {
		case <-closing:
			log.Info("Closing resume data loop...")
			return
		case <-saveResumeWait.C:
			for _, t := range s.q.All() {
				if status := t.GetStatus(); !status.HasMetadata || !status.NeedSaveResume {
					continue
				}

				t.withHandle(func(th lt.TorrentHandle) {
					th.SaveResumeData(lt.WrappedTorrentHandleFlushDiskCache)
				})
			}
		}
	}
}

func (s *Service) onSaveResumeDataConsumer() {
	defer s.wg.Done()

	alerts, alertsDone := s.Alerts()
	closing := s.Closer.C()
	defer close(alertsDone)

	for {
		select {
		case <-closing:
			log.Info("Closing resume data consumer ...")
			return
		case alert, ok := <-alerts:
			if !ok { // was the alerts channel closed?
				return
			}
			switch alert.Type {
			case lt.SaveResumeDataAlertAlertType:
				bEncoded := []byte(lt.Bencode(alert.Entry))
				b := bytes.NewReader(bEncoded)
				dec := bencode.NewDecoder(b)
				var torrentFile *TorrentFileRaw
				if alert.InfoHash == "" {
					log.Warningf("Skipping resume data for removed torrent")
				} else if err := dec.Decode(&torrentFile); err != nil {
					log.Warningf("Resume data corrupted for %s, %d bytes received and failed to decode with: %s, skipping...", alert.Name, len(bEncoded), err.Error())
				} else {
					// Replaced as a whole: a torrent with half a file would be checked anew after a crash
					path := filepath.Join(s.config.TorrentsPath, fmt.Sprintf("%s.fastresume", alert.InfoHash))
					if err := os.WriteFile(path+".tmp", bEncoded, 0644); err != nil {
						log.Warningf("Could not save resume data for %s: %s", alert.Name, err)
						os.Remove(path + ".tmp")
					} else if err := os.Rename(path+".tmp", path); err != nil {
						log.Warningf("Could not save resume data for %s: %s", alert.Name, err)
					}
				}
				lt.DeleteEntry(alert.Entry)
			}
		}
	}
}

func (s *Service) onAlertsConsumer() {
	defer s.wg.Done()

	closing := s.Closer.C()
	defer s.alertsBroadcaster.Close()

	// ltOneSecond := lt.Seconds(ltAlertWaitTime)
	ltHalfSecond := lt.Milliseconds(500)
	log.Info("Consuming alerts...")
	for {
		select {
		case <-closing:
			log.Info("Closing alert consumer ...")

			return
		default:
			if s.Session == nil || s.Session.Swigcptr() == 0 {
				time.Sleep(500 * time.Millisecond)
				continue
			} else if s.Session.WaitForAlert(ltHalfSecond).Swigcptr() == 0 {
				continue
			} else if s.Closer.IsSet() {
				return
			}

			alerts := s.Session.PopAlerts()
			queueSize := alerts.Size()
			for i := 0; i < int(queueSize); i++ {
				ltAlert := alerts.Get(i)
				alertType := ltAlert.Type()
				alertPtr := ltAlert.Swigcptr()
				alertMessage := ltAlert.Message()

				if alertPtr == 0 {
					continue
				}

				var name, infoHash string
				var entry lt.Entry
				var state int
				switch alertType {
				case lt.SaveResumeDataAlertAlertType:
					saveResumeData := lt.SwigcptrSaveResumeDataAlert(alertPtr)
					if t := s.getTorrentByHandle(saveResumeData.GetHandle()); t != nil {
						name = t.GetStatus().Name
						infoHash = t.InfoHash()
					}
					entry = saveResumeData.ResumeData()
				case lt.StateChangedAlertAlertType:
					stateAlert := lt.SwigcptrStateChangedAlert(alertPtr)
					infoHash = hex.EncodeToString([]byte(stateAlert.GetHandle().InfoHash().ToString()))
					state = int(stateAlert.GetState())
				case lt.TorrentRemovedAlertAlertType:
					// Handle is already invalid here, info hash is kept in the alert
					infoHash = hex.EncodeToString([]byte(lt.SwigcptrTorrentRemovedAlert(alertPtr).GetInfoHash().ToString()))
				case lt.ExternalIpAlertAlertType:
					splitMessage := strings.Split(alertMessage, ":")
					splitIP := strings.Split(splitMessage[len(splitMessage)-1], ".")
					alertMessage = strings.Join(splitMessage[:len(splitMessage)-1], ":") + splitIP[0] + ".XX.XX.XX"
				case lt.CacheFlushedAlertAlertType, lt.FileRenamedAlertAlertType, lt.FileRenameFailedAlertAlertType:
					if t := s.getTorrentByHandle(lt.SwigcptrTorrentAlert(alertPtr).GetHandle()); t != nil {
						infoHash = t.InfoHash()
					}
				case lt.MetadataReceivedAlertAlertType:
					if t := s.getTorrentByHandle(lt.SwigcptrMetadataReceivedAlert(alertPtr).GetHandle()); t != nil {
						t.gotMetainfo.Set()
					}
				case lt.TrackerReplyAlertAlertType:
					ta := lt.SwigcptrTrackerReplyAlert(alertPtr)
					if t := s.getTorrentByHandle(ta.GetHandle()); t != nil {
						t.trackers.Store(ta.TrackerUrl(), ta.GetNumPeers())
					}
				case lt.DhtReplyAlertAlertType:
					ta := lt.SwigcptrDhtReplyAlert(alertPtr)
					if t := s.getTorrentByHandle(ta.GetHandle()); t != nil {
						t.trackers.Store("DHT", ta.GetNumPeers())
					}
				case lt.TorrentFinishedAlertAlertType:
					if t := s.getTorrentByHandle(lt.SwigcptrTorrentFinishedAlert(alertPtr).GetHandle()); t != nil {
						go t.AlertFinished()
					}
				}

				alert := &Alert{
					Type:     alertType,
					Category: int(ltAlert.Category()),
					What:     ltAlert.What(),
					Message:  alertMessage,
					Name:     name,
					Entry:    entry,
					InfoHash: infoHash,
					State:    state,
				}
				s.alertsBroadcaster.Broadcast(alert)
			}
			lt.DeleteStdVectorAlerts(alerts)
		}
	}
}

const (
	portsRefresh   = 45 * time.Second // NAT-PMP mappings live 60s, so they are renewed before
	missingRefresh = 5 * time.Second  // looks for a chosen interface that is not there
)

func (s *Service) networkRefresh() {
	defer s.wg.Done()

	// Every 5 minutes also pick up new local IPs and gateways.
	netTicker := time.NewTicker(5 * time.Minute)
	portTicker := time.NewTicker(portsRefresh)
	closing := s.Closer.C()
	defer func() {
		netTicker.Stop()
		portTicker.Stop()
	}()

	// Map ports with NAT-PMP, the session started with the plain port
	for scanAll := true; ; {
		found := s.updateInterfaces(scanAll)
		if found {
			portTicker.Reset(portsRefresh)
		} else {
			portTicker.Reset(missingRefresh)
		}

		select {
		case <-closing:
			log.Info("Closing port refresh loop...")
			return
		case <-netTicker.C:
			scanAll = true
		case <-portTicker.C:
			scanAll = !found // no port is mapped yet for one that was missing
		}
	}
}

// Alerts returns the alerts of the session from now on. Close done when they are not read anymore.
func (s *Service) Alerts() (alerts <-chan *Alert, done chan<- struct{}) {
	return s.alertsBroadcaster.Listen()
}

func (s *Service) logAlerts() {
	pc := s.Closer.C()
	alerts, done := s.Alerts()
	defer close(done)

	for {
		select {
		case <-pc:
			log.Debugf("Stopping service alerts")
			return

		case alert, ok := <-alerts:
			if !ok { // was the alerts channel closed?
				return
			}

			// Skipping Tracker communication, Save_Resume, UDP errors
			// No need to spam logs.
			if alert.Category&int(lt.AlertBlockProgressNotification) != 0 ||
				alert.Category&int(lt.AlertDhtLogNotification) != 0 ||
				alert.Category&int(lt.AlertTrackerNotification) != 0 ||
				alert.Category&int(lt.AlertPeerLogNotification) != 0 ||
				alert.Category&int(lt.AlertPickerLogNotification) != 0 ||
				alert.Category&int(lt.AlertTorrentLogNotification) != 0 ||
				alert.Type == int(lt.PieceFinishedAlertAlertType) ||
				alert.Type == int(lt.SaveResumeDataAlertAlertType) ||
				alert.Type == int(lt.UdpErrorAlertAlertType) ||
				alert.Type == int(lt.StateChangedAlertAlertType) ||
				alert.Type == int(lt.TorrentFinishedAlertAlertType) {
				continue
			} else if alert.Category&int(lt.AlertErrorNotification) != 0 {
				log.Errorf("%s: %s", alert.What, alert.Message)
			} else if alert.Category&int(lt.AlertPerformanceWarning) != 0 {
				log.Warningf("%s: %s", alert.What, alert.Message)
			} else if alert.Type == int(lt.ListenSucceededAlertAlertType) {
				log.Warningf("%s: %s", alert.What, alert.Message)
			} else {
				log.Noticef("%s: %s", alert.What, alert.Message)
			}
		}
	}
}

func (s *Service) loadTorrentFiles() {
	// Cleaning the queue
	s.q.Clean()

	if !s.config.AutoloadTorrents {
		return
	}

	defer perf.ScopeTimer()()

	xbmcHost, _ := xbmc.GetLocalXBMCHost()

	log.Infof("Loading torrents from: %s", s.config.TorrentsPath)
	dir, err := os.Open(s.config.TorrentsPath)
	if err != nil {
		log.Infof("Cannot read torrents dir: %s", err)
		return
	}

	files, err := dir.Readdir(-1)
	if err != nil {
		log.Infof("Cannot read torrents dir: %s", err)
		return
	}

	slices.SortFunc(files, func(a, b os.FileInfo) int {
		return a.ModTime().Compare(b.ModTime())
	})

	for _, torrentFile := range files {
		if s.Closer.IsSet() {
			return
		}
		if !strings.HasSuffix(torrentFile.Name(), ".torrent") {
			continue
		}
		if s.IsMemoryStorage() &&
			!util.FileExists(filepath.Join(s.config.TorrentsPath, fmt.Sprintf(".%s.file", util.FileWithoutExtension(torrentFile.Name())))) {
			continue
		}

		filePath := filepath.Join(s.config.TorrentsPath, torrentFile.Name())
		log.Infof("Loading torrent file %s", torrentFile.Name())

		t, err := s.AddTorrent(xbmcHost, AddOptions{URI: filePath, Paused: s.config.AutoloadTorrentsPaused, DownloadStorage: config.StorageFile, FirstTime: false, AddedTime: torrentFile.ModTime()})
		if err != nil {
			log.Warningf("Cannot add torrent from existing file %s: %s", filePath, err)
			continue
		} else if t == nil {
			continue
		}

		i := database.GetStorm().GetBTItem(t.InfoHash())
		if i == nil {
			continue
		}

		t.DBItem = i

		files := []*File{}
		for _, p := range i.Files {
			if f := t.GetFileByPath(p); f != nil {
				files = append(files, f)
			}
		}
		if len(files) > 0 {
			t.DownloadFiles(files)
		}
		t.SyncSelectedFiles()
	}

	// .fastresume and .parts files of removed torrents are kept on purpose: their data may still be on disk
	// and the torrent can be added again later without re-hashing it.
}

func (s *Service) onDownloadProgress() {
	defer s.wg.Done()

	closing := s.Closer.C()
	rotateTicker := time.NewTicker(5 * time.Second)
	defer rotateTicker.Stop()

	showNext := 0
	for {
		select {
		case <-closing:
			log.Info("Closing download progress ...")
			return

		case <-rotateTicker.C:
			// TODO: there should be a check whether service is in Pause state
			// if !s.config.DisableBgProgress && s.dialogProgressBG != nil {
			// 	s.dialogProgressBG.Close()
			// 	s.dialogProgressBG = nil
			// 	continue
			// }

			if s.Closer.IsSet() {
				return
			}

			var totalDownloadRate, totalUploadRate float64
			activeTorrents := make([]*activeTorrent, 0)

			for _, t := range s.q.All() {
				ts := t.GetStatus()
				if t.Closer.IsSet() || !ts.HasMetadata || s.IsPaused() {
					continue
				}

				downloadRate := float64(ts.DownloadPayloadRate)
				uploadRate := float64(ts.UploadPayloadRate)
				totalDownloadRate += downloadRate
				totalUploadRate += uploadRate

				progress := int(ts.Progress * 100)
				if progress < 100 && !ts.Paused {
					activeTorrents = append(activeTorrents, &activeTorrent{
						torrentName:  ts.Name,
						downloadRate: downloadRate,
						uploadRate:   uploadRate,
						progress:     progress,
					})
					continue
				}

				if reason := s.seedLimitReached(t, ts, progress); reason != "" {
					if !ts.Paused {
						log.Warningf("%s, pausing %s", reason, ts.Name)
						t.withHandle(func(th lt.TorrentHandle) {
							th.UnsetFlags(lt.GetTorrentFlagsAutoManaged())
							th.Pause(lt.WrappedTorrentHandleGracefulPause)
						})
					} else if t.isMovedAndIdle() {
						// Seeding was all it was still here for
						log.Infof("%s and the files are moved, removing %s", reason, ts.Name)
						go s.RemoveTorrent(ui.Background(), t, RemoveOptions{ForceDrop: true, ForceKeepTorrentData: true})
						continue
					}
				}
				s.moveIfFinished(t)
			}

			showNext = s.updateProgressDialog(ui.Background(), activeTorrents, totalDownloadRate, totalUploadRate, showNext)
		}
	}
}

// seedLimitReached returns the reason a finished torrent should stop seeding, or empty string if no limit is reached
func (s *Service) seedLimitReached(t *Torrent, ts *TorrentStatus, progress int) string {
	// With no file chosen yet libtorrent calls it finished, and a paused one would not start when a file is chosen
	if t.IsMemoryStorage() || s.config.SeedForever || ts.TotalWanted == 0 {
		return ""
	}

	seedingTime := ts.SeedingTime
	if progress == 100 && seedingTime == 0 {
		seedingTime = ts.FinishedTime
	}

	if s.config.SeedTimeLimit > 0 && seedingTime >= s.config.SeedTimeLimit {
		return "Seeding time limit reached"
	}
	if s.config.SeedTimeRatioLimit > 0 {
		timeRatio := 0
		if downloadTime := ts.ActiveTime - seedingTime; downloadTime > 1 {
			timeRatio = seedingTime * 100 / downloadTime
		}
		if timeRatio >= s.config.SeedTimeRatioLimit {
			return "Seeding time ratio reached"
		}
	}
	if s.config.ShareRatioLimit > 0 {
		ratio := int64(0)
		if ts.AllTimeDownload > 0 {
			ratio = ts.AllTimeUpload * 100 / ts.AllTimeDownload
		}
		if ratio >= int64(s.config.ShareRatioLimit) {
			return "Share ratio reached"
		}
	}

	return ""
}

// updateProgressDialog shows total progress and each active torrent in turn, returns the next torrent to show
func (s *Service) updateProgressDialog(host ui.Host, activeTorrents []*activeTorrent, totalDownloadRate, totalUploadRate float64, showNext int) int {
	totalActive := len(activeTorrents)
	if totalActive == 0 {
		if (!s.config.DisableBgProgress || (s.config.DisableBgProgressPlayback && s.anyPlayerIsPlaying())) && s.dialogProgressBG != nil {
			s.dialogProgressBG.Close()
			s.dialogProgressBG = nil
		}
		return showNext
	}

	totalProgress := 0
	for _, at := range activeTorrents {
		totalProgress += at.progress
	}

	showProgress := totalProgress / totalActive
	showTorrent := fmt.Sprintf("Total - D/L: %s - U/L: %s", humanize.Bytes(uint64(totalDownloadRate))+"/s", humanize.Bytes(uint64(totalUploadRate))+"/s")
	if showNext >= totalActive {
		showNext = 0
	} else {
		at := activeTorrents[showNext]
		showProgress = at.progress
		torrentName := at.torrentName
		if name := []rune(torrentName); len(name) > 30 {
			torrentName = string(name[:30]) + "..."
		}
		showTorrent = fmt.Sprintf("%s - %s - %s", torrentName, humanize.Bytes(uint64(at.downloadRate))+"/s", humanize.Bytes(uint64(at.uploadRate))+"/s")
		showNext++
	}

	if !s.config.DisableBgProgress && (!s.config.DisableBgProgressPlayback || !s.anyPlayerIsPlaying()) {
		// Created only with somebody to show it to, so a Kodi or client that connects later still gets it
		if c, ok := host.(ui.Connector); s.dialogProgressBG == nil && (!ok || c.Connected()) {
			s.dialogProgressBG = host.Progress(ui.Progress{Title: "Elementum", Background: true})
		}
		if s.dialogProgressBG != nil {
			s.dialogProgressBG.Update(showProgress, "Elementum", showTorrent)
		}
	}

	return showNext
}

// SetDownloadLimit ...
func (s *Service) SetDownloadLimit(i int) {
	s.applySettings(func(settings lt.SettingsPack) {
		settings.SetInt("download_rate_limit", i)
	})
}

// SetUploadLimit ...
func (s *Service) SetUploadLimit(i int) {
	s.applySettings(func(settings lt.SettingsPack) {
		settings.SetInt("upload_rate_limit", i)
	})
}

// RestoreLimits ...
func (s *Service) RestoreLimits() {
	if s.config.DownloadRateLimit > 0 {
		s.SetDownloadLimit(s.config.DownloadRateLimit)
		log.Infof("Rate limiting download to %s", humanize.Bytes(uint64(s.config.DownloadRateLimit)))
	} else {
		s.SetDownloadLimit(0)
	}

	// if s.config.DisableUpload {
	// 	s.SetUploadLimit(1)
	// 	log.Infof("Rate limiting upload to %d byte, due to disabled upload", 1)
	// } else if s.config.UploadRateLimit > 0 {
	if s.config.UploadRateLimit > 0 {
		s.SetUploadLimit(s.config.UploadRateLimit)
		log.Infof("Rate limiting upload to %s", humanize.Bytes(uint64(s.config.UploadRateLimit)))
	} else {
		s.SetUploadLimit(0)
	}
}

// SetBufferingLimits ...
func (s *Service) SetBufferingLimits() {
	if s.config.LimitAfterBuffering {
		s.SetDownloadLimit(0)
		log.Info("Resetting rate limited download for buffering")
	}
}

// GetSeedTime ...
func (s *Service) GetSeedTime() int64 {
	if s.config.DisableUpload {
		return 0
	}

	return int64(s.config.SeedTimeLimit)
}

// GetBufferSize ...
func (s *Service) GetBufferSize() int64 {
	if s.config.BufferSize < s.config.EndBufferSize {
		return int64(s.config.EndBufferSize)
	}
	return int64(s.config.BufferSize)
}

// GetMemorySize ...
func (s *Service) GetMemorySize() int64 {
	return int64(config.Get().MemorySize)
}

// GetStorageType ...
func (s *Service) GetStorageType() int {
	return s.config.DownloadStorage
}

// ClientInfo ...
func (s *Service) ClientInfo(ctx *gin.Context) {
	torrentID := ctx.Query("torrentid")

	showTrackers := ctx.DefaultQuery("trackers", "true") == "true"
	showPieces := ctx.DefaultQuery("pieces", "true") == "true"

	w := bufio.NewWriter(ctx.Writer)
	defer w.Flush()

	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx) // nil without Kodi

	for _, t := range s.q.All() {
		if t == nil || t.th == nil || (torrentID != "" && t.infoHash != torrentID) {
			continue
		}

		t.TorrentInfo(xbmcHost, w, showTrackers, showPieces)

		fmt.Fprint(w, "\n\n")
	}
}

// AttachPlayer adds Player instance to service
func (s *Service) AttachPlayer(p *Player) {
	if p == nil || p.t == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// A player closed while buffering (API session stopped) would stay registered, Close already detached it
	if p.closer.IsSet() {
		return
	}

	s.players = append(s.players, p)
}

// DetachPlayer removes Player instance
func (s *Service) DetachPlayer(p *Player) {
	if p == nil || p.t == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.players = slices.DeleteFunc(s.players, func(o *Player) bool { return o == p })
}

func (s *Service) anyPlayerIsPlaying() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.players) > 0
}

// GetActivePlayer returns the player of what Kodi plays or buffers. When one episode follows another both have a player for a
// moment, and it is the new one that gets the events, so its subtitles are loaded and it continues where it was left.
// API (External) players are skipped, so Kodi player events never reach them.
func (s *Service) GetActivePlayer() *Player {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, p := range slices.Backward(s.players) {
		if !p.p.External {
			return p
		}
	}

	return nil
}

// findTorrent returns the first active torrent that has a database item f accepts, nil if there is none
func (s *Service) findTorrent(f func(t *Torrent, item *database.BTItem) bool) *Torrent {
	for _, t := range s.q.All() {
		if item := t.DBItem; item != nil && f(t, item) {
			return t
		}
	}
	return nil
}

// HasTorrentByID checks whether there is active torrent for queried tmdb id
func (s *Service) HasTorrentByID(tmdbID int) *Torrent {
	return s.findTorrent(func(_ *Torrent, item *database.BTItem) bool { return item.ID == tmdbID })
}

// LinkTorrent makes playback of a TMDB movie, season or episode use this torrent, and takes the item from the
// active torrent that had it.
func (s *Service) LinkTorrent(tmdbID int, infoHash string, metadata []byte) {
	var link database.TorrentAssignItem
	if err := database.GetStormDB().One("TmdbID", tmdbID, &link); err == nil && link.InfoHash != infoHash {
		if old := s.GetTorrentByHash(link.InfoHash); old != nil && old.DBItem != nil {
			old.DBItem.ID = 0
			old.DBItem.ShowID = 0
		}
	}
	database.GetStorm().AddTorrentLink(strconv.Itoa(tmdbID), infoHash, metadata, false)
}

// HasTorrentByQuery checks whether there is active torrent with searches query
func (s *Service) HasTorrentByQuery(query string) *Torrent {
	return s.findTorrent(func(_ *Torrent, item *database.BTItem) bool { return item.Query == query })
}

// HasTorrentBySeason checks whether there is active torrent for queried season
func (s *Service) HasTorrentBySeason(tmdbID int, season int) *Torrent {
	return s.findTorrent(func(_ *Torrent, item *database.BTItem) bool { return item.ShowID == tmdbID && item.Season == season })
}

// HasTorrentByEpisode checks whether there is active torrent for queried episode
func (s *Service) HasTorrentByEpisode(tmdbID int, season, episode int) *Torrent {
	re := regexp.MustCompile(fmt.Sprintf(episodeMatchRegex, season, episode))
	episodeRE := regexp.MustCompile(fmt.Sprintf(singleEpisodeMatchRegex, episode))

	return s.findTorrent(func(t *Torrent, item *database.BTItem) bool {
		if item.ShowID != tmdbID {
			return false
		}
		return (item.Season == season && item.Episode == episode) || slices.ContainsFunc(t.files, func(f *File) bool {
			return re.MatchString(f.Name) || matchSeasonFolderEpisode(f.Path, season, episodeRE)
		})
	})
}

// SearchID is what a search by text has in place of a TMDB id. It is never negative: playback takes that for no id, and
// the chosen torrent would not be found again.
func SearchID(query string) string {
	return strconv.Itoa(int(xxhash.Sum64String(query)) & math.MaxInt)
}

// HasTorrentByFakeID checks whether there is active torrent of the search with this SearchID
func (s *Service) HasTorrentByFakeID(id string) *Torrent {
	return s.findTorrent(func(_ *Torrent, item *database.BTItem) bool { return SearchID(item.Query) == id })
}

// GetTorrents return all active torrents
func (s *Service) GetTorrents() []*Torrent {
	return s.q.All()
}

// TorrentsLoaded reports whether the saved torrents are in the session, which takes a while after the start.
func (s *Service) TorrentsLoaded() bool { return s.torrentsLoaded.Load() }

// GetListenIP returns calculated IP for TCP/TCP6
func (s *Service) GetListenIP(network string) string {
	if strings.Contains(network, "6") {
		return s.ListenIPv6
	}
	return s.ListenIP
}

// GetMemoryStats returns total and free memory sizes for this OS
func (s *Service) GetMemoryStats() (int64, int64) {
	if v, err := mem.VirtualMemory(); v != nil && err == nil {
		return int64(v.Total), int64(v.Free)
	}

	return 0, 0
}

// IsMemoryStorage is a shortcut for checking whether we run memory storage
func (s *Service) IsMemoryStorage() bool {
	return s.config.DownloadStorage == config.StorageMemory
}

// watchConfig watches for libtorrent.config changes to reapply libtorrent settings
func (s *Service) watchConfig() {
	w := watcher.New()

	go func() {
		closing := s.Closer.C()

		for {
			select {
			case event := <-w.Event:
				log.Infof("Watcher notify: %v", event)
				s.configure()
				s.applyCustomSettings()
				go s.updateInterfaces(true)
			case err := <-w.Error:
				log.Errorf("Watcher error: %s", err)
			case <-w.Closed:
				return
			case <-closing:
				w.Close()
				return
			}
		}
	}()

	filePath := filepath.Join(config.Get().ProfilePath, "libtorrent.config")
	if err := w.Add(filePath); err != nil {
		log.Errorf("Watcher error. Could not add file to watch: %s", err)
	}

	if err := w.Start(time.Millisecond * 500); err != nil {
		log.Errorf("Error watching files: %s", err)
	}
}

func (s *Service) applyCustomSettings() {
	if !s.config.UseLibtorrentConfig {
		return
	}

	customSettings := s.readCustomSettings()
	s.applySettings(func(settings lt.SettingsPack) {
		for k, v := range customSettings {
			if v == "true" {
				settings.SetBool(k, true)
				log.Infof("Applying bool setting: %s=true", k)
				continue
			} else if v == "false" {
				settings.SetBool(k, false)
				log.Infof("Applying bool setting: %s=false", k)
				continue
			} else if in, err := strconv.Atoi(v); err == nil {
				settings.SetInt(k, in)
				log.Infof("Applying int setting: %s=%d", k, in)
				continue
			}

			log.Errorf("Cannot parse config settings for: %s=%s", k, v)
		}
		disableDeniedNotifier(settings)
	})
}

func (s *Service) readCustomSettings() map[string]string {
	ret := map[string]string{}

	filePath := filepath.Join(config.Get().ProfilePath, "libtorrent.config")
	f, err := os.Open(filePath)
	if err != nil {
		return ret
	}
	defer f.Close()

	reReplace := regexp.MustCompile(`[^_\d\w=]`)
	reFind := regexp.MustCompile(`([_\d\w=]+)=(\w+)`)
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		l := scan.Text()

		l = strings.ReplaceAll(l, " ", "")
		if strings.HasPrefix(l, "#") {
			continue
		}

		l = reReplace.ReplaceAllString(l, "")
		res := reFind.FindStringSubmatch(l)
		if len(res) < 3 {
			continue
		}

		ret[res[1]] = res[2]
	}

	return ret
}

// StopNextFiles stops all torrents that wait for "next" playback
func (s *Service) StopNextFiles() {

	for _, t := range s.q.All() {
		if t.IsNextFile.Load() && t.PlayerAttached.Load() <= 0 {
			log.Infof("Stopping torrent '%s' as a not-needed next episode", t.Name())

			t.stopNextTimer()
			s.RemoveTorrent(ui.Background(), t, RemoveOptions{})
		}
	}

}

// IsWatchedFile ...
func IsWatchedFile(path string, size int64) bool {
	key := fmt.Sprintf("stored.watched_file.%s.%d", path, size)

	res, _ := database.GetCache().GetCachedBool(database.CommonBucket, key)
	return res
}

// SetWatchedFile ...
func SetWatchedFile(path string, size int64, watched bool) {
	key := fmt.Sprintf("stored.watched_file.%s.%d", path, size)

	database.GetCache().SetCachedBool(database.CommonBucket, storedWatchedFileExpiration, key, watched)
}

// trackersCount gives the number of trackers, freeing the copy of them Trackers() makes
func trackersCount(th lt.TorrentHandle) int {
	trackers := th.Trackers()
	defer lt.DeleteStdVectorAnnounceEntry(trackers)
	return int(trackers.Size())
}

// listenKey is the configuration the listen port and its mappings are made for
func listenKey(c *config.Configuration) string {
	return fmt.Sprint(c.ListenAutoDetectIP, "|", c.ListenInterfaces, "|", c.ListenAutoDetectPort, "|",
		c.ListenPortMin, "|", c.ListenPortMax, "|", c.DisableNATPMP)
}

// availableInterfaces is interfaceSettings that goes on without a chosen interface, as a VPN can come up after Elementum or go
// away. Until it is there nothing listens, and connections are only made through what was chosen: not around the VPN.
func (s *Service) availableInterfaces(natPMP, scanAll bool) (listen, outgoing []string, err error) {
	if listen, outgoing, err = s.interfaceSettings(natPMP, scanAll); err == nil {
		return listen, outgoing, nil
	}
	if outgoing = splitInterfaces(s.config.OutgoingInterfaces); len(outgoing) == 0 {
		outgoing = splitInterfaces(s.config.ListenInterfaces)
	}
	return nil, outgoing, err
}

// interfaceSettings gives the listen_interfaces and outgoing_interfaces values. With natPMP it renews the NAT-PMP
// mappings (scanAll: also searches gateways for local IPs without one), otherwise it uses the mappings there are.
// Must be called with updatingInterfaces locked.
func (s *Service) interfaceSettings(natPMP, scanAll bool) ([]string, []string, error) {
	listenInput := "0.0.0.0"
	if !s.config.ListenAutoDetectIP && strings.TrimSpace(s.config.ListenInterfaces) != "" {
		listenInput = s.config.ListenInterfaces
	}
	listenIPs, err := parseInterfaces(listenInput)
	if err != nil {
		return nil, nil, err
	}
	outgoing := []string{}
	for _, name := range splitInterfaces(s.config.OutgoingInterfaces) {
		ips, err := ip.InterfaceIPs(name)
		if err != nil {
			return nil, nil, err
		}
		// With an address the routes of the system decide where a connection goes, which can be around a VPN. With the name it
		// stays in the interface, but only a tunnel needs no route for that, and only in Linux libtorrent has the same names.
		if runtime.GOOS != "linux" || !ip.IsTunnel(name) {
			// Not the IPv6 one too: libtorrent takes turns with them, and half of the connections to IPv4 peers would fail
			name = ips[0].String()
		}
		outgoing = append(outgoing, name)
	}

	if key := listenKey(s.config); key != s.listenKey {
		// New listen settings: a new port, and the mappings for the old one go
		s.deletePortMappings()
		s.listenKey = key
		portMin, portMax := s.config.ListenPortMin, s.config.ListenPortMax
		if s.config.ListenAutoDetectPort {
			portMin, portMax = 6891, 6899
		}
		s.listenPort = portMin + rand.IntN(max(portMax-portMin, 0)+1)
	}

	if ip.InterfacesDenied() {
		listenIPs = routedListenIPs(listenIPs)
	}

	// Local IPs to map ports for, with the listen IP each belongs to
	localIPs := localListenIPs(listenIPs)
	if natPMP && s.config.ListenAutoDetectPort && !s.config.DisableNATPMP {
		s.mapPorts(localIPs, scanAll)
	}

	mapped := map[string][]int{}
	s.mappedPorts.Range(func(key, value any) bool {
		if listenIP, ok := localIPs[key.(string)]; ok {
			mapped[listenIP.String()] = append(mapped[listenIP.String()], value.(PortMapping).Port)
		}
		return true
	})

	return listenAddrs(listenIPs, mapped, s.listenPort), outgoing, nil
}

// listenAddrs makes listen_interfaces entries: each listen IP with its NAT-PMP mapped ports, or with the fallback port.
// A wildcard IP listens on all of them, so with one there the other IPs are left out (some routers fail with both).
func listenAddrs(listenIPs []net.IP, mapped map[string][]int, fallback int) []string {
	if slices.ContainsFunc(listenIPs, net.IP.IsUnspecified) {
		listenIPs = slices.DeleteFunc(slices.Clone(listenIPs), func(i net.IP) bool { return !i.IsUnspecified() })
	}

	ret := []string{}
	for _, listenIP := range listenIPs {
		ports := mapped[listenIP.String()]
		if len(ports) == 0 {
			ports = []int{fallback}
		}
		for _, port := range ports {
			ret = append(ret, net.JoinHostPort(listenIP.String(), strconv.Itoa(port)))
		}
	}

	slices.Sort(ret)
	return slices.Compact(ret)
}

func setInterfaceSettings(settings lt.SettingsPack, listenInterfaces, outgoingInterfaces []string) {
	settings.SetStr("listen_interfaces", strings.Join(listenInterfaces, ","))
	settings.SetStr("outgoing_interfaces", strings.Join(outgoingInterfaces, ","))
	log.Infof("Libtorrent listen_interfaces set to: %s, outgoing_interfaces: %s", strings.Join(listenInterfaces, ","), strings.Join(outgoingInterfaces, ","))
}

// mapPorts renews the NAT-PMP mapping of each local IP, keeping its port. Local IPs without a working mapping get
// one from the gateways when scanAll is set or their mapping just failed: asking for their old port or listenPort.
func (s *Service) mapPorts(localIPs map[string]net.IP, scanAll bool) {
	// Mappings of local IPs we do not listen on anymore
	s.mappedPorts.Range(func(key, value any) bool {
		if _, ok := localIPs[key.(string)]; !ok {
			s.mappedPorts.Delete(key)
			mapping := value.(PortMapping)
			deleteNatPort(mapping.Client, mapping.Port)
		}
		return true
	})

	var wg sync.WaitGroup
	for local := range localIPs {
		wg.Go(func() {
			want := s.listenPort
			if value, ok := s.mappedPorts.Load(local); ok {
				mapping := value.(PortMapping)
				port, err := tryNatPort(mapping.Client, mapping.Request)
				if err == nil {
					if port != mapping.Port {
						log.Warningf("NAT-PMP gateway %s changed port %d to %d for %s", mapping.Gateway, mapping.Port, port, local)
						mapping.Port = port
						s.mappedPorts.Store(local, mapping)
					}
					return
				}
				log.Warningf("NAT-PMP renewal of port %d via %s for %s failed: %v", mapping.Port, mapping.Gateway, local, err)
				s.mappedPorts.Delete(local)
				want = mapping.Port
			} else if !scanAll {
				return
			}

			if mapping := s.getNatPort(net.ParseIP(local), want); mapping.Port > 0 {
				s.mappedPorts.Store(local, mapping)
			}
		})
	}
	wg.Wait()
}

func (s *Service) getNatPort(local net.IP, port int) PortMapping {
	gateways := ip.GetPossibleGateways(local)
	var wg sync.WaitGroup
	wg.Add(len(gateways))

	var mu sync.Mutex
	var ret PortMapping
	var errs []string

	for _, gw := range gateways {
		go func(gw net.IP) {
			defer wg.Done()
			nat := natpmp.NewClientWithTimeout(gw, 1500*time.Millisecond)

			request := port
			tryPort, err := tryNatPort(nat, request)
			if err != nil && gatewayAnswered(err) {
				// Some gateways do not let us pick the port, ask for any
				request = 0
				tryPort, err = tryNatPort(nat, request)
			}

			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", gw, err))
				return
			}
			ret = PortMapping{Gateway: gw, Client: nat, Port: tryPort, Request: request}
		}(gw)
	}
	wg.Wait()

	// Most probed gateways are guesses, so per-gateway failures are expected and only summarized
	if ret.Port > 0 {
		log.Infof("NAT-PMP mapped port %d for %s via gateway %s", ret.Port, local, ret.Gateway)
	} else {
		log.Debugf("NAT-PMP not available for %s: %s", local, strings.Join(errs, "; "))
	}

	return ret
}

// gatewayAnswered tells a gateway that refused the port from one that is not there (most probed ones are guesses):
// asking that one again for any port would only wait for the timeout again
func gatewayAnswered(err error) bool {
	var opErr *net.OpError
	// shortcut: go-nat-pmp has no timeout error type, matches its message; use the type if it gets one
	return !errors.As(err, &opErr) && !strings.Contains(err.Error(), "Timed out")
}

// deletePortMappings is deleting all existing port mappings from NAT gateways
func (s *Service) deletePortMappings() {
	var wg sync.WaitGroup
	s.mappedPorts.Range(func(key, value any) bool {
		wg.Add(1)

		go func(mapping PortMapping) {
			defer wg.Done()
			if mapping.Client == nil {
				return
			}

			log.Infof("Deleting port mapping: %d", mapping.Port)
			deleteNatPort(mapping.Client, mapping.Port)
		}(value.(PortMapping))
		return true
	})
	wg.Wait()
	s.mappedPorts.Clear()
}

func deleteNatPort(nat *natpmp.Client, port int) {
	_, err := nat.AddPortMapping("tcp", port, port, 0)
	if err != nil {
		log.Errorf("failed to delete TCP mapping: %v", err)
	}

	_, err = nat.AddPortMapping("udp", port, port, 0)
	if err != nil {
		log.Errorf("failed to delete UDP mapping: %v", err)
	}
}

func tryNatPort(nat *natpmp.Client, port int) (int, error) {
	tcp, err := nat.AddPortMappingWithDuration("tcp", port, port, 60*time.Second)
	if err != nil {
		return 0, fmt.Errorf("TCP mapping: %w", err)
	}

	udp, err := nat.AddPortMappingWithDuration("udp", port, port, 60*time.Second)
	if err != nil {
		return 0, fmt.Errorf("UDP mapping: %w", err)
	}

	if tcp.InternalPort != tcp.MappedExternalPort || udp.InternalPort != udp.MappedExternalPort {
		// Mapping is unusable for us, release it instead of leaving it until lifetime expires
		deleteNatPort(nat, int(tcp.InternalPort))
	}
	if tcp.InternalPort != tcp.MappedExternalPort {
		return 0, fmt.Errorf("TCP internal (%d) and external (%d) ports do not match", tcp.InternalPort, tcp.MappedExternalPort)
	}
	if udp.InternalPort != udp.MappedExternalPort {
		return 0, fmt.Errorf("UDP internal (%d) and external (%d) ports do not match", udp.InternalPort, udp.MappedExternalPort)
	}

	if tcp.InternalPort != udp.InternalPort {
		log.Debugf("WARN: TCP (%v) and UDP (%v) ports do not match, using TCP", tcp.InternalPort, udp.InternalPort)
	}

	return int(tcp.MappedExternalPort), nil
}

// localListenIPs gives the local IPs to map ports for, with the listen IP each belongs to:
// a wildcard listen IP stands for all local VPN/LAN IPs
func localListenIPs(listenIPs []net.IP) map[string]net.IP {
	ret := map[string]net.IP{}
	for _, listenIP := range listenIPs {
		localIPs := []net.IP{listenIP}
		if listenIP.Equal(net.IPv4zero) {
			ips, _ := ip.LocalIPs()
			if ips = slices.DeleteFunc(ips, func(i net.IP) bool { return !i.IsPrivate() }); len(ips) > 0 {
				localIPs = ips
			}
		}
		for _, localIP := range localIPs {
			ret[localIP.String()] = listenIP
		}
	}
	return ret
}

// routedListenIPs replaces wildcard listen IPs with the local IP the system routes through. libtorrent 1.2 listens on
// each interface address instead of a wildcard, so without the interface list it would not listen at all.
// The wildcards stay when there is no route yet, the next updateInterfaces() looks again.
func routedListenIPs(listenIPs []net.IP) []net.IP {
	ret := []net.IP{}
	for _, listenIP := range listenIPs {
		if !listenIP.IsUnspecified() {
			ret = append(ret, listenIP)
			continue
		}
		// Documentation addresses: only the route is looked up, nothing is sent
		host := "192.0.2.1"
		if listenIP.To4() == nil {
			host = "2001:db8::1"
		}
		if addr, err := ip.LocalIPFor(host); err == nil && addr.IsGlobalUnicast() {
			ret = append(ret, addr)
		}
	}
	if len(ret) == 0 {
		return listenIPs
	}
	return ret
}

// disableDeniedNotifier turns off libtorrent's IP notifier where it cannot work: its exception pauses the session
// before it starts listening. Elsewhere it has to stay, it reopens wildcard listeners when the network changes.
func disableDeniedNotifier(settings lt.SettingsPack) {
	if ip.InterfacesDenied() {
		settings.SetBool("enable_ip_notifier", false)
	}
}

// splitInterfaces splits a setting with names of interfaces or IP addresses. Names in Windows have spaces, like "Ethernet 2".
func splitInterfaces(input string) (names []string) {
	for name := range strings.SplitSeq(input, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func parseInterfaces(input string) ([]net.IP, error) {
	ret := []net.IP{}
	for _, name := range splitInterfaces(input) {
		ips, err := ip.InterfaceIPs(name)
		if err != nil {
			return nil, err
		}
		ret = append(ret, ips...)
	}
	return ret, nil
}
