package repository

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
)

// Kodi asks for the list of add-ons, its checksum, images, zips and changelogs.
func TestAddonFiles(t *testing.T) {
	var down atomic.Bool // the site with lt2http
	content := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.Split(r.URL.Path, "/")[2]
		switch {
		case name == "context.elementum":
			http.NotFound(w, r)
		case name == "service.lt2http" && down.Load():
			http.Error(w, "try later", http.StatusServiceUnavailable)
		default:
			fmt.Fprintf(w, `<addon id="%s" name="x" version="1.2.3" provider-name="y"></addon>`, name)
		}
	}))
	defer content.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/elgatito/plugin.video.elementum/releases":
			fmt.Fprint(w, `[{"tag_name":"v0.1.2","body":"new things","published_at":"2026-12-30T10:00:00Z"},{"tag_name":"v0.1.1","body":"old things","published_at":"2026-11-01T10:00:00Z"}]`)
		case "/elgatito/plugin.video.elementum/releases/latest":
			fmt.Fprint(w, `{"tag_name":"v0.1.2","assets":[{"name":"plugin.video.elementum-0.1.2.zip","browser_download_url":"http://x/all.zip"},{"name":"notes.txt","browser_download_url":"http://x/n"}]}`)
		default:
			http.Error(w, `{"message":"rate limit"}`, http.StatusForbidden)
		}
	}))
	defer github.Close()

	defer func(c []string, g string) { contentURLs, githubAPI = c, g }(contentURLs, githubAPI)
	contentURLs, githubAPI = []string{dead.URL + "/", content.URL + "/"}, github.URL+"/"

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/repository/:user/:repository/*filepath", GetAddonFiles)
	ask := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/repository/elgatito/"+path, nil))
		return w
	}

	list := ask("plugin.video.elementum/addons.xml")
	ids := []int{}
	for _, id := range []string{"plugin.video.elementum", "script.elementum.burst", "service.lt2http"} {
		ids = append(ids, strings.Index(list.Body.String(), `id="`+id+`"`))
	}
	if list.Code != 200 || ids[0] < 0 || ids[1] < ids[0] || ids[2] < ids[1] || strings.Contains(list.Body.String(), "context.elementum") {
		t.Errorf("list: %d %s", list.Code, list.Body)
	}
	sum := ask("plugin.video.elementum/addons.xml.md5")
	if sum.Code != 200 || len(sum.Body.String()) != 32 || ask("plugin.video.elementum/addons.xml.md5").Body.String() != sum.Body.String() {
		t.Errorf("checksum: %d %s", sum.Code, sum.Body)
	}
	down.Store(true)
	if a, b := ask("plugin.video.elementum/addons.xml").Code, ask("plugin.video.elementum/addons.xml.md5").Code; a != 502 || b != 502 {
		t.Errorf("with an add-on that can't be read: %d and %d", a, b)
	}

	for path, want := range map[string]string{
		"plugin.video.elementum/icon.png":                         "302 https://raw.githubusercontent.com/elgatito/plugin.video.elementum/HEAD/icon.png",
		"service.lt2http/fanart.jpg":                              "302 https://raw.githubusercontent.com/ElementumOrg/service.lt2http/HEAD/fanart.jpg",
		"plugin.video.elementum/plugin.video.elementum-0.1.2.zip": "302 http://x/all.zip",
		"script.elementum.burst/script.elementum.burst-0.1.2.zip": "502 ", // GitHub refuses
		"plugin.video.elementum/other":                            "404 ",
	} {
		if w := ask(path); fmt.Sprintf("%d %s", w.Code, w.Header().Get("Location")) != want {
			t.Errorf("%s: %d %s, want %s", path, w.Code, w.Header().Get("Location"), want)
		}
	}
	if got := ask("plugin.video.elementum/changelog-0.1.2.txt").Body.String(); got != "plugin.video.elementum changelog\n======\n\n[B]v0.1.2[/B] - Dec 30 2026\nnew things\n\n[B]v0.1.1[/B] - Nov 1 2026\nold things\n\n" {
		t.Errorf("changelog: %q", got)
	}
}

func TestReleaseZip(t *testing.T) {
	r := &Release{Assets: []ReleaseAsset{{"plugin.video.elementum-0.1.2.linux_x64.zip", "linux"}, {"plugin.video.elementum-0.1.2.zip", "all"}, {"plugin.video.elementum-0.1.2.windows_x64.zip", "windows"}}}
	for platform, want := range map[string]string{"windows_x64": "windows", "linux_x64": "linux", "android_arm": "all", "": "all"} {
		if got := releaseZip(r, platform); got != want {
			t.Errorf("%s: %s, want %s", platform, got, want)
		}
	}
	if got := releaseZip(&Release{}, "linux_x64"); got != "" {
		t.Errorf("a release without files: %s", got)
	}
}
