package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestIndexOpensWebUIInBrowser(t *testing.T) {
	r := gin.New()
	r.GET("/", Index(nil))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/web/" {
		t.Errorf("got %d to %q, want 302 to /web/", w.Code, w.Header().Get("Location"))
	}
}
