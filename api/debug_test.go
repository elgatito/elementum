package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
)

func TestDebugVarsHideTheCommandLine(t *testing.T) {
	w := httptest.NewRecorder()
	debugVars(w, nil)
	vars := map[string]any{}
	if err := json.Unmarshal(w.Body.Bytes(), &vars); err != nil {
		t.Fatal(err)
	}
	if vars["memstats"] == nil || vars["cmdline"] != nil {
		t.Errorf("memstats %v, cmdline %v", vars["memstats"] != nil, vars["cmdline"])
	}
}

// The pages for developers need the login too, and none shows the command line, where the login is.
func TestDebugPagesNeedTheLogin(t *testing.T) {
	login, password := config.Args.LocalLogin, config.Args.LocalPassword
	config.Args.LocalLogin, config.Args.LocalPassword = "me", "secret"
	defer func() { config.Args.LocalLogin, config.Args.LocalPassword = login, password }()
	r := gin.New()
	r.Use(Auth())
	debugRoutes(r)
	for page, want := range map[string]int{
		"/debug/vars": 200, "/debug/perf": 200, "/debug/lockTimes": 200, "/debug/pprof/": 200, "/debug/pprof/goroutine?debug=1": 200,
		"/debug/pprof/cmdline": 404,
	} {
		for _, signedIn := range []bool{false, true} {
			req := httptest.NewRequest(http.MethodGet, page, nil)
			code := http.StatusUnauthorized
			if signedIn {
				req.SetBasicAuth("me", "secret")
				code = want
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != code || strings.Contains(w.Body.String(), os.Args[0]+"\x00") {
				t.Errorf("%s, signed in %v: %d, want %d", page, signedIn, w.Code, code)
			}
		}
	}
}
