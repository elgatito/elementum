package api

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestWebUI(t *testing.T) {
	r := gin.New()
	r.GET("/web/", WebUI)
	r.GET("/web/static/:file", WebUI)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	page := get("/web/")
	files := regexp.MustCompile(`/web/static/[^"]+`).FindAllString(page.Body.String(), -1)
	if page.Code != http.StatusOK || len(files) == 0 {
		t.Fatalf("page: %d with files %v", page.Code, files)
	}
	for _, f := range files {
		if w := get(f); w.Code != http.StatusOK || w.Body.Len() == 0 {
			t.Errorf("%s: %d, %d bytes", f, w.Code, w.Body.Len())
		}
	}
	for _, f := range []string{"/web/static/missing.js", "/web/static/..%2findex.html"} {
		if w := get(f); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", f, w.Code)
		}
	}
}
