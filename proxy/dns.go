package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anacrolix/missinggo/perf"
	"github.com/elgatito/elementum/config"
)

const (
	openNICResolversAPI   = "https://api.opennicproject.org/geoip/?bare&res=3&adm=3&rnd=true&ipv=4"
	openNICRequestTimeout = 7 * time.Second
)

var (
	// opennicZones contains all zones from Opennic services.
	// List can be taken here: https://wiki.opennic.org/opennic/dot
	opennicZones = []string{
		"bazar",
		"bbs",
		"bit",
		"chan",
		"coin",
		"cyb",
		"dyn",
		"emc",
		"epic",
		"free",
		"fur",
		"geek",
		"gopher",
		"indy",
		"ko",
		"ku",
		"lib",
		"libre",
		"neo",
		"null",
		"o",
		"oss",
		"oz",
		"parody",
		"pirate",
		"rm",
		"te",
		"ti",
		"uu",
	}

	defaultOpenNICResolverServers = []string{
		"94.247.43.254",
		"95.216.99.249",
	}

	// Replaced by reloadDNS while requests use them
	commonResolvers, opennicResolvers atomic.Pointer[resolvers]
)

func init() {
	commonResolvers.Store(&resolvers{})
	opennicResolvers.Store(&resolvers{})
}

func reloadDNS() {
	common := dohResolvers(config.Get().InternalDNSServer, config.Get().InternalDNSServerCustom)
	commonResolvers.Store(&common)

	opennic := dnsResolvers(defaultOpenNICResolverServers...)
	opennicResolvers.Store(&opennic)
	if config.Get().InternalDNSOpenNICUse {
		// Nobody waits for the list: the default servers answer until it is here
		go func() {
			servers, err := fetchOpenNICResolvers()
			if err != nil {
				log.Warningf("Could not get the OpenNIC servers, using the default ones: %s", err)
				return
			}
			fetched := dnsResolvers(servers...)
			if opennicResolvers.CompareAndSwap(&opennic, &fetched) {
				log.Debugf("Using the OpenNIC servers %v", servers)
			}
		}()
	}
}

// resolveAddr asks OpenNIC, for its domains or for all when that is enabled, and then DoH.
func resolveAddr(ctx context.Context, host string) ([]net.IP, error) {
	defer perf.ScopeTimer()()

	useForRegular := config.Get().InternalDNSOpenNICUse && config.Get().InternalDNSOpenNICRegular
	if shouldUseOpenNIC(getZone(host), useForRegular) {
		if ips, err := opennicResolvers.Load().query(ctx, host); err == nil {
			return ips, nil
		}
	}
	return commonResolvers.Load().query(ctx, host)
}

func getZone(host string) string { return host[strings.LastIndex(host, ".")+1:] }

func isOpennicDomain(zone string) bool {
	return slices.Contains(opennicZones, zone)
}

func shouldUseOpenNIC(zone string, useForRegular bool) bool {
	return useForRegular || isOpennicDomain(zone)
}

func fetchOpenNICResolvers() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), openNICRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openNICResolversAPI, nil)
	if err != nil {
		return nil, err
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	servers := parseOpenNICResolvers(string(body))
	if len(servers) == 0 {
		return nil, errors.New("the list has no servers")
	}
	return servers, nil
}

func parseOpenNICResolvers(body string) []string {
	servers := make([]string, 0)

	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if ip := net.ParseIP(line); ip == nil {
			log.Debugf("Ignoring invalid OpenNIC resolver from API: %s", line)
			continue
		}
		if !slices.Contains(servers, line) {
			servers = append(servers, line)
		}
	}

	return servers
}
