package webpush

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmem"
)

// TestPublicAddr is the address check's hostile table: each refusal its
// own case.
func TestPublicAddr(t *testing.T) {
	for _, c := range []struct {
		addr string
		ok   bool
	}{
		{"11.22.33.44", true},
		{"17.253.144.10", true},
		{"8.8.8.8", true},
		{"2a00:1450:4001:80b::200e", true},
		{"2620:149:a44::1", true},
		{"::ffff:11.22.33.44", true}, // mapped: judged as the IPv4 address

		{"127.0.0.1", false},
		{"127.255.255.254", false},
		{"0.0.0.0", false},
		{"0.1.2.3", false},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"172.31.255.255", false},
		{"192.168.1.1", false},
		{"169.254.169.254", false}, // cloud metadata
		{"100.64.0.1", false},      // the tailnet (CGNAT)
		{"100.100.100.100", false}, // tailscale's resolver
		{"100.127.255.255", false},
		{"192.0.0.8", false},
		{"192.0.2.1", false},
		{"192.88.99.1", false},
		{"198.18.0.1", false},
		{"198.19.255.255", false},
		{"198.51.100.1", false},
		{"203.0.113.1", false},
		{"224.0.0.1", false},
		{"239.255.255.250", false},
		{"240.0.0.1", false},
		{"255.255.255.255", false},
		{"::", false},
		{"::1", false},
		{"::ffff:127.0.0.1", false},
		{"::ffff:10.0.0.1", false},
		{"::ffff:100.64.0.1", false},
		{"::127.0.0.1", false},     // IPv4-compatible
		{"64:ff9b::7f00:1", false}, // NAT64 of 127.0.0.1
		{"64:ff9b:1::a00:1", false},
		{"100::1", false},
		{"2001::1", false},        // Teredo
		{"2001:db8::1", false},    // documentation
		{"2002:7f00:1::1", false}, // 6to4 of 127.0.0.1
		{"3fff::1", false},        // documentation
		{"fc00::1", false},
		{"fd7a:115c:a1e0::1", false}, // the tailnet's IPv6
		{"fe80::1", false},
		{"fec0::1", false},
		{"ff02::1", false},
		{"fe80::1%eth0", false},
		{"2a00:1450:4001:80b::200e%eth0", false},
	} {
		a, err := netip.ParseAddr(c.addr)
		if err != nil {
			t.Fatalf("%s: %v", c.addr, err)
		}
		if got := publicAddr(a); got != c.ok {
			t.Errorf("publicAddr(%s) = %v", c.addr, got)
		}
	}
	if publicAddr(netip.Addr{}) {
		t.Error("the zero address")
	}
}

func TestDialRefuses(t *testing.T) {
	connects := 0
	d := &dialer{
		connect: func(ctx context.Context, network, addr string) (net.Conn, error) {
			connects++
			return nil, errors.New("connect")
		},
	}
	answer := func(addrs ...string) {
		d.resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			var as []netip.Addr
			for _, s := range addrs {
				as = append(as, netip.MustParseAddr(s))
			}
			return as, nil
		}
	}
	for _, c := range []struct {
		name, addr string
		answer     []string
		want       error
	}{
		{"loopback answer", "web.push.apple.com:443", []string{"127.0.0.1"}, errAddress},
		{"private among public", "web.push.apple.com:443", []string{"11.22.33.44", "10.0.0.1"}, errAddress},
		{"private first", "web.push.apple.com:443", []string{"192.168.0.1", "11.22.33.44"}, errAddress},
		{"tailnet answer", "web.push.apple.com:443", []string{"100.101.102.103"}, errAddress},
		{"mapped loopback", "web.push.apple.com:443", []string{"::ffff:127.0.0.1"}, errAddress},
		{"another host", "push.example.com:443", []string{"11.22.33.44"}, errHost},
		{"another port", "web.push.apple.com:80", []string{"11.22.33.44"}, errHost},
		{"an address for a host", "11.22.33.44:443", []string{"11.22.33.44"}, errHost},
	} {
		connects = 0
		answer(c.answer...)
		_, err := d.DialContext(context.Background(), "tcp", c.addr)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
		if connects != 0 {
			t.Errorf("%s: connected", c.name)
		}
	}

	// Connects go to the checked addresses, port 443, in order.
	var got []string
	d.connect = func(ctx context.Context, network, addr string) (net.Conn, error) {
		got = append(got, addr)
		return nil, errors.New("refused")
	}
	answer("11.22.33.44", "::ffff:11.22.33.45", "2a00:1450:4001:80b::200e")
	if _, err := d.DialContext(context.Background(), "tcp", "web.push.apple.com:443"); err == nil {
		t.Fatal("no error")
	}
	if want := []string{"11.22.33.44:443", "11.22.33.45:443", "[2a00:1450:4001:80b::200e]:443"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("connected to %v", got)
	}
}

// TestControlRefusesLoopback: the real connect's Control refuses a
// loopback socket address even when nothing before it did, and the
// listener never sees a connection.
func TestControlRefusesLoopback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// A bubble ends once every goroutine started in it has, so a connect
	// left running behind the refusal, or timed for later, is over too.
	testmem.Bubble(t, func(t *testing.T) {
		_, err := newDialer().connect(context.Background(), "tcp", ln.Addr().String())
		if !errors.Is(err, errAddress) {
			t.Fatalf("connect to loopback: %v", err)
		}
		time.Sleep(time.Minute)
	})
	// Control itself, on the addresses a connect could be handed.
	for _, addr := range []string{"127.0.0.1:443", "[::1]:443", "10.0.0.1:443", "11.22.33.44:80"} {
		if err := controlPublic("tcp", addr, nil); !errors.Is(err, errAddress) {
			t.Errorf("controlPublic(%s): %v", addr, err)
		}
	}
	if err := controlPublic("tcp4", "11.22.33.44:443", nil); err != nil {
		t.Errorf("controlPublic refused a public address: %v", err)
	}
	// Connections are accepted in the order they came: the first is ours,
	// so there was none before it.
	ours, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer ours.Close()
	first, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if first.RemoteAddr().String() != ours.LocalAddr().String() {
		t.Fatal("the loopback listener got a connection")
	}
}

func TestTransportShape(t *testing.T) {
	k, _ := GenerateKey()
	c, err := New(Options{Key: k, Contact: "https://pneu.example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	tr, slot, offer := c.transport("web.push.apple.com")
	if !slices.Equal(offer, []string{"h2", "http/1.1"}) {
		t.Fatalf("offers %q", offer)
	}
	if tr.Proxy != nil {
		t.Fatal("a proxy from the environment")
	}
	if !tr.DisableKeepAlives || !tr.ForceAttemptHTTP2 || !tr.DisableCompression {
		t.Fatal("transport flags")
	}
	if tr.ResponseHeaderTimeout != DefaultTimeout || tr.MaxResponseHeaderBytes != maxHeaderBytes {
		t.Fatal("transport bounds")
	}
	// It has the send's connection, once, for the push host only.
	if _, err := tr.DialContext(context.Background(), "tcp", "web.push.apple.com:443"); err == nil {
		t.Fatal("DialContext dialed")
	}
	if _, err := tr.DialTLSContext(context.Background(), "tcp", "web.push.apple.com:443"); err == nil {
		t.Fatal("a connection before the send's is in place")
	}
	slot.Store(&sendConn{})
	if _, err := tr.DialTLSContext(context.Background(), "tcp", "example.com:443"); err == nil {
		t.Fatal("a connection for another address")
	}
	if conn, err := tr.DialTLSContext(context.Background(), "tcp", "web.push.apple.com:443"); err != nil || conn == nil {
		t.Fatal("the send's connection refused")
	}
	if _, err := tr.DialTLSContext(context.Background(), "tcp", "web.push.apple.com:443"); err == nil {
		t.Fatal("a second connection")
	}
	cfg := c.tlsConfig("web.push.apple.com", offer)
	if cfg.InsecureSkipVerify || cfg.RootCAs != nil || cfg.ServerName != "web.push.apple.com" ||
		cfg.MinVersion != tls.VersionTLS12 || !slices.Equal(cfg.NextProtos, []string{"h2", "http/1.1"}) {
		t.Fatal("TLS config")
	}
	if _, err := New(Options{Key: k}); err == nil {
		t.Fatal("no contact accepted")
	}
	if _, err := New(Options{Contact: "https://pneu.example.com/"}); err == nil {
		t.Fatal("no key accepted")
	}
}

// TestOfferFollowsTransport: with HTTP/2 off in the transport
// (GODEBUG=http2client=0), the handshake doesn't offer h2, so a server
// that prefers it still gets HTTP/1.1, and the send goes through.
func TestOfferFollowsTransport(t *testing.T) {
	t.Setenv("GODEBUG", "http2client=0")
	k, _ := GenerateKey()
	c, err := New(Options{Key: k, Contact: "https://pneu.example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, offer := c.transport("web.push.apple.com"); !slices.Equal(offer, []string{"http/1.1"}) {
		t.Fatalf("offers %q with HTTP/2 off", offer)
	}
}
