package link_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/link"
	"github.com/jmckible/pneu/internal/link/linktest"
	"github.com/jmckible/pneu/internal/peer"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/testpark"
	"github.com/jmckible/pneu/internal/wake"
	"github.com/jmckible/pneu/internal/web"
)

// hang is how long a test waits for what must happen: a guard against a
// hang, never what is measured.
const hang = 30 * time.Second

// fast is a link clock for tests.
func fast(l *link.Link) {
	l.Timing.BackoffMin = 20 * time.Millisecond
	l.Timing.BackoffMax = 100 * time.Millisecond
	l.Timing.HelloWait = 2 * time.Second
	l.Timing.ProbeWait = time.Second
	l.Timing.Dial = time.Second
	l.Timing.Handshake = 2 * time.Second
}

func start(t *testing.T, api link.API, keys linktest.Keys, port int, tune func(*link.Link)) *link.Link {
	t.Helper()
	l := link.New(api, keys.Creds, port)
	fast(l)
	if tune != nil {
		tune(l)
	}
	l.Start()
	t.Cleanup(l.Close)
	return l
}

// rig is a link's far side in a synctest bubble: the network is in memory,
// so the clock moves only when neither side has anything left to do, and
// the link's timers fire exactly when they say.
type rig struct {
	*linktest.Upstream
	net  *testmem.Net
	keys linktest.Keys

	mu    sync.Mutex
	conns []*testmem.Watched // the links', oldest first
	seq   []string           // each socket closed and state reported, in order
}

// noted is a connection that notes its close, once its socket is closed.
type noted struct {
	net.Conn
	closed func()
}

func (c noted) Close() error {
	err := c.Conn.Close()
	c.closed()
	return err
}

func (r *rig) note(what string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq = append(r.seq, what)
}

// inOrder fails the test unless what was closed and reported so far is
// want: two things at one instant of a bubble's clock still have an order.
func (r *rig) inOrder(t *testing.T, want ...string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.seq, want) {
		t.Fatalf("%q, want %q", r.seq, want)
	}
}

func (r *rig) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	nc, err := r.net.Dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	w := testmem.Watch(noted{nc, func() { r.note("closed") }})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conns = append(r.conns, w)
	return w, nil
}

// last is the connection dialed last.
func (r *rig) last() *testmem.Watched {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conns[len(r.conns)-1]
}

// closedAt fails the test unless the link itself closes c, at want
// exactly.
func closedAt(t *testing.T, c *testmem.Watched, want time.Time, what string) {
	t.Helper()
	select {
	case <-c.Ended():
	case <-time.After(time.Until(want) + hang):
		t.Fatalf("%s: the connection is still open", what)
	}
	if at, err := c.End(); !errors.Is(err, net.ErrClosed) || !at.Equal(want) {
		t.Fatalf("%s: the connection ended with %v, %v from when the link should have closed it", what, err, at.Sub(want))
	}
}

// change is a state OnChange reported, and when it did.
type change struct {
	link.State
	at time.Time
}

// changes is what l reports from here on.
func (r *rig) changes(l *link.Link) <-chan change {
	c := make(chan change, 16)
	l.OnChange = func(st link.State) {
		r.note(string(st.Reason))
		select {
		case c <- change{st, time.Now()}:
		default:
		}
	}
	return c
}

// bubble runs f in a bubble with an upstream holding the pinned key.
func bubble(t *testing.T, h http.Handler, f func(t *testing.T, r *rig)) {
	t.Helper()
	testmem.Bubble(t, func(t *testing.T) {
		r := &rig{net: testmem.New(), keys: linktest.NewKeys(t)}
		r.Upstream = r.upstream(t, r.keys.Server, r.keys.Creds.Identity.SPKI, h)
		f(t, r)
	})
}

func (r *rig) upstream(t *testing.T, id peer.Identity, clientPin string, h http.Handler) *linktest.Upstream {
	t.Helper()
	ln, err := r.net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return linktest.StartUpstreamOn(t, ln, id, clientPin, h)
}

func (r *rig) start(t *testing.T, api link.API, port int, tune func(*link.Link)) *link.Link {
	t.Helper()
	return start(t, api, r.keys, port, func(l *link.Link) {
		link.SetDial(l, r.dial)
		if tune != nil {
			tune(l)
		}
	})
}

func waitReason(t *testing.T, l *link.Link, want link.Reason) link.State {
	t.Helper()
	deadline := time.Now().Add(hang)
	for {
		st := l.State()
		if st.Reason == want {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("link %s (%s), want %s", st.Reason, st.Detail, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func get(t *testing.T, l *link.Link, path string) (*http.Response, error) {
	t.Helper()
	req, _ := http.NewRequest("GET", "https://server"+path, nil)
	return l.RoundTrip(req)
}

func TestUp(t *testing.T) {
	keys := linktest.NewKeys(t)
	var host string
	u := linktest.StartUpstream(t, keys.Server, keys.Creds.Identity.SPKI, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host = r.Host
		w.Write([]byte("hi"))
	}))
	l := start(t, linktest.NewAPI(), keys, u.Port, nil)
	waitReason(t, l, link.Up)
	h := l.Hello()
	if h == nil || h.Name != "server" || h.Epoch != "abcd" || h.Gen != 3 || len(h.Revision) != 40 {
		t.Fatalf("hello %+v", h)
	}
	if e, ok := l.Email("personal"); !ok || e != "me@example.com" {
		t.Fatalf("email %q %v", e, ok)
	}
	if _, ok := l.Email("work"); ok {
		t.Fatal("an account hello didn't name")
	}
	resp, err := get(t, l, "/x")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	// HTTP/2, the checked address as scheme, authority and Host.
	if resp.ProtoMajor != 2 || string(b) != "hi" || host != u.Host() {
		t.Fatalf("%s %q host %q", resp.Proto, b, host)
	}
	// One connection carries hello and requests.
	get(t, l, "/y")
	if n := u.Conns.Load(); n != 1 {
		t.Fatalf("%d connections", n)
	}
}

// A server holding another key fails the pin in the handshake: no request
// is ever sent on it, and it's never retried in the background, only when
// asked.
func TestPinMismatch(t *testing.T) {
	bubble(t, nil, func(t *testing.T, r *rig) {
		other, err := peer.LoadOrCreateServer(filepath.Join(t.TempDir(), "peer"), "impostor")
		if err != nil {
			t.Fatal(err)
		}
		u := r.upstream(t, other, "", nil)
		l := r.start(t, linktest.NewAPI(), u.Port, nil)
		waitReason(t, l, link.PinMismatch)
		time.Sleep(time.Hour) // many backoffs' worth
		if u.Requests.Load() != 0 || u.Conns.Load() != 1 {
			t.Fatalf("%d requests, %d connections", u.Requests.Load(), u.Conns.Load())
		}
		if _, err := get(t, l, "/x"); !errors.As(err, new(*link.DownError)) {
			t.Fatalf("request while pin-mismatched: %v", err)
		}
		l.Retry()
		waitFor(t, "an asked-for retry", func() bool { return u.Conns.Load() == 2 })
		waitReason(t, l, link.PinMismatch)
		if u.Requests.Load() != 0 {
			t.Fatal("a request reached the impostor")
		}
	})
}

// PinnedTLS is the only verification: a server with a different key is
// refused, and InsecureSkipVerify never comes without the pin.
func TestPinnedTLS(t *testing.T) {
	keys := linktest.NewKeys(t)
	cfg := link.PinnedTLS(keys.Creds.Identity.Cert, keys.Server.SPKI)
	if !cfg.InsecureSkipVerify || cfg.VerifyConnection == nil || cfg.ClientSessionCache != nil || cfg.MinVersion != 0x0304 {
		t.Fatalf("config %+v", cfg)
	}
	other, _ := peer.LoadOrCreateServer(filepath.Join(t.TempDir(), "peer"), "x")
	for _, c := range []struct {
		pin  string
		cert *peer.Identity
		ok   bool
	}{{keys.Server.SPKI, &keys.Server, true}, {keys.Server.SPKI, &other, false}, {"", &keys.Server, false}} {
		cfg := link.PinnedTLS(keys.Creds.Identity.Cert, c.pin)
		cs := tlsState(c.cert)
		if err := cfg.VerifyConnection(cs); (err == nil) != c.ok {
			t.Errorf("pin %.8s cert %.8s: %v", c.pin, c.cert.SPKI, err)
		}
	}
}

func TestTailscaleDown(t *testing.T) {
	bubble(t, nil, func(t *testing.T, r *rig) {
		api := linktest.NewAPI()
		api.Set(func(a *linktest.API) { a.State = "Stopped" })
		l := r.start(t, api, r.Port, nil)
		waitReason(t, l, link.TailscaleDown)
		api.Set(func(a *linktest.API) { a.State = tailscale.Running; a.StatusErr = errors.New("no socket") })
		time.Sleep(time.Minute) // many attempts' worth
		waitReason(t, l, link.TailscaleDown)
		if r.Conns.Load() != 0 {
			t.Fatal("dialed with tailscale down")
		}
		api.Set(func(a *linktest.API) { a.StatusErr = nil })
		waitReason(t, l, link.Up)
	})
}

func TestNodeOffline(t *testing.T) {
	bubble(t, nil, func(t *testing.T, r *rig) {
		api := linktest.NewAPI()
		api.Set(func(a *linktest.API) { a.Online = false })
		l := r.start(t, api, r.Port, nil)
		if st := waitReason(t, l, link.NodeOffline); !strings.Contains(st.Detail, "last seen") {
			t.Fatalf("detail %q", st.Detail)
		}
		api.Set(func(a *linktest.API) { a.Online = true; a.Missing = true })
		time.Sleep(time.Minute) // many attempts' worth
		waitReason(t, l, link.NodeOffline)
		if r.Conns.Load() != 0 {
			t.Fatal("dialed an offline node")
		}
	})
}

// whois about the address about to be dialed must be the recorded server
// node, untagged, not shared in, our user: else no dial.
func TestWhoIsMismatch(t *testing.T) {
	keys := linktest.NewKeys(t)
	u := linktest.StartUpstream(t, keys.Server, keys.Creds.Identity.SPKI, nil)
	lo := netip.MustParseAddr("127.0.0.1")
	for name, mod := range map[string]func(*tailscale.WhoIs){
		"other node": func(w *tailscale.WhoIs) { w.Node.StableID = "nOTHER1CNTRL" },
		"tagged":     func(w *tailscale.WhoIs) { w.Node.Tags = []string{"tag:server"} },
		"shared in":  func(w *tailscale.WhoIs) { w.Node.Sharer = 9 },
		"other user": func(w *tailscale.WhoIs) { w.UserProfile.ID = 9 },
		"not its address": func(w *tailscale.WhoIs) {
			w.Node.Addresses = []netip.Prefix{netip.MustParsePrefix("100.64.0.1/32")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := linktest.NewAPI()
			api.WhoIsFn = func(addr netip.AddrPort) (tailscale.WhoIs, error) {
				w := linktest.ServerWhoIs(lo)
				mod(&w)
				return w, nil
			}
			l := start(t, api, keys, u.Port, nil)
			waitReason(t, l, link.NodeMismatch)
		})
	}
	if u.Conns.Load() != 0 {
		t.Fatal("dialed after a whois refusal")
	}
}

func TestProtocol(t *testing.T) {
	keys := linktest.NewKeys(t)
	cur := strconv.Itoa(web.Protocol)
	for name, hello := range map[string]string{
		"other protocol": `{"protocol":99,"epoch":"ab"}`,
		"bad account":    `{"protocol":` + cur + `,"epoch":"ab","accounts":[{"name":"-x","email":"a@b"}]}`,
		"bad email":      `{"protocol":` + cur + `,"epoch":"ab","accounts":[{"name":"x","email":"a b@c"}]}`,
		// Names are shown as text on this machine: anything not plain is
		// refused, never cleaned.
		"bidi name":    `{"protocol":` + cur + `,"epoch":"ab","accounts":[{"name":"work\u202egro","email":"a@b.c"}]}`,
		"newline name": `{"protocol":` + cur + `,"epoch":"ab","accounts":[{"name":"a\nb","email":"a@b.c"}]}`,
		"control name": `{"protocol":` + cur + `,"epoch":"ab","accounts":[{"name":"a\u0007","email":"a@b.c"}]}`,
		"line sep":     `{"protocol":` + cur + `,"epoch":"ab","accounts":[{"name":"a\u2028b","email":"a@b.c"}]}`,
		"no epoch":     `{"protocol":` + cur + `}`,
		"not json":     `{"protocol":` + cur + `,`,
	} {
		t.Run(name, func(t *testing.T) {
			u := linktest.StartUpstream(t, keys.Server, keys.Creds.Identity.SPKI, nil)
			u.SetHello(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Pneu-Protocol", cur)
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(hello))
			})
			l := start(t, linktest.NewAPI(), keys, u.Port, nil)
			waitReason(t, l, link.Protocol)
		})
	}
	t.Run("header", func(t *testing.T) {
		u := linktest.StartUpstream(t, keys.Server, keys.Creds.Identity.SPKI, nil)
		u.SetHello(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Pneu-Protocol", "99")
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"protocol":` + cur + `,"epoch":"ab"}`))
		})
		l := start(t, linktest.NewAPI(), keys, u.Port, nil)
		waitReason(t, l, link.Protocol)
	})
}

// The server refusing this client's certificate is a TLS alert on the
// first read.
func TestNotPaired(t *testing.T) {
	keys := linktest.NewKeys(t)
	u := linktest.StartUpstream(t, keys.Server, strings.Repeat("0", 64), nil)
	l := start(t, linktest.NewAPI(), keys, u.Port, nil)
	waitReason(t, l, link.NotPaired)
	if u.Requests.Load() != 0 {
		t.Fatal("a request got past the server's refusal")
	}
}

func TestRefused(t *testing.T) {
	keys := linktest.NewKeys(t)
	u := linktest.StartUpstream(t, keys.Server, keys.Creds.Identity.SPKI, nil)
	u.Close()
	l := start(t, linktest.NewAPI(), keys, u.Port, nil)
	waitReason(t, l, link.Refused)
}

// Backoff doubles to its cap; Retry cuts it short.
func TestBackoffAndRetry(t *testing.T) {
	bubble(t, nil, func(t *testing.T, r *rig) {
		api := linktest.NewAPI()
		api.Set(func(a *linktest.API) { a.Online = false })
		calls := &attempts{}
		r.start(t, countingAPI{api, calls}, 1, func(l *link.Link) {
			l.Timing.BackoffMin, l.Timing.BackoffMax = 40*time.Millisecond, 160*time.Millisecond
		})
		time.Sleep(700 * time.Millisecond)
		at := calls.times()
		var gaps []time.Duration
		for i := range at[1:] {
			gaps = append(gaps, at[i+1].Sub(at[i])/time.Millisecond)
		}
		if want := []time.Duration{40, 80, 160, 160, 160}; !slices.Equal(gaps, want) {
			t.Fatalf("attempts %d ms apart, want %d", gaps, want)
		}

		calls2 := &attempts{}
		l2 := r.start(t, countingAPI{api, calls2}, 1, func(l *link.Link) {
			l.Timing.BackoffMin, l.Timing.BackoffMax = 10*time.Second, 10*time.Second
		})
		waitReason(t, l2, link.NodeOffline)
		l2.Retry()
		synctest.Wait()
		if n := len(calls2.times()); n != 2 {
			t.Fatalf("%d attempts after a retry on demand, want 2", n)
		}
	})
}

// The client's lease (N9): a renewal whois that refuses closes the
// connection at once, with the stream it carries, before it is reported.
func TestLeaseRefusalClosesStreams(t *testing.T) {
	bubble(t, http.HandlerFunc(stream), func(t *testing.T, r *rig) {
		api := linktest.NewAPI()
		var seen <-chan change
		l := r.start(t, api, r.Port, func(l *link.Link) {
			// Every sweep renews.
			l.Timing.Lease, l.Timing.RenewBelow, l.Timing.Sweep = 2*time.Second, 3*time.Second, 50*time.Millisecond
			seen = r.changes(l)
		})
		waitReason(t, l, link.Up)
		body, conn := openStream(t, l), r.last()
		refused := make(chan time.Time, 1)
		api.Set(func(a *linktest.API) {
			a.WhoIsFn = func(netip.AddrPort) (tailscale.WhoIs, error) {
				select {
				case refused <- time.Now():
				default:
				}
				w := linktest.ServerWhoIs(netip.MustParseAddr("127.0.0.1"))
				w.Node.Tags = []string{"tag:x"}
				return w, nil
			}
		})
		set := time.Now()
		at := <-refused
		if d := at.Sub(set); d > l.Timing.Sweep {
			t.Fatalf("asked after %v, not at the next sweep", d)
		}
		// At that answer, not at the lease's end (nor by a reconnect's
		// pre-dial check after it).
		closedAt(t, conn, at, "refused")
		body.CutAt(t, at, tick, "refused")
		down := nextDown(t, seen)
		if down.Reason != link.NodeMismatch || !strings.Contains(down.Detail, "tagged") || !down.Since.Equal(at) || !down.at.Equal(at) {
			t.Fatalf("%+v, reported %v after the refusal", down.State, down.at.Sub(at))
		}
		r.inOrder(t, "up", "closed", "node-mismatch")
	})
}

// nextDown is the next report of any reason but up.
func nextDown(t *testing.T, seen <-chan change) change {
	t.Helper()
	late := time.After(hang)
	for {
		select {
		case st := <-seen:
			if st.Reason != link.Up {
				return st
			}
		case <-late:
			t.Fatal("never reported down")
		}
	}
}

// A lease that can't be renewed (whois doesn't answer) runs out, and the
// connection goes with it, exactly a lease after whois last answered.
func TestLeaseExpiry(t *testing.T) {
	bubble(t, http.HandlerFunc(stream), func(t *testing.T, r *rig) {
		api := linktest.NewAPI()
		var granted atomic.Pointer[time.Time]
		api.WhoIsFn = func(netip.AddrPort) (tailscale.WhoIs, error) {
			now := time.Now()
			granted.Store(&now)
			return linktest.ServerWhoIs(netip.MustParseAddr("127.0.0.1")), nil
		}
		var seen <-chan change
		l := r.start(t, api, r.Port, func(l *link.Link) {
			l.Timing.Lease, l.Timing.RenewBelow, l.Timing.Sweep = 400*time.Millisecond, 300*time.Millisecond, 50*time.Millisecond
			seen = r.changes(l)
		})
		waitReason(t, l, link.Up)
		body, conn := openStream(t, l), r.last()
		// Reported outside the lock, after the state says so.
		select {
		case st := <-seen:
			if st.Reason != link.Up {
				t.Fatalf("%+v", st)
			}
		case <-time.After(hang):
			t.Fatal("up, unreported")
		}
		// Renewals keep it up while whois answers.
		select {
		case st := <-seen:
			t.Fatalf("renewed lease lapsed: %+v", st)
		case <-time.After(time.Minute):
		}
		api.Set(func(a *linktest.API) {
			a.WhoIsFn = func(netip.AddrPort) (tailscale.WhoIs, error) { return tailscale.WhoIs{}, errors.New("timeout") }
		})
		// A renewal that took the old answer at this instant has it by now.
		synctest.Wait()
		ends := granted.Load().Add(l.Timing.Lease)
		closedAt(t, conn, ends, "whois quiet")
		body.CutAt(t, ends, tick, "whois quiet")
		down := nextDown(t, seen)
		if down.Reason != link.TailscaleDown || !strings.Contains(down.Detail, "lease") || !down.Since.Equal(ends) || !down.at.Equal(ends) {
			t.Fatalf("%+v, reported %v after the lease", down.State, down.at.Sub(ends))
		}
		r.inOrder(t, "up", "closed", "tailscale-down")
	})
}

// A probe (launch, focus, R) finds a dead connection at once.
func TestProbe(t *testing.T) {
	keys := linktest.NewKeys(t)
	u := linktest.StartUpstream(t, keys.Server, keys.Creds.Identity.SPKI, nil)
	l := start(t, linktest.NewAPI(), keys, u.Port, func(l *link.Link) { l.Timing.BackoffMin = time.Minute })
	waitReason(t, l, link.Up)
	ctx, cancel := context.WithTimeout(context.Background(), hang)
	defer cancel()
	if !l.WaitUp(ctx) {
		t.Fatal("WaitUp while up")
	}
	u.Close()
	l.Retry()
	waitReason(t, l, link.Refused)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	if l.WaitUp(ctx2) {
		t.Fatal("WaitUp while down")
	}
}

// tick is how often stream writes.
const tick = 20 * time.Millisecond

// stream answers with a byte every tick until the client goes.
func stream(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	for {
		if _, err := w.Write([]byte("x")); err != nil {
			return
		}
		rc.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-time.After(tick):
		}
	}
}

func openStream(t *testing.T, l *link.Link) *testmem.Stream {
	t.Helper()
	resp, err := get(t, l, "/stream")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return testmem.Follow(resp.Body)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(hang)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// attempts records when StatusPeers was asked: one per attempt.
type attempts struct {
	mu sync.Mutex
	at []time.Time
}

func (a *attempts) times() []time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]time.Time(nil), a.at...)
}

type countingAPI struct {
	*linktest.API
	a *attempts
}

func (c countingAPI) StatusPeers(ctx context.Context) (tailscale.Status, error) {
	c.a.mu.Lock()
	c.a.at = append(c.a.at, time.Now())
	c.a.mu.Unlock()
	return c.API.StatusPeers(ctx)
}

func tlsState(id *peer.Identity) tls.ConnectionState {
	return tls.ConnectionState{PeerCertificates: []*x509.Certificate{id.Cert.Leaf}}
}

// Credentials are checked on every load: the directory 0700, both files
// 0600 and ours, the pin's SPKI its certificate's, no unknown fields.
func TestCreds(t *testing.T) {
	keys := linktest.NewKeys(t)
	pin := filepath.Join(keys.ClientDir, link.PinFile)
	good, _ := os.ReadFile(pin)
	for name, mod := range map[string]func(){
		"pin 0644":      func() { os.Chmod(pin, 0o644) },
		"dir 0755":      func() { os.Chmod(keys.ClientDir, 0o755) },
		"key 0640":      func() { os.Chmod(filepath.Join(keys.ClientDir, peer.ClientKeyFile), 0o640) },
		"unknown field": func() { os.WriteFile(pin, []byte(strings.Replace(string(good), "{", `{"extra":1,`, 1)), 0o600) },
		"spki": func() {
			os.WriteFile(pin, []byte(strings.Replace(string(good), keys.Server.SPKI, strings.Repeat("0", 64), 1)), 0o600)
		},
		"own key": func() {
			os.WriteFile(pin, []byte(strings.Replace(string(good), keys.Server.SPKI, keys.Creds.Identity.SPKI, 1)), 0o600)
		},
		"symlink": func() {
			other := filepath.Join(t.TempDir(), "pin.json")
			os.WriteFile(other, good, 0o600)
			os.Remove(pin)
			os.Symlink(other, pin)
		},
	} {
		t.Run(name, func(t *testing.T) {
			mod()
			if _, err := link.LoadCreds(keys.ClientDir); err == nil {
				t.Fatal("loaded")
			}
			os.Chmod(keys.ClientDir, 0o700)
			os.Chmod(filepath.Join(keys.ClientDir, peer.ClientKeyFile), 0o600)
			os.Remove(pin)
			os.WriteFile(pin, good, 0o600)
			if _, err := link.LoadCreds(keys.ClientDir); err != nil {
				t.Fatalf("restored: %v", err)
			}
		})
	}
	if err := link.RemoveCreds(keys.ClientDir); err != nil || link.Paired(keys.ClientDir) {
		t.Fatalf("remove: %v", err)
	}
}

// C2: the lease runs from the pre-dial whois, not from the end of hello: a
// slow hello doesn't stretch it, and one slower than the lease never
// publishes a session.
func TestLeaseFromWhoisNotHello(t *testing.T) {
	for _, c := range []struct {
		name  string
		hello time.Duration
	}{{"slow hello", 400 * time.Millisecond}, {"hello past the lease", 700 * time.Millisecond}} {
		t.Run(c.name, func(t *testing.T) {
			bubble(t, nil, func(t *testing.T, r *rig) {
				r.SetHello(func(w http.ResponseWriter, r *http.Request) {
					time.Sleep(c.hello)
					linktest.DefaultHello(w, r)
				})
				api := linktest.NewAPI()
				var n atomic.Int32
				lo := netip.MustParseAddr("127.0.0.1")
				api.WhoIsFn = func(netip.AddrPort) (tailscale.WhoIs, error) {
					if n.Add(1) == 1 {
						return linktest.ServerWhoIs(lo), nil
					}
					return tailscale.WhoIs{}, errors.New("timeout") // no renewal ever
				}
				var seen <-chan change
				start := time.Now() // and the whois's
				l := r.start(t, api, r.Port, func(l *link.Link) {
					l.Timing.Lease, l.Timing.RenewBelow, l.Timing.Sweep = 600*time.Millisecond, 100*time.Millisecond, 50*time.Millisecond
					seen = r.changes(l)
				})
				first := <-seen
				if c.hello > 600*time.Millisecond {
					if first.Reason != link.TailscaleDown || !strings.Contains(first.Detail, "before hello") {
						t.Fatalf("published a lapsed session: %+v", first)
					}
					closedAt(t, r.last(), start.Add(c.hello), "a hello past the lease")
					r.inOrder(t, "closed", "tailscale-down")
					return
				}
				if first.Reason != link.Up {
					t.Fatalf("%+v", first)
				}
				// Up at 400ms, down at the lease from the whois (600ms), not a
				// full lease after hello (1s).
				ends := start.Add(l.Timing.Lease)
				closedAt(t, r.last(), ends, "the lease from the whois")
				if down := <-seen; down.Reason != link.TailscaleDown || !down.Since.Equal(ends) || !down.at.Equal(ends) {
					t.Fatalf("down %+v, reported %v after the lease", down.State, down.at.Sub(ends))
				}
				r.inOrder(t, "up", "closed", "tailscale-down")
			})
		})
	}
}

// C3: unlinking forgets the pairing at once: a busy stream is cut, the
// link reports not-paired, requests fail before dialing, and nothing
// reconnects, even on demand.
func TestUnpair(t *testing.T) {
	bubble(t, http.HandlerFunc(stream), func(t *testing.T, r *rig) {
		l := r.start(t, linktest.NewAPI(), r.Port, nil)
		waitReason(t, l, link.Up)
		body, conn := openStream(t, l), r.last()
		time.Sleep(10*tick + tick/2) // busy
		at := time.Now()
		l.Unpair()
		if d := time.Since(at); d != 0 {
			t.Fatalf("Unpair took %v", d)
		}
		if st := l.State(); st.Reason != link.NotPaired {
			t.Fatalf("%+v", st)
		}
		closedAt(t, conn, at, "unpaired")
		body.CutAt(t, at, tick, "unpaired")
		var down *link.DownError
		if _, err := get(t, l, "/x"); !errors.As(err, &down) || down.Reason != link.NotPaired {
			t.Fatalf("request after unpair: %v", err)
		}
		conns := r.Conns.Load()
		l.Retry()
		time.Sleep(time.Hour)
		if r.Conns.Load() != conns || l.State().Reason != link.NotPaired {
			t.Fatalf("reconnected: %d -> %d, %+v", conns, r.Conns.Load(), l.State())
		}
	})
}

// gate blocks a seam once armed, until released.
type gate struct {
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
	let     func() // closes release, once
}

func newGate() *gate {
	g := &gate{entered: make(chan struct{}, 4), release: make(chan struct{})}
	g.let = sync.OnceFunc(func() { close(g.release) })
	return g
}

func (g *gate) hook() {
	if g.armed.Load() {
		g.entered <- struct{}{}
		<-g.release
	}
}

func unpairAsync(l *link.Link) chan struct{} {
	done := make(chan struct{})
	go func() { l.Unpair(); close(done) }()
	return done
}

func returned(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// returns: c is closed, however long this machine takes over it.
func returns(c chan struct{}) bool {
	select {
	case <-c:
		return true
	case <-time.After(hang):
		return false
	}
}

// D2: Unpair between an attempt's hello and its publish closes that
// attempt's connection before returning, and the attempt never publishes.
func TestUnpairRacesPublish(t *testing.T) {
	bubble(t, nil, func(t *testing.T, r *rig) {
		l := link.New(linktest.NewAPI(), r.keys.Creds, r.Port)
		link.SetDial(l, r.dial)
		fast(l)
		checked := make(chan string, 1)
		link.SetBeforePublish(l, func() {
			at := time.Now()
			done := unpairAsync(l)
			if !returns(done) || time.Since(at) != 0 {
				checked <- "Unpair didn't return at once"
				return
			}
			if s, c := link.Owned(l); s != 0 || c != 0 {
				checked <- "Unpair returned owning sessions/conns " + strconv.Itoa(s) + "/" + strconv.Itoa(c)
				return
			}
			checked <- ""
		})
		l.Start()
		defer l.Close()
		if msg := <-checked; msg != "" {
			t.Fatal(msg)
		}
		time.Sleep(time.Hour)
		if st := l.State(); st.Reason != link.NotPaired {
			t.Fatalf("the attempt published after Unpair: %+v", st)
		}
	})
}

// D2: a session going down (setDown mid-close) is still the link's: Unpair
// waits for that close to finish.
func TestUnpairRacesSetDown(t *testing.T) {
	bubble(t, nil, func(t *testing.T, r *rig) {
		g := newGate()
		l := r.start(t, linktest.NewAPI(), r.Port, func(l *link.Link) {
			l.Timing.BackoffMin = time.Hour // no reconnect muddying the count
			link.SetBeforeClose(l, g.hook)
		})
		defer g.let() // or a failure hangs in the link's Close
		waitReason(t, l, link.Up)
		conn, at := r.last(), time.Now()
		g.armed.Store(true)
		go link.GoDown(l)
		<-g.entered
		g.armed.Store(false)
		done := unpairAsync(l)
		// The session is still closing: its close is held at the gate.
		p := testpark.Wait(t, done, "sync.Mutex.Lock", "link.(*Link).Unpair(", "link.(*session).close(")
		l.Retry() // nothing the close is waiting for
		if s, c := link.Owned(l); s != 1 || c != 1 {
			t.Fatalf("%d sessions, %d conns owned while the close is held", s, c)
		}
		testpark.Still(t, p, done)
		g.let()
		unpaired(t, l, at, done)
		closedAt(t, conn, at, "unpaired")
	})
}

// unpaired fails the test unless every Unpair in done returns at at, the
// instant what held it was let go, with nothing left that the link owns.
func unpaired(t *testing.T, l *link.Link, at time.Time, done ...chan struct{}) {
	t.Helper()
	for _, d := range done {
		if !returns(d) {
			t.Fatal("Unpair never returned")
		}
	}
	if d := time.Since(at); d != 0 {
		t.Fatalf("Unpair returned %v after the close it waited for", d)
	}
	if s, c := link.Owned(l); s != 0 || c != 0 {
		t.Fatalf("owned %d sessions, %d conns", s, c)
	}
}

// D2: concurrent Unpairs all wait for the one teardown.
func TestConcurrentUnpairs(t *testing.T) {
	bubble(t, nil, func(t *testing.T, r *rig) {
		g := newGate()
		l := r.start(t, linktest.NewAPI(), r.Port, func(l *link.Link) { link.SetBeforeClose(l, g.hook) })
		defer g.let() // or a failure hangs in the link's Close
		waitReason(t, l, link.Up)
		conn, at := r.last(), time.Now()
		g.armed.Store(true)
		a := unpairAsync(l)
		<-g.entered
		g.armed.Store(false)
		b := unpairAsync(l)
		// a's close is held at the gate; b waits for that close.
		p := testpark.Wait(t, b, "sync.Mutex.Lock", "link.(*Link).Unpair(", "link.(*session).close(")
		l.Retry() // nothing the close is waiting for
		if s, c := link.Owned(l); s != 1 || c != 1 {
			t.Fatalf("%d sessions, %d conns owned while the close is held", s, c)
		}
		if returned(a) {
			t.Fatal("an Unpair returned while the session was still closing")
		}
		testpark.Still(t, p, b)
		g.let()
		unpaired(t, l, at, a, b)
		closedAt(t, conn, at, "unpaired")
	})
}

// E2: a socket established while the session closes is closed before
// Unpair returns, even when it hasn't been registered yet.
func TestUnpairWaitsForDial(t *testing.T) {
	bubble(t, nil, func(t *testing.T, r *rig) {
		dialed := make(chan net.Conn, 1)
		release := make(chan struct{})
		let := sync.OnceFunc(func() { close(release) })
		var once sync.Once
		l := r.start(t, linktest.NewAPI(), r.Port, func(l *link.Link) {
			link.SetAfterDial(l, func(nc net.Conn) {
				first := false
				once.Do(func() { first = true })
				if first {
					dialed <- nc
					<-release
				}
			})
		})
		defer let()    // or a failure hangs in the link's Close
		nc := <-dialed // the attempt's dial: established, not registered
		done := unpairAsync(l)
		p := testpark.Wait(t, done, "sync.WaitGroup.Wait", "link.(*Link).Unpair(", "link.(*session).doClose(")
		// The attempt's hello times out, and it closes the session too, which
		// doesn't finish the dial. (To that instant and no further: from
		// there on it waits on a mutex, and the bubble's clock with it.)
		time.Sleep(l.Timing.HelloWait)
		testpark.Wait(t, done, "sync.Mutex.Lock", "link.(*Link).attempt(", "link.(*session).close(")
		testpark.Still(t, p, done)
		at := time.Now()
		let()
		unpaired(t, l, at, done)
		if _, err := nc.Write([]byte{0}); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("the dial's socket is still open: %v", err)
		}
		if st := l.State(); st.Reason != link.NotPaired {
			t.Fatalf("%+v", st)
		}
	})
}

// Stalled blames only the session that carried the stream: one already
// replaced is left alone, the live one goes down.
func TestStalledNamesItsSession(t *testing.T) {
	bubble(t, http.HandlerFunc(stream), func(t *testing.T, r *rig) {
		l := r.start(t, linktest.NewAPI(), r.Port, nil)
		waitReason(t, l, link.Up)
		req, _ := http.NewRequest("GET", "https://server/stream", nil)
		resp, a, err := l.RoundTripOn(req)
		if err != nil || a == 0 || a != link.Current(l) {
			t.Fatalf("A: %v %d %d", err, a, link.Current(l))
		}
		resp.Body.Close()
		// A goes down and B replaces it before A's stall is reported.
		link.GoDown(l)
		l.Retry()
		waitReason(t, l, link.Up)
		b := link.Current(l)
		if b == 0 || b == a {
			t.Fatalf("B %d, A %d", b, a)
		}
		l.Stalled(a)
		time.Sleep(time.Second)
		if st := l.State(); st.Reason != link.Up || link.Current(l) != b {
			t.Fatalf("A's stall took B down: %+v, session %d", st, link.Current(l))
		}
		l.Stalled(b)
		if st := l.State(); st.Reason != link.Refused {
			t.Fatalf("B's own stall: %+v", st)
		}
	})
}

// sleeper is a wake clock whose wall clock jumps when told to: the
// machine slept.
type sleeper struct{ asleep atomic.Int64 }

func (s *sleeper) clock() *wake.Clock {
	start := time.Now()
	return wake.NewWith(func() time.Time { return time.Now().Round(0).Add(time.Duration(s.asleep.Load())) },
		func() time.Duration { return time.Since(start) })
}

func (s *sleeper) sleep(d time.Duration) { s.asleep.Add(int64(d)) }

// Waking drops the session, every stream on it with it, says starting,
// and connects a new one at once: every timer that would have noticed the
// dead connection stopped while asleep. The first request after waking
// finds the link starting rather than going out on the old connection.
func TestWake(t *testing.T) {
	keys := linktest.NewKeys(t)
	u := linktest.StartUpstream(t, keys.Server, keys.Creds.Identity.SPKI, http.HandlerFunc(stream))
	var zz sleeper
	var mu sync.Mutex
	var seen []link.State
	l := start(t, linktest.NewAPI(), keys, u.Port, func(l *link.Link) {
		link.SetWake(l, zz.clock())
		l.OnChange = func(st link.State) { mu.Lock(); seen = append(seen, st); mu.Unlock() }
	})
	waitReason(t, l, link.Up)
	a := link.Current(l)
	resp, err := get(t, l, "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	zz.sleep(5 * time.Hour)
	if _, err := get(t, l, "/x"); !errors.As(err, new(*link.DownError)) {
		t.Fatalf("the first request after waking: %v", err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err == nil {
		t.Fatal("the old session's stream outlived the wake")
	}
	waitReason(t, l, link.Up)
	if b := link.Current(l); b == 0 || b == a {
		t.Fatalf("session %d after waking, %d before", b, a)
	}
	// OnChange runs outside the lock, just after the state it reports.
	waitFor(t, "up, starting (woke), up", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seen) == 3 && seen[1].Reason == link.Starting && strings.Contains(seen[1].Detail, "woke from 5h0m0s asleep") &&
			seen[2].Reason == link.Up
	})
}

// The ticker notices a sleep on its own, with nothing asking; a pin
// mismatch stays one (never retried in the background).
func TestWakeWatch(t *testing.T) {
	bubble(t, nil, func(t *testing.T, r *rig) {
		var zz sleeper
		l := r.start(t, linktest.NewAPI(), r.Port, func(l *link.Link) { link.SetWake(l, zz.clock()) })
		waitReason(t, l, link.Up)
		a := link.Current(l)
		zz.sleep(time.Hour)
		waitFor(t, "a new session after the ticker's wake", func() bool {
			b := link.Current(l)
			return b != 0 && b != a
		})

		other, err := peer.LoadOrCreateServer(filepath.Join(t.TempDir(), "peer"), "impostor")
		if err != nil {
			t.Fatal(err)
		}
		bad := r.upstream(t, other, "", nil)
		var zz2 sleeper
		p := r.start(t, linktest.NewAPI(), bad.Port, func(l *link.Link) { link.SetWake(l, zz2.clock()) })
		waitReason(t, p, link.PinMismatch)
		conns := bad.Conns.Load()
		zz2.sleep(time.Hour)
		p.CheckWake()
		time.Sleep(time.Hour)
		if st := p.State(); st.Reason != link.PinMismatch || bad.Conns.Load() != conns {
			t.Fatalf("after waking: %+v, %d connections (was %d)", st, bad.Conns.Load(), conns)
		}
	})
}

// Reconnect takes down only the session it names, as starting, and an
// attempt follows.
func TestReconnect(t *testing.T) {
	keys := linktest.NewKeys(t)
	u := linktest.StartUpstream(t, keys.Server, keys.Creds.Identity.SPKI, nil)
	l := start(t, linktest.NewAPI(), keys, u.Port, nil)
	waitReason(t, l, link.Up)
	a := link.Current(l)
	l.Reconnect(a + 100)
	if link.Current(l) != a {
		t.Fatal("another session's failure took this one down")
	}
	l.Reconnect(a)
	waitReason(t, l, link.Up)
	if b := link.Current(l); b == a {
		t.Fatal("no new session")
	}
}

// Within the wake window a network still coming back keeps the link
// starting, with how long it slept, retried every BackoffMin; past it
// the real reason shows. Up again ends the window.
func TestWakeWindow(t *testing.T) {
	bubble(t, nil, func(t *testing.T, r *rig) {
		api, calls := linktest.NewAPI(), &attempts{}
		var zz sleeper
		l := r.start(t, countingAPI{api, calls}, r.Port, func(l *link.Link) {
			link.SetWake(l, zz.clock())
			l.Timing.Waking = 400 * time.Millisecond
			l.Timing.BackoffMax = 5 * time.Second
		})
		waitReason(t, l, link.Up)
		if st := l.State(); st.Asleep != 0 {
			t.Fatalf("asleep while up: %+v", st)
		}

		api.Set(func(a *linktest.API) { a.State = "Stopped" }) // Wi-Fi not back yet
		zz.sleep(55 * time.Minute)
		before := len(calls.times())
		l.CheckWake()
		time.Sleep(150 * time.Millisecond)
		if st := l.State(); st.Reason != link.Starting || (st.Asleep-55*time.Minute).Abs() > time.Second || !strings.Contains(st.Detail, "tailscale-down") {
			t.Fatalf("in the window: %+v", st)
		}
		for at := calls.times()[before:]; len(at) > 1; at = at[1:] {
			if gap := at[1].Sub(at[0]); gap != 20*time.Millisecond {
				t.Fatalf("attempts %v apart in the window, want BackoffMin", gap)
			}
		}
		if n := len(calls.times()) - before; n != 8 { // at once, then every 20ms
			t.Fatalf("%d attempts in 150ms", n)
		}
		waitReason(t, l, link.TailscaleDown)
		if st := l.State(); st.Asleep != 0 {
			t.Fatalf("asleep past the window: %+v", st)
		}

		// Back within the window: up, and the window is over.
		zz.sleep(time.Hour)
		l.CheckWake()
		waitReason(t, l, link.Starting)
		api.Set(func(a *linktest.API) { a.State = "Running" })
		waitReason(t, l, link.Up)
		link.GoDown(l) // a failure after it is reported as itself
		if st := l.State(); st.Reason != link.Refused || st.Asleep != 0 {
			t.Fatalf("after up: %+v", st)
		}
	})
}
