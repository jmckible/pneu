// Package testmem is an in-memory TCP network for tests of the listeners
// and links whose behaviour is a matter of time: leases, backoffs,
// timeouts. In a testing/synctest bubble the clock moves only while every
// goroutine waits on something in the bubble, which a loopback socket is
// not and everything here is, so such a test takes no real time and its
// intervals are exact however loaded the machine. Tests only.
package testmem

import (
	"context"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"syscall"
	"time"
)

// Buffer is how much one direction of a connection holds unread before a
// write waits, as a socket's buffers do.
const Buffer = 64 << 10

// Net is one network. Make it in the bubble it is used in.
type Net struct {
	mu   sync.Mutex
	port uint16
	lns  map[netip.AddrPort]*listener
}

// New is a network with nothing listening.
func New() *Net { return &Net{port: 40000, lns: map[netip.AddrPort]*listener{}} }

func (n *Net) nextPort() uint16 {
	n.port++
	return n.port
}

// Listen is net.Listen's: addr is an IP and a port, 0 for a free one.
func (n *Net) Listen(network, addr string) (net.Listener, error) {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if ap.Port() == 0 {
		ap = netip.AddrPortFrom(ap.Addr(), n.nextPort())
	}
	if n.lns[ap] != nil {
		return nil, &net.OpError{Op: "listen", Net: network, Addr: net.TCPAddrFromAddrPort(ap), Err: syscall.EADDRINUSE}
	}
	l := &listener{n: n, addr: ap, conns: make(chan net.Conn, 128), done: make(chan struct{})}
	n.lns[ap] = l
	return l, nil
}

// Dial is DialFrom 127.0.0.1.
func (n *Net) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	return n.DialFrom(ctx, netip.MustParseAddr("127.0.0.1"), network, addr)
}

// DialFrom connects from a port of src; ctx matters only before it, as
// nothing here takes time.
func (n *Net) DialFrom(ctx context.Context, src netip.Addr, network, addr string) (net.Conn, error) {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	refused := &net.OpError{Op: "dial", Net: network, Addr: net.TCPAddrFromAddrPort(ap), Err: syscall.ECONNREFUSED}
	l := n.lns[ap]
	if l == nil {
		return nil, refused
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	from := netip.AddrPortFrom(src, n.nextPort())
	up, down := newHalf(), newHalf()
	select {
	case l.conns <- &conn{r: up, w: down, local: ap, remote: from}:
		return &conn{r: down, w: up, local: from, remote: ap}, nil
	default: // the backlog is full
		return nil, refused
	}
}

type listener struct {
	n     *Net
	addr  netip.AddrPort
	conns chan net.Conn
	once  sync.Once
	done  chan struct{}
}

func (l *listener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	default:
	}
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *listener) Addr() net.Addr { return net.TCPAddrFromAddrPort(l.addr) }

// Close refuses later dials and closes what was never accepted.
func (l *listener) Close() error {
	l.once.Do(func() {
		l.n.mu.Lock()
		defer l.n.mu.Unlock()
		delete(l.n.lns, l.addr)
		close(l.done)
		for {
			select {
			case c := <-l.conns:
				c.Close()
			default:
				return
			}
		}
	})
	return nil
}

// half is one direction: what its writer wrote and its reader hasn't read.
type half struct {
	mu         sync.Mutex
	buf        []byte
	rgone      bool // the reader closed
	wgone      bool // the writer closed
	rdue, wdue time.Time
	changed    chan struct{} // closed, and replaced, at every change
}

func newHalf() *half { return &half{changed: make(chan struct{})} }

// update makes a change and wakes whoever waits on this direction.
func (h *half) update(f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f()
	h.wakeLocked()
}

func (h *half) wakeLocked() {
	close(h.changed)
	h.changed = make(chan struct{})
}

// wait returns at the next change, or once due has passed.
func wait(changed <-chan struct{}, due time.Time) {
	if due.IsZero() {
		<-changed
		return
	}
	t := time.NewTimer(time.Until(due))
	defer t.Stop()
	select {
	case <-changed:
	case <-t.C:
	}
}

func past(due time.Time) bool { return !due.IsZero() && !time.Now().Before(due) }

type conn struct {
	r, w          *half
	local, remote netip.AddrPort
}

func (c *conn) fail(op string, err error) error {
	return &net.OpError{Op: op, Net: "tcp", Source: c.LocalAddr(), Addr: c.RemoteAddr(), Err: err}
}

func (c *conn) Read(b []byte) (int, error) {
	h := c.r
	for {
		h.mu.Lock()
		switch {
		case h.rgone:
			h.mu.Unlock()
			return 0, c.fail("read", net.ErrClosed)
		case past(h.rdue):
			h.mu.Unlock()
			return 0, c.fail("read", os.ErrDeadlineExceeded)
		case len(b) == 0:
			h.mu.Unlock()
			return 0, nil
		case len(h.buf) > 0:
			n := copy(b, h.buf)
			h.buf = h.buf[n:]
			h.wakeLocked()
			h.mu.Unlock()
			return n, nil
		case h.wgone:
			h.mu.Unlock()
			return 0, io.EOF
		}
		changed, due := h.changed, h.rdue
		h.mu.Unlock()
		wait(changed, due)
	}
}

func (c *conn) Write(b []byte) (int, error) {
	h, n := c.w, 0
	for {
		h.mu.Lock()
		switch {
		case h.wgone:
			h.mu.Unlock()
			return n, c.fail("write", net.ErrClosed)
		case past(h.wdue):
			h.mu.Unlock()
			return n, c.fail("write", os.ErrDeadlineExceeded)
		case h.rgone:
			h.mu.Unlock()
			return n, c.fail("write", syscall.EPIPE)
		}
		if k := min(len(b)-n, Buffer-len(h.buf)); k > 0 {
			h.buf = append(h.buf, b[n:n+k]...)
			n += k
			h.wakeLocked()
		}
		if n == len(b) {
			h.mu.Unlock()
			return n, nil
		}
		changed, due := h.changed, h.wdue
		h.mu.Unlock()
		wait(changed, due)
	}
}

// Close ends both directions; the far side still reads what was written.
// Writing ends first: whoever this side's failed read wakes finds, as on a
// socket, nothing more to be said (TLS would say goodbye, and the far side
// would never see the EOF).
func (c *conn) Close() error {
	c.w.update(func() { c.w.wgone = true })
	c.r.update(func() { c.r.rgone, c.r.buf = true, nil })
	return nil
}

func (c *conn) LocalAddr() net.Addr  { return net.TCPAddrFromAddrPort(c.local) }
func (c *conn) RemoteAddr() net.Addr { return net.TCPAddrFromAddrPort(c.remote) }

func (c *conn) SetDeadline(t time.Time) error {
	c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}

func (c *conn) SetReadDeadline(t time.Time) error {
	c.r.update(func() { c.r.rdue = t })
	return nil
}

func (c *conn) SetWriteDeadline(t time.Time) error {
	c.w.update(func() { c.w.wdue = t })
	return nil
}
