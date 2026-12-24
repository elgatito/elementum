package api

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/ui"
)

// Notice is a toast, as the Web UI shows it.
type Notice struct {
	Title   string `json:"title"`
	Message string `json:"message"`
}

// Notices long-polls the toasts for the Web UI, translated into lang, and answers [] after 25 seconds
// without one. The Web UI is a notice-only client: questions keep going to Kodi.
func Notices(ctx *gin.Context) {
	id := ctx.Query("client_id")
	if !ui.ClientIDRe.MatchString(id) {
		ctx.String(http.StatusBadRequest, "client_id must be 1-64 letters, digits, - or _")
		return
	}
	out := []Notice{}
	for _, e := range ui.Default.PollNotices(ctx.Request.Context(), id, 25*time.Second) {
		e = e.Translated(ctx.Query("lang"))
		out = append(out, Notice{Title: e.Title, Message: e.Message})
	}
	ctx.JSON(http.StatusOK, out)
}
