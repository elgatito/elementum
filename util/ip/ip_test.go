package ip

import (
	"testing"

	"github.com/elgatito/elementum/xbmc"
)

func TestLocalIPFor(t *testing.T) {
	if got, err := LocalIPFor("127.0.0.1"); err != nil || !got.IsLoopback() {
		t.Errorf("got %v, %v, want loopback", got, err)
	}
}

func TestLocalIPIsNotKodis(t *testing.T) {
	if got, _ := LocalIP(&xbmc.XBMCHost{Host: "127.0.0.1"}); !got.IsLoopback() {
		t.Errorf("local Kodi: got %v, want loopback", got)
	}
	// Remote Kodi (TEST-NET-1): the URL must point to us, not back to Kodi
	if got, _ := LocalIP(&xbmc.XBMCHost{Host: "192.0.2.1"}); got.String() == "192.0.2.1" {
		t.Errorf("remote Kodi: got Kodi's own address %v", got)
	}
}
