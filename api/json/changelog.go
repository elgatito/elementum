package jsonapi

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/elgatito/elementum/config"
)

const changelogReleases = 20

var (
	kodiMarkupRe = regexp.MustCompile(`\[/?(?:B|I|COLOR)(?: [^\]]*)?\]`)
	releaseRe    = regexp.MustCompile(`^v?(\d+\.\S+) - (\S+)$`)
)

// GetChangelog lists the changes from the addon's whatsnew.txt.
func (Server) GetChangelog(c *gin.Context) {
	c.JSON(http.StatusOK, parseWhatsnew(config.Whatsnew, changelogReleases))
}

func parseWhatsnew(text string, limit int) []ChangelogRelease {
	out := []ChangelogRelease{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(kodiMarkupRe.ReplaceAllString(line, ""))
		if m := releaseRe.FindStringSubmatch(line); m != nil {
			if len(out) == limit {
				break
			}
			out = append(out, ChangelogRelease{Version: m[1], Date: m[2], Changes: []string{}})
		} else if change, ok := strings.CutPrefix(line, "- "); ok && len(out) > 0 { // before the first release is an introduction
			r := &out[len(out)-1]
			r.Changes = append(r.Changes, change)
		}
	}
	return out
}
