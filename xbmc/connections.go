package xbmc

import (
	"errors"
	"net"
	"net/rpc"
	"slices"
	"time"

	"github.com/anacrolix/sync"

	"github.com/elgatito/elementum/jsonrpc"
)

const (
	dialTimeout = 5 * time.Second
	maxIdle     = 4 // connections for each address
)

// idleTimeout is short: a machine that went to sleep does not close its connections, and a call would wait for the answer
var idleTimeout = 30 * time.Second

// connection carries one call at a time, so a slow one does not hold up the others.
type connection struct {
	*rpc.Client
	conn   net.Conn
	expiry *time.Timer
}

// idle has the connections that wait for the next call. Kodi logs every new one (#1224), and the add-on starts a thread for it.
var idle = struct {
	sync.Mutex
	conns map[string][]*connection // by address
}{conns: map[string][]*connection{}}

func takeIdle(addr string) *connection {
	idle.Lock()
	defer idle.Unlock()

	conns := idle.conns[addr]
	if len(conns) == 0 {
		return nil
	}
	c := conns[len(conns)-1]
	idle.conns[addr] = conns[:len(conns)-1]
	c.expiry.Stop()
	return c
}

func keepIdle(addr string, c *connection) {
	idle.Lock()
	defer idle.Unlock()

	if len(idle.conns[addr]) >= maxIdle {
		c.Close()
		return
	}
	idle.conns[addr] = append(idle.conns[addr], c)
	c.expiry = time.AfterFunc(idleTimeout, func() {
		idle.Lock()
		defer idle.Unlock()

		if i := slices.Index(idle.conns[addr], c); i >= 0 { // else a call has just taken it
			idle.conns[addr] = slices.Delete(idle.conns[addr], i, i+1)
			c.Close()
		}
	})
}

// errNoKodi is the answer to every call when no Kodi is connected, as the Web UI and players work without one.
var errNoKodi = errors.New("no Kodi is connected")

// call sends a request to a port of the host and waits for the answer, forever if timeout is 0.
func (h *XBMCHost) call(port, method string, params, retVal any, timeout time.Duration) error {
	if h == nil {
		return errNoKodi
	}
	if params == nil {
		params = Args{}
	}
	addr := net.JoinHostPort(h.Host, port)
	for {
		c := takeIdle(addr)
		isNew := c == nil
		if isNew {
			wait := dialTimeout
			if timeout > 0 {
				wait = min(wait, timeout)
			}
			conn, err := net.DialTimeout("tcp", addr, wait)
			if err != nil {
				return err
			}
			c = &connection{Client: jsonrpc.NewClient(conn), conn: conn}
		}

		if timeout > 0 {
			c.conn.SetDeadline(time.Now().Add(timeout))
		}
		err := c.Call(method, params, retVal)
		if err == nil || isAnswer(err) {
			c.conn.SetDeadline(time.Time{})
			keepIdle(addr, c)
			return err
		}
		c.Close()
		// ErrShutdown: Kodi has closed the connection while it was idle, and the request was not sent
		if isNew || !errors.Is(err, rpc.ErrShutdown) {
			return err
		}
	}
}

// isAnswer reports whether the error is the answer to a call, and not a failure of the connection
func isAnswer(err error) bool {
	var answer rpc.ServerError
	return errors.As(err, &answer)
}

// logUnreachable logs the error of a call that did not reach its target
func logUnreachable(err error, target string) error {
	var netErr *net.OpError
	if errors.As(err, &netErr) && netErr.Op == "dial" {
		log.Error(err)
		log.Criticalf("No available JSON-RPC connection to %s", target)
	}
	return err
}
