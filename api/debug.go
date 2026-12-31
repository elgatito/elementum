package api

import (
	"expvar"
	"fmt"
	"net/http"
	"net/http/pprof"
	"os"

	"github.com/anacrolix/missinggo/perf"
	"github.com/anacrolix/sync"
	"github.com/gin-gonic/gin"
)

// debugRoutes adds the pages for developers. They tell nothing of the command line, which has the login: the debug
// bundle is uploaded to a public site.
func debugRoutes(r *gin.Engine) {
	// Index has all profiles but these. Without its own route "cmdline" is unknown to it.
	r.GET("/debug/pprof/*name", func(ctx *gin.Context) {
		handler := pprof.Index
		switch ctx.Param("name") {
		case "/profile":
			handler = pprof.Profile
		case "/symbol":
			handler = pprof.Symbol
		case "/trace":
			handler = pprof.Trace
		}
		handler(ctx.Writer, ctx.Request)
	})
	r.GET("/debug/perf", func(ctx *gin.Context) {
		ctx.Header("Content-Type", "text/plain; charset=UTF-8")
		perf.WriteEventsTable(ctx.Writer)
	})
	r.GET("/debug/lockTimes", func(ctx *gin.Context) {
		if os.Getenv("PPROF_SYNC") == "" { // read by anacrolix/sync. Not always on: it makes each lock 200 times slower
			fmt.Fprintln(ctx.Writer, "Not measured, start Elementum with the environment variable PPROF_SYNC=times")
			return
		}
		sync.PrintLockTimes(ctx.Writer)
	})
	r.GET("/debug/vars", gin.WrapF(debugVars))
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
