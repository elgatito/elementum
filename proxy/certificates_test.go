package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elgatito/elementum/config"
)

// authority signs certificates for a test
type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newAuthority(t *testing.T) *authority {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := &authority{key: key, cert: &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
		NotBefore: time.Now().AddDate(-5, 0, 0), NotAfter: time.Now().AddDate(5, 0, 0),
	}}
	a.cert = a.sign(t, a.cert)
	return a
}

func (a *authority) sign(t *testing.T, c *x509.Certificate) *x509.Certificate {
	der, err := x509.CreateCertificate(rand.Reader, c, a.cert, &a.key.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	if c, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	return c
}

func (a *authority) leaf(t *testing.T, host string, from, to time.Time) *x509.Certificate {
	return a.sign(t, &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{host}, NotBefore: from, NotAfter: to})
}

// trust makes a the only authority for the APIs
func (a *authority) trust(t *testing.T) {
	old := apiRoots
	t.Cleanup(func() { apiRoots = old })
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	apiRoots = func() *x509.CertPool { return pool }
}

// serve starts a server for host, with HTTP/2
func (a *authority) serve(t *testing.T, host string, conns *atomic.Int32, h http.HandlerFunc) (port string) {
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{
		Certificate: [][]byte{a.leaf(t, host, time.Now().Add(-time.Hour), time.Now().Add(time.Hour)).Raw}, PrivateKey: a.key,
	}}}
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL[strings.LastIndex(srv.URL, ":")+1:]
}

func TestVerifyAPI(t *testing.T) {
	a, other := newAuthority(t), newAuthority(t)
	a.trust(t)
	now := time.Now()
	day := 24 * time.Hour
	for _, test := range []struct {
		name string
		cert *x509.Certificate
		host string
		ok   bool
	}{
		{"valid", a.leaf(t, "api.test", now.Add(-day), now.Add(day)), "api.test", true},
		{"our clock is behind", a.leaf(t, "api.test", now.Add(200*day), now.Add(290*day)), "api.test", true},
		{"expired", a.leaf(t, "api.test", now.Add(-9*day), now.Add(-day)), "api.test", false},
		{"other host", a.leaf(t, "evil.test", now.Add(-day), now.Add(day)), "api.test", false},
		{"no host", a.leaf(t, "api.test", now.Add(-day), now.Add(day)), "", false},
		{"unknown authority", other.leaf(t, "api.test", now.Add(-day), now.Add(day)), "api.test", false},
		{"unknown authority, clock behind", other.leaf(t, "api.test", now.Add(day), now.Add(2*day)), "api.test", false},
	} {
		if err := verifyAPI(test.host, []*x509.Certificate{test.cert}); (err == nil) != test.ok {
			t.Errorf("%s: %v", test.name, err)
		}
	}
	if err := verifyAPI("api.test", nil); err == nil {
		t.Error("no certificate is accepted")
	}
}

// The bundled authorities are there even on a device that has none.
func TestAPIRoots(t *testing.T) {
	names := ""
	for _, s := range apiRoots().Subjects() { //nolint:staticcheck // the bundled ones are in it
		names += string(s)
	}
	for _, want := range []string{"ISRG Root X1", "GTS Root R4", "Starfield Services Root Certificate Authority - G2"} {
		if !strings.Contains(names, want) {
			t.Errorf("no %s", want)
		}
	}
}

// An API gets a request only with a valid certificate, directly and through the internal proxy.
func TestAPIClientChecksCertificates(t *testing.T) {
	a := newAuthority(t)
	a.trust(t)
	var conns, requests atomic.Int32
	count := func(http.ResponseWriter, *http.Request) { requests.Add(1) }
	good, bad := a.serve(t, "localhost", &conns, count), newAuthority(t).serve(t, "localhost", &conns, count)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c, oldPort, oldURL := config.Get(), ProxyPort, *internalProxyURL
	old := *c
	ProxyPort, internalProxyURL.Host = listener.Addr().(*net.TCPAddr).Port, listener.Addr().String()
	listener.Close()
	defer func() {
		StopProxy()
		*c, ProxyPort, *internalProxyURL = old, oldPort, oldURL
	}()

	for _, internal := range []bool{false, true} {
		c.InternalProxyEnabled, c.InternalProxyAppRequests = internal, internal
		if internal {
			StartProxy()
		}
		if (GetAPIClient() == apiProxyClient) != internal {
			t.Errorf("internal proxy %v: wrong client", internal)
		}
		requests.Store(0)
		// The clients of sites come first: a connection of theirs must not be used again for an API
		for _, client := range []*http.Client{GetClient(), GetAPIClient()} {
			for _, port := range []string{good, bad} {
				resp, err := client.Get("https://localhost:" + port)
				ok := err == nil && resp.StatusCode == http.StatusOK
				if err == nil {
					resp.Body.Close()
				}
				if want := port == good || client == GetClient(); ok != want {
					t.Errorf("internal proxy %v, API %v, valid %v: %v", internal, client != GetClient(), port == good, err)
				}
			}
		}
		if n := requests.Load(); n != 3 {
			t.Errorf("internal proxy %v: the servers got %d requests, want 3", internal, n)
		}
	}
}

// Requests of a list to one service share a connection.
func TestAPIClientUsesHTTP2(t *testing.T) {
	a := newAuthority(t)
	a.trust(t)
	var conns atomic.Int32
	port := a.serve(t, "localhost", &conns, func(_ http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("request came over %s", r.Proto)
		}
	})
	get := func() {
		resp, err := GetAPIClient().Get("https://localhost:" + port)
		if err != nil {
			t.Error(err)
			return
		}
		resp.Body.Close()
	}
	get() // the page of a list comes before its items
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(get)
	}
	wg.Wait()
	if n := conns.Load(); n != 1 {
		t.Errorf("41 requests opened %d connections", n)
	}
}
