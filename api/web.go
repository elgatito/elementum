package api

import (
	"bytes"
	"embed"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// The Web UI, the browser build of elementum-tv. It is not in the repository: `make bundle` builds it (scripts/bundle.sh).
//
//go:embed web/index.html web/static
var webFiles embed.FS

// WebUI serves the page at /web/ and its files.
func WebUI(ctx *gin.Context) {
	name, cache := "web/index.html", "no-cache" // so a new binary shows its own Web UI at once
	if file := ctx.Param("file"); file != "" {
		name, cache = "web/static/"+file, "max-age=31536000, immutable" // their names change with the content
	}
	data, err := webFiles.ReadFile(name)
	if err != nil {
		ctx.Status(http.StatusNotFound)
		return
	}
	ctx.Header("Cache-Control", cache)
	http.ServeContent(ctx.Writer, ctx.Request, name, time.Time{}, bytes.NewReader(data))
}
