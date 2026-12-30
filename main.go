package main

import (
	"expvar"
	"fmt"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/anacrolix/sync"
	"github.com/anacrolix/tagflag"
	"github.com/op/go-logging"
	"gopkg.in/natefinch/lumberjack.v2"

	"github.com/elgatito/elementum/api"
	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/broadcast"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/exit"
	"github.com/elgatito/elementum/iptv"
	"github.com/elgatito/elementum/library"
	"github.com/elgatito/elementum/lockfile"
	"github.com/elgatito/elementum/mdblist"
	"github.com/elgatito/elementum/providers"
	"github.com/elgatito/elementum/proxy"
	"github.com/elgatito/elementum/repository"
	"github.com/elgatito/elementum/scrob"
	"github.com/elgatito/elementum/simkl"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/trakt"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/ident"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/util/mdns"
	"github.com/elgatito/elementum/xbmc"
)

var (
	log        = logging.MustGetLogger("main")
	logPath    = "" // where the shared library's output goes, for the add-on to follow
	fileLogger *lumberjack.Logger
	console    io.Writer
)

func init() {
	sync.Enable()
}

func ensureSingleInstance(conf *config.Configuration) (lock *lockfile.LockFile, err error) {
	// Avoid killing any process when running as a shared library
	if exit.IsShared {
		return
	}

	file := filepath.Join(conf.Info.Profile, ".lockfile")
	lock, err = lockfile.New(file)
	if err != nil {
		log.Critical("Unable to initialize lockfile:", err)
		return
	}
	var pid int
	var p *os.Process
	pid, err = lock.Lock()
	if pid <= 0 {
		if err = os.Remove(lock.File); err != nil {
			log.Critical("Unable to remove lockfile")
			return
		}
		_, err = lock.Lock()
	} else if err != nil {
		log.Warningf("Unable to acquire lock %q: %v, killing...", lock.File, err)
		p, err = os.FindProcess(pid)
		if err != nil {
			log.Warning("Unable to find other process:", err)
			return
		}
		if err = p.Kill(); err != nil {
			log.Critical("Unable to kill other process:", err)
			return
		}
		if err = os.Remove(lock.File); err != nil {
			log.Critical("Unable to remove lockfile")
			return
		}
		_, err = lock.Lock()
	}
	return
}

func stopLogging() {
	if fileLogger != nil {
		log.Infof("Stopping file logger")
		fileLogger.Close()
		fileLogger = nil
	}
	config.LogFile.Close()
}

// setupLogging writes the log to the console and to Elementum's own file, which opens once the settings are known.
// With -logPath it goes only to that file.
func setupLogging() {
	console = os.Stdout
	var err error
	if config.Args.LogPath != "" {
		if err = config.LogFile.Open(config.Args.LogPath, 5); err == nil {
			console = io.Discard
		}
	} else if logPath != "" && util.IsWritablePath(filepath.Dir(logPath)) == nil {
		fileLogger = &lumberjack.Logger{
			Filename:   logPath,
			MaxSize:    10, // Size in Megabytes
			MaxBackups: 5,
		}
		console = fileLogger
	}
	// net/http reports the panics of its handlers there
	stdlog.SetOutput(io.MultiWriter(config.LogFile, os.Stderr))

	// Make sure we reset to initial state before configuring logger instance
	logging.Reset()
	logging.SetFormatter(logging.MustStringFormatter(
		`%{color}%{level:.4s}  %{module:-12s} ▶ %{shortfunc:-15s}  %{color:reset}%{message}`,
	))
	logging.SetBackend(
		logging.NewBackendFormatter(logging.NewLogBackend(config.LogFile, "", 0), logging.MustStringFormatter(
			`%{time:2006-01-02 15:04:05.000} %{level:.4s}  %{module:-12s} ▶ %{shortfunc:-15s}  %{message}`,
		)),
		logging.NewLogBackend(console, "", 0))

	if err != nil {
		log.Warningf("Could not write the log to %s, using the folder in the settings: %s", config.Args.LogPath, err)
		config.Args.LogPath = ""
	}
}

// debugVars is expvar.Handler without the command line: it has the login, and the debug bundle is uploaded to a public site.
func debugVars(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	sep := "{\n"
	expvar.Do(func(kv expvar.KeyValue) {
		if kv.Key != "cmdline" {
			fmt.Fprintf(w, "%s%q: %s", sep, kv.Key, kv.Value)
			sep = ",\n"
		}
	})
	fmt.Fprint(w, "\n}\n")
}

func main() {
	now := time.Now()

	// If running in shared library mode, parse Args from variable, provided by library caller.
	if !exit.IsShared || exit.Args == "" {
		tagflag.Parse(&config.Args)
	} else {
		if err := tagflag.ParseErr(&config.Args, strings.Fields(exit.Args)); err != nil {
			fmt.Printf("Error parsing CLI arguments: %s", err)
			exit.Exit(exit.ExitCodeError)
			return
		}
	}

	// Shared-library args are one space-joined string, so the addon passes the path in the environment instead.
	config.ApplyEnvConfigPath()

	if err := config.Init(); err != nil {
		fmt.Printf("Error initializing config: %s", err)
		exit.Exit(exit.ExitCodeError)
		return
	}

	// Make sure we are properly multithreaded.
	runtime.GOMAXPROCS(runtime.NumCPU())

	setupLogging()

	defer func() {
		stopLogging()

		if r := recover(); r != nil {
			log.Errorf("Got a panic: %s", r)
			log.Errorf("Stacktrace: \n" + string(debug.Stack()))
			exit.Exit(exit.ExitCodeError)
		}
	}()

	if exit.IsShared {
		log.Infof("Starting Elementum daemon in shared library mode")
	} else {
		log.Infof("Starting Elementum daemon")
	}
	log.Infof("Version: %s LibTorrent: %s Go: %s, Threads: %d", ident.GetVersion(), ident.GetTorrentVersion(), runtime.Version(), runtime.GOMAXPROCS(0))

	// Init default XBMC connections
	xbmc.Init(config.Args.ServerExternalIP)

	conf, err := config.Reload()
	if err != nil || conf == nil {
		log.Errorf("Could not get addon configuration: %s", err)
		exit.Exit(exit.ExitCodeError)
		return
	}

	xbmc.KodiVersion = conf.Platform.Kodi

	log.Infof("Addon: %s v%s", conf.Info.ID, conf.Info.Version)

	lock, err := ensureSingleInstance(conf)
	if err != nil {
		if lock != nil {
			log.Warningf("Unable to acquire lock %q: %s, exiting...", lock.File, err)
		} else {
			log.Warningf("Unable to acquire lock: %s, exiting...", err)
		}
		exit.Exit(exit.ExitCodeError)
	}
	if lock != nil {
		defer lock.Unlock()
	}

	db, err := database.InitStormDB(conf)
	if err != nil {
		log.Errorf("Could not open application database: %s", err)
		exit.Exit(exit.ExitCodeError)
		return
	}

	cacheDB, errCache := database.InitCacheDB(conf)
	if errCache != nil {
		log.Errorf("Could not open cache database: %s", errCache)
		exit.Exit(exit.ExitCodeError)
		return
	}

	s := bittorrent.NewService()

	var shutdown = func(code int) {
		// Kodi, a signal and the API can ask for it at the same time
		if s == nil || !s.Closer.Set() {
			return
		}

		// Set global Closer
		broadcast.Closer.Set()

		log.Infof("Shutting down with code %d ...", code)
		proxy.StopProxy()
		library.CloseLibrary()
		s.Close(true)

		db.Close()
		cacheDB.Close()

		// Wait until service is finally stopped
		<-s.CloserNotifier.C()

		log.Info("Goodbye")

		if lock != nil {
			lock.Unlock()
		}

		// If we don't give an exit code - python treat as well done and not
		// restarting the daemon. So when we come here from Signal -
		// we should properly exit with non-0 exitcode.
		exit.Exit(code)
	}

	var watchParentProcess = func() {
		for {
			if os.Getppid() == 1 {
				log.Warning("Parent shut down, shutting down too...")
				go shutdown(exit.ExitCodeSuccess)
				break
			}
			time.Sleep(1 * time.Second)
		}
	}
	// If we run in server mode - then we do not need to watch for parent (Kodi) process
	if !config.Get().ServerMode {
		go watchParentProcess()
	}

	// Make sure HTTP mux is empty
	http.DefaultServeMux = new(http.ServeMux)

	// Debug handlers
	http.HandleFunc("/debug/pprof/", pprof.Index)
	http.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	http.HandleFunc("/debug/pprof/profile", pprof.Profile)
	http.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	http.HandleFunc("/debug/pprof/trace", pprof.Trace)
	http.HandleFunc("/debug/perf", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
		perf.WriteEventsTable(w)
	})
	http.HandleFunc("/debug/lockTimes", func(w http.ResponseWriter, r *http.Request) {
		sync.PrintLockTimes(w)
	})
	http.HandleFunc("/debug/vars", debugVars)

	http.Handle("/", api.Routes(s, shutdown, console, config.LogFile))

	http.Handle("/files/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		handler := http.StripPrefix("/files/", http.FileServer(bittorrent.NewTorrentFS(s, r)))
		handler.ServeHTTP(w, r)
	}))

	if config.Args.ConfigPath != "" {
		go config.WatchSettingsFile(config.Args.ConfigPath, config.SettingsPollInterval, s.Closer.C(), func() {
			s.Reconfigure()
			library.RequestJellyfinSync() // the folder or Elementum's address may have changed
		})
	}

	if config.Get().GreetingEnabled {
		ui.Toast("LOCALIZE[30208]")
	}

	sigc := make(chan os.Signal, 2)
	signal.Notify(sigc,
		syscall.SIGHUP,
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGQUIT)
	signal.Ignore(syscall.SIGPIPE, syscall.SIGILL)
	defer close(sigc)

	go func() {
		closer := s.Closer.C()

		for {
			select {
			case <-closer:
				return
			case <-exit.Closer.C():
				shutdown(exit.ExitCodeSuccess)
			case <-sigc:
				log.Infof("Initiating shutdown after receiving signal")
				shutdown(exit.ExitCodeError)
			}
		}
	}()

	kodiStartup := func() {
		xbmcHost, _ := xbmc.GetLocalXBMCHost()
		if xbmcHost == nil || !xbmcHost.Ping() {
			return
		}

		if repository.CheckRepository(xbmcHost, conf.SkipRepositorySearch, config.Get().Info.Path) {
			// Wait until repository is available before using it
			for i := 0; i <= 30; i++ {
				if ip.TestRepositoryURL() == nil {
					break
				}

				time.Sleep(1 * time.Second)
			}

			log.Info("Updating Kodi add-on repositories... ")
			xbmcHost.UpdateAddonRepos()
			// Only users who asked for Kodi provider add-ons need the Burst add-on.
			go repository.CheckBurst(xbmcHost, conf.SkipBurstSearch || !providers.UseAddons(), config.AddonIcon())
		}

		xbmcHost.DialogProgressBGCleanup()
		xbmcHost.ResetRPC()
	}
	go kodiStartup()

	// File mode can start before Kodi: wait for it once, then run the Kodi-dependent startup that was skipped.
	if h, _ := xbmc.GetLocalXBMCHost(); h == nil && config.Args.ConfigPath != "" {
		go func() {
			for {
				select {
				case <-s.Closer.C():
					return
				case <-time.After(10 * time.Second):
				}
				// Kodi opens JSON-RPC before the add-on service: wait for both.
				xbmc.ProbeLocalHost()
				if !config.KodiConnected() {
					continue
				}
				log.Info("Kodi appeared, running Kodi startup")
				go kodiStartup() // its ping has no deadline, it must not hold up the library
				library.InitKodi()
				return
			}
		}()
	}

	tracker.Register(trakt.NewProvider())
	tracker.Register(simkl.NewProvider())
	tracker.Register(mdblist.NewProvider())
	tracker.Register(scrob.NewProvider())

	go library.Init()
	go tracker.TokenRefreshHandler()
	go iptv.RefreshHandler()
	go db.MaintenanceRefreshHandler()
	go cacheDB.MaintenanceRefreshHandler()
	go util.FreeMemoryGC()

	localAddress := fmt.Sprintf("%s:%d", config.Args.LocalHost, config.Args.LocalPort)
	log.Infof("Prepared in %s", time.Since(now))
	log.Infof("Starting HTTP server at %s", localAddress)

	exit.Server = &http.Server{
		Addr:    localAddress,
		Handler: nil,
	}

	if config.Get().LocalDiscovery {
		if host := config.Args.LocalHost; host == "localhost" || net.ParseIP(host).IsLoopback() {
			log.Warningf("Not available at %s: the server listens only on %s", mdns.Name, host)
		} else {
			log.Infof("Web UI for the local network: http://%s:%d", mdns.Name, config.Args.LocalPort)
			go mdns.Serve(host, s.Closer.C())
		}
	}

	if err = exit.Server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		exit.Panic(err)
		return
	}

	if !exit.IsShared {
		os.Exit(exit.Code)
	}
}
