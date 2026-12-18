package main

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/push/state"
	"github.com/jmckible/pneu/internal/remote"
)

func (pt *pushTest) contacts() state.ContactsSnapshot {
	pt.t.Helper()
	c, err := pt.e.store.LoadContacts()
	if err != nil {
		pt.t.Fatal(err)
	}
	return c
}

// On: a contacts consent as the configured address, its sub stored, the
// commit, the daemon's ack and the revocation caveat. Again: the stored
// grant, proven by a refresh, with no consent; --reconsent asks anyway.
// Off: the entry removed, acked, the caveat.
func TestContactsOnAndOff(t *testing.T) {
	pt := newPushTest(t)
	d := startStubDaemon(t, pt.e)
	pt.firstInit()
	before := pt.consents()
	pt.out.Reset()
	if err := pt.e.contactsOn("personal", false); err != nil {
		t.Fatalf("on: %v\n%s", err, pt.out.String())
	}
	c := pt.contacts()
	a := c.Accounts["personal"]
	if c.Generation != 1 || c.Client != pt.f.ClientID || a.State != state.On || a.Address != mailAddr ||
		!google.ValidSub(a.Sub) || !google.ValidRefresh(a.Refresh) || pt.consents() != before+1 {
		t.Fatalf("after on: %+v %+v, consents %d", c.Contacts, a, pt.consents()-before)
	}
	if st := d.contacts.State("personal"); st.Generation != 1 || st.State != control.ContactsStarting {
		t.Fatalf("daemon: %+v", st)
	}
	for _, want := range []string{
		"Sign in as me@example.com and allow pneu to read its contacts",
		"committed: personal's contacts are on (generation 1)",
		"pneu never revokes a grant",
		"removing it there ends me@example.com's instant mail and contacts together",
		"Contacts are on for personal; the running pneu has them.",
	} {
		if !strings.Contains(pt.out.String(), want) {
			t.Errorf("no %q in\n%s", want, pt.out.String())
		}
	}
	if strings.Contains(pt.out.String(), "also the push owner") {
		t.Error("the owner caveat for an account that isn't the owner")
	}
	if st := pt.load(); st.Generation != 1 || len(st.Accounts) != 0 {
		t.Fatalf("state.json touched: %+v", st.File)
	}
	pt.noGoogleText()

	// Again: the stored grant works.
	pt.out.Reset()
	refreshes := pt.f.Calls(google.OpRefresh)
	if err := pt.e.contactsOn("personal", false); err != nil {
		t.Fatalf("again: %v\n%s", err, pt.out.String())
	}
	if pt.consents() != before+1 || pt.f.Calls(google.OpRefresh) != refreshes+1 || pt.contacts().Accounts["personal"] != a {
		t.Fatalf("again: consents %d, refreshes %d, entry %+v", pt.consents()-before, pt.f.Calls(google.OpRefresh)-refreshes, pt.contacts().Accounts["personal"])
	}
	if !strings.Contains(pt.out.String(), "the stored contacts grant works; --reconsent asks again") {
		t.Errorf("again:\n%s", pt.out.String())
	}
	// --reconsent: a new grant.
	if err := pt.e.contactsOn("personal", true); err != nil || pt.consents() != before+2 || pt.contacts().Accounts["personal"].Refresh == a.Refresh {
		t.Fatalf("reconsent: %v, consents %d", err, pt.consents()-before)
	}

	// Off.
	pt.out.Reset()
	if err := pt.e.contactsOff("personal"); err != nil {
		t.Fatalf("off: %v\n%s", err, pt.out.String())
	}
	if c := pt.contacts(); len(c.Accounts) != 0 || c.Generation != 4 {
		t.Fatalf("after off: %+v", c.Contacts)
	}
	if st := d.contacts.State("personal"); st.Generation != 4 || st.State != control.ContactsOff {
		t.Fatalf("daemon: %+v", st)
	}
	for _, want := range []string{"Contacts are off for personal; the running pneu has dropped them.", "https://myaccount.google.com/permissions"} {
		if !strings.Contains(pt.out.String(), want) {
			t.Errorf("no %q in\n%s", want, pt.out.String())
		}
	}
	pt.noGoogleText()
	// The account's push is untouched throughout.
	if len(pt.load().Accounts) != 0 {
		t.Fatal("push state changed")
	}
	select {
	case err := <-pt.errs:
		t.Fatal(err)
	default:
	}
}

// A grant that no longer works asks again by itself; the account chosen
// at the consent must be the configured one; push init comes first.
func TestContactsConsentRules(t *testing.T) {
	pt := newPushTest(t)
	if err := pt.e.contactsOn("personal", false); err == nil || !strings.Contains(err.Error(), "push isn't set up here: run pneu push init") {
		t.Fatalf("before push init: %v", err)
	}
	if _, err := os.Stat(filepath.Join(pt.e.store.Dir, state.ContactsFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("contacts.json written before push init")
	}
	pt.firstInit()
	if err := pt.e.contactsOn("nobody", false); err == nil || !strings.Contains(err.Error(), `no account "nobody"`) {
		t.Fatalf("unknown account: %v", err)
	}
	// Signed in as someone else: refused, nothing committed.
	pt.signInAs(ownerAddr)
	err := pt.e.contactsOn("personal", false)
	if err == nil || !strings.Contains(err.Error(), "the Google account chosen at the consent isn't me@example.com") {
		t.Fatalf("wrong account: %v", err)
	}
	if pt.contacts().Generation != 0 {
		t.Fatal("committed a grant for the wrong account")
	}
	pt.signInAs(mailAddr)
	if err := pt.e.contactsOn("personal", false); err != nil {
		t.Fatal(err)
	}
	first := pt.contacts().Accounts["personal"]
	// Revoked at Google: the refresh fails, a consent follows.
	pt.f.Revoke(mailAddr)
	n := pt.consents()
	pt.out.Reset()
	if err := pt.e.contactsOn("personal", false); err != nil {
		t.Fatalf("revoked: %v\n%s", err, pt.out.String())
	}
	if pt.consents() != n+1 || !strings.Contains(pt.out.String(), "the stored contacts grant no longer works; asking again") ||
		pt.contacts().Accounts["personal"].Refresh == first.Refresh {
		t.Fatalf("revoked: consents %d\n%s", pt.consents()-n, pt.out.String())
	}
	// A refresh failing otherwise stops with pneu's words.
	pt.f.FailCode(google.OpRefresh, google.CodePermission, 1)
	if err := pt.e.contactsOn("personal", false); err == nil || !strings.Contains(err.Error(), "refreshing the stored grant failed: Google refused the push OAuth client") {
		t.Fatalf("refresh refused: %v", err)
	}
	pt.noGoogleText()
}

// With no daemon (the CLI takes daemon.lock), on and off say it applies
// at the next start, and let daemon.lock go.
func TestContactsNoDaemon(t *testing.T) {
	pt := newPushTest(t)
	pt.firstInit()
	if err := pt.e.contactsOn("personal", false); err != nil || !strings.Contains(pt.out.String(), "pneu isn't running; it reads personal's contacts when it starts.") {
		t.Fatalf("on: %v\n%s", err, pt.out.String())
	}
	held := make(chan bool, 1)
	pt.e.out = sayHook{termPush: pt.e.out.(termPush), hook: func(line string) {
		if strings.Contains(line, "pneu isn't running") {
			running, _ := pt.e.store.DaemonRunning()
			held <- running
		}
	}}
	if err := pt.e.contactsOff("personal"); err != nil || !strings.Contains(pt.out.String(), "pneu isn't running; it applies this when it starts.") {
		t.Fatalf("off: %v\n%s", err, pt.out.String())
	}
	if !<-held {
		t.Error("daemon.lock wasn't held while acting as no daemon")
	}
	if running, _ := pt.e.store.DaemonRunning(); running {
		t.Error("daemon.lock still held")
	}
	if len(pt.contacts().Accounts) != 0 {
		t.Fatal("not removed")
	}
	// A daemon started now reads the latest generation.
	d := startStubDaemon(t, pt.e)
	if st := d.contacts.State("personal"); st.State != control.ContactsOff || st.Generation != 2 {
		t.Fatalf("%+v", st)
	}
	// Never on anywhere: already off, nothing written.
	empty := newPushTest(t)
	empty.firstInit()
	if err := empty.e.contactsOff("personal"); err != nil || !strings.Contains(empty.out.String(), "Contacts are already off for personal.") {
		t.Fatalf("never on: %v", err)
	}
	if empty.contacts().Generation != 0 {
		t.Fatal("wrote a file for nothing")
	}
}

// No ack is pending, never done: --off has removed the entry, says the
// daemon applies it when it next answers or starts, and a rerun hands
// the same generation over again.
func TestContactsOffNoAck(t *testing.T) {
	pt := newPushTest(t)
	pt.firstInit()
	if err := pt.e.contactsOn("personal", false); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(pt.e.socket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", pt.e.socket)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Read(make([]byte, 256))
			c.Close()
		}
	}()
	dl, err := pt.e.store.TryDaemonLock()
	if err != nil {
		t.Fatal(err)
	}
	err = pt.e.contactsOff("personal")
	if err == nil || !strings.Contains(err.Error(), "no acknowledgment from it): pending: the daemon applies it when it next answers or starts") ||
		strings.Contains(pt.out.String(), "Contacts are off for personal;") {
		t.Fatalf("no ack: %v\n%s", err, pt.out.String())
	}
	if len(pt.contacts().Accounts) != 0 {
		t.Fatal("the entry stays when the ack doesn't come")
	}
	gen := pt.contacts().Generation
	// Its lock held, no socket: pending too.
	ln.Close()
	os.Remove(pt.e.socket)
	err = pt.e.contactsOff("personal")
	if err == nil || !strings.Contains(err.Error(), "its push sync holds its lock, but its control socket didn't take the reload") {
		t.Fatalf("lock held, no socket: %v", err)
	}
	dl.Unlock()
	// The daemon back: the rerun hands the same generation over.
	d := startStubDaemon(t, pt.e)
	pt.out.Reset()
	if err := pt.e.contactsOff("personal"); err != nil || !strings.Contains(pt.out.String(), "Contacts are off for personal; the running pneu has dropped them.") {
		t.Fatalf("rerun: %v\n%s", err, pt.out.String())
	}
	if pt.contacts().Generation != gen || d.contacts.State("personal").Generation != gen {
		t.Fatal("the rerun wrote again, or wasn't applied")
	}
}

// A pneu older than contacts refuses contacts-reload as unknown: told to
// update, never "done".
func TestContactsOlderDaemon(t *testing.T) {
	pt := newPushTest(t)
	pt.firstInit()
	if err := os.MkdirAll(filepath.Dir(pt.e.socket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", pt.e.socket)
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
			c.Read(make([]byte, 256))
			io.WriteString(c, "error unknown command\n")
			c.Close()
		}
	}()
	dl, err := pt.e.store.TryDaemonLock()
	if err != nil {
		t.Fatal(err)
	}
	defer dl.Unlock()
	err = pt.e.contactsOn("personal", false)
	if err == nil || !strings.Contains(err.Error(), "the running pneu doesn't know contacts; update it") {
		t.Fatalf("on: %v", err)
	}
	if pt.contacts().Accounts["personal"].State != state.On {
		t.Fatal("not committed")
	}
	pt.out.Reset()
	if err := pt.e.contactsOff("personal"); err != nil || !strings.Contains(pt.out.String(), "the running pneu doesn't know contacts; update it") ||
		strings.Contains(pt.out.String(), "has dropped them") {
		t.Fatalf("off: %v\n%s", err, pt.out.String())
	}
}

// push init --replace is refused while any account has contacts on: its
// grants are the old client's.
func TestPushInitReplaceRefusedWithContacts(t *testing.T) {
	pt := newPushTest(t)
	pt.firstInit()
	if err := pt.e.contactsOn("personal", false); err != nil {
		t.Fatal(err)
	}
	other := []byte(strings.Replace(string(pushClientJSON(pt.f)), pt.f.ClientID, "999-other.apps.googleusercontent.com", 1))
	n := pt.consents()
	err := pt.init(initParams{client: other, replace: true})
	if err == nil || !strings.Contains(err.Error(), "--replace needs every account's contacts off first: pneu account contacts <name> --off for personal") {
		t.Fatalf("--replace with contacts on: %v", err)
	}
	if pt.consents() != n || pt.load().Generation != 1 {
		t.Fatal("a refused re-init consented or committed")
	}
	// Off, then --replace goes through (the fake knows only its own
	// client, so the same one, replaced: a new owner consent).
	if err := pt.e.contactsOff("personal"); err != nil {
		t.Fatal(err)
	}
	if err := pt.init(initParams{client: pushClientJSON(pt.f), replace: true}); err != nil {
		t.Fatalf("--replace with contacts off: %v", err)
	}
}

// Every contacts failure has pneu's words, with C9's remedies.
func TestContactsWords(t *testing.T) {
	px := pushCtx{project: "pneu-push-test", name: "personal", address: mailAddr}
	for _, tc := range []struct {
		op   google.Op
		code google.Code
		want string
	}{
		{google.OpConnections, google.CodeAPIDisabled, "the People API isn't enabled in project pneu-push-test. Enable it at https://console.cloud.google.com/apis/library/people.googleapis.com?project=pneu-push-test"},
		{google.OpRefresh, google.CodeInvalidGrant, "consent again with pneu account contacts personal --reconsent"},
		{google.OpExchange, google.CodeOrgPolicy, "me@example.com's Workspace admin doesn't allow this app"},
		{google.OpExchange, google.CodeIdentity, "isn't me@example.com, or Google hasn't verified that address"},
		{google.OpRefresh, google.CodeIdentity, "pneu account contacts personal --reconsent"},
		{google.OpConnections, google.CodeTooMany, "more than 20000 people"},
		{google.OpPhoto, google.CodeHost, "isn't on a host pneu fetches photos from"},
		{google.OpPhoto, google.CodeGone, "the photo is gone"},
		{google.OpRefresh, google.CodeScope, "run pneu account contacts personal --reconsent and tick every permission"},
	} {
		if got := px.explain(&google.Error{Op: tc.op, Code: tc.code}, google.Contacts).Error(); !strings.Contains(got, tc.want) {
			t.Errorf("%s %s: %q", tc.op, tc.code, got)
		}
	}
}

// From a client: the consent through the relay (the URL as an event, the
// callback on stdin), then contacts-off with nothing after the request.
func TestContactsRemote(t *testing.T) {
	pt := newPushTest(t)
	pt.firstInit()
	evs, err := pt.remotePush(remote.Contacts, `{"name":"personal","reconsent":false}`, func(ev remote.Event, stdin io.WriteCloser) {
		if ev.Kind == remote.Consent {
			q, err := pt.f.Approve(ev.URL, mailAddr)
			if err != nil {
				t.Error(err)
			}
			stdin.Write(remote.CallbackLine(q))
			stdin.Close()
		}
	})
	if err != nil || lastEvent(evs).Kind != remote.Result {
		t.Fatalf("%v\n%s", err, eventText(evs))
	}
	text := eventText(evs)
	for _, want := range []string{"consent-url: https://accounts.google.com/", "Sign in as me@example.com", "pneu isn't running; it reads personal's contacts when it starts."} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	for _, s := range []string{"ya29.", "1//", "GOCSPX"} {
		if strings.Contains(text, s) {
			t.Errorf("events carry %q", s)
		}
	}
	if pt.contacts().Accounts["personal"].State != state.On {
		t.Fatal("not committed")
	}
	// Again: no consent URL.
	if evs, err := pt.remotePush(remote.Contacts, `{"name":"personal","reconsent":false}`, nil); err != nil || strings.Contains(eventText(evs), "consent-url") {
		t.Fatalf("again: %v\n%s", err, eventText(evs))
	}
	// A callback with another consent's state ends it.
	evs, err = pt.remotePush(remote.Contacts, `{"name":"personal","reconsent":true}`, func(ev remote.Event, stdin io.WriteCloser) {
		if ev.Kind == remote.Consent {
			stdin.Write(remote.CallbackLine("state=other&code=x"))
		}
	})
	if err == nil || !strings.Contains(lastEvent(evs).Text, "isn't this consent's") {
		t.Fatalf("another state: %v\n%s", err, eventText(evs))
	}
	// contacts-off: data after the request is refused before anything runs.
	evs, err = pt.remotePush(remote.ContactsOff, `{"name":"personal"}`+"\n"+`{"callback":"x"}`, nil)
	if err == nil || !strings.Contains(lastEvent(evs).Text, "data after the request") || pt.contacts().Accounts["personal"].State != state.On {
		t.Fatalf("trailing data: %v\n%s", err, eventText(evs))
	}
	evs, err = pt.remotePush(remote.ContactsOff, `{"name":"personal"}`, nil)
	if err != nil || !strings.Contains(eventText(evs), "committed: personal's contacts are off") {
		t.Fatalf("off: %v\n%s", err, eventText(evs))
	}
	if len(pt.contacts().Accounts) != 0 {
		t.Fatal("not removed")
	}
}

// The client's half: the fixed remote command per verb, the request on
// stdin, the relay bound only for contacts (which may consent).
func TestContactsRemoteClient(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(cfg, []byte(`{"port":7317,"server":{"ssh":"server","node":"nSERVER1CNTRL","port":7320}}`), 0o600)
	for _, tc := range []struct {
		verb    string
		args    []string
		req     string
		relayed int
	}{
		{"contacts", []string{"contacts", "personal"}, `{"name":"personal","reconsent":false}`, 1},
		{"contacts", []string{"contacts", "--reconsent", "personal"}, `{"name":"personal","reconsent":true}`, 1},
		{"contacts-off", []string{"contacts", "personal", "--off"}, `{"name":"personal"}`, 0},
	} {
		f := newFakeAccountSSH(t, tc.verb, "server", lines(remote.Event{Kind: remote.Result}), "", 0)
		var r *testRemote
		orig := newRemoteEnv
		newRemoteEnv = func(target string) *remoteEnv { r = newTestRemote(t, f, target); return r.remoteEnv }
		err := account(append(tc.args, "--config", cfg))
		newRemoteEnv = orig
		if err != nil {
			t.Fatalf("%v: %v\n%s", tc.args, err, r.errb.String())
		}
		if f.stdin() != tc.req || r.listened != tc.relayed {
			t.Errorf("%v: request %q, relays %d", tc.args, f.stdin(), r.listened)
		}
	}
	for _, args := range [][]string{{"contacts", "a;b"}, {"contacts", "personal", "--off", "--reconsent"}, {"contacts"}} {
		ran := false
		orig := newRemoteEnv
		newRemoteEnv = func(target string) *remoteEnv { ran = true; return orig(target) }
		if err := account(append(args, "--config", cfg)); err == nil || ran {
			t.Errorf("%q: %v, ssh ran %v", args, err, ran)
		}
		newRemoteEnv = orig
	}
}
