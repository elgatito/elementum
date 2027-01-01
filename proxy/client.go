package proxy

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/util/ip"
)

var (
	dialer = &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 15 * time.Second,
	}

	internalProxyURL = &url.URL{Scheme: "http", Host: ip.HostPort("127.0.0.1", ProxyPort)}

	directTransport = newClientTransport(CustomDialContext, chosenProxy)
	// directProxy is changed by Reload while requests are running
	directProxy atomic.Pointer[proxyFunc]

	directClient = &http.Client{
		Transport: directTransport,
	}
	apiClient = &http.Client{
		Transport: newAPITransport(),
	}

	proxyTransport = newClientTransport(dialer.DialContext, http.ProxyURL(internalProxyURL))
	proxyClient    = &http.Client{
		Transport: proxyTransport,
	}
	// apiProxyClient has the internal proxy check the certificate: the client itself sees only the one of the proxy
	apiProxyClient = &http.Client{
		Transport: newClientTransport(dialer.DialContext, func(r *http.Request) (*url.URL, error) {
			u := *internalProxyURL
			u.User = url.User(apiProxyUser)
			return &u, nil
		}),
	}
)

// apiProxyUser is the user name for the internal proxy of requests that need a valid certificate.
const apiProxyUser = "elementum-api"

type proxyFunc = func(*http.Request) (*url.URL, error)

func newClientTransport(dial func(context.Context, string, string) (net.Conn, error), proxy proxyFunc) *http.Transport {
	return &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext:     dial,
		Proxy:           proxy,
		// A list sends up to 50 requests at once to TMDB, with the default of 2 most of them need a new TLS handshake
		MaxIdleConnsPerHost: 50,
		IdleConnTimeout:     90 * time.Second,
		// Without these a server that accepts connections and does not answer blocks a request forever
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: time.Minute,
	}
}

// newAPITransport is the direct transport with HTTP/2: a list needs many answers of one service at once, and
// they come 2 to 4 times faster over one connection. Torrent sites stay with HTTP/1.1, some judge a client by it.
func newAPITransport() *http.Transport {
	t := newClientTransport(CustomDialContext, chosenProxy)
	t.TLSClientConfig = apiTLS
	t.ForceAttemptHTTP2 = true
	// All requests share the connection, so one that died, like after a sleep, has to be noticed
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 10 * time.Second}
	return t
}

// chosenProxy is the proxy the settings ask for.
func chosenProxy(r *http.Request) (*url.URL, error) {
	if p := directProxy.Load(); p != nil && *p != nil {
		return (*p)(r)
	}
	return nil, nil
}

// Reload applies the settings: the internal DNS, the proxy to use, and whether the internal proxy runs.
func Reload() {
	if config.Get().InternalDNSEnabled {
		reloadDNS()
	}

	var proxy proxyFunc
	if config.Get().ProxyURL != "" {
		if config.Get().ProxyUseHTTP {
			// With an error each request fails: none may go around the proxy
			proxyURL, err := url.Parse(config.Get().ProxyURL)
			proxy = func(*http.Request) (*url.URL, error) { return proxyURL, err }
			log.Debugf("Sending requests through the proxy %s:%d", config.Get().ProxyHost, config.Get().ProxyPort)
		}
	} else if config.Get().AntizapretEnabled { // without the user's proxy, whose switches are greyed out then
		go antizapretProxy.Update()
		proxy = antizapretProxy.ProxyURL
		log.Debugf("Sending requests to blocked sites through the proxy of Antizapret")
	}
	directProxy.Store(&proxy)
	resetTransports()

	if config.Get().InternalProxyEnabled {
		StartProxy()
	} else {
		StopProxy()
	}
}

// GetClient returns the client for addresses the user gave. It does not check certificates, they often have none that is
// valid. For services we choose there is GetAPIClient.
func GetClient() *http.Client {
	if !config.Get().InternalProxyAppRequests {
		return directClient
	}
	return GetProxyClient()
}

// GetAPIClient is the client for services like TMDB, the trackers and GitHub: it connects only to a server with a valid
// certificate, as it gets logins and what we install.
func GetAPIClient() *http.Client {
	if GetClient() == proxyClient {
		return apiProxyClient
	}

	return apiClient
}

// GetProxyClient returns the client sending requests through the internal proxy
// whenever it is enabled, like Burst requests, so they get the same browser fingerprint.
func GetProxyClient() *http.Client {
	if activeProxy.Load() == nil { // off, or another program has its port
		return directClient
	}

	return proxyClient
}

// CustomDialContext connects to the addresses that the internal DNS tells, if it is on, else as the system does.
func CustomDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if !config.Get().InternalDNSEnabled || err != nil || !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return dialer.DialContext(ctx, network, addr)
	}

	ips, err := resolveAddr(ctx, host)
	if err != nil {
		log.Errorf("Failed to resolve %s: %s", host, err)
	}
	var v4, v6 []string
	for _, i := range ips {
		if i.To4() != nil {
			v4 = append(v4, net.JoinHostPort(i.String(), port))
		} else if !config.Get().InternalDNSSkipIPv6 {
			v6 = append(v6, net.JoinHostPort(i.String(), port))
		}
	}
	if c := dialAny(ctx, dialer.DialContext, network, append(v4, v6...)); c != nil {
		return c, nil
	}

	return dialer.DialContext(ctx, network, addr)
}

type dialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// dialDelay is how long an address has before the next one is tried too, as net.Dialer does for IPv6 and IPv4.
const dialDelay = 300 * time.Millisecond

// dialAny returns the connection to the first address that answers, nil when none does. A blocked address costs
// dialDelay, and not the whole timeout of the dialer.
func dialAny(ctx context.Context, dial dialFunc, network string, addrs []string) net.Conn {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // stops the others, it does not close the one that is connected

	conns := make(chan net.Conn, len(addrs))
	tried, failed := 0, 0
	delay := time.NewTimer(0)
	defer delay.Stop()
	for failed < len(addrs) {
		select {
		case <-delay.C:
		case c := <-conns:
			if c != nil {
				go func(running int) {
					for range running {
						if late := <-conns; late != nil {
							late.Close()
						}
					}
				}(tried - failed - 1)
				return c
			}
			failed++
		}
		if tried < len(addrs) {
			addr := addrs[tried]
			tried++
			go func() {
				c, err := dial(ctx, network, addr)
				if err != nil {
					c = nil
				}
				conns <- c
			}()
			delay.Reset(dialDelay)
		}
	}
	return nil
}
