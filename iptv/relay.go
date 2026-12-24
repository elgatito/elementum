package iptv

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

// The relay is there because browsers can't play the channels themselves: their servers don't allow other web sites
// (CORS) and want headers a page can't set. An address goes into the link encrypted: the server of a paid playlist has
// the login in it, and only what Elementum put into a link is ever fetched.
var (
	macKey = func() []byte { k := make([]byte, 32); rand.Read(k); return k }()
	box    = func() cipher.AEAD {
		k := make([]byte, 32)
		rand.Read(k)
		b, _ := aes.NewCipher(k)
		g, _ := cipher.NewGCM(b)
		return g
	}()

	extRe = regexp.MustCompile(`^\.[a-z0-9]{1,5}$`)
	uriRe = regexp.MustCompile(`URI="([^"]+)"`)
)

const (
	// idleTimeout ends a relay whose server went silent, so the player reconnects.
	idleTimeout = 20 * time.Second
	hlsType     = "application/vnd.apple.mpegurl"
)

// stallTimeout ends a relay whose player takes nothing: it is paused, or a phone that went away. Providers count the
// open streams and lock accounts with too many.
var stallTimeout = time.Minute

// Link is "<token>/live<extension>": players look at the extension. Links work until Elementum restarts.
func (s Stream) Link() string {
	data, _ := json.Marshal(s)
	// The nonce comes from the content, so an address keeps its link when a stream's list is read again:
	// players would take the same part or key for a new one.
	m := hmac.New(sha256.New, macKey)
	m.Write(data)
	nonce := m.Sum(nil)[:box.NonceSize()]
	ext := ""
	if u, err := url.Parse(s.URL); err == nil {
		if e := strings.ToLower(path.Ext(u.Path)); extRe.MatchString(e) {
			ext = e
		}
	}
	return base64.RawURLEncoding.EncodeToString(box.Seal(nonce, nonce, data, nil)) + "/live" + ext
}

func open(token string) (s Stream, ok bool) {
	data, err := base64.RawURLEncoding.DecodeString(token)
	if n := box.NonceSize(); err == nil && len(data) > n {
		if data, err = box.Open(nil, data[:n], data[n:], nil); err == nil {
			return s, json.Unmarshal(data, &s) == nil
		}
	}
	return s, false
}

// Relay answers with the stream of a link, and false when the link is not one of ours. The addresses in an HLS list become links.
func Relay(w http.ResponseWriter, r *http.Request, token string) bool {
	s, ok := open(token)
	if !ok {
		return false
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead { // answered here: providers count connections
		h.Set("Content-Type", typeOf(s.URL, nil, ""))
		return true
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	idle := time.AfterFunc(idleTimeout, cancel)
	defer idle.Stop()
	resp, err := request(ctx, s, r.Header.Get("Range"))
	if err != nil {
		if r.Context().Err() == nil {
			log.Warningf("Can't open a channel: %s", err)
			w.WriteHeader(http.StatusBadGateway)
		}
		return true
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		log.Warningf("Can't open a channel: the server answered %s", resp.Status)
		w.WriteHeader(resp.StatusCode)
		return true
	}

	body := bufio.NewReaderSize(&idleReader{resp.Body, idle}, 64<<10)
	start, _ := body.Peek(10)
	ct := typeOf(resp.Request.URL.String(), start, resp.Header.Get("Content-Type"))
	h.Set("Content-Type", ct)
	if ct == hlsType {
		list, err := io.ReadAll(io.LimitReader(body, 8<<20))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		io.WriteString(w, rewrite(string(list), resp.Request.URL, s))
		return true
	}
	for _, k := range []string{"Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, body)
	return true
}

// typeOf goes by the content first: servers often send text/plain or a download type.
func typeOf(address string, start []byte, declared string) string {
	switch {
	case strings.HasPrefix(strings.TrimPrefix(string(start), "\ufeff"), "#EXTM3U"):
		return hlsType
	case len(start) > 0 && start[0] == 0x47:
		return "video/mp2t"
	case declared != "":
		return declared
	}
	if u, err := url.Parse(address); err == nil && start == nil && strings.HasSuffix(u.Path, ".m3u8") {
		return hlsType
	}
	return "video/mp2t"
}

// rewrite makes the addresses in an HLS list links next to its own, "../<token>/live.ts".
func rewrite(list string, base *url.URL, s Stream) string {
	link := func(ref string) string {
		u, err := base.Parse(ref)
		if err != nil || !isHTTP(u) {
			return ref // data: and DRM keys
		}
		return "../" + Stream{URL: u.String(), UserAgent: s.UserAgent, Referer: s.Referer}.Link()
	}
	var out strings.Builder
	for line := range strings.Lines(list) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			line = uriRe.ReplaceAllStringFunc(line, func(m string) string { return `URI="` + link(m[5:len(m)-1]) + `"` })
		} else if line != "" {
			line = link(line)
		}
		out.WriteString(line + "\n")
	}
	return out.String()
}

// idleReader gives the server idleTimeout to send something, and then the player stallTimeout to take it.
type idleReader struct {
	io.Reader
	idle *time.Timer
}

func (r *idleReader) Read(p []byte) (int, error) {
	r.idle.Reset(idleTimeout)
	defer r.idle.Reset(stallTimeout)
	return r.Reader.Read(p)
}
