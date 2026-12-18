package contacts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/push/state"
)

const client = "123456789-abc.apps.googleusercontent.com"

var granted = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

type fixture struct {
	t     *testing.T
	store state.Store
	mu    sync.Mutex
	got   []uint64 // generations Apply was given
	fail  error
	logs  []string
	h     *Holder
}

func newFixture(t *testing.T) *fixture {
	x := &fixture{t: t, store: state.Store{Dir: state.Dir(filepath.Join(t.TempDir(), "pneu"))}}
	x.h = New(Options{Store: x.store,
		Apply: func(s state.ContactsSnapshot) error {
			x.mu.Lock()
			defer x.mu.Unlock()
			if x.fail != nil {
				return x.fail
			}
			x.got = append(x.got, s.Generation)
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

func (x *fixture) initPush(clientID string) {
	x.t.Helper()
	l := x.lock()
	defer l.Unlock()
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
	// Apply refusing leaves the generation unapplied.
	fourth := x.set(client)
	x.mu.Lock()
	x.fail = errors.New("a worker won't stop")
	x.mu.Unlock()
	if _, err := x.h.Reload(fourth.Generation, fourth.Hash); err == nil {
		t.Fatal("a refused apply acked")
	}
	if st := x.h.State("work"); st.State != control.ContactsStarting || st.Generation != 3 {
		t.Fatalf("%+v", st)
	}
}

// No file is no accounts; a file naming another client than state.json,
// or with no push setup at all, is refused whole, at start and on reload,
// and never logs a grant.
func TestRefusedWhole(t *testing.T) {
	x := newFixture(t)
	x.h.Start()
	if len(x.logs) != 0 || len(x.applied()) != 0 || x.h.State("personal").State != control.ContactsOff {
		t.Fatalf("no files: %v %v", x.logs, x.applied())
	}

	x = newFixture(t)
	x.initPush(client)
	x.set(client, "personal")
	l := x.lock()
	l.Update(func(f *state.File) error { f.Client = "999-other.apps.googleusercontent.com"; return nil })
	l.Unlock()
	x.h.Start()
	if len(x.applied()) != 0 || len(x.logs) != 1 || !strings.Contains(x.logs[0], "another push client") || strings.Contains(x.logs[0], "1//") {
		t.Fatalf("applied %v, logs %q", x.applied(), x.logs)
	}
	if st := x.h.State("personal"); st.State != control.ContactsOff {
		t.Fatalf("%+v", st)
	}
	cur, _ := x.store.LoadContacts()
	if _, err := x.h.Reload(cur.Generation, cur.Hash); err == nil {
		t.Fatal("another client's file applied on reload")
	}

	x = newFixture(t)
	x.initPush(client)
	snap := x.set(client, "personal")
	if err := os.Remove(filepath.Join(x.store.Dir, state.StateFile)); err != nil {
		t.Fatal(err)
	}
	x.h.Start()
	if len(x.applied()) != 0 || len(x.logs) != 1 || !strings.Contains(x.logs[0], "no push setup") {
		t.Fatalf("no state.json: %v %q", x.applied(), x.logs)
	}
	if _, err := x.h.Reload(snap.Generation, snap.Hash); err == nil {
		t.Fatal("applied without push's setup")
	}
}
