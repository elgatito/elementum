// Package xbmctest has a fake of Kodi and its add-on for tests.
package xbmctest

import (
	"encoding/json"
	"net"
	"testing"
)

// Request is a call to the fake.
type Request struct {
	ID     uint64
	Method string
	Params json.RawMessage
}

// Serve starts a fake that answers calls of JSON-RPC as Kodi and the add-on do, with any number of calls for a connection.
// An error of answer becomes the error of the call. Serve returns the port, tests set it for xbmc.
func Serve(t testing.TB, answer func(Request) any) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				in, out := json.NewDecoder(c), json.NewEncoder(c)
				for {
					var req Request
					if in.Decode(&req) != nil {
						return
					}
					res := map[string]any{"jsonrpc": "2.0", "id": req.ID}
					switch v := answer(req).(type) {
					case error:
						res["error"] = map[string]any{"code": -32100, "message": v.Error()}
					default:
						res["result"] = v
					}
					if out.Encode(res) != nil {
						return
					}
				}
			}()
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}
