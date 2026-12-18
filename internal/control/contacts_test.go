package control

import (
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// contacts-reload is push-reload's twin: the same shapes, the same
// outcomes, its own off; a client's daemon refuses it.
func TestContactsReload(t *testing.T) {
	calls := make(chan uint64, 10)
	var outcome atomic.Int32
	outcome.Store(int32(ReloadApplied))
	_, path := startServer(t, Handler{ContactsReload: func(gen uint64, hash string) (Reload, error) {
		calls <- gen
		if hash != hashP {
			return 0, errors.New("hash")
		}
		return Reload(outcome.Load()), nil
	}})
	if r, err := ReloadContacts(path, 4, hashP); err != nil || r != ReloadApplied {
		t.Fatal(r, err)
	}
	if <-calls != 4 {
		t.Fatal("handler gen")
	}
	if got := raw(t, path, []byte("contacts-reload 4 "+hashP+"\n")); got != "ok 4\n" {
		t.Fatalf("wire ack %q", got)
	}
	<-calls
	for _, o := range []Reload{ReloadStale, ReloadMismatch} {
		outcome.Store(int32(o))
		if r, err := ReloadContacts(path, 5, hashP); err != nil || r != o {
			t.Fatalf("%v: %v %v", o, r, err)
		}
		<-calls
	}
	outcome.Store(0)
	if _, err := ReloadContacts(path, 5, hashP); err == nil || !strings.Contains(err.Error(), "contacts-reload: no outcome") {
		t.Fatalf("no outcome: %v", err)
	}
	<-calls
	for _, line := range []string{
		"contacts-reload 7",
		"contacts-reload 07 " + hashP,
		"contacts-reload 00 " + hashP,
		"contacts-reload 0 " + hashP[1:],
		"contacts-reload 0",
		"contacts-reload 7 " + strings.ToUpper(hashP),
		"contacts-reload 7 " + hashP + " x",
		"contacts-reload 9007199254740993 " + hashP,
	} {
		if got := raw(t, path, []byte(line+"\n")); got != "error bad contacts-reload\n" {
			t.Errorf("%q: %q", line, got)
		}
	}
	if len(calls) != 0 {
		t.Fatal("handler ran for a malformed line")
	}
	// Generation 0 is a missing contacts.json, which --off still hands
	// over; push-reload never takes it.
	outcome.Store(int32(ReloadApplied))
	if r, err := ReloadContacts(path, 0, hashP); err != nil || r != ReloadApplied || <-calls != 0 {
		t.Fatalf("gen 0: %v %v", r, err)
	}
	if _, err := ReloadPush(path, 0, hashP); err == nil {
		t.Fatal("push-reload sent gen 0")
	}

	// Off: no handler, or a client's daemon (even with one).
	_, off := startServer(t, Handler{PushReload: func(uint64, string) (Reload, error) { return ReloadApplied, nil }})
	if _, err := ReloadContacts(off, 3, hashP); !errors.Is(err, ErrContactsOff) {
		t.Fatalf("off: %v", err)
	}
	var ran atomic.Bool
	_, client := startServer(t, Handler{Client: true, ContactsReload: func(uint64, string) (Reload, error) { ran.Store(true); return ReloadApplied, nil }})
	if _, err := ReloadContacts(client, 3, hashP); !errors.Is(err, ErrContactsOff) || ran.Load() {
		t.Fatalf("client: %v", err)
	}
	if _, err := ReloadContacts(filepath.Join(sockDir(t), "none"), 3, hashP); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("not running: %v", err)
	}
}

// An older daemon answers "error unknown command": the CLI's
// ErrContactsUnknown, for both commands. push-reload's own callers never
// see it.
func TestContactsOlderDaemon(t *testing.T) {
	dir := sockDir(t)
	old := filepath.Join(dir, "old")
	ln, err := net.Listen("unix", old)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			readLine(c)
			io.WriteString(c, unknownCommand+"\n")
			c.Close()
		}
	}()
	if _, err := ReloadContacts(old, 3, hashP); !errors.Is(err, ErrContactsUnknown) || err.Error() != "the running pneu doesn't know contacts; update it" {
		t.Fatalf("reload: %v", err)
	}
	if _, err := AskContactsState(old, "personal"); !errors.Is(err, ErrContactsUnknown) {
		t.Fatalf("state: %v", err)
	}
	if _, err := ReloadPush(old, 3, hashP); err == nil || errors.Is(err, ErrContactsUnknown) {
		t.Fatalf("push-reload: %v", err)
	}
	// The real server answers an unknown command so.
	_, path := startServer(t, Handler{})
	if got := raw(t, path, []byte("contacts-sync\n")); got != unknownCommand+"\n" {
		t.Fatalf("%q", got)
	}
}

func TestContactsState(t *testing.T) {
	asked := make(chan string, 10)
	_, path := startServer(t, Handler{ContactsState: func(account string) ContactsState {
		asked <- account
		switch account {
		case "personal":
			return ContactsState{Generation: 2, State: ContactsStarting}
		case "bad":
			return ContactsState{Generation: 2, State: "asleep"}
		}
		return ContactsState{Generation: 2, State: ContactsOff}
	}})
	c, err := AskContactsState(path, "personal")
	if err != nil || c.Instance != Instance() || c.Generation != 2 || c.State != ContactsStarting {
		t.Fatal(c, err)
	}
	<-asked
	if got := raw(t, path, []byte("contacts-state personal\n")); got != `{"instance":"`+Instance()+`","generation":2,"state":"starting"}`+"\n" {
		t.Fatalf("wire %q", got)
	}
	<-asked
	if c, err := AskContactsState(path, "other"); err != nil || c.State != ContactsOff {
		t.Fatal(c, err)
	}
	<-asked
	if _, err := AskContactsState(path, "bad"); err == nil {
		t.Fatal("an out-of-shape state was sent")
	}
	<-asked
	for _, line := range []string{"contacts-state ", "contacts-state ../x", "contacts-state a b", "contacts-state " + strings.Repeat("a", 33)} {
		if got := raw(t, path, []byte(line+"\n")); got != "error bad contacts-state\n" {
			t.Errorf("%q: %q", line, got)
		}
	}
	if len(asked) != 0 {
		t.Fatalf("handler ran for %q", <-asked)
	}
	_, client := startServer(t, Handler{Client: true, ContactsState: func(string) ContactsState { t.Error("client ran it"); return ContactsState{} }})
	if _, err := AskContactsState(client, "personal"); !errors.Is(err, ErrContactsOff) {
		t.Fatalf("client: %v", err)
	}
}

func TestParseContactsState(t *testing.T) {
	inst := Instance()
	for _, s := range ContactsStates {
		if _, err := ParseContactsState([]byte(`{"instance":"` + inst + `","generation":1,"state":"` + s + `"}`)); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, bad := range []string{
		`{"instance":"` + inst + `","generation":1,"state":"ok","state":"ok"}`,
		`{"instance":"` + inst + `","generation":1,"state":"ok","reason":"x"}`,
		`{"instance":"` + inst + `","generation":1}`,
		`{"instance":"` + inst + `","generation":1,"state":"OK"}`,
		`{"instance":"` + inst + `","generation":1,"state":"delivering"}`,
		`{"instance":"` + inst + `","generation":-1,"state":"ok"}`,
		`{"instance":"` + inst + `","generation":9007199254740993,"state":"ok"}`,
		`{"instance":"xyz","generation":1,"state":"ok"}`,
		`{"instance":"` + inst + `","generation":1,"state":"ok"} {}`,
		`[]`,
	} {
		if _, err := ParseContactsState([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
