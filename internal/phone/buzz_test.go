package phone

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/web"
	"github.com/jmckible/pneu/internal/webpush"
	"github.com/jmckible/pneu/internal/webpush/webpushtest"
)

// docs/phone.md "As built: step 5b".

// fakeMail is Config.Mail over a table: a message buzzes while it has an
// entry. Every read is counted, and before runs ahead of each.
type fakeMail struct {
	mu     sync.Mutex
	buzz   map[string]web.Buzz
	reads  int
	before func(id string)
}

func (f *fakeMail) read(_ context.Context, account, id string) (web.Buzz, error) {
	f.mu.Lock()
	f.reads++
	before := f.before
	f.mu.Unlock()
	if before != nil {
		before(id)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.buzz[account+"/"+id]
	if !ok {
		return web.Buzz{}, web.ErrNoBuzz
	}
	return b, nil
}

func (f *fakeMail) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func (f *fakeMail) set(account, id string, b *web.Buzz) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b == nil {
		delete(f.buzz, account+"/"+id)
		return
	}
	f.buzz[account+"/"+id] = *b
}

const thread1 = "00000000000000a1"

func ada() *web.Buzz {
	return &web.Buzz{Sender: "Ada Lovelace", Subject: "Lunch on Friday?", Path: "/t/work/" + thread1, Thread: thread1, Badge: 3}
}

// buzzHarness is a notify harness whose phone has a confirmed
// subscription (version 1), mail read from fm, and g in front of its
// sender (nil: none).
func buzzHarness(t *testing.T, g *gateSender, also ...func(*harness)) (*notifyHarness, *fakeMail, *webpushtest.Sub) {
	t.Helper()
	return buzzHarnessOn(t, nil, g, also...)
}

func buzzHarnessOn(t *testing.T, n *testmem.Net, g *gateSender, also ...func(*harness)) (*notifyHarness, *fakeMail, *webpushtest.Sub) {
	t.Helper()
	fm := &fakeMail{buzz: map[string]web.Buzz{}}
	before := func(h *harness) {
		h.s.mail = fm.read
		for _, f := range also {
			f(h)
		}
	}
	var h *notifyHarness
	if g != nil {
		h = gatedOn(t, n, g, before)
	} else {
		h = newNotifyHarnessOn(t, n, before)
	}
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	h.confirmed(t, a)
	return h, fm, a
}

// mailSent is the fake's requests from the from'th on that aren't a
// confirmation's.
func (h *notifyHarness) mailSent(from int) []webpushtest.Request {
	var out []webpushtest.Request
	for _, r := range h.push.Requests()[min(from, len(h.push.Requests())):] {
		if !confirmRE.Match(r.Plaintext) {
			out = append(out, r)
		}
	}
	return out
}

// buzzed is buzzed.json as the daemon wrote it.
func (h *notifyHarness) buzzed(t *testing.T) []buzzEntry {
	t.Helper()
	b, err := os.ReadFile(h.store.path(BuzzedFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	es, err := parseBuzzed(b)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// settled waits for every send to end, then for the dispatcher to have
// nothing queued.
func (h *notifyHarness) settled(t *testing.T) {
	t.Helper()
	waitFor(t, "the dispatcher", func() bool {
		h.s.bmu.Lock()
		defer h.s.bmu.Unlock()
		return len(h.s.bq) == 0 && len(h.s.bstates) == 0 && len(h.s.bkick) == 0 && !h.s.bbusy
	})
	waitFor(t, "the sends to end", func() bool { return h.jobs() == 0 })
}

// An arrival that buzzes is one notification to the active subscription:
// the exact payload, decrypted by the fake; the thread's opaque Topic,
// Urgency high, an hour's TTL; reserved, then accepted, in buzzed.json,
// which names no message; pneu phone list says when. Nothing of the mail
// reaches the log.
func TestBuzzPayload(t *testing.T) {
	logs := captureLog(t)
	h, fm, a := buzzHarness(t, nil)
	fm.set("work", "m1@mail.example", ada())
	from := len(h.push.Requests())
	h.s.Arrived("work", []string{"m1@mail.example"})
	h.settled(t)
	sent := h.mailSent(from)
	if len(sent) != 1 || sent[0].Status != 201 {
		t.Fatalf("sent %+v", sent)
	}
	r := sent[0]
	want := `{"v":1,"title":"Ada Lovelace","body":"Lunch on Friday?","tag":"` + mailTag("work", "m1@mail.example") + `","path":"/t/work/00000000000000a1","badge":3}`
	if string(r.Plaintext) != want {
		t.Fatalf("payload %s\nwant    %s", r.Plaintext, want)
	}
	if r.Path != pathOf(a.Endpoint) || r.Header.Get("Topic") != h.key.Topic("work", thread1) || r.Header.Get("Urgency") != "high" {
		t.Fatalf("headers %v path %s", r.Header, r.Path)
	}
	if ttl := r.Header.Get("TTL"); ttl != "3600" && ttl != "3599" {
		t.Fatalf("TTL %s", ttl)
	}
	es := h.buzzed(t)
	if len(es) != 1 || es[0].Out != OutAccepted || es[0].Phone != "iphone" || es[0].Version != 1 || es[0].Account != "work" || es[0].Message != msgHash("work", "m1@mail.example") {
		t.Fatalf("ledger %+v", es)
	}
	raw, _ := os.ReadFile(h.store.path(BuzzedFile))
	if bytes.Contains(raw, []byte("m1@mail.example")) || bytes.Contains(raw, []byte("Lunch")) {
		t.Fatal("buzzed.json names the message")
	}
	snap, _ := h.store.Load()
	got, err := h.store.Notifications(snap.File, time.Now())
	if err != nil || got["iphone"].Accepted.IsZero() || !strings.Contains(got["iphone"].Words(), "last accepted") {
		t.Fatalf("list: %+v %v", got["iphone"], err)
	}
	for _, secret := range []string{"Ada", "Lunch", "m1@mail.example", thread1, a.Endpoint, pathOf(a.Endpoint)} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("the log has %q:\n%s", secret, logs)
		}
	}
	if !strings.Contains(logs.String(), "phone iphone: the push service accepted a mail notification for work") {
		t.Fatalf("log:\n%s", logs)
	}
}

func pathOf(endpoint string) string {
	i := strings.Index(endpoint[len("https://"):], "/")
	return endpoint[len("https://")+i:]
}

// A message buzzes a device at most once, ever: the same arrival again, a
// burst of it, and after a restart, sends nothing more.
func TestBuzzOncePerDevice(t *testing.T) {
	h, fm, _ := buzzHarness(t, nil)
	fm.set("work", "m1@x", ada())
	from := len(h.push.Requests())
	h.s.Arrived("work", []string{"m1@x", "m1@x"})
	h.s.Arrived("work", []string{"m1@x"})
	h.settled(t)
	h.s.Arrived("work", []string{"m1@x"})
	h.settled(t)
	if n := len(h.mailSent(from)); n != 1 {
		t.Fatalf("%d sends", n)
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	s2 := restartOn(h.harness)
	s2.newSender, s2.mail = h.s.newSender, fm.read
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	s2.Arrived("work", []string{"m1@x"})
	h.s = s2
	h.settled(t)
	if n := len(h.mailSent(from)); n != 1 {
		t.Fatalf("after a restart: %d sends", n)
	}
	// Another message, and the same id on another account, are others.
	fm.set("work", "m2@x", ada())
	fm.set("home", "m1@x", ada())
	s2.Arrived("work", []string{"m2@x"})
	s2.Arrived("home", []string{"m1@x"})
	h.settled(t)
	if n := len(h.mailSent(from)); n != 3 {
		t.Fatalf("others: %d sends", n)
	}
}

// A pending subscription never gets mail: with only a pending one,
// nothing is sent; beside an active one, mail goes to the active one.
func TestBuzzPendingNever(t *testing.T) {
	fm := &fakeMail{buzz: map[string]web.Buzz{}}
	h := newNotifyHarnessWith(t, func(h *harness) { h.s.mail = fm.read })
	fm.set("work", "m1@x", ada())
	p := h.push.SubscribeUnder(t, h.key.PublicKey())
	if _, err := h.sub(p, true); err != nil {
		t.Fatal(err)
	}
	h.number(t)
	from := len(h.push.Requests())
	h.s.Arrived("work", []string{"m1@x"})
	h.settled(t)
	if n := len(h.mailSent(from)); n != 0 || len(h.buzzed(t)) != 0 {
		t.Fatalf("pending only: %d sends, ledger %+v", n, h.buzzed(t))
	}

	h2, fm2, active := buzzHarness(t, nil)
	fm2.set("work", "m1@x", ada())
	h2.s.nmu.Lock()
	h2.s.nsubs["iphone"].Last = time.Time{}
	h2.s.nmu.Unlock()
	pending := h2.push.SubscribeUnder(t, h2.key.PublicKey())
	if _, err := h2.sub(pending, false); err != nil {
		t.Fatal(err)
	}
	from = len(h2.push.Requests())
	h2.numberSince(t, from)
	h2.s.Arrived("work", []string{"m1@x"})
	h2.settled(t)
	sent := h2.mailSent(from)
	if len(sent) != 1 || sent[0].Path != pathOf(active.Endpoint) {
		t.Fatalf("beside an active one: %+v", sent)
	}
}

// The at-send check: what the notification says is read at each
// transmission, and a message that no longer buzzes then is never sent,
// on the first try or on a retry.
func TestBuzzRecheck(t *testing.T) {
	h, fm, _ := buzzHarness(t, nil)
	// Read (or archived, or corrected) before the first transmission.
	from := len(h.push.Requests())
	h.s.Arrived("work", []string{"gone@x"})
	h.settled(t)
	if n := len(h.mailSent(from)); n != 0 {
		t.Fatalf("%d sends", n)
	}
	if es := h.buzzed(t); len(es) != 1 || es[0].Out != OutUnsent {
		t.Fatalf("ledger %+v", es)
	}
	if fm.count() != 1 {
		t.Fatalf("%d reads", fm.count())
	}

	// Between a 503 and the retry.
	fm.set("work", "m1@x", ada())
	h.push.Fail(webpushtest.Failure{Status: 503, Times: 1})
	fm.mu.Lock()
	fm.before = func(string) {
		if len(h.mailSent(from)) == 1 {
			fm.mu.Lock()
			delete(fm.buzz, "work/m1@x")
			fm.mu.Unlock()
		}
	}
	fm.mu.Unlock()
	h.s.Arrived("work", []string{"m1@x"})
	h.settled(t)
	sent := h.mailSent(from)
	if len(sent) != 1 || sent[0].Status != 503 {
		t.Fatalf("sent %+v", sent)
	}
	es := h.buzzed(t)
	if len(es) != 2 || es[1].Out != OutUnsent {
		t.Fatalf("ledger %+v", es)
	}

	// No answer after the request went out: the push service may have it,
	// so it is unknown and never sent again, though the message still
	// buzzes.
	fm.mu.Lock()
	fm.before = nil
	fm.mu.Unlock()
	fm.set("work", "m3@x", ada())
	from = len(h.push.Requests())
	h.push.Fail(webpushtest.Failure{Drop: true, Times: 1})
	h.s.Arrived("work", []string{"m3@x"})
	h.settled(t)
	if es := h.buzzed(t); len(es) != 3 || es[2].Out != OutUnknown {
		t.Fatalf("ledger %+v", es)
	}
	if n := len(h.mailSent(from)); n != 1 {
		t.Fatalf("%d transmissions after a lost answer", n)
	}
}

// A send that provably never left (webpush.CodeNotSent: nothing written)
// is tried again; a 201 then is accepted.
func TestBuzzNotSentRetried(t *testing.T) {
	g := &gateSender{}
	h, fm, _ := buzzHarness(t, g)
	fm.set("work", "m1@x", ada())
	n := g.count()
	g.mu.Lock()
	g.fail = func(i int) error {
		if i == n+1 {
			return &webpush.Error{Op: webpush.OpSend, Code: webpush.CodeNotSent}
		}
		return nil
	}
	g.mu.Unlock()
	from := len(h.push.Requests())
	h.s.Arrived("work", []string{"m1@x"})
	h.settled(t)
	if es := h.buzzed(t); len(es) != 1 || es[0].Out != OutAccepted || g.count() != n+2 || len(h.mailSent(from)) != 1 {
		t.Fatalf("ledger %+v, %d tries, %d sent", es, g.count()-n, len(h.mailSent(from)))
	}
}

// The reservation is on file before the send starts: when it can't be
// written nothing is sent, and at the moment of the send it is there,
// reserved.
func TestBuzzReservedBeforeSend(t *testing.T) {
	g := &gateSender{}
	h, fm, _ := buzzHarness(t, g)
	fm.set("work", "m1@x", ada())
	var fail bool
	var mu sync.Mutex
	h.s.writeLedger = func(p string, b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return errors.New("disk full")
		}
		return writeAtomic(p, b)
	}
	mu.Lock()
	fail = true
	mu.Unlock()
	before := g.count()
	h.s.Arrived("work", []string{"m1@x"})
	h.settled(t)
	if g.count() != before || fm.count() != 0 {
		t.Fatalf("sent without a reservation: %d sends, %d reads", g.count()-before, fm.count())
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	var onFile []buzzEntry
	g.mu.Lock()
	g.before = func(int) { onFile = h.buzzed(t) }
	g.mu.Unlock()
	h.s.Arrived("work", []string{"m1@x"})
	h.settled(t)
	if len(onFile) != 1 || onFile[0].Out != OutReserved {
		t.Fatalf("at the send: %+v", onFile)
	}
	if es := h.buzzed(t); len(es) != 1 || es[0].Out != OutAccepted {
		t.Fatalf("after: %+v", es)
	}
}

// P11's answers, for mail: 410 deletes the active subscription, 400 and
// 401/403 twice mark it broken, 413 drops the message and keeps it, 429
// waits its Retry-After and then goes.
func TestBuzzOutcomes(t *testing.T) {
	for _, c := range []struct {
		name   string
		fail   webpushtest.Failure
		out    string
		active bool
		broken bool
	}{
		{"410", webpushtest.Failure{Status: 410}, OutRefused, false, false},
		{"404", webpushtest.Failure{Status: 404}, OutRefused, false, false},
		{"400", webpushtest.Failure{Status: 400}, OutRefused, true, true},
		{"401 twice", webpushtest.Failure{Status: 401, Times: 2}, OutRefused, true, true},
		{"403 once", webpushtest.Failure{Status: 403, Times: 1}, OutAccepted, true, false},
		{"413", webpushtest.Failure{Status: 413}, OutRefused, true, false},
		{"429", webpushtest.Failure{Status: 429, RetryAfter: "1", Times: 1}, OutAccepted, true, false},
		{"503 twice", webpushtest.Failure{Status: 503, Times: 2}, OutAccepted, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			testmem.Bubble(t, func(t *testing.T) {
				g := &gateSender{}
				h, fm, _ := buzzHarnessOn(t, testmem.New(), g)
				before := g.count()
				fm.set("work", "m1@x", ada())
				h.push.Fail(c.fail)
				h.s.Arrived("work", []string{"m1@x"})
				h.settled(t)
				es := h.buzzed(t)
				if len(es) != 1 || es[0].Out != c.out {
					t.Fatalf("ledger %+v", es)
				}
				f := h.file(t)["iphone"]
				if (f.Active != nil) != c.active || c.active && f.Active.Broken != c.broken {
					t.Fatalf("subscription %+v", f.Active)
				}
				if c.fail.RetryAfter == "1" {
					g.mu.Lock()
					times := g.times[before:]
					g.mu.Unlock()
					if len(times) != 2 || times[1].Sub(times[0]) != time.Second {
						t.Fatalf("sends at %v", times)
					}
				}
			})
		})
	}
}

// Removal, a wake and Close each cancel and join a mail send in flight,
// before they return; what it reserved is never sent again.
func TestBuzzCancelled(t *testing.T) {
	for _, how := range []string{"remove", "wake", "close"} {
		t.Run(how, func(t *testing.T) {
			testmem.Bubble(t, func(t *testing.T) {
				g := &gateSender{}
				h, fm, _ := buzzHarnessOn(t, testmem.New(), g)
				fm.set("work", "m1@x", ada())
				n := g.count()
				let := g.lingering()
				defer let() // or a failure leaves the send for good
				h.s.Arrived("work", []string{"m1@x"})
				waitFor(t, "the send", func() bool { return g.count() == n+1 })
				done := make(chan error, 1)
				switch how {
				case "remove":
					snap := h.update(func(f *File) error { f.Phones = nil; return nil })
					go func() { done <- h.s.Reload(snap.Generation, snap.Hash) }()
				case "wake":
					go func() { h.s.Woke(time.Hour); done <- nil }()
				case "close":
					go func() { done <- h.s.Close() }()
				}
				g.joined(t, done, let)
				if left := h.jobs(); left != 0 {
					t.Fatalf("%d sends still registered", left)
				}
				if g.count() != n+1 {
					t.Fatalf("%d sends", g.count()-n)
				}
				if es := h.buzzed(t); len(es) != 1 || es[0].Out == OutAccepted {
					t.Fatalf("ledger %+v", es)
				}
			})
		})
	}
}

// Bounded: a burst past MaxBuzzSends in flight is dropped, never
// reserved, and so never sent late.
func TestBuzzBounds(t *testing.T) {
	release := make(chan struct{})
	g := &gateSender{}
	h, fm, _ := buzzHarness(t, g)
	n := g.count()
	g.mu.Lock()
	g.before = func(int) { <-release }
	g.mu.Unlock()
	var ids []string
	for i := range MaxBuzzSends + 3 {
		id := fmt.Sprintf("m%d@x", i)
		fm.set("work", id, ada())
		ids = append(ids, id)
	}
	logs := captureLog(t)
	h.s.Arrived("work", ids)
	waitFor(t, "the sends", func() bool { return g.count() == n+MaxBuzzSends })
	close(release)
	h.settled(t)
	if es := h.buzzed(t); len(es) != MaxBuzzSends || g.count() != n+MaxBuzzSends {
		t.Fatalf("%d reserved, %d sent", len(es), g.count()-n)
	}
	if !strings.Contains(logs.String(), "a mail notification for work dropped: 8 sends already in flight") {
		t.Fatalf("log:\n%s", logs)
	}

	// The queue: past MaxBuzzQueue an arrival is counted and dropped.
	// Filled under bmu, so the dispatcher can't take it meanwhile.
	h.s.bmu.Lock()
	h.s.queueLocked("work", slices.Repeat([]string{"q@x"}, MaxBuzzQueue+1))
	n, dropped := len(h.s.bq), h.s.bdrop
	h.s.bmu.Unlock()
	if n != MaxBuzzQueue || dropped != 1 {
		t.Fatalf("%d queued, %d dropped", n, dropped)
	}
	h.s.kickBuzz()
	h.settled(t)
	if !strings.Contains(logs.String(), "1 mail notification(s) dropped") {
		t.Fatalf("log:\n%s", logs)
	}
}

// What a mail notification can carry at every bound fits a push.
func TestBuzzPayloadBound(t *testing.T) {
	b := web.Buzz{Sender: strings.Repeat("\U0001F600", web.BuzzSenderMax), Subject: strings.Repeat("<", web.BuzzSubjectMax),
		Path: "/t/" + strings.Repeat("a", 32) + "/" + strings.Repeat("f", 64), Thread: strings.Repeat("f", 64), Badge: 1 << 30}
	p, err := mailPayload(strings.Repeat("a", 32), strings.Repeat("x", 1000), b)
	if err != nil || len(p) > webpush.MaxPayload {
		t.Fatalf("%d bytes, %v", len(p), err)
	}
	var back payload
	if err := json.Unmarshal(p, &back); err != nil || back.Title != b.Sender || back.Body != b.Subject {
		t.Fatalf("%v %+v", err, back)
	}
	// The worker's tag pattern (phone-worker.js TAG_RE): a tag it
	// refused would show the notification untagged, and a retry would
	// alert twice.
	tagRE := regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	for _, tag := range []string{back.Tag, sickTag(strings.Repeat("A", 32))} {
		if !tagRE.MatchString(tag) {
			t.Errorf("tag %q", tag)
		}
	}
}

// ---- an account going sick ---------------------------------------------------

func pulled(state gmi.State) gmi.Status {
	return gmi.Status{Pulled: true, State: state}
}

// synced is an account whose last sync, in this process, succeeded.
func synced() gmi.Status {
	return gmi.Status{Pulled: true, State: gmi.StateReady, LastSync: time.Now()}
}

// sickSent is the fake's account notifications from the from'th on.
func (h *notifyHarness) sickSent(from int) []string {
	var out []string
	for _, r := range h.mailSent(from) {
		if r.Status == 201 && bytes.Contains(r.Plaintext, []byte(`"tag":"s-`)) {
			out = append(out, string(r.Plaintext))
		}
	}
	return out
}

// One notification per transition into a state that stops mail, with the
// account's name and nothing else; the same state again, across a
// restart too, is none; back to ok is recorded and sends nothing, so the
// next sickness notifies again.
func TestSickTransitions(t *testing.T) {
	h, _, _ := buzzHarness(t, nil)
	from := len(h.push.Requests())
	step := func(st gmi.Status) {
		t.Helper()
		h.s.AccountStatus("work", st)
		h.settled(t)
	}
	step(gmi.Status{State: gmi.StateReauth}) // never pulled: its mail never flowed
	step(synced())
	if got := h.sickSent(from); len(got) != 0 {
		t.Fatalf("%q", got)
	}
	step(pulled(gmi.StateReauth))
	got := h.sickSent(from)
	want := `{"v":1,"title":"pneu","body":"Mail for work has stopped: Gmail refused its access, which has expired or been revoked. Run pneu account auth work at the server.","tag":"` + sickTag("work") + `","path":"/"}`
	if len(got) != 1 || got[0] != want {
		t.Fatalf("%q\nwant %q", got, want)
	}
	reqs := h.mailSent(from)
	if r := reqs[len(reqs)-1]; r.Header.Get("Topic") != h.key.Topic("work", "") || r.Header.Get("Urgency") != "high" {
		t.Fatalf("headers %v", r.Header)
	}
	step(pulled(gmi.StateReauth))
	step(gmi.Status{Pulled: true, State: gmi.StateReauth, Failures: 4})
	if n := len(h.sickSent(from)); n != 1 {
		t.Fatalf("the same state again: %d", n)
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	s2 := restartOn(h.harness)
	s2.newSender = h.s.newSender
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	h.s = s2
	step(pulled(gmi.StateReauth))
	if n := len(h.sickSent(from)); n != 1 {
		t.Fatalf("after a restart: %d", n)
	}
	step(synced())
	if n := len(h.sickSent(from)); n != 1 {
		t.Fatalf("recovered: %d", n)
	}
	b, _ := os.ReadFile(h.store.path(SickFile))
	if l, err := parseSick(b); err != nil || l["work"].State != SickOK {
		t.Fatalf("on file: %+v %v", l, err)
	}
	step(pulled(gmi.StateUnauthorized))
	got = h.sickSent(from)
	if len(got) != 2 || !strings.Contains(got[1], "Mail for work has stopped: its Gmail credentials are gone.") {
		t.Fatalf("%q", got)
	}
	// SickDailyCap: the third transition of the day is the last sent.
	step(synced())
	step(pulled(gmi.StateReauth))
	step(synced())
	step(pulled(gmi.StateReauth))
	if n := len(h.sickSent(from)); n != SickDailyCap {
		t.Fatalf("past the cap: %d", n)
	}
}

func sickTag(account string) string {
	var p payload
	json.Unmarshal(sickPayload(account, SickReauth), &p)
	return p.Tag
}

// Failing is SickAfter of failed syncs since the first of the run this
// listener saw awake; anything shorter, or no run, says nothing.
func TestSicknessOf(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		st      gmi.Status
		failing time.Time
		want    Sickness
	}{
		{gmi.Status{State: gmi.StateReauth}, time.Time{}, ""},
		{gmi.Status{State: gmi.StateUnconfigured}, time.Time{}, ""},
		{pulled(gmi.StateReauth), time.Time{}, SickReauth},
		{pulled(gmi.StateUnauthorized), time.Time{}, SickUnauthorized},
		{pulled(gmi.StateReady), time.Time{}, ""}, // no sync yet in this process
		{gmi.Status{Pulled: true, State: gmi.StateReady, LastSync: now}, time.Time{}, SickOK},
		{pulled(gmi.StatePulling), time.Time{}, ""},
		{gmi.Status{Pulled: true, State: gmi.StateReady, Failures: 1}, now.Add(-SickAfter + time.Second), ""},
		{gmi.Status{Pulled: true, State: gmi.StateReady, Failures: 1}, now.Add(-SickAfter), SickFailing},
		{gmi.Status{Pulled: true, State: gmi.StateReady, Failures: 3}, time.Time{}, ""},
		// The last success long ago (a sleep) counts for nothing.
		{gmi.Status{Pulled: true, State: gmi.StateReady, Failures: 1, LastSync: now.Add(-2 * time.Hour)}, now, ""},
		{gmi.Status{Pulled: true, State: gmi.StateReady, LastErr: errors.New("x")}, time.Time{}, ""},
	} {
		if got := sicknessOf(c.st, now, c.failing); got != c.want {
			t.Errorf("%+v from %v: %q, want %q", c.st, c.failing, got, c.want)
		}
	}
}

// The failing clock runs from the first failure seen awake: after an
// hour asleep one failure is nothing, 30 minutes of them are failing, a
// success clears the run, and a wake starts it again.
func TestSickFailingClock(t *testing.T) {
	clock := time.Now().Round(0)
	var mu sync.Mutex
	h, _, _ := buzzHarness(t, nil, func(h *harness) {
		h.s.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	})
	advance := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }
	from := len(h.push.Requests())
	fail := gmi.Status{Pulled: true, State: gmi.StateReady, Failures: 1, LastSync: clock.Add(-2 * time.Hour)}
	step := func(st gmi.Status) {
		t.Helper()
		h.s.AccountStatus("work", st)
		h.settled(t)
	}
	step(synced())
	step(fail)
	advance(SickAfter - time.Second)
	step(fail)
	if n := len(h.sickSent(from)); n != 0 {
		t.Fatalf("before the half hour: %d", n)
	}
	h.s.Woke(time.Hour)
	advance(time.Second)
	step(fail) // the run starts again at the wake
	if n := len(h.sickSent(from)); n != 0 {
		t.Fatalf("after a wake: %d", n)
	}
	step(synced())
	advance(SickAfter)
	step(fail) // a success between: a new run
	if n := len(h.sickSent(from)); n != 0 {
		t.Fatalf("a new run: %d", n)
	}
	advance(SickAfter)
	step(fail)
	got := h.sickSent(from)
	if len(got) != 1 || !strings.Contains(got[0], "hasn't synced for half an hour") {
		t.Fatalf("%q", got)
	}
}

// An account that recovers before its notification goes sends nothing:
// the transition is checked at each transmission.
func TestSickRecovered(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		h, _, _ := buzzHarnessOn(t, testmem.New(), nil)
		from := len(h.push.Requests())
		h.push.Fail(webpushtest.Failure{Status: 503, RetryAfter: "1", Times: 1})
		h.s.AccountStatus("work", pulled(gmi.StateReauth))
		waitFor(t, "the first try", func() bool { return len(h.mailSent(from)) == 1 })
		h.s.AccountStatus("work", synced())
		h.settled(t)
		if got := h.mailSent(from); len(got) != 1 {
			t.Fatalf("%d sends", len(got))
		}
	})
}

// The ledgers' formats: what the daemon writes reads back, and anything
// else is refused whole.
func TestLedgerFiles(t *testing.T) {
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	es := []buzzEntry{{Phone: "iphone", Session: SHA("s"), Version: 2, Account: "work", Message: msgHash("work", "a@x"), At: at, Out: OutAccepted}}
	b, err := encodeBuzzed(es)
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseBuzzed(b)
	if err != nil || len(back) != 1 || back[0] != es[0] {
		t.Fatalf("%+v %v", back, err)
	}
	good := string(b)
	for name, bad := range map[string]string{
		"version":   strings.Replace(good, `"version": 1`, `"version": 2`, 1),
		"outcome":   strings.Replace(good, `"accepted"`, `"delivered"`, 1),
		"account":   strings.Replace(good, `"work"`, `"-work"`, 1),
		"message":   strings.Replace(good, msgHash("work", "a@x"), "a@x", 1),
		"time":      strings.Replace(good, "2026-12-12T09:00:00Z", "2026-12-12T09:00:00+01:00", 1),
		"extra key": strings.Replace(good, `"out"`, `"note": "x", "out"`, 1),
		"key twice": strings.Replace(good, `"out"`, `"phone": "iphone", "out"`, 1),
	} {
		if _, err := parseBuzzed([]byte(bad)); err == nil {
			t.Errorf("%s: read", name)
		}
	}

	twice, err := encodeBuzzed(append(es, es[0]))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseBuzzed(twice); err == nil {
		t.Error("an entry twice: read")
	}

	l := sickLedger{"work": {Account: "work", State: SickReauth, Since: at, Day: "2026-12-12", Count: 1,
		Sends: []sickSend{{Phone: "iphone", Session: SHA("s"), Version: 2, At: at, Out: OutReserved}}}}
	b, err = encodeSick(l)
	if err != nil {
		t.Fatal(err)
	}
	lb, err := parseSick(b)
	if err != nil || lb["work"].State != SickReauth || len(lb["work"].Sends) != 1 || lb["work"].Sends[0] != l["work"].Sends[0] {
		t.Fatalf("%+v %v", lb, err)
	}
	good = string(b)
	for name, bad := range map[string]string{
		"state":         strings.Replace(good, `"reauth"`, `"sad"`, 1),
		"count no day":  strings.Replace(good, `"2026-12-12"`, `""`, 1),
		"over the cap":  strings.Replace(good, `"count": 1`, `"count": 4`, 1),
		"ok with sends": strings.Replace(good, `"reauth"`, `"ok"`, 1),
	} {
		if _, err := parseSick([]byte(bad)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

// A ledger that doesn't read leaves its kind off and is never written
// over; the other kind goes on.
func TestLedgerUnreadable(t *testing.T) {
	fm := &fakeMail{buzz: map[string]web.Buzz{}}
	h := newNotifyHarnessWith(t, func(h *harness) {
		h.s.mail = fm.read
		if err := os.WriteFile(h.store.path(BuzzedFile), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	h.confirmed(t, a)
	fm.set("work", "m1@x", ada())
	from := len(h.push.Requests())
	h.s.Arrived("work", []string{"m1@x"})
	h.s.AccountStatus("work", pulled(gmi.StateReauth))
	h.settled(t)
	if b, _ := os.ReadFile(h.store.path(BuzzedFile)); string(b) != "{}" {
		t.Fatalf("written over: %s", b)
	}
	if n, s := len(h.mailSent(from)), h.sickSent(from); n != 1 || len(s) != 1 {
		t.Fatalf("%d sends, sick %q: only the account's", n, s)
	}
	snap, _ := h.store.Load()
	got, _ := h.store.Notifications(snap.File, time.Now())
	if !got["iphone"].Unread || !strings.Contains(got["iphone"].Words(), "ledgers don't read") {
		t.Fatalf("list: %+v", got["iphone"])
	}
}

// An account notification is reserved in sick.json before it is sent:
// when that can't be written nothing goes, and the next status, written,
// is the transition still; at the send it is on file, reserved.
func TestSickReservedBeforeSend(t *testing.T) {
	g := &gateSender{}
	h, _, _ := buzzHarness(t, g)
	var mu sync.Mutex
	fail := true
	h.s.writeLedger = func(p string, b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return errors.New("disk full")
		}
		return writeAtomic(p, b)
	}
	before := g.count()
	h.s.AccountStatus("work", pulled(gmi.StateReauth))
	h.settled(t)
	if g.count() != before {
		t.Fatal("sent without a reservation")
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	var onFile sickLedger
	g.mu.Lock()
	g.before = func(int) {
		b, _ := os.ReadFile(h.store.path(SickFile))
		onFile, _ = parseSick(b)
	}
	g.mu.Unlock()
	h.s.AccountStatus("work", pulled(gmi.StateReauth))
	h.settled(t)
	if g.count() != before+1 || onFile["work"] == nil || len(onFile["work"].Sends) != 1 || onFile["work"].Sends[0].Out != OutReserved {
		t.Fatalf("%d sends; at the send %+v", g.count()-before, onFile["work"])
	}
}

// ---- review fixes (P1, P5, P6, P8, P9, P10) ----------------------------------

// barrier holds fm's reads until release, saying when one has begun.
func (f *fakeMail) barrier() (entered, release chan struct{}) {
	entered, release = make(chan struct{}, 8), make(chan struct{})
	f.mu.Lock()
	f.before = func(string) {
		entered <- struct{}{}
		<-release
	}
	f.mu.Unlock()
	return entered, release
}

// mailJob is the registered mail send, if any.
func (h *notifyHarness) mailJob() *sendJob {
	h.s.nmu.Lock()
	defer h.s.nmu.Unlock()
	for j := range h.s.nsends {
		if j.kind == jobMail {
			return j
		}
	}
	return nil
}

// P1: turning notifications off, or confirming a new subscription, while
// a mail notification is being built: nothing goes to the old
// subscription, and the call answers only once that send has ended.
func TestBuzzOffDuringBuild(t *testing.T) {
	for _, how := range []string{"off", "replaced"} {
		t.Run(how, func(t *testing.T) {
			testmem.Bubble(t, func(t *testing.T) {
				h, fm, _ := buzzHarnessOn(t, testmem.New(), nil)
				fm.set("work", "m1@x", ada())
				var next *webpushtest.Sub
				if how == "replaced" {
					h.s.nmu.Lock()
					h.s.nsubs["iphone"].Last = time.Time{}
					h.s.nmu.Unlock()
					next = h.push.SubscribeUnder(t, h.key.PublicKey())
				}
				entered, release := fm.barrier()
				let := sync.OnceFunc(func() { close(release) })
				defer let() // or a failure leaves the build for good
				from := len(h.push.Requests())
				h.s.Arrived("work", []string{"m1@x"})
				<-entered
				j := h.mailJob()
				done := make(chan int, 1)
				switch how {
				case "off":
					go func() {
						h.s.Unsubscribe(h.id)
						done <- h.jobs()
					}()
				case "replaced":
					if _, err := h.sub(next, false); err != nil {
						t.Fatal(err)
					}
					var number string
					waitFor(t, "the confirmation's push", func() bool {
						for _, r := range h.push.Requests()[from:] {
							if m := confirmRE.FindSubmatch(r.Plaintext); r.Status == 201 && m != nil {
								number = string(m[1])
							}
						}
						return number != ""
					})
					go func() {
						confirmPending(h.s, "iphone", number)
						n := 0
						if h.mailJob() != nil {
							n = 1
						}
						done <- n
					}()
				}
				waitFor(t, "the send cancelled", func() bool { return j.ctx.Err() != nil })
				unanswered(t, done, "with the notification still being built")
				at := time.Now()
				let()
				if n := <-done; n != 0 || !time.Now().Equal(at) {
					t.Fatalf("answered %v after the build ended, with %d sends still registered", time.Since(at), n)
				}
				h.settled(t)
				if sent := h.mailSent(from); len(sent) != 0 {
					t.Fatalf("sent %+v", sent)
				}
				if es := h.buzzed(t); len(es) != 1 || es[0].Out != OutUnsent {
					t.Fatalf("ledger %+v", es)
				}
			})
		})
	}
}

// P1: the check after the build, alone: a subscription marked broken
// while the message is read (a test's 400, which cancels nothing) gets
// nothing.
func TestBuzzRecheckAfterBuild(t *testing.T) {
	h, fm, _ := buzzHarness(t, nil)
	fm.set("work", "m1@x", ada())
	entered, release := fm.barrier()
	from := len(h.push.Requests())
	h.s.Arrived("work", []string{"m1@x"})
	<-entered
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Active.Broken = true
	h.s.nmu.Unlock()
	close(release)
	h.settled(t)
	if sent := h.mailSent(from); len(sent) != 0 {
		t.Fatalf("sent %+v", sent)
	}
	if es := h.buzzed(t); len(es) != 1 || es[0].Out != OutUnsent {
		t.Fatalf("ledger %+v", es)
	}
}

// P1: a 404 for one send deletes the subscription and cancels and joins
// the pairing's others.
func TestBuzzGoneCancelsOthers(t *testing.T) {
	g := &gateSender{}
	h, fm, _ := buzzHarness(t, g)
	fm.set("work", "m1@x", ada())
	fm.set("work", "m2@x", ada())
	n := g.count()
	hold := make(chan struct{})
	g.mu.Lock()
	// The other send goes on only once it has been cancelled: let go with
	// the refused one, it could be out before the refusal was read.
	g.before = func(i int) {
		if i == n+2 {
			g.mu.Lock()
			ctx := g.ctxs[i-1]
			g.mu.Unlock()
			<-ctx.Done()
		}
	}
	g.fail = func(i int) error {
		if i == n+1 {
			<-hold
			return &webpush.Error{Op: webpush.OpSend, Code: webpush.CodeGone}
		}
		return nil
	}
	g.mu.Unlock()
	from := len(h.push.Requests())
	h.s.Arrived("work", []string{"m1@x", "m2@x"})
	waitFor(t, "both sends", func() bool { return g.count() == n+2 })
	close(hold)
	h.settled(t)
	if sent := h.mailSent(from); len(sent) != 0 {
		t.Fatalf("sent %+v", sent)
	}
	if f := h.file(t)["iphone"]; f.Active != nil {
		t.Fatalf("still active: %+v", f.Active)
	}
}

// P5: an arrival the dispatcher took before a wake registers no send
// after it; nor does an account's state.
func TestBuzzWakeGeneration(t *testing.T) {
	h, fm, _ := buzzHarness(t, nil)
	fm.set("work", "m1@x", ada())
	gen := h.s.wakeGen.Load()
	h.s.Woke(time.Hour)
	from := len(h.push.Requests())
	h.s.startBuzz(arrival{"work", "m1@x", gen})
	h.s.sickTransition("work", sickObs{SickReauth, gen, 0, new(atomic.Uint64)})
	h.settled(t)
	b, _ := os.ReadFile(h.store.path(SickFile))
	if n := len(h.mailSent(from)); n != 0 || len(h.buzzed(t)) != 0 || len(b) != 0 {
		t.Fatalf("%d sends, ledger %+v, %s", n, h.buzzed(t), b)
	}
	h.s.startBuzz(arrival{"work", "m1@x", h.s.wakeGen.Load()})
	h.settled(t)
	if n := len(h.mailSent(from)); n != 1 {
		t.Fatalf("after the wake: %d sends", n)
	}
}

// P6: observations are kept in order: ok then reauth again, before the
// dispatcher runs, is a new transition; a state observed while a send is
// in flight stops it before its next transmission.
func TestSickObservationsInOrder(t *testing.T) {
	g := &gateSender{}
	h, _, _ := buzzHarness(t, g)
	from := len(h.push.Requests())
	h.s.AccountStatus("work", pulled(gmi.StateReauth))
	h.settled(t)
	// nmu held: the dispatcher can take what is queued but not act on it.
	h.s.nmu.Lock()
	h.s.AccountStatus("work", synced())
	h.s.AccountStatus("work", pulled(gmi.StateReauth))
	h.s.nmu.Unlock()
	h.settled(t)
	if got := h.sickSent(from); len(got) != 2 {
		t.Fatalf("%q", got)
	}

	// In flight: a 503, and while it waits, recovery is observed.
	before := g.count()
	g.mu.Lock()
	g.before = func(i int) {
		if i == before+1 {
			h.s.bmu.Lock()
			h.s.sgen["work"].Add(1) // an observation the dispatcher hasn't taken yet
			h.s.bmu.Unlock()
		}
	}
	g.mu.Unlock()
	h.push.Fail(webpushtest.Failure{Status: 503, Times: 1})
	h.s.AccountStatus("work", synced())
	h.settled(t)
	h.s.AccountStatus("work", pulled(gmi.StateUnauthorized))
	h.settled(t)
	if got := h.sickSent(from); len(got) != 2 || g.count() != before+1 {
		t.Fatalf("%d tries; %q", g.count()-before, got)
	}
}

// P6: a state left before the dispatcher acts on it is recorded and
// sends nothing, not even a reservation against the day's cap.
func TestSickSuperseded(t *testing.T) {
	h, _, _ := buzzHarness(t, nil)
	from := len(h.push.Requests())
	h.s.AccountStatus("work", synced())
	h.settled(t)
	h.s.nmu.Lock()
	h.s.AccountStatus("work", pulled(gmi.StateReauth))
	h.s.AccountStatus("work", pulled(gmi.StateUnauthorized))
	h.s.nmu.Unlock()
	h.settled(t)
	b, _ := os.ReadFile(h.store.path(SickFile))
	l, _ := parseSick(b)
	got := h.sickSent(from)
	if len(got) != 1 || !strings.Contains(got[0], "credentials are gone") || l["work"].Count != 1 || l["work"].State != SickUnauthorized {
		t.Fatalf("%+v %q", l["work"], got)
	}
}

// P8: the day's cap holds across a clock stepped back over midnight.
func TestSickCapClockBack(t *testing.T) {
	clock := time.Date(2026, 12, 12, 0, 10, 0, 0, time.UTC)
	var mu sync.Mutex
	h, _, _ := buzzHarness(t, nil, func(h *harness) {
		h.s.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	})
	set := func(t time.Time) { mu.Lock(); clock = t; mu.Unlock() }
	from := len(h.push.Requests())
	cycle := func() {
		for _, st := range []gmi.Status{synced(), pulled(gmi.StateReauth)} {
			h.s.AccountStatus("work", st)
			h.settled(t)
		}
	}
	for range SickDailyCap {
		cycle()
	}
	set(clock.Add(-20 * time.Minute)) // the day before
	cycle()
	set(clock.Add(20 * time.Minute)) // the capped day again
	cycle()
	if n := len(h.sickSent(from)); n != SickDailyCap {
		t.Fatalf("%d sent", n)
	}
	set(clock.Add(24 * time.Hour))
	cycle()
	if n := len(h.sickSent(from)); n != SickDailyCap+1 {
		t.Fatalf("the next day: %d sent", n)
	}
}

// P9: at start, sick.json keeps only configured accounts; a ledger full
// of others refuses a new one, and says so.
func TestSickRetired(t *testing.T) {
	h, _, _ := buzzHarness(t, nil)
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	l := sickLedger{}
	for i := range MaxSickAccounts {
		a := fmt.Sprintf("old%d", i)
		l[a] = &sickEntry{Account: a, State: SickReauth, Since: time.Now().Round(0)}
	}
	b, err := encodeSick(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(h.store.path(SickFile), b); err != nil {
		t.Fatal(err)
	}
	logs := captureLog(t)
	s2 := restartOn(h.harness)
	s2.newSender = h.s.newSender
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	h.s = s2
	h.s.AccountStatus("work", pulled(gmi.StateReauth))
	h.settled(t)
	if !strings.Contains(logs.String(), "account work is reauth; not recorded or notified: sick.json holds 64 accounts already") {
		t.Fatalf("log:\n%s", logs)
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	s3 := restartOn(h.harness)
	s3.newSender, s3.accounts = h.s.newSender, []string{"work", "old3"}
	if err := s3.Start(); err != nil {
		t.Fatal(err)
	}
	h.s = s3
	b, _ = os.ReadFile(h.store.path(SickFile))
	got, err := parseSick(b)
	if err != nil || len(got) != 1 || got["old3"] == nil {
		t.Fatalf("%v %v", got, err)
	}
	from := len(h.push.Requests())
	h.s.AccountStatus("work", pulled(gmi.StateReauth))
	h.settled(t)
	if n := len(h.sickSent(from)); n != 1 {
		t.Fatalf("%d sent", n)
	}
}

// P10: a restart over a reservation with no outcome (a crash mid-send)
// sends nothing for it, and leaves it reserved, in both ledgers.
func TestRestartOverReservation(t *testing.T) {
	h, fm, _ := buzzHarness(t, nil)
	fm.set("work", "m1@x", ada())
	// Each ledger takes its reservation and no outcome after it: on disk,
	// what a crash between the two leaves.
	var mu sync.Mutex
	wrote := map[string]bool{}
	h.s.writeLedger = func(p string, b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if wrote[p] {
			return errors.New("crashed")
		}
		wrote[p] = true
		return writeAtomic(p, b)
	}
	h.s.Arrived("work", []string{"m1@x"})
	h.s.AccountStatus("work", pulled(gmi.StateReauth))
	h.settled(t)
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	es := h.buzzed(t)
	b, _ := os.ReadFile(h.store.path(SickFile))
	sl, err := parseSick(b)
	if err != nil || len(es) != 1 || es[0].Out != OutReserved || len(sl["work"].Sends) != 1 || sl["work"].Sends[0].Out != OutReserved {
		t.Fatalf("not the crash state: %+v %+v %v", es, sl["work"], err)
	}
	from := len(h.push.Requests())
	s2 := restartOn(h.harness)
	s2.newSender, s2.mail = h.s.newSender, fm.read
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	h.s = s2
	s2.Arrived("work", []string{"m1@x"})
	s2.AccountStatus("work", pulled(gmi.StateReauth))
	h.settled(t)
	if r := h.push.Requests()[from:]; len(r) != 0 {
		t.Fatalf("%d transmissions", len(r))
	}
	b, _ = os.ReadFile(h.store.path(SickFile))
	sl, _ = parseSick(b)
	if es := h.buzzed(t); len(es) != 1 || es[0].Out != OutReserved || sl["work"].Sends[0].Out != OutReserved {
		t.Fatalf("after: %+v %+v", es, sl["work"])
	}
}
