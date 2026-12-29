package bittorrent

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"
)

func DebugAll(s *Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		ctx.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")

		writeHeader(ctx.Writer, "Torrent Client")
		writeResponse(ctx.Writer, "/info")

		writeHeader(ctx.Writer, "Debug Perf")
		writeResponse(ctx.Writer, "/debug/perf")

		writeHeader(ctx.Writer, "Debug LockTimes")
		writeResponse(ctx.Writer, "/debug/lockTimes")

		writeHeader(ctx.Writer, "Debug GoRoutines")
		writeResponse(ctx.Writer, "/debug/pprof/goroutine?debug=1")

		writeHeader(ctx.Writer, "Debug Vars")
		writeResponse(ctx.Writer, "/debug/vars")
	}
}

// DebugBundle ...
func DebugBundle(s *Service) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		defer perf.ScopeTimer()()

		now := time.Now()
		fileName := fmt.Sprintf("bundle_%d_%d_%d_%d_%d.log", now.Year(), now.Month(), now.Day(), now.Hour(), now.Minute())
		ctx.Writer.Header().Set("Content-Disposition", "attachment; filename="+fileName)
		ctx.Writer.Header().Set("Content-Type", "text/plain")

		writeHeader(ctx.Writer, "Torrent Client")
		writeResponse(ctx.Writer, "/info")

		writeHeader(ctx.Writer, "Debug Perf")
		writeResponse(ctx.Writer, "/debug/perf")

		writeHeader(ctx.Writer, "Debug LockTimes")
		writeResponse(ctx.Writer, "/debug/lockTimes")

		writeHeader(ctx.Writer, "Debug GoRoutines")
		writeResponse(ctx.Writer, "/debug/pprof/goroutine?debug=1")

		writeHeader(ctx.Writer, "Debug Vars")
		writeResponse(ctx.Writer, "/debug/vars")

		// Elementum's own log, when it does not write to Kodi's: a server or Docker, often without Kodi.
		if config.Args.LogPath != "" {
			writeHeader(ctx.Writer, "elementum.log")
			if err := writeTail(ctx.Writer, config.Args.LogPath, maxOwnLog); err != nil {
				fmt.Fprintln(ctx.Writer, err)
			}
		}

		xbmcHost, err := xbmc.GetXBMCHostWithContext(ctx)
		if err != nil || xbmcHost == nil {
			log.Infof("Could not find attached Kodi: %v", err)
			return
		}
		writeHeader(ctx.Writer, "kodi.log")
		logFile, err := os.Open(xbmcHost.TranslatePath("special://logpath/kodi.log"))
		if err != nil {
			log.Debug("Could not open kodi.log locally, trying to get it from Kodi")
			ctx.Writer.Write(xbmcHost.GetKodiLog())
			return
		}
		defer logFile.Close()
		io.Copy(ctx.Writer, logFile)
	}
}

// shortcut: only the end of the log, as it grows to 10 MB and paste services refuse that; upload in parts if it is too little.
const maxOwnLog = 512 << 10

// writeTail writes the last limit bytes of a file.
func writeTail(w io.Writer, path string, limit int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > limit {
		if _, err := f.Seek(-limit, io.SeekEnd); err != nil {
			return err
		}
	}
	_, err = io.Copy(w, io.LimitReader(f, limit)) // the log grows meanwhile
	return err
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
