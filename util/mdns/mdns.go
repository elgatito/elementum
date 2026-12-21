// Package mdns makes Elementum reachable by name in the local network, without any DNS server.
package mdns

import (
	"fmt"
	"net"
	"time"

	"github.com/op/go-logging"
	"github.com/pion/mdns/v2"
	"golang.org/x/net/ipv4"
)

// Name is the address of Elementum in the local network
const Name = "elementum.local"

const checkInterval = 30 * time.Second

var log = logging.MustGetLogger("mdns")

// Serve answers queries for Name with the address of this machine, until done is closed.
// localHost is the address the HTTP server listens on, empty for all of them.
func Serve(localHost string, done <-chan struct{}) {
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	var conn *mdns.Conn
	var served, lastErr string
	for {
		// The network can appear or change after the start, and the responder knows only addresses it started with
		if addrs := localAddrs(); conn == nil || addrs != served {
			if conn != nil {
				conn.Close()
			}
			var err error
			if conn, err = listen(localHost); err == nil {
				log.Infof("Answering for %s in the local network", Name)
				served, lastErr = addrs, ""
			} else if err.Error() != lastErr {
				lastErr = err.Error()
				log.Warningf("Cannot answer for %s, will keep trying: %s", Name, err)
			}
		}

		select {
		case <-done:
			if conn != nil {
				conn.Close()
			}
			return
		case <-ticker.C:
		}
	}
}

func listen(localHost string) (*mdns.Conn, error) {
	addr, err := net.ResolveUDPAddr("udp4", mdns.DefaultAddressIPv4)
	if err != nil {
		return nil, err
	}
	l, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return nil, err
	}

	options := []mdns.ServerOption{mdns.WithLocalNames(Name)}
	if ip := net.ParseIP(localHost).To4(); ip != nil && !ip.IsUnspecified() {
		options = append(options, mdns.WithLocalAddress(ip))
	}
	conn, err := mdns.NewServer(ipv4.NewPacketConn(l), nil, options...)
	if err != nil {
		l.Close()
		return nil, err
	}
	return conn, nil
}

func localAddrs() string {
	addrs, _ := net.InterfaceAddrs()
	return fmt.Sprint(addrs)
}
