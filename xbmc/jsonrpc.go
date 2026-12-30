package xbmc

import (
	"errors"
	"net"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/anacrolix/sync"
)

// Args ...
type Args []any

// Object ...
type Object map[string]any

// Results ...
var Results map[string]chan any

var (
	XBMCLocalHost *XBMCHost = nil
	XBMCHosts               = []*XBMCHost{}

	// XBMCJSONRPCPort is a port for XBMCJSONRPC (RPC of Kodi)
	XBMCJSONRPCPort = "9090"

	// XBMCExJSONRPCPort is a port for XBMCExJSONRPC (RPC of Python part of the addon)
	XBMCExJSONRPCPort = "65221"

	BehindNAT = false

	// KodiCookie is a cookie (or query parameter), set by Web UI, with the connected Kodi host to use for its requests
	KodiCookie = "kodi"

	// jsonRPCTimeout limits a whole call to Kodi's JSON-RPC: a hung Kodi still accepts connections, but never
	// answers. It is long, because reading a big library takes a while on slow devices.
	jsonRPCTimeout = 2 * time.Minute

	// dialogRPCTimeout limits the add-on calls of the progress dialog and the overlay, which never wait for the
	// user: without it an add-on that stopped answering would block buffering, and with it the Cancel button.
	dialogRPCTimeout = 5 * time.Second

	// dialogCreateTimeout is longer: a call given up on may still open the dialog, which nobody would update.
	dialogCreateTimeout = 15 * time.Second

	// askKodiTimeout and askAddonPeriod are for askKodi
	askKodiTimeout = 3 * time.Second
	askAddonPeriod = 5 * time.Minute

	notAsked sync.Map // addresses that did not answer askKodi, with the time.Time to try again

	mu sync.RWMutex
)

func Init(externalIP string) {
	mu.Lock()
	BehindNAT = externalIP != ""
	XBMCHosts = []*XBMCHost{}
	XBMCLocalHost = nil
	mu.Unlock()

	ProbeLocalHost()
}

// ProbeLocalHost registers the local Kodi as XBMCLocalHost if its JSON-RPC port answers.
// Idempotent and safe to call repeatedly: does nothing when a local host is already known, so it also
// picks up a Kodi that started after Elementum.
func ProbeLocalHost() {
	if h, _ := GetLocalXBMCHost(); h != nil {
		return
	}

	for _, host := range []string{
		"127.0.0.1",
		"::1",
	} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, XBMCJSONRPCPort), time.Second*3)
		if err != nil {
			log.Debugf("Could not connect to the host %s: %s", host, err)
			continue
		}
		conn.Close()

		mu.Lock()
		defer mu.Unlock()
		if XBMCLocalHost != nil { // lost the race to another prober
			return
		}
		log.Debugf("Adding local host %s", host)
		for _, h := range XBMCHosts { // the addon may have been registered already by its client IP
			if h != nil && sameHost(h.Host, host) {
				XBMCLocalHost = h
				return
			}
		}
		XBMCLocalHost = &XBMCHost{Host: host}
		XBMCHosts = append(XBMCHosts, XBMCLocalHost)
		// Both loopbacks are the same Kodi, keep only the first one that answers
		return
	}
}

// sameHost compares hosts regardless of IPv4/IPv6 form: all loopbacks are equal, IPv4-mapped IPv6 equals IPv4
func sameHost(a, b string) bool {
	return normalizeHost(a) == normalizeHost(b)
}

func normalizeHost(host string) string {
	ip := net.ParseIP(host)
	if ip == nil {
		return host
	}
	if ip.IsLoopback() {
		return "127.0.0.1"
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4.String()
	}
	return ip.String()
}

func ContainsXBMCHost(host string) bool {
	mu.RLock()
	defer mu.RUnlock()

	for _, h := range XBMCHosts {
		if sameHost(h.Host, host) {
			return true
		}
	}
	return false
}

// GetXBMCHosts returns a copy of connected Kodi hosts list
func GetXBMCHosts() []*XBMCHost {
	mu.RLock()
	defer mu.RUnlock()

	return append([]*XBMCHost{}, XBMCHosts...)
}

func AddLocalXBMCHost(host string) (*XBMCHost, error) {
	h, err := AddXBMCHost(host)
	mu.Lock()
	XBMCLocalHost = h
	mu.Unlock()

	return h, err
}

func AddXBMCHost(host string) (*XBMCHost, error) {
	mu.Lock()
	defer mu.Unlock()

	for _, h := range XBMCHosts {
		if h != nil && sameHost(h.Host, host) {
			return h, nil
		}
	}

	h := &XBMCHost{Host: host}
	XBMCHosts = append(XBMCHosts, h)

	return h, nil
}

func GetLocalXBMCHost() (*XBMCHost, error) {
	mu.RLock()
	defer mu.RUnlock()

	if XBMCLocalHost != nil {
		return XBMCLocalHost, nil
	}

	return nil, errors.New("No local XBMCHost found")
}

// GetXBMCHostWithContext returns the Kodi a request is for. When the request names the language of Kodi's
// interface (LanguageHeader), the host is a copy that carries it, so what is sent to Kodi for this
// request is in that language.
func GetXBMCHostWithContext(ctx *gin.Context) (*XBMCHost, error) {
	h, err := xbmcHostWithContext(ctx)
	lang, client := RequestLanguage(ctx), ctx.GetHeader(UIClientHeader)
	if h != nil && (lang != "" || client != "") {
		c := *h
		c.Lang, c.UIClient = lang, client
		return &c, err
	}
	return h, err
}

// UIClientHeader names the Web UI tab (its client_id for the UI events) that sends a request.
const UIClientHeader = "X-Elementum-UI-Client"

func xbmcHostWithContext(ctx *gin.Context) (*XBMCHost, error) {
	// If request is not coming from addon's python part - then it can be a browser request or Kodi,
	// so we communicate with any existing Kodi connection.
	// Same if we are behind NAT - in this case ClientIP is NAT gateway IP, so we should not use it.
	if ctx.GetHeader("User-Agent") != "plugin.video.elementum" || BehindNAT {
		// Web UI can choose any of already connected Kodi hosts, for a single request or with a cookie
		host := ctx.Query(KodiCookie)
		if host == "" {
			host, _ = ctx.Cookie(KodiCookie)
		}
		if host != "" && ContainsXBMCHost(host) {
			return GetXBMCHost(host)
		}
		return GetLocalXBMCHost()
	}

	return GetXBMCHost(ctx.ClientIP())
}

func GetXBMCHost(host string) (*XBMCHost, error) {
	mu.RLock()

	if host == "" {
		mu.RUnlock()
		return GetLocalXBMCHost()
	}

	for _, h := range XBMCHosts {
		if h != nil && sameHost(h.Host, host) {
			mu.RUnlock()
			return h, nil
		}
	}

	mu.RUnlock()
	return AddXBMCHost(host)
}

// executeJSONRPC calls Kodi itself.
func (h *XBMCHost) executeJSONRPC(method string, retVal any, params any) error {
	return logUnreachable(h.call(XBMCJSONRPCPort, method, params, retVal, jsonRPCTimeout), "Kodi")
}

// executeJSONRPCEx calls the add-on without a timeout: many of its calls are dialogs, which wait for the user.
func (h *XBMCHost) executeJSONRPCEx(method string, retVal any, args Args) error {
	return h.executeJSONRPCExTimeout(method, retVal, args, 0)
}

// executeJSONRPCExTimeout gives up on a call the add-on has not answered within timeout, 0 waits forever.
func (h *XBMCHost) executeJSONRPCExTimeout(method string, retVal any, args Args, timeout time.Duration) error {
	if args == nil {
		args = Args{}
	}
	return logUnreachable(h.call(XBMCExJSONRPCPort, method, localizeArgs(h.lang(), args), retVal, timeout), "the add-on")
}

// askKodi calls Kodi for something the add-on can tell as well, for several times the work. It returns false if the add-on
// has to be asked: Kodi accepts calls from other machines only with a setting that is off by default. That is remembered
// for a while, because an attempt to connect can take all of the timeout.
func (h *XBMCHost) askKodi(method string, retVal any, params any) bool {
	if h == nil {
		return false
	}
	addr := net.JoinHostPort(h.Host, XBMCJSONRPCPort)
	if until, ok := notAsked.Load(addr); ok && time.Now().Before(until.(time.Time)) {
		return false
	}
	err := h.call(XBMCJSONRPCPort, method, params, retVal, askKodiTimeout)
	if err != nil && !isAnswer(err) {
		log.Debugf("Asking the add-on for the next %s, Kodi does not answer %s: %s", askAddonPeriod, method, err)
		notAsked.Store(addr, time.Now().Add(askAddonPeriod))
	}
	return err == nil
}
