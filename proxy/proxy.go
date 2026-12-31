package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util/ip"
	"github.com/elgatito/elementum/xbmc"

	"github.com/elazarl/goproxy"
	logging "github.com/op/go-logging"
)

var (
	log = logging.MustGetLogger("proxy")

	// Proxy ...
	Proxy = goproxy.NewProxyHttpServer()

	// ProxyPort ...
	ProxyPort = 65222

	registerHandlers sync.Once
	proxyLock        sync.Mutex
	activeProxy      atomic.Pointer[http.Server] // nil when it does not run
)

// AlwaysHTTPMitm ...
var AlwaysHTTPMitm goproxy.FuncHttpsHandler = func(host string, ctx *goproxy.ProxyCtx) (*goproxy.ConnectAction, string) {
	// Proxy credentials come only with CONNECT, goproxy copies UserData to the tunneled requests
	ctx.UserData = proxyUser(ctx.Req)
	return &goproxy.ConnectAction{Action: goproxy.ConnectMitm, TLSConfig: CustomTLS(&goproxy.GoproxyCa)}, host
}

// CustomTLS ...
func CustomTLS(ca *tls.Certificate) func(host string, ctx *goproxy.ProxyCtx) (*tls.Config, error) {
	return func(host string, ctx *goproxy.ProxyCtx) (*tls.Config, error) {
		config := &tls.Config{
			Certificates:       []tls.Certificate{*ca},
			InsecureSkipVerify: true,
		}

		return config, nil
	}
}

func handleRequest(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Request, *http.Response) {
	// Removing these headers to ensure cloudflare is not taking these headers into account.
	req.Header.Del("Connection")
	req.Header.Del("Accept-Encoding")

	if ctx.UserData == nil {
		ctx.UserData = proxyUser(req)
	}
	ctx.RoundTripper = impersonate(req, ctx.UserData == apiProxyUser)

	dumpRequest(req, ctx)

	bodyBytes, _ := io.ReadAll(req.Body)
	defer req.Body.Close()

	if len(bodyBytes) == 0 {
		req.Body = http.NoBody
	} else {
		req.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))
	}

	return req, nil
}

func handleResponse(resp *http.Response, ctx *goproxy.ProxyCtx) *http.Response {
	defer ctx.Req.Body.Close()

	record(resp, ctx)
	dumpResponse(resp, ctx)

	return resp
}

func dumpRequest(req *http.Request, ctx *goproxy.ProxyCtx) {
	log.Debugf("[%d] --> %s %s", ctx.Session, req.Method, req.URL)
	if config.Get().InternalProxyLogging {
		dump, _ := httputil.DumpRequest(req, true)
		log.Debugf("REQUEST:\n%s", dump)
	}
}

func dumpResponse(resp *http.Response, ctx *goproxy.ProxyCtx) {
	if resp == nil {
		log.Debugf("[%d] <-- ERR %s", ctx.Session, ctx.Req.URL)
		return
	}
	log.Debugf("[%d] <-- %d %s", ctx.Session, resp.StatusCode, ctx.Req.URL)
	if config.Get().InternalProxyLogging {
		// Not of a torrent, it is binary
		body := config.Get().InternalProxyLoggingBody && !strings.Contains(resp.Header.Get("Content-Type"), "application/x-bittorrent")
		dump, _ := httputil.DumpResponse(resp, body)
		log.Debugf("RESPONSE:\n%s", dump)
	}
}

// localOnly refuses requests from the internet, as the proxy has no password and would forward them for anyone.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		host, _, _ = strings.Cut(host, "%") // the zone of a link-local address
		if from := net.ParseIP(host); from == nil || !ip.IsAddrLocal(from) && !xbmc.ContainsXBMCHost(host) && !isRemoteKodi(host) {
			log.Warningf("Refused a request to the internal proxy from %s", r.RemoteAddr)
			http.Error(w, "The proxy is for the local network", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isRemoteKodi tells whether an address is the one of -remoteHost, which can be a name.
func isRemoteKodi(address string) bool {
	ips, _ := net.LookupHost(config.Args.RemoteHost)
	return slices.Contains(ips, address)
}

// StartProxy starts the internal proxy, unless it runs. It sends requests like a browser and can log them.
func StartProxy() {
	registerHandlers.Do(func() {
		Proxy.OnRequest().HandleConnect(AlwaysHTTPMitm)
		Proxy.OnRequest().DoFunc(handleRequest)
		Proxy.OnResponse().DoFunc(handleResponse)

		Proxy.Verbose = false
		Proxy.KeepDestinationHeaders = true
		Proxy.AllowHTTP2 = true
		// The transports that imitate a browser are cloned from it
		Proxy.Tr.Proxy = chosenProxy
		Proxy.Tr.DialContext = CustomDialContext
		// Tr has a custom TLSClientConfig/DialContext, so net/http won't try h2 upstream unless forced.
		Proxy.Tr.ForceAttemptHTTP2 = true
	})

	proxyLock.Lock()
	defer proxyLock.Unlock()
	if activeProxy.Load() != nil {
		return
	}

	listener, err := net.Listen("tcp", ip.HostPort("", ProxyPort))
	if err != nil {
		log.Warningf("Could not start the internal proxy, requests are sent without it: %s", err)
		return
	}
	log.Infof("Starting internal proxy at :%d", ProxyPort)
	srv := &http.Server{Handler: localOnly(Proxy), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	activeProxy.Store(srv)

	go func() {
		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Warningf("Internal proxy has stopped: %s", err)
			activeProxy.CompareAndSwap(srv, nil)
		}
	}()
}

// StopProxy shuts down the running proxy, if any.
func StopProxy() {
	proxyLock.Lock()
	defer proxyLock.Unlock()

	srv := activeProxy.Swap(nil)
	if srv == nil {
		return
	}

	log.Infof("Stopping internal proxy")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		srv.Close()
	}
}
