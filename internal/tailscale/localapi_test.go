package tailscale

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmem"
)

// Shapes as tailscale 1.102.4 answers them (trimmed; real field names and
// types, including the ones pneu ignores).
const statusJSON = `{
	"Version": "1.102.4", "TUN": true, "BackendState": "Running", "HaveNodeKey": true,
	"TailscaleIPs": ["100.64.0.10", "fd7a:115c:a1e0::a"],
	"Self": {"ID": "nSERVER2CNTRL", "NodeID": 4000000000000001, "HostName": "server",
		"UserID": 424242424242, "TailscaleIPs": ["100.64.0.10", "fd7a:115c:a1e0::a"],
		"Online": true, "CapMap": {"funnel": []}},
	"User": {"424242424242": {"ID": 424242424242, "LoginName": "a@b.example"}}
}`

const whoisJSON = `{
	"Node": {"ID": 1, "StableID": "nLAPTOP1CNTRL", "Name": "laptop.x.ts.net.", "User": 424242424242,
		"Addresses": ["100.64.0.20/32", "fd7a:115c:a1e0::14/128"],
		"AllowedIPs": ["100.64.0.20/32", "10.0.0.0/24"], "Hostinfo": {"Hostname": "laptop"}},
	"UserProfile": {"ID": 424242424242, "LoginName": "a@b.example", "DisplayName": "A"},
	"CapMap": null
}`

const taggedJSON = `{
	"Node": {"StableID": "nTAGGED9CNTRL", "User": 5000000000000002, "Tags": ["tag:ingress"], "Sharer": 55,
		"Addresses": ["fd7a:115c:a1e0::1e/128"]},
	"UserProfile": {"ID": 5000000000000002, "LoginName": "tagged-devices"}
}`

// fakeTailscaled serves h on a unix socket in a short temp dir.
func fakeTailscaled(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	d, err := os.MkdirTemp("", "pneuts")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	path := filepath.Join(d, "tailscaled.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return path
}

// testLocal is newLocal's, its calls given no time limit: a test that isn't
// about the limit doesn't fail for being slow. TestLocalStalled is.
func testLocal(path string, owner int) *Local {
	l := newLocal(path, owner)
	l.within = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		return context.WithCancel(ctx)
	}
	return l
}

func TestLocal(t *testing.T) {
	var gotHost, gotSec string
	path := fakeTailscaled(t, func(w http.ResponseWriter, r *http.Request) {
		gotHost, gotSec = r.Host, r.Header.Get("Sec-Tailscale")
		if r.Host != "local-tailscaled.sock" {
			http.Error(w, "invalid localapi request", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/localapi/v0/status":
			if r.URL.Query().Get("peers") != "false" {
				t.Errorf("status query %q", r.URL.RawQuery)
			}
			w.Write([]byte(statusJSON))
		case "/localapi/v0/whois":
			switch r.URL.Query().Get("addr") {
			case "100.64.0.20:51234":
				w.Write([]byte(whoisJSON))
			case "[fd7a:115c:a1e0::1e]:1":
				w.Write([]byte(taggedJSON))
			case "100.64.0.9:1":
				http.Error(w, "no match for IP:port", http.StatusNotFound)
			default:
				t.Errorf("whois addr %q", r.URL.Query().Get("addr"))
			}
		}
	})
	l := testLocal(path, os.Getuid())
	ctx := context.Background()

	st, err := l.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.BackendState != Running || st.Self.StableID != "nSERVER2CNTRL" || st.Self.UserID != 424242424242 ||
		len(st.Self.TailscaleIPs) != 2 || st.Self.TailscaleIPs[1] != netip.MustParseAddr("fd7a:115c:a1e0::a") {
		t.Fatalf("status %+v", st)
	}
	if gotHost != "local-tailscaled.sock" || gotSec != "localapi" {
		t.Errorf("host %q, Sec-Tailscale %q", gotHost, gotSec)
	}

	w, err := l.WhoIs(ctx, netip.MustParseAddrPort("100.64.0.20:51234"))
	if err != nil {
		t.Fatal(err)
	}
	if w.Node.StableID != "nLAPTOP1CNTRL" || w.UserProfile.ID != 424242424242 || len(w.Node.Tags) != 0 || w.Node.Sharer != 0 ||
		len(w.Node.Addresses) != 2 || w.Node.Addresses[0] != netip.MustParsePrefix("100.64.0.20/32") {
		t.Fatalf("whois %+v", w)
	}
	w, err = l.WhoIs(ctx, netip.MustParseAddrPort("[fd7a:115c:a1e0::1e]:1"))
	if err != nil || len(w.Node.Tags) != 1 || w.Node.Sharer != 55 {
		t.Fatalf("tagged whois %+v %v", w, err)
	}
	if _, err := l.WhoIs(ctx, netip.MustParseAddrPort("100.64.0.9:1")); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("unknown address: %v", err)
	}
}

// A tailscaled that takes a call and never answers is given up on at the 2
// seconds that call has (docs/agents/client.md), on a bubble's clock.
func TestLocalStalled(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		mem := testmem.New()
		ln, err := mem.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		var stalled atomic.Int32
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			stalled.Add(1)
			<-r.Context().Done()
		})}
		go srv.Serve(ln)
		defer srv.Close()
		l := newLocal("", os.Getuid())
		l.hc.Transport.(*http.Transport).DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return mem.Dial(ctx, "tcp", ln.Addr().String())
		}
		start := time.Now()
		_, err = l.WhoIs(context.Background(), netip.MustParseAddrPort("100.64.0.10:1"))
		if d := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || d != 2*time.Second || stalled.Load() != 1 {
			t.Fatalf("%v after %v, %d requests stalled; want given up on at 2s", err, d, stalled.Load())
		}
	})
}

func TestLocalSocketChecks(t *testing.T) {
	path := fakeTailscaled(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(statusJSON)) })
	// Another owner: refused before any request.
	if _, err := testLocal(path, os.Getuid()+1).Status(context.Background()); !errors.Is(err, ErrNoSocket) {
		t.Fatalf("wrong owner: %v", err)
	}
	// A symlink to the socket is not the socket.
	link := filepath.Join(filepath.Dir(path), "link.sock")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := testLocal(link, os.Getuid()).Status(context.Background()); !errors.Is(err, ErrNoSocket) {
		t.Fatalf("symlink: %v", err)
	}
	// A regular file isn't one either; nor is nothing.
	file := filepath.Join(filepath.Dir(path), "file")
	os.WriteFile(file, nil, 0o600)
	for _, p := range []string{file, filepath.Join(filepath.Dir(path), "missing")} {
		if _, err := testLocal(p, os.Getuid()).Status(context.Background()); !errors.Is(err, ErrNoSocket) {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if NewLocal().path != "/var/run/tailscale/tailscaled.sock" || NewLocal().owner != 0 {
		t.Fatal("NewLocal must use the fixed root-owned socket")
	}
}

func TestLocalOversize(t *testing.T) {
	path := fakeTailscaled(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"BackendState":"`))
		w.Write(make([]byte, maxBody))
	})
	if _, err := testLocal(path, os.Getuid()).Status(context.Background()); err == nil {
		t.Fatal("oversize answer accepted")
	}
}

// status?peers=true as 1.102.4 answers it (trimmed): the peer map is keyed
// by node key, "ID" is the StableID, Tags is absent when empty.
const peersJSON = `{
	"BackendState": "Running",
	"Self": {"ID": "nMAC1CNTRL", "NodeID": 7, "UserID": 424242424242, "TailscaleIPs": ["100.64.0.20"]},
	"Peer": {
		"nodekey:0378": {"ID": "nSERVER2CNTRL", "NodeID": 4000000000000001, "HostName": "server", "DNSName": "server.x.ts.net.",
			"UserID": 424242424242, "TailscaleIPs": ["100.64.0.10", "fd7a:115c:a1e0::a"],
			"Online": true, "LastSeen": "0001-01-01T00:00:00Z", "Active": true},
		"nodekey:a1b2": {"ID": "nTAGGED9CNTRL", "UserID": 5000000000000002, "Tags": ["tag:ingress"], "ShareeNode": true,
			"TailscaleIPs": ["fd7a:115c:a1e0::1e"], "Online": false, "LastSeen": "2026-09-29T19:26:43.1Z"}
	}
}`

func TestLocalStatusPeers(t *testing.T) {
	path := fakeTailscaled(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/localapi/v0/status" || r.URL.Query().Get("peers") != "true" {
			t.Errorf("request %s", r.URL)
		}
		w.Write([]byte(peersJSON))
	})
	st, err := testLocal(path, os.Getuid()).StatusPeers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	server, off := st.Peer["nodekey:0378"], st.Peer["nodekey:a1b2"]
	if st.Self.StableID != "nMAC1CNTRL" || len(st.Peer) != 2 || server.StableID != "nSERVER2CNTRL" || !server.Online ||
		len(server.TailscaleIPs) != 2 || server.TailscaleIPs[0] != netip.MustParseAddr("100.64.0.10") ||
		off.Online || off.LastSeen.IsZero() {
		t.Fatalf("status %+v", st)
	}
}

// status?peers=false with the fields the phone reads (invented names; the
// field names and types are ipnstate's): CertDomains at the top, the node
// key's expiry on Self.
const certStatusJSON = `{
	"BackendState": "Running", "CertDomains": ["host.tailnet-example.ts.net"],
	"Self": {"ID": "nHOST1CNTRL", "UserID": 42, "TailscaleIPs": ["100.64.0.1"],
		"KeyExpiry": "2027-06-01T00:00:00Z", "Expired": false}
}`

func TestLocalCertDomainsAndExpiry(t *testing.T) {
	path := fakeTailscaled(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(certStatusJSON)) })
	st, err := testLocal(path, os.Getuid()).Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(st.CertDomains) != 1 || st.CertDomains[0] != "host.tailnet-example.ts.net" || st.Self.KeyExpiry == nil ||
		!st.Self.KeyExpiry.Equal(time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)) || st.Self.Expired {
		t.Fatalf("status %+v", st)
	}
	path = fakeTailscaled(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(statusJSON)) })
	if st, err := testLocal(path, os.Getuid()).Status(context.Background()); err != nil || st.CertDomains != nil || st.Self.KeyExpiry != nil {
		t.Fatalf("no names, no expiry: %+v %v", st, err)
	}
}

// The certificate call: the fixed path with the domain and min_validity,
// the answer's bytes as they came (capped), 403 as ErrCertDenied, and a
// domain that isn't a ts.net name never sent.
func TestLocalCert(t *testing.T) {
	const pair = "-----BEGIN EC PRIVATE KEY-----\nx\n-----END EC PRIVATE KEY-----\n-----BEGIN CERTIFICATE-----\ny\n-----END CERTIFICATE-----\n"
	var asked []string
	path := fakeTailscaled(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		switch r.URL.Path {
		case "/localapi/v0/cert/host.tailnet-example.ts.net":
			if r.URL.Query().Get("type") != "pair" || r.URL.Query().Get("min_validity") != "336h0m0s" {
				t.Errorf("query %q", r.URL.RawQuery)
			}
			w.Write([]byte(pair))
		case "/localapi/v0/cert/denied.tailnet-example.ts.net":
			http.Error(w, "cert access denied", http.StatusForbidden)
		case "/localapi/v0/cert/big.tailnet-example.ts.net":
			w.Write(make([]byte, maxCertBody+1))
		default:
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	})
	l := testLocal(path, os.Getuid())
	ctx := context.Background()
	b, err := l.Cert(ctx, "host.tailnet-example.ts.net", 14*24*time.Hour)
	if err != nil || string(b) != pair {
		t.Fatalf("cert: %q %v", b, err)
	}
	if _, err := l.Cert(ctx, "denied.tailnet-example.ts.net", time.Hour); !errors.Is(err, ErrCertDenied) {
		t.Fatalf("denied: %v", err)
	}
	if _, err := l.Cert(ctx, "big.tailnet-example.ts.net", time.Hour); err == nil {
		t.Fatal("oversize pair accepted")
	}
	if _, err := l.Cert(ctx, "other.tailnet-example.ts.net", time.Hour); err == nil || errors.Is(err, ErrCertDenied) {
		t.Fatalf("500: %v", err)
	}
	n := len(asked)
	for _, bad := range []string{"", "example.com", "host.ts.net", "Host.tailnet-example.ts.net", "host.tailnet-example.ts.net/../status",
		"host.tailnet-example.ts.net?type=x", "-host.tailnet-example.ts.net", "host..tailnet-example.ts.net", "host.tailnet-example.ts.net."} {
		if _, err := l.Cert(ctx, bad, time.Hour); err == nil {
			t.Errorf("%q asked", bad)
		}
	}
	if len(asked) != n {
		t.Fatalf("bad domains reached tailscaled: %q", asked[n:])
	}
	if CertTimeout <= CallTimeout {
		t.Fatal("the certificate call needs its own, longer deadline")
	}
}
