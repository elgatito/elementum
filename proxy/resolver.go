package proxy

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	godns "github.com/ncruces/go-dns"
)

// dohServices are the services for DNS over HTTPS by their name in the settings. With addresses the system's DNS is not
// asked for the one of the service.
var dohServices = map[string]struct {
	url       string
	addresses []string
}{
	"Cloudflare":         {"https://cloudflare-dns.com/dns-query", []string{"1.1.1.1", "1.0.0.1"}},
	"Google":             {"https://dns.google/dns-query", []string{"8.8.8.8", "8.8.4.4"}},
	"Quad9":              {"https://dns.quad9.net/dns-query", []string{"9.9.9.9", "149.112.112.112"}},
	"OpenNameServer.org": {"https://ns4.opennameserver.org/dns-query", nil},
}

// retryResolver is how long a DNS service is left out after its address was not found.
const retryResolver = 30 * time.Second

var errNoAnswer = errors.New("no DNS service has an answer")

// resolver asks one DNS service. It is made when it is needed: for the address of a service the system's DNS has to be
// asked, which can take long and fails as long as there is no network.
type resolver struct {
	name string
	make func() (*net.Resolver, error)

	mu     sync.Mutex
	made   *net.Resolver
	failed time.Time
}

func (r *resolver) get() (*net.Resolver, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.made != nil {
		return r.made, nil
	}
	if time.Since(r.failed) < retryResolver {
		return nil, errNoAnswer
	}
	made, err := r.make()
	if err != nil {
		log.Warningf("Could not use the DNS service %s: %s", r.name, err)
		r.failed = time.Now()
		return nil, err
	}
	r.made = godns.NewCachingResolver(made)
	return r.made, nil
}

// resolvers are asked all at once, the first answer counts.
type resolvers []*resolver

// dohResolvers are for a value of the setting: names of services with a "+" between them, or "Custom" for the server the
// user gave.
func dohResolvers(setting, custom string) (ret resolvers) {
	add := func(address string, ips ...string) {
		ret = append(ret, &resolver{name: address, make: func() (*net.Resolver, error) {
			return godns.NewDoHResolver(address, godns.DoHAddresses(ips...))
		}})
	}

	if custom = strings.TrimSpace(custom); strings.EqualFold(setting, "custom") && custom != "" {
		if !strings.Contains(custom, "/") {
			custom += "/dns-query"
		}
		if !strings.Contains(custom, "://") {
			custom = "https://" + custom
		}
		add(custom)
		return ret
	}
	for name := range strings.SplitSeq(setting, "+") {
		if s, ok := dohServices[strings.TrimSpace(name)]; ok {
			add(s.url, s.addresses...)
		}
	}
	if len(ret) == 0 {
		return dohResolvers("Cloudflare + Google + Quad9", "")
	}
	return ret
}

// dnsResolvers are for plain DNS servers.
func dnsResolvers(servers ...string) (ret resolvers) {
	for _, server := range servers {
		ret = append(ret, &resolver{name: server, make: func() (*net.Resolver, error) {
			return &net.Resolver{
				PreferGo: true, // Use Go's pure-Go DNS resolver
				Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
					d := net.Dialer{Timeout: 5 * time.Second}
					return d.DialContext(ctx, network, net.JoinHostPort(server, "53"))
				},
			}, nil
		}})
	}
	return ret
}

// query returns the addresses of a host.
func (rs resolvers) query(ctx context.Context, host string) ([]net.IP, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	answers := make(chan []net.IP, len(rs))
	for _, r := range rs {
		go func() {
			var ips []net.IP
			if made, err := r.get(); err == nil {
				addrs, _ := made.LookupIPAddr(ctx, host)
				for _, a := range addrs {
					// Servers that block a site answer with such an address: we would connect to ourselves
					if !a.IP.IsLoopback() && !a.IP.IsUnspecified() {
						ips = append(ips, a.IP)
					}
				}
			}
			answers <- ips
		}()
	}
	for range rs {
		select {
		case ips := <-answers:
			if len(ips) > 0 {
				return ips, nil
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, errNoAnswer
}
