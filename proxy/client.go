package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/elgatito/elementum/config"
)

var (
	dialer = &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 15 * time.Second,
	}

	// InternalProxyURL holds parsed internal proxy url
	internalProxyURL, _ = url.Parse(fmt.Sprintf("http://%s:%d", "127.0.0.1", ProxyPort))

	directTransport = newClientTransport(CustomDialContext, func(r *http.Request) (*url.URL, error) {
		if p := directProxy.Load(); p != nil && *p != nil {
			return (*p)(r)
		}
		return nil, nil
	})
	// directProxy is changed by Reload while requests are running
	directProxy atomic.Pointer[proxyFunc]

	directClient = &http.Client{
		Transport: directTransport,
	}

	proxyTransport = newClientTransport(dialer.DialContext, http.ProxyURL(internalProxyURL))
	proxyClient    = &http.Client{
		Transport: proxyTransport,
	}
)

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

// Reload applies proxy configuration: DNS resolvers, the direct client
// upstream proxy and the internal proxy server lifecycle.
func Reload() {
	// Building DoH resolvers can block on system DNS lookups, so skip it when they are not used.
	if config.Get().InternalDNSEnabled {
		reloadDNS()
	}

	var proxy proxyFunc
	if config.Get().ProxyUseHTTP {
		if config.Get().ProxyURL != "" {
			proxyURL, _ := url.Parse(config.Get().ProxyURL)
			proxy = http.ProxyURL(proxyURL)

			log.Debugf("Setting up proxy for direct client: %s", config.Get().ProxyURL)
		} else if config.Get().AntizapretEnabled {
			go antizapretProxy.Update()
			proxy = antizapretProxy.ProxyURL

			log.Debugf("Setting up proxy for direct client to use Antizapret proxy dynamically.")
		}
	}
	directProxy.Store(&proxy)

	if config.Get().InternalProxyEnabled {
		StartProxy()
	} else {
		StopProxy()
	}
}

// GetClient ...
func GetClient() *http.Client {
	if !config.Get().InternalProxyEnabled || !config.Get().InternalProxyAppRequests {
		return directClient
	}

	return proxyClient
}

// GetProxyClient returns the client sending requests through the internal proxy
// whenever it is enabled, like Burst requests, so they get the same browser fingerprint.
func GetProxyClient() *http.Client {
	if !config.Get().InternalProxyEnabled {
		return directClient
	}

	return proxyClient
}

// CustomDialContext ...
func CustomDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if !config.Get().InternalDNSEnabled {
		return dialer.DialContext(ctx, network, addr)
	}

	addrs := strings.Split(addr, ":")
	if len(addrs) == 2 && len(addrs[0]) > 2 && strings.Contains(addrs[0], ".") {
		if ipTest := net.ParseIP(addrs[0]); ipTest == nil {
			if ips, err := resolveAddr(ctx, addrs[0]); err == nil && len(ips) > 0 {
				for _, i := range ips {
					if config.Get().InternalDNSSkipIPv6 {
						if ip := net.ParseIP(i); ip == nil || ip.To4() == nil {
							continue
						}
					}

					if c, err := dialer.DialContext(ctx, network, i+":"+addrs[1]); err == nil {
						return c, err
					}
				}
			} else {
				log.Errorf("Failed to resolve %s: %s", addrs[0], err)
			}
		}
	}

	return dialer.DialContext(ctx, network, addr)
}
