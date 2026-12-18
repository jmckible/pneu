package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/gmi"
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
	fake, err := filepath.Abs("../../testdata/fakegmi/gmi")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	gmiLog := filepath.Join(root, "gmi.log")
	t.Setenv("FAKEGMI_LOG", gmiLog)
	t.Setenv("FAKEGMI_EXIT", "0")
	t.Setenv("FAKEGMI_OUTPUT", "")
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
	time.AfterFunc(200*time.Millisecond, cancel)
	if w := postSend(fx.s, v, func(r *http.Request) { *r = *r.WithContext(ctx) }); w.Code != http.StatusServiceUnavailable ||
		parseForm(t, w.Body.String()).err != msgBusy {
		t.Errorf("cancelled while waiting: %d", w.Code)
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
	// No result: the server stopped mid-send.
	v = next()
	fx.sync.onSend = func() { panic(http.ErrAbortHandler) }
	func() {
		defer func() { recover() }()
		phoneSend(h, "/send", v)
	}()
	fx.sync.onSend = nil
	restarted, err := OpenSendLog(fx.s.Sends.dir) // a new process on the same log
	if err != nil {
		t.Fatal(err)
	}
	fx.s.Sends = restarted
	expect(t, "no result, replayed", phoneSend(h, "/send", v), 409, map[string]any{"state": "maybe"})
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
	for _, id := range []string{"", "x", "<0123@pneu.example>"} {
		v = next()
		v.Set("message_id", id)
		refused("message id "+id, phoneSend(h, "/send", v), 400, "Bad Message-ID.")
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
	fx := newTagFixture(t)
	at := func(day, hour, minute int) func() time.Time {
		return func() time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, time.Local) }
	}
	for _, c := range []struct {
		first, second func() time.Time
		when          string
	}{
		{at(17, 14, 2), at(17, 15, 0), "at 14:02"},
		{at(16, 23, 30), at(17, 0, 30), "yesterday at 23:30"},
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
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	n := 0
	next := func() url.Values { n++; return draftForm(t, fx.s, n) }
	settle := func(v url.Values, mods ...func(*http.Request)) *httptest.ResponseRecorder {
		return phoneSend(h, "/send/settle", v, mods...)
	}

	// Nothing recorded: closed, with a new id for the draft.
	v := next()
	a := answerOf(t, settle(v))
	id, _ := a["id"].(string)
	if len(a) != 2 || a["state"] != "not-sent" || !generatedIDRE.MatchString(id) || id == v.Get("message_id") {
		t.Fatalf("nothing: %v", a)
	}
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != sendClosed {
		t.Fatalf("not closed: %+v", rec)
	}
	expect(t, "closed", settle(v), 200, map[string]any{"state": "closed"})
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
		expect(t, c.state, settle(v), 200, map[string]any{"state": c.state})
	}
	// Rejected: nothing went out, so closed with a new id.
	v = next()
	setSend(fx, "", fmt.Errorf("%w: %w", gmi.ErrBusy, context.DeadlineExceeded))
	phoneSend(h, "/send", v)
	setSend(fx, "", nil)
	if a := answerOf(t, settle(v)); a["state"] != "not-sent" {
		t.Errorf("rejected: %v", a)
	}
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

	// A draft naming a file the outbox never had is settled all the same:
	// the outbox isn't read.
	v = next()
	v.Set("files", `[{"id":"`+strings.Repeat("0c", 32)+`","name":"never.txt","type":"text/plain","size":3,"inline":false}]`)
	if a := answerOf(t, settle(v)); a["state"] != "not-sent" || exists(draftDir(fx.s, draftOf(v.Get("message_id")))) {
		t.Errorf("files: %v", a)
	}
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
	v = next()
	v.Del("to")
	v.Del("cc")
	refused("no recipients", settle(v), 400, "No recipients.")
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
	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	for _, target := range []string{"/compose?account=personal", "/reply/personal/" + url.PathEscape(cabin3), "/reply/personal/" + url.PathEscape(cabin3) + "?all=1"} {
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
		}
	}
}

// The outbox on the phone: an upload and the ids held as on the desk, and
// the thumbnail an image load only (section 7): to any other destination,
// to a HEAD and to a launch, refused.
func TestPhoneOutboxThumbnail(t *testing.T) {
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

// trickle is a body that arrives in pieces, gap apart.
func trickle(body string, pieces int, gap time.Duration) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		step := (len(body) + pieces - 1) / pieces
		for i := 0; i < len(body); i += step {
			time.Sleep(gap)
			if _, err := pw.Write([]byte(body[i:min(i+step, len(body))])); err != nil {
				return
			}
		}
		pw.Close()
	}()
	return pr
}

// The phone listener's deadlines for its two long routes (section 6),
// over HTTP/1.1 and HTTP/2 with the listener's limits shortened: a file
// whose body takes longer than them goes up; a send whose body does, and
// whose gmi then takes longer still, is answered. Another route keeps the
// listener's limits.
func TestPhoneLongRouteDeadlines(t *testing.T) {
	const limit = 300 * time.Millisecond
	for _, h2 := range []bool{false, true} {
		fx := newTagFixture(t)
		ts := httptest.NewUnstartedServer(fx.s.PhoneHandler(pairedPhone()))
		ts.EnableHTTP2 = h2
		ts.Config.ReadTimeout = limit
		ts.Config.WriteTimeout = limit
		ts.StartTLS()
		client := ts.Client()
		post := func(target, ctype string, body io.Reader) (*http.Response, string, error) {
			req, _ := http.NewRequest("POST", ts.URL+target, body)
			req.Host = phoneHost
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("Origin", phoneOrigin)
			req.Header.Set("Content-Type", ctype)
			req.Header.Set("Accept", "application/json")
			req.AddCookie(&http.Cookie{Name: PhoneCookie, Value: phoneToken})
			resp, err := client.Do(req)
			if err != nil {
				return nil, "", err
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if (resp.ProtoMajor == 2) != h2 {
				t.Fatalf("h2 %v: %s", h2, resp.Proto)
			}
			return resp, string(b), err
		}

		file := strings.Repeat("a file that takes its time\n", 200)
		start := time.Now()
		resp, body, err := post("/outbox/"+draftHex+"?name=slow.txt", "text/plain", trickle(file, 8, limit/2))
		if err != nil || resp.StatusCode != 200 || !strings.Contains(body, shaHex([]byte(file))) || time.Since(start) < 2*limit {
			t.Errorf("h2 %v: upload: %v %v %q after %v", h2, err, resp, body, time.Since(start))
		}

		var slept atomic.Bool
		fx.sync.onSend = func() { time.Sleep(2 * limit); slept.Store(true) }
		v := draftForm(t, fx.s, 1)
		resp, body, err = post("/send", "application/x-www-form-urlencoded", trickle(v.Encode(), 4, limit/2))
		if err != nil || resp.StatusCode != 200 || !strings.Contains(body, `"state":"sent"`) || !slept.Load() {
			t.Errorf("h2 %v: send: %v %v %q", h2, err, resp, body)
		}
		// The body at once, and gmi past the write limit: the answer is
		// still written.
		slept.Store(false)
		resp, body, err = post("/send", "application/x-www-form-urlencoded", strings.NewReader(draftForm(t, fx.s, 3).Encode()))
		if err != nil || resp.StatusCode != 200 || !strings.Contains(body, `"state":"sent"`) || !slept.Load() {
			t.Errorf("h2 %v: a slow send: %v %v %q", h2, err, resp, body)
		}
		fx.sync.onSend = nil

		// The settle has the listener's own: its body is cut off.
		resp, body, err = post("/send/settle", "application/x-www-form-urlencoded", trickle(draftForm(t, fx.s, 2).Encode(), 4, limit))
		if err == nil && resp.StatusCode == 200 {
			t.Errorf("h2 %v: a settle outlived the listener's read limit: %q", h2, body)
		}
		ts.Close()
	}
}
