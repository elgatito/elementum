package bittorrent

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	lt "github.com/ElementumOrg/libtorrent-go"
	natpmp "github.com/jackpal/go-nat-pmp"

	"github.com/elgatito/elementum/config"
	"github.com/elgatito/elementum/ui"
	"github.com/elgatito/elementum/util/ip"
)

func testSettings(downloadLimit int) lt.SettingsPack {
	settings := lt.DefaultSettings()
	settings.SetStr("listen_interfaces", "127.0.0.1:0")
	settings.SetBool("enable_dht", false)
	settings.SetBool("enable_lsd", false)
	settings.SetBool("enable_upnp", false)
	settings.SetBool("enable_natpmp", false)
	settings.SetInt("download_rate_limit", downloadLimit)
	return settings
}

// A session can start paused, or resume without opening any listeners.
// Use an ephemeral port and the normal address selection, without discovery.
func TestSessionListens(t *testing.T) {
	s := &Service{config: &config.Configuration{ListenAutoDetectIP: true}}
	s.q = NewQueue(s)
	listen, outgoing, err := s.interfaceSettings(false, false)
	if err != nil {
		t.Fatal(err)
	}
	settings := testSettings(0)
	setInterfaceSettings(settings, listen, outgoing)
	if !s.setSessionSettings(settings) {
		t.Fatal("session was not created")
	}
	defer s.CloseSession()
	defer s.Closer.Set()

	for range 100 {
		if s.Session.IsPaused() { // not s.IsPaused, which tells what was asked for
			t.Fatal("session started paused")
		}
		if s.Session.IsListening() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no listener for %v", listen)
}

func TestSessionReloadAndClose(t *testing.T) {
	s := &Service{config: &config.Configuration{LimitAfterBuffering: true, DownloadRateLimit: 4000, UploadRateLimit: 3000}}
	s.q = NewQueue(s)

	if !s.setSessionSettings(testSettings(1000)) {
		t.Fatal("session was not created")
	}
	session := s.SessionGlobal

	// Reload must keep the session, torrents belong to it
	if !s.setSessionSettings(testSettings(2000)) {
		t.Fatal("settings were not applied on reload")
	}
	if s.SessionGlobal != session {
		t.Fatal("reload replaced the session")
	}

	for _, c := range []struct {
		name             string
		do               func()
		download, upload int
	}{
		{"reloaded", func() {}, 2000, 0},
		{"buffered", s.RestoreLimits, 4000, 3000},
		{"buffering again", s.SetBufferingLimits, 0, 3000},
		{"ended", func() { s.setLimits(0, 0) }, 0, 0},
	} {
		c.do()
		if got := sessionInts(s, "download_rate_limit", "upload_rate_limit"); !slices.Equal(got, []int{c.download, c.upload}) {
			t.Errorf("%s: download and upload limits %v, want %d, %d", c.name, got, c.download, c.upload)
		}
	}

	s.Closer.Set()
	s.CloseSession()

	if s.withSession(func(lt.SessionHandle) { t.Fatal("called on closed session") }) {
		t.Fatal("expected false for closed session")
	}
	// Late config watcher event must not create a new session
	if s.setSessionSettings(testSettings(0)) || s.SessionGlobal != nil {
		t.Fatal("session was created after close")
	}
	s.RestoreLimits()
	s.Pause()
	if s.IsPaused() {
		t.Fatal("closed session reported as paused")
	}
}

func sessionInts(s *Service, names ...string) (ret []int) {
	s.withSession(func(sh lt.SessionHandle) {
		pack := sh.GetSettings()
		defer lt.DeleteSettingsPack(pack)
		for _, name := range names {
			ret = append(ret, pack.GetInt(name))
		}
	})
	return
}

// What the user chose wins over a profile, and libtorrent.config over both, also when it is read again.
func TestUserSettingsWin(t *testing.T) {
	old := *config.Get()
	t.Cleanup(func() { config.Update(func(c *config.Configuration) { *c = old }) })
	dir := t.TempDir()
	config.Update(func(c *config.Configuration) { c.LibtorrentProfile, c.ProfilePath = profileHighSpeed, dir })
	custom := "# active_seeds=1\nactive_downloads = -1 # all\nalert_queue_size=\"1234\";\nenable_incoming_utp=true\nnonsense\n"
	if err := os.WriteFile(filepath.Join(dir, "libtorrent.config"), []byte(custom), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &Service{config: &config.Configuration{TorrentsPath: dir, ListenInterfaces: "127.0.0.1", ConnectionsLimit: 33, ConnTrackerLimit: 7,
		UseLibtorrentConfig: true, DisableDHT: true, DisableLSD: true, DisableUPNP: true, DisableTCP: true, DisableUTP: true}}
	s.q = NewQueue(s)
	defer s.CloseSession()
	defer s.Closer.Set()
	for range 2 {
		s.configure()
		s.startServices()
		got := sessionInts(s, "connections_limit", "connection_speed", "active_downloads", "alert_queue_size")
		if want := []int{33, 7, -1, 1234}; !slices.Equal(got, want) {
			t.Errorf("the session has %v, want %v", got, want)
		}
		s.withSession(func(sh lt.SessionHandle) {
			pack := sh.GetSettings()
			defer lt.DeleteSettingsPack(pack)
			if pack.GetBool("enable_incoming_tcp") || !pack.GetBool("enable_incoming_utp") || pack.GetInt("active_seeds") == 1 {
				t.Error("TCP is on, uTP of the file is off, or a comment was applied")
			}
		})
	}
}

func TestCloseSessionDoesNotWaitForStuckLoop(t *testing.T) {
	defer func(d time.Duration) { goroutinesCloseTimeout = d }(goroutinesCloseTimeout)
	goroutinesCloseTimeout = 50 * time.Millisecond

	s := &Service{}
	s.q = NewQueue(s)
	if !s.setSessionSettings(testSettings(0)) {
		t.Fatal("session was not created")
	}
	// A loop that never calls Done, like one blocked in a call to Kodi
	s.wg.Add(1)

	closed := make(chan struct{})
	go func() {
		s.CloseSession()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("CloseSession hangs on a stuck loop")
	}
	if s.SessionGlobal != nil {
		t.Fatal("session was not closed")
	}
}

func TestListenAddrs(t *testing.T) {
	ips := func(in ...string) (ret []net.IP) {
		for _, i := range in {
			ret = append(ret, net.ParseIP(i))
		}
		return
	}

	for _, c := range []struct {
		name   string
		listen []net.IP
		mapped map[string][]int
		want   []string
	}{
		{"no mapping uses the fallback port", ips("0.0.0.0"), nil, []string{"0.0.0.0:6891"}},
		{"wildcard listens on all mapped ports", ips("0.0.0.0"), map[string][]int{"0.0.0.0": {40000, 50000, 40000}},
			[]string{"0.0.0.0:40000", "0.0.0.0:50000"}},
		{"wildcard leaves other IPs out", ips("192.168.1.2", "0.0.0.0"), nil, []string{"0.0.0.0:6891"}},
		{"each IP its own ports", ips("192.168.1.2", "10.2.0.2", "::1"), map[string][]int{"10.2.0.2": {40000}},
			[]string{"10.2.0.2:40000", "192.168.1.2:6891", "[::1]:6891"}},
	} {
		if got := listenAddrs(c.listen, c.mapped, 6891); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRoutedListenIPs(t *testing.T) {
	explicit := net.ParseIP("192.168.1.2")
	if got := routedListenIPs([]net.IP{explicit}); len(got) != 1 || !got[0].Equal(explicit) {
		t.Errorf("explicit IP changed to %v", got)
	}
	routed, err := ip.LocalIPFor("192.0.2.1")
	if err != nil {
		t.Skip("no IPv4 route")
	}
	// An IPv6 wildcard without a route must not keep the IPv4 one from being used
	got := routedListenIPs([]net.IP{net.IPv4zero, net.IPv6zero})
	if len(got) == 0 || !got[0].Equal(routed) || slices.ContainsFunc(got, net.IP.IsUnspecified) {
		t.Errorf("got %v, want %v first and no wildcard", got, routed)
	}
}

func TestInterfaceSettingsKeepPort(t *testing.T) {
	s := &Service{config: &config.Configuration{ListenAutoDetectPort: true, ListenPortMin: 6871, ListenPortMax: 6879}}
	first, _, err := s.interfaceSettings(false, false)
	if err != nil {
		t.Fatal(err)
	}
	if s.listenPort < 6891 || s.listenPort > 6899 {
		t.Errorf("auto-detected port %d is not in 6891-6899", s.listenPort)
	}

	// A reload with the same listen settings keeps the port
	s.config = &config.Configuration{ListenAutoDetectPort: true, ListenPortMin: 6871, ListenPortMax: 6879}
	for range 10 {
		if again, _, _ := s.interfaceSettings(false, false); !slices.Equal(again, first) {
			t.Fatalf("listen interfaces changed from %v to %v", first, again)
		}
	}

	// Other listen settings take a port from their range
	s.config = &config.Configuration{ListenInterfaces: "127.0.0.1", ListenPortMin: 7000, ListenPortMax: 7000}
	if got, _, _ := s.interfaceSettings(false, false); !slices.Equal(got, []string{"127.0.0.1:7000"}) {
		t.Errorf("got %v, want 127.0.0.1:7000", got)
	}
}

// A VPN can come up after Elementum. Until then nothing may go around it, and the session has to be there.
func TestMissingInterface(t *testing.T) {
	loopback := ""
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		if ips, err := ip.InterfaceIPs(i.Name); err == nil && ips[0].IsLoopback() {
			loopback = i.Name
		}
	}
	if loopback == "" {
		t.Skip("no loopback interface")
	}

	for _, c := range []struct {
		name             string
		config           config.Configuration
		listen, outgoing []string
	}{
		{"listen", config.Configuration{ListenInterfaces: loopback + ", no such 0"}, nil, []string{loopback, "no such 0"}},
		{"outgoing", config.Configuration{ListenAutoDetectIP: true, OutgoingInterfaces: "no such 0"}, nil, []string{"no such 0"}},
		{"both", config.Configuration{ListenInterfaces: "127.0.0.1", OutgoingInterfaces: "no such 0"}, nil, []string{"no such 0"}},
	} {
		s := &Service{config: &c.config}
		listen, outgoing, err := s.availableInterfaces(false, false)
		if err == nil || !slices.Equal(listen, c.listen) || !slices.Equal(outgoing, c.outgoing) {
			t.Errorf("%s: listens on %q, connects through %q, %v", c.name, listen, outgoing, err)
		}
	}

	there := &Service{config: &config.Configuration{ListenInterfaces: loopback, OutgoingInterfaces: loopback + ", 127.0.0.1", ListenPortMin: 6900, ListenPortMax: 6900}}
	if listen, outgoing, err := there.availableInterfaces(false, false); err != nil || !slices.Contains(listen, "127.0.0.1:6900") || !slices.Equal(outgoing, []string{"127.0.0.1", "127.0.0.1"}) {
		t.Errorf("listens on %q, connects through %q, %v", listen, outgoing, err)
	}

	s := &Service{config: &config.Configuration{ListenInterfaces: "nosuch0", DisableNATPMP: true}}
	s.q = NewQueue(s)
	settings := testSettings(0)
	s.listenSettings, s.outgoingSettings, _ = s.availableInterfaces(false, false)
	setInterfaceSettings(settings, s.listenSettings, s.outgoingSettings)
	if !s.setSessionSettings(settings) {
		t.Fatal("no session without the interface")
	}
	defer s.CloseSession()
	defer s.Closer.Set()
	if s.updateInterfaces(true) || s.Session.IsListening() {
		t.Fatal("listens without the interface")
	}

	s.config = &config.Configuration{ListenInterfaces: loopback, DisableNATPMP: true} // it is there now
	if !s.updateInterfaces(true) || s.GetSettingStr("outgoing_interfaces") != "" {
		t.Fatalf("still connects only through %q", s.GetSettingStr("outgoing_interfaces"))
	}
	for range 100 {
		if s.Session.IsListening() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("does not listen on %q", s.listenSettings)
}

// ProtonVPN's gateway: asking for any port again gives the same one, asking for a port maps another external one
func TestMapPortsRenewalKeepsPort(t *testing.T) {
	gw := net.IPv4(127, 0, 0, 77)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: gw, Port: 5351})
	if err != nil {
		t.Skipf("no fake gateway: %v", err)
	}
	defer conn.Close()
	go func() {
		req := make([]byte, 64)
		for {
			n, addr, err := conn.ReadFromUDP(req)
			if err != nil {
				return
			}
			if n != 12 {
				continue
			}
			internal, external := binary.BigEndian.Uint16(req[4:]), uint16(50288)
			if internal == 0 {
				internal, external = 57612, 57612
			}
			resp := make([]byte, 16)
			resp[1] = req[1] | 0x80
			binary.BigEndian.PutUint16(resp[8:], internal)
			binary.BigEndian.PutUint16(resp[10:], external)
			copy(resp[12:], req[8:12])
			conn.WriteToUDP(resp, addr)
		}
	}()

	const local = "127.0.0.78"
	s := &Service{}
	client := natpmp.NewClientWithTimeout(gw, time.Second)
	if _, err := tryNatPort(client, 57612); err == nil {
		t.Fatal("the fake gateway let us pick the port")
	}
	s.mappedPorts.Store(local, PortMapping{Gateway: gw, Client: client, Port: 57612, Request: 0})
	s.mapPorts(map[string]net.IP{local: net.IPv4zero}, false)
	if value, ok := s.mappedPorts.Load(local); !ok || value.(PortMapping).Port != 57612 {
		t.Fatalf("mapping after renewal: %v, want port 57612", value)
	}
}

type progressHost struct {
	ui.Host
	shown, closed int
}

func (h *progressHost) Progress(ui.Progress) ui.ProgressHandle { h.shown++; return h }
func (h *progressHost) Update(int, string, string)             {}
func (h *progressHost) Canceled() bool                         { return false }
func (h *progressHost) Close()                                 { h.closed++ }

// The progress goes away when a video starts, it does not stay on the screen as it was.
func TestProgressDuringPlayback(t *testing.T) {
	s, h := &Service{config: &config.Configuration{DisableBgProgressPlayback: true}}, &progressHost{}
	active := []*activeTorrent{{torrentName: "a", progress: 10}}
	s.updateProgressDialog(h, active, 0, 0, 0)
	if h.shown != 1 || h.closed != 0 {
		t.Fatalf("without a video: shown %d times, closed %d", h.shown, h.closed)
	}
	s.players = []*Player{{}}
	s.updateProgressDialog(h, active, 0, 0, 0)
	if h.shown != 1 || h.closed != 1 {
		t.Errorf("with a video: shown %d times, closed %d", h.shown, h.closed)
	}
}
