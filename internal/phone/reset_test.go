package phone

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptrace"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/web"
	"github.com/jmckible/pneu/internal/webpush/webpushtest"
)

// markHandler answers each admitted request with the reset mark Identify
// gave it.
func markHandler(s *Server) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.Identify(r)
		if !ok {
			http.Error(w, "no", 403)
			return
		}
		io.WriteString(w, id.Reset)
	})
}

// markOf is the mark the next request on c is identified with, and
// whether it went over a connection c had already used.
func markOf(t *testing.T, c *http.Client) (string, bool) {
	t.Helper()
	reused := false
	r := req("GET", "/", "")
	r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { reused = i.Reused }}))
	resp, body := do(t, c, r)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	return body, reused
}

// markFor is the mark r's pairing has after n resets: the first 16 hex
// digits of SHA-256 over the domain and r's session hash, a dot, n.
func markFor(r Record, n int) string {
	sum := sha256.Sum256([]byte("pneu-reset-mark\x00" + r.Session))
	return hex.EncodeToString(sum[:8]) + "." + strconv.Itoa(n)
}

func (h *harness) record(t *testing.T, name string) Record {
	t.Helper()
	r, ok := h.s.recordNamed(name)
	if !ok {
		t.Fatalf("no record %s", name)
	}
	return r
}

func (h *harness) mark(name string) string {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.markLocked(*h.s.file.Lookup(name))
}

func (h *harness) resetsFile(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(h.store.path(ResetsFile))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return b
}

// restart closes h's server and starts another on the same store, as a
// new pneu would, serving handler.
func (h *harness) restart(handler func(*Server) http.Handler) {
	h.t.Helper()
	if err := h.s.Close(); err != nil {
		h.t.Fatal(err)
	}
	s := New(Config{API: h.api, Port: port, Store: h.store, Handler: handler})
	s.listen = h.s.listen
	s.reconcile, s.sweep, s.closeWait = h.s.reconcile, h.s.sweep, h.s.closeWait
	h.s = s
	h.start()
	h.waitState(control.PhoneListening)
}

func without(rs []Record, name string) []Record {
	var out []Record
	for _, r := range rs {
		if r.Name != name {
			out = append(out, r)
		}
	}
	return out
}

// The mark names the pairing and its count; a reset moves it
// on the very next request of a connection already open, leaving that
// connection open, and moves no other phone's.
func TestResetMark(t *testing.T) {
	h := newHarness(t, markHandler)
	h.start()
	h.pairPhone("iphone", token)
	h.reload(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: "ipad", Node: otherNode, State: Paired, Session: SHA("other"), Added: added().Add(-time.Hour)})
		return nil
	})
	h.waitState(control.PhoneListening)
	rec := h.record(t, "iphone")
	c := h.client(false)
	if m, _ := markOf(t, c); m != markFor(rec, 0) {
		t.Fatalf("the first mark %q", m)
	}
	if b := h.resetsFile(t); b != nil {
		t.Fatalf("resets.json written before any reset:\n%s", b)
	}
	h.s.mu.Lock()
	open := maps.Clone(h.s.conns)
	h.s.mu.Unlock()
	if len(open) != 1 {
		t.Fatalf("%d connections", len(open))
	}
	for i := 1; i <= 3; i++ {
		if err := h.s.Reset("iphone"); err != nil {
			t.Fatal(err)
		}
		m, reused := markOf(t, c)
		if m != markFor(rec, i) || !reused {
			t.Fatalf("after reset %d: %q, reused %v", i, m, reused)
		}
	}
	h.s.mu.Lock()
	same := maps.Equal(open, h.s.conns)
	for c := range h.s.conns {
		same = same && !c.revoked
	}
	h.s.mu.Unlock()
	if !same {
		t.Fatal("a reset closed or revoked a connection")
	}
	if m := h.mark("ipad"); m != markFor(h.record(t, "ipad"), 0) {
		t.Fatalf("the other phone's mark %q", m)
	}
	m, err := parseResets(h.resetsFile(t))
	if err != nil || len(m) != 1 || m["iphone"] != (resetEntry{SHA(token), 3}) {
		t.Fatalf("%+v %v", m, err)
	}
}

// A paired phone only: no record, and a record still pairing, are refused
// with nothing written or armed.
func TestResetRefused(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.reload(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: "ipad", Node: otherNode, State: Pairing, Code: SHA("code"), Expires: time.Now().UTC().Truncate(time.Second).Add(CodeTTL), Added: added()})
		return nil
	})
	for _, name := range []string{"iphone", "ipad"} {
		if err := h.s.Reset(name); err == nil || !strings.Contains(err.Error(), "no paired phone named "+name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	h.s.mu.Lock()
	armed := len(h.s.clear)
	h.s.mu.Unlock()
	if armed != 0 || h.resetsFile(t) != nil {
		t.Fatal("a refused reset armed or wrote")
	}
}

// The count outlives a restart; the arm, held in memory, doesn't.
func TestResetRestart(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	for range 2 {
		if err := h.s.Reset("iphone"); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := web.New(nil, "pneu.localhost:7317", "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	h.restart(func(s *Server) http.Handler { return ws.PhoneHandler(s) })
	resp, _ := do(t, h.client(false), req("GET", "/", "", session, nav))
	if resp.StatusCode != 200 || resp.Header.Get("Clear-Site-Data") != "" {
		t.Fatalf("after the restart: %d %v", resp.StatusCode, resp.Header)
	}
	if m := h.mark("iphone"); m != markFor(h.record(t, "iphone"), 2) {
		t.Fatalf("the mark after the restart %q", m)
	}
}

// A write that fails changes nothing: the error is the command's, the
// mark and the file are as they were, and nothing is armed.
func TestResetWriteFails(t *testing.T) {
	h := newHarness(t, markHandler)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	if err := h.s.Reset("iphone"); err != nil {
		t.Fatal(err)
	}
	id := web.PhoneID{Name: "iphone", Paired: true, Session: SHA(token)}
	h.s.TakeClearSite(id)
	before := h.resetsFile(t)
	h.s.rmu.Lock()
	h.s.writeResets = func(string, []byte) error { return errors.New("disk full") }
	h.s.rmu.Unlock()
	err := h.s.Reset("iphone")
	if err == nil || !strings.Contains(err.Error(), "nothing changed") {
		t.Fatalf("%v", err)
	}
	if m, _ := markOf(t, h.client(false)); m != markFor(h.record(t, "iphone"), 1) {
		t.Fatalf("the mark after a failed write %q", m)
	}
	if !bytes.Equal(h.resetsFile(t), before) {
		t.Fatal("the file changed")
	}
	if h.s.TakeClearSite(id) {
		t.Fatal("a failed write armed the clearing")
	}
}

// A panic in a reset is the outcome unknown once the write has begun,
// since the count may be on disk; before it, the internal error, with
// nothing written.
func TestResetPanics(t *testing.T) {
	t.Run("before the write", func(t *testing.T) {
		h := newHarness(t, nil)
		h.s.inject = func(at string) { // before start: its loops read it
			if at == "reset" {
				panic("before the write")
			}
		}
		h.start()
		h.pairPhone("iphone", token)
		err := h.s.Reset("iphone")
		if !errors.Is(err, errInternal) || errors.Is(err, control.ErrOutcomeUnknown) {
			t.Fatalf("%v", err)
		}
		if b := h.resetsFile(t); b != nil {
			t.Fatalf("written: %s", b)
		}
	})
	t.Run("after the write", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		h.pairPhone("iphone", token)
		h.s.rmu.Lock()
		h.s.writeResets = func(path string, b []byte) error {
			if err := writeAtomic(path, b); err != nil {
				return err
			}
			panic("after the write")
		}
		h.s.rmu.Unlock()
		err := h.s.Reset("iphone")
		if !errors.Is(err, control.ErrOutcomeUnknown) || !errors.Is(err, errInternal) {
			t.Fatalf("%v", err)
		}
		if back, ok := h.s.readBackResets(); !ok || back["iphone"].Count != 1 {
			t.Fatalf("on disk: %v %v", back, ok)
		}
	})
}

// The bound: the reset that would reach MaxResets is refused, with
// nothing changed.
func TestResetBound(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.s.rmu.Lock()
	h.s.mu.Lock()
	h.s.resets = resetsMap{"iphone": {SHA(token), MaxResets - 2}}
	h.s.mu.Unlock()
	h.s.rmu.Unlock()
	if err := h.s.Reset("iphone"); err != nil {
		t.Fatal(err)
	}
	err := h.s.Reset("iphone")
	if err == nil || !strings.Contains(err.Error(), "pneu phone remove iphone, then add it again") {
		t.Fatalf("%v", err)
	}
	if m, _ := parseResets(h.resetsFile(t)); m["iphone"].Count != MaxResets-1 {
		t.Fatalf("%+v", m)
	}
}

// A removal and a re-pairing drop the pairing's entry before the reload's
// ack, as they drop its subscriptions; a phone paired again under the
// same name has a session of its own, so its mark is none of the old
// one's, even in the same second.
func TestResetDropped(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.reload(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: "ipad", Node: otherNode, State: Paired, Session: SHA("other"), Added: added()})
		return nil
	})
	for _, n := range []string{"iphone", "ipad"} {
		if err := h.s.Reset(n); err != nil {
			t.Fatal(err)
		}
	}
	oldMark := h.mark("iphone")

	// Paired again: the same name, node and added time, another session.
	h.reload(func(f *File) error {
		f.Lookup("iphone").Session = SHA("again")
		return nil
	})
	m, _ := parseResets(h.resetsFile(t))
	if _, ok := m["iphone"]; ok || len(m) != 1 {
		t.Fatalf("after re-pairing: %+v", m)
	}
	if newMark := h.mark("iphone"); newMark == oldMark || newMark != markFor(h.record(t, "iphone"), 0) {
		t.Fatalf("the re-paired mark %q, the old %q", newMark, oldMark)
	}

	h.reload(func(f *File) error {
		f.Phones = without(f.Phones, "ipad")
		return nil
	})
	if m, _ := parseResets(h.resetsFile(t)); len(m) != 0 {
		t.Fatalf("after removal: %+v", m)
	}
	h.s.mu.Lock()
	n := len(h.s.resets)
	h.s.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d entries in memory", n)
	}
}

// An entry for a pairing no longer in phones.json is dropped at start.
func TestResetDroppedAtStart(t *testing.T) {
	h := newHarness(t, nil)
	h.update(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: "iphone", Node: phoneNode, State: Paired, Session: SHA(token), Added: added()})
		return nil
	})
	b, err := encodeResets(resetsMap{"iphone": {SHA(token), 2}, "ipad": {SHA("gone"), 1}})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(h.store.path(ResetsFile), b); err != nil {
		t.Fatal(err)
	}
	h.start()
	m, err := parseResets(h.resetsFile(t))
	if err != nil || len(m) != 1 || m["iphone"].Count != 2 {
		t.Fatalf("%+v %v", m, err)
	}
}

// A resets.json that doesn't read leaves the listener up, resets refused,
// the mark unknown, and the file as it was.
func TestResetsUnreadable(t *testing.T) {
	h := newHarness(t, markHandler)
	h.update(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: "iphone", Node: phoneNode, State: Paired, Session: SHA(token), Added: added()})
		return nil
	})
	bad := []byte(`{"version":2,"phones":[]}` + "\n")
	if err := writeAtomic(h.store.path(ResetsFile), bad); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.waitState(control.PhoneListening)
	if err := h.s.Reset("iphone"); !errors.Is(err, errResetsOff) {
		t.Fatalf("%v", err)
	}
	if m, _ := markOf(t, h.client(false)); m != "" {
		t.Fatalf("a mark %q from an unread file", m)
	}
	if !bytes.Equal(h.resetsFile(t), bad) {
		t.Fatal("the file was written over")
	}
}

// resets.json's format: what the daemon writes reads back, and anything
// else is refused whole.
func TestResetsFile(t *testing.T) {
	m := resetsMap{"iphone": {SHA(token), 3}, "ipad": {SHA("x"), MaxResets - 1}}
	b, err := encodeResets(m)
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseResets(b)
	if err != nil || !maps.Equal(back, m) {
		t.Fatalf("%+v %v", back, err)
	}
	if !strings.HasPrefix(string(b), "{\n  \"version\": 1,") || strings.Index(string(b), `"ipad"`) > strings.Index(string(b), `"iphone"`) {
		t.Fatalf("not as written:\n%s", b)
	}
	if empty, err := parseResets([]byte(`{"phones":[],"version":1}`)); err != nil || len(empty) != 0 {
		t.Fatalf("%v", err)
	}
	good := string(b)
	r := func(old, new string) string { return strings.Replace(good, old, new, 1) }
	var entries []string
	for i := range MaxPhones + 1 {
		n := fmt.Sprintf("p%d", i)
		entries = append(entries, `{"name":"`+n+`","session":"`+SHA(n)+`","count":1}`)
	}
	tooMany := `{"version":1,"phones":[` + strings.Join(entries, ",") + `]}`
	if m, err := parseResets([]byte(`{"version":1,"phones":[` + strings.Join(entries[:MaxPhones], ",") + `]}`)); err != nil || len(m) != MaxPhones {
		t.Fatalf("MaxPhones distinct phones: %d %v", len(m), err)
	}
	for name, bad := range map[string]string{
		"empty":          ``,
		"null":           `null`,
		"trailing":       good + `{}`,
		"version 2":      r(`"version": 1`, `"version": 2`),
		"no version":     `{"phones":[]}`,
		"no phones":      `{"version":1}`,
		"phones null":    `{"version":1,"phones":null}`,
		"unknown key":    r(`"version": 1`, `"version": 1, "x": 1`),
		"version twice":  r(`"version": 1`, `"version": 1, "version": 1`),
		"count 0":        r(`"count": 3`, `"count": 0`),
		"count at bound": r(`"count": 999999`, `"count": 1000000`),
		"count negative": r(`"count": 3`, `"count": -3`),
		"count fraction": r(`"count": 3`, `"count": 3.0`),
		"count string":   r(`"count": 3`, `"count": "3"`),
		"count null":     r(`"count": 3`, `"count": null`),
		"field missing": r(`,
      "count": 3`, ``),
		"field twice":     r(`"count": 3`, `"count": 3, "count": 3`),
		"extra field":     r(`"count": 3`, `"count": 3, "added": 1`),
		"bad name":        r(`"iphone"`, `"iPhone"`),
		"bad session":     r(SHA(token), strings.ToUpper(SHA(token))),
		"short session":   r(SHA(token), "ab"),
		"phone twice":     r(`"ipad"`, `"iphone"`),
		"not an object":   r(`"phones": [`, `"phones": [1,`),
		"too many phones": tooMany,
	} {
		if _, err := parseResets([]byte(bad)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

// The daemon reads at most MaxResetsFile bytes: a longer resets.json, well
// formed but for its length, is the unreadable case at Start.
func TestResetsFileCap(t *testing.T) {
	h := newHarness(t, markHandler)
	h.update(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: "iphone", Node: phoneNode, State: Paired, Session: SHA(token), Added: added()})
		return nil
	})
	b, err := encodeResets(resetsMap{"iphone": {SHA(token), 2}})
	if err != nil {
		t.Fatal(err)
	}
	big := append(b[:len(b)-1:len(b)-1], []byte(strings.Repeat(" ", MaxResetsFile)+"\n")...)
	if _, err := parseResets(big); err != nil {
		t.Fatalf("the oversized file doesn't parse as JSON: %v", err)
	}
	if err := writeAtomic(h.store.path(ResetsFile), big); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.waitState(control.PhoneListening)
	if err := h.s.Reset("iphone"); !errors.Is(err, errResetsOff) {
		t.Fatalf("%v", err)
	}
	if m, _ := markOf(t, h.client(false)); m != "" {
		t.Fatalf("a mark %q from a file past the cap", m)
	}
	if !bytes.Equal(h.resetsFile(t), big) {
		t.Fatal("the file was written over")
	}
}

// A reset is no removal and no re-pairing: the phone's connections stay
// open, its subscriptions (an active one beside a pending replacement)
// and their send in flight, both ledgers in memory and on disk, and
// another phone's pairing in progress are exactly as they were.
func TestResetKeepsPairing(t *testing.T) {
	release := make(chan struct{})
	g := &gateSender{}
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	h := gated(t, g, func(h *harness) {
		h.s.closeWait = 200 * time.Millisecond
		b, err := encodeBuzzed([]buzzEntry{{Phone: "iphone", Session: SHA(tok), Version: 1, Account: "work", Message: msgHash("work", "a@x"), At: at, Out: OutAccepted}})
		if err == nil {
			err = writeAtomic(h.store.path(BuzzedFile), b)
		}
		if err == nil {
			b, err = encodeSick(sickLedger{"work": {Account: "work", State: SickReauth, Since: at, Day: at.Format(time.DateOnly), Count: 1,
				Sends: []sickSend{{Phone: "iphone", Session: SHA(tok), Version: 1, At: at, Out: OutAccepted}}}})
		}
		if err == nil {
			err = writeAtomic(h.store.path(SickFile), b)
		}
		if err != nil {
			t.Fatal(err)
		}
	})
	h.reload(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: "ipad", Node: otherNode, State: Pairing, Code: SHA("code"), Expires: time.Now().UTC().Truncate(time.Second).Add(CodeTTL), Added: added()})
		return nil
	})
	h.waitState(control.PhoneListening)
	c := h.client(false)
	if resp, _ := do(t, c, req("GET", "/", "", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: web.PhoneCookie, Value: tok})
	}, nav)); resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}

	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	h.confirmed(t, a)
	g.mu.Lock()
	g.before = func(n int) {
		if n == 2 {
			<-release
		}
	}
	g.mu.Unlock()
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Last = time.Time{}
	h.s.nmu.Unlock()
	b := h.push.SubscribeUnder(t, h.key.PublicKey())
	if _, err := h.sub(b, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the replacement's send", func() bool { return g.count() == 2 })

	read := func(name string) []byte {
		b, err := os.ReadFile(h.store.path(name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	files := []string{SubsFile, BuzzedFile, SickFile, PairingFile, PhonesFile}
	before := map[string][]byte{}
	for _, name := range files {
		before[name] = read(name)
	}
	type state struct {
		subs    subsMap
		bled    []buzzEntry
		sled    sickLedger
		tries   tries
		jobs    int
		conns   map[*conn]struct{}
		stopped int
	}
	snap := func() state {
		h.s.nmu.Lock()
		st := state{subs: h.s.nsubs.clone(), bled: append([]buzzEntry(nil), h.s.bled...), sled: h.s.sled.clone(), jobs: len(h.s.nsends)}
		for j := range h.s.nsends {
			if j.ctx.Err() != nil {
				st.stopped++
			}
		}
		h.s.nmu.Unlock()
		h.s.pmu.Lock()
		st.tries = *h.s.tries[SHA("code")]
		h.s.pmu.Unlock()
		h.s.mu.Lock()
		st.conns = maps.Clone(h.s.conns)
		for c := range h.s.conns {
			if c.revoked {
				st.stopped++
			}
		}
		h.s.mu.Unlock()
		return st
	}
	was := snap()
	if was.jobs != 1 || len(was.conns) != 1 || was.subs["iphone"].Active == nil || was.subs["iphone"].Pending == nil || len(was.bled) != 1 || len(was.sled) != 1 {
		t.Fatalf("not set up: %+v", was)
	}
	view := h.view(t)

	if err := h.s.Reset("iphone"); err != nil {
		t.Fatal(err)
	}
	if now := snap(); !reflect.DeepEqual(was, now) {
		t.Errorf("in memory:\n%+v\n%+v", was, now)
	}
	for _, name := range files {
		if got := read(name); !bytes.Equal(got, before[name]) {
			t.Errorf("%s changed:\n%s\n%s", name, before[name], got)
		}
	}
	if v := h.view(t); v != view {
		t.Errorf("the view %+v, was %+v", v, view)
	}

	from := len(h.push.Requests())
	close(release)
	if _, err := confirmPending(h.s, "iphone", h.numberSince(t, from)); err != nil {
		t.Fatalf("the replacement after the reset: %v", err)
	}
	if p := h.file(t)["iphone"]; p == nil || p.Active == nil || p.Active.Endpoint != b.Endpoint {
		t.Fatalf("not the replacement after: %+v", p)
	}
}

// The daemon starts on a phone directory a build from before resets.json
// wrote (phones.json version 1, the pairing file, subs.json, no
// resets.json), serves its phone, and leaves every file's bytes as they
// were.
func TestStartOnOlderDirectory(t *testing.T) {
	h := newHarness(t, markHandler)
	sub := webpushtest.New(t).Subscribe(t)
	addedAt := "2026-12-01T10:00:00Z"
	code := SHA("code")
	consent := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
	expires := time.Now().UTC().Truncate(time.Second).Add(CodeTTL).Format(time.RFC3339)
	fixture := map[string]string{
		PhonesFile: `{
  "version": 1,
  "generation": 7,
  "consent": {
    "domain": "` + domain + `",
    "at": "` + consent + `"
  },
  "phones": [
    {
      "name": "iphone",
      "node": "` + phoneNode + `",
      "state": "paired",
      "code": "",
      "expires": "",
      "session": "` + SHA(token) + `",
      "added": "` + addedAt + `"
    },
    {
      "name": "ipad",
      "node": "` + otherNode + `",
      "state": "pairing",
      "code": "` + code + `",
      "expires": "` + expires + `",
      "session": "",
      "added": "` + addedAt + `"
    }
  ]
}
`,
		PairingFile: `{
  "pairings": {
    "` + code + `": {
      "codes": 1,
      "ended": false,
      "numbers": 0,
      "open": false,
      "used": false
    }
  },
  "version": 1
}
`,
		SubsFile: fmt.Sprintf(`{
  "version": 2,
  "phones": [
    {
      "name": "iphone",
      "session": "%s",
      "next": 2,
      "last": "%s",
      "day": "2026-12-01",
      "sends": 1,
      "confirmed": "%s",
      "active": {
        "version": 1,
        "endpoint": "%s",
        "p256dh": "%s",
        "auth": "%s",
        "key": "%s",
        "made": "%s",
        "broken": false
      }
    }
  ]
}
`, SHA(token), addedAt, addedAt, sub.Endpoint, sub.P256DH, sub.Auth, SHA("key"), addedAt),
	}
	for name, b := range fixture {
		if err := writeAtomic(h.store.path(name), []byte(b)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.store.Load(); err != nil {
		t.Fatalf("the fixture's phones.json: %v", err)
	}
	h.start()
	h.waitState(control.PhoneListening)
	if m, _ := markOf(t, h.client(false)); m != markFor(Record{Session: SHA(token)}, 0) {
		t.Fatalf("the mark %q", m)
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	for name, want := range fixture {
		got, err := os.ReadFile(h.store.path(name))
		if err != nil || string(got) != want {
			t.Errorf("%s changed (%v):\n%s\nwas\n%s", name, err, got, want)
		}
	}
	if _, err := os.Stat(h.store.path(ResetsFile)); !os.IsNotExist(err) {
		t.Errorf("resets.json written: %v", err)
	}
}

// ArmClearSite arms the phone's clear only for the session its record is
// paired with now, as pairing's Continue hands it on (the id Identify
// gives a request once the terminal has confirmed the number), and the
// next navigation takes it once.
func TestArmClearSite(t *testing.T) {
	h := newHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := s.Identify(r)
			if !ok {
				http.Error(w, "no", 403)
				return
			}
			if r.URL.Path == "/arm" {
				s.ArmClearSite(id)
			}
			io.WriteString(w, strconv.FormatBool(s.TakeClearSite(id)))
		})
	})
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	c := h.client(false)
	ask := func(path string) string {
		t.Helper()
		resp, body := do(t, c, req("GET", path, ""))
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
		}
		return body
	}
	if got := ask("/arm"); got != "true" {
		t.Fatalf("armed by the paired id: took %s", got)
	}
	if got := ask("/"); got != "false" {
		t.Fatalf("taken twice: %s", got)
	}
	for _, id := range []web.PhoneID{
		{Name: "iphone", Node: phoneNode, Paired: true, Session: SHA("another browser's token")},
		{Name: "iphone", Node: phoneNode, Pairing: strings.Repeat("ab", 32)},
		{Name: "ipad", Node: phoneNode, Paired: true, Session: SHA(token)},
	} {
		h.s.ArmClearSite(id)
		if got := ask("/"); got != "false" {
			t.Fatalf("armed by %+v", id)
		}
	}
}

// ArmClearSite arms a pairing once while its record is live: a second
// Continue arriving after the first's GET / took the arm arms nothing,
// one arriving before (the first 303 lost) leaves the one arm to take, a
// reset still arms, and a new pairing of the name arms again.
func TestArmClearSiteOnce(t *testing.T) {
	h := newHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := s.Identify(r)
			if !ok {
				http.Error(w, "no", 403)
				return
			}
			if strings.HasPrefix(r.URL.Path, "/arm") {
				s.ArmClearSite(id)
			}
			if r.URL.Path == "/armonly" {
				return
			}
			io.WriteString(w, strconv.FormatBool(s.TakeClearSite(id)))
		})
	})
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	c := h.client(false)
	ask := func(path string) string {
		t.Helper()
		resp, body := do(t, c, req("GET", path, ""))
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
		}
		return body
	}
	ask("/armonly")
	ask("/armonly")
	if got := ask("/"); got != "true" {
		t.Fatalf("a press whose 303 was lost, then another: took %s", got)
	}
	if got := ask("/"); got != "false" {
		t.Fatalf("two presses armed twice: took %s", got)
	}
	if got := ask("/arm"); got != "false" {
		t.Fatalf("armed again for the same pairing after its arm was taken: took %s", got)
	}
	if err := h.s.Reset("iphone"); err != nil {
		t.Fatal(err)
	}
	if got := ask("/arm"); got != "true" {
		t.Fatalf("a reset after Continue's arm: took %s", got)
	}
	if got := ask("/arm"); got != "false" {
		t.Fatalf("armed again after a reset's arm was taken: took %s", got)
	}
	h.reload(func(f *File) error {
		f.Lookup("iphone").Session = SHA("again")
		return nil
	})
	if got := ask("/arm"); got != "true" {
		t.Fatalf("a new pairing of the name: took %s", got)
	}
	if got := ask("/arm"); got != "false" {
		t.Fatalf("the new pairing armed twice: took %s", got)
	}
}

// The mark names the pairing, not the second it was made: two pairings of
// one name with the same added time and no resets have different marks,
// each as the shell's MARK reads one.
func TestResetMarkNamesPairing(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	first := h.mark("iphone")
	h.reload(func(f *File) error {
		f.Lookup("iphone").Session = SHA("again")
		return nil
	})
	second := h.mark("iphone")
	shape := regexp.MustCompile(`^[0-9a-f]{16}\.[0-9]{1,7}$`)
	if first == second || !shape.MatchString(first) || !shape.MatchString(second) || !strings.HasSuffix(first, ".0") || !strings.HasSuffix(second, ".0") {
		t.Fatalf("the first pairing's mark %q, the second's %q", first, second)
	}
	if second != markFor(h.record(t, "iphone"), 0) {
		t.Fatalf("the mark %q", second)
	}
}

// A write that fails after its rename has put the new count in place:
// read back, the count is live and the clear armed, and the outcome is
// unknown. One whose file then doesn't read changes nothing in memory.
func TestResetWriteFailsAfterRename(t *testing.T) {
	h := newHarness(t, markHandler)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	rec := h.record(t, "iphone")
	id := web.PhoneID{Name: "iphone", Paired: true, Session: SHA(token)}
	failAfter := func(write []byte) {
		h.s.rmu.Lock()
		h.s.writeResets = func(path string, b []byte) error {
			if write != nil {
				b = write
			}
			if err := writeAtomic(path, b); err != nil {
				return err
			}
			return errors.New("syncing the directory: input/output error")
		}
		h.s.rmu.Unlock()
	}

	failAfter(nil)
	err := h.s.Reset("iphone")
	if !errors.Is(err, control.ErrOutcomeUnknown) || !strings.Contains(err.Error(), "again is safe") {
		t.Fatalf("%v", err)
	}
	if m, _ := markOf(t, h.client(false)); m != markFor(rec, 1) {
		t.Fatalf("the mark after the write's late failure %q", m)
	}
	if m, err := parseResets(h.resetsFile(t)); err != nil || m["iphone"] != (resetEntry{SHA(token), 1}) {
		t.Fatalf("%+v %v", m, err)
	}
	if !h.s.TakeClearSite(id) {
		t.Fatal("the count is in, and the clear isn't armed")
	}

	failAfter([]byte("{}\n"))
	err = h.s.Reset("iphone")
	if err == nil || errors.Is(err, control.ErrOutcomeUnknown) || !strings.Contains(err.Error(), "nothing changed") {
		t.Fatalf("%v", err)
	}
	if m, _ := markOf(t, h.client(false)); m != markFor(rec, 1) {
		t.Fatalf("the mark after a write that didn't read back %q", m)
	}
	if h.s.TakeClearSite(id) {
		t.Fatal("a write that didn't read back armed the clearing")
	}
}

// The clear is armed for a session: a record paired again with another
// session in one reload never takes the old pairing's arm, and
// TakeClearSite gives an arm only to the session it was made for.
func TestResetClearFollowsSession(t *testing.T) {
	const token2 = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0"
	ws, err := web.New(nil, "pneu.localhost:7317", "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, func(s *Server) http.Handler { return ws.PhoneHandler(s) })
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	if err := h.s.Reset("iphone"); err != nil {
		t.Fatal(err)
	}
	if h.s.TakeClearSite(web.PhoneID{Name: "iphone", Paired: true, Session: SHA(token2)}) {
		t.Fatal("taken by another session")
	}
	h.reload(func(f *File) error {
		f.Lookup("iphone").Session = SHA(token2)
		return nil
	})
	visit := func() string {
		t.Helper()
		resp, body := do(t, h.client(false), req("GET", "/", "", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: web.PhoneCookie, Value: token2})
		}, nav))
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		return resp.Header.Get("Clear-Site-Data")
	}
	if v := visit(); v != "" {
		t.Fatalf("the new pairing took the old one's arm: %q", v)
	}
	// An arm left for the old session, as if the generation had kept it,
	// is still not the new session's.
	h.s.mu.Lock()
	h.s.armLocked("iphone", SHA(token))
	h.s.mu.Unlock()
	if v := visit(); v != "" {
		t.Fatalf("the new session took an arm made for the old: %q", v)
	}
	if err := h.s.Reset("iphone"); err != nil {
		t.Fatal(err)
	}
	if v := visit(); v == "" {
		t.Fatal("the new pairing's own reset wasn't taken")
	}
}
