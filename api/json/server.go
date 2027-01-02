// Package jsonapi is the JSON API under /api. openapi.yaml is the contract; api.gen.go is generated from it.
package jsonapi

//go:generate go tool oapi-codegen -config oapi-codegen.yaml openapi.yaml

import (
	"crypto/subtle"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/asdine/storm/v3"
	"github.com/gin-gonic/gin"
	"github.com/op/go-logging"

	"github.com/elgatito/elementum/bittorrent"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/database"
	"github.com/elgatito/elementum/tracker"
	"github.com/elgatito/elementum/util/ident"
)

var log = logging.MustGetLogger("jsonapi")

// routes is the whole engine, for the add-on routes that settings buttons run.
var routes http.Handler

var (
	//go:embed openapi.yaml
	spec []byte
	//go:embed docs.html
	docs []byte
)

// Server implements ServerInterface. Handlers answer through c.JSON, c.Status or fail.
type Server struct{}

// Register mounts /api, the spec and /api/docs on the engine. Playback runs its torrents on s.
func Register(r *gin.Engine, s *bittorrent.Service) {
	sessions.bts, routes = s, r
	r.GET("/api/docs", func(c *gin.Context) { c.Data(http.StatusOK, "text/html; charset=utf-8", docs) })
	r.GET("/api/openapi.yaml", func(c *gin.Context) { c.Data(http.StatusOK, "application/yaml", spec) })

	// Auth is a group middleware, not GinServerOptions.Middlewares, so it runs before parameter parsing.
	// Upstream errors can hold URLs with api keys, so a panic is only logged.
	recovery := gin.CustomRecovery(func(c *gin.Context, err any) {
		log.Errorf("panic in %s %s: %v", c.Request.Method, c.Request.URL.Path, err)
		abort(c, http.StatusInternalServerError, ErrorCodeInternalError, "internal error")
	})
	group := r.Group("/api", recovery, basicAuth)
	paramError := func(c *gin.Context, err error, status int) {
		if isLink(c) {
			fail(c, forbidden) // every stream link rejection looks the same
			return
		}
		abort(c, status, ErrorCodeBadRequest, err.Error())
	}
	RegisterHandlersWithOptions(group, Server{}, GinServerOptions{ErrorHandler: paramError})
	// The Web UI's copy, outside /api: the login the browser has for /web applies there, and other web sites are refused.
	RegisterHandlersWithOptions(r.Group("/webui", recovery), webUI{}, GinServerOptions{ErrorHandler: paramError})
	// OpenAPI 3.0 can't declare HEAD; the stream handler serves it like GET (players probe with it).
	w := &ServerInterfaceWrapper{Handler: Server{}, ErrorHandler: paramError}
	group.HEAD("/stream/:id/:file_index", w.GetStream)
	group.HEAD("/iptv/stream/:token/:file", w.GetIptvStream)
	group.HEAD("/hls/:token/:file", w.GetHls)
	// Jellyfin's server probes play URLs with HEAD or GET.
	group.HEAD("/play/movies/:tmdb_id", w.PlayMovie)
	group.HEAD("/play/shows/:tmdb_id/seasons/:season/episodes/:episode", w.PlayEpisode)

	// Without handlers gin still writes its plain 404 for other paths, so Kodi routes are unaffected.
	r.NoRoute(func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, "/api/") {
			abort(c, http.StatusNotFound, ErrorCodeNotFound, "not found")
		}
	})
}

// isLink tells the routes authorized by a signed link, not by Basic auth.
func isLink(c *gin.Context) bool {
	p := c.FullPath()
	return strings.HasPrefix(p, "/api/stream/") || strings.HasPrefix(p, "/api/hls/") || strings.HasPrefix(p, "/api/iptv/stream/") || strings.HasPrefix(p, "/api/play/")
}

// basicAuth checks the same credentials as the Kodi routes, but answers with a JSON 401 and
// no WWW-Authenticate header, so browsers show no login popup. /stream and /play are authorized by their signed links.
func basicAuth(c *gin.Context) {
	if !isLink(c) && !LoggedIn(c.Request) {
		abort(c, http.StatusUnauthorized, ErrorCodeUnauthorized, "invalid credentials")
		return
	}
	c.Next()
}

// LoggedIn tells whether a request has the login and password of Elementum, or none are set. Either of them can be empty.
func LoggedIn(r *http.Request) bool {
	login, password := config.Args.LocalLogin, config.Args.LocalPassword
	if login == "" && password == "" {
		return true
	}
	u, p, ok := r.BasicAuth()
	return ok && subtle.ConstantTimeCompare([]byte(u), []byte(login))&subtle.ConstantTimeCompare([]byte(p), []byte(password)) == 1
}

func abort(c *gin.Context, status int, code ErrorCode, message string) {
	c.AbortWithStatusJSON(status, newError(code, message))
}

func newError(code ErrorCode, message string) Error {
	return Error{Error: ErrorBody{Code: code, Message: message}}
}

// failure is an error response.
type failure struct {
	status int
	body   Error
}

func failed(status int, code ErrorCode, message string) *failure {
	return &failure{status, newError(code, message)}
}

func bad(message string) *failure { return failed(http.StatusBadRequest, ErrorCodeBadRequest, message) }

func fail(c *gin.Context, f *failure) { c.AbortWithStatusJSON(f.status, f.body) }

// body decodes the JSON request body; on a malformed one it answers 400 and returns nil.
func body[T any](c *gin.Context) *T {
	var b T
	if err := c.ShouldBindJSON(&b); err != nil {
		fail(c, bad(err.Error()))
		return nil
	}
	return &b
}

// checkParams returns a bad_request failure when page is below 1, limit is outside 1-100, or an enum
// is not a known value, else nil. The generated binding checks none of these. Nil optional enums are skipped.
func checkParams(page, limit *int, enums ...interface{ Valid() bool }) *failure {
	if limit != nil && (*limit < 1 || *limit > 100) {
		return bad("limit must be between 1 and 100")
	}
	if page != nil && *page < 1 {
		return bad("page must be 1 or more")
	}
	for _, v := range enums {
		rv := reflect.ValueOf(v)
		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			continue // unset optional enum
		}
		if !v.Valid() {
			return bad(fmt.Sprintf("invalid value %q", reflect.Indirect(rv).Interface()))
		}
	}
	return nil
}

// GetSystemInfo reports the version, auth and tracker state. It never starts a tracker login.
func (Server) GetSystemInfo(c *gin.Context) {
	info := SystemInfo{
		Version:      ident.GetVersion(),
		AuthRequired: config.Args.LocalLogin != "" || config.Args.LocalPassword != "",
		Language:     config.Get().Language,

		KodiConnected:  config.KodiConnected(),
		SettingsSource: SystemInfoSettingsSource(config.SettingsSource()),
	}
	if l := appLanguage(); l != "" {
		info.AppLanguage = &l
	}
	if t := appTheme(); t != "" {
		info.AppTheme = &t
	}
	if p := tracker.Selected(); p != nil {
		info.Tracker = trackerInfo(p)
	}
	c.JSON(http.StatusOK, info)
}

// The apps' language and theme are in the main database: clearing the cache must not reset them.
const appBucket, appLanguageKey, appThemeKey = "Apps", "language", "theme"

// appLanguage is the language chosen for the apps, "auto" when each follows its device, "" when none was chosen yet.
func appLanguage() (lang string) {
	if err := database.GetStormDB().Get(appBucket, appLanguageKey, &lang); err != nil && !errors.Is(err, storm.ErrNotFound) {
		log.Warningf("Could not read the language of the apps: %s", err)
	}
	return lang
}

// SetAppLanguage keeps the language for all connected apps.
func (Server) SetAppLanguage(c *gin.Context) {
	b := body[AppLanguage](c)
	if b == nil {
		return
	}
	if b.Language != "auto" {
		if _, f := langArg(&b.Language); f != nil {
			fail(c, f)
			return
		}
	}
	if err := database.GetStormDB().Set(appBucket, appLanguageKey, b.Language); err != nil {
		fail(c, failed(http.StatusInternalServerError, ErrorCodeInternalError, err.Error()))
		return
	}
	c.Status(http.StatusNoContent)
}

// appTheme is the theme chosen for the apps, "" when none was chosen yet.
func appTheme() (theme ThemeName) {
	if err := database.GetStormDB().Get(appBucket, appThemeKey, &theme); err != nil && !errors.Is(err, storm.ErrNotFound) {
		log.Warningf("Could not read the theme of the apps: %s", err)
	}
	return theme
}

// SetAppTheme keeps the theme for all connected apps.
func (Server) SetAppTheme(c *gin.Context) {
	b := body[AppTheme](c)
	if b == nil {
		return
	}
	if f := checkParams(nil, nil, b.Theme); f != nil {
		fail(c, f)
		return
	}
	if err := database.GetStormDB().Set(appBucket, appThemeKey, b.Theme); err != nil {
		fail(c, failed(http.StatusInternalServerError, ErrorCodeInternalError, err.Error()))
		return
	}
	c.Status(http.StatusNoContent)
}

// trackerInfo only checks stored tokens/keys (Authorized); trakt.Authorized() would start a login.
func trackerInfo(p tracker.Provider) *TrackerInfo {
	return &TrackerInfo{Id: p.ID(), Name: p.Name(), Authorized: p.Authorized(), Logins: tracker.Logins(p.ID())}
}
