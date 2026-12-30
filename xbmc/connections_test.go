package xbmc

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elgatito/elementum/xbmc/xbmctest"
)

// usePorts sets the ports of Kodi and the add-on for a test
func usePorts(t *testing.T, kodi, addon string) *XBMCHost {
	oldKodi, oldAddon := XBMCJSONRPCPort, XBMCExJSONRPCPort
	XBMCJSONRPCPort, XBMCExJSONRPCPort = kodi, addon
	t.Cleanup(func() { XBMCJSONRPCPort, XBMCExJSONRPCPort = oldKodi, oldAddon })
	return &XBMCHost{Host: "127.0.0.1"}
}

// countConnections is a proxy to a port, which returns its own port, the number of connections made, and a func to close them.
func countConnections(t *testing.T, port string) (string, *atomic.Int32, func()) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var count atomic.Int32
	var mu sync.Mutex
	var open []net.Conn
	closeAll := func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range open {
			c.Close()
		}
		open = nil
	}
	t.Cleanup(func() { l.Close(); closeAll() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			to, err := net.Dial("tcp", "127.0.0.1:"+port)
			if err != nil {
				c.Close()
				continue
			}
			count.Add(1)
			mu.Lock()
			open = append(open, c, to)
			mu.Unlock()
			go io.Copy(to, c)
			go io.Copy(c, to)
		}
	}()
	_, own, _ := net.SplitHostPort(l.Addr().String())
	return own, &count, closeAll
}

func TestConnectionsAreReused(t *testing.T) {
	release := make(chan struct{})
	port, count, closeAll := countConnections(t, xbmctest.Serve(t, func(req xbmctest.Request) any {
		switch req.Method {
		case "wrong":
			return errors.New("Failed to execute method.")
		case "slow":
			<-release
		}
		return req.Method
	}))
	h := usePorts(t, port, port)
	call := func(method string) {
		t.Helper()
		got := ""
		if err := h.executeJSONRPC(method, &got, nil); err != nil || got != method {
			t.Errorf("%s: got %q, %v", method, got, err)
		}
	}
	want := func(what string, n int32) {
		t.Helper()
		if got := count.Load(); got != n {
			t.Errorf("%s: %d connections, want %d", what, got, n)
		}
	}

	call("a")
	if err := h.executeJSONRPC("wrong", nil, nil); err == nil || !strings.Contains(err.Error(), "invalid error") {
		t.Errorf("Kodi's error: %v", err)
	}
	h.executeJSONRPCEx("b", nil, nil)
	call("c")
	want("one after another", 1)

	// A slow call does not hold up another one
	done := make(chan struct{})
	go func() { call("slow"); close(done) }()
	time.Sleep(50 * time.Millisecond)
	call("d")
	want("during a slow call", 2)
	close(release)
	<-done

	closeAll() // Kodi restarts
	time.Sleep(50 * time.Millisecond)
	call("e")
	want("after a restart", 3)

	old := idleTimeout
	defer func() { idleTimeout = old }()
	idleTimeout = 10 * time.Millisecond
	call("f")
	time.Sleep(100 * time.Millisecond)
	idle.Lock()
	left := len(idle.conns["127.0.0.1:"+port])
	idle.Unlock()
	if left != 0 {
		t.Errorf("%d connections are kept for longer", left)
	}
	call("g")
	want("after the idle time", 4)
}

// An answer that comes too late must not become the answer of the next call.
func TestLateAnswer(t *testing.T) {
	h := usePorts(t, xbmctest.Serve(t, func(req xbmctest.Request) any {
		if req.Method == "late" {
			time.Sleep(100 * time.Millisecond)
		}
		return req.Method
	}), "1")
	old := jsonRPCTimeout
	defer func() { jsonRPCTimeout = old }()

	jsonRPCTimeout = 30 * time.Millisecond
	if err := h.executeJSONRPC("late", nil, nil); err == nil {
		t.Error("no timeout")
	}
	jsonRPCTimeout = 5 * time.Second
	time.Sleep(100 * time.Millisecond)
	got := ""
	if err := h.executeJSONRPC("next", &got, nil); err != nil || got != "next" {
		t.Errorf("got %q, %v", got, err)
	}
}

// Many calls at the same time share the connections, each gets its own answer.
func TestConnectionsInParallel(t *testing.T) {
	h := usePorts(t, xbmctest.Serve(t, func(req xbmctest.Request) any { return req.Params }), "1")
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := []int{}
			if err := h.executeJSONRPC("echo", &got, Args{i}); err != nil || len(got) != 1 || got[0] != i {
				t.Errorf("%d: got %v, %v", i, got, err)
			}
		}()
	}
	wg.Wait()
	idle.Lock()
	defer idle.Unlock()
	if n := len(idle.conns[net.JoinHostPort("127.0.0.1", XBMCJSONRPCPort)]); n > maxIdle {
		t.Errorf("%d idle connections", n)
	}
}

// The answers of Kodi 20 and of the add-on while a video plays and after it.
func TestPlayerState(t *testing.T) {
	playing := true
	var kodiCalls, addonCalls atomic.Int32
	kodi := xbmctest.Serve(t, func(req xbmctest.Request) any {
		kodiCalls.Add(1)
		switch {
		case req.Method == "Player.GetProperties" && playing:
			return json.RawMessage(`{"time":{"hours":1,"milliseconds":219,"minutes":2,"seconds":9},"totaltime":{"hours":2,"milliseconds":0,"minutes":3,"seconds":20}}`)
		case req.Method == "Player.GetProperties":
			return json.RawMessage(`{"time":{"hours":0,"milliseconds":0,"minutes":0,"seconds":0},"totaltime":{"hours":0,"milliseconds":0,"minutes":0,"seconds":0}}`)
		}
		return map[string]bool{"Player.HasMedia": playing, "Player.Paused": false}
	})
	addon := xbmctest.Serve(t, func(req xbmctest.Request) any {
		addonCalls.Add(1)
		switch {
		case req.Method == "GetInfoBooleans":
			return map[string]bool{"Player.Paused": false}
		case req.Method == "Player_IsPlaying" && playing:
			return 1
		case req.Method == "Player_IsPlaying":
			return 0
		case playing:
			return map[string]string{"watchedTime": "3729.219", "videoDuration": "7400.0", "error": ""}
		}
		return map[string]string{"watchedTime": "0", "videoDuration": "0", "error": "Stopped playing: RuntimeError('Kodi is not playing any media file')"}
	})

	for name, port := range map[string]string{"Kodi": kodi, "the add-on": "1"} {
		h := usePorts(t, port, addon)
		kodiCalls.Store(0)
		addonCalls.Store(0)
		for _, playing = range []bool{true, false} {
			if got := h.PlayerIsPlaying(); got != playing {
				t.Errorf("%s: playing %v, want %v", name, got, playing)
			}
			watched, duration, ok := h.GetWatchTimes()
			if ok != playing || (playing && (watched != 3729.219 || duration != 7400)) {
				t.Errorf("%s: playing %v, at %v of %v, %v", name, playing, watched, duration, ok)
			}
			if state, ok := h.InfoBooleans("Player.Paused")["Player.Paused"]; state || !ok {
				t.Errorf("%s: paused %v, known %v", name, state, ok)
			}
		}
		if k, a := kodiCalls.Load(), addonCalls.Load(); (k > 0) == (a > 0) {
			t.Errorf("%s: %d calls to Kodi, %d to the add-on", name, k, a)
		}
	}
}

// A Kodi that does not accept calls costs its timeout once, not once a second.
func TestSilentKodiIsNotAskedAgain(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0") // accepts connections, never answers
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	h := usePorts(t, port, xbmctest.Serve(t, func(xbmctest.Request) any { return 1 }))
	old := askKodiTimeout
	defer func() { askKodiTimeout = old }()
	askKodiTimeout = 200 * time.Millisecond

	start := time.Now()
	for range 20 {
		if !h.PlayerIsPlaying() {
			t.Fatal("the add-on says that it plays")
		}
	}
	if d := time.Since(start); d > 3*askKodiTimeout {
		t.Errorf("20 calls took %s", d)
	}
}

// Without a Kodi every call has no answer, and a question counts as not confirmed.
func TestNoKodi(t *testing.T) {
	var h *XBMCHost
	h.Refresh()
	h.PlayURL("plugin://")
	h.Notify("title", "LOCALIZE[30214]", "")
	if addons := h.GetAddons(); addons == nil || len(addons.Addons) != 0 {
		t.Errorf("add-ons: %v", addons)
	}
	if h.IsLocal() || h.InfoLabel("ListItem.Label") != "" || h.PlayerIsPlaying() || h.ListDialog("title", "a", "b") != -1 || h.DialogConfirmNonTimed("title", "sure?") {
		t.Error("an answer of no Kodi")
	}
}
