package phone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/tailscale/tailscaletest"
	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/web"
	"github.com/jmckible/pneu/internal/webpush"
	"github.com/jmckible/pneu/internal/webpush/webpushtest"
)

// notifyHarness is a started listener with one paired phone ("iphone",
// token tok) whose pushes go to a webpushtest fake, its retries spaced
// in milliseconds.
type notifyHarness struct {
	*harness
	push *webpushtest.Fake
	key  *webpush.Key
	id   web.PhoneID
}

const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func newNotifyHarness(t *testing.T) *notifyHarness {
	t.Helper()
	return newNotifyHarnessWith(t, nil)
}

// newNotifyHarnessWith is newNotifyHarness, before reaching the server
// at its start.
func newNotifyHarnessWith(t *testing.T, before func(*harness)) *notifyHarness {
	t.Helper()
	return newNotifyHarnessOn(t, nil, before)
}

// newNotifyHarnessOn is newNotifyHarnessWith, the listener and the push
// service both on n (nil: real sockets), for a synctest bubble.
func newNotifyHarnessOn(t *testing.T, n *testmem.Net, before func(*harness)) *notifyHarness {
	t.Helper()
	h := newHarnessOn(t, n, nil)
	var f *webpushtest.Fake
	if n != nil {
		f = webpushtest.NewOn(t, n)
	} else {
		f = webpushtest.New(t)
	}
	k, err := webpush.LoadOrCreateKey(h.store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	h.s.newSender = func(key *webpush.Key) (Sender, error) {
		if key.Fingerprint() != k.Fingerprint() {
			t.Errorf("the sender's key isn't the one in %s", h.store.Dir)
		}
		return f.NewClient(t, webpush.Options{Key: key}), nil
	}
	h.s.nbackoff, h.s.nbackoffMax = 10*time.Millisecond, 20*time.Millisecond
	if before != nil {
		before(h)
	}
	h.start()
	h.pairPhone("iphone", tok)
	return &notifyHarness{harness: h, push: f, key: k, id: web.PhoneID{Name: "iphone", Node: phoneNode, Paired: true, Session: SHA(tok)}}
}

func (h *notifyHarness) sub(s *webpushtest.Sub, tap bool) (web.NotifyView, error) {
	return h.s.Subscribe(h.id, web.NotifySub{Endpoint: s.Endpoint, P256DH: s.P256DH, Auth: s.Auth, Key: h.key.PublicKey(), Tap: tap})
}

// waitFor polls cond until it holds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(hang)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waited for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// confirmRE is the only payload a pending subscription is ever sent: the
// number and fixed words, nothing of any mail.
var confirmRE = regexp.MustCompile(`^\{"v":1,"title":"pneu","body":"Your number for pneu phone confirm: (\d{6})","tag":"pneu-confirm","path":"/"\}$`)

// testRE is pneu phone test's payload: fixed words and a time.
var testRE = regexp.MustCompile(`^\{"v":1,"title":"pneu","body":"Test notification \(\d{1,2}:\d\d:\d\d [AP]M\): pneu reaches this phone\.","tag":"pneu-test","path":"/","badge":1\}$`)

// number is the number the fake's last delivered request carried.
func (h *notifyHarness) number(t *testing.T) string {
	t.Helper()
	return h.numberSince(t, 0)
}

// numberSince is number among the fake's requests from the from'th on.
func (h *notifyHarness) numberSince(t *testing.T, from int) string {
	t.Helper()
	var n string
	waitFor(t, "the confirmation's push", func() bool {
		for _, r := range h.push.Requests()[min(from, len(h.push.Requests())):] {
			if r.Status == 201 {
				m := confirmRE.FindSubmatch(r.Plaintext)
				if m == nil {
					t.Fatalf("a pending subscription was sent %q", r.Plaintext)
				}
				n = string(m[1])
			}
		}
		return n != ""
	})
	// The push service's 201 comes before the send's outcome is written
	// (settlePending): a test that fails writes after this must not have
	// that write land on its count.
	waitFor(t, "the confirmation's send to end", func() bool { return h.jobs() == 0 })
	return n
}

func (h *notifyHarness) file(t *testing.T) subsMap {
	t.Helper()
	b, err := os.ReadFile(h.store.path(SubsFile))
	if err != nil {
		t.Fatal(err)
	}
	m, err := parseSubs(b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (h *notifyHarness) view(t *testing.T) web.NotifyView {
	return h.s.NotifyState(h.id)
}

// job is the phone's confirmation send in the registry, if any.
func (h *notifyHarness) job() *sendJob {
	h.s.nmu.Lock()
	defer h.s.nmu.Unlock()
	for j := range h.s.nsends {
		if j.name == "iphone" && j.kind == jobConfirm {
			return j
		}
	}
	return nil
}

// jobs is how many sends are in the registry.
func (h *notifyHarness) jobs() int {
	h.s.nmu.Lock()
	defer h.s.nmu.Unlock()
	return len(h.s.nsends)
}

// A new subscription is only pending: written before its one
// notification, which carries its number and nothing else; the right
// number at the terminal makes it active. The number is in the file only
// as a salted hash.
func TestNotifyConfirm(t *testing.T) {
	h := newNotifyHarness(t)
	if v := h.view(t); v.State != web.NotifyOff || v.Key != h.key.PublicKey() || v.Name != "iphone" {
		t.Fatalf("before: %+v", v)
	}
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	// A page opening with a subscription the server never had: nothing
	// is made, nothing sent (only a tap asks).
	if v, err := h.sub(a, false); err != nil || v.State != web.NotifyOff || len(h.push.Requests()) != 0 {
		t.Fatalf("open: %+v %v %d", v, err, len(h.push.Requests()))
	}
	v, err := h.sub(a, true)
	if err != nil || v.State != web.NotifyWaiting {
		t.Fatalf("tap: %+v %v", v, err)
	}
	n := h.number(t)
	waitFor(t, "sent", func() bool { return h.view(t).Sent == SentSent })
	raw, _ := os.ReadFile(h.store.path(SubsFile))
	if bytes.Contains(raw, []byte(n)) {
		t.Fatal("the number is in subs.json")
	}
	f := h.file(t)["iphone"]
	if f.Pending == nil || f.Active != nil || f.Pending.Key != h.key.Fingerprint() || f.Pending.Sent != SentSent {
		t.Fatalf("file: %+v", f)
	}
	// The same subscription again, open or tap: nothing new.
	before := len(h.push.Requests())
	for _, tap := range []bool{false, true} {
		if v, err := h.sub(a, tap); err != nil || v.State != web.NotifyWaiting {
			t.Fatalf("again: %+v %v", v, err)
		}
	}
	if len(h.push.Requests()) != before {
		t.Fatal("the same subscription was sent again")
	}
	wrong := "000000"
	if n == wrong {
		wrong = "000001"
	}
	if left, err := confirmPending(h.s, "iphone", wrong); !errors.Is(err, control.ErrWrongNumber) || left != 2 {
		t.Fatalf("wrong: %d %v", left, err)
	}
	h.listSays(t, "waiting", true)
	if left, err := confirmPending(h.s, "iphone", n); err != nil || left != 0 {
		t.Fatalf("right: %d %v", left, err)
	}
	h.listSays(t, "on", false)
	if v := h.view(t); v.State != web.NotifyOn || v.Active != true {
		t.Fatalf("after: %+v", v)
	}
	f = h.file(t)["iphone"]
	if f.Active == nil || f.Pending != nil || f.Active.Version != 1 || !f.Active.same(a.Subscription) {
		t.Fatalf("file after: %+v", f)
	}
	// Once more: nothing is waiting.
	if _, err := confirmPending(h.s, "iphone", n); !errors.Is(err, errNoPending) {
		t.Fatalf("confirmed twice: %v", err)
	}

	// A test notification: fixed text, to the active one.
	if err := h.s.NotifyTest("iphone"); err != nil {
		t.Fatal(err)
	}
	reqs := h.push.Requests()
	last := reqs[len(reqs)-1]
	if !testRE.Match(last.Plaintext) || last.Header.Get("Topic") != h.key.Topic("", "test") || last.Header.Get("Urgency") != "high" {
		t.Fatalf("test sent %q %v", last.Plaintext, last.Header)
	}

	// The platform rotates it: the page opening hands over the new one,
	// which is pending (and sent its number) while the old one stays
	// active, until confirmed; then the old one is gone.
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Last = time.Time{}
	h.s.nmu.Unlock()
	b := h.push.SubscribeUnder(t, h.key.PublicKey())
	if v, err := h.sub(b, false); err != nil || v.State != web.NotifyWaiting || !v.Active {
		t.Fatalf("rotated: %+v %v", v, err)
	}
	n2 := ""
	waitFor(t, "the rotation's number", func() bool {
		for _, r := range h.push.Requests()[len(reqs):] {
			if m := confirmRE.FindSubmatch(r.Plaintext); m != nil && r.Status == 201 {
				n2 = string(m[1])
			}
		}
		return n2 != ""
	})
	if _, err := confirmPending(h.s, "iphone", n2); err != nil {
		t.Fatal(err)
	}
	f = h.file(t)["iphone"]
	if f.Active == nil || !f.Active.same(b.Subscription) || f.Active.Version != 2 || f.Pending != nil {
		t.Fatalf("after the rotation: %+v", f)
	}
}

// Three wrong numbers discard the pending subscription; ten minutes do
// too. Each try is written before it is judged: a try that can't be
// written is judged not at all and costs nothing.
func TestNotifyTriesAndExpiry(t *testing.T) {
	h := newNotifyHarness(t)
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	if _, err := h.sub(a, true); err != nil {
		t.Fatal(err)
	}
	n := h.number(t)
	wrong := "000000"
	if n == wrong {
		wrong = "000001"
	}
	// A try that can't be written: no judgment, the right number included.
	h.s.nmu.Lock()
	h.s.writeSubs = func(string, []byte) error { return errors.New("disk full") }
	h.s.nmu.Unlock()
	for _, num := range []string{wrong, n} {
		if _, err := confirmPending(h.s, "iphone", num); !errors.Is(err, errNoTry) {
			t.Fatalf("unwritable: %v", err)
		}
	}
	h.s.nmu.Lock()
	h.s.writeSubs = writeAtomic
	h.s.nmu.Unlock()
	if f := h.file(t)["iphone"]; f.Pending.Tries != 0 {
		t.Fatalf("unwritten tries counted: %d", f.Pending.Tries)
	}
	for i, want := range []int{2, 1, 0} {
		left, err := confirmPending(h.s, "iphone", wrong)
		if !errors.Is(err, control.ErrWrongNumber) || left != want {
			t.Fatalf("wrong %d: %d %v", i, left, err)
		}
		if i < 2 {
			if f := h.file(t)["iphone"]; f.Pending == nil || f.Pending.Tries != i+1 {
				t.Fatalf("try %d not on disk: %+v", i, f)
			}
		}
	}
	if _, err := confirmPending(h.s, "iphone", n); !errors.Is(err, errNoPending) {
		t.Fatalf("after three: %v", err)
	}
	if f := h.file(t)["iphone"]; f.Pending != nil || f.Next != 2 {
		t.Fatalf("the discarded subscription is still in the file, or the record went with it: %+v", f)
	}
	if v := h.view(t); v.State != web.NotifyOff {
		t.Fatalf("view %+v", v)
	}

	// Ten minutes.
	h.s.nmu.Lock()
	h.s.nsubs = subsMap{}
	h.s.nmu.Unlock()
	b := h.push.SubscribeUnder(t, h.key.PublicKey())
	if _, err := h.sub(b, true); err != nil {
		t.Fatal(err)
	}
	n = ""
	waitFor(t, "the second number", func() bool {
		for _, r := range h.push.Requests() {
			if m := confirmRE.FindSubmatch(r.Plaintext); m != nil && r.Status == 201 {
				n = string(m[1])
			}
		}
		return n != "" && h.view(t).Sent == SentSent
	})
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Pending.Expires = time.Now().Add(-time.Second)
	h.s.nmu.Unlock()
	if v := h.view(t); v.State != web.NotifyOff {
		t.Fatalf("expired, the view says %+v", v)
	}
	if _, err := confirmPending(h.s, "iphone", n); !errors.Is(err, errExpired) {
		t.Fatalf("expired: %v", err)
	}
	if f := h.file(t)["iphone"]; f.Pending != nil {
		t.Fatal("the expired subscription is still in the file")
	}
}

// pneu phone remove: the reload deletes the phone's subscriptions, and
// cancels and joins a send in flight, before it acknowledges.
func TestNotifyRemoval(t *testing.T) {
	g := &gateSender{}
	h := gated(t, g, nil)
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	g.holding(true)
	if _, err := h.sub(a, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a send in flight", func() bool { return g.count() == 1 })
	job := h.job()
	if job == nil {
		t.Fatal("no send in flight")
	}
	h.reload(func(f *File) error { f.Phones = nil; return nil })
	select {
	case <-job.done:
	default:
		t.Fatal("the reload acknowledged with the send still running")
	}
	if n := g.count(); n != 1 {
		t.Fatalf("%d sends", n)
	}
	if b, err := os.ReadFile(h.store.path(SubsFile)); err != nil || strings.Contains(string(b), "iphone") {
		t.Fatalf("the removed phone's subscriptions are still on disk: %v\n%s", err, b)
	}
	// And a phone paired again (another session) starts with none.
	g.holding(false)
	h.pairPhone("iphone", tok)
	if _, err := h.sub(a, true); err != nil {
		t.Fatal(err)
	}
	h.number(t)
	h.reload(func(f *File) error {
		f.Phones[0].Session = SHA(strings.Repeat("9", 64))
		return nil
	})
	if _, ok := h.file(t)["iphone"]; ok {
		t.Fatal("a re-paired phone kept the old pairing's subscriptions")
	}
}

// A subscription made under another VAPID key is dead: dropped when the
// key is first needed, never sent to. And one the page made under
// another key is refused for a new one.
func TestNotifyOtherKey(t *testing.T) {
	h := newHarness(t, nil)
	f := webpushtest.New(t)
	other, _ := webpush.GenerateKey()
	k, err := webpush.LoadOrCreateKey(h.store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	h.s.newSender = func(key *webpush.Key) (Sender, error) { return f.NewClient(t, webpush.Options{Key: key}), nil }
	sOther := f.SubscribeUnder(t, other.PublicKey())
	sOurs := f.SubscribeUnder(t, k.PublicKey())
	m := subsMap{
		"iphone": {Name: "iphone", Session: SHA(tok), Next: 3, Last: time.Now().UTC().Truncate(time.Second), Day: "2026-01-01", Sends: 2, Confirmed: time.Now().UTC().Truncate(time.Second),
			Active:  &sub{Version: 1, Endpoint: sOther.Endpoint, P256DH: sOther.P256DH, Auth: sOther.Auth, Key: other.Fingerprint(), Made: time.Now().UTC().Truncate(time.Second)},
			Pending: &pending{sub: sub{Version: 2, Endpoint: sOurs.Endpoint, P256DH: sOurs.P256DH, Auth: sOurs.Auth, Key: k.Fingerprint(), Made: time.Now().UTC().Truncate(time.Second)}, Salt: strings.Repeat("a", 32), Number: strings.Repeat("b", 64), Expires: time.Now().Add(time.Hour).UTC().Truncate(time.Second), Sent: SentSent}},
	}
	b, err := encodeSubs(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(h.store.path(SubsFile), b); err != nil {
		t.Fatal(err)
	}
	h.update(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: "iphone", Node: phoneNode, State: Paired, Session: SHA(tok), Added: added()})
		return nil
	})
	h.start()
	// The start discarded the file's pending one (inherited, never
	// confirmable); put it back as this process's own, before the key
	// is first needed.
	h.s.nmu.Lock()
	if h.s.nsubs["iphone"].Pending != nil || h.s.nkey != nil {
		t.Error("a pending subscription survived the start, or the key was loaded")
	}
	h.s.nsubs = m
	h.s.nmu.Unlock()
	id := web.PhoneID{Name: "iphone", Node: phoneNode, Paired: true, Session: SHA(tok)}
	if v := h.s.NotifyState(id); v.State != web.NotifyWaiting || v.Active {
		t.Fatalf("view %+v", v)
	}
	nh := &notifyHarness{harness: h, push: f, key: k, id: id}
	if g := nh.file(t)["iphone"]; g.Active != nil || g.Pending == nil {
		t.Fatalf("the other key's subscription survived: %+v", g)
	}
	if err := h.s.NotifyTest("iphone"); err == nil {
		t.Fatal("tested a dead subscription")
	}
	if len(f.Requests()) != 0 {
		t.Fatal("something was sent")
	}
	if _, err := h.s.Subscribe(id, web.NotifySub{Endpoint: sOther.Endpoint, P256DH: sOther.P256DH, Auth: sOther.Auth, Key: other.PublicKey(), Tap: true}); !errors.Is(err, web.ErrNotifyStaleKey) {
		t.Fatalf("a page's subscription under another key: %v", err)
	}
}

// The push service's answers to the confirmation (P11): 404/410 deletes
// that version; 401/403 is tried once more, then the number isn't sent;
// 400 isn't retried; 429 and 5xx are retried, honouring Retry-After,
// within the ten minutes.
func TestNotifySendOutcomes(t *testing.T) {
	for _, c := range []struct {
		name  string
		fails []webpushtest.Failure
		gone  bool
		sends int
		want  string // the pending one's Sent, "" for deleted
	}{
		{"gone", nil, true, 1, ""},
		{"unauthorized twice", []webpushtest.Failure{{Status: 403, Times: 2}}, false, 2, SentFailed},
		{"unauthorized once", []webpushtest.Failure{{Status: 401, Times: 1}}, false, 2, SentSent},
		{"bad request", []webpushtest.Failure{{Status: 400, Times: 1}}, false, 1, SentFailed},
		{"rate limited", []webpushtest.Failure{{Status: 429, Times: 2}}, false, 3, SentSent},
		{"unavailable", []webpushtest.Failure{{Status: 503, Times: 1}}, false, 2, SentSent},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newNotifyHarness(t)
			a := h.push.SubscribeUnder(t, h.key.PublicKey())
			if c.gone {
				h.push.Unsubscribe(a)
			}
			for _, f := range c.fails {
				h.push.Fail(f)
			}
			if _, err := h.sub(a, true); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the outcome", func() bool {
				h.s.nmu.Lock()
				defer h.s.nmu.Unlock()
				p := h.s.nsubs["iphone"]
				if c.want == "" {
					return p != nil && p.Pending == nil
				}
				return p != nil && p.Pending != nil && p.Pending.Sent == c.want
			})
			waitFor(t, "the send to end", func() bool { return h.jobs() == 0 })
			if n := len(h.push.Requests()); n != c.sends {
				t.Fatalf("%d sends, want %d", n, c.sends)
			}
			if v := h.view(t); (c.want == SentFailed) != (v.State == web.NotifyBroken) {
				t.Fatalf("view %+v", v)
			}
		})
	}
}

// Before every send, tailscaled must show the phone's node, current, and
// whois of its address must pass: in doubt, nothing goes.
func TestNotifyNodeCheck(t *testing.T) {
	h := newNotifyHarness(t)
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	// A try that finds the node in doubt logs that it will be tried again:
	// of two more, the second began after the node was as it is now.
	buf := captureLog(t)
	tries := func() int { return strings.Count(buf.String(), "will be tried again") }
	twoMore := func() {
		t.Helper()
		n := tries()
		waitFor(t, "two more tries", func() bool { return tries() >= n+2 })
	}
	past := time.Now().Add(-time.Hour)
	h.api.AddNode("nodekey:phone", loop, tailscaletest.WhoIsFor(phoneNode, ourUser, loop), tailscale.PeerStatus{HostName: "iphone", OS: "iOS", UserID: ourUser, KeyExpiry: &past})
	if _, err := h.sub(a, true); err != nil {
		t.Fatal(err)
	}
	twoMore()
	if n := len(h.push.Requests()); n != 0 {
		t.Fatalf("sent to an expired node: %d", n)
	}
	h.api.AddNode("nodekey:phone", loop, tailscaletest.WhoIsFor(phoneNode, ourUser+1, loop), tailscale.PeerStatus{HostName: "iphone", OS: "iOS", UserID: ourUser})
	twoMore()
	if n := len(h.push.Requests()); n != 0 {
		t.Fatalf("sent to another user's node: %d", n)
	}
	h.api.AddNode("nodekey:phone", loop, tailscaletest.WhoIsFor(phoneNode, ourUser, loop), tailscale.PeerStatus{HostName: "iphone", OS: "iOS", UserID: ourUser})
	h.number(t)
}

// Close cancels and joins a send in flight: nothing runs past it.
func TestNotifyClose(t *testing.T) {
	h := newNotifyHarness(t)
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	h.push.Fail(webpushtest.Failure{Stall: true, Times: 100})
	if _, err := h.sub(a, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a send in flight", func() bool { return len(h.push.Dials()) > 0 })
	job := h.job()
	if job == nil {
		t.Fatal("no send in flight")
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-job.done:
	default:
		t.Fatal("a send outlived Close")
	}
	// And none starts after it.
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err == nil {
		t.Fatal("subscribed after Close")
	}
}

// The page's own refusals: a new subscription too soon after the last,
// one that isn't a subscription, and turning off.
func TestNotifyPageRefusals(t *testing.T) {
	h := newNotifyHarness(t)
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	if _, err := h.sub(a, true); err != nil {
		t.Fatal(err)
	}
	b := h.push.SubscribeUnder(t, h.key.PublicKey())
	if v, err := h.sub(b, true); !errors.Is(err, web.ErrNotifyWait) || v.Wait < 1 || v.Wait > int(PendingGap/time.Second) {
		t.Fatalf("too soon: %+v %v", v, err)
	}
	if _, err := h.s.Subscribe(h.id, web.NotifySub{Endpoint: "https://evil.example/x", P256DH: a.P256DH, Auth: a.Auth, Tap: true}); !errors.Is(err, web.ErrNotifyBad) {
		t.Fatalf("another host: %v", err)
	}
	if v, err := h.s.Unsubscribe(h.id); err != nil || v.State != web.NotifyOff {
		t.Fatalf("off: %+v %v", v, err)
	}
	if f := h.file(t)["iphone"]; f.Active != nil || f.Pending != nil || f.Next != 2 || f.Sends != 1 {
		t.Fatalf("turned off: %+v", f)
	}
	// Another phone's session sees nothing of this one's.
	other := h.id
	other.Session = SHA(strings.Repeat("7", 64))
	if _, err := h.s.Subscribe(other, web.NotifySub{Endpoint: a.Endpoint, P256DH: a.P256DH, Auth: a.Auth, Tap: true}); !errors.Is(err, web.ErrNotifyUnavailable) {
		t.Fatalf("a stale session subscribed: %v", err)
	}
}

// subs.json is the daemon's own, held to phones.json's rules: one that
// isn't pneu's leaves notifications unavailable and is never written.
func TestSubsFile(t *testing.T) {
	// This format's version, with a sender and a key that work, so only
	// the duplicate key can make it unavailable.
	bad := []byte(`{"version":2,"phones":[],"phones":[]}`)
	nh := newNotifyHarnessWith(t, func(h *harness) {
		if err := os.MkdirAll(h.store.Dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(h.store.path(SubsFile), bad, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	h := nh.harness
	if v := h.s.NotifyState(nh.id); v.State != web.NotifyUnavailable {
		t.Fatalf("view %+v", v)
	}
	if got, _ := os.ReadFile(h.store.path(SubsFile)); !bytes.Equal(got, bad) {
		t.Fatal("the unreadable file was written")
	}
	if _, err := parseSubs([]byte(`{"version":2,"phones":[]}`)); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`{"version":2,"phones":[]} {}`,
		// Another format's version is never read as this one's.
		`{"version":1,"phones":[]}`,
		`{"version":3,"phones":[]}`,
		`{"version":2}`,
		`{"version":2,"phones":[{"name":"iphone","session":"` + SHA(tok) + `","next":1,"last":"2026-01-01T00:00:00Z"}]}`,
	} {
		if _, err := parseSubs([]byte(s)); err == nil {
			t.Errorf("parsed %s", s)
		}
	}
	// An active subscription in a pairing that never confirmed one.
	k, _ := webpush.GenerateKey()
	ws := webpushtest.New(t).SubscribeUnder(t, k.PublicKey())
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m := subsMap{"iphone": {Name: "iphone", Session: SHA(tok), Next: 2, Last: at, Day: "2026-01-01", Sends: 1,
		Active: &sub{Version: 1, Endpoint: ws.Endpoint, P256DH: ws.P256DH, Auth: ws.Auth, Key: k.Fingerprint(), Made: at}}}
	b, err := encodeSubs(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseSubs(b); err == nil {
		t.Error("parsed an active subscription never confirmed")
	}
	m["iphone"].Confirmed = at
	if b, _ = encodeSubs(m); func() error { _, err := parseSubs(b); return err }() != nil {
		t.Error("refused the same, confirmed")
	}
}

// Concurrent page calls, confirmations and a removal stay consistent
// (run under -race).
func TestNotifyConcurrent(t *testing.T) {
	h := newNotifyHarness(t)
	subs := make([]*webpushtest.Sub, 8)
	for i := range subs {
		subs[i] = h.push.SubscribeUnder(t, h.key.PublicKey())
	}
	var wg sync.WaitGroup
	for i := range subs {
		wg.Go(func() {
			h.sub(subs[i], true)
			h.s.NotifyState(h.id)
			confirmPending(h.s, "iphone", "123456")
			h.s.Unsubscribe(h.id)
		})
	}
	wg.Wait()
	h.reload(func(f *File) error { f.Phones = nil; return nil })
	if b, _ := os.ReadFile(h.store.path(SubsFile)); strings.Contains(string(b), "iphone") {
		t.Fatal("removed, still in the file")
	}
}

// listSays checks what pneu phone list reads from subs.json for iphone.
func (h *notifyHarness) listSays(t *testing.T, state string, waiting bool) {
	t.Helper()
	snap, err := h.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	got, err := h.store.Notifications(snap.File, time.Now())
	if err != nil || got["iphone"].State != state || got["iphone"].Waiting != waiting {
		t.Fatalf("list: %+v %v, want %s waiting %v", got["iphone"], err, state, waiting)
	}
	// The versions pneu phone confirm names, so an unknown outcome can
	// be read against them.
	f := h.file(t)["iphone"]
	n := got["iphone"]
	if f.Active != nil && n.Active != f.Active.Version || f.Active == nil && n.Active != 0 || waiting && n.Pending != f.Pending.Version {
		t.Fatalf("list versions %+v, file %+v", n, f)
	}
}

// What pneu phone list's column says, versions included.
func TestNotificationWords(t *testing.T) {
	until := time.Date(2026, 5, 6, 7, 8, 0, 0, time.Local)
	for _, c := range []struct {
		n    Notification
		want string
	}{
		{Notification{}, "off"},
		{Notification{State: "on", Active: 4}, "on (version 4)"},
		{Notification{State: "broken", Active: 4}, "broken (version 4)"},
		{Notification{State: "waiting", Waiting: true, Pending: 5, Until: until}, "waiting, a number for version 5 waiting until 07:08"},
		{Notification{State: "on", Active: 4, Waiting: true, Pending: 5, Until: until}, "on (version 4), a number for version 5 waiting until 07:08"},
	} {
		if got := c.n.Words(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.n, got, c.want)
		}
	}
}

// gateSender wraps the fake's client: it notes each Send's time and TTL,
// and runs before (with the send's count, from 1) ahead of it.
type gateSender struct {
	Sender
	mu     sync.Mutex
	before func(n int)
	// fail, if set and it returns an error for the n'th call, is that
	// call's answer, and nothing is sent.
	fail func(n int) error
	// hold, while set, keeps every Send until its context is cancelled:
	// with no limit of its own, so one that ends was cancelled.
	hold bool
	// linger, if set, keeps a held Send cancelled but not yet returned until
	// it is closed: whoever cancelled it and joins it waits for that.
	linger chan struct{}
	times  []time.Time
	ttls   []time.Duration
	ctxs   []context.Context
}

func (g *gateSender) holding(on bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = on
}

func (g *gateSender) Send(ctx context.Context, s webpush.Subscription, m webpush.Message) error {
	g.mu.Lock()
	g.times = append(g.times, time.Now())
	g.ttls = append(g.ttls, m.TTL)
	g.ctxs = append(g.ctxs, ctx)
	n, before, fail, hold, linger := len(g.times), g.before, g.fail, g.hold, g.linger
	g.mu.Unlock()
	if hold {
		<-ctx.Done()
		if linger != nil {
			<-linger
		}
		return ctx.Err()
	}
	if before != nil {
		before(n)
	}
	if fail != nil {
		if err := fail(n); err != nil {
			return err
		}
	}
	return g.Sender.Send(ctx, s, m)
}

// lingering is holding, each send running on past its cancellation until let
// is called.
func (g *gateSender) lingering() (let func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	linger := make(chan struct{})
	g.hold, g.linger = true, linger
	return sync.OnceFunc(func() { close(linger) })
}

// joined fails the test unless what done answers for cancels the latest
// send at once, waits for it to return, and answers at the instant let has it do so.
func (g *gateSender) joined(t *testing.T, done <-chan error, let func()) {
	t.Helper()
	synctest.Wait() // no time goes by
	g.mu.Lock()
	ctx := g.ctxs[len(g.ctxs)-1]
	g.mu.Unlock()
	if ctx.Err() == nil {
		t.Fatal("the send wasn't cancelled at once")
	}
	unanswered(t, done, "with a send it cancelled still running")
	at := time.Now()
	let()
	if err := <-done; err != nil || !time.Now().Equal(at) {
		t.Fatalf("%v after the send returned: %v", time.Since(at), err)
	}
}

func (g *gateSender) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.times)
}

// gated is a notify harness whose sends go through g.
func gated(t *testing.T, g *gateSender, before func(*harness)) *notifyHarness {
	return gatedOn(t, nil, g, before)
}

func gatedOn(t *testing.T, n *testmem.Net, g *gateSender, before func(*harness)) *notifyHarness {
	return newNotifyHarnessOn(t, n, func(h *harness) {
		inner := h.s.newSender
		h.s.newSender = func(k *webpush.Key) (Sender, error) {
			snd, err := inner(k)
			g.Sender = snd
			return g, err
		}
		if before != nil {
			before(h)
		}
	})
}

// confirmed subscribes s and confirms its number: s is the active one.
func (h *notifyHarness) confirmed(t *testing.T, s *webpushtest.Sub) {
	t.Helper()
	if _, err := h.sub(s, true); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmPending(h.s, "iphone", h.number(t)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the confirmation's send to end", func() bool { return h.jobs() == 0 })
}

// A pairing's versions, cooldown and day's count outlive turning off, a
// 410 and a restart: a late answer for an old version never lands on its
// replacement.
func TestNotifyCountersKept(t *testing.T) {
	h := newNotifyHarness(t)
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	if _, err := h.sub(a, true); err != nil {
		t.Fatal(err)
	}
	h.number(t)
	if _, err := h.s.Unsubscribe(h.id); err != nil {
		t.Fatal(err)
	}
	// Off and on again at once: still too soon.
	if _, err := h.sub(a, true); !errors.Is(err, web.ErrNotifyWait) {
		t.Fatalf("off and on: %v", err)
	}
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Last = time.Time{}
	h.s.nmu.Unlock()
	// A pending one the push service says is gone: the record stays.
	b := h.push.SubscribeUnder(t, h.key.PublicKey())
	h.push.Unsubscribe(b)
	if _, err := h.sub(b, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the 410", func() bool {
		f := h.file(t)["iphone"]
		return f.Pending == nil && h.jobs() == 0
	})
	if f := h.file(t)["iphone"]; f.Next != 3 || f.Sends != 2 || f.Last.IsZero() {
		t.Fatalf("after the 410: %+v", f)
	}
	// A late answer for version 1 changes nothing of version 3.
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Last = time.Time{}
	h.s.nmu.Unlock()
	c := h.push.SubscribeUnder(t, h.key.PublicKey())
	h.push.Fail(webpushtest.Failure{Stall: true, Times: -1})
	if _, err := h.sub(c, true); err != nil {
		t.Fatal(err)
	}
	if f := h.file(t)["iphone"]; f.Pending == nil || f.Pending.Version != 3 {
		t.Fatalf("version: %+v", f)
	}
	old := &sendJob{name: "iphone", session: h.id.Session, version: 1}
	h.s.settlePending(old, SentFailed, "late")
	h.s.dropPending(old)
	if f := h.file(t)["iphone"]; f.Pending == nil || f.Pending.Sent != SentSending {
		t.Fatalf("a late answer for version 1 landed on version 3: %+v", f)
	}
	h.push.ClearFailures()
	// And a restart reads them back.
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	s2 := restartOn(h.harness)
	s2.newSender = h.s.newSender
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	s2.nmu.Lock()
	p := s2.nsubs["iphone"]
	s2.nmu.Unlock()
	if p == nil || p.Next != 4 || p.Sends != 3 || p.Day != time.Now().UTC().Format(time.DateOnly) {
		t.Fatalf("after a restart: %+v", p)
	}
}

// Ten new pending subscriptions a UTC day per pairing, then none until
// the next: each sends a notification.
func TestNotifyDailyCap(t *testing.T) {
	var offset atomic.Int64
	h := newNotifyHarnessWith(t, func(h *harness) {
		h.s.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())).Round(0) }
	})
	for i := range NotifyDailyCap + 1 {
		h.s.nmu.Lock()
		if p := h.s.nsubs["iphone"]; p != nil {
			p.Last = time.Time{}
		}
		h.s.nmu.Unlock()
		v, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true)
		if i < NotifyDailyCap {
			if err != nil {
				t.Fatalf("%d: %v", i, err)
			}
			waitFor(t, "the send", func() bool { return h.jobs() == 0 })
			continue
		}
		tomorrow := time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
		if !errors.Is(err, web.ErrNotifyWait) || v.Wait < int(time.Until(tomorrow)/time.Second)-2 {
			t.Fatalf("past the cap: %+v %v", v, err)
		}
	}
	if n := len(h.push.Requests()); n != NotifyDailyCap {
		t.Fatalf("%d sends", n)
	}
	if f := h.file(t)["iphone"]; f.Sends != NotifyDailyCap || f.Next != NotifyDailyCap+1 {
		t.Fatalf("%+v", f)
	}
	// A clock stepped back a day still counts against the later one.
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Last = time.Time{}
	h.s.nmu.Unlock()
	offset.Store(int64(-24 * time.Hour))
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); !errors.Is(err, web.ErrNotifyWait) {
		t.Fatalf("a day back: %v", err)
	}
	// The next day, more.
	offset.Store(int64(24 * time.Hour))
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
		t.Fatalf("the next day: %v", err)
	}
}

// A revocation's ack waits for every send of the revoked pairing: one
// cancelled and still running is joined by a reload repeated after a
// timeout, and the terminal's test send is one of them.
func TestNotifyRevocationJoins(t *testing.T) {
	for _, test := range []bool{false, true} {
		t.Run(map[bool]string{false: "confirmation", true: "test"}[test], func(t *testing.T) {
			testmem.Bubble(t, func(t *testing.T) {
				release := make(chan struct{})
				let := sync.OnceFunc(func() { close(release) })
				g := &gateSender{}
				h := gatedOn(t, testmem.New(), g, func(h *harness) { h.s.closeWait = 100 * time.Millisecond })
				defer let() // before the harness's cleanup, which waits for the send
				a := h.push.SubscribeUnder(t, h.key.PublicKey())
				first := 1
				if test {
					h.confirmed(t, a)
					first = 2
				}
				// A send that outlives its cancellation.
				g.mu.Lock()
				g.before = func(n int) {
					if n == first {
						<-release
					}
				}
				g.mu.Unlock()
				tested := make(chan error, 1)
				if test {
					go func() { tested <- h.s.NotifyTest("iphone") }()
				} else if _, err := h.sub(a, true); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the send", func() bool { return g.count() == first })
				snap := h.update(func(f *File) error { f.Phones = nil; return nil })
				g.mu.Lock()
				ctx := g.ctxs[first-1]
				g.mu.Unlock()
				if ctx.Err() != nil {
					t.Fatal("cancelled before the removal")
				}
				for i := range 2 {
					at := time.Now()
					if err := h.s.Reload(snap.Generation, snap.Hash); err == nil || time.Since(at) != h.s.closeWait {
						t.Fatalf("reload %d answered %v after %v, with the send running", i, err, time.Since(at))
					}
					if ctx.Err() == nil {
						t.Fatalf("reload %d left the send uncancelled", i)
					}
				}
				h.s.closeWait = hang
				at := time.Now()
				let()
				if err := h.s.Reload(snap.Generation, snap.Hash); err != nil || !time.Now().Equal(at) {
					t.Fatalf("%v after the send ended: %v", time.Since(at), err)
				}
				if n := h.jobs(); n != 0 {
					t.Fatalf("%d sends after the ack", n)
				}
				if test {
					if err := <-tested; err == nil {
						t.Fatal("the test send succeeded past its removal")
					}
				}
				if g.count() != first {
					t.Fatalf("%d sends", g.count())
				}
			})
		})
	}
}

// A pending subscription whose tries are spent is refused before any
// comparison: after a discard that wasn't written, and after a restart
// from the last try's reservation, where it is discarded at start.
func TestNotifyTriesSpent(t *testing.T) {
	h := newNotifyHarness(t)
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	if _, err := h.sub(a, true); err != nil {
		t.Fatal(err)
	}
	n := h.number(t)
	wrong := "000000"
	if n == wrong {
		wrong = "000001"
	}
	for range 2 {
		if _, err := confirmPending(h.s, "iphone", wrong); !errors.Is(err, control.ErrWrongNumber) {
			t.Fatal(err)
		}
	}
	writes := 0
	h.s.nmu.Lock()
	h.s.writeSubs = func(p string, b []byte) error {
		if writes++; writes == 2 {
			return errors.New("disk full")
		}
		return writeAtomic(p, b)
	}
	h.s.nmu.Unlock()
	if left, err := confirmPending(h.s, "iphone", wrong); !errors.Is(err, control.ErrWrongNumber) || left != 0 {
		t.Fatalf("third: %d %v", left, err)
	}
	h.s.nmu.Lock()
	h.s.writeSubs = writeAtomic
	h.s.nmu.Unlock()
	if f := h.file(t)["iphone"]; f.Pending == nil || f.Pending.Tries != 3 {
		t.Fatalf("the discard was written after all: %+v", f)
	}
	if v := h.view(t); v.State == web.NotifyWaiting {
		t.Fatalf("view %+v", v)
	}
	if _, err := confirmPending(h.s, "iphone", n); err == nil {
		t.Fatal("a fourth try, right, was taken")
	}
	if f := h.file(t)["iphone"]; f.Pending != nil || f.Active != nil {
		t.Fatalf("not discarded: %+v", f)
	}

	// A stop just after the third try's reservation.
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Last = time.Time{}
	h.s.nmu.Unlock()
	reqs := len(h.push.Requests())
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
		t.Fatal(err)
	}
	n2 := ""
	waitFor(t, "the second number", func() bool {
		for _, r := range h.push.Requests()[reqs:] {
			if m := confirmRE.FindSubmatch(r.Plaintext); m != nil && r.Status == 201 {
				n2 = string(m[1])
			}
		}
		return n2 != "" && h.jobs() == 0
	})
	h.s.nmu.Lock()
	next := h.s.nsubs.clone()
	next["iphone"].Pending.Tries = control.PhoneTries
	if err := h.s.saveSubsLocked(next); err != nil {
		t.Fatal(err)
	}
	h.s.nmu.Unlock()
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	s2 := restartOn(h.harness)
	s2.newSender = h.s.newSender
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	if f := h.file(t)["iphone"]; f.Pending != nil {
		t.Fatalf("a spent pending one survived the restart: %+v", f)
	}
	if _, err := confirmPending(s2, "iphone", n2); err == nil {
		t.Fatal("the right number was taken after the restart")
	}
	if f := h.file(t)["iphone"]; f.Active != nil {
		t.Fatalf("promoted: %+v", f)
	}
}

// slowWhoIs is the fake LocalAPI with a hook in whois.
type slowWhoIs struct {
	*tailscaletest.Fake
	mu    sync.Mutex
	onWho func()
}

func (s *slowWhoIs) WhoIs(ctx context.Context, addr netip.AddrPort) (tailscale.WhoIs, error) {
	s.mu.Lock()
	f := s.onWho
	s.mu.Unlock()
	if f != nil {
		f()
	}
	return s.Fake.WhoIs(ctx, addr)
}

// Every transmission is checked again, a retry's too: the test's second
// try after a 401 isn't made for a node that expired meanwhile, nor for
// a subscription that changed; and the confirmation's TTL is what is left
// after the check, never past its ten minutes.
func TestNotifyRechecks(t *testing.T) {
	t.Run("node", func(t *testing.T) {
		g := &gateSender{}
		h := gated(t, g, nil)
		h.confirmed(t, h.push.SubscribeUnder(t, h.key.PublicKey()))
		past := time.Now().Add(-time.Hour)
		g.mu.Lock()
		g.before = func(n int) {
			if n == 2 {
				h.api.AddNode("nodekey:phone", loop, tailscaletest.WhoIsFor(phoneNode, ourUser, loop), tailscale.PeerStatus{HostName: "iphone", OS: "iOS", UserID: ourUser, KeyExpiry: &past})
			}
		}
		g.mu.Unlock()
		h.push.Fail(webpushtest.Failure{Status: 401, Times: 1})
		if err := h.s.NotifyTest("iphone"); err == nil || !strings.Contains(err.Error(), "tailscale") {
			t.Fatalf("%v", err)
		}
		if g.count() != 2 {
			t.Fatalf("%d sends", g.count())
		}
	})
	t.Run("subscription", func(t *testing.T) {
		g := &gateSender{}
		h := gated(t, g, nil)
		h.confirmed(t, h.push.SubscribeUnder(t, h.key.PublicKey()))
		g.mu.Lock()
		g.before = func(n int) {
			if n == 2 {
				h.s.nmu.Lock()
				next := h.s.nsubs.clone()
				next["iphone"].Active.Version = 7
				next["iphone"].Next = 8
				h.s.saveSubsLocked(next)
				h.s.nmu.Unlock()
			}
		}
		g.mu.Unlock()
		h.push.Fail(webpushtest.Failure{Status: 403, Times: 1})
		if err := h.s.NotifyTest("iphone"); err == nil || !strings.Contains(err.Error(), "meanwhile") {
			t.Fatalf("%v", err)
		}
		if g.count() != 2 {
			t.Fatalf("%d sends", g.count())
		}
		if f := h.file(t)["iphone"]; f.Active == nil || f.Active.Broken {
			t.Fatalf("the new version was marked: %+v", f)
		}
	})
	t.Run("time left", func(t *testing.T) {
		g := &gateSender{}
		api := &slowWhoIs{}
		base := time.Now().Round(0) // only the check moves the clock
		var offset atomic.Int64
		h := gated(t, g, func(h *harness) {
			api.Fake = h.api
			h.s.api = api
			h.s.now = func() time.Time { return base.Add(time.Duration(offset.Load())) }
		})
		// The check takes all but 2.5s of the ten minutes.
		api.mu.Lock()
		api.onWho = func() { offset.Store(int64(NotifyWindow - 2500*time.Millisecond)) }
		api.mu.Unlock()
		if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the send", func() bool { return h.jobs() == 0 })
		g.mu.Lock()
		ttls := g.ttls
		g.mu.Unlock()
		if len(ttls) != 1 || ttls[0] > 2*time.Second {
			t.Fatalf("TTLs %v", ttls)
		}
		// And one the check took past the end: nothing sent.
		api.mu.Lock()
		api.onWho = func() { offset.Add(int64(NotifyWindow)) }
		api.mu.Unlock()
		offset.Store(0)
		h.s.nmu.Lock()
		h.s.nsubs["iphone"].Last = time.Time{}
		h.s.nmu.Unlock()
		if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the send", func() bool { return h.jobs() == 0 })
		if g.count() != 1 {
			t.Fatalf("sent past its time: %d", g.count())
		}
		if f := h.file(t)["iphone"]; f.Pending == nil || f.Pending.Sent != SentFailed {
			t.Fatalf("%+v", f)
		}
	})
}

// Retry-After is honoured: the next try waits as long as the push
// service said, not the local backoff; one that reaches past the ten
// minutes ends the send without another.
func TestNotifyRetryAfter(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		g := &gateSender{}
		h := gatedOn(t, testmem.New(), g, nil)
		h.push.Fail(webpushtest.Failure{Status: 429, RetryAfter: "1", Times: 1})
		if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "sent", func() bool { return h.view(t).Sent == SentSent })
		g.mu.Lock()
		times := g.times
		g.mu.Unlock()
		if len(times) != 2 || times[1].Sub(times[0]) != time.Second {
			t.Fatalf("sends at %v", times)
		}

		g2 := &gateSender{}
		h2 := gatedOn(t, testmem.New(), g2, func(h *harness) { h.s.nwindow = 5 * time.Second })
		h2.push.Fail(webpushtest.Failure{Status: 503, RetryAfter: "30", Times: -1})
		start := time.Now()
		if _, err := h2.sub(h2.push.SubscribeUnder(t, h2.key.PublicKey()), true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the end", func() bool { return h2.jobs() == 0 })
		// Ended at the answer, not by waiting out the window.
		if g2.count() != 1 || time.Since(start) >= time.Second {
			t.Fatalf("%d sends, ended after %v", g2.count(), time.Since(start))
		}
		if f := h2.file(t)["iphone"]; f.Pending == nil || f.Pending.Sent != SentFailed {
			t.Fatalf("%+v", f)
		}
	})
}

// The largest subs.json the daemon can be asked to write reads back: every
// phone with an active and a pending subscription, each field at its
// bound. One past the cap is refused before the file is touched.
func TestSubsFileCap(t *testing.T) {
	k, _ := webpush.GenerateKey()
	f := webpushtest.New(t)
	s := f.SubscribeUnder(t, k.PublicKey())
	long := s.Endpoint + "/" + strings.Repeat("a", webpush.MaxEndpoint-len(s.Endpoint)-1)
	if _, err := webpush.ParseSubscription(long, s.P256DH, s.Auth); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	big := uint64(maxGen)
	one := sub{Version: big - 2, Endpoint: long, P256DH: s.P256DH, Auth: s.Auth, Key: k.Fingerprint(), Made: at, Broken: true}
	m := subsMap{}
	for i := range MaxPhones {
		name := fmt.Sprintf("%s%02d", strings.Repeat("p", 30), i)
		a := one
		q := pending{sub: one, Salt: strings.Repeat("a", 32), Number: strings.Repeat("b", 64), Tries: 1000, Expires: at, Sent: SentSending}
		q.Version, q.Broken = big-1, false
		m[name] = &phoneSubs{Name: name, Session: strings.Repeat("c", 64), Next: big, Last: at, Day: "2026-01-01", Sends: NotifyDailyCap, Confirmed: at, Active: &a, Pending: &q}
	}
	b, err := encodeSubs(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseSubs(b); err != nil {
		t.Fatalf("the largest file doesn't read back: %v", err)
	}
	t.Logf("the largest file: %d bytes of %d", len(b), MaxSubsFile)
	// Past the cap (more phones than the parser takes, so only the size
	// check can refuse it before the bytes are written).
	for i := range 64 {
		name := fmt.Sprintf("x%02d", i)
		m[name] = m[fmt.Sprintf("%s%02d", strings.Repeat("p", 30), 0)].clone()
		m[name].Name = name
	}
	if _, err := encodeSubs(m); err == nil {
		t.Fatal("encoded past the cap")
	}
	h := newNotifyHarness(t)
	before, _ := os.ReadFile(h.store.path(SubsFile))
	h.s.nmu.Lock()
	err = h.s.saveSubsLocked(m)
	h.s.nmu.Unlock()
	if err == nil {
		t.Fatal("saved past the cap")
	}
	if after, _ := os.ReadFile(h.store.path(SubsFile)); !bytes.Equal(before, after) {
		t.Fatal("the file was touched")
	}
}

// running reports whether any goroutine is in the function call names, as
// a stack trace writes it.
func running(call string) bool {
	stacks := make([]byte, 1<<20)
	return bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte(call))
}

// confirmPending is phone-notify-confirm for the pending version on
// file (1 when there is none).
func confirmPending(s *Server, name, number string) (int, error) {
	s.nmu.Lock()
	v := uint64(1)
	if p := s.nsubs[name]; p != nil && p.Pending != nil {
		v = p.Pending.Version
	}
	s.nmu.Unlock()
	return s.NotifyConfirm(name, v, number)
}

// N2: Close during a confirmation blocked on its reservation's write. The
// caller hears that the outcome is unknown, not "stopped", and reads
// nothing the call still writes (-race); the call, released, finishes
// and Close joins it.
func TestNotifyConfirmClosing(t *testing.T) {
	h := newNotifyHarness(t)
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
		t.Fatal(err)
	}
	n := h.number(t)
	entered, release := make(chan struct{}), make(chan struct{})
	h.s.nmu.Lock()
	h.s.writeSubs = func(p string, b []byte) error {
		select {
		case <-entered:
		default:
			close(entered)
			<-release
		}
		return writeAtomic(p, b)
	}
	h.s.nmu.Unlock()
	type answer struct {
		left int
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		left, err := confirmPending(h.s, "iphone", n)
		got <- answer{left, err}
	}()
	<-entered
	closed := make(chan error, 1)
	go func() { closed <- h.s.Close() }()
	// Released once the caller has returned, or it could be answered by
	// the finished call; but with nothing ordering the two for -race,
	// which then sees any value they share. A channel, a lock or an atomic
	// would order them; reading the goroutines' stacks doesn't.
	<-h.s.ctx.Done()
	waitFor(t, "the caller to return", func() bool { return !running("phone.confirmPending(") })
	close(release)
	a := <-got
	if !errors.Is(a.err, errConfirmClosing) || a.left != 0 {
		t.Fatalf("during Close: %d %v", a.left, a.err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if f := h.file(t)["iphone"]; f.Active == nil || f.Confirmed.IsZero() {
		t.Fatalf("the call didn't finish: %+v", f)
	}
}

// N4: a wake ends every send in flight (its TTL was worked out before
// the suspend) and discards every pending subscription, its number with
// it, as it ends pairings; the active subscription stays.
func TestNotifyWake(t *testing.T) { testmem.Bubble(t, testNotifyWake) }

func testNotifyWake(t *testing.T) {
	g := &gateSender{}
	h := gatedOn(t, testmem.New(), g, nil)
	h.confirmed(t, h.push.SubscribeUnder(t, h.key.PublicKey()))
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Last = time.Time{}
	h.s.nmu.Unlock()
	let := g.lingering()
	defer let() // or a failure leaves the send for good
	sends := g.count()
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a send in flight", func() bool { return g.count() > sends })
	job := h.job()
	if job == nil {
		t.Fatal("no send in flight")
	}
	woke := make(chan error, 1)
	go func() { h.s.Woke(time.Hour); woke <- nil }()
	g.joined(t, woke, let)
	select {
	case <-job.done:
	default:
		t.Fatal("the send outlived the wake")
	}
	f := h.file(t)["iphone"]
	if f.Pending != nil || f.Active == nil {
		t.Fatalf("after the wake: %+v", f)
	}
	if v := h.view(t); v.State == web.NotifyWaiting {
		t.Fatalf("view %+v", v)
	}
	if _, err := confirmPending(h.s, "iphone", "123456"); !errors.Is(err, errNoPending) {
		t.Fatalf("a number after the wake: %v", err)
	}
	if p, err := h.s.NotifyPending("iphone"); err != nil || p.Version != 0 {
		t.Fatalf("pending after the wake: %+v %v", p, err)
	}

	// A wake whose discard can't be written still ends the number.
	g.holding(false)
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Last = time.Time{}
	h.s.nmu.Unlock()
	reqs := len(h.push.Requests())
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
		t.Fatal(err)
	}
	n := h.numberSince(t, reqs)
	h.s.nmu.Lock()
	h.s.writeSubs = func(string, []byte) error { return errors.New("disk full") }
	h.s.nmu.Unlock()
	h.s.Woke(time.Hour)
	h.s.nmu.Lock()
	h.s.writeSubs = writeAtomic
	h.s.nmu.Unlock()
	if _, err := confirmPending(h.s, "iphone", n); !errors.Is(err, errNoPending) {
		t.Fatalf("the right number after an unwritten wake: %v", err)
	}
	// The file still holds it; a restart within its ten minutes doesn't
	// bring it back (O1).
	q := h.file(t)["iphone"].Pending
	if q == nil {
		t.Fatal("the unwritten wake's pending one isn't on file: the restart proves nothing")
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	s2 := restartOn(h.harness)
	s2.newSender = h.s.newSender
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.NotifyConfirm("iphone", q.Version, n); !errors.Is(err, errNoPending) {
		t.Fatalf("the right number after a wake and a restart: %v", err)
	}
	if f := h.file(t)["iphone"]; f.Pending != nil || f.Active == nil {
		t.Fatalf("after the restart: %+v", f)
	}
}

// O1: a pending subscription on file at start is another process's and
// never confirmable: discarded before confirmation is enabled, and when
// that can't be written, refused in memory, still after writes work.
func TestNotifyRestartEndsPending(t *testing.T) {
	h := newNotifyHarness(t)
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
		t.Fatal(err)
	}
	n := h.number(t)
	q := h.file(t)["iphone"].Pending
	if q == nil || q.Sent != SentSent {
		t.Fatalf("not on file as sent: %+v", q)
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	// A start whose discard can't be written.
	s2 := restartOn(h.harness)
	s2.newSender = h.s.newSender
	var fail atomic.Bool
	fail.Store(true)
	s2.writeSubs = func(p string, b []byte) error {
		if fail.Load() {
			return errors.New("disk full")
		}
		return writeAtomic(p, b)
	}
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	if p, err := s2.NotifyPending("iphone"); err != nil || p.Version != 0 {
		t.Fatalf("described after the restart: %+v %v", p, err)
	}
	if _, err := s2.NotifyConfirm("iphone", q.Version, n); !errors.Is(err, errNoPending) {
		t.Fatalf("the right number after a restart: %v", err)
	}
	if h.file(t)["iphone"].Pending == nil {
		t.Fatal("the failing write wrote")
	}
	fail.Store(false)
	if _, err := s2.NotifyConfirm("iphone", q.Version, n); !errors.Is(err, errNoPending) {
		t.Fatalf("the right number once writes work: %v", err)
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
	// A plain restart writes the discard.
	s3 := restartOn(h.harness)
	s3.newSender = h.s.newSender
	if err := s3.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := s3.NotifyConfirm("iphone", q.Version, n); !errors.Is(err, errNoPending) {
		t.Fatalf("the right number after a plain restart: %v", err)
	}
	if f := h.file(t)["iphone"]; f.Pending != nil || f.Next != q.Version+1 {
		t.Fatalf("after a plain restart: %+v", f)
	}
}

// O2: a wake that resumes after Close has let daemon.lock go writes
// nothing: the file may be a successor's.
func TestNotifyWakeAfterClose(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h := newNotifyHarnessWith(t, func(h *harness) {
		h.s.inject = func(at string) {
			if at == "wake-sends" {
				once.Do(func() {
					close(held)
					<-release
				})
			}
		}
	})
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
		t.Fatal(err)
	}
	h.number(t)
	woke := make(chan struct{})
	go func() {
		defer close(woke)
		h.s.Woke(time.Hour)
	}()
	<-held
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	waitLockFree(t, h.store)
	// The successor's file, which the old process must leave alone.
	succ := []byte(`{"version":2,"phones":[]}`)
	if err := writeAtomic(h.store.path(SubsFile), succ); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-woke
	if got, _ := os.ReadFile(h.store.path(SubsFile)); !bytes.Equal(got, succ) {
		t.Fatalf("the old process wrote after Close: %s", got)
	}
}

// N1: what phone-notify-pending says: nothing, a first subscription, one
// replacing the active one, and one after the active one was turned off
// (the confirmation's date kept through off); a number for any other
// version than the one described is refused and costs no try.
func TestNotifyPendingDescribed(t *testing.T) {
	h := newNotifyHarness(t)
	if p, err := h.s.NotifyPending("iphone"); err != nil || p.Version != 0 {
		t.Fatalf("none: %+v %v", p, err)
	}
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
		t.Fatal(err)
	}
	n := h.number(t)
	p, err := h.s.NotifyPending("iphone")
	if err != nil || p.Version == 0 || !p.Confirmed.IsZero() || p.Active {
		t.Fatalf("first: %+v %v", p, err)
	}
	if _, err := h.s.NotifyConfirm("iphone", p.Version+1, n); !errors.Is(err, errChanged) {
		t.Fatalf("another version: %v", err)
	}
	if f := h.file(t)["iphone"]; f.Pending == nil || f.Pending.Tries != 0 {
		t.Fatalf("the refused version cost a try: %+v", f.Pending)
	}
	before := time.Now().Add(-time.Second)
	if _, err := h.s.NotifyConfirm("iphone", p.Version, n); err != nil {
		t.Fatal(err)
	}
	again := func() control.NotifyPending {
		t.Helper()
		h.s.nmu.Lock()
		h.s.nsubs["iphone"].Last = time.Time{}
		h.s.nmu.Unlock()
		if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
			t.Fatal(err)
		}
		h.number(t)
		p, err := h.s.NotifyPending("iphone")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p = again()
	if p.Version == 0 || !p.Active || p.Confirmed.Before(before) {
		t.Fatalf("replacing: %+v", p)
	}
	confirmed := p.Confirmed
	if _, err := h.s.Unsubscribe(h.id); err != nil {
		t.Fatal(err)
	}
	// Off keeps when the pairing last confirmed one, on file too.
	if f := h.file(t)["iphone"]; f.Active != nil || !f.Confirmed.Equal(confirmed.Truncate(time.Second)) {
		t.Fatalf("off: %+v", f)
	}
	p = again()
	if p.Version == 0 || p.Active || !p.Confirmed.Equal(confirmed) {
		t.Fatalf("after off: %+v, confirmed %v", p, confirmed)
	}
	// A pending whose tries are spent describes nothing.
	h.s.nmu.Lock()
	h.s.nsubs["iphone"].Pending.Tries = control.PhoneTries
	h.s.nmu.Unlock()
	if p, err := h.s.NotifyPending("iphone"); err != nil || p.Version != 0 {
		t.Fatalf("spent: %+v %v", p, err)
	}
}

// N6: a Last or Day from a clock that ran ahead, years ahead, persisted
// and read back intact after a restart, doesn't lock enablement out;
// one within a gap still holds it.
func TestNotifyFutureClock(t *testing.T) {
	h := newNotifyHarness(t)
	if _, err := h.sub(h.push.SubscribeUnder(t, h.key.PublicKey()), true); err != nil {
		t.Fatal(err)
	}
	h.number(t)
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	ahead := time.Now().UTC().AddDate(5, 0, 0).Truncate(time.Second)
	m := h.file(t)
	p := m["iphone"]
	p.Pending, p.Last, p.Day, p.Sends = nil, ahead, ahead.Format(time.DateOnly), NotifyDailyCap
	b, err := encodeSubs(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(h.store.path(SubsFile), b); err != nil {
		t.Fatal(err)
	}
	s2 := restartOn(h.harness)
	s2.newSender = h.s.newSender
	if err := s2.Start(); err != nil {
		t.Fatal(err)
	}
	s2.nmu.Lock()
	got := *s2.nsubs["iphone"]
	s2.nmu.Unlock()
	if !got.Last.Equal(ahead) || got.Day != ahead.Format(time.DateOnly) || got.Sends != NotifyDailyCap {
		t.Fatalf("not read back intact: %+v", got)
	}
	a := h.push.SubscribeUnder(t, h.key.PublicKey())
	sub := web.NotifySub{Endpoint: a.Endpoint, P256DH: a.P256DH, Auth: a.Auth, Key: h.key.PublicKey(), Tap: true}
	if v, err := s2.Subscribe(h.id, sub); err != nil || v.State != web.NotifyWaiting {
		t.Fatalf("locked out by a future clock: %+v %v", v, err)
	}
	s2.nmu.Lock()
	got = *s2.nsubs["iphone"]
	s2.nmu.Unlock()
	if today := time.Now().UTC().Format(time.DateOnly); got.Day != today || got.Sends != 1 || got.Last.After(time.Now()) {
		t.Fatalf("the new pending didn't rewrite them: %+v", got)
	}
	// A Last a little ahead (a small step) still holds the gap.
	s2.nmu.Lock()
	s2.nsubs["iphone"].Last = time.Now().Add(PendingGap / 2)
	s2.nmu.Unlock()
	b2 := h.push.SubscribeUnder(t, h.key.PublicKey())
	if _, err := s2.Subscribe(h.id, web.NotifySub{Endpoint: b2.Endpoint, P256DH: b2.P256DH, Auth: b2.Auth, Key: h.key.PublicKey(), Tap: true}); !errors.Is(err, web.ErrNotifyWait) {
		t.Fatalf("a Last just ahead: %v", err)
	}
}
