package xbmc

import (
	"net"
	"testing"
	"time"
)

// A Kodi that accepts the connection and never answers must not block the progress dialog calls.
func TestDialogCallsGiveUpOnHungAddon(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	oldPort, oldTimeout := XBMCExJSONRPCPort, dialogRPCTimeout
	defer func() { XBMCExJSONRPCPort, dialogRPCTimeout = oldPort, oldTimeout }()
	_, XBMCExJSONRPCPort, _ = net.SplitHostPort(l.Addr().String())
	dialogRPCTimeout = 200 * time.Millisecond

	h := &XBMCHost{Host: "127.0.0.1"}
	d := &DialogProgress{Host: h, hWnd: "1"}
	done := make(chan bool, 1)
	go func() {
		d.Update(1, "", "", "")
		canceled := d.IsCanceled()
		d.Close()
		h.PlaylistClear()
		done <- canceled
	}()

	select {
	case canceled := <-done:
		if canceled {
			t.Error("no answer is taken for a cancel")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dialog calls wait forever")
	}
}
