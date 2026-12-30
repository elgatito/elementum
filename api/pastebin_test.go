package api

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
)

func TestPastebinLink(t *testing.T) {
	gin.SetMode(gin.TestMode)
	args, projects := config.Args, pasteProjects
	defer func() { config.Args, pasteProjects = args, projects }()

	// Elementum with a login, and three paste services: down, answering without a key, and a working one
	r := gin.New()
	r.Use(Auth())
	r.GET("/debug/bundle", func(c *gin.Context) { c.String(http.StatusOK, "the log"+c.Query("tail")+" api_key:[abc]") })
	r.POST("/cmd/paste/:type", PastebinLink)
	elementum := httptest.NewServer(r)
	defer elementum.Close()
	uploaded := ""
	mux := http.NewServeMux()
	mux.HandleFunc("/down", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	mux.HandleFunc("/nokey", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{}`) })
	mux.HandleFunc("/documents", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		uploaded = string(b)
		io.WriteString(w, `{"key":"abc"}`)
	})
	paste := httptest.NewServer(mux)
	defer paste.Close()

	host, port, _ := net.SplitHostPort(elementum.Listener.Addr().String())
	config.Args.LocalHost = host
	config.Args.LocalPort, _ = strconv.Atoi(port)
	config.Args.LocalLogin, config.Args.LocalPassword = "user", "secret"
	service := func(path string) PasteProject {
		return PasteProject{URL: paste.URL + path, BaseURL: paste.URL, IsRAW: true}
	}
	call := func(kind string) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, elementum.URL+"/cmd/paste/"+kind, nil)
		req.SetBasicAuth("user", "secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	pasteProjects = []PasteProject{service("/down"), service("/nokey"), service("/documents")}
	if code, link := call("bundle"); code != http.StatusOK || link != paste.URL+"/abc" || uploaded != "the log1 api_key:[***]" {
		t.Errorf("got %d %q, uploaded %q", code, link, uploaded)
	}
	uploaded = ""
	if code, _ := call("missing"); code != http.StatusBadGateway || uploaded != "" {
		t.Errorf("a missing page: got %d, uploaded %q", code, uploaded)
	}
	pasteProjects = pasteProjects[:2]
	if code, link := call("bundle"); code != http.StatusBadGateway {
		t.Errorf("no service works: got %d %q", code, link)
	}
}

func TestSecretsAreNotUploaded(t *testing.T) {
	for in, want := range map[string]string{
		"for show with map[api_key:[abc123] language:[en]] on https": "for show with map[api_key:[***] language:[en]] on https",
		"GET /3/movie?api_key=abc&language=en":                       "GET /3/movie?api_key=***&language=en",
		"http://tracker/announce?passkey=0123abc&x=1":                "http://tracker/announce?passkey=***&x=1",
		`{"access_token": "abc.def", "refresh_token":"ghi"}`:         `{"access_token": "***", "refresh_token":"***"}`,
		"map[Authorization:[Bearer abc.def] Accept:[*/*]]":           "map[Authorization:[Bearer ***] Accept:[*/*]]",
		"Simkl token refreshed, API key check passed":                "Simkl token refreshed, API key check passed",
	} {
		if got := string(secretRe.ReplaceAll([]byte(in), []byte("$1$2***"))); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}
