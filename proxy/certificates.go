package proxy

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"sync"
	"time"

	tlsx "github.com/saucesteals/tlsx"
	"golang.org/x/crypto/x509roots/fallback/bundle"
)

// apiRoots are the authorities that can sign the certificate of an API: those of the system, and Mozilla's from the
// time of the build, as an old device lacks the newer ones. Tests replace it.
var apiRoots = sync.OnceValue(func() *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil {
		log.Warningf("Could not load the certificates of the system: %s", err)
		pool = x509.NewCertPool()
	}
	for root := range bundle.Roots() {
		if cert, err := x509.ParseCertificate(root.Certificate); err == nil {
			pool.AddCertWithConstraint(cert, root.Constraint)
		}
	}
	return pool
})

// The TLS clients can't be told to accept a wrong clock, so they skip their own check and do this one instead.
var (
	apiTLS = &tls.Config{
		InsecureSkipVerify: true,
		VerifyConnection:   func(s tls.ConnectionState) error { return verifyAPI(s.ServerName, s.PeerCertificates) },
	}
	apiTLSX = &tlsx.Config{ // of the internal proxy
		InsecureSkipVerify: true,
		VerifyConnection:   func(s tlsx.ConnectionState) error { return verifyAPI(s.ServerName, s.PeerCertificates) },
	}
)

// verifyAPI checks that the certificate of a server is valid for host and signed by an authority.
func verifyAPI(host string, chain []*x509.Certificate) error {
	if host == "" || len(chain) == 0 { // also for an IP address, a TLS client does not tell it
		return errors.New("no host name or certificate to check")
	}
	leaf := chain[0]
	opts := x509.VerifyOptions{DNSName: host, Roots: apiRoots(), Intermediates: x509.NewCertPool(), CurrentTime: time.Now()}
	for _, c := range chain[1:] {
		opts.Intermediates.AddCert(c)
	}
	// A Raspberry Pi has no clock of its own and starts with an old date. Authorities do not date certificates ahead,
	// so a "future" one tells that it is at least that late.
	if leaf.NotBefore.After(opts.CurrentTime) {
		opts.CurrentTime = leaf.NotBefore
	}
	_, err := leaf.Verify(opts)
	return err
}
