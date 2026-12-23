package push

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/google/googletest"
	"github.com/jmckible/pneu/internal/push/state"
	"github.com/jmckible/pneu/internal/remote"
)

const (
	install = "0123456789abcdef"
	// lockRetry is LockRetry here: that wait is on the real clock.
	lockRetry = 10 * time.Millisecond
)

// testClock is the manager's clock in tests: Now is the fake's wall clock
// (which Google's fake reads too); After runs on a separate monotonic
// clock. advance moves both; suspend moves only the wall, as a sleep
// does to Go's timers.
type testClock struct {
	wall, mono *googletest.Clock
}

func (c testClock) Now() time.Time                         { return c.wall.Now() }
func (c testClock) After(d time.Duration) <-chan time.Time { return c.mono.After(d) }

// nudger records nudges.
type nudger struct {
	mu      sync.Mutex
	n       map[string]int
	unknown map[string]bool
}

func (n *nudger) Nudge(account string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.unknown[account] {
		return fmt.Errorf("unknown account %q", account)
	}
	n.n[account]++
	return nil
}

func (n *nudger) count(account string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.n[account]
}

type env struct {
	t      *testing.T
	f      *googletest.Fake
	api    *google.API
	clock  testClock
	store  state.Store
	nudges *nudger
	owner  googletest.User
	ownerR string            // the owner's refresh token
	mbx    map[string]string // account -> its mailbox's refresh token
	addr   map[string]string // account -> address
	settle time.Duration     // Options.Settle

	mu      sync.Mutex
	armed   map[loop]armed    // each loop's last wait
	calls   map[google.Op]int // calls the manager has had back
	logs    []string
	changes []string

	m *Manager
}

// newEnv provisions the push project in a fake Google: the owner, and
// for each account a mailbox, its topic (publisher granted) and its
// subscription; then writes client.json and state.json with every
// account on. The manager isn't started.
func newEnv(t *testing.T, accounts ...string) *env {
	t.Helper()
	f := googletest.New(t)
	// A pull with nothing to deliver is held for as long as the test
	// runs: only a message, a wake or a stop ends it.
	f.PullHold = time.Hour
	e := &env{t: t, f: f, clock: testClock{wall: f.Clock, mono: googletest.NewClock(googletest.Epoch)},
		store:  state.Store{Dir: state.Dir(filepath.Join(t.TempDir(), "pneu"))},
		nudges: &nudger{n: map[string]int{}, unknown: map[string]bool{}},
		mbx:    map[string]string{}, addr: map[string]string{}, settle: 15 * time.Second, armed: map[loop]armed{}, calls: map[google.Op]int{}}
	e.api = f.NewAPI(google.Options{PullTimeout: 2 * f.PullHold, Timeout: 5 * time.Second})
	e.owner = f.AddUser("owner@example.com")
	ownerTok := e.consent(google.Owner, e.owner.Email)
	e.ownerR = ownerTok.Refresh
	ctx := context.Background()
	for _, a := range accounts {
		addr := a + "@example.com"
		f.AddUser(addr)
		e.addr[a] = addr
		e.mbx[a] = e.consent(google.Mailbox, addr).Refresh
		res, _ := google.Resource(a)
		if _, err := e.api.EnsureTopic(ctx, ownerTok.Access, f.Project, res); err != nil {
			t.Fatal(err)
		}
		if _, err := e.api.GrantPublisher(ctx, ownerTok.Access, f.Project, res); err != nil {
			t.Fatal(err)
		}
		if _, err := e.api.EnsureSubscription(ctx, ownerTok.Access, f.Project, res, res, install); err != nil {
			t.Fatal(err)
		}
	}
	l, err := e.store.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client := fmt.Sprintf(`{"installed":{"client_id":%q,"client_secret":%q,"project_id":%q,"redirect_uris":["http://localhost"]}}`,
		f.ClientID, f.Secret, f.Project)
	if _, err := l.WriteClient([]byte(client)); err != nil {
		t.Fatal(err)
	}
	l.Unlock()
	e.commit(func(sf *state.File) {
		sf.Project, sf.Install, sf.Client = f.Project, install, f.ClientID
		sf.Owner = state.Owner{Sub: e.owner.Sub, Email: e.owner.Email, Refresh: e.ownerR, Granted: googletest.Epoch}
		sf.Accounts = map[string]state.Account{}
		for _, a := range accounts {
			sf.Accounts[a] = state.Account{State: state.On, Address: e.addr[a], Refresh: e.mbx[a], Granted: googletest.Epoch}
		}
	})
	t.Cleanup(e.checkLogs)
	return e
}

func (e *env) consent(kind google.Kind, email string) google.Token {
	e.t.Helper()
	c, err := google.NewConsent(e.f.Credentials(), kind, email)
	if err != nil {
		e.t.Fatal(err)
	}
	raw, err := e.f.Approve(c.URL(), email)
	if err != nil {
		e.t.Fatal(err)
	}
	q, err := remote.ParseCallback(raw)
	if err != nil {
		e.t.Fatal(err)
	}
	code, err := c.Callback(q)
	if err != nil {
		e.t.Fatal(err)
	}
	tok, err := e.api.Exchange(context.Background(), c, code)
	if err != nil {
		e.t.Fatal(err)
	}
	return tok
}

// commit writes the next generation of state.json, as the CLI does.
func (e *env) commit(modify func(*state.File)) state.Snapshot {
	e.t.Helper()
	l, err := e.store.Lock(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	defer l.Unlock()
	snap, err := l.Update(func(f *state.File) error { modify(f); return nil })
	if err != nil {
		e.t.Fatal(err)
	}
	return snap
}

// start makes and starts the manager and waits for it to be ready.
func (e *env) start() *Manager {
	e.t.Helper()
	e.m = e.newManager()
	e.m.Start()
	e.t.Cleanup(e.m.Stop)
	e.eventually("ready", func() bool {
		e.m.mu.Lock()
		defer e.m.mu.Unlock()
		return e.m.ready
	})
	return e.m
}

func (e *env) newManager() *Manager {
	m := New(Options{Store: e.store, API: e.api, Engine: e.nudges, Clock: e.clock, Settle: e.settle, LockRetry: lockRetry,
		OnChange: func(a string) {
			e.mu.Lock()
			e.changes = append(e.changes, a)
			e.mu.Unlock()
		},
		Logf: func(format string, args ...any) {
			e.mu.Lock()
			e.logs = append(e.logs, fmt.Sprintf(format, args...))
			e.mu.Unlock()
		}})
	m.testArmed = func(a armed) {
		e.mu.Lock()
		e.armed[a.loop] = a
		e.mu.Unlock()
	}
	m.testAfter = func(op google.Op) {
		e.mu.Lock()
		e.calls[op]++
		e.mu.Unlock()
	}
	return m
}

// reload is the CLI's push-reload of snap.
func (e *env) reload(snap state.Snapshot) control.Reload {
	e.t.Helper()
	r, err := e.m.Reload(snap.Generation, snap.Hash)
	if err != nil {
		e.t.Fatalf("reload %d: %v", snap.Generation, err)
	}
	return r
}

// waiting is the wait l's loop is in now: armed in this epoch and not yet
// fired. at is when it fires, on the monotonic clock.
func (e *env) waiting(l loop) (a armed, at time.Time, ok bool) {
	e.mu.Lock()
	a, ok = e.armed[l]
	e.mu.Unlock()
	if !ok || a.ep != e.m.epochNow() {
		return a, at, false
	}
	at, ok = e.clock.mono.Pending(a.c)
	return a, at, ok
}

// due is how long account's loop n still has to wait.
func (e *env) due(account string, n int) time.Duration {
	e.t.Helper()
	_, at, ok := e.waiting(loop{e.worker(account), n})
	if !ok {
		e.t.Fatalf("%s: loop %d isn't waiting on the clock", account, n)
	}
	return at.Sub(e.clock.mono.Now())
}

func (e *env) worker(account string) *worker {
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	return e.m.workers[account]
}

// busy names something a running worker is still doing, "" for nothing:
// each watch loop is waiting on the clock, and each pull loop on the
// clock or on a pull Google holds. Then only the test (the clock, a
// message, a wake, a reload) can make anything happen, and every answer
// so far has been acted on.
func (e *env) busy() string {
	e.m.mu.Lock()
	ready, ws := e.m.ready, slices.Collect(maps.Values(e.m.workers))
	e.m.mu.Unlock()
	if !ready {
		return "the manager is starting"
	}
	for _, w := range ws {
		if w.ctx.Err() != nil {
			continue
		}
		if _, _, ok := e.waiting(loop{w, 0}); !ok {
			return w.name + "'s watch loop is at work"
		}
		waiting := 0
		for n := 1; n <= Pulls; n++ {
			if _, _, ok := e.waiting(loop{w, n}); ok {
				waiting++
			}
		}
		if held := e.f.Holding(w.res); waiting+held != Pulls {
			return fmt.Sprintf("%s's pull loops are at work (%d waiting, %d held)", w.name, waiting, held)
		}
	}
	return ""
}

// idle waits (real time) until no running worker is busy.
func (e *env) idle() {
	e.t.Helper()
	why := ""
	if !within(func() bool { why = e.busy(); return why == "" }) {
		e.t.Fatalf("never idle: %s", why)
	}
}

// settling waits until every loop of every running worker is waiting out
// the last wake's settle: each has seen the wake and is done with
// whatever it had in flight, and Google with the pulls it held.
func (e *env) settling() {
	e.t.Helper()
	e.eventually("every loop waiting out the settle", func() bool {
		e.m.mu.Lock()
		ws := slices.Collect(maps.Values(e.m.workers))
		e.m.mu.Unlock()
		for _, w := range ws {
			if w.ctx.Err() != nil {
				continue
			}
			for n := range Pulls + 1 {
				if a, _, ok := e.waiting(loop{w, n}); !ok || !a.settle {
					return false
				}
			}
			if e.f.Holding(w.res) != 0 {
				return false
			}
		}
		return true
	})
}

// joined waits for w's loops to have returned: none can act again.
func (e *env) joined(w *worker) {
	e.t.Helper()
	done := make(chan struct{})
	go func() { w.wg.Wait(); close(done) }()
	e.eventually(w.name+"'s loops returned", func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
}

// advance moves both clocks by d in steps, each taken only once the
// workers are idle, and returns with them idle again: whatever d made
// due has been done, and what hasn't been done wasn't due.
func (e *env) advance(d, step time.Duration) {
	e.t.Helper()
	e.idle()
	for d > 0 {
		s := min(step, d)
		e.clock.wall.Advance(s)
		e.clock.mono.Advance(s)
		d -= s
		e.idle()
	}
}

// within polls cond in real time, up to the ceiling on any one wait.
func within(cond func() bool) bool {
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
	return true
}

// eventually waits (real time) for cond, for what needs no fake time.
func (e *env) eventually(what string, cond func() bool) {
	e.t.Helper()
	if !within(cond) {
		e.t.Fatalf("timed out waiting for %s", what)
	}
}

// until is pump in one-second steps, for waits the clock may move
// through: an empty pull re-pulls only as fake seconds pass.
func (e *env) until(what string, cond func() bool) {
	e.t.Helper()
	e.pump(what, time.Second, 10*time.Minute, cond)
}

// pump advances both clocks by step until cond, giving up after limit of
// fake time. A step is taken only when the workers are idle and cond is
// still false, so the clock never outruns them: they read Now and then
// arm After, and a step between the two would arm it a step late.
func (e *env) pump(what string, step, limit time.Duration, cond func() bool) {
	e.t.Helper()
	for moved := time.Duration(0); ; moved += step {
		met, why := false, ""
		ok := within(func() bool {
			why = e.busy() // before cond: idle and then unmet needs time
			met = cond()
			return met || why == ""
		})
		switch {
		case met:
			return
		case !ok:
			e.t.Fatalf("timed out waiting for %s (fake time %v): %s", what, moved, why)
		case moved > limit:
			e.t.Fatalf("no %s in %v of fake time", what, moved)
		}
		e.clock.wall.Advance(step)
		e.clock.mono.Advance(step)
	}
}

func (e *env) state(account string) control.PushState { return e.m.State(account) }

func (e *env) is(account, st, reason string) func() bool {
	return func() bool {
		p := e.state(account)
		return p.State == st && p.Reason == reason
	}
}

// watched reports whether account's worker has recorded a renewal. The
// fake holds the watch, and publishes its message, before the worker has
// the answer, so a pull can deliver that message first: delivering
// doesn't imply watched.
func (e *env) watched(account string) bool {
	w := e.worker(account)
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.f.watched
}

// refreshes counts token refreshes made with the refresh token tok.
func (e *env) refreshes(tok string) int {
	n := 0
	for _, r := range e.f.Requests() {
		if r.Op == google.OpRefresh && strings.Contains(string(r.Body), "refresh_token="+url.QueryEscape(tok)) {
			n++
		}
	}
	return n
}

// subCalls counts requests of op on account's subscription.
func (e *env) subCalls(op google.Op, account string) int {
	res, _ := google.Resource(account)
	n := 0
	for _, r := range e.f.Requests() {
		if r.Op == op && strings.Contains(r.Path, "/subscriptions/"+res+":") {
			n++
		}
	}
	return n
}

// returned counts the calls the manager has had back, of ops or of any.
// Unlike the fake's log it is exact once a worker is joined: a request
// cut short by the stop can still reach the fake after it.
func (e *env) returned(ops ...google.Op) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for op, c := range e.calls {
		if len(ops) == 0 || slices.Contains(ops, op) {
			n += c
		}
	}
	return n
}

// watchCalls counts users.watch calls by account's mailbox: each one's
// token belongs to it, which the request log shows only by topic.
func (e *env) watchCalls(account string) int {
	res, _ := google.Resource(account)
	n := 0
	for _, r := range e.f.Requests() {
		if r.Op == google.OpWatch && strings.Contains(string(r.Body), "/topics/"+res+`"`) {
			n++
		}
	}
	return n
}

func (e *env) logged() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.logs)
}

func (e *env) changed(account string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, a := range e.changes {
		if a == account {
			n++
		}
	}
	return n
}

// checkLogs holds every line logged to the closed vocabulary: an
// account, an operation and a code, never anything Google wrote.
func (e *env) checkLogs() {
	for _, l := range e.logged() {
		for _, bad := range []string{"Google's words", "Error sending", "PERMISSION_DENIED", "ya29.", "1//", "ack-", "Bad Request", "{"} {
			if strings.Contains(l, bad) {
				e.t.Errorf("log line carries Google's text (%q): %s", bad, l)
			}
		}
		if !strings.HasPrefix(l, "push") {
			e.t.Errorf("log line: %s", l)
		}
	}
}

// pushGoroutines lists goroutines running this package's code.
func pushGoroutines() []string {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "internal/push.(") && !strings.Contains(g, "_test.go") {
			out = append(out, g)
		}
	}
	return out
}
