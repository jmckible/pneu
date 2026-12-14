package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/phone"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/tailscale/tailscaletest"
)

// Invented names only.
const (
	phDomain = "host.tailnet-example.ts.net"
	phNode   = "nPHONE1CNTRL"
	phUser   = int64(77)
)

func testPhoneEnv(t *testing.T, input ...string) (*phoneEnv, *tailscaletest.Fake, *bytes.Buffer) {
	t.Helper()
	sockBase, err := os.MkdirTemp("", "pneuphone")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockBase) })
	api := tailscaletest.New(tailscale.Self{StableID: "nSERVER1CNTRL", UserID: phUser, TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")}})
	api.SetDomains(phDomain)
	add := func(key, node, host string, user int64, ip string, tags ...string) {
		a := netip.MustParseAddr(ip)
		w := tailscaletest.WhoIsFor(node, user, a)
		w.Node.Tags = tags
		// As iOS reports itself: the hostname says nothing, the tailnet's name does.
		api.AddNode(key, a, w, tailscale.PeerStatus{StableID: node, HostName: "localhost", DNSName: host + ".example-net.ts.net.", OS: "iOS", UserID: user, Tags: tags, Online: true})
	}
	add("k1", phNode, "iphone", phUser, "100.64.0.2")
	add("k2", "nTAGGED1CNTRL", "printer", phUser, "100.64.0.3", "tag:dev")
	add("k3", "nOTHER1CNTRL", "friend", phUser+1, "100.64.0.4")
	lines := make(chan string, len(input))
	for _, l := range input {
		lines <- l
	}
	close(lines)
	var out bytes.Buffer
	return &phoneEnv{
		cfg:   config.Config{Port: 7317, Phone: &config.Phone{Port: 7321}},
		store: phone.Store{Dir: phone.Dir(t.TempDir())}, api: api,
		socket: filepath.Join(sockBase, "pneu", "control"), now: time.Now,
		lines: lines, stdout: &out, stderr: &out, poll: 10 * time.Millisecond, certWait: time.Second,
		daemonID: func() (string, error) { return control.Instance(), nil },
	}, api, &out
}

func phoneDaemon(t *testing.T, e *phoneEnv, h control.Handler) {
	t.Helper()
	ctl, err := control.Listen(e.socket, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ctl.Close() })
}

func TestPhoneOnClient(t *testing.T) {
	err := phoneOnClient("server.example.com", "add")
	if err == nil || !strings.Contains(err.Error(), "ssh -o ForwardAgent=no") || !strings.Contains(err.Error(), "pneu phone add") {
		t.Fatalf("%v", err)
	}
	// A client's config never makes a phone listener, even with a phone
	// block somehow beside its server (normalize refuses that too).
	cfg := config.Config{Server: &config.Server{SSH: "server.example.com"}, Phone: &config.Phone{Port: 7321}}
	if newPhoneServer(cfg, nil) != nil {
		t.Fatal("a client's daemon made a phone listener")
	}
	if newPhoneServer(config.Config{}, nil) != nil {
		t.Fatal("a phone listener without the phone block")
	}
}

// countingAPI counts tailscaled calls: a phone server that never started
// asks nothing.
type countingAPI struct {
	*tailscaletest.Fake
	status atomic.Int32
}

func (c *countingAPI) Status(ctx context.Context) (tailscale.Status, error) {
	c.status.Add(1)
	return c.Fake.Status(ctx)
}

func TestPhoneListenerNeedsControlSocket(t *testing.T) {
	api := &countingAPI{Fake: tailscaletest.New(tailscale.Self{StableID: "nSERVER1CNTRL", UserID: 1})}
	phs := phone.New(phone.Config{API: api, Port: 7321, Store: phone.Store{Dir: t.TempDir()},
		Handler: func(*phone.Server) http.Handler { return http.NotFoundHandler() }})
	if startPhone(phs, nil) {
		t.Fatal("started without the control socket")
	}
	time.Sleep(50 * time.Millisecond)
	if n := api.status.Load(); n != 0 {
		t.Fatalf("asked tailscaled %d times", n)
	}
	if startPhone(nil, nil) {
		t.Fatal("started nothing")
	}
}

func TestPhoneInit(t *testing.T) {
	t.Run("no block", func(t *testing.T) {
		e, _, _ := testPhoneEnv(t)
		e.cfg.Phone = nil
		if err := e.init(context.Background(), ""); err == nil || !strings.Contains(err.Error(), `"phone": {"port": 7321}`) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("no name", func(t *testing.T) {
		e, api, _ := testPhoneEnv(t)
		api.SetDomains()
		if err := e.init(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "MagicDNS") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("declined", func(t *testing.T) {
		e, api, out := testPhoneEnv(t, "no")
		if err := e.init(context.Background(), ""); err == nil {
			t.Fatal("declined, and no error")
		}
		if !strings.Contains(out.String(), "Certificate\nTransparency") || !strings.Contains(out.String(), phDomain) ||
			strings.Count(out.String(), "session cookie") != 1 {
			t.Fatalf("warning:\n%s", out)
		}
		if _, err := e.store.Load(); !errors.Is(err, phone.ErrNoPhones) {
			t.Fatalf("written: %v", err)
		}
		if api.CertCalls.Load() != 0 {
			t.Fatal("asked for a certificate")
		}
	})
	t.Run("several names", func(t *testing.T) {
		e, api, _ := testPhoneEnv(t, "yes")
		api.SetDomains(phDomain, "other.tailnet-example.ts.net")
		if err := e.init(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "several") {
			t.Fatalf("%v", err)
		}
		if err := e.init(context.Background(), "nope.tailnet-example.ts.net"); err == nil {
			t.Fatal("an unoffered name")
		}
	})
	t.Run("no daemon", func(t *testing.T) {
		e, _, out := testPhoneEnv(t, "yes")
		if err := e.init(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		f, err := e.store.Load()
		if err != nil || f.Consent == nil || f.Consent.Domain != phDomain || f.Generation != 1 {
			t.Fatalf("%+v %v", f, err)
		}
		if !strings.Contains(out.String(), "next starts") {
			t.Fatalf("%s", out)
		}
	})
	t.Run("listening", func(t *testing.T) {
		e, _, out := testPhoneEnv(t, "yes")
		var state atomic.Value
		state.Store(control.PhoneStarting)
		phoneDaemon(t, e, control.Handler{
			PhonesReload: func(uint64, string) error {
				go func() { time.Sleep(50 * time.Millisecond); state.Store(control.PhoneListening) }()
				return nil
			},
			PhoneState: func() (string, string) {
				if st := state.Load().(string); st == control.PhoneListening {
					return st, phDomain
				}
				return state.Load().(string), ""
			},
		})
		if err := e.init(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "Listening on https://"+phDomain+":7321/") {
			t.Fatalf("%s", out)
		}
		// Again: no second question, no second warning.
		out.Reset()
		if err := e.init(context.Background(), ""); err != nil || !strings.Contains(out.String(), "Already set up") || strings.Contains(out.String(), "Transparency") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	t.Run("denied", func(t *testing.T) {
		e, _, _ := testPhoneEnv(t, "yes")
		phoneDaemon(t, e, control.Handler{PhonesReload: func(uint64, string) error { return nil }, PhoneState: func() (string, string) { return control.PhoneCertDenied, "" }})
		if err := e.init(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "TS_PERMIT_CERT_UID") {
			t.Fatalf("%v", err)
		}
	})
}

func TestPhoneAdd(t *testing.T) {
	setup := func(t *testing.T, e *phoneEnv) {
		lock, err := e.store.Lock(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lock.Update(func(f *phone.File) error {
			f.Consent = &phone.Consent{Domain: phDomain, At: time.Now().UTC().Truncate(time.Second)}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		lock.Unlock()
	}
	t.Run("no daemon", func(t *testing.T) {
		e, _, _ := testPhoneEnv(t, "1")
		setup(t, e)
		if err := e.add(context.Background(), "iphone"); err == nil || !strings.Contains(err.Error(), "isn't running") {
			t.Fatalf("%v", err)
		}
		if f, _ := e.store.Load(); len(f.Phones) != 0 {
			t.Fatal("written without a daemon")
		}
	})
	t.Run("pairs", func(t *testing.T) {
		e, _, out := testPhoneEnv(t, "1", "12345", "000000", "482913")
		setup(t, e)
		var gens []uint64
		session := strings.Repeat("ab", 32)
		phoneDaemon(t, e, control.Handler{
			PhonesReload: func(g uint64, _ string) error { gens = append(gens, g); return nil },
			PhoneState:   listeningOn(phDomain),
			PhoneConfirm: func(name, n string) (control.Confirmed, error) {
				if name != "iphone" {
					return control.Confirmed{}, errors.New("wrong name")
				}
				if n != "482913" {
					return control.Confirmed{Left: 2}, control.ErrWrongNumber
				}
				return control.Confirmed{Session: session}, nil
			},
		})
		if err := e.add(context.Background(), "iphone"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		s := out.String()
		// Only the user's own untagged node is offered.
		if !strings.Contains(s, "iphone") || strings.Contains(s, "printer") || strings.Contains(s, "friend") {
			t.Fatalf("candidates:\n%s", s)
		}
		// Under the name the tailnet shows, not the one the device reports.
		if !strings.Contains(s, "1  iphone  iOS") || strings.Contains(s, "localhost") {
			t.Fatalf("the list names a node by its hostname:\n%s", s)
		}
		if !strings.Contains(s, "https://"+phDomain+":7321/") || !regexpMatch(`[2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}`, s) ||
			!strings.Contains(s, "Six digits") || !strings.Contains(s, "2 more tries") || !strings.Contains(s, "Paired iphone") {
			t.Fatalf("output:\n%s", s)
		}
		f, _ := e.store.Load()
		r := f.Lookup("iphone")
		if r == nil || r.State != phone.Paired || r.Session != session || r.Node != phNode || r.Code != "" || len(gens) != 2 || gens[1] != f.Generation {
			t.Fatalf("%+v %v", r, gens)
		}
		// The phone is paired: not offered again, and the name is taken.
		e.lines = closedLines("1")
		if err := e.add(context.Background(), "iphone"); err == nil || !strings.Contains(err.Error(), "recorded already") {
			t.Fatalf("%v", err)
		}
		if err := e.add(context.Background(), "ipad"); err == nil || !strings.Contains(err.Error(), "no node to pair") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("ended", func(t *testing.T) {
		e, _, _ := testPhoneEnv(t, "1", "000000")
		setup(t, e)
		phoneDaemon(t, e, control.Handler{
			PhonesReload: func(uint64, string) error { return nil },
			PhoneState:   listeningOn(phDomain),
			PhoneConfirm: func(string, string) (control.Confirmed, error) { return control.Confirmed{}, control.ErrWrongNumber },
		})
		if err := e.add(context.Background(), "iphone"); err == nil || !strings.Contains(err.Error(), "three wrong") {
			t.Fatalf("%v", err)
		}
		// The pairing record is taken back out.
		if f, _ := e.store.Load(); len(f.Phones) != 0 {
			t.Fatalf("left behind: %+v", f.Phones)
		}
	})
}

func TestPhoneRemove(t *testing.T) {
	write := func(t *testing.T, e *phoneEnv) {
		lock, _ := e.store.Lock(context.Background())
		defer lock.Unlock()
		lock.Update(func(f *phone.File) error {
			f.Phones = []phone.Record{{Name: "iphone", Node: phNode, State: phone.Paired, Session: strings.Repeat("ab", 32), Added: time.Now().UTC().Truncate(time.Second)}}
			return nil
		})
	}
	t.Run("live", func(t *testing.T) {
		e, _, out := testPhoneEnv(t)
		write(t, e)
		var got uint64
		phoneDaemon(t, e, control.Handler{PhonesReload: func(g uint64, _ string) error { got = g; return nil }})
		if err := e.remove("iphone"); err != nil || got != 2 || !strings.Contains(out.String(), "is live, its connections are closed and its notification subscriptions deleted") {
			t.Fatalf("%v %d\n%s", err, got, out)
		}
		if err := e.remove("iphone"); err == nil {
			t.Fatal("removed twice")
		}
	})
	t.Run("next start", func(t *testing.T) {
		e, _, out := testPhoneEnv(t)
		write(t, e)
		if err := e.remove("iphone"); err != nil || !strings.Contains(out.String(), "applies when pneu next starts") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	t.Run("pending", func(t *testing.T) {
		e, _, out := testPhoneEnv(t)
		write(t, e)
		phoneDaemon(t, e, control.Handler{PhonesReload: func(uint64, string) error { return errors.New("a connection still running") }})
		if err := e.remove("iphone"); !errors.Is(err, errPending) || !strings.Contains(out.String(), "hasn't confirmed") || strings.Contains(out.String(), "is live") {
			t.Fatalf("%v\n%s", err, out)
		}
		if f, _ := e.store.Load(); len(f.Phones) != 0 {
			t.Fatal("not written")
		}
	})
}

// reset advances the record's number, applies the generation as remove
// does, and arms Clear-Site-Data only once that is live; each outcome
// says only what is true.
func TestPhoneReset(t *testing.T) {
	write := func(t *testing.T, e *phoneEnv) {
		lock, _ := e.store.Lock(context.Background())
		defer lock.Unlock()
		if _, err := lock.Update(func(f *phone.File) error {
			now := time.Now().UTC().Truncate(time.Second)
			f.Phones = []phone.Record{
				{Name: "iphone", Node: phNode, State: phone.Paired, Session: strings.Repeat("ab", 32), Added: now, Reset: 3},
				{Name: "ipad", Node: "nIPAD1CNTRL", State: phone.Pairing, Code: strings.Repeat("cd", 32), Expires: now.Add(10 * time.Minute), Added: now},
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	number := func(t *testing.T, e *phoneEnv) (uint64, uint64) {
		f, err := e.store.Load()
		if err != nil {
			t.Fatal(err)
		}
		return f.Lookup("iphone").Reset, f.Generation
	}
	t.Run("live and armed", func(t *testing.T) {
		e, _, out := testPhoneEnv(t)
		write(t, e)
		var order []string
		phoneDaemon(t, e, control.Handler{
			PhonesReload: func(g uint64, _ string) error { order = append(order, fmt.Sprint("reload ", g)); return nil },
			PhoneReset:   func(n string) error { order = append(order, "arm "+n); return nil },
		})
		if err := e.reset("iphone"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if n, g := number(t, e); n != 4 || g != 2 || strings.Join(order, ",") != "reload 2,arm iphone" {
			t.Fatalf("number %d, generation %d, %v", n, g, order)
		}
		s := out.String()
		for _, w := range []string{"generation 2 is live and its connections are closed", "next time iphone opens pneu online",
			"cached pages and stored data are cleared", "at its next check-in its local inbox (the saved copy and the installed shell) is removed",
			"stays signed in", "pneu phone remove iphone", "restarts first, it forgets the clearing and keeps the removal"} {
			if !strings.Contains(s, w) {
				t.Errorf("missing %q:\n%s", w, s)
			}
		}
	})
	t.Run("live, arming failed", func(t *testing.T) {
		e, _, out := testPhoneEnv(t)
		write(t, e)
		phoneDaemon(t, e, control.Handler{
			PhonesReload: func(uint64, string) error { return nil },
			PhoneReset:   func(string) error { return errors.New("no paired phone named iphone") },
		})
		err := e.reset("iphone")
		if err == nil || !strings.Contains(out.String(), "generation 2 is live") || !strings.Contains(out.String(), "wasn't armed") ||
			strings.Contains(out.String(), "are cleared") {
			t.Fatalf("%v\n%s", err, out)
		}
		if n, _ := number(t, e); n != 4 {
			t.Fatalf("number %d", n)
		}
	})
	t.Run("next start", func(t *testing.T) {
		e, _, out := testPhoneEnv(t)
		write(t, e)
		if err := e.reset("iphone"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		s := out.String()
		if n, _ := number(t, e); n != 4 || !strings.Contains(s, "applies when pneu next starts") || !strings.Contains(s, "Nothing is armed") ||
			strings.Contains(s, "is live") || strings.Contains(s, "are cleared") {
			t.Fatalf("number %d\n%s", n, s)
		}
	})
	t.Run("pending", func(t *testing.T) {
		e, _, out := testPhoneEnv(t)
		write(t, e)
		armed := false
		phoneDaemon(t, e, control.Handler{
			PhonesReload: func(uint64, string) error { return errors.New("a connection still running") },
			PhoneReset:   func(string) error { armed = true; return nil },
		})
		if err := e.reset("iphone"); !errors.Is(err, errPending) || armed || !strings.Contains(out.String(), "hasn't confirmed") || strings.Contains(out.String(), "is live") {
			t.Fatalf("%v armed %v\n%s", err, armed, out)
		}
		if n, _ := number(t, e); n != 4 {
			t.Fatalf("not written: %d", n)
		}
	})
	t.Run("nothing written", func(t *testing.T) {
		e, _, _ := testPhoneEnv(t)
		reloaded := false
		phoneDaemon(t, e, control.Handler{
			PhonesReload: func(uint64, string) error { reloaded = true; return nil },
			PhoneReset:   func(string) error { reloaded = true; return nil },
		})
		if err := e.reset("iphone"); err == nil || !strings.Contains(err.Error(), "no paired phone named iphone") {
			t.Fatalf("no phones.json: %v", err)
		}
		write(t, e)
		_, gen := number(t, e)
		for _, name := range []string{"ipad", "android", "Bad Name"} {
			if err := e.reset(name); err == nil {
				t.Fatalf("%s: reset", name)
			}
		}
		if n, g := number(t, e); n != 3 || g != gen || reloaded {
			t.Fatalf("written: number %d, generation %d, reloaded %v", n, g, reloaded)
		}
		// At the bound, refused, and nothing written.
		lock, _ := e.store.Lock(context.Background())
		lock.Update(func(f *phone.File) error { f.Lookup("iphone").Reset = phone.MaxReset; return nil })
		lock.Unlock()
		_, gen = number(t, e)
		if err := e.reset("iphone"); err == nil || reloaded {
			t.Fatal("reset past the bound")
		}
		if n, g := number(t, e); n != phone.MaxReset || g != gen {
			t.Fatalf("written at the bound: %d %d", n, g)
		}
	})
}

func listeningOn(d string) func() (string, string) {
	return func() (string, string) { return control.PhoneListening, d }
}

func closedLines(l ...string) <-chan string {
	ch := make(chan string, len(l))
	for _, s := range l {
		ch <- s
	}
	close(ch)
	return ch
}

func regexpMatch(re, s string) bool { return regexp.MustCompile(re).MatchString(s) }

// Q1: "no daemon" is decided only by taking daemon.lock. A pneu that has
// closed its control socket but is still closing its phone connections
// holds the lock: no ack is pending, never "applies at next start".
func TestPhoneApplyDaemonLock(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sock   bool // a control socket error, not just no answer
		answer bool // a daemon answering phones-off
	}{{name: "socket gone"}, {name: "no socket", sock: true}, {name: "phones off", answer: true}} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, out := testPhoneEnv(t)
			if tc.sock {
				e.sockErr = errors.New("no runtime dir")
			}
			if tc.answer {
				phoneDaemon(t, e, control.Handler{})
			}
			l, err := e.store.TryDaemonLock()
			if err != nil {
				t.Fatal(err)
			}
			if got := e.apply(1, strings.Repeat("0", 64)); got != "pending" || strings.Contains(out.String(), "next start") {
				t.Fatalf("lock held: %s\n%s", got, out)
			}
			l.Unlock()
			out.Reset()
			if got := e.apply(1, strings.Repeat("0", 64)); got != "next-start" {
				t.Fatalf("lock free: %s\n%s", got, out)
			}
		})
	}
	// An answer that isn't an ack is pending whatever the lock says.
	e, _, _ := testPhoneEnv(t)
	phoneDaemon(t, e, control.Handler{PhonesReload: func(uint64, string) error { return errors.New("still closing") }})
	if got := e.apply(1, strings.Repeat("0", 64)); got != "pending" {
		t.Fatal(got)
	}
}

// Q10: init says listening only for the name it set up, once the daemon
// says a listener is installed for it; a bind failure has its own words.
func TestPhoneInitListeningName(t *testing.T) {
	t.Run("bind failed", func(t *testing.T) {
		e, _, out := testPhoneEnv(t, "yes")
		phoneDaemon(t, e, control.Handler{PhonesReload: func(uint64, string) error { return nil },
			PhoneState: func() (string, string) { return control.PhoneBindFailed, "" }})
		err := e.init(context.Background(), "")
		if err == nil || !strings.Contains(err.Error(), "couldn't listen") || !strings.Contains(err.Error(), "7321") || strings.Contains(out.String(), "Listening on") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	t.Run("another name", func(t *testing.T) {
		e, _, out := testPhoneEnv(t, "yes")
		phoneDaemon(t, e, control.Handler{PhonesReload: func(uint64, string) error { return nil },
			PhoneState: listeningOn("old.tailnet-example.ts.net")})
		if err := e.init(context.Background(), ""); err == nil || strings.Contains(out.String(), "Listening on") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
}

// Q11: the pairing's token lives in the daemon that confirmed the number.
// Its acknowledgment is retried against that daemon; once another one
// answers, the words say to remove and pair again, never to press
// Continue.
func TestPhoneAddFinish(t *testing.T) {
	setup := func(t *testing.T, e *phoneEnv) {
		lock, _ := e.store.Lock(context.Background())
		lock.Update(func(f *phone.File) error {
			f.Consent = &phone.Consent{Domain: phDomain, At: time.Now().UTC().Truncate(time.Second)}
			return nil
		})
		lock.Unlock()
	}
	run := func(t *testing.T, reload func(n int) error, ids func(n int) string) (error, string) {
		e, _, out := testPhoneEnv(t, "1", "482913")
		setup(t, e)
		var reloads, asks atomic.Int32
		e.daemonID = func() (string, error) { return ids(int(asks.Add(1))), nil }
		phoneDaemon(t, e, control.Handler{
			PhonesReload: func(uint64, string) error { return reload(int(reloads.Add(1))) },
			PhoneState:   listeningOn(phDomain),
			PhoneConfirm: func(string, string) (control.Confirmed, error) {
				return control.Confirmed{Session: strings.Repeat("ab", 32)}, nil
			},
		})
		err := e.add(context.Background(), "iphone")
		return err, out.String()
	}
	same := func(int) string { return control.Instance() }
	t.Run("retried", func(t *testing.T) {
		// The pairing's write is reload 1; the paired one fails once.
		err, out := run(t, func(n int) error {
			if n == 2 {
				return errors.New("a connection still running")
			}
			return nil
		}, same)
		if err != nil || !strings.Contains(out, "Paired iphone. On the phone, press Continue.") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	t.Run("replaced", func(t *testing.T) {
		err, out := run(t, func(int) error { return nil }, func(n int) string {
			if n >= 2 {
				return "fedcba9876543210" // after the acknowledgment
			}
			return control.Instance()
		})
		if err == nil || strings.Contains(out, "press Continue") || !strings.Contains(out, "pneu phone remove iphone, then pneu phone add iphone") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	t.Run("never taken", func(t *testing.T) {
		err, out := run(t, func(n int) error {
			if n >= 2 {
				return errors.New("a connection still running")
			}
			return nil
		}, same)
		if !errors.Is(err, errPending) || strings.Contains(out, "press Continue") || !strings.Contains(out, "pneu phone remove iphone") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
}

// Q12: reset says what it does: storage cleared at the next visit, not a
// sign-out, the clearing forgotten on a restart.
func TestPhoneResetWords(t *testing.T) {
	e, _, out := testPhoneEnv(t)
	lock, _ := e.store.Lock(context.Background())
	lock.Update(func(f *phone.File) error {
		f.Phones = []phone.Record{{Name: "iphone", Node: phNode, State: phone.Paired, Session: strings.Repeat("ab", 32), Added: time.Now().UTC().Truncate(time.Second)}}
		return nil
	})
	lock.Unlock()
	phoneDaemon(t, e, control.Handler{PhonesReload: func(uint64, string) error { return nil }, PhoneReset: func(string) error { return nil }})
	if err := e.reset("iphone"); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, w := range []string{"next time iphone opens pneu", "stays signed in", "pneu phone remove iphone", "restarts first"} {
		if !strings.Contains(s, w) {
			t.Fatalf("missing %q:\n%s", w, s)
		}
	}
}

// T7: a lookup that fails or times out is no restart: it is asked again,
// and one that stays unanswered says so in its own words.
func TestPhoneAddInconclusive(t *testing.T) {
	run := func(t *testing.T, id func(n int) (string, error)) (error, string) {
		e, _, out := testPhoneEnv(t, "1", "482913")
		lock, _ := e.store.Lock(context.Background())
		lock.Update(func(f *phone.File) error {
			f.Consent = &phone.Consent{Domain: phDomain, At: time.Now().UTC().Truncate(time.Second)}
			return nil
		})
		lock.Unlock()
		var asks atomic.Int32
		e.daemonID = func() (string, error) { return id(int(asks.Add(1))) }
		phoneDaemon(t, e, control.Handler{
			PhonesReload: func(uint64, string) error { return nil },
			PhoneState:   listeningOn(phDomain),
			PhoneConfirm: func(string, string) (control.Confirmed, error) {
				return control.Confirmed{Session: strings.Repeat("ab", 32)}, nil
			},
		})
		err := e.add(context.Background(), "iphone")
		return err, out.String()
	}
	inst := control.Instance()
	t.Run("a lookup fails, then answers", func(t *testing.T) {
		err, out := run(t, func(n int) (string, error) {
			if n == 2 || n == 3 {
				return "", errors.New("control: timeout")
			}
			return inst, nil
		})
		if err != nil || !strings.Contains(out, "Paired iphone. On the phone, press Continue.") || strings.Contains(out, "restarted") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	t.Run("garbled", func(t *testing.T) {
		err, out := run(t, func(n int) (string, error) {
			if n >= 2 {
				return "not an instance", nil
			}
			return inst, nil
		})
		if !errors.Is(err, errPending) || strings.Contains(out, "restarted") || !strings.Contains(out, "Couldn't confirm") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	t.Run("never answers", func(t *testing.T) {
		err, out := run(t, func(n int) (string, error) {
			if n >= 2 {
				return "", errors.New("control: timeout")
			}
			return inst, nil
		})
		if !errors.Is(err, errPending) || strings.Contains(out, "restarted") || !strings.Contains(out, "Press Continue on the phone; if it says the pairing is gone") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
}

// U5: pneu restarted while the user chose the phone. The new daemon took
// the code and confirmed the number, so it holds the token: add finishes
// against the confirming instance, not one sampled before the choice.
func TestPhoneAddRestartBeforeConfirm(t *testing.T) {
	e, _, out := testPhoneEnv(t, "1", "482913")
	lock, _ := e.store.Lock(context.Background())
	lock.Update(func(f *phone.File) error {
		f.Consent = &phone.Consent{Domain: phDomain, At: time.Now().UTC().Truncate(time.Second)}
		return nil
	})
	lock.Unlock()
	var confirmed atomic.Bool
	e.daemonID = func() (string, error) {
		if !confirmed.Load() {
			return "aaaaaaaaaaaaaaaa", nil // the daemon before the restart
		}
		return control.Instance(), nil
	}
	phoneDaemon(t, e, control.Handler{
		PhonesReload: func(uint64, string) error { return nil },
		PhoneState:   listeningOn(phDomain),
		PhoneConfirm: func(string, string) (control.Confirmed, error) {
			confirmed.Store(true)
			return control.Confirmed{Session: strings.Repeat("ab", 32)}, nil
		},
	})
	if err := e.add(context.Background(), "iphone"); err != nil || !strings.Contains(out.String(), "Paired iphone. On the phone, press Continue.") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// consentedEnv is testPhoneEnv with the name consented in phones.json.
func consentedEnv(t *testing.T, input ...string) (*phoneEnv, *bytes.Buffer) {
	t.Helper()
	e, _, out := testPhoneEnv(t, input...)
	lock, err := e.store.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Update(func(f *phone.File) error {
		f.Consent = &phone.Consent{Domain: phDomain, At: time.Now().UTC().Truncate(time.Second)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lock.Unlock()
	return e, out
}

// V2: the daemon took the paired record but a wake dropped the token its
// Continue hands over: add says the pairing was interrupted, never
// "Paired". A pairing interrupted for another phone isn't this one's.
func TestPhoneAddInterrupted(t *testing.T) {
	for _, tc := range []struct {
		names []string
		want  string
	}{
		{[]string{"iphone"}, "The pairing was interrupted (pneu's machine slept), so the phone's Continue can't finish it. Run pneu phone remove iphone, then pneu phone add iphone again."},
		{[]string{"ipad"}, "Paired iphone. On the phone, press Continue."},
	} {
		e, out := consentedEnv(t, "1", "482913")
		var confirmed atomic.Bool
		phoneDaemon(t, e, control.Handler{
			PhonesReload: func(uint64, string) error {
				if confirmed.Load() {
					return &control.InterruptedError{Names: tc.names}
				}
				return nil
			},
			PhoneState: listeningOn(phDomain),
			PhoneConfirm: func(string, string) (control.Confirmed, error) {
				confirmed.Store(true)
				return control.Confirmed{Session: strings.Repeat("ab", 32)}, nil
			},
		})
		err := e.add(context.Background(), "iphone")
		if !strings.Contains(out.String(), tc.want) || (err == nil) != (tc.names[0] != "iphone") {
			t.Fatalf("%v: %v\n%s", tc.names, err, out)
		}
	}
}

// V5: a daemon whose phone listener failed to start answers the four
// phone commands as phones off, through the control socket, and add and
// apply say so (restart guidance; "no daemon" by the lock).
func TestPhoneFailedStartIsOff(t *testing.T) {
	e, out := consentedEnv(t)
	api := e.api.(*tailscaletest.Fake)
	snap, err := e.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(e.store.Dir, phone.PhonesFile), 0o644); err != nil {
		t.Fatal(err)
	}
	phs := phone.New(phone.Config{API: api, Port: 7321, Store: e.store,
		Handler: func(*phone.Server) http.Handler { return http.NotFoundHandler() }})
	if err := phs.Start(); err == nil {
		t.Fatal("started on an unreadable phones.json")
	}
	t.Cleanup(func() { phs.Close() })
	var h control.Handler
	phoneHandlers(&h, phs)
	phoneDaemon(t, e, h)
	if _, _, err := control.AskPhoneState(e.socket); !errors.Is(err, control.ErrPhonesOff) {
		t.Fatalf("phone-state: %v", err)
	}
	if _, err := control.ConfirmPhone(e.socket, "iphone", "123456"); !errors.Is(err, control.ErrPhonesOff) {
		t.Fatalf("phone-confirm: %v", err)
	}
	if err := control.ResetPhone(e.socket, "iphone"); !errors.Is(err, control.ErrPhonesOff) {
		t.Fatalf("phone-reset: %v", err)
	}
	if err := control.ReloadPhones(e.socket, snap.Generation, snap.Hash); !errors.Is(err, control.ErrPhonesOff) {
		t.Fatalf("phones-reload: %v", err)
	}
	if err := e.add(context.Background(), "iphone"); err == nil || !strings.Contains(err.Error(), "no phone listener") || !strings.Contains(err.Error(), "systemctl --user restart pneu") {
		t.Fatalf("add: %v", err)
	}
	if got := e.apply(snap.Generation, snap.Hash); got != "next-start" || strings.Contains(out.String(), "pending") {
		t.Fatalf("apply: %s\n%s", got, out)
	}
}

// V6: a phone-confirm success this build doesn't read (the shape before
// the instance) ends add with a protocol-mismatch message: no echo of
// the reply, no second prompt.
func TestPhoneConfirmOldShape(t *testing.T) {
	e, out := consentedEnv(t, "1", "482913", "482913")
	if err := os.MkdirAll(filepath.Dir(e.socket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", e.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	const old = "ok 6f6c647368617065" + "6f6c647368617065" + "6f6c647368617065" + "6f6c647368617065"
	var confirms atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(c).ReadString('\n')
			line = strings.TrimSpace(line)
			var reply string
			switch {
			case line == string(control.PhoneStateCmd):
				reply = "ok listening " + phDomain
			case strings.HasPrefix(line, string(control.PhonesReload)+" "):
				reply = "ok " + strings.TrimPrefix(line, string(control.PhonesReload)+" ")
			case strings.HasPrefix(line, string(control.PhoneConfirm)+" "):
				confirms.Add(1)
				reply = old
			}
			io.WriteString(c, reply+"\n")
			c.Close()
		}
	}()
	err = e.add(context.Background(), "iphone")
	if err == nil || !strings.Contains(err.Error(), "another version") || !strings.Contains(err.Error(), "restart") {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(err.Error()+out.String(), "6f6c6473") {
		t.Fatalf("the reply was echoed: %v\n%s", err, out)
	}
	if n := confirms.Load(); n != 1 || strings.Count(out.String(), "Number on the phone: ") != 1 {
		t.Fatalf("asked again: %d confirms\n%s", n, out)
	}
}

// A candidate is listed under the name the tailnet shows for it. iOS
// devices all call themselves "localhost", so two of them were
// indistinguishable by hostname.
func TestNodeLabel(t *testing.T) {
	for _, c := range []struct{ dns, host, want string }{
		{"pocket-phone.example-net.ts.net.", "localhost", "pocket-phone"},
		{"", "laptop", "laptop"},
		{".example-net.ts.net.", "laptop", "laptop"},
		{"", "", "-"},
		{"bad\x1bname.example-net.ts.net.", "x", "badname"},
	} {
		if got := nodeLabel(tailscale.PeerStatus{DNSName: c.dns, HostName: c.host}); got != c.want {
			t.Errorf("nodeLabel(%q, %q) = %q, want %q", c.dns, c.host, got, c.want)
		}
	}
}

// pneu phone confirm: the number asked for until right, or three wrong;
// pneu phone test: the daemon's outcome in words.
// Before the number, confirm says what the daemon says it confirms: a
// first subscription goes straight to the number; one after any earlier
// confirmation in the pairing (still active, or turned off since) takes
// a yes, and says when a no is the answer. The number goes for the
// version described. A stopped daemon is found before anything is asked.
func TestPhoneNotifyConfirmSays(t *testing.T) {
	type sent struct {
		version uint64
		number  string
	}
	run := func(p control.NotifyPending, input ...string) (string, []sent, error) {
		var got []sent
		e, _, out := testPhoneEnv(t, input...)
		phoneDaemon(t, e, control.Handler{
			NotifyPending: func(string) (control.NotifyPending, error) { return p, nil },
			NotifyConfirm: func(name string, version uint64, number string) (int, error) {
				got = append(got, sent{version, number})
				return 0, nil
			},
			PhoneState: listeningOn(phDomain),
		})
		err := e.confirmNotify(context.Background(), "iphone")
		return out.String(), got, err
	}
	out, got, err := run(control.NotifyPending{Version: 5}, "123456")
	if err != nil || !strings.Contains(out, "This confirms iphone's first subscription for notifications.") || strings.Contains(out, "[y/N]") ||
		len(got) != 1 || got[0] != (sent{5, "123456"}) {
		t.Fatalf("first: %v %v\n%s", err, got, out)
	}
	on := time.Date(2026, 3, 4, 12, 0, 0, 0, time.Local)
	for _, active := range []bool{true, false} {
		for _, c := range []struct {
			answer string
			ok     bool
		}{{"n", false}, {"", false}, {"yes", true}, {"y", true}} {
			out, got, err := run(control.NotifyPending{Version: 7, Confirmed: on, Active: active}, c.answer, "123456")
			says := "replacing the one confirmed on 2026-03-04"
			if !active {
				says = "One was confirmed for this pairing on 2026-03-04 and later turned off or dropped."
			}
			if !strings.Contains(out, says) || !strings.Contains(out, "answer no and run pneu phone remove iphone") {
				t.Fatalf("%v %q: %s", active, c.answer, out)
			}
			if (err == nil) != c.ok || (len(got) == 1) != c.ok || c.ok && got[0].version != 7 {
				t.Fatalf("%v %q: %v, sent %v", active, c.answer, err, got)
			}
			if !c.ok && !strings.Contains(err.Error(), "pneu phone remove iphone") {
				t.Fatalf("%q: %v", c.answer, err)
			}
		}
	}
	// Nothing waiting: no number asked for.
	if _, got, err := run(control.NotifyPending{}, "123456"); err == nil || !strings.Contains(err.Error(), "no notification number is waiting") || len(got) != 0 {
		t.Fatalf("%v %v", err, got)
	}
	// No daemon: refused before anything is asked.
	e, _, buf := testPhoneEnv(t, "y", "123456")
	if err := e.confirmNotify(context.Background(), "iphone"); err == nil || !strings.Contains(err.Error(), "pneu isn't running") || strings.Contains(buf.String(), "Number in") || strings.Contains(buf.String(), "[y/N]") {
		t.Fatalf("%v\n%s", err, buf)
	}
}

func TestPhoneNotifyConfirmAndTest(t *testing.T) {
	e, _, out := testPhoneEnv(t, "12 34 56", "abc", "000000", "654321")
	var got []string
	phoneDaemon(t, e, control.Handler{
		NotifyPending: func(string) (control.NotifyPending, error) { return control.NotifyPending{Version: 1}, nil },
		NotifyConfirm: func(name string, version uint64, number string) (int, error) {
			got = append(got, name+" "+number)
			if number == "654321" {
				return 0, nil
			}
			return 2, control.ErrWrongNumber
		},
		NotifyTest: func(name string) error {
			if name == "ipad" {
				return errors.New("ipad has no active subscription: turn notifications on in the app")
			}
			return nil
		},
		PhoneState: listeningOn(phDomain),
	})
	if err := e.confirmNotify(context.Background(), "iphone"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Join(got, ",") != "iphone 123456,iphone 000000,iphone 654321" {
		t.Fatalf("sent %q", got)
	}
	if !strings.Contains(out.String(), "Six digits") || !strings.Contains(out.String(), "2 more tries") || !strings.Contains(out.String(), "confirmed:") {
		t.Fatalf("%s", out)
	}
	out.Reset()
	if err := e.testNotify("iphone"); err != nil || !strings.Contains(out.String(), "sent: the push service accepted it") {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := e.testNotify("ipad"); err == nil || !strings.Contains(err.Error(), "not sent: ipad has no active subscription") {
		t.Fatalf("%v", err)
	}
	for _, bad := range []string{"Bad Name", "../x"} {
		if err := e.testNotify(bad); err == nil {
			t.Errorf("%q", bad)
		}
		if err := e.confirmNotify(context.Background(), bad); err == nil {
			t.Errorf("%q", bad)
		}
	}

	e2, _, _ := testPhoneEnv(t, "000000")
	phoneDaemon(t, e2, control.Handler{
		NotifyPending: func(string) (control.NotifyPending, error) { return control.NotifyPending{Version: 1}, nil },
		NotifyConfirm: func(string, uint64, string) (int, error) { return 0, control.ErrWrongNumber }, PhoneState: listeningOn(phDomain)})
	if err := e2.confirmNotify(context.Background(), "iphone"); err == nil || !strings.Contains(err.Error(), "three wrong numbers") {
		t.Fatalf("%v", err)
	}
	eu, _, _ := testPhoneEnv(t, "123456")
	phoneDaemon(t, eu, control.Handler{
		NotifyPending: func(string) (control.NotifyPending, error) { return control.NotifyPending{Version: 7}, nil },
		NotifyConfirm: func(string, uint64, string) (int, error) { return 0, control.ErrOutcomeUnknown }, PhoneState: listeningOn(phDomain)})
	if err := eu.confirmNotify(context.Background(), "iphone"); err == nil || !strings.Contains(err.Error(), "the number for version 7 may or may not have been taken") ||
		!strings.Contains(err.Error(), "pneu phone list shows iphone on version 7 if it was") || strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("unknown: %v", err)
	}
	e3, _, _ := testPhoneEnv(t, "000000")
	if err := e3.confirmNotify(context.Background(), "iphone"); err == nil {
		t.Fatal("confirmed with no daemon")
	}
}
