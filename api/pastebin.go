package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	humanize "github.com/dustin/go-humanize"
	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"

	"github.com/gin-gonic/gin"
	"github.com/goccy/go-json"
)

// PasteProject describes each pastebin project
type PasteProject struct {
	Name    string
	URL     string
	BaseURL string
	IsJSON  bool
	IsRAW   bool
	Fields  PasteFields
	Values  PasteFields
}

// PasteFields describes [string]string values for projects
type PasteFields struct {
	Title      string
	Poster     string
	Syntax     string
	Expiration string
	Content    string
}

var pasteProjects = []PasteProject{
	{
		URL:     "https://paste.kodi.tv/documents",
		BaseURL: "https://paste.kodi.tv",
		Name:    "Kodi.tv Hastebin",
		IsRAW:   true,
	},
	{
		URL:     "https://paste.ubuntu.com/",
		BaseURL: "https://paste.ubuntu.com",
		Name:    "Ubuntu Pastebin",
		Fields: PasteFields{
			Poster:     "poster",
			Syntax:     "syntax",
			Expiration: "expiration",
			Content:    "content",
		},
		Values: PasteFields{
			Syntax: "text",
		},
	},
	{
		URL:     "https://paste.fedoraproject.org/api/paste/submit",
		BaseURL: "https://paste.fedoraproject.org",
		Name:    "Fedora Pastebin",
		IsJSON:  true,
		Fields: PasteFields{
			Title:      "title",
			Syntax:     "language",
			Expiration: "expiry_time",
			Content:    "contents",
		},
		Values: PasteFields{
			Syntax: "text",
		},
	},
}

var pasteClient = &http.Client{Timeout: time.Minute}

// Pastebin uploads /debug/:type to pastebin and shows the link in a dialog
func Pastebin(ctx *gin.Context) {
	xbmcHost, _ := xbmc.GetXBMCHostWithContext(ctx)

	host := ui.For(xbmcHost)
	if client := ctx.GetHeader(xbmc.UIClientHeader); xbmcHost == nil && client != "" {
		host = ui.ForClient(client) // only who asked gets the link
	}
	dialog := host.Progress(ui.Progress{Title: "Elementum", Message: "LOCALIZE[30457]", Background: true})
	dialog.Update(0, "Elementum", "LOCALIZE[30457]")
	pasteURL, err := uploadDebug(ctx)
	dialog.Close()
	if err != nil {
		log.Errorf("Could not upload to pastebin: %s", err)
		ui.ToastOn(host, err.Error())
		return
	}

	host.Confirm(context.Background(), ui.Question{Title: "Elementum", Message: "LOCALIZE[30454];;" + pasteURL, Style: ui.ConfirmPlain})
}

// PastebinLink uploads /debug/:type to pastebin and answers with the link, for the Web UI. It is not in the JSON API,
// which any web site may call: one could upload the log and read it.
func PastebinLink(ctx *gin.Context) {
	pasteURL, err := uploadDebug(ctx)
	if err != nil {
		log.Errorf("Could not upload to pastebin: %s", err)
		ctx.String(http.StatusBadGateway, err.Error())
		return
	}
	ctx.String(http.StatusOK, pasteURL)
}

// secretRe finds keys and passwords in addresses, headers and Go's maps ("api_key:[...]").
var secretRe = regexp.MustCompile(`(?i)\b(api_?key|access_token|refresh_token|token|passkey|password|authorization)(["']?[=:]\s*\[?["']?(?:(?:basic|bearer)\s+)?)[^\s&"'\]]+`)

// uploadDebug uploads /debug/:type to the first paste service that takes it and returns the link.
func uploadDebug(ctx *gin.Context) (string, error) {
	rurl := fmt.Sprintf("http://%s:%d%s%s", ip.GetLocalHost(), config.Args.LocalPort, "/debug/", ctx.Param("type"))
	query := url.Values{"tail": {"1"}}
	if h, _ := xbmc.GetXBMCHostWithContext(ctx); h != nil {
		query.Set(xbmc.KodiCookie, h.Host) // the log of the Kodi that asks, or that the browser chose
	}

	log.Infof("Requesting %s before uploading to pastebin", rurl)
	req, err := http.NewRequest(http.MethodGet, rurl+"?"+query.Encode(), nil)
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(config.Args.LocalLogin, config.Args.LocalPassword)
	resp, err := pasteClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", rurl, resp.Status)
	}
	content, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	content = secretRe.ReplaceAll(content, []byte("$1$2***"))

	for _, p := range pasteProjects {
		log.Infof("Uploading %s to %s", humanize.Bytes(uint64(len(content))), p.URL)
		pasteURL, err := p.upload(rurl, content)
		if err != nil {
			log.Noticef("Could not upload to %s: %s", p.Name, err)
			continue
		}
		log.Noticef("Log uploaded to: %s", pasteURL)
		return pasteURL, nil
	}
	return "", errors.New("no paste service took the log")
}

func (p PasteProject) upload(title string, content []byte) (string, error) {
	values := url.Values{}
	if !p.IsRAW {
		if p.Fields.Poster != "" {
			values.Set(p.Fields.Poster, "Elementum Uploader")
		}
		if p.Fields.Syntax != "" {
			values.Set(p.Fields.Syntax, p.Values.Syntax)
		}
		if p.Fields.Expiration != "" {
			values.Set(p.Fields.Expiration, p.Values.Expiration)
		}
		if p.Fields.Title != "" {
			values.Set(p.Fields.Title, title)
		}

		values.Set(p.Fields.Content, string(content))
	}

	var resp *http.Response
	var err error
	if p.IsRAW {
		resp, err = pasteClient.Post(p.URL, "application/x-www-form-urlencoded", bytes.NewReader(content))
	} else if !p.IsJSON {
		resp, err = pasteClient.PostForm(p.URL, values)
	} else {
		jsonValue, _ := json.Marshal(values)
		resp, err = pasteClient.Post(p.URL, "application/json", bytes.NewBuffer(jsonValue))
	}
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New(resp.Status)
	}

	pasteURL := ""
	if !p.IsJSON && !p.IsRAW {
		pasteURL = resp.Request.URL.String()
	} else {
		var respData struct{ URL, Key string }
		if err := json.NewDecoder(resp.Body).Decode(&respData); err != nil {
			return "", err
		}
		pasteURL = respData.URL
		if pasteURL == "" {
			pasteURL = p.BaseURL + "/" + respData.Key
		}
	}
	if strings.TrimSuffix(pasteURL, "/") == p.BaseURL {
		return "", errors.New("there is no key in the answer")
	}
	return pasteURL, nil
}
