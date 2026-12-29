package bittorrent

import (
	"os"
	"runtime"

	lt "github.com/ElementumOrg/libtorrent-go"

	"github.com/elgatito/elementum/util"
)

// caFiles are the CA bundles of Linux distributions, the first one is of LibreELEC and CoreELEC.
var caFiles = []string{
	"/etc/ssl/cert.pem",
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
}

// setTrackerValidation sets whether libtorrent checks certificates of HTTPS trackers, which it does by default since 1.2.
// Call it before the session is created: that is when OpenSSL loads the CA certificates.
func setTrackerValidation(settings lt.SettingsPack, validate bool) {
	settings.SetBool("validate_https_trackers", validate)

	// Our OpenSSL looks for them in a folder of the build container. On Windows and macOS libtorrent loads the system ones.
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		return
	}
	// Set even when not validating: the setting can be enabled later, without a new session
	if os.Getenv("SSL_CERT_FILE") == "" {
		for _, f := range caFiles {
			if util.FileExists(f) {
				os.Setenv("SSL_CERT_FILE", f)
				return
			}
		}
		if validate {
			log.Warning("No CA certificates found, HTTPS trackers will fail while their certificates are validated")
		}
	}
}
