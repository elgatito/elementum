package bittorrent

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"
)

func DebugAll(s *Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		ctx.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
		writeDebug(ctx.Writer)
	}
}

func writeDebug(w http.ResponseWriter) {
	writeHeader(w, "Torrent Client")
	writeResponse(w, "/info")

	writeHeader(w, "Debug Perf")
	writeResponse(w, "/debug/perf")

	writeHeader(w, "Debug LockTimes")
	writeResponse(w, "/debug/lockTimes")

	writeHeader(w, "Debug GoRoutines")
	writeResponse(w, "/debug/pprof/goroutine?debug=1")

	writeHeader(w, "Debug Vars")
	writeResponse(w, "/debug/vars")
}

// Paste services take up to 2 MB.
// shortcut: with ?tail=1 only the end of a log, upload in parts if it is too little.
const (
	maxOwnLog  = 512 << 10
	maxKodiLog = 1200 << 10
)

// DebugBundle answers the debug information with Kodi's log. Elementum's own log is there instead with ownLog or
// without Kodi, and next to it with -logPath: Kodi's log then has nothing of Elementum.
func DebugBundle(s *Service, ownLog bool) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		now := time.Now()
		fileName := fmt.Sprintf("bundle_%d_%d_%d_%d_%d.log", now.Year(), now.Month(), now.Day(), now.Hour(), now.Minute())
		ctx.Writer.Header().Set("Content-Disposition", "attachment; filename="+fileName)
		ctx.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
		writeDebug(ctx.Writer)

		writeLog := func(title string, r io.ReadSeeker, limit int64) {
			writeHeader(ctx.Writer, title)
			if ctx.Query("tail") == "" {
				limit = math.MaxInt64
			}
			if err := writeTail(ctx.Writer, r, limit); err != nil {
				fmt.Fprintln(ctx.Writer, err)
			}
		}

		var kodi io.ReadSeeker
		if !ownLog {
			kodi = openKodiLog(ctx)
		}
		if kodi == nil || config.Args.LogPath != "" {
			if f, err := os.Open(config.LogFile.Path()); err != nil {
				log.Warningf("Could not read the log: %s", err)
			} else {
				defer f.Close()
				writeLog("elementum.log", f, maxOwnLog)
			}
		}
		if kodi != nil {
			if f, ok := kodi.(io.Closer); ok {
				defer f.Close()
			}
			writeLog("kodi.log", kodi, maxKodiLog)
		}
	}
}

// openKodiLog returns the log of the Kodi a request is for, nil without one.
func openKodiLog(ctx *gin.Context) io.ReadSeeker {
	h, err := xbmc.GetXBMCHostWithContext(ctx)
	if err != nil || h == nil {
		log.Infof("Could not find attached Kodi: %v", err)
		return nil
	}
	// The path of another Kodi can be a file of the local one here
	if local, _ := xbmc.GetLocalXBMCHost(); local != nil && local.Host == h.Host {
		if f, err := os.Open(h.TranslatePath("special://logpath/kodi.log")); err == nil {
			return f
		}
		log.Debug("Could not open kodi.log locally, trying to get it from Kodi")
	}
	if b := h.GetKodiLog(); len(b) > 0 {
		return bytes.NewReader(b)
	}
	return nil
}

// writeTail writes the last limit bytes.
func writeTail(w io.Writer, r io.ReadSeeker, limit int64) error {
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if _, err := r.Seek(max(0, size-limit), io.SeekStart); err != nil {
		return err
	}
	lines := bufio.NewReader(io.LimitReader(r, limit)) // the log grows meanwhile
	for {
		line, err := lines.ReadBytes('\n')
		if _, err := w.Write(util.HideSecrets(line)); err != nil { // of Kodi's other add-ons as well
			return err
		}
		if err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
	}
}

func writeHeader(w http.ResponseWriter, title string) {
	w.Write([]byte("\n\n" + strings.Repeat("-", 70) + "\n"))
	w.Write([]byte(title))
	w.Write([]byte("\n" + strings.Repeat("-", 70) + "\n\n"))
}

func writeResponse(w http.ResponseWriter, url string) {
	w.Write([]byte("Response for url: " + url + "\n\n"))

	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s:%d%s", ip.GetLocalHost(), config.Args.LocalPort, url), nil)
	if err != nil {
		return
	}
	req.SetBasicAuth(config.Args.LocalLogin, config.Args.LocalPassword)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	io.Copy(w, resp.Body)
}
