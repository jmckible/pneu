package webpushtest

import (
	"bufio"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// Mode is where new connections go. ModeNormal is the push service. The
// others are a raw listener speaking just enough of a protocol to do one
// thing a real service may do, which net/http's server won't do on
// demand:
//
//   - ModeRefuseStream: HTTP/2; every request stream is answered
//     RST_STREAM REFUSED_STREAM.
//   - ModeGoAway: HTTP/2; every request stream is answered GOAWAY with
//     last stream 0, then the connection closes.
//   - ModeHTTP1Unsolicited: HTTP/1.1 only; each request is answered 201,
//     then, 30ms later, unsolicited bytes quoting the request's path (an
//     endpoint's capability) arrive on the connection.
//   - ModeHTTP1Early: HTTP/1.1 only, TLS 1.2 (whose handshake the server
//     finishes last, so its first bytes can follow its Finished at
//     once); the moment the handshake is done, before any request,
//     an answer carrying EarlyMarker arrives; then requests are answered
//     201.
//   - ModeSlowHandshake: the TLS handshake starts SlowHandshake after
//     the TCP accept; if it completes, the connection is held, nothing
//     sent, until the client closes it.
//   - ModeStallData: HTTP/2 over an in-memory pipe (no kernel buffer, so
//     a write blocks until the far side reads): the request is read
//     whole, answered with HEADERS 201 and 16 KiB of DATA without
//     END_STREAM, and then nothing more is read from the client.
//   - ModeEarly201H2: HTTP/2 over the pipe; its SETTINGS grant no stream
//     credit (INITIAL_WINDOW_SIZE 0) and no WINDOW_UPDATE ever follows;
//     a request's HEADERS is answered 201 at once, and the connection
//     closes 50ms later. The SETTINGS wait for the client's reader before
//     its preface is read, but Go's client applies them only if its
//     reader wins a race with its writer (a 3 KiB body fits the default
//     window it may use until then): EarlyData says, after the
//     connection is gone, whether a body came anyway.
//   - ModeEarly201H1: HTTP/1.1 over the pipe; a 201 is written the
//     moment the handshake is done, and nothing the client writes is
//     ever read.
//
// RawStreams counts the requests the raw listener saw, whatever the mode;
// OpenConns, the connections open on the fake's side, either listener.
// The fake never gives up on a connection of its own accord: one the
// client leaves open stays open until Close.
type Mode int

const (
	ModeNormal Mode = iota
	ModeRefuseStream
	ModeGoAway
	ModeHTTP1Unsolicited
	ModeHTTP1Early
	ModeSlowHandshake
	ModeStallData
	ModeEarly201H2
	ModeEarly201H1
)

// EarlyMarker is in ModeHTTP1Early's unsolicited answer: a stand-in for
// a capability, which no log may show.
const EarlyMarker = "EarlyUnsolicitedCapability7Q2"

// SlowHandshake is how long ModeSlowHandshake waits before its TLS
// handshake.
const SlowHandshake = 300 * time.Millisecond

// SetMode sets where connections made from now on go.
func (f *Fake) SetMode(m Mode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = m
}

// Mode is the current mode.
func (f *Fake) Mode() Mode {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mode
}

// EarlyData is how many bytes of DATA ModeEarly201H2 has read, in all:
// zero if every client honoured its zero credit.
func (f *Fake) EarlyData() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.earlyData
}

// OpenConns is how many connections are open on the fake's side.
func (f *Fake) OpenConns() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

func (f *Fake) opened(d int) {
	f.mu.Lock()
	f.open += d
	f.mu.Unlock()
}

// RawStreams is how many requests (HTTP/2 HEADERS opening a stream, or
// HTTP/1 requests) the raw listener has seen.
func (f *Fake) RawStreams() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.streams
}

// hold has Close close c, a connection net/http's server doesn't have.
func (f *Fake) hold(c net.Conn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	select {
	case <-f.closed:
		c.Close()
	default:
		f.held = append(f.held, c)
	}
}

func (f *Fake) startRaw(cert tls.Certificate) error {
	base := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	f.h2TLS = base.Clone()
	f.h2TLS.NextProtos = []string{"h2"}
	// On a synchronous pipe, TLS 1.3's session tickets (written as the
	// client writes its Finished) would deadlock the handshake.
	f.h2TLS.SessionTicketsDisabled = true
	cfg := base.Clone()
	cfg.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		c := base.Clone()
		switch f.Mode() {
		case ModeHTTP1Unsolicited:
			c.NextProtos = []string{"http/1.1"}
		case ModeHTTP1Early:
			c.NextProtos = []string{"http/1.1"}
			c.MaxVersion = tls.VersionTLS12
		default:
			c.NextProtos = []string{"h2"}
		}
		return c, nil
	}
	ln, err := f.listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	f.raw = ln
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.opened(1)
			f.hold(c)
			hc := &holdConn{Conn: c, hold: f.Mode() == ModeHTTP1Early}
			go f.serveRaw(tls.Server(hc, cfg), hc)
		}
	}()
	return nil
}

func (f *Fake) count() {
	f.mu.Lock()
	f.streams++
	f.mu.Unlock()
}

func (f *Fake) serveRaw(c *tls.Conn, hc *holdConn) {
	defer f.opened(-1)
	defer c.Close()
	mode := f.Mode()
	if mode == ModeSlowHandshake {
		select {
		case <-time.After(SlowHandshake):
		case <-f.closed:
			return
		}
	}
	if c.Handshake() != nil {
		return
	}
	if mode == ModeSlowHandshake {
		io.Copy(io.Discard, c) // held until the client goes
		return
	}
	if c.ConnectionState().NegotiatedProtocol != "h2" {
		if mode == ModeHTTP1Early {
			// Sent with the handshake's last flight, in one write: the
			// client has the answer the moment its handshake is done.
			io.WriteString(c, "HTTP/1.1 200 OK\r\nX-Echo: "+EarlyMarker+"\r\nContent-Length: 0\r\n\r\n")
			if hc.release() != nil {
				return
			}
		}
		f.serveH1(c)
		return
	}
	f.serveH2(c, mode)
}

type rawFrame struct {
	typ, flags byte
	stream     uint32
	payload    []byte
}

// readFrames reads the client's preface and then its frames, queued: on
// a synchronous pipe, reading apart from writing is what keeps the two
// sides from blocking on each other's writes. Once stop is closed it
// reads nothing more, but for a read already in progress.
func readFrames(c net.Conn, stop <-chan struct{}) <-chan rawFrame {
	frames := make(chan rawFrame, 64)
	go func() {
		defer close(frames)
		br := bufio.NewReader(c)
		preface := make([]byte, 24)
		if _, err := io.ReadFull(br, preface); err != nil || string(preface) != "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n" {
			return
		}
		for {
			select {
			case <-stop:
				return
			default:
			}
			var h [9]byte
			if _, err := io.ReadFull(br, h[:]); err != nil {
				return
			}
			fr := rawFrame{typ: h[3], flags: h[4], stream: binary.BigEndian.Uint32(h[5:]) & 0x7fffffff}
			fr.payload = make([]byte, int(h[0])<<16|int(h[1])<<8|int(h[2]))
			if _, err := io.ReadFull(br, fr.payload); err != nil {
				return
			}
			select {
			case frames <- fr:
			case <-stop:
				return
			}
		}
	}()
	return frames
}

func (f *Fake) serveH2(c net.Conn, mode Mode) {
	stop := make(chan struct{})
	var once sync.Once
	halt := func() { once.Do(func() { close(stop) }) }
	defer halt()
	if mode == ModeEarly201H2 {
		// Waiting for the client's read before its preface is read: the
		// client's reader has it the moment it starts.
		wrote := make(chan struct{})
		go func() {
			defer close(wrote)
			frame(c, 0x4, 0, 0, []byte{0, 0x4, 0, 0, 0, 0}) // SETTINGS_INITIAL_WINDOW_SIZE 0
		}()
		defer func() { <-wrote }()
	}
	frames := readFrames(c, stop)
	if mode != ModeEarly201H2 {
		frame(c, 0x4, 0, 0, nil) // SETTINGS
	}
	var end <-chan time.Time
	for {
		var fr rawFrame
		select {
		case f, ok := <-frames:
			if !ok {
				return
			}
			fr = f
		case <-end:
			return
		}
		switch fr.typ {
		case 0x4: // SETTINGS
			if fr.flags&0x1 == 0 {
				frame(c, 0x4, 0x1, 0, nil)
			}
		case 0x6: // PING
			if fr.flags&0x1 == 0 {
				frame(c, 0x6, 0x1, 0, fr.payload)
			}
		case 0x0: // DATA
			if mode == ModeEarly201H2 {
				f.mu.Lock()
				f.earlyData += len(fr.payload)
				f.mu.Unlock()
			}
			if mode == ModeStallData && fr.flags&0x1 != 0 { // END_STREAM: the request is in
				// :status 201, a literal with :status's static index (8).
				// Stop reading first, a read in progress included, so
				// whatever the client writes next waits for good.
				halt()
				c.SetReadDeadline(time.Unix(1, 0))
				for range frames {
				}
				frame(c, 0x1, 0x4, fr.stream, []byte{0x08, 0x03, '2', '0', '1'})
				frame(c, 0x0, 0, fr.stream, make([]byte, 16<<10))
				<-f.closed // nothing more is read
				return
			}
		case 0x1: // HEADERS: a request stream
			f.count()
			if mode == ModeStallData {
				continue
			}
			if mode == ModeEarly201H2 {
				// Answer 201 without END_STREAM, and go 50ms later.
				frame(c, 0x1, 0x4, fr.stream, []byte{0x08, 0x03, '2', '0', '1'})
				end = time.After(50 * time.Millisecond)
				continue
			}
			if mode == ModeGoAway {
				frame(c, 0x7, 0, 0, make([]byte, 8)) // last stream 0, NO_ERROR
				time.Sleep(20 * time.Millisecond)
				return
			}
			frame(c, 0x3, 0, fr.stream, binary.BigEndian.AppendUint32(nil, 0x7)) // RST_STREAM REFUSED_STREAM
		}
	}
}

func frame(w io.Writer, typ, flags byte, stream uint32, payload []byte) {
	b := []byte{byte(len(payload) >> 16), byte(len(payload) >> 8), byte(len(payload)), typ, flags}
	b = binary.BigEndian.AppendUint32(b, stream)
	w.Write(append(b, payload...))
}

func (f *Fake) serveH1(c net.Conn) {
	br := bufio.NewReader(c)
	for {
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		io.Copy(io.Discard, req.Body)
		f.count()
		io.WriteString(c, "HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n")
		time.Sleep(30 * time.Millisecond)
		io.WriteString(c, "HTTP/1.1 200 OK\r\nX-Echo: "+req.URL.Path+"\r\n\r\n")
	}
}

// pipe is the pipe modes' connection: one end of an in-memory pipe, the
// fake serving the other.
func (f *Fake) pipe(mode Mode) (net.Conn, error) {
	client, server := net.Pipe()
	cfg := f.h2TLS
	if mode == ModeEarly201H1 {
		cfg = cfg.Clone()
		cfg.NextProtos = []string{"http/1.1"}
	}
	f.opened(1)
	f.hold(server)
	go func() {
		defer f.opened(-1)
		defer server.Close()
		c := tls.Server(server, cfg)
		if c.Handshake() != nil || c.ConnectionState().NegotiatedProtocol != cfg.NextProtos[0] {
			return
		}
		if mode == ModeEarly201H1 {
			io.WriteString(c, "HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n")
			<-f.closed // nothing is read
			return
		}
		f.serveH2(c, mode)
	}()
	return client, nil
}

// holdConn, while hold is set, keeps what is written until the next
// Read (or release), then writes it all at once: ModeHTTP1Early's way of
// putting TLS 1.2's last flight and the first application bytes in one
// TCP write.
type holdConn struct {
	net.Conn
	mu   sync.Mutex
	hold bool
	buf  []byte
}

func (h *holdConn) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hold {
		h.buf = append(h.buf, p...)
		return len(p), nil
	}
	return h.Conn.Write(p)
}

func (h *holdConn) Read(p []byte) (int, error) {
	if err := h.flush(false); err != nil {
		return 0, err
	}
	return h.Conn.Read(p)
}

func (h *holdConn) flush(stop bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if stop {
		h.hold = false
	}
	if len(h.buf) == 0 {
		return nil
	}
	_, err := h.Conn.Write(h.buf)
	h.buf = nil
	return err
}

// release writes what is held and stops holding.
func (h *holdConn) release() error { return h.flush(true) }
