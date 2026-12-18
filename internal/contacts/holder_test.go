package contacts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/push/state"
)

const client = "123456789-abc.apps.googleusercontent.com"

var granted = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

type fixture struct {
	t     *testing.T
	store state.Store
	mu    sync.Mutex
	got   []uint64 // generations Apply was given
	sizes []int    // and how many accounts each had
	fail  error
	logs  []string
	h     *Holder
}

func newFixture(t *testing.T) *fixture {
	x := &fixture{t: t, store: state.Store{Dir: state.Dir(filepath.Join(t.TempDir(), "pneu"))}}
	x.h = New(Options{Store: x.store,
		Apply: func(s state.ContactsSnapshot, _ google.Credentials) error {
			x.mu.Lock()
			defer x.mu.Unlock()
			if x.fail != nil {
				return x.fail
			}
			x.got = append(x.got, s.Generation)
			x.sizes = append(x.sizes, len(s.Accounts))
			return nil
		},
		Logf: func(f string, a ...any) {
			x.mu.Lock()
			defer x.mu.Unlock()
			x.logs = append(x.logs, fmt.Sprintf(f, a...))
		}})
	return x
}

func (x *fixture) lock() *state.Locked {
	x.t.Helper()
	l, err := x.store.Lock(context.Background())
	if err != nil {
		x.t.Fatal(err)
	}
	return l
}

// clientJSON is a Desktop client JSON for id in the fixtures' project.
func clientJSON(id, secret string) []byte {
	return []byte(`{"installed":{"client_id":"` + id + `","client_secret":"` + secret + `","project_id":"pneu-push-123"}}`)
}

func (x *fixture) initPush(clientID string) {
	x.t.Helper()
	l := x.lock()
	defer l.Unlock()
	if _, err := l.WriteClient(clientJSON(clientID, "GOCSPX-abc")); err != nil {
		x.t.Fatal(err)
	}
	if _, err := l.Update(func(f *state.File) error {
		f.Project, f.Install, f.Client = "pneu-push-123", "0123456789abcdef", clientID
		f.Owner = state.Owner{Sub: "1", Email: "owner@example.com", Refresh: "1//o", Granted: granted}
		return nil
	}); err != nil {
		x.t.Fatal(err)
	}
}

func (x *fixture) set(clientID string, names ...string) state.ContactsSnapshot {
	x.t.Helper()
	l := x.lock()
	defer l.Unlock()
	snap, err := l.UpdateContacts(clientID, func(c *state.Contacts) error {
		clear(c.Accounts)
		for _, n := range names {
			c.Accounts[n] = state.Contact{State: state.On, Address: n + "@example.com", Sub: "42", Refresh: "1//" + n, Granted: granted}
		}
		return nil
	})
	if err != nil {
		x.t.Fatal(err)
	}
	return snap
}

func (x *fixture) applied() []uint64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	return append([]uint64(nil), x.got...)
}

// Before Start, contacts-reload is refused; Start applies the file; a
// reload applies a later generation, acks a repeat, is stale for an
// earlier one and a mismatch for one that isn't on disk.
func TestReload(t *testing.T) {
	x := newFixture(t)
	x.initPush(client)
	first := x.set(client, "personal")
	if _, err := x.h.Reload(first.Generation, first.Hash); err == nil || !strings.Contains(err.Error(), "starting") {
		t.Fatalf("before start: %v", err)
	}
	if st := x.h.State("personal"); st.State != control.ContactsOff || st.Generation != 0 {
		t.Fatalf("before start: %+v", st)
	}
	x.h.Start()
	if got := x.applied(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("applied %v", got)
	}
	if st := x.h.State("personal"); st.State != control.ContactsStarting || st.Generation != 1 {
		t.Fatalf("%+v", st)
	}
	if st := x.h.State("work"); st.State != control.ContactsOff {
		t.Fatalf("%+v", st)
	}

	second := x.set(client, "personal", "work")
	if r, err := x.h.Reload(second.Generation, second.Hash); err != nil || r != control.ReloadApplied {
		t.Fatal(r, err)
	}
	if r, err := x.h.Reload(second.Generation, second.Hash); err != nil || r != control.ReloadApplied {
		t.Fatal("repeat:", r, err)
	}
	if got := x.applied(); len(got) != 2 || got[1] != 2 {
		t.Fatalf("a repeat applied again: %v", got)
	}
	if a := x.h.Accounts(); len(a) != 2 || a["work"].Address != "work@example.com" {
		t.Fatalf("%v", a)
	}
	if r, err := x.h.Reload(first.Generation, first.Hash); err != nil || r != control.ReloadStale {
		t.Fatal("older:", r, err)
	}
	if r, err := x.h.Reload(3, second.Hash); err != nil || r != control.ReloadMismatch {
		t.Fatal("not on disk:", r, err)
	}
	if r, err := x.h.Reload(second.Generation, strings.Repeat("0", 64)); err != nil || r != control.ReloadMismatch {
		t.Fatal("other hash:", r, err)
	}
	// Off: the entry gone from the next generation.
	third := x.set(client, "work")
	if r, err := x.h.Reload(third.Generation, third.Hash); err != nil || r != control.ReloadApplied {
		t.Fatal(r, err)
	}
	if st := x.h.State("personal"); st.State != control.ContactsOff || st.Generation != 3 {
		t.Fatalf("%+v", st)
	}
	// Apply not finishing is never acked, and the same generation again
	// is applied again, not acked as done, until Apply finishes it.
	fourth := x.set(client)
	x.mu.Lock()
	x.fail = ErrPending
	x.mu.Unlock()
	for range 2 {
		if _, err := x.h.Reload(fourth.Generation, fourth.Hash); !errors.Is(err, ErrPending) {
			t.Fatalf("an unfinished apply: %v", err)
		}
	}
	x.mu.Lock()
	x.fail = nil
	x.mu.Unlock()
	if r, err := x.h.Reload(fourth.Generation, fourth.Hash); err != nil || r != control.ReloadApplied {
		t.Fatal("finished:", r, err)
	}
	if got := x.applied(); got[len(got)-1] != 4 || x.lastSize() != 0 {
		t.Fatalf("not applied again: %v", got)
	}
	if st := x.h.State("work"); st.State != control.ContactsOff || st.Generation != 4 {
		t.Fatalf("%+v", st)
	}
}

func (x *fixture) lastSize() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.sizes) == 0 {
		return -1
	}
	return x.sizes[len(x.sizes)-1]
}

// No file is no accounts, applied all the same (Apply deletes what a
// previous run left); a file naming another client than state.json, or
// with no push setup at all, is refused whole, at start and on reload,
// and never logs a grant. Refused is fail-closed: Apply is given no
// accounts, every account is failing, and a reload is a mismatch.
func TestRefusedWhole(t *testing.T) {
	x := newFixture(t)
	x.h.Start()
	if got := x.applied(); len(x.logs) != 0 || len(got) != 1 || got[0] != 0 || x.lastSize() != 0 || x.h.State("personal").State != control.ContactsOff {
		t.Fatalf("no files: %v %v", x.logs, x.applied())
	}

	x = newFixture(t)
	x.initPush(client)
	x.set(client, "personal")
	l := x.lock()
	l.Update(func(f *state.File) error { f.Client = "999-other.apps.googleusercontent.com"; return nil })
	l.Unlock()
	x.h.Start()
	if got := x.applied(); len(got) != 1 || got[0] != 0 || x.lastSize() != 0 || len(x.logs) != 1 ||
		!strings.Contains(x.logs[0], "another push client") || strings.Contains(x.logs[0], "1//") {
		t.Fatalf("applied %v, logs %q", x.applied(), x.logs)
	}
	for _, name := range []string{"personal", "work"} {
		if st := x.h.State(name); st.State != control.ContactsFailing || st.Generation != 0 {
			t.Fatalf("%s: %+v", name, st)
		}
	}
	cur, _ := x.store.LoadContacts()
	if r, err := x.h.Reload(cur.Generation, cur.Hash); err != nil || r != control.ReloadMismatch || len(x.h.Accounts()) != 0 {
		t.Fatalf("another client's file on reload: %v %v", r, err)
	}
	// The client put back: the same file is used again.
	l = x.lock()
	l.Update(func(f *state.File) error { f.Client = client; return nil })
	l.Unlock()
	if r, err := x.h.Reload(cur.Generation, cur.Hash); err != nil || r != control.ReloadApplied || x.h.State("personal").State != control.ContactsStarting {
		t.Fatalf("client back: %v %v %+v", r, err, x.h.State("personal"))
	}

	x = newFixture(t)
	x.initPush(client)
	snap := x.set(client, "personal")
	if err := os.Remove(filepath.Join(x.store.Dir, state.StateFile)); err != nil {
		t.Fatal(err)
	}
	x.h.Start()
	if len(x.applied()) != 1 || x.lastSize() != 0 || len(x.logs) != 1 || !strings.Contains(x.logs[0], "no push setup") {
		t.Fatalf("no state.json: %v %q", x.applied(), x.logs)
	}
	if r, err := x.h.Reload(snap.Generation, snap.Hash); err != nil || r != control.ReloadMismatch || x.h.State("personal").State != control.ContactsFailing {
		t.Fatalf("applied without push's setup: %v %v", r, err)
	}
}

// A running holder whose file turns unusable drops every account: a
// damaged file (a refresh token where a key was, which the parser would
// have named) is refused on reload, in fixed words, and the accounts
// it ran are given to Apply as gone.
func TestRefusedWhileRunning(t *testing.T) {
	x := newFixture(t)
	x.initPush(client)
	x.set(client, "personal")
	x.h.Start()
	if x.lastSize() != 1 {
		t.Fatalf("start: %v", x.sizes)
	}
	path := filepath.Join(x.store.Dir, state.ContactsFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(b), `"refresh": "1//personal"`, `"1//SECRETTOKEN"`, 1)
	if broken == string(b) {
		t.Fatal("fixture didn't change")
	}
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	if r, err := x.h.Reload(2, state.Hash([]byte(broken))); err != nil || r != control.ReloadMismatch {
		t.Fatalf("damaged: %v %v", r, err)
	}
	if x.lastSize() != 0 || len(x.h.Accounts()) != 0 || x.h.State("personal").State != control.ContactsFailing {
		t.Fatalf("damaged: Apply %v, accounts %v, state %+v", x.sizes, x.h.Accounts(), x.h.State("personal"))
	}
	x.mu.Lock()
	logs := strings.Join(x.logs, "\n")
	x.mu.Unlock()
	if !strings.Contains(logs, "is damaged") || strings.Contains(logs, "SECRETTOKEN") || strings.Contains(logs, "1//") {
		t.Fatalf("logs %q", logs)
	}
}

// A missing file, while the holder runs a generation, is handed over as
// generation 0 with the hash of no bytes, and applied though older: no
// accounts. Another hash for it is a mismatch. A file made again from
// generation 1 is then applied.
func TestMissingWhileRunning(t *testing.T) {
	x := newFixture(t)
	x.initPush(client)
	x.set(client, "personal")
	x.set(client, "personal", "work")
	x.h.Start()
	if err := os.Remove(filepath.Join(x.store.Dir, state.ContactsFile)); err != nil {
		t.Fatal(err)
	}
	if r, err := x.h.Reload(0, strings.Repeat("0", 64)); err != nil || r != control.ReloadMismatch || x.lastSize() != 2 {
		t.Fatalf("other hash: %v %v", r, err)
	}
	if r, err := x.h.Reload(0, state.NoContactsHash); err != nil || r != control.ReloadApplied {
		t.Fatalf("missing: %v %v", r, err)
	}
	if st := x.h.State("work"); x.lastSize() != 0 || st.State != control.ContactsOff || st.Generation != 0 {
		t.Fatalf("missing: Apply %v, %+v", x.sizes, st)
	}
	again := x.set(client, "personal")
	if r, err := x.h.Reload(again.Generation, again.Hash); err != nil || r != control.ReloadApplied || again.Generation != 1 {
		t.Fatalf("made again: %v %v %d", r, err, again.Generation)
	}
}

// Every generation taken, a refused one included, tells OnChange once:
// State may have moved for any account. A refusal is told as failing,
// never first as its empty generation's off.
func TestHolderTells(t *testing.T) {
	x := newFixture(t)
	var states []string
	x.h.o.OnChange = func() { states = append(states, x.h.State("personal").State) }
	x.initPush(client)
	snap := x.set(client, "personal")
	x.h.Start()
	if got, err := x.h.Reload(snap.Generation, snap.Hash); err != nil || got != control.ReloadApplied {
		t.Fatal(got, err)
	}
	if !slices.Equal(states, []string{control.ContactsStarting}) {
		t.Fatalf("start: %q", states) // an ok reload of what's applied takes nothing
	}
	l := x.lock()
	l.Update(func(f *state.File) error { f.Client = "999-other.apps.googleusercontent.com"; return nil })
	l.Unlock()
	if got, err := x.h.Reload(snap.Generation, snap.Hash); err != nil || got != control.ReloadMismatch {
		t.Fatal(got, err)
	}
	if !slices.Equal(states, []string{control.ContactsStarting, control.ContactsFailing}) {
		t.Fatalf("refused: %q", states)
	}
}
