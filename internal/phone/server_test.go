package phone

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/tailscale/tailscaletest"
	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/web"
)

const token = "7f3a9c1e5b2d4f6a8c0e2a4c6e8a0c2e4a6c8e0a2c4e6a8c0e2a4c6e8a0c2e4a"

func session(r *http.Request) { r.AddCookie(&http.Cookie{Name: web.PhoneCookie, Value: token}) }

// A node that isn't a live phone's is closed at accept having been sent
// nothing: whois runs before a byte of TLS is read or written.
func TestNothingBeforeWhois(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)

	for name, whois := range map[string]func(context.Context, netip.AddrPort) (tailscale.WhoIs, error){
		"another node": func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
			return tailscaletest.WhoIsFor(otherNode, ourUser, a.Addr()), nil
		},
		"no node": func(context.Context, netip.AddrPort) (tailscale.WhoIs, error) {
			return tailscale.WhoIs{}, tailscale.ErrNoMatch
		},
		"whois down": func(context.Context, netip.AddrPort) (tailscale.WhoIs, error) {
			return tailscale.WhoIs{}, errors.New("tailscaled: 500")
		},
		"the phone, tagged": func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
			w := tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr())
			w.Node.Tags = []string{"tag:shared"}
			return w, nil
		},
		"the phone, shared in": func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
			w := tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr())
			w.Node.Sharer = 7
			return w, nil
		},
		"the phone, another user": func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
			return tailscaletest.WhoIsFor(phoneNode, ourUser+1, a.Addr()), nil
		},
		"the phone, another address": func(context.Context, netip.AddrPort) (tailscale.WhoIs, error) {
			return tailscaletest.WhoIsFor(phoneNode, ourUser, netip.MustParseAddr("100.64.0.9")), nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			h.api.SetWhois(whois)
			defer h.api.SetWhois(nil)
			nc, err := net.Dial("tcp", h.addr())
			if err != nil {
				t.Fatal(err)
			}
			cc := &countingConn{Conn: nc}
			tc := tls.Client(cc, &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain})
			tc.SetDeadline(time.Now().Add(hang))
			if err := tc.Handshake(); err == nil {
				t.Fatal("handshake completed")
			}
			tc.Close()
			if n := cc.read(); n != 0 {
				t.Fatalf("%d bytes from the server before whois refused", n)
			}
		})
	}
	// The phone itself gets through: the refusals above were whois's.
	if resp, _ := do(t, h.client(false), req("GET", "/", "", session, nav)); resp.StatusCode != 200 {
		t.Fatalf("the phone: %d", resp.StatusCode)
	}
}

// A handshake for another name, or none, is refused: a rebinding name
// can't complete TLS.
func TestSNIRefused(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	for _, sni := range []string{"", "other.tailnet-example.ts.net", "127.0.0.1", "HOST.tailnet-example.ts.net", "evil.example"} {
		nc, err := net.Dial("tcp", h.addr())
		if err != nil {
			t.Fatal(err)
		}
		cfg := &tls.Config{InsecureSkipVerify: true, ServerName: sni}
		tc := tls.Client(nc, cfg)
		tc.SetDeadline(time.Now().Add(hang))
		err = tc.Handshake()
		tc.Close()
		if err == nil {
			t.Errorf("SNI %q: handshake completed", sni)
		}
	}
	nc, _ := net.Dial("tcp", h.addr())
	tc := tls.Client(nc, &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain})
	if err := tc.Handshake(); err != nil {
		t.Fatalf("the name itself: %v", err)
	}
	if cs := tc.ConnectionState(); cs.Version != tls.VersionTLS13 {
		t.Fatalf("%x", cs.Version)
	}
	tc.Close()
	// TLS 1.2 is refused.
	nc, _ = net.Dial("tcp", h.addr())
	tc = tls.Client(nc, &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain, MaxVersion: tls.VersionTLS12})
	if err := tc.Handshake(); err == nil {
		t.Fatal("TLS 1.2 accepted")
	}
	tc.Close()
}

// Pairing, end to end through web's handler: the form, the code (single
// use), the number confirmed at the terminal, the CLI's paired generation,
// Continue's handoff, its exchange for the session, the inbox.
func TestPairingEndToEnd(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "h2"}[h2], func(t *testing.T) {
			h := newHarness(t, nil)
			h.start()
			code, shown := NewCode()
			h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
			h.waitState(control.PhoneListening)
			c := h.client(h2)

			resp, body := do(t, c, req("GET", "/", "", nav))
			if resp.StatusCode != 200 || !strings.Contains(body, `action="/phone/pair"`) || resp.Header.Get("Pneu-Policy") != "phone-pair" {
				t.Fatalf("form: %d %v\n%s", resp.StatusCode, resp.Header, body)
			}
			if h2 && resp.ProtoMajor != 2 || !h2 && resp.ProtoMajor != 1 {
				t.Fatalf("protocol %s", resp.Proto)
			}
			// Before a code: nothing to confirm.
			if _, err := h.s.Confirm("iphone", "123456"); err == nil {
				t.Fatal("confirmed with no attempt")
			}
			resp, body = do(t, c, req("POST", "/phone/pair", "code="+url.QueryEscape(strings.ToLower(shown))))
			m := regexp.MustCompile(`<p class="number">(\d{6})</p>`).FindStringSubmatch(body)
			a := regexp.MustCompile(`name="attempt" value="([0-9a-f]{64})"`).FindStringSubmatch(body)
			if resp.StatusCode != 200 || m == nil || a == nil {
				t.Fatalf("code: %d\n%s", resp.StatusCode, body)
			}
			number, secret := m[1], a[1]
			// The code is single use: a second entry, right or wrong, is refused.
			if resp, body := do(t, c, req("POST", "/phone/pair", "code="+shown)); resp.StatusCode != 409 || !strings.Contains(body, "already entered") {
				t.Fatalf("second entry: %d\n%s", resp.StatusCode, body)
			}
			// Continue before the terminal: wait.
			if resp, body := do(t, c, req("POST", "/phone/pair/continue", "attempt="+secret)); resp.StatusCode != 409 || !strings.Contains(body, number) {
				t.Fatalf("early continue: %d", resp.StatusCode)
			}
			wrong := "000000"
			if number == wrong {
				wrong = "000001"
			}
			if conf, err := h.s.Confirm("iphone", wrong); !errors.Is(err, control.ErrWrongNumber) || conf.Left != 2 {
				t.Fatalf("wrong number: %+v %v", conf, err)
			}
			conf, err := h.s.Confirm("iphone", number)
			if err != nil || !ValidHash(conf.Session) {
				t.Fatalf("confirm: %+v %v", conf, err)
			}
			// Confirmed but not yet written: still waiting.
			if resp, _ := do(t, c, req("POST", "/phone/pair/continue", "attempt="+secret)); resp.StatusCode != 409 || resp.Header.Get("Set-Cookie") != "" {
				t.Fatalf("continue before the generation: %d", resp.StatusCode)
			}
			// The CLI writes the record paired: the pairing's connection
			// carries on as the paired record, so Continue isn't cut off.
			h.s.mu.Lock()
			before := map[*conn]bool{}
			for cn := range h.s.conns {
				before[cn] = true
			}
			h.s.mu.Unlock()
			h.reload(func(f *File) error {
				r := f.Lookup("iphone")
				r.State, r.Code, r.Expires, r.Session = Paired, "", time.Time{}, conf.Session
				return nil
			})
			h.s.mu.Lock()
			for cn := range before {
				if cn.revoked || cn.rec.State != Paired {
					t.Errorf("the pairing's connection didn't carry over: revoked %v, %s", cn.revoked, cn.rec.State)
				}
			}
			h.s.mu.Unlock()
			if len(before) == 0 {
				t.Fatal("no connection registered")
			}
			// Another secret: gone. The right one: the cookie.
			if resp, _ := do(t, c, req("POST", "/phone/pair/continue", "attempt="+strings.Repeat("0", 64))); resp.StatusCode != 410 {
				t.Fatalf("another browser's continue: %d", resp.StatusCode)
			}
			// The right one: a handoff, never the session, and on to the
			// shell's path, where the gate shows the handoff page.
			resp, _ = do(t, c, req("POST", "/phone/pair/continue", "attempt="+secret))
			if resp.StatusCode != 303 || resp.Header.Get("Location") != web.PhoneShellPath {
				t.Fatalf("continue: %d %v", resp.StatusCode, resp.Header)
			}
			var hand string
			for _, ck := range resp.Cookies() {
				if ck.Name == web.PhoneCookie {
					t.Fatal("Continue set the session")
				}
				if ck.Name == web.PhoneHandoffCookie && ck.Secure && ck.HttpOnly && ck.SameSite == http.SameSiteStrictMode && ck.Path == "/" && ck.Domain == "" && ck.MaxAge == 600 {
					hand = ck.Value
				}
			}
			if !ValidHash(hand) {
				t.Fatalf("handoff cookie %v", resp.Header.Values("Set-Cookie"))
			}
			handoff := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: web.PhoneHandoffCookie, Value: hand}) }
			resp, body = do(t, c, req("GET", web.PhoneShellPath, "", nav, handoff))
			if resp.StatusCode != 200 || !strings.Contains(body, `id="handoff"`) || resp.Header.Get("Pneu-Policy") != "phone-pair" {
				t.Fatalf("the handoff page: %d\n%s", resp.StatusCode, body)
			}
			// The exchange, twice (an answer lost): the session both times.
			var tok string
			for range 2 {
				resp, _ = do(t, c, req("POST", web.PhoneHandoffPath, "", handoff))
				if resp.StatusCode != 303 || resp.Header.Get("Location") != web.PhoneShellPath {
					t.Fatalf("handoff: %d %v", resp.StatusCode, resp.Header)
				}
				tok = ""
				for _, ck := range resp.Cookies() {
					if ck.Name == web.PhoneCookie && ck.Secure && ck.HttpOnly && ck.SameSite == http.SameSiteStrictMode && ck.Path == "/" && ck.Domain == "" {
						tok = ck.Value
					}
				}
				if SHA(tok) != conf.Session || tok == hand || SHA(hand) == conf.Session {
					t.Fatalf("cookie %v", resp.Header.Values("Set-Cookie"))
				}
			}
			cookie := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: web.PhoneCookie, Value: tok}) }
			resp, body = do(t, c, req("GET", "/", "", nav, cookie))
			if resp.StatusCode != 200 || resp.Header.Get("Pneu-Policy") != "phone-app" || !strings.Contains(body, `data-view="inbox"`) ||
				!strings.Contains(body, `data-origin="https://`+hostPort+`"`) {
				t.Fatalf("home: %d %v\n%s", resp.StatusCode, resp.Header, body)
			}
			// The session seen, the handoff is spent: one refusal (the
			// signin page, which in a tab says only to open the icon), and
			// no handoff page.
			if resp, body := do(t, c, req("POST", web.PhoneHandoffPath, "", handoff)); resp.StatusCode != 410 ||
				!strings.Contains(body, "couldn&#39;t finish pairing here") || !strings.Contains(body, "Open pneu from the icon.") {
				t.Fatalf("a spent handoff: %d\n%s", resp.StatusCode, body)
			}
			if _, body := do(t, c, req("GET", "/", "", nav, handoff)); strings.Contains(body, `id="handoff"`) {
				t.Fatal("a spent handoff's page")
			}
			// The app's assets; never the desk's theme or launch.
			if resp, _ := do(t, c, req("GET", "/static/app.js", "", cookie)); resp.StatusCode != 200 || resp.Header.Get("Pneu-Policy") != "data" {
				t.Errorf("/static/app.js: %d", resp.StatusCode)
			}
			for _, p := range []string{"/theme.css", "/open"} {
				if resp, _ := do(t, c, req("GET", p, "", cookie)); resp.StatusCode != 404 {
					t.Errorf("%s: %d", p, resp.StatusCode)
				}
			}
		})
	}
}

// Five wrong codes end a pairing; the count survives a restart; an
// expired code is refused; a pairing file that can't be read ends every
// pairing in progress.
func TestCodeTries(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	code, _ := NewCode()
	snap := h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
	id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
	for i := 1; i < CodeTries-1; i++ {
		if e := h.s.EnterCode(id, "ZZZZ-ZZZZ"); e.Outcome != web.PairWrong || e.Left != CodeTries-i {
			t.Fatalf("try %d: %+v", i, e)
		}
	}
	if e := h.s.EnterCode(id, "not a code at all"); e.Outcome != web.PairWrong || e.Left != 1 {
		t.Fatalf("malformed: %+v", e)
	}
	// A restart: the count is the file's.
	b, err := os.ReadFile(h.store.path(PairingFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(h.store.path(PairingFile)); fi.Mode().Perm() != 0o600 || strings.Contains(string(b), code) {
		t.Fatalf("pairing file %v %s", fi.Mode(), b)
	}
	h.s.Close()
	h2 := &harness{t: t, s: New(Config{API: h.api, Port: port, Store: h.store, Handler: func(*Server) http.Handler { return http.NotFoundHandler() }}), store: h.store}
	h2.s.listen = h.s.listen
	h2.start()
	if e := h2.s.EnterCode(id, "ZZZZ-ZZZZ"); e.Outcome != web.PairEnded {
		t.Fatalf("fifth wrong code after a restart: %+v", e)
	}
	if e := h2.s.EnterCode(id, code); e.Outcome != web.PairEnded {
		t.Fatalf("the right code after the end: %+v", e)
	}

	// Expired.
	code2, _ := NewCode()
	snap = h2.reload(func(f *File) error {
		f.Phones = []Record{{Name: "ipad", Node: phoneNode, State: Pairing, Code: CodeHash("ipad", phoneNode, code2),
			Expires: time.Now().UTC().Truncate(time.Second).Add(-time.Second), Added: added()}}
		return nil
	})
	if e := h2.s.EnterCode(web.PhoneID{Name: "ipad", Node: phoneNode, Pairing: snap.Lookup("ipad").Code}, code2); e.Outcome != web.PairExpired {
		t.Fatalf("expired: %+v", e)
	}
	// A code made for another phone's record doesn't pair this one.
	snap = h2.reload(func(f *File) error {
		f.Phones = []Record{{Name: "ipad", Node: phoneNode, State: Pairing, Code: CodeHash("other", phoneNode, code2),
			Expires: time.Now().UTC().Truncate(time.Second).Add(CodeTTL), Added: added()}}
		return nil
	})
	if e := h2.s.EnterCode(web.PhoneID{Name: "ipad", Node: phoneNode, Pairing: snap.Lookup("ipad").Code}, code2); e.Outcome != web.PairWrong {
		t.Fatalf("another record's code: %+v", e)
	}
	// An admission under an older pairing record finds it gone.
	if e := h2.s.EnterCode(id, code); e.Outcome != web.PairEnded {
		t.Fatalf("stale id: %+v", e)
	}
	if e := h2.s.EnterCode(web.PhoneID{Name: "ipad", Node: phoneNode, Paired: true}, code2); e.Outcome != web.PairNotPairing {
		t.Fatalf("paired id: %+v", e)
	}

	// A pairing file that doesn't parse ends every pairing in progress.
	h2.s.Close()
	if err := os.WriteFile(h.store.path(PairingFile), []byte(`{"version":1,"pairings":{"x":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h3 := New(Config{API: h.api, Port: port, Store: h.store, Handler: func(*Server) http.Handler { return http.NotFoundHandler() }})
	h3.listen = h.s.listen
	h3.Start()
	defer finish(t, h3)
	if e := h3.EnterCode(web.PhoneID{Name: "ipad", Node: phoneNode, Pairing: snap.Lookup("ipad").Code}, code2); e.Outcome != web.PairEnded {
		t.Fatalf("after a bad pairing file: %+v", e)
	}
}

// Three wrong numbers end a pairing, and its attempt with it.
func TestNumberTries(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	code, _ := NewCode()
	snap := h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
	id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
	e := h.s.EnterCode(id, code)
	if e.Outcome != web.PairRight || !control.ValidPhoneNumber(e.Number) {
		t.Fatalf("%+v", e)
	}
	wrong := "999999"
	if e.Number == wrong {
		wrong = "999998"
	}
	for left := control.PhoneTries - 1; left >= 0; left-- {
		if c, err := h.s.Confirm("iphone", wrong); !errors.Is(err, control.ErrWrongNumber) || c.Left != left {
			t.Fatalf("left %d: %+v %v", left, c, err)
		}
	}
	if _, err := h.s.Confirm("iphone", e.Number); err == nil {
		t.Fatal("the right number after the end")
	}
	if c := h.s.Continue(id, e.Attempt); c.Outcome != web.ContinueGone {
		t.Fatalf("continue after the end: %+v", c)
	}
	if _, err := h.s.Confirm("ipad", e.Number); err == nil {
		t.Fatal("confirmed another name")
	}
}

// A removal is acknowledged only once the phone's connections are closed
// and their handlers have returned; one still running past closeWait is
// an error, never an ack.
func TestRemoveAck(t *testing.T) { testmem.Bubble(t, testRemoveAck) }

func testRemoveAck(t *testing.T) {
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	defer let() // or a failure leaves the handler for good
	entered := make(chan struct{}, 4)
	h := memHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := s.Identify(r); !ok {
				http.Error(w, "no", 403)
				return
			}
			entered <- struct{}{}
			<-release // a write that outlives its request, as a send does
			w.Write([]byte("late"))
		})
	})
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	c := h.client(false)
	done := make(chan error, 1)
	go func() {
		resp, err := c.Do(req("GET", "/", ""))
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	<-entered
	h.s.closeWait = 200 * time.Millisecond
	snap := h.update(func(f *File) error { f.Phones = nil; return nil })
	conn, at := h.last(), time.Now()
	if err := h.s.Reload(snap.Generation, snap.Hash); err == nil || time.Since(at) != h.s.closeWait {
		t.Fatalf("answered %v after %v, with a handler running", err, time.Since(at))
	}
	closedAt(t, conn, at, "after the removal")
	if <-done == nil {
		t.Fatal("the request finished on a removed phone's connection")
	}
	h.s.closeWait = hang
	at = time.Now()
	let()
	if err := h.s.Reload(snap.Generation, snap.Hash); err != nil || !time.Now().Equal(at) {
		t.Fatalf("%v after the handler returned: %v", time.Since(at), err)
	}
	h.s.mu.Lock()
	n := len(h.s.conns)
	h.s.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d connections registered after the ack", n)
	}
	// Gone: the next connection is refused at accept.
	if _, err := h.client(false).Do(req("GET", "/", "")); err == nil {
		t.Fatal("a removed phone connected")
	}
	// A generation that isn't the file's is refused.
	if err := h.s.Reload(snap.Generation+1, snap.Hash); err == nil {
		t.Fatal("acknowledged a generation not on disk")
	}
}

// A lease that lapses (whois refuses, or stops answering) closes the
// connection and every stream on it; renewal keeps it while whois agrees.
func TestLeaseLapse(t *testing.T) {
	const tick = 20 * time.Millisecond
	for _, mode := range []string{"refused", "silent"} {
		t.Run(mode, func(t *testing.T) {
			testmem.Bubble(t, func(t *testing.T) {
				var streams atomic.Int32
				h := memHarness(t, func(s *Server) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						streams.Add(1)
						rc := http.NewResponseController(w)
						for {
							if _, err := w.Write([]byte("tick\n")); err != nil {
								return
							}
							rc.Flush()
							select {
							case <-r.Context().Done():
								return
							case <-time.After(tick):
							}
						}
					})
				})
				h.s.lease = 300 * time.Millisecond
				h.s.renewBelow = 200 * time.Millisecond
				h.s.sweep = 70 * time.Millisecond // no sweep falls where a lease ends
				var agreed atomic.Int64
				h.api.SetWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
					agreed.Store(time.Now().UnixNano())
					return tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr()), nil
				})
				h.s.hs.WriteTimeout = 0 // a stream; the lease is what ends it
				h.start()
				h.pairPhone("iphone", token)
				h.waitState(control.PhoneListening)
				resp, err := h.client(true).Do(req("GET", "/", ""))
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				stream := testmem.Follow(resp.Body)
				// Renewed past several leases while whois agrees.
				select {
				case <-stream.Ended():
					t.Fatal("the stream ended while whois agreed")
				case <-time.After(time.Minute):
				}
				if n, _ := stream.Got(); n < int(time.Minute/tick)-1 {
					t.Fatalf("%d ticks in a minute", n)
				}
				conn, ends := h.last(), time.Time{}
				if mode == "refused" {
					// At the first whois that refuses, asked by the first sweep
					// to find under 200ms left.
					refused := make(chan time.Time, 1)
					h.api.SetWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
						select {
						case refused <- time.Now():
						default:
						}
						return tailscaletest.WhoIsFor(otherNode, ourUser, a.Addr()), nil
					})
					start := time.Now()
					ends = <-refused
					if d := ends.Sub(start); d > 170*time.Millisecond {
						t.Fatalf("whois next asked after %v", d)
					}
				} else {
					// At the end of what the last answer granted.
					h.api.SetWhois(func(context.Context, netip.AddrPort) (tailscale.WhoIs, error) {
						return tailscale.WhoIs{}, errors.New("tailscaled: timeout")
					})
					// A renewal that took the old answer at this instant has it
					// by now.
					synctest.Wait()
					ends = time.Unix(0, agreed.Load()).Add(h.s.lease)
				}
				closedAt(t, conn, ends, mode)
				stream.CutAt(t, ends, tick, mode)
			})
		})
	}
}

// A write to a phone that stopped reading fails within the write timeout,
// not when the lease next comes up.
func TestWriteDeadline(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		failed := make(chan time.Duration, 1)
		h := memHarness(t, func(s *Server) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				start := time.Now()
				chunk := make([]byte, 64<<10)
				for {
					if _, err := w.Write(chunk); err != nil {
						failed <- time.Since(start)
						return
					}
				}
			})
		})
		if hs := restartOn(h).hs; hs.WriteTimeout != WriteTimeout || WriteTimeout <= 0 || hs.ReadHeaderTimeout <= 0 || hs.IdleTimeout <= 0 {
			t.Fatal("the listener's own timeouts aren't set")
		}
		h.s.hs.WriteTimeout = 300 * time.Millisecond
		h.start()
		h.pairPhone("iphone", token)
		h.waitState(control.PhoneListening)
		for _, h2 := range []bool{false, true} {
			resp, err := h.client(h2).Do(req("GET", "/", ""))
			if err != nil {
				t.Fatal(err)
			}
			// Never read the body.
			select {
			case took := <-failed:
				if took != h.s.hs.WriteTimeout {
					t.Fatalf("h2 %v: the write failed after %v", h2, took)
				}
			case <-time.After(hang):
				t.Fatalf("h2 %v: the write never failed", h2)
			}
			resp.Body.Close()
		}
	})
}

// The certificate: never asked for without the consent, for exactly the
// consented name; each failure its reason code, nothing listening; an
// expiry, or the name leaving CertDomains, stops the listener.
func TestCertificate(t *testing.T) {
	t.Run("no consent", func(t *testing.T) {
		testmem.Bubble(t, func(t *testing.T) {
			h := memHarness(t, nil)
			h.update(func(f *File) error { f.Consent = nil; return nil })
			h.start()
			h.waitState(control.PhoneNoConsent)
			time.Sleep(time.Minute)
			if n := h.api.CertCalls.Load(); n != 0 {
				t.Fatalf("%d certificate calls without consent", n)
			}
			// A consent for another name than tailscaled lists: still none.
			h.reload(func(f *File) error {
				f.Consent = &Consent{Domain: "renamed.tailnet-example.ts.net", At: added()}
				return nil
			})
			time.Sleep(time.Minute)
			h.waitState(control.PhoneNoConsent)
			if n := h.api.CertCalls.Load(); n != 0 {
				t.Fatalf("%d certificate calls for an unlisted name", n)
			}
		})
	})
	t.Run("no name", func(t *testing.T) {
		h := newHarness(t, nil)
		h.api.SetDomains()
		h.start()
		h.waitState(control.PhoneNoCertName)
	})
	t.Run("tailscale down", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		h.waitState(control.PhoneListening)
		h.api.SetState("Stopped")
		h.waitState(control.PhoneTailscaleDown)
		h.api.SetState(tailscale.Running)
		h.waitState(control.PhoneListening)
	})
	for name, c := range map[string]struct {
		cert func(context.Context, string, time.Duration) ([]byte, error)
		want string
	}{
		"denied": {nil, control.PhoneCertDenied},
		"failed": {func(context.Context, string, time.Duration) ([]byte, error) { return nil, errors.New("acme: 429") }, control.PhoneCertFailed},
		"invalid": {func(_ context.Context, d string, _ time.Duration) ([]byte, error) {
			return tailscaletest.NewCA().Pair([]string{d, "extra.tailnet-example.ts.net"}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour)), nil
		}, control.PhoneCertInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.api.SetCert(c.cert)
			h.start()
			h.waitState(c.want)
		})
	}
	t.Run("asks for the name only", func(t *testing.T) {
		h := newHarness(t, nil)
		var asked sync.Map
		ca := h.ca
		h.api.SetCert(func(ctx context.Context, d string, min time.Duration) ([]byte, error) {
			asked.Store(d, min)
			return ca.For(24*time.Hour)(ctx, d, min)
		})
		h.start()
		h.waitState(control.PhoneListening)
		n := 0
		asked.Range(func(k, v any) bool {
			n++
			if k != domain || v != MinValidity {
				t.Errorf("asked %v %v", k, v)
			}
			return true
		})
		if n != 1 {
			t.Fatalf("asked for %d names", n)
		}
	})
	t.Run("expiry", func(t *testing.T) {
		testmem.Bubble(t, func(t *testing.T) {
			h := memHarness(t, func(*Server) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					rc := http.NewResponseController(w)
					for r.Context().Err() == nil {
						if _, err := w.Write([]byte("tick\n")); err != nil || rc.Flush() != nil {
							return
						}
						time.Sleep(20 * time.Millisecond)
					}
				})
			})
			h.s.hs.WriteTimeout = 0 // a stream; the certificate's end is what ends it
			var calls atomic.Int32
			ca := h.ca
			notAfter := time.Now().Add(3 * time.Second).Truncate(time.Second)
			h.api.SetCert(func(_ context.Context, d string, _ time.Duration) ([]byte, error) {
				if calls.Add(1) > 1 {
					return nil, errors.New("acme: down")
				}
				return ca.Pair([]string{d}, time.Now().Add(-time.Hour), notAfter), nil
			})
			h.s.backoffMin = 50 * time.Millisecond
			h.start()
			h.pairPhone("iphone", token)
			h.waitState(control.PhoneListening)
			resp, err := h.client(false).Do(req("GET", "/", "", session))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			go io.Copy(io.Discard, resp.Body)
			// A failed refresh keeps the still-valid pair...
			time.Sleep(time.Until(notAfter) - time.Millisecond)
			if st, _ := h.s.State(); calls.Load() < 2 || st != control.PhoneListening {
				t.Fatalf("calls %d state %s", calls.Load(), st)
			}
			select {
			case <-h.last().Ended():
				t.Fatal("the stream ended before the certificate did")
			default:
			}
			// ...until it expires, as the next reconcile sees.
			h.waitState(control.PhoneCertExpired)
			if late := time.Since(notAfter); late > h.s.reconcile+10*time.Millisecond { // waitState looks every 10ms
				t.Fatalf("listening %v past the expiry", late)
			}
			// The stream it carried went at that same reconcile.
			synctest.Wait()
			select {
			case <-h.last().Ended():
			default:
				t.Fatal("an open stream outlived the certificate")
			}
			if at, err := h.last().End(); err != io.EOF || at.Before(notAfter) || at.Sub(notAfter) > h.s.reconcile {
				t.Fatalf("the stream's connection ended with %v, %v after the expiry", err, at.Sub(notAfter))
			}
		})
	})
	t.Run("name leaves", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		h.pairPhone("iphone", token)
		h.waitState(control.PhoneListening)
		resp, err := h.client(true).Do(req("GET", "/", "", session))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		h.api.SetDomains("renamed.tailnet-example.ts.net")
		h.waitState(control.PhoneNoConsent)
		h.s.mu.Lock()
		n := 0
		for c := range h.s.conns {
			if !c.revoked {
				n++
			}
		}
		h.s.mu.Unlock()
		if n != 0 {
			t.Fatalf("%d connections live after the name left", n)
		}
	})
}

// phone-reset: Clear-Site-Data on the paired phone's next navigation, once.
func TestReset(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	if err := h.s.Reset("ipad"); err == nil {
		t.Fatal("reset an unknown phone")
	}
	if err := h.s.Reset("iphone"); err != nil {
		t.Fatal(err)
	}
	c := h.client(false)
	resp, _ := do(t, c, req("GET", "/", "", session, nav))
	if resp.Header.Get("Clear-Site-Data") != web.ClearSiteData {
		t.Fatalf("not cleared: %v", resp.Header)
	}
	resp, _ = do(t, c, req("GET", "/", "", session, nav))
	if resp.Header.Get("Clear-Site-Data") != "" {
		t.Fatal("cleared twice")
	}
}

// Identify: the connection's record, the same one, in the live
// generation; a re-pair (same name, new session) refuses the old
// connection's next request.
func TestIdentify(t *testing.T) {
	ids := make(chan web.PhoneID, 8)
	h := newHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := s.Identify(r)
			if !ok {
				http.Error(w, "no", 403)
				return
			}
			ids <- id
			w.Write([]byte("ok"))
		})
	})
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	c := h.client(true)
	if resp, _ := do(t, c, req("GET", "/", "")); resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
	if id := <-ids; id.Name != "iphone" || id.Node != phoneNode || !id.Paired || id.Session != SHA(token) {
		t.Fatalf("%+v", id)
	}
	// Identify on a request whose connection isn't ours.
	if _, ok := h.s.Identify(httptestRequest()); ok {
		t.Fatal("identified a request with no connection")
	}
	snap := h.update(func(f *File) error { f.Phones[0].Session = SHA("another token"); return nil })
	if err := h.s.Reload(snap.Generation, snap.Hash); err != nil {
		t.Fatal(err)
	}
	// The old connection is closed and finished by the ack; a new one is
	// admitted as the new record.
	h.s.mu.Lock()
	n := len(h.s.conns)
	h.s.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d connections registered after a re-pair's ack", n)
	}
	c.Transport.(*http.Transport).CloseIdleConnections()
	resp, _ := do(t, c, req("GET", "/", ""))
	if resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
	if id := <-ids; id.Session != SHA("another token") {
		t.Fatalf("%+v", id)
	}
}

func httptestRequest() *http.Request {
	r, _ := http.NewRequest("GET", "https://"+hostPort+"/", nil)
	r.TLS = &tls.ConnectionState{ServerName: domain}
	return r
}

// The listener's limits, as numbers: internal/web's tests of its long
// routes and its stream run under these (phoneLimit there), not under this
// listener.
func TestListenerLimits(t *testing.T) {
	hs := New(Config{Handler: func(*Server) http.Handler { return http.NotFoundHandler() }}).hs
	if hs.ReadHeaderTimeout != 10*time.Second || hs.ReadTimeout != 30*time.Second || hs.WriteTimeout != 30*time.Second || hs.IdleTimeout != time.Minute {
		t.Errorf("headers %v, read %v, write %v, idle %v", hs.ReadHeaderTimeout, hs.ReadTimeout, hs.WriteTimeout, hs.IdleTimeout)
	}
}

// /events on the real listener, over HTTP/1.1 and HTTP/2: the server's
// hub, its hello first, alive through several of the listener's write
// timeouts (300 of them, scaled down here with the hub's WriteWait), since each of its
// writes renews its own deadline (web.Hub.Serve).
func TestEventsOutliveWriteTimeout(t *testing.T) {
	const wait = 200 * time.Millisecond
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "h2"}[h2], func(t *testing.T) {
			testmem.Bubble(t, func(t *testing.T) {
				ws, err := web.New(nil, "pneu.localhost:7317", "0123456789abcdef0123456789abcdef")
				if err != nil {
					t.Fatal(err)
				}
				ws.Hub.Heartbeat = 40 * time.Millisecond
				ws.Hub.WriteWait = wait
				h := memHarness(t, func(s *Server) http.Handler { return ws.PhoneHandler(s) })
				h.s.hs.WriteTimeout = wait
				h.s.hs.ReadTimeout = wait
				h.start()
				tok := "5d0b9a3c7e1f2a4b6c8d0e2f4a6b8c0d1e3f5a7b9c1d3e5f7a9b1c3d5e7f9a1b"
				h.pairPhone("iphone", tok)
				h.waitState(control.PhoneListening)
				ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
				defer cancel()
				r := req("GET", "/events", "", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: web.PhoneCookie, Value: tok}) }).WithContext(ctx)
				resp, err := h.client(h2).Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != 200 || (resp.ProtoMajor == 2) != h2 || resp.Header.Get("Content-Type") != "text/event-stream" {
					t.Fatalf("%d %s %v", resp.StatusCode, resp.Proto, resp.Header)
				}
				rd := bufio.NewReader(resp.Body)
				var lines []string
				start, pings := time.Now(), 0
				for time.Since(start) < time.Minute {
					line, err := rd.ReadString('\n')
					if err != nil {
						t.Fatalf("%s: the stream ended after %v, %d pings: %v", resp.Proto, time.Since(start), pings, err)
					}
					lines = append(lines, line)
					if line == ": ping\n" {
						pings++
					}
				}
				if len(lines) < 3 || lines[0] != ": open\n" || lines[2] != "event: hello\n" || pings < 1499 { // one every 40ms
					t.Fatalf("%s: %d pings, %q", resp.Proto, pings, lines[:min(len(lines), 4)])
				}
			})
		})
	}
}
