package jsonrpc

import (
	"io"
	"net"
	"testing"
	"time"
)

// Kodi sends its notifications on every connection, also between a request and its answer.
func TestNotificationBeforeAnswer(t *testing.T) {
	for name, answer := range map[string]string{
		"result": `{"id":0,"jsonrpc":"2.0","result":"OK"}`,
		"error":  `{"id":0,"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params."}}`,
	} {
		client, kodi := net.Pipe()
		client.SetDeadline(time.Now().Add(5 * time.Second))
		go func() {
			kodi.Read(make([]byte, 1024))
			io.WriteString(kodi, `{"jsonrpc":"2.0","method":"VideoLibrary.OnUpdate","params":{"data":{"playcount":0},"sender":"xbmc"}}`+answer)
			kodi.Close()
		}()
		got := ""
		err := NewClient(client).Call("VideoLibrary.SetEpisodeDetails", map[string]int{"episodeid": 1}, &got)
		if isOK := got == "OK" && err == nil; isOK != (name == "result") {
			t.Errorf("%s: got %q, error %v", name, got, err)
		}
	}
}
