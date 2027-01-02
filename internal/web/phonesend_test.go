package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/testmem"
)

// Writing from the phone, the server's half (docs/phone-compose.md,
// sections 1 to 3 and 5 to 7).

// phoneSend posts v to target on the phone listener as the card's fetch
// does: URL-encoded, same-origin, the session, Accept application/json.
func phoneSend(h http.Handler, target string, v url.Values, mods ...func(*http.Request)) *httptest.ResponseRecorder {
	return doPhone(h, "POST", target, v.Encode(), append([]func(*http.Request){withPhoneCookie(phoneToken), header("Accept", "application/json")}, mods...)...)
}

// answerOf is a JSON answer's body, which must be the whole of it.
func answerOf(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); ct != "application/json" || w.Header().Get(PolicyHeader) != "data" {
		t.Fatalf("%d %q %q: not a JSON answer\n%s", w.Code, ct, w.Header().Get(PolicyHeader), w.Body)
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("%d %q: %v", w.Code, w.Body, err)
	}
	return m
}

// expect holds w to status and exactly the answer want.
func expect(t *testing.T, name string, w *httptest.ResponseRecorder, status int, want map[string]any) {
	t.Helper()
	if got := answerOf(t, w); w.Code != status || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: %d %v, want %d %v", name, w.Code, got, status, want)
	}
}

// draftForm is a reply form for cabin3 whose body is its own, so no two
// are duplicates.
func draftForm(t *testing.T, s *Server, n int) url.Values {
	t.Helper()
	v := replyForm(t, s, "personal", cabin3, false).values
	v.Set("body", fmt.Sprintf("Reply %d.\n\n", n)+v.Get("body"))
	return v
}

// A send outlives its request (section 1): once gmi has started, a
// request that goes away changes nothing and the send is recorded
// accepted; a request that goes away while waiting for the account lock
// is ErrBusy, recorded rejected, and gmi never ran.
func TestSendOutlivesItsRequest(t *testing.T) {
	// Serial: sets the environment its gmi child reads.
	fake, err := filepath.Abs("../../testdata/fakegmi/gmi")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	gmiLog := filepath.Join(root, "gmi.log")
	testmail.StubEnv(t)
	t.Setenv("FAKEGMI_LOG", gmiLog)
	t.Setenv("FAKEGMI_SLEEP", "0.5")
	gdir := filepath.Join(root, "mail", "personal", "gmail")
	if err := os.MkdirAll(gdir, 0o755); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{
		".gmailieer.json":             `{"account": "personal@example.com"}`,
		".credentials.gmailieer.json": `{}`,
		".state.gmailieer.json":       `{"last_historyId": 42, "lastmod": 7}`,
	} {
		if err := os.WriteFile(filepath.Join(gdir, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fx := newTagFixture(t)
	e, err := gmi.New([]gmi.Account{{Name: "personal", GmiDir: gdir, NotmuchConfig: filepath.Join(root, "notmuch-config")}},
		gmi.Options{GmiPath: fake, Interval: time.Hour, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	fx.s.Syncer = e
	sends := func() int { // gmi send runs started
		b, _ := os.ReadFile(gmiLog)
		n := 0
		for line := range strings.SplitSeq(string(b), "\n") {
			if strings.HasPrefix(line, "start\t") && strings.Contains(line, "\tsend -t\t") {
				n++
			}
		}
		return n
	}

	// After gmi started: the request is cancelled mid-send.
	v := draftForm(t, fx.s, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- postSend(fx.s, v, func(r *http.Request) { *r = *r.WithContext(ctx) }) }()
	deadline := time.Now().Add(5 * time.Second)
	for sends() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("gmi never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if w := <-done; w.Code != http.StatusSeeOther {
		t.Errorf("cancelled after gmi started: %d", w.Code)
	}
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != sendAccepted {
		t.Errorf("cancelled after gmi started: recorded %q", rec.Result)
	}

	// While waiting: the account's lock is held, and the request goes.
	lock, err := os.OpenFile(gmi.DefaultLockPath(gdir), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	before := sends()
	v = draftForm(t, fx.s, 2)
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	go func() { done <- postSend(fx.s, v, func(r *http.Request) { *r = *r.WithContext(ctx) }) }()
	// Reserved, it has only the lock to wait for, which this test holds.
	wait(t, "the send's reservation", func() bool { _, found := sendRecordOf(t, fx.s, v); return found })
	select {
	case w := <-done:
		t.Fatalf("answered %d with the lock held and its request there", w.Code)
	default:
	}
	cancel()
	if w := <-done; w.Code != http.StatusServiceUnavailable || parseForm(t, w.Body.String()).err != msgBusy {
		t.Errorf("cancelled while waiting: %d", w.Code)
	}
	// By the request's end, not at the end of SendWait's wait for the lock.
	if took := time.Since(start); took >= SendWait {
		t.Errorf("cancelled while waiting: answered after %v", took)
	}
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != sendRejected {
		t.Errorf("cancelled while waiting: recorded %q", rec.Result)
	}
	syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	time.Sleep(700 * time.Millisecond)
	if sends() != before {
		t.Error("gmi ran for a send whose request went away while it waited")
	}
}

// POST /send's answers on the phone, every row of section 3's table: JSON
// only on the phone listener and only with Accept application/json.
func TestPhoneSendJSON(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	n := 0
	next := func() url.Values { n++; return draftForm(t, fx.s, n) }

	// Accepted, fresh and replayed.
	v := next()
	w := phoneSend(h, "/send", v)
	rec, _ := sendRecordOf(t, fx.s, v)
	if !strings.HasPrefix(rec.Dest, "/t/personal/") {
		t.Fatalf("dest %q", rec.Dest)
	}
	expect(t, "accepted", w, 200, map[string]any{"state": "sent", "dest": rec.Dest})
	expect(t, "accepted, replayed", phoneSend(h, "/send", v), 200, map[string]any{"state": "sent", "dest": rec.Dest})
	if fx.sync.sends() != 1 {
		t.Fatalf("%d sends", fx.sync.sends())
	}
	// The hash differs from the record.
	edited := url.Values{}
	for k, vs := range v {
		edited[k] = vs
	}
	edited.Set("body", "edited\n"+v.Get("body"))
	expect(t, "changed", phoneSend(h, "/send", edited), 409, map[string]any{"state": "changed", "error": msgChanged})
	// The same words under another id: a duplicate.
	dup := url.Values{}
	for k, vs := range v {
		dup[k] = vs
	}
	dup.Set("message_id", newMessageID())
	expect(t, "duplicate", phoneSend(h, "/send", dup), 409,
		map[string]any{"state": "duplicate", "error": fx.s.duplicateMsg(rec.Reserved), "at": float64(rec.Reserved.Unix())})
	if _, found := sendRecordOf(t, fx.s, dup); found || fx.sync.sends() != 1 {
		t.Errorf("a duplicate wrote a record or sent")
	}

	// Accepted with no local copy, fresh and replayed.
	v = next()
	setSend(fx, "sending message, from: x..\nreceiving content (1) ...\nXapianError", errors.New("gmi send [personal]: exit 1: XapianError"))
	expect(t, "no copy", phoneSend(h, "/send", v), 502, map[string]any{"state": "sent-no-copy"})
	expect(t, "no copy, replayed", phoneSend(h, "/send", v), 409, map[string]any{"state": "sent-no-copy"})
	// Unknown, fresh and replayed.
	v = next()
	setSend(fx, "sending message, from: x..\nTimeoutError: The read operation timed out", errors.New("gmi send [personal]: exit 1: TimeoutError"))
	expect(t, "unknown", phoneSend(h, "/send", v), 502, map[string]any{"state": "maybe"})
	expect(t, "unknown, replayed", phoneSend(h, "/send", v), 409, map[string]any{"state": "maybe"})
	setSend(fx, "", nil)
	// No result: the send panicked inside gmi. The id is released, the
	// reservation stands: the same server settles it maybe, and so does a
	// new process on the same log.
	v = next()
	fx.sync.onSend = func() { panic(http.ErrAbortHandler) }
	func() {
		defer func() { recover() }()
		phoneSend(h, "/send", v)
	}()
	fx.sync.onSend = nil
	expect(t, "no result, settled", phoneSend(h, "/send/settle", v), 200, map[string]any{"state": "maybe"})
	expect(t, "no result, replayed", phoneSend(h, "/send", v), 409, map[string]any{"state": "maybe"})
	fx.s.Sends = reopen(t, fx.s.Sends)
	expect(t, "no result, reopened", phoneSend(h, "/send", v), 409, map[string]any{"state": "maybe"})
	// A panic after the result is recorded releases nothing more: the id
	// may be another request's by then.
	v = next()
	setSend(fx, "sending message, from: x..\nreceiving content (1) ...\nXapianError", errors.New("gmi send [personal]: exit 1: XapianError"))
	fx.sync.onSyncNow = func() {
		fx.s.Sends.mu.Lock()
		fx.s.Sends.inFlight[v.Get("message_id")] = true // another request has it
		fx.s.Sends.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	func() {
		defer func() { recover() }()
		phoneSend(h, "/send", v)
	}()
	fx.sync.onSyncNow = nil
	setSend(fx, "", nil)
	fx.s.Sends.mu.Lock()
	taken := fx.s.Sends.inFlight[v.Get("message_id")]
	delete(fx.s.Sends.inFlight, v.Get("message_id"))
	fx.s.Sends.mu.Unlock()
	if !taken {
		t.Error("a panic after the record released the id again")
	}
	// In flight.
	v = next()
	started, release := make(chan struct{}), make(chan struct{})
	fx.sync.onSend = func() { close(started); <-release }
	first := make(chan *httptest.ResponseRecorder)
	go func() { first <- phoneSend(h, "/send", v) }()
	<-started
	expect(t, "in flight", phoneSend(h, "/send", v), 409, map[string]any{"state": "sending"})
	close(release)
	<-first
	fx.sync.onSend = nil
	// Busy: gmi never started, the id is free.
	v = next()
	setSend(fx, "", fmt.Errorf("%w: %w", gmi.ErrBusy, context.DeadlineExceeded))
	w = phoneSend(h, "/send", v)
	expect(t, "busy", w, 503, map[string]any{"state": "not-sent", "error": msgBusy})
	if w.Header().Get("Retry-After") != "10" {
		t.Errorf("busy: Retry-After %q", w.Header().Get("Retry-After"))
	}
	// Rejected after the reservation: lieer failed before its send line,
	// and a file the draft names that the outbox doesn't hold.
	v = next()
	setSend(fx, "Traceback\ngoogle.auth.exceptions.RefreshError: invalid_grant", errors.New("gmi send [personal]: exit 1: invalid_grant"))
	expect(t, "rejected", phoneSend(h, "/send", v), 502, map[string]any{"state": "not-sent", "error": "Not sent: gmi send [personal]: exit 1: invalid_grant"})
	setSend(fx, "", nil)
	v = next()
	v.Set("files", `[{"id":"`+strings.Repeat("0b", 32)+`","name":"gone.txt","type":"text/plain","size":3,"inline":false}]`)
	expect(t, "a file gone", phoneSend(h, "/send", v), 409, map[string]any{"state": "not-sent", "error": "Not sent: pneu no longer has “gone.txt”. Remove it, attach it again and send."})
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != sendRejected {
		t.Errorf("a file gone: recorded %q", rec.Result)
	}

	// Closed: settled before the POST came.
	v = next()
	if a := answerOf(t, phoneSend(h, "/send/settle", v)); a["state"] != "not-sent" {
		t.Fatalf("settle: %v", a)
	}
	sent := fx.sync.sends()
	expect(t, "closed", phoneSend(h, "/send", v), 409, map[string]any{"state": "closed"})
	if fx.sync.sends() != sent {
		t.Error("a closed id was sent")
	}

	// Refused before the reservation: nothing looked up, the page keeps
	// its id.
	refused := func(name string, w *httptest.ResponseRecorder, status int, msg string) {
		t.Helper()
		expect(t, name, w, status, map[string]any{"state": "refused", "error": msg})
	}
	refused("not a form", phoneSend(h, "/send", next(), header("Content-Type", "text/plain")), 415, "bad form")
	refused("multipart", phoneSend(h, "/send", next(), header("Content-Type", "multipart/form-data; boundary=x")), 415, "bad form")
	v = next()
	v.Set("account", "nobody")
	refused("unknown account", phoneSend(h, "/send", v), 400, "Unknown account.")
	sent = fx.sync.sends()
	for _, id := range []string{"", "x", "<0123@pneu.example>"} {
		v = next()
		v.Set("message_id", id)
		refused("message id "+id, phoneSend(h, "/send", v), 400, "Bad Message-ID.")
		// The phone's form, without JSON, refuses it too: never minted.
		w := doPhone(h, "POST", "/send", v.Encode(), withPhoneCookie(phoneToken))
		if w.Code != 400 || w.Header().Get(PolicyHeader) != string(PolicyPhoneCompose) || parseForm(t, w.Body.String()).err != "Bad Message-ID." {
			t.Errorf("message id %q, no Accept: %d %q", id, w.Code, w.Header().Get(PolicyHeader))
		}
	}
	if fx.sync.sends() != sent {
		t.Error("a bad message id was sent")
	}
	v = next()
	v.Del("to")
	v.Del("cc")
	refused("no recipients", phoneSend(h, "/send", v), 400, "No recipients.")
	fx.sync.setStatus("personal", gmi.Status{State: gmi.StatePulling})
	refused("read-only", phoneSend(h, "/send", next()), 409, readOnlyMsg("personal")+".")
	fx.sync.setStatus("personal", gmi.Status{State: gmi.StateReady, Pulled: true})
	logs := fx.s.Sends
	fx.s.Sends = nil
	refused("no log", phoneSend(h, "/send", next()), 503, "Sending is unavailable: no send log.")
	fx.s.Sends = logs
	logs.writeErr = func(sendRecord) error { return errors.New("no space left on device") }
	refused("log unwritable", phoneSend(h, "/send", next()), 500, "Not sent: pneu couldn't record the send.")
	logs.writeErr = nil
	syncer := fx.s.Syncer
	fx.s.Syncer = nil
	refused("no engine", phoneSend(h, "/send", next()), 503, "Sending is unavailable: no sync engine.")
	fx.s.Syncer = syncer

	// The phone without Accept JSON gets the form, as its twin class; the
	// desk with it gets the desk's answers, byte for byte as before.
	v = next()
	v.Set("account", "nobody")
	w = doPhone(h, "POST", "/send", v.Encode(), withPhoneCookie(phoneToken))
	if w.Code != 400 || w.Header().Get(PolicyHeader) != string(PolicyPhoneCompose) || parseForm(t, w.Body.String()).err != "Unknown account." {
		t.Errorf("phone, no Accept: %d %q", w.Code, w.Header().Get(PolicyHeader))
	}
	accept := func(r *http.Request) { r.Header.Set("Accept", "application/json") }
	w = postSend(fx.s, v, accept)
	if w.Code != 400 || w.Header().Get(PolicyHeader) != string(PolicyCompose) || parseForm(t, w.Body.String()).err != "Unknown account." {
		t.Errorf("desk, Accept JSON: %d %q", w.Code, w.Header().Get(PolicyHeader))
	}
	// JSON only to exactly one Accept field, exactly that: anything else,
	// two fields in either order included, is the form.
	for _, a := range [][]string{
		{"text/html, application/json"}, {"application/json; q=0.9"}, {"application/jsonx"}, {"text/json"},
		{"text/html", "application/json"}, {"application/json", "text/html"}, {"application/json", "application/json"},
	} {
		w := doPhone(h, "POST", "/send", v.Encode(), withPhoneCookie(phoneToken), func(r *http.Request) { r.Header["Accept"] = a })
		if w.Code != 400 || w.Header().Get(PolicyHeader) != string(PolicyPhoneCompose) || parseForm(t, w.Body.String()).err != "Unknown account." {
			t.Errorf("phone, Accept %q: %d %q", a, w.Code, w.Header().Get(PolicyHeader))
		}
	}
	// The desk takes any body type as before: a form not declared as one
	// parses to nothing, never a 415.
	good := next()
	sent = fx.sync.sends()
	w = postSend(fx.s, good, header("Content-Type", "text/plain"))
	if w.Code != 400 || w.Header().Get(PolicyHeader) != string(PolicyCompose) || parseForm(t, w.Body.String()).err != "Unknown account." || fx.sync.sends() != sent {
		t.Errorf("desk, text/plain: %d %q", w.Code, w.Header().Get(PolicyHeader))
	}
	v = next()
	if w := postSend(fx.s, v, accept); w.Code != http.StatusSeeOther || !strings.HasSuffix(w.Header().Get("Location"), sentFragment) {
		t.Errorf("desk, Accept JSON, sent: %d %v", w.Code, w.Header())
	}
	v.Set("message_id", "bogus") // the desk mints one, as before
	if w := postSend(fx.s, v, accept); w.Code != http.StatusConflict || !strings.HasPrefix(parseForm(t, w.Body.String()).err, "Not sent: you sent this message at ") {
		t.Errorf("desk duplicate: %d", w.Code)
	}
}

// The desk's words for a duplicate, in the server's zone: "at" the same
// day, "yesterday at" past midnight. The refused id stays the page's.
func TestSendDuplicateWords(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	at := func(day, hour, minute int) func() time.Time {
		return func() time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, time.Local) }
	}
	for _, c := range []struct {
		first, second func() time.Time
		when          string
	}{
		{at(17, 14, 2), at(17, 15, 0), "at 2:02 PM"},
		{at(16, 23, 30), at(17, 0, 30), "yesterday at 11:30 PM"},
	} {
		fx.s.now, fx.s.Sends.now = c.first, c.first
		v := draftForm(t, fx.s, len(c.when))
		if w := postSend(fx.s, v); w.Code != http.StatusSeeOther {
			t.Fatalf("A: %d", w.Code)
		}
		fx.s.now, fx.s.Sends.now = c.second, c.second
		v.Set("message_id", newMessageID())
		w := postSend(fx.s, v)
		f := parseForm(t, w.Body.String())
		want := "Not sent: you sent this message " + c.when + ", or it may have gone. Change something to send it again."
		if w.Code != http.StatusConflict || f.err != want || f.values.Get("message_id") != v.Get("message_id") {
			t.Errorf("%d %q (id %q), want %q", w.Code, f.err, f.values.Get("message_id"), want)
		}
	}
	if fx.sync.sends() != 2 {
		t.Errorf("%d sends", fx.sync.sends())
	}
}

// POST /send/settle, every row of section 2's table over the phone
// listener: it never sends and never loads the outbox, and an id it
// closes is refused to a POST that comes after it.
func TestPhoneSettle(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	n := 0
	next := func() url.Values { n++; return draftForm(t, fx.s, n) }
	// Every settle is held to sending nothing, whatever it answers.
	settle := func(v url.Values, mods ...func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		before := fx.sync.sends()
		w := phoneSend(h, "/send/settle", v, mods...)
		if fx.sync.sends() != before {
			t.Errorf("a settle sent: %d", w.Code)
		}
		return w
	}
	// notSent holds a not-sent answer whole: 200, the state and a new
	// generated id, nothing else.
	notSent := func(name string, v url.Values) string {
		t.Helper()
		w := settle(v)
		a := answerOf(t, w)
		id, _ := a["id"].(string)
		if w.Code != 200 || len(a) != 2 || a["state"] != "not-sent" || !generatedIDRE.MatchString(id) || id == v.Get("message_id") {
			t.Fatalf("%s: %d %v", name, w.Code, a)
		}
		return id
	}

	// Nothing recorded: closed, with a new id for the draft.
	v := next()
	id := notSent("nothing", v)
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != sendClosed {
		t.Fatalf("not closed: %+v", rec)
	}
	// Settled again: not-sent under another new id, the record as it was.
	closed, _ := os.ReadFile(fx.s.Sends.path(v.Get("message_id")))
	if again := notSent("closed", v); again == id {
		t.Error("a closed id settled twice to one new id")
	}
	if b, _ := os.ReadFile(fx.s.Sends.path(v.Get("message_id"))); !bytes.Equal(b, closed) {
		t.Error("a settle wrote over a closed record")
	}
	// The original POST, late: refused at its reservation, on the phone
	// and on the desk.
	expect(t, "late POST", phoneSend(h, "/send", v), 409, map[string]any{"state": "closed"})
	if w := postSend(fx.s, v); w.Code != http.StatusConflict || parseForm(t, w.Body.String()).err != msgClosed {
		t.Errorf("late desk POST: %d", w.Code)
	}
	// The new id sends.
	v.Set("message_id", id)
	expect(t, "the new id", phoneSend(h, "/send", v), 200, map[string]any{"state": "sent", "dest": mustRecord(t, fx.s, v).Dest})

	// Sent, and sent with other content.
	expect(t, "sent", settle(v), 200, map[string]any{"state": "sent", "dest": mustRecord(t, fx.s, v).Dest})
	v.Set("body", "edited\n"+v.Get("body"))
	expect(t, "changed", settle(v), 200, map[string]any{"state": "changed"})
	// No local copy; unknown.
	for _, c := range []struct{ out, state string }{
		{"sending message, from: x..\nreceiving content (1) ...\nXapianError", "sent-no-copy"},
		{"sending message, from: x..\nTimeoutError", "maybe"},
	} {
		v = next()
		setSend(fx, c.out, errors.New("gmi send [personal]: exit 1"))
		phoneSend(h, "/send", v)
		setSend(fx, "", nil)
		expect(t, c.state, settle(v), 200, map[string]any{"state": c.state})
	}
	// Rejected: nothing went out, so closed with a new id.
	v = next()
	setSend(fx, "", fmt.Errorf("%w: %w", gmi.ErrBusy, context.DeadlineExceeded))
	phoneSend(h, "/send", v)
	setSend(fx, "", nil)
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != sendRejected {
		t.Fatalf("not rejected: %+v", rec)
	}
	notSent("rejected", v)
	// In flight.
	v = next()
	started, release := make(chan struct{}), make(chan struct{})
	fx.sync.onSend = func() { close(started); <-release }
	first := make(chan *httptest.ResponseRecorder)
	go func() { first <- phoneSend(h, "/send", v) }()
	<-started
	expect(t, "sending", settle(v), 200, map[string]any{"state": "sending"})
	close(release)
	<-first
	fx.sync.onSend = nil
	sent := fx.sync.sends()

	// A draft's files stay under its box through a settle, never read or
	// moved (the box keeps its use time, which a load sets, and nothing is
	// made under the new id), and the new id sends them from the box the
	// form names, which goes once Gmail has them.
	v = next()
	box := draftOf(v.Get("message_id"))
	held := []byte("held")
	if w := doPhone(h, "POST", "/outbox/"+box+"?name=held.txt", string(held), withPhoneCookie(phoneToken), header("Content-Type", "text/plain")); w.Code != 200 {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	then := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(draftDir(fx.s, box), then, then); err != nil {
		t.Fatal(err)
	}
	v.Set("files", `[{"id":"`+shaHex(held)+`","name":"held.txt","type":"text/plain","size":4,"inline":false}]`)
	v.Set("outbox", box)
	renamed := notSent("a file held", v)
	if fi, err := os.Stat(draftDir(fx.s, box)); err != nil || !fi.ModTime().Equal(then) {
		t.Errorf("the box was read or moved: %v %v", err, fi)
	}
	if exists(draftDir(fx.s, draftOf(renamed))) {
		t.Error("a settle made a directory under the new id")
	}
	v.Set("message_id", renamed)
	expect(t, "the box's files", phoneSend(h, "/send", v), 200, map[string]any{"state": "sent", "dest": mustRecord(t, fx.s, v).Dest})
	sent = fx.sync.sends()
	if exists(draftDir(fx.s, box)) {
		t.Error("a sent draft's box stayed")
	}
	v = next()
	v.Set("files", `[{"id":"`+strings.Repeat("0c", 32)+`","name":"never.txt","type":"text/plain","size":3,"inline":false}]`)
	notSent("a file never held", v)
	if exists(draftDir(fx.s, draftOf(v.Get("message_id")))) {
		t.Error("a settle made an outbox directory")
	}
	// A form that doesn't prepare settles by its id (a validation
	// refusal whose answer was lost): an id nothing went out under is
	// closed and not-sent, a closed one not-sent again, and one that went
	// out with a valid form changed.
	unprepared := func(v url.Values) url.Values {
		u := url.Values{}
		for k, vs := range v {
			u[k] = slices.Clone(vs)
		}
		u.Set("to", "not an address <")
		u.Del("cc")
		return u
	}
	v = next()
	notSent("no form, nothing", unprepared(v))
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != sendClosed || rec.Hash != noForm {
		t.Errorf("no form, nothing: %+v", rec)
	}
	notSent("no form, closed", unprepared(v))
	expect(t, "no form, late POST", phoneSend(h, "/send", v), 409, map[string]any{"state": "closed"})
	v = next()
	expect(t, "a valid send", phoneSend(h, "/send", v), 200, map[string]any{"state": "sent", "dest": mustRecord(t, fx.s, v).Dest})
	sent = fx.sync.sends()
	expect(t, "no form, sent", settle(unprepared(v)), 200, map[string]any{"state": "changed"})
	v = next()
	setSend(fx, "", fmt.Errorf("%w: %w", gmi.ErrBusy, context.DeadlineExceeded))
	phoneSend(h, "/send", v)
	setSend(fx, "", nil)
	sent = fx.sync.sends()
	notSent("no form, rejected", unprepared(v))
	// Refused, as /send refuses before its reservation.
	refused := func(name string, w *httptest.ResponseRecorder, status int, msg string) {
		t.Helper()
		expect(t, name, w, status, map[string]any{"state": "refused", "error": msg})
	}
	refused("not a form", settle(next(), header("Content-Type", "text/plain")), 415, "bad form")
	v = next()
	v.Set("message_id", "")
	refused("no id", settle(v), 400, "Bad Message-ID.")
	v = next()
	v.Set("account", "nobody")
	refused("unknown account", settle(v), 400, "Unknown account.")
	// A log it can't read: 503, never not-sent, and nothing written.
	v = next()
	path := fx.s.Sends.path(v.Get("message_id"))
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("unreadable", settle(v), 503, "pneu couldn't read the send log.")
	if b, _ := os.ReadFile(path); string(b) != "{" {
		t.Error("an unreadable record was written over")
	}
	if fx.sync.sends() != sent {
		t.Errorf("settling sent: %d, then %d", sent, fx.sync.sends())
	}
}

// On the phone the send runs apart from its request: a real connection
// that closes while gmi runs ends the handler at once, and the send goes
// on to its end: recorded accepted, its files dropped, the view bumped.
// The desk waits, as it always has.
func TestPhoneSendApart(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	handled := make(chan struct{})
	h := fx.s.PhoneHandler(pairedPhone())
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		if r.URL.Path == "/send" {
			close(handled)
		}
	}))
	ts.StartTLS()
	defer ts.Close()

	v := draftForm(t, fx.s, 1)
	draft := draftOf(v.Get("message_id"))
	e := uploaded(t, fx.s, draft, "notes.txt", "text/plain", []byte("the notes\n"))
	v.Set("files", manifest(t, e))
	gen := func() uint64 { fx.s.view.mu.Lock(); defer fx.s.view.mu.Unlock(); return fx.s.view.gen }
	before := gen()
	started, release := make(chan struct{}), make(chan struct{})
	fx.sync.onSend = func() { close(started); <-release }

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", ts.URL+"/send", strings.NewReader(v.Encode()))
	req.Host = phoneHost
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Origin", phoneOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.AddCookie(&http.Cookie{Name: PhoneCookie, Value: phoneToken})
	client := ts.Client()
	client.Transport.(*http.Transport).DisableKeepAlives = true
	answered := make(chan string, 1)
	go func() {
		resp, err := client.Do(req)
		if err != nil {
			answered <- ""
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		answered <- fmt.Sprintf("%d %s", resp.StatusCode, b)
	}()
	<-started
	cancel() // the client closes its connection
	// Closing says goodbye in TLS before the socket goes, and in between the
	// client can still read what the handler says to a request that ended.
	if got := <-answered; got != "" && got != "503 the request went away\n" {
		t.Fatalf("the request outlived its connection: %q", got)
	}
	select {
	case <-handled:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the handler waited for gmi after its connection closed")
	}
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != "" || !exists(draftDir(fx.s, draft)) || gen() != before {
		t.Errorf("finished before gmi ended: %+v", rec)
	}
	close(release)
	// The send's own end: the gate's join, as a server's shutdown has it.
	if err := fx.s.CloseSends(time.Minute); err != nil {
		t.Fatal(err)
	}
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != sendAccepted {
		t.Errorf("recorded %q", rec.Result)
	}
	if exists(draftDir(fx.s, draft)) {
		t.Error("the files outlived their send")
	}
	if gen() == before {
		t.Error("the view wasn't bumped")
	}
	if fx.sync.sends() != 1 {
		t.Errorf("%d sends", fx.sync.sends())
	}
}

// Shutdown and sends (StopSends, CloseSends): once stopped, no fresh
// reservation is made (the phone's answer refused, not terminal; the
// desk's the busy words) and a repeat is answered from its record; a send
// running is joined, its result and files and view bump included, before
// the log closes and sends.lock goes. One past the wait finds the log
// closed: its reservation stands, unknown.
func TestSendsStop(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	sent := draftForm(t, fx.s, 1)
	if w := phoneSend(h, "/send", sent); w.Code != 200 {
		t.Fatalf("send: %d", w.Code)
	}
	running := draftForm(t, fx.s, 2)
	draft := draftOf(running.Get("message_id"))
	running.Set("files", manifest(t, uploaded(t, fx.s, draft, "notes.txt", "text/plain", []byte("the notes\n"))))
	gen := func() uint64 { fx.s.view.mu.Lock(); defer fx.s.view.mu.Unlock(); return fx.s.view.gen }
	started, release := make(chan struct{}), make(chan struct{})
	fx.sync.onSend = func() { close(started); <-release }
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- phoneSend(h, "/send", running) }()
	<-started
	fx.sync.onSend = nil
	before := gen()

	fx.s.StopSends()
	fresh := draftForm(t, fx.s, 3)
	w := phoneSend(h, "/send", fresh)
	expect(t, "phone, stopping", w, 503, map[string]any{"state": "refused", "error": msgBusy})
	if w := postSend(fx.s, draftForm(t, fx.s, 4)); w.Code != http.StatusServiceUnavailable || parseForm(t, w.Body.String()).err != msgBusy || w.Header().Get("Retry-After") != "10" {
		t.Errorf("desk, stopping: %d %q", w.Code, w.Header().Get("Retry-After"))
	}
	if _, found := sendRecordOf(t, fx.s, fresh); found || fx.sync.sends() != 1 {
		t.Errorf("a refused send wrote a record (%v) or sent (%d)", found, fx.sync.sends())
	}
	expect(t, "a repeat, stopping", phoneSend(h, "/send", sent), 200, map[string]any{"state": "sent", "dest": mustRecord(t, fx.s, sent).Dest})

	closed := make(chan error, 1)
	go func() { closed <- fx.s.CloseSends(time.Hour) }()
	waitFor(t, "the gate stopped", func() bool {
		fx.s.sendGate.mu.Lock()
		defer fx.s.sendGate.mu.Unlock()
		return !fx.s.sendGate.stopped.IsZero()
	})
	close(release)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if w := <-first; w.Code != 200 {
		t.Errorf("the running send: %d", w.Code)
	}
	if rec := mustRecord(t, fx.s, running); rec.Result != sendAccepted || exists(draftDir(fx.s, draft)) || gen() == before {
		t.Errorf("joined before its end: %+v, files kept %v, view %d", rec, exists(draftDir(fx.s, draft)), gen())
	}
	l, err := OpenSendLog(fx.s.Sends.dir)
	if err != nil {
		t.Fatalf("sends.lock after CloseSends: %v", err)
	}
	l.Close()
}

// A send that outlasts CloseSends' wait finds the log closed: its result
// isn't written, and its reservation reads unknown.
func TestSendsStopPastWait(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	v := draftForm(t, fx.s, 1)
	started, release := make(chan struct{}), make(chan struct{})
	fx.sync.onSend = func() { close(started); <-release }
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- phoneSend(h, "/send", v) }()
	<-started
	if err := fx.s.CloseSends(0); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-first
	l, err := OpenSendLog(fx.s.Sends.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if rec, found, err := l.read(v.Get("message_id")); !found || err != nil || rec.Result != "" {
		t.Errorf("past the wait: %+v %v %v", rec, found, err)
	}
}

// A rejection the log can't durably record isn't terminal on the phone:
// the reservation may stand, so the id isn't known to be free, and the
// page settles. Before the rename and after it (the directory's sync). The
// desk's answer is as before.
func TestPhoneSendUnrecorded(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	gone := `[{"id":"` + strings.Repeat("0b", 32) + `","name":"gone.txt","type":"text/plain","size":3,"inline":false}]`
	msg := "Not sent: pneu no longer has “gone.txt”. Remove it, attach it again and send."
	for i, fault := range []func(){
		func() {
			fx.s.Sends.writeErr = func(rec sendRecord) error {
				if rec.Result == sendRejected {
					return errors.New("no space left on device")
				}
				return nil
			}
		},
		func() {
			n := 0
			fx.s.Sends.syncErr = func() error { // the reservation's lands, the rejection's doesn't
				if n++; n == 2 {
					return errors.New("input/output error")
				}
				return nil
			}
		},
	} {
		v := draftForm(t, fx.s, 10*i+1)
		v.Set("files", gone)
		fault()
		expect(t, "phone", phoneSend(h, "/send", v), 503, map[string]any{"state": "refused", "error": msgUnrecorded})
		fx.s.Sends.writeErr, fx.s.Sends.syncErr = nil, nil

		v = draftForm(t, fx.s, 10*i+2)
		v.Set("files", gone)
		fault()
		if w := postSend(fx.s, v); w.Code != http.StatusConflict || parseForm(t, w.Body.String()).err != msg {
			t.Errorf("desk: %d %q", w.Code, parseForm(t, w.Body.String()).err)
		}
		fx.s.Sends.writeErr, fx.s.Sends.syncErr = nil, nil
	}
	if fx.sync.sends() != 0 {
		t.Errorf("%d sends", fx.sync.sends())
	}
}

// A send log that couldn't read every record at open refuses every fresh
// send and every settle that would close an id, with words that say so,
// and answers a repeat from its record.
func TestPhoneSendUnsure(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	sent := draftForm(t, fx.s, 1)
	if w := phoneSend(h, "/send", sent); w.Code != 200 {
		t.Fatalf("send: %d", w.Code)
	}
	if err := os.WriteFile(fx.s.Sends.path(testID(9)), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	fx.s.Sends = reopen(t, fx.s.Sends)
	v := draftForm(t, fx.s, 2)
	expect(t, "phone", phoneSend(h, "/send", v), 503, map[string]any{"state": "refused", "error": msgUnsure})
	if w := postSend(fx.s, v); w.Code != http.StatusServiceUnavailable || parseForm(t, w.Body.String()).err != msgUnsure {
		t.Errorf("desk: %d", w.Code)
	}
	expect(t, "settle", phoneSend(h, "/send/settle", v), 503, map[string]any{"state": "refused", "error": "pneu couldn't read the send log."})
	expect(t, "a repeat", phoneSend(h, "/send", sent), 200, map[string]any{"state": "sent", "dest": mustRecord(t, fx.s, sent).Dest})
	if fx.sync.sends() != 1 {
		t.Errorf("%d sends", fx.sync.sends())
	}
}

func mustRecord(t *testing.T, s *Server, v url.Values) sendRecord {
	t.Helper()
	rec, found := sendRecordOf(t, s, v)
	if !found {
		t.Fatal("no record")
	}
	return rec
}

// The compose forms are pages on the phone (section 7): a session's GET
// gets them under phone-compose, a Home Screen launch reaches them.
func TestPhoneComposePages(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	for _, target := range []string{"/compose?account=personal", "/reply/personal/" + url.PathEscape(cabin3), "/reply/personal/" + url.PathEscape(cabin3) + "?all=1", "/forward/personal/" + url.PathEscape(cabin3)} {
		for _, nav := range []bool{false, true} {
			mods := []func(*http.Request){withPhoneCookie(phoneToken)}
			if nav {
				mods = append(mods, navigate)
			}
			w := doPhone(h, "GET", target, "", mods...)
			if w.Code != 200 || w.Header().Get(PolicyHeader) != string(PolicyPhoneCompose) || w.Header().Get("Referrer-Policy") != "same-origin" || !strings.Contains(w.Body.String(), "data-phone") {
				t.Errorf("%s (navigation %v): %d %q", target, nav, w.Code, w.Header().Get(PolicyHeader))
			}
			parseForm(t, w.Body.String())
			card(t, target, w.Body.String())
		}
	}
	// The desk's compose page is not the card.
	w := do(fx.s, "GET", "/compose?account=personal", withCookie)
	if body := w.Body.String(); w.Code != 200 || strings.Contains(body, `class="compose card"`) || !strings.Contains(body, `<main class="compose"`) || !strings.Contains(body, `accept="`) && !strings.Contains(body, `class="picker"`) {
		t.Errorf("the desk's compose page: %d", w.Code)
	}
}

// card checks the phone's compose page is the card (docs/phone-compose.md,
// section 8): no bar, no strip, no compose button; its top bar's four
// controls, Send a button and never a submit, so no native submit sends;
// the folded "Cc/Bcc, From" row; a picker with no accept; fields of the
// form's own; nothing of the desk's actions.
func card(t *testing.T, target, body string) {
	t.Helper()
	reply := strings.HasPrefix(target, "/reply/")
	title := "New Message"
	if reply {
		title = "Re: Cabin weekend in October?"
	} else if strings.HasPrefix(target, "/forward/") {
		title = "Fwd: Cabin weekend in October?"
	}
	for _, want := range []string{
		`<main class="compose card">`,
		"<header class=\"top\">\n<button type=\"button\" class=\"cancel\">Cancel</button>\n<h1 class=\"title\">" + title + "</h1>\n<span class=\"acts\"><button type=\"button\" class=\"attach\" aria-label=\"Attach files\"><svg class=\"ico\" data-ico=\"attach\" aria-hidden=\"true\" viewBox=\"0 0 14 14\">",
		`<button type="button" class="ccbcc-toggle" aria-expanded="false">Cc/Bcc, From: <span class="from-addr">`,
		`<div class="field cc" hidden>`, `<div class="field bcc" hidden>`, `<div class="field from" hidden>`,
		`<button type="button" class="send" aria-label="Send" disabled><svg class="ico" data-ico="send" aria-hidden="true" viewBox="0 0 14 14">`,
		`<input type="file" class="picker" multiple hidden>`,
		`<div class="fields">`,
	} {
		if strings.Count(body, want) != 1 {
			t.Errorf("%s: the card lacks %s", target, want)
		}
	}
	for _, not := range []string{`id="bar"`, `id="strip"`, `id="controls"`, `id="nav"`, `id="page"`, `type="submit"`, `accept=`, `class="discard"`, `class="actions"`, `data-act=`} {
		if strings.Contains(body, not) {
			t.Errorf("%s: the card has %s", target, not)
		}
	}
	// Every field is the phone's 16px or more: no field sets its own size.
	if regexp.MustCompile(`<(input|textarea|select)[^>]*style=`).MatchString(body) {
		t.Errorf("%s: a field styled inline", target)
	}
}

// The outbox on the phone: an upload and the ids held as on the desk, and
// the thumbnail an image load only (section 7): to any other destination,
// to a HEAD and to a launch, refused.
func TestPhoneOutboxThumbnail(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	w := doPhone(h, "POST", "/outbox/"+draftHex+"?name=shot.png", string(pngFile), withPhoneCookie(phoneToken), header("Content-Type", "image/png"))
	var e fileEntry
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.ID != shaHex(pngFile) || e.Type != "image/png" {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if w := phoneGet(h, "/outbox/"+draftHex); w.Code != 200 || !strings.Contains(w.Body.String(), e.ID) {
		t.Errorf("held: %d %s", w.Code, w.Body)
	}
	thumb := "/outbox/" + draftHex + "/" + e.ID
	w = phoneGet(h, thumb, header("Sec-Fetch-Dest", "image"))
	if w.Code != 200 || w.Header().Get(PolicyHeader) != string(PolicyPart) || w.Header().Get("Content-Type") != "image/png" || w.Body.String() != string(pngFile) {
		t.Errorf("thumbnail: %d %v", w.Code, w.Header())
	}
	for name, mods := range map[string][]func(*http.Request){
		"document":   {header("Sec-Fetch-Dest", "document")},
		"no dest":    nil,
		"navigation": {navigate},
	} {
		if w := phoneGet(h, thumb, mods...); w.Code != http.StatusForbidden || w.Header().Get(PolicyHeader) != "data" {
			t.Errorf("thumbnail to %s: %d %q", name, w.Code, w.Header().Get(PolicyHeader))
		}
	}
	if w := doPhone(h, "HEAD", thumb, "", withPhoneCookie(phoneToken), header("Sec-Fetch-Dest", "image")); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("thumbnail HEAD: %d", w.Code)
	}
	if w := phoneSend(h, "/outbox/"+draftHex+"/discard", nil); w.Code != 200 || exists(draftDir(fx.s, draftHex)) {
		t.Errorf("discard: %d", w.Code)
	}
}

// cutBody says when reading a request's body failed, before its end.
type cutBody struct {
	io.ReadCloser
	at chan<- time.Time
}

func (b *cutBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		select {
		case b.at <- time.Now():
		default:
		}
	}
	return n, err
}

// The phone listener's deadlines for its two long routes (section 6),
// over HTTP/1.1 and HTTP/2 with the listener's own limits: a file whose
// body takes longer than them goes up; a send whose body does, and whose
// gmi then takes longer still, is answered; and each is cut off at its
// route's Wait. Another route is cut off at the listener's limit.
func TestPhoneLongRouteDeadlines(t *testing.T) {
	t.Parallel()
	for _, h2 := range []bool{false, true} {
		testmem.Bubble(t, func(t *testing.T) {
			const past = phoneLimit + time.Millisecond
			fx := newTagFixture(t)
			h := fx.s.PhoneHandler(pairedPhone())
			cuts := make(chan time.Time, 1)
			ts := memServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Body = &cutBody{r.Body, cuts}
				h.ServeHTTP(w, r)
			}), h2, true)
			// post is the answer, "" for none, and when it came, from the
			// request's start.
			post := func(target, ctype string, body io.Reader) (status int, answer string, took time.Duration) {
				t.Helper()
				req, _ := http.NewRequest("POST", ts.URL+target, body)
				req.Host = phoneHost
				req.Header.Set("Sec-Fetch-Site", "same-origin")
				req.Header.Set("Origin", phoneOrigin)
				req.Header.Set("Content-Type", ctype)
				req.Header.Set("Accept", "application/json")
				req.AddCookie(&http.Cookie{Name: PhoneCookie, Value: phoneToken})
				start := time.Now()
				resp, err := ts.Client().Do(req)
				if err != nil {
					return 0, "", time.Since(start)
				}
				defer resp.Body.Close()
				if (resp.ProtoMajor == 2) != h2 {
					t.Fatalf("h2 %v: %s", h2, resp.Proto)
				}
				b, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, string(b), time.Since(start)
			}
			answered := func(what, want string, at time.Duration, status int, answer string, took time.Duration) {
				t.Helper()
				if status != 200 || !strings.Contains(answer, want) || took != at {
					t.Errorf("h2 %v: %s: %d %q after %v, want an answer at %v", h2, what, status, answer, took, at)
				}
			}
			// cut has the time from the server: over HTTP/1.1 a client whose
			// connection closed still waits for its own body to end.
			cut := func(what string, at time.Duration, target, ctype, body string, rest time.Duration) {
				t.Helper()
				start := time.Now()
				status, answer, _ := post(target, ctype, late(body, rest))
				synctest.Wait() // the client can hear of it, at the same instant, first
				select {
				case end := <-cuts:
					if took := end.Sub(start); status == 200 || took != at {
						t.Errorf("h2 %v: %s: cut off at %v, want %v; answered %d %q", h2, what, took, at, status, answer)
					}
				default:
					t.Errorf("h2 %v: %s: never cut off; answered %d %q", h2, what, status, answer)
				}
			}
			const form = "application/x-www-form-urlencoded"

			file := strings.Repeat("a file that takes its time\n", 200)
			status, answer, took := post("/outbox/"+draftHex+"?name=slow.txt", "text/plain", late(file, past))
			answered("an upload", shaHex([]byte(file)), past, status, answer, took)
			cut("an upload that never ends", 10*time.Minute, "/outbox/"+draftHex+"?name=never.txt", "text/plain", file, time.Hour)

			fx.sync.onSend = func() { time.Sleep(past) }
			status, answer, took = post("/send", form, late(draftForm(t, fx.s, 1).Encode(), past))
			answered("a send", `"state":"sent"`, 2*past, status, answer, took)
			// The body at once, and gmi past the write limit: the answer is
			// still written.
			status, answer, took = post("/send", form, strings.NewReader(draftForm(t, fx.s, 3).Encode()))
			answered("a slow send", `"state":"sent"`, past, status, answer, took)
			fx.sync.onSend = nil
			cut("a send that never ends", 5*time.Minute, "/send", form, draftForm(t, fx.s, 4).Encode(), time.Hour)

			// The settle has the listener's own.
			settling := draftForm(t, fx.s, 2).Encode()
			status, answer, took = post("/send/settle", form, late(settling, phoneLimit-time.Millisecond))
			answered("a settle in time", `"state":`, phoneLimit-time.Millisecond, status, answer, took)
			cut("a settle", phoneLimit, "/send/settle", form, settling, past)
		})
	}
}

// deadlineRecorder records the deadlines http.ResponseController sets, or
// refuses them.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	read, write       time.Time
	readErr, writeErr error
}

func (d *deadlineRecorder) SetReadDeadline(t time.Time) error {
	if d.readErr == nil {
		d.read = t
	}
	return d.readErr
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	if d.writeErr == nil {
		d.write = t
	}
	return d.writeErr
}

// Exactly POST /send and POST /outbox/{draft} outlast the listener's own
// limits, each by its route's Wait, set from now; every other route of the
// table, on the phone or not, gets none; a Wait no longer than the
// listener's changes nothing; an upload's deadlines wait for a valid draft
// id. A controller that refuses says which, in a fixed category.
func TestPhoneDeadlines(t *testing.T) {
	// Serial: reads back the process's log.
	var long []string
	for i := range Routes {
		rt := &Routes[i]
		if phoneLongRoute(rt) {
			long = append(long, rt.Method+" "+rt.Pattern)
			if rt.Wait <= PhoneWriteWait || !rt.Phone {
				t.Errorf("%s %s: Wait %v", rt.Method, rt.Pattern, rt.Wait)
			}
		}
		r := httptest.NewRequest(rt.Method, samplePath(rt.Pattern), nil)
		r.SetPathValue("draft", draftHex)
		d := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		before := time.Now()
		phoneDeadlines(rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(d, r)
		after := time.Now()
		switch {
		case !phoneLongRoute(rt):
			if !d.read.IsZero() || !d.write.IsZero() {
				t.Errorf("%s %s: deadlines set", rt.Method, rt.Pattern)
			}
		default:
			for _, at := range []time.Time{d.read, d.write} {
				if at.Before(before.Add(rt.Wait)) || at.After(after.Add(rt.Wait)) {
					t.Errorf("%s %s: deadline %v from now, want %v", rt.Method, rt.Pattern, at.Sub(before), rt.Wait)
				}
			}
		}
	}
	if want := []string{"POST /send", "POST /outbox/{draft}"}; !reflect.DeepEqual(long, want) {
		t.Errorf("long routes %v, want %v", long, want)
	}

	serve := func(rt *Route, target, draft string, d *deadlineRecorder) {
		r := httptest.NewRequest(rt.Method, target, nil)
		r.SetPathValue("draft", draft)
		phoneDeadlines(rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(d, r)
	}
	for _, wait := range []time.Duration{0, time.Second, PhoneWriteWait} {
		d := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		serve(&Route{Method: "POST", Pattern: "/send", Wait: wait}, "/send", "", d)
		if !d.read.IsZero() || !d.write.IsZero() {
			t.Errorf("a Wait of %v set deadlines", wait)
		}
	}
	upload := &Route{Method: "POST", Pattern: "/outbox/{draft}", Wait: 10 * time.Minute}
	for _, draft := range []string{"nothex", strings.ToUpper(draftHex), draftHex + "0"} {
		d := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		serve(upload, "/outbox/"+draft, draft, d)
		if !d.read.IsZero() || !d.write.IsZero() {
			t.Errorf("draft %q: deadlines set", draft)
		}
	}

	refused := errors.New("not supported")
	for _, c := range []struct {
		read, write error
		kept        string
	}{
		{refused, nil, "read deadline"},
		{nil, refused, "write deadline"},
		{refused, refused, "read and write deadlines"},
	} {
		var logs strings.Builder
		log.SetOutput(&logs)
		d := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder(), readErr: c.read, writeErr: c.write}
		serve(upload, "/outbox/"+draftHex+"?name=secret.txt", draftHex, d)
		log.SetOutput(os.Stderr)
		if want := "phone: POST /outbox/{draft} keeps the listener's " + c.kept + ": not extended\n"; !strings.HasSuffix(logs.String(), want) ||
			strings.Count(logs.String(), "\n") != 1 || strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), draftHex) {
			t.Errorf("log %q, want %q", logs.String(), want)
		}
	}
}

// The deadlines are set only past the guard: a sessionless POST /send, and
// a session's upload to a draft id that isn't one (refused unread), are
// drained under the listener's own read limit, not the route's Wait. The
// body never ends, so only a limit closes the connection.
func TestPhoneDeadlinesAfterAdmission(t *testing.T) {
	t.Parallel()
	testmem.Bubble(t, func(t *testing.T) {
		fx := newTagFixture(t)
		ts := memServer(t, fx.s.PhoneHandler(pairedPhone()), false, true)
		for _, c := range []struct {
			name, target, cookie string
			status               int
		}{
			{"sessionless send", "/send", "", 403},
			{"an upload to a bad draft", "/outbox/nothex?name=a.txt", PhoneCookie + "=" + phoneToken, 404},
		} {
			nc, err := ts.Client().Transport.(*http.Transport).DialContext(t.Context(), "tcp", ts.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			conn := tls.Client(nc, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
			head := "POST " + c.target + " HTTP/1.1\r\nHost: " + phoneHost + "\r\nSec-Fetch-Site: same-origin\r\nOrigin: " + phoneOrigin +
				"\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 1280\r\n"
			if c.cookie != "" {
				head += "Cookie: " + c.cookie + "\r\n"
			}
			start := time.Now()
			if _, err := io.WriteString(conn, head+"\r\n"+strings.Repeat("a", 64)); err != nil {
				t.Fatal(err)
			}
			conn.SetReadDeadline(start.Add(time.Hour))
			b, err := io.ReadAll(conn)
			took := time.Since(start)
			conn.Close()
			// net/http drains the body before it writes the refusal, so the
			// connection may close with no answer at all.
			if len(b) > 0 && !strings.HasPrefix(string(b), fmt.Sprintf("HTTP/1.1 %d ", c.status)) || took != phoneLimit {
				t.Errorf("%s: closed after %v (%v), want %v: %.40q", c.name, took, err, phoneLimit, b)
			}
		}
	})
}

// Origin, exactly the listener's, on every phone POST: missing, foreign
// and null are refused before the phone is looked up.
func TestPhonePostOrigin(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	f := pairedPhone()
	h := fx.s.PhoneHandler(f)
	n := 0
	for i := range Routes {
		rt := &Routes[i]
		if !onPhone(rt) || rt.Method != "POST" {
			continue
		}
		n++
		for _, origin := range []string{"", "https://evil.example", "null", "http://" + phoneHost} {
			before := f.identifies.Load()
			w := doPhone(h, "POST", samplePath(rt.Pattern), "", withPhoneCookie(phoneToken), func(r *http.Request) {
				if origin == "" {
					r.Header.Del("Origin")
				} else {
					r.Header.Set("Origin", origin)
				}
			})
			if w.Code != 403 || !strings.Contains(w.Body.String(), "cross-origin request refused") || f.identifies.Load() != before {
				t.Errorf("POST %s, Origin %q: %d %q", rt.Pattern, origin, w.Code, w.Body.String())
			}
		}
	}
	if n < 10 {
		t.Errorf("%d POST routes on the phone", n)
	}
}

// The session on every phone route but the Pairing ones: a same-origin
// request without it, not a navigation, is refused.
func TestPhoneSessionRoutes(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	n := 0
	for i := range Routes {
		rt := &Routes[i]
		if !onPhone(rt) || rt.Pairing {
			continue
		}
		n++
		w := doPhone(h, rt.Method, samplePath(rt.Pattern), "")
		if w.Code != 403 || !strings.Contains(w.Body.String(), "no session") {
			t.Errorf("%s %s: %d %q", rt.Method, rt.Pattern, w.Code, w.Body.String())
		}
	}
	if n < 20 {
		t.Errorf("%d session routes on the phone", n)
	}
}

// JSON on a form's route is the phone's alone: the desk's checker, which
// a client daemon's Admit runs on every upstream answer, refuses a phone's
// JSON answer to POST /send; the phone's takes it.
func TestFormRouteJSON(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	w := phoneSend(fx.s.PhoneHandler(pairedPhone()), "/send", draftForm(t, fx.s, 1))
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("send: %d %v", w.Code, w.Header())
	}
	var rt *Route
	for i := range Routes {
		if Routes[i].Method == "POST" && Routes[i].Pattern == "/send" {
			rt = &Routes[i]
		}
	}
	if err := (Checker{Origin: phoneOrigin, Phone: true}).Check(rt, w.Code, w.Header(), nil); err != nil {
		t.Errorf("phone: %v", err)
	}
	if err := (Checker{Origin: "http://" + host}).Check(rt, w.Code, w.Header(), nil); err == nil || !strings.Contains(err.Error(), "JSON on /send off the phone") {
		t.Errorf("desk: %v", err)
	}
}
