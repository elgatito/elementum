package proxy

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"time"
)

func TestGetZone(t *testing.T) {
	tests := []struct {
		name     string
		addr     string
		expected string
	}{
		{name: "simple domain", addr: "example.com", expected: "com"},
		{name: "subdomain", addr: "sub.example.com", expected: "com"},
		{name: "opennic bbs", addr: "myhost.bbs", expected: "bbs"},
		{name: "opennic chan", addr: "irc.chan", expected: "chan"},
		{name: "opennic pirate", addr: "seed.pirate", expected: "pirate"},
		{name: "opennic geek", addr: "wiki.geek", expected: "geek"},
		{name: "opennic null", addr: "dev.null", expected: "null"},
		{name: "single label", addr: "localhost", expected: "localhost"},
		{name: "multi-level subdomain", addr: "a.b.c.example.com", expected: "com"},
		{name: "opennic lib", addr: "books.lib", expected: "lib"},
		{name: "opennic cyb", addr: "node.cyb", expected: "cyb"},
		{name: "opennic epic", addr: "game.epic", expected: "epic"},
		{name: "opennic o", addr: "short.o", expected: "o"},
		{name: "opennic fur", addr: "pets.fur", expected: "fur"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := getZone(tt.addr)
			if result != tt.expected {
				t.Errorf("getZone(%q) = %q, want %q", tt.addr, result, tt.expected)
			}
		})
	}
}

func TestIsOpennicDomain(t *testing.T) {
	opennicTests := []string{
		"bbs", "chan", "cyb", "dyn", "epic", "geek", "gopher",
		"indy", "libre", "neo", "null", "o", "oss", "oz",
		"parody", "pirate", "free", "bazar", "coin", "emc",
		"lib", "fur", "bit", "ku", "te", "ti", "uu", "ko", "rm",
	}

	for _, zone := range opennicTests {
		t.Run("opennic_"+zone, func(t *testing.T) {
			if !isOpennicDomain(zone) {
				t.Errorf("isOpennicDomain(%q) = false, want true", zone)
			}
		})
	}

	nonOpennicTests := []string{
		"com", "org", "net", "io", "dev", "xyz", "uk", "de",
		"fr", "jp", "ru", "br", "au", "ca", "it", "es", "nl",
	}

	for _, zone := range nonOpennicTests {
		t.Run("non_opennic_"+zone, func(t *testing.T) {
			if isOpennicDomain(zone) {
				t.Errorf("isOpennicDomain(%q) = true, want false", zone)
			}
		})
	}
}

func TestShouldUseOpenNIC(t *testing.T) {
	tests := []struct {
		name          string
		zone          string
		useForRegular bool
		expected      bool
	}{
		{name: "opennic zone", zone: "bbs", expected: true},
		{name: "regular zone", zone: "com", expected: false},
		{name: "regular zone with option", zone: "com", useForRegular: true, expected: true},
		{name: "opennic zone with option", zone: "bbs", useForRegular: true, expected: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if result := shouldUseOpenNIC(tt.zone, tt.useForRegular); result != tt.expected {
				t.Errorf("shouldUseOpenNIC(%q, %v) = %v, want %v", tt.zone, tt.useForRegular, result, tt.expected)
			}
		})
	}
}

// TestResolveAddr_NonOpennic_NoProviders tests that resolution of a non-OpenNIC
// domain fails gracefully when no DoH providers are available.
func TestResolveAddr_NonOpennic_NoProviders(t *testing.T) {
	ctx := context.Background()

	defer commonResolvers.Store(commonResolvers.Swap(&resolvers{}))

	ips, err := resolveAddr(ctx, "example.com")
	if err == nil {
		t.Errorf("expected error from resolver with no providers, got %v", ips)
	}
	if len(ips) != 0 {
		t.Errorf("expected empty result, got %v", ips)
	}
}

// TestResolveAddr_OpennicDomain_NoProviders tests that OpenNIC domain
// resolution falls through to common resolver when OpenNIC returns nothing.
func TestResolveAddr_OpennicDomain_NoProviders(t *testing.T) {
	ctx := context.Background()

	defer commonResolvers.Store(commonResolvers.Swap(&resolvers{}))
	defer opennicResolvers.Store(opennicResolvers.Swap(&resolvers{}))

	ips, err := resolveAddr(ctx, "test.bbs")
	if err == nil {
		t.Errorf("expected error when both resolvers have no providers, got %v", ips)
	}
	if len(ips) != 0 {
		t.Errorf("expected empty result, got %v", ips)
	}
}

// TestGetZone_EdgeCases tests edge cases for getZone.
func TestGetZone_EdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		addr     string
		expected string
	}{
		{name: "single char tld", addr: "x.y", expected: "y"},
		{name: "numeric tld-like", addr: "a.123", expected: "123"},
		{name: "long tld", addr: "site.photography", expected: "photography"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := getZone(tt.addr)
			if result != tt.expected {
				t.Errorf("getZone(%q) = %q, want %q", tt.addr, result, tt.expected)
			}
		})
	}
}

// TestResolveAddr_Default tests that resolution of an usual domains works correctly.
func TestResolveAddr_Default(t *testing.T) {
	ctx := context.Background()

	reloadDNS()

	tests := []struct {
		addr string
	}{
		{addr: "api.themoviedb.org"},
		{addr: "api.trakt.tv"},
		{addr: "webservice.fanart.tv"},
	}

	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			ips, err := resolveAddr(ctx, tt.addr)
			if err != nil {
				t.Errorf("expected no error from resolver, got %v", err)
			}
			if len(ips) == 0 {
				t.Errorf("expected non-empty result, got %v results for %s", len(ips), tt.addr)
			}
		})
	}
}

// TestResolveAddr_DefaultPerProvider tests that resolution of an usual domains works correctly for each DoH provider.
func TestResolveAddr_DefaultPerProvider(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		addr string
	}{
		{addr: "api.themoviedb.org"},
		{addr: "api.trakt.tv"},
		{addr: "webservice.fanart.tv"},
	}

	for provider := range dohServices {
		rs := dohResolvers(provider, "")
		commonResolvers.Store(&rs)

		for _, tt := range tests {
			t.Run(provider+"-"+tt.addr, func(t *testing.T) {

				ips, err := resolveAddr(ctx, tt.addr)
				if err != nil {
					t.Errorf("expected no error from resolver, got %v", err)
				}
				if len(ips) == 0 {
					t.Errorf("expected non-empty result, got %v results for %s", len(ips), tt.addr)
				}
			})
		}
	}
}

// TestResolveAddr_Opennic tests that resolution of an OpenNIC domain works correctly.
func TestResolveAddr_Opennic(t *testing.T) {
	ctx := context.Background()

	reloadDNS()

	tests := []struct {
		addr string
	}{
		// Only OpenNIC-run domains: third-party zones (e.g. .lib) go down and break CI.
		{addr: "be.libre"},
		{addr: "opennic.geek"},
	}

	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			ips, err := resolveAddr(ctx, tt.addr)
			if err != nil {
				t.Errorf("expected no error from resolver, got %v", err)
			}
			if len(ips) == 0 {
				t.Errorf("expected non-empty result, got %v results for %s", len(ips), tt.addr)
			}
		})
	}
}

// The services of the setting are asked, or the server of the user.
func TestDoHServices(t *testing.T) {
	const google, cloudflare, quad9 = "https://dns.google/dns-query", "https://cloudflare-dns.com/dns-query", "https://dns.quad9.net/dns-query"
	for _, c := range []struct {
		setting, custom string
		want            []string
	}{
		{"Cloudflare + Google + Quad9 + OpenNameServer.org", "", []string{cloudflare, google, quad9, "https://ns4.opennameserver.org/dns-query"}},
		{"Quad9", "dns.example", []string{quad9}},
		{"Custom", "dns.example", []string{"https://dns.example/dns-query"}},
		{"custom", " dns.example/abc ", []string{"https://dns.example/abc"}},
		{"Custom", "https://dns.example:8443/q{?dns}", []string{"https://dns.example:8443/q{?dns}"}},
		{"Custom", "", []string{cloudflare, google, quad9}},
		{"", "", []string{cloudflare, google, quad9}},
	} {
		var got []string
		for _, r := range dohResolvers(c.setting, c.custom) {
			got = append(got, r.name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q with %q: %q, want %q", c.setting, c.custom, got, c.want)
		}
	}
}

// A service whose address is not found yet, as without a network, is used once it is found. It is not looked up for each request.
func TestResolverIsMadeLater(t *testing.T) {
	tries, fails := 0, true
	r := &resolver{name: "test", make: func() (*net.Resolver, error) {
		tries++
		if fails {
			return nil, errors.New("no network")
		}
		return &net.Resolver{}, nil
	}}
	for range 3 {
		if _, err := r.get(); err == nil {
			t.Fatal("no error without a network")
		}
	}
	fails, r.failed = false, time.Now().Add(-retryResolver)
	for range 3 {
		if _, err := r.get(); err != nil {
			t.Fatal(err)
		}
	}
	if tries != 2 {
		t.Errorf("%d attempts, want 2", tries)
	}
}

// answering is a DNS service that answers with ip after a while, or not at all.
func answering(ip string, after time.Duration) *resolver {
	return &resolver{make: func() (*net.Resolver, error) {
		return &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				defer server.Close()
				b := make([]byte, 1024)
				n, err := server.Read(b)
				if err != nil || n < 2 || ip == "" {
					return
				}
				time.Sleep(after)
				q := b[2:n] // a stream has the length first
				answer := append([]byte{}, q[:n-2]...)
				answer[2], answer[3] = 0x81, 0x80
				end := 12
				for q[end] != 0 {
					end += int(q[end]) + 1
				}
				end += 5
				answer = answer[:end]
				clear(answer[6:12])
				if q[end-3] == 1 { // asks for IPv4
					answer[7] = 1
					answer = append(answer, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
					answer = append(answer, net.ParseIP(ip).To4()...)
				}
				server.Write(append([]byte{byte(len(answer) >> 8), byte(len(answer))}, answer...))
			}()
			return client, nil
		}}, nil
	}}
}

// Servers that block a site answer with an address of the asking machine.
func TestBlockedAnswerIsLeftOut(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, blocked := range []string{"0.0.0.0", "127.0.0.1"} {
		rs := resolvers{answering(blocked, 0), answering("192.0.2.7", 100*time.Millisecond)}
		if ips, err := rs.query(ctx, "site.example"); err != nil || len(ips) != 1 || ips[0].String() != "192.0.2.7" {
			t.Errorf("next to %s: got %v, %v", blocked, ips, err)
		}
		if ips, err := rs[:1].query(ctx, "site.example"); err == nil {
			t.Errorf("only %s: got %v", blocked, ips)
		}
	}
}

// TestOpenNICServers tests that the servers of OpenNIC's list are asked at port 53.
func TestOpenNICServers(t *testing.T) {
	servers := parseOpenNICResolvers("127.0.0.1\n\nnot an address\n 127.0.0.1 \n::1\n")
	if !slices.Equal(servers, []string{"127.0.0.1", "::1"}) {
		t.Fatalf("servers: %q", servers)
	}
	resolver, err := dnsResolvers(servers...)[0].make()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := resolver.Dial(context.Background(), "udp", "ignored:1")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := conn.RemoteAddr().String(); got != "127.0.0.1:53" {
		t.Errorf("asks %s", got)
	}
}
