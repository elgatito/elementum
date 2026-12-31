package ip

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/xbmc"

	"github.com/c-robinson/iplib/v2"
	"github.com/gin-gonic/gin"
	"github.com/jackpal/gateway"
	"github.com/op/go-logging"
	"github.com/wader/filtertransport"
)

var log = logging.MustGetLogger("ip")

// IsAddrLocal tells an address of a private network, or another one that is not used in the internet.
func IsAddrLocal(ip net.IP) bool {
	return filtertransport.FindIPNet(filtertransport.DefaultFilteredNetworks, ip)
}

// InterfaceIPs returns the IPv4 and the IPv6 address to use of a network interface, or the IP address given instead of it.
func InterfaceIPs(name string) ([]net.IP, error) {
	if ip := net.ParseIP(name); ip != nil {
		return []net.IP{ip}, nil
	}

	iface, err := net.InterfaceByName(name)
	if err != nil {
		return nil, fmt.Errorf("could not find interface '%s': %w", name, err)
	}
	ips, err := addrs(iface)
	if err != nil {
		return nil, fmt.Errorf("could not get addresses of interface '%s': %w", name, err)
	}

	var ret []net.IP
	for _, usable := range []func(net.IP) bool{
		func(i net.IP) bool { return i.To4() != nil },
		// Each interface has a link-local IPv6 address: it can't be used without naming the interface, and not for the internet
		func(i net.IP) bool { return i.To4() == nil && !i.IsLinkLocalUnicast() },
	} {
		if i := slices.IndexFunc(ips, usable); i >= 0 {
			ret = append(ret, ips[i])
		}
	}
	if len(ret) == 0 {
		return nil, fmt.Errorf("interface '%s' has no IP address", name)
	}
	return ret, nil
}

// IsTunnel tells whether a network interface is a tunnel, like the one of a VPN.
func IsTunnel(name string) bool {
	iface, err := net.InterfaceByName(name)
	return err == nil && iface.Flags&net.FlagPointToPoint != 0
}

func addrs(iface *net.Interface) (ret []net.IP, err error) {
	addrs, err := iface.Addrs()
	for _, addr := range addrs {
		switch v := addr.(type) {
		case *net.IPNet:
			ret = append(ret, v.IP)
		case *net.IPAddr:
			ret = append(ret, v.IP)
		}
	}
	return ret, err
}

// InterfacesDenied tells that the system does not let us list network interfaces (netlink), like Android 11+
func InterfacesDenied() bool {
	_, err := net.Interfaces()
	return errors.Is(err, os.ErrPermission)
}

// LocalIPs returns the IPv4 addresses this machine has in local networks and VPNs.
func LocalIPs() ([]net.IP, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		log.Warningf("Cannot get list of interfaces: %s", err)
		return nil, err
	}

	ret := []net.IP{}
	for _, i := range ifaces {
		// Windows keeps the address of an adapter that is not connected
		if i.Flags&net.FlagLoopback != 0 || i.Flags&net.FlagUp == 0 {
			continue
		}
		ips, err := addrs(&i)
		if err != nil {
			log.Warningf("Cannot get address for interface %s: %s", i.Name, err)
			continue
		}
		for _, ip := range ips {
			if v4 := ip.To4(); v4 != nil && IsAddrLocal(v4) {
				ret = append(ret, v4)
			}
		}
	}
	if len(ret) == 0 {
		return nil, errors.New("no local IP found")
	}
	return ret, nil
}

func LocalIP(xbmcHost *xbmc.XBMCHost) (net.IP, error) {
	// Our address on the route to Kodi, which Kodi can reach; Kodi's own address is another machine in remote mode
	kodi := config.Args.RemoteHost
	if xbmcHost != nil && xbmcHost.Host != "" {
		kodi = xbmcHost.Host
	}
	if kodi != "" {
		if ip, err := LocalIPFor(kodi); err == nil {
			return ip, nil
		}
	}

	localIPs, err := LocalIPs()
	if err != nil {
		return nil, err
	}
	return localIPs[0], nil
}

// LocalIPFor returns local IP, that is used to reach given host
func LocalIPFor(host string) (net.IP, error) {
	// Dialing UDP sends nothing, it only resolves the route
	conn, err := net.Dial("udp", net.JoinHostPort(host, "9"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	return conn.LocalAddr().(*net.UDPAddr).IP, nil
}

// IsThisMachine tells whether host is an address of this machine: the route to it starts at the address itself.
func IsThisMachine(host string) bool {
	local, err := LocalIPFor(host)
	return err == nil && local.Equal(net.ParseIP(host))
}

// HostPort makes "host:port", also of an IPv6 address.
func HostPort(host string, port int) string {
	return net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
}

// LocalURL is the address of our HTTP server for ourselves.
func LocalURL() string {
	host := config.Args.LocalHost
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return "http://" + HostPort(host, config.Args.LocalPort)
}

// GetHTTPHost is the address of our HTTP server for Kodi.
func GetHTTPHost(xbmcHost *xbmc.XBMCHost) string { return URL(xbmcHost, config.Args.LocalPort) }

// URL is the address of a port of this machine for Kodi.
func URL(xbmcHost *xbmc.XBMCHost, port int) string {
	return "http://" + HostPort(serverHost(xbmcHost), port)
}

// serverHost returns the address Kodi should use to reach this server
func serverHost(xbmcHost *xbmc.XBMCHost) string {
	// If behind NAT - use external server IP to create URL for client.
	if config.Args.ServerExternalIP != "" {
		return config.Args.ServerExternalIP
	}
	localIP, err := LocalIP(xbmcHost)
	if err != nil {
		log.Debugf("Error getting local IP: %s", err)
		return "127.0.0.1"
	}
	return localIP.String()
}

// GetContextHTTPHost is the address of our HTTP server for the one who sent the request.
func GetContextHTTPHost(ctx *gin.Context) string {
	// The address the request came to works for sure: an IP we look up can be of another network, or have changed meanwhile
	used, _ := ctx.Request.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	remoteKodi := config.Args.RemoteHost != "" && config.Args.RemoteHost != "127.0.0.1"

	var host string
	switch from, _, _ := net.SplitHostPort(ctx.Request.RemoteAddr); {
	case !remoteKodi && net.ParseIP(from).IsLoopback():
		host = "127.0.0.1"
		if used != nil {
			host = used.IP.String()
		}
	case config.Args.ServerExternalIP == "" && used != nil && used.IP.IsGlobalUnicast():
		host = used.IP.String()
	default:
		host = serverHost(nil)
	}
	return "http://" + HostPort(host, config.Args.LocalPort)
}

// GetPossibleGateways calculates possible gateways for interface IP
func GetPossibleGateways(addr net.IP) (ret []net.IP) {
	if gw, err := gateway.DiscoverGateway(); err == nil {
		ret = append(ret, gw)
	}

	// Ignore IPv6 addr and 0.0.0.0 addr
	if addr.To4() == nil || addr.String() == "0.0.0.0" {
		return
	}

	// Iterate through common subnets to get popular gateways
	for _, subnet := range []int{8, 16, 24} {
		n := iplib.NewNet4(addr, subnet)
		ip := n.FirstAddress()

		if !slices.ContainsFunc(ret, func(i net.IP) bool {
			return i.Equal(ip)
		}) {
			ret = append([]net.IP{ip}, ret...)
		}
	}

	return ret
}
