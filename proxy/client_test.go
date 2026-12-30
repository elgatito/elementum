package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Lists send many requests at once, which must not need a new TLS connection each time.
func TestDirectClientReusesConnections(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(10 * time.Millisecond)
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	for range 5 {
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				resp, err := directClient.Get(srv.URL)
				if err != nil {
					t.Error(err)
					return
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			})
		}
		wg.Wait()
	}
	if n := conns.Load(); n > 40 {
		t.Errorf("100 requests opened %d connections", n)
	}
}

// A blocked address must not hold up the ones after it, and connections that come too late are closed.
func TestDialAny(t *testing.T) {
	var closed atomic.Int32
	dial := func(ctx context.Context, _, addr string) (net.Conn, error) {
		switch addr {
		case "refused":
			return nil, errors.New("refused")
		case "blocked":
			<-ctx.Done()
			return nil, ctx.Err()
		case "late": // connects just as another one has won
			<-ctx.Done()
			return fakeConn{addr: addr, closed: &closed}, nil
		}
		return fakeConn{addr: addr, closed: &closed}, nil
	}
	for _, test := range []struct {
		addrs []string
		want  string
		delay time.Duration
	}{
		{nil, "", 0},
		{[]string{"a", "b"}, "a", 0},
		{[]string{"refused", "refused", "b"}, "b", 0},
		{[]string{"refused", "refused"}, "", 0},
		{[]string{"blocked", "b"}, "b", dialDelay},
		{[]string{"blocked", "late", "refused", "b"}, "b", 2 * dialDelay},
	} {
		start := time.Now()
		got := ""
		if c := dialAny(context.Background(), dial, "tcp", test.addrs); c != nil {
			got = c.(fakeConn).addr
		}
		if took := time.Since(start); got != test.want || took < test.delay || took > test.delay+dialDelay {
			t.Errorf("%v: connected to %q after %s, want %q after %s", test.addrs, got, took, test.want, test.delay)
		}
	}
	for range 100 {
		if closed.Load() == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if closed.Load() != 1 {
		t.Errorf("%d late connections were closed, want 1", closed.Load())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if c := dialAny(ctx, dial, "tcp", []string{"blocked", "blocked"}); c != nil {
		t.Errorf("connected to %v after the end of the request", c)
	}
}

type fakeConn struct {
	net.Conn
	addr   string
	closed *atomic.Int32
}

func (c fakeConn) Close() error { c.closed.Add(1); return nil }
