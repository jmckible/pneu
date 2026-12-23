package web

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/unsub"
	"github.com/jmckible/pneu/internal/unsub/unsubtest"
)

// correctFixture is the two-account fixture with a real attention engine
// on personal (work off), its sender checks answered by a fake resolver
// that publishes one key for signed.example.
type correctFixture struct {
	t    *testing.T
	s    *Server
	sync *fakeSyncer
	e    *attention.Engine
	dir  string
	acct testmail.Account
	key  ed25519.PrivateKey
	n    int
}

func newCorrectFixture(t *testing.T, prep ...func(dir string)) *correctFixture {
	t.Helper()
	env := testmail.Setup(t)
	s := serverFor(t, env.Accounts)
	sync := &fakeSyncer{pushes: map[string]int{}}
	s.Syncer = sync
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	record := unsubtest.KeyRecord(key.Public().(ed25519.PublicKey))
	v := &unsub.Verifier{LookupTXT: func(_ context.Context, name string) ([]string, error) {
		if name == "k1._domainkey.signed.example." || name == "k1._domainkey.github.com." {
			return []string{record}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}}
	p := s.byName["personal"]
	dir := attention.Dir(t.TempDir())
	for _, f := range prep {
		f(dir)
	}
	e := attention.New(attention.Options{Dir: dir, Verifier: v, OnChange: s.AttentionChanged, OnHealth: s.AttentionHealth,
		Accounts: []attention.Account{{Name: "personal", Maildir: p.Maildir, Mail: p}}})
	t.Cleanup(e.Close)
	s.Attention = e
	return &correctFixture{t: t, s: s, sync: sync, e: e, dir: dir, acct: env.Account(t, "personal"), key: key}
}

// deliver files msg into personal's maildir under name, indexes it and
// puts it in the inbox.
func (f *correctFixture) deliver(name, id, msg string) {
	f.t.Helper()
	p := filepath.Join(f.acct.Root, "gmail", "mail", "cur", name+":2,")
	if err := os.WriteFile(p, []byte(msg), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.acct.Notmuch(f.t, "new", "--quiet")
	f.acct.Notmuch(f.t, "tag", "+inbox", "--", testmail.QuoteID(id))
}

func (f *correctFixture) msg(id string, lines ...string) string {
	f.n++
	date := time.Date(2026, 12, 1, 0, f.n, 0, 0, time.UTC).Format(time.RFC1123Z)
	return strings.Join(lines, "\n") + "\nTo: robin@hale.example\nSubject: s " + id + "\nDate: " + date +
		"\nMessage-ID: <" + id + ">\n\nHello.\n"
}

func (f *correctFixture) sign(msg string) string {
	return f.signAs(msg, "signed.example")
}

// signAs signs msg for domain, whose key the fixture's DNS answers too
// (signed.example and github.com).
func (f *correctFixture) signAs(msg, domain string) string {
	return unsubtest.Sign(msg, f.key, domain, "k1", "from:to:subject:date:message-id:list-id")
}

// run runs the engine's passes until the test ends.
func (f *correctFixture) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.e.Run(ctx); close(done) }()
	f.t.Cleanup(func() { cancel(); <-done })
}

// eventually waits for ok, a pass being asynchronous.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

func (f *correctFixture) level(id string) (attention.Level, attention.By, bool) {
	v, ok := f.e.Verdict("personal", id)
	return v.Attention, v.By, ok
}

func setAttn(s http.Handler, account, ids, level string, mods ...func(*http.Request)) *httptest.ResponseRecorder {
	return postTo(s, "/attention", form("account", account, "ids", ids, "level", level), mods...)
}

func attnOK(t *testing.T, w *httptest.ResponseRecorder) attnResponse {
	t.Helper()
	var resp attnResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil || !resp.OK || resp.ID == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return resp
}

func getPreview(t *testing.T, s http.Handler, account, id string) (int, attnPreviewJSON) {
	t.Helper()
	w := do(s, "GET", "/attention/"+url.PathEscape(account)+"/"+url.PathEscape(id), withCookie)
	var p attnPreviewJSON
	json.Unmarshal(w.Body.Bytes(), &p)
	return w.Code, p
}

func makeRule(s http.Handler, token, level string, extra ...string) *httptest.ResponseRecorder {
	return postTo(s, "/attention/rule", form(append([]string{"token", token, "level", level}, extra...)...))
}

func undoWith(t *testing.T, s http.Handler, id string) tagResponse {
	t.Helper()
	w := post(s, form("action", "undo", "id", id))
	var resp tagResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil {
		t.Fatalf("undo %s: %d %s", id, w.Code, w.Body)
	}
	return resp
}

const kitchen = "personal: Kitchen quote - revised"

// This thread: the ids the page rendered become the user's verdict, the
// row moves to the list its level says, the view and the bar hear of it,
// and z puts it back.
func TestAttnSet(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	k := find(t, rows(t, s, "/"), "Kitchen quote")
	if k.Attn != "today" || k.AttnBy != byNone {
		t.Fatalf("kitchen before: %q by %q", k.Attn, k.AttnBy)
	}
	c := s.Hub.Subscribe()
	for len(s.statusNow) > 0 {
		<-s.statusNow
	}
	// Ids from another account, or none the account holds, are left out;
	// only the account's inbox messages the page sent are written.
	ids := esc(append(slices.Clone(k.MsgIDs), "deploy-summary-20260918@ci.northwind.example", "nobody@nowhere.example")...)
	resp := attnOK(t, setAttn(s, "personal", ids, "later", func(r *http.Request) { r.Header.Set("X-Pneu-Window", strings.Repeat("a", 32)) }))
	if resp.Action != "attention" || resp.Level != "later" || len(resp.IDs) != len(k.MsgIDs) || resp.Gen != s.view.gen {
		t.Fatalf("response %+v", resp)
	}
	for _, id := range k.MsgIDs {
		if l, by, _ := f.level(id); l != attention.Later || by != attention.ByUser {
			t.Errorf("%s: %s by %s", id, l, by)
		}
	}
	if _, ok := f.e.Verdict("personal", "deploy-summary-20260918@ci.northwind.example"); ok {
		t.Error("a verdict for work's message on personal")
	}
	var ev ViewEvent
	json.Unmarshal(nextEvent(t, c, "view"), &ev)
	if ev.From != strings.Repeat("a", 32) || !slices.Equal(ev.Threads, []ThreadRef{{"personal", k.Thread}}) {
		t.Errorf("view %+v", ev)
	}
	if len(s.statusNow) == 0 {
		t.Error("no status rewrite")
	}
	if slices.Contains(keys(rows(t, s, "/")), kitchen) {
		t.Error("kitchen still in Inbox")
	}
	later := find(t, rows(t, s, "/later"), "Kitchen quote")
	if later.Attn != "later" || later.AttnBy != byUser {
		t.Errorf("later row %q by %q", later.Attn, later.AttnBy)
	}
	// The thread page carries its level, who set it, and its inbox ids.
	body := getOK(t, s, "/t/personal/"+k.Thread)
	if !strings.Contains(body, `data-attn="later" data-attn-by="user" data-attn-ids="`+attrEsc(esc(k.MsgIDs...))+`"`) {
		t.Errorf("thread page without its attention: %.400s", body)
	}

	u := undoWith(t, s, resp.ID)
	if u.Undid != "attention" || len(u.IDs) != len(k.MsgIDs) || u.Kept != 0 || u.Gen != s.view.gen {
		t.Fatalf("undo %+v", u)
	}
	for _, id := range k.MsgIDs {
		if _, ok := f.e.Verdict("personal", id); ok {
			t.Errorf("%s: a verdict after undo", id)
		}
	}
	if !slices.Contains(keys(rows(t, s, "/")), kitchen) {
		t.Error("kitchen not back in Inbox")
	}
	if n := f.sync.count("personal"); n != 0 {
		t.Errorf("a correction wrote tags: %d pushes", n)
	}
}

func attrEsc(s string) string { return strings.ReplaceAll(s, "+", "&#43;") }

// Every refusal answers as a tag action's would, and writes nothing.
func TestAttnSetRefused(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	k := find(t, rows(t, s, "/"), "Kitchen quote")
	ids := esc(k.MsgIDs...)
	var many []string
	for i := range maxTagIDs + 1 {
		many = append(many, fmt.Sprintf("m%d@x", i))
	}
	cases := []struct {
		name string
		w    *httptest.ResponseRecorder
		code int
	}{
		{"bad level", setAttn(s, "personal", ids, "urgent"), 400},
		{"no level", setAttn(s, "personal", ids, ""), 400},
		{"unknown account", setAttn(s, "nobody", ids, "later"), 400},
		{"attention off", setAttn(s, "work", esc("deploy-summary-20260918@ci.northwind.example"), "later"), 409},
		{"none of them here", setAttn(s, "personal", esc("deploy-summary-20260918@ci.northwind.example"), "later"), 400},
		{"no ids", setAttn(s, "personal", "", "later"), 400},
		{"too many ids", setAttn(s, "personal", esc(many...), "later"), 400},
		{"thread instead of ids", postTo(s, "/attention", form("account", "personal", "thread", k.Thread, "level", "later")), 400},
		{"wrong origin", setAttn(s, "personal", ids, "later", func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }), 403},
		{"no origin", setAttn(s, "personal", ids, "later", func(r *http.Request) { r.Header.Del("Origin") }), 403},
		{"wrong host", setAttn(s, "personal", ids, "later", func(r *http.Request) { r.Host = "evil.example:7317" }), 421},
		{"GET", do(s, "GET", "/attention?account=personal&level=later&ids="+url.QueryEscape(ids), withCookie), 405},
	}
	for _, c := range cases {
		if c.w.Code != c.code {
			t.Errorf("%s: %d %s", c.name, c.w.Code, c.w.Body)
		}
	}
	// Read-only (the first pull): refused, as a tag write is.
	f.sync.setStatus("personal", pulling(10, 100))
	if w := setAttn(s, "personal", ids, "later"); w.Code != 409 || !strings.Contains(w.Body.String(), "still downloading") {
		t.Errorf("read-only: %d %s", w.Code, w.Body)
	}
	f.sync.setStatus("personal", gmi.Status{State: gmi.StateReady, Pulled: true})
	for _, id := range k.MsgIDs {
		if _, ok := f.e.Verdict("personal", id); ok {
			t.Fatalf("%s: written by a refused request", id)
		}
	}
	// Unhealthy (the verdict file can't be written): the lists aren't
	// sorted, and a correction is refused.
	if err := os.Chmod(f.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(f.dir, 0o700)
	if w := setAttn(s, "personal", ids, "later"); w.Code != 503 {
		t.Errorf("write failing: %d %s", w.Code, w.Body)
	}
	if f.e.Health("personal") != attention.HealthWrite {
		t.Fatalf("health %s", f.e.Health("personal"))
	}
	os.Chmod(f.dir, 0o700)
	if w := setAttn(s, "personal", ids, "later"); w.Code != 503 || !strings.Contains(w.Body.String(), "store-unwritable") {
		t.Errorf("unhealthy: %d %s", w.Code, w.Body)
	}
}

// The ring holds tag and attention inverses together; z takes them newest
// first, each through its own kind.
func TestUndoRingInterleaved(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	rs := rows(t, s, "/")
	k, cabin, maya, photos := find(t, rs, "Kitchen quote"), find(t, rs, "Cabin weekend"), find(t, rs, "🎉 You're invited"), find(t, rs, "Photos from the trip")

	tagOK(t, s, form("account", "personal", "ids", esc(k.ThreadIDs...), "action", "archive"))
	attnOK(t, setAttn(s, "personal", esc(cabin.MsgIDs...), "later"))
	tagOK(t, s, form("account", "personal", "ids", esc(maya.MsgIDs...), "action", "star"))
	attnOK(t, setAttn(s, "personal", esc(photos.MsgIDs...), "never"))
	writes := len(f.sync.noted("personal"))

	if u := tagOK(t, s, form("action", "undo")); u.Undid != "attention" || len(u.Changes) != 0 {
		t.Fatalf("first z: %+v", u)
	}
	if _, ok := f.e.Verdict("personal", photos.MsgIDs[0]); ok || len(f.sync.noted("personal")) != writes {
		t.Fatal("z didn't undo the correction alone")
	}
	if u := tagOK(t, s, form("action", "undo")); u.Undid != "star" || has(t, f.acct, maya.MsgIDs[0], "flagged") {
		t.Fatalf("second z: %+v", u)
	}
	if _, ok := f.e.Verdict("personal", cabin.MsgIDs[0]); !ok {
		t.Fatal("the star's undo touched a verdict")
	}
	writes = len(f.sync.noted("personal"))
	if u := tagOK(t, s, form("action", "undo")); u.Undid != "attention" || len(f.sync.noted("personal")) != writes {
		t.Fatalf("third z: %+v", u)
	}
	if _, ok := f.e.Verdict("personal", cabin.MsgIDs[0]); ok {
		t.Fatal("cabin's verdict stayed")
	}
	if u := tagOK(t, s, form("action", "undo")); u.Undid != "archive" || !has(t, f.acct, k.MsgIDs[0], "inbox") {
		t.Fatalf("fourth z: %+v", u)
	}
	if w := post(s, form("action", "undo")); w.Code != 409 {
		t.Errorf("empty ring: %d", w.Code)
	}
}

// An undo after a newer correction of the same messages leaves the newer
// one and says so; undoing the newer restores the older.
func TestUndoAfterNewer(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	cabin := find(t, rows(t, s, "/"), "Cabin weekend")
	first := attnOK(t, setAttn(s, "personal", esc(cabin.MsgIDs...), "later"))
	second := attnOK(t, setAttn(s, "personal", esc(cabin.MsgIDs...), "never"))
	gen := s.view.gen
	u := undoWith(t, s, first.ID)
	if u.Kept != len(cabin.MsgIDs) || len(u.IDs) != 0 || u.Epoch != "" || s.view.gen != gen {
		t.Fatalf("undo under a newer correction: %+v", u)
	}
	if l, _, _ := f.level(cabin.MsgIDs[0]); l != attention.Never {
		t.Fatalf("the newer correction went: %s", l)
	}
	if w := post(s, form("action", "undo", "id", first.ID)); w.Code != 409 || undoOutcome(w) != undoGone {
		t.Errorf("the spent entry: %d %s", w.Code, w.Body)
	}
	undoWith(t, s, second.ID)
	if l, by, _ := f.level(cabin.MsgIDs[0]); l != attention.Later || by != attention.ByUser {
		t.Fatalf("after undoing the newer: %s by %s", l, by)
	}
	// Read-only re-checked at undo: refused, and the entry stays.
	third := attnOK(t, setAttn(s, "personal", esc(cabin.MsgIDs...), "now"))
	f.sync.setStatus("personal", pulling(1, 2))
	if w := post(s, form("action", "undo", "id", third.ID)); w.Code != 409 || undoOutcome(w) != undoLater {
		t.Errorf("read-only undo: %d %s", w.Code, w.Body)
	}
	f.sync.setStatus("personal", gmi.Status{State: gmi.StateReady, Pulled: true})
	undoWith(t, s, third.ID)
}

// This sender: the preview says what a rule would bind and whether the
// sender is verified; the rule is made from its token alone, once.
func TestAttnRule(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	f.deliver("v1", "v1@x", f.sign(f.msg("v1@x", "From: News <news@signed.example>")))
	f.deliver("v2", "v2@x", f.sign(f.msg("v2@x", "From: news@signed.example")))
	f.deliver("u1", "u1@x", f.msg("u1@x", "From: shop@unsigned.example"))
	f.deliver("l1", "l1@x", f.sign(f.msg("l1@x", "From: list@signed.example", "List-Id: Team <team.signed.example>")))
	f.run()
	f.e.Kick("personal")
	eventually(t, "the first pass", func() bool { _, _, ok := f.level("u1@x"); return ok })

	code, p := getPreview(t, s, "personal", "v1@x")
	if code != 200 || p.From != "news@signed.example" || p.List != "" || !p.Verified || len(p.Token) != 32 || p.Current == nil ||
		p.Current.Attention != "today" || p.Current.By != byAuto {
		t.Fatalf("verified preview: %d %+v", code, p)
	}
	w := makeRule(s, p.Token, "later", "account", "work")
	resp := attnOK(t, w)
	if resp.Action != "rule" || resp.Account != "personal" || resp.Capped {
		t.Fatalf("rule %+v", resp)
	}
	eventually(t, "the rule reaching both", func() bool {
		a, by1, _ := f.level("v1@x")
		b, by2, _ := f.level("v2@x")
		return a == attention.Later && b == attention.Later && by1 == attention.ByRule && by2 == attention.ByRule
	})
	if code, p := getPreview(t, s, "personal", "v2@x"); code != 200 || p.Current == nil || p.Current.By != byRule {
		t.Errorf("preview under the rule: %+v", p.Current)
	}
	if w := makeRule(s, p.Token, "never"); w.Code != 409 {
		t.Errorf("token used twice: %d %s", w.Code, w.Body)
	}

	// A second rule for the same sender replaces the first; undoing it
	// puts the first back, and undoing that removes it.
	_, p2 := getPreview(t, s, "personal", "v2@x")
	second := attnOK(t, makeRule(s, p2.Token, "never"))
	eventually(t, "the replacing rule", func() bool { l, _, _ := f.level("v1@x"); return l == attention.Never })
	if u := undoWith(t, s, second.ID); u.Undid != "rule" || u.RuleKept {
		t.Fatalf("undo the replacement: %+v", u)
	}
	eventually(t, "the first rule back", func() bool { l, _, _ := f.level("v1@x"); return l == attention.Later })
	undoWith(t, s, resp.ID)
	eventually(t, "no rule", func() bool { l, by, _ := f.level("v1@x"); return l == attention.Today && by == attention.ByRule })
	if v, _ := f.e.Verdict("personal", "v1@x"); v.Ruled {
		t.Fatal("still decided by the user's rule")
	}
	// Undoing a rule that changed since leaves it.
	_, p3 := getPreview(t, s, "personal", "v1@x")
	r3 := attnOK(t, makeRule(s, p3.Token, "later"))
	_, p4 := getPreview(t, s, "personal", "v1@x")
	attnOK(t, makeRule(s, p4.Token, "never"))
	if u := undoWith(t, s, r3.ID); !u.RuleKept || u.Epoch != "" {
		t.Errorf("undo under a newer rule: %+v", u)
	}

	// Unverified: the preview says so, and now is stored but capped.
	code, pu := getPreview(t, s, "personal", "u1@x")
	if code != 200 || pu.From != "shop@unsigned.example" || pu.Verified || pu.Token == "" {
		t.Fatalf("unverified preview: %d %+v", code, pu)
	}
	if r := attnOK(t, makeRule(s, pu.Token, "now")); !r.Capped {
		t.Fatalf("now for an unverified sender, not capped: %+v", r)
	}
	eventually(t, "the capped rule", func() bool {
		v, _ := f.e.Verdict("personal", "u1@x")
		return v.Ruled && v.Attention == attention.Today
	})

	// A list binds the list and the domain that signed it.
	if _, pl := getPreview(t, s, "personal", "l1@x"); pl.List != "team.signed.example" || pl.Domain != "signed.example" || pl.From != "" || !pl.Verified {
		t.Errorf("list preview %+v", pl)
	}

	// An expired token makes nothing.
	_, pe := getPreview(t, s, "personal", "u1@x")
	s.attnTokens.Now = func() time.Time { return time.Now().Add(unsub.TokenTTL + time.Second) }
	if w := makeRule(s, pe.Token, "never"); w.Code != 409 {
		t.Errorf("expired token: %d", w.Code)
	}
	s.attnTokens.Now = nil
	for _, bad := range []string{"", "nonsense", strings.Repeat("0", 32)} {
		if w := makeRule(s, bad, "later"); w.Code != 409 {
			t.Errorf("token %q: %d", bad, w.Code)
		}
	}
	// A bad level keeps the token unspent; GET is no way to make a rule.
	_, pb := getPreview(t, s, "personal", "u1@x")
	if w := makeRule(s, pb.Token, "urgent"); w.Code != 400 {
		t.Errorf("bad level: %d", w.Code)
	}
	if w := do(s, "GET", "/attention/rule?token="+pb.Token+"&level=later", withCookie); w.Code != 405 && w.Code != 404 {
		t.Errorf("GET rule: %d", w.Code)
	}
	if w := makeRule(s, pb.Token, "later", "x", "y"); w.Code != 200 {
		t.Errorf("the token after a bad level: %d %s", w.Code, w.Body)
	}
	if w := postTo(s, "/attention/rule", form("token", pb.Token, "level", "later"), func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }); w.Code != 403 {
		t.Errorf("rule from another origin: %d", w.Code)
	}
}

// A message with no single sender binds nothing: no token, only the
// thread's own correction.
func TestAttnPreviewNoSender(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	f.deliver("two", "two@x", f.sign(f.msg("two@x", "From: a@signed.example", "From: b@signed.example")))
	// Two copies of one message that disagree on From.
	f.deliver("d1", "dup@x", f.sign(f.msg("dup@x", "From: a@signed.example")))
	f.n--
	f.deliver("d2", "dup@x", f.sign(f.msg("dup@x", "From: b@signed.example")))
	for _, id := range []string{"two@x", "dup@x"} {
		code, p := getPreview(t, s, "personal", id)
		if code != 200 || p.Reason != "no-sender" || p.Token != "" || p.From != "" || p.List != "" {
			t.Errorf("%s: %d %+v", id, code, p)
		}
	}
	for _, c := range []struct {
		account, id string
		code        int
	}{
		{"personal", "nobody@nowhere.example", 404},
		{"personal", "deploy-summary-20260918@ci.northwind.example", 404},
		{"work", "deploy-summary-20260918@ci.northwind.example", 409},
		{"nobody", "two@x", 400},
	} {
		if code, _ := getPreview(t, s, c.account, c.id); code != c.code {
			t.Errorf("%s/%s: %d", c.account, c.id, code)
		}
	}
	f.sync.setStatus("personal", pulling(1, 2))
	if code, _ := getPreview(t, s, "personal", "two@x"); code != 409 {
		t.Errorf("read-only preview: %d", code)
	}
}

// failingRecent is the engine with a recent-mail lookup that fails.
type failingRecent struct{ *attention.Engine }

func (failingRecent) Recent(context.Context, string, string) ([]attention.RecentMail, error) {
	return nil, errors.New("notmuch failed")
}

// noRecent is the engine whose recent-mail lookup couldn't run: no single
// From, or the message gone between reads.
type noRecent struct{ *attention.Engine }

func (noRecent) Recent(context.Context, string, string) ([]attention.RecentMail, error) {
	return nil, nil
}

// The preview carries the mail claiming the sender as its own field,
// apart from the binding and the token: newest first, itself among it,
// bounded, the sender's subjects as data. GitHub's mail and a bot's are
// the server's to say. A lookup that fails leaves the preview whole.
func TestAttnPreviewRecent(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	now := time.Now()
	at := func(id, from, subject string, d time.Duration, extra ...string) string {
		return strings.Join(append([]string{"From: " + from}, extra...), "\n") + "\nTo: robin@hale.example\nSubject: " + subject +
			"\nDate: " + now.Add(-d).Format(time.RFC1123Z) + "\nMessage-ID: <" + id + ">\n\nHello.\n"
	}
	markup := `<img src=x onerror="alert(1)"><b>Sale</b>`
	for i := 1; i <= 6; i++ {
		f.deliver(fmt.Sprintf("n%d", i), fmt.Sprintf("n%d@x", i), f.sign(at(fmt.Sprintf("n%d@x", i), "News <news@signed.example>", fmt.Sprintf("Issue %d", 10-i), time.Duration(i)*24*time.Hour)))
	}
	f.deliver("old", "old@x", f.sign(at("old@x", "news@signed.example", "Issue 0", 31*24*time.Hour)))
	f.deliver("mk", "mk@x", at("mk@x", "shop@unsigned.example", markup, time.Hour))
	f.deliver("l1", "l1@x", f.sign(at("l1@x", "list@signed.example", "Team notes", time.Hour, "List-Id: Team <team.signed.example>")))
	f.deliver("gh", "gh@x", f.signAs(at("gh@x", `"tidy-bot[bot]" <notifications@github.com>`, "Nightly report", time.Hour,
		"List-Id: example-org/widgets <widgets.example-org.github.com>", "X-GitHub-Reason: subscribed"), "github.com"))
	f.deliver("ghp", "ghp@x", f.signAs(at("ghp@x", `"Avery Quill" <notifications@github.com>`, "Re: the parser", time.Hour,
		"List-Id: example-org/widgets <widgets.example-org.github.com>", "X-GitHub-Reason: subscribed"), "github.com"))
	f.deliver("lone", "lone@x", f.sign(at("lone@x", "lone@signed.example", "Once", 31*24*time.Hour)))

	code, p := getPreview(t, s, "personal", "n2@x")
	var subj []string
	for _, r := range p.Recent {
		subj = append(subj, r.Subject)
		if r.Date == "" {
			t.Errorf("no date: %+v", r)
		}
	}
	if code != 200 || len(p.Token) != 32 || p.From != "news@signed.example" || strings.Join(subj, ",") != "Issue 9,Issue 8,Issue 7,Issue 6,Issue 5" || p.GitHub || p.Bot {
		t.Fatalf("recent: %d %+v", code, p)
	}
	// The sender's markup is a string in the JSON, never anything else.
	w := do(s, "GET", "/attention/personal/"+url.PathEscape("mk@x"), withCookie)
	if strings.Contains(w.Body.String(), "<img") {
		t.Errorf("markup unescaped in the JSON: %s", w.Body)
	}
	if _, p := getPreview(t, s, "personal", "mk@x"); len(p.Recent) != 1 || p.Recent[0].Subject != markup || p.Verified {
		t.Errorf("markup subject: %+v", p)
	}
	// A list's preview still names no From; its recent mail is From's.
	if _, p := getPreview(t, s, "personal", "l1@x"); p.From != "" || p.List != "team.signed.example" || len(p.Recent) != 1 || p.Recent[0].Subject != "Team notes" {
		t.Errorf("list: %+v", p)
	}
	// GitHub's mail, a bot's: said by the server, and a rule at now is
	// held at today for it, though it verified. A person on the same list,
	// verified, isn't.
	_, pg := getPreview(t, s, "personal", "gh@x")
	if !pg.GitHub || !pg.Bot || !pg.Verified || pg.List != "widgets.example-org.github.com" || pg.Domain != "github.com" || pg.Token == "" {
		t.Fatalf("github: %+v", pg)
	}
	if r := attnOK(t, makeRule(s, pg.Token, "now")); !r.Capped {
		t.Errorf("a verified bot's rule at now, not capped: %+v", r)
	}
	_, pp := getPreview(t, s, "personal", "ghp@x")
	if !pp.GitHub || pp.Bot || !pp.Verified || pp.List != "widgets.example-org.github.com" || pp.Domain != "github.com" || pp.Token == "" {
		t.Fatalf("github person: %+v", pp)
	}
	if r := attnOK(t, makeRule(s, pp.Token, "now")); r.Capped {
		t.Errorf("a verified person's rule at now, capped: %+v", r)
	}
	// A search that ran and found none is [], not null.
	w = do(s, "GET", "/attention/personal/"+url.PathEscape("lone@x"), withCookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"recent":[]`) {
		t.Errorf("none found: %d %s", w.Code, w.Body)
	}
	// No sender: no recent mail either.
	f.deliver("two", "two@x", f.sign(f.msg("two@x", "From: a@signed.example", "From: b@signed.example")))
	if _, p := getPreview(t, s, "personal", "two@x"); p.Reason != "no-sender" || p.Recent != nil {
		t.Errorf("no sender: %+v", p)
	}
	// A failed lookup: null, and the preview and its token stand.
	s.Attention = failingRecent{f.e}
	w = do(s, "GET", "/attention/personal/"+url.PathEscape("n2@x"), withCookie)
	var pf attnPreviewJSON
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &pf) != nil || pf.Token == "" || pf.Recent != nil || !strings.Contains(w.Body.String(), `"recent":null`) {
		t.Fatalf("failed lookup: %d %s", w.Code, w.Body)
	}
	attnOK(t, makeRule(s, pf.Token, "later"))
	// A lookup that couldn't run: null too, never "None".
	s.Attention = noRecent{f.e}
	w = do(s, "GET", "/attention/personal/"+url.PathEscape("n2@x"), withCookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"recent":null`) || !strings.Contains(w.Body.String(), `"token":"`) {
		t.Fatalf("no lookup: %d %s", w.Code, w.Body)
	}
}

// The same acts through the peer listener: no cookie, no Origin.
func TestAttnPeer(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	f.deliver("u1", "u1@x", f.msg("u1@x", "From: shop@unsigned.example"))
	h := s.PeerHandler(newGuard())
	k := find(t, rows(t, s, "/"), "Kitchen quote")
	w := doPeer(h, "POST", "/attention", form("account", "personal", "ids", esc(k.MsgIDs...), "level", "never").Encode(), nil)
	resp := attnOK(t, w)
	if l, _, _ := f.level(k.MsgIDs[0]); l != attention.Never {
		t.Fatalf("peer correction: %s", l)
	}
	w = doPeer(h, "GET", "/attention/personal/"+url.PathEscape("u1@x"), "", nil)
	var p attnPreviewJSON
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil || p.Token == "" || w.Header().Get(ProtocolHeader) == "" {
		t.Fatalf("peer preview: %d %s", w.Code, w.Body)
	}
	attnOK(t, doPeer(h, "POST", "/attention/rule", form("token", p.Token, "level", "later").Encode(), nil))
	if w := doPeer(h, "POST", "/tag", form("action", "undo", "id", resp.ID).Encode(), nil); w.Code != 200 {
		t.Fatalf("peer undo: %d %s", w.Code, w.Body)
	}
	if _, ok := f.e.Verdict("personal", k.MsgIDs[0]); ok {
		t.Error("the peer's undo left the verdict")
	}
}

func undoOutcome(w *httptest.ResponseRecorder) string {
	var e tagError
	json.Unmarshal(w.Body.Bytes(), &e)
	return e.Undo
}

// K1: a Message-ID that itself begins with "id:" is corrected as itself,
// never as the message its unprefixed form names (here outside the inbox).
func TestAttnSetPrefixedID(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	f.deliver("p1", "id:notice@x", f.msg("id:notice@x", "From: a@unsigned.example"))
	f.deliver("p2", "notice@x", f.msg("notice@x", "From: a@unsigned.example"))
	f.acct.Notmuch(t, "tag", "-inbox", "--", testmail.QuoteID("notice@x"))
	resp := attnOK(t, setAttn(f.s, "personal", esc("id:notice@x"), "never"))
	if len(resp.IDs) != 1 || resp.IDs[0] != esc("id:notice@x") {
		t.Fatalf("set %q", resp.IDs)
	}
	if l, by, _ := f.level("id:notice@x"); l != attention.Never || by != attention.ByUser {
		t.Errorf("the prefixed message: %s by %s", l, by)
	}
	if _, ok := f.e.Verdict("personal", "notice@x"); ok {
		t.Error("a verdict for the message outside the inbox")
	}
	// The unprefixed one, asked for itself, is outside the inbox.
	if w := setAttn(f.s, "personal", esc("notice@x"), "never"); w.Code != 400 {
		t.Errorf("outside the inbox: %d", w.Code)
	}
}

// K8: a failed undo says what became of its entry, and only a blocked
// one stays on the ring.
func TestUndoOutcomes(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	if w := post(s, form("action", "undo", "id", "00000000deadbeef")); undoOutcome(w) != undoGone {
		t.Errorf("no such entry: %d %s", w.Code, w.Body)
	}
	if w := post(s, form("action", "undo")); undoOutcome(w) != undoGone {
		t.Errorf("empty ring: %d %s", w.Code, w.Body)
	}
	cabin := find(t, rows(t, s, "/"), "Cabin weekend")
	k := find(t, rows(t, s, "/"), "Kitchen quote")
	tagEntry := tagOK(t, s, form("account", "personal", "ids", esc(k.ThreadIDs...), "action", "archive"))
	attnEntry := attnOK(t, setAttn(s, "personal", esc(cabin.MsgIDs...), "later"))

	// The first pull: blocked for now, both kinds kept.
	f.sync.setStatus("personal", pulling(1, 2))
	for _, id := range []string{attnEntry.ID, tagEntry.ID} {
		if w := post(s, form("action", "undo", "id", id)); w.Code != 409 || undoOutcome(w) != undoLater {
			t.Errorf("read-only undo %s: %d %s", id, w.Code, w.Body)
		}
	}
	f.sync.setStatus("personal", gmi.Status{State: gmi.StateReady, Pulled: true})

	// Unhealthy: checked before Apply, and the entry goes rather than block
	// the older ones under it.
	if err := os.Chmod(f.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	other := find(t, rows(t, s, "/"), "Photos from the trip")
	if w := setAttn(s, "personal", esc(other.MsgIDs...), "never"); w.Code != 503 {
		t.Fatalf("a write into a read-only directory: %d", w.Code)
	}
	os.Chmod(f.dir, 0o700)
	if h := f.e.Health("personal"); h != attention.HealthWrite {
		t.Fatalf("health %s", h)
	}
	if w := post(s, form("action", "undo", "id", attnEntry.ID)); w.Code != 503 || undoOutcome(w) != undoDropped {
		t.Errorf("unhealthy undo: %d %s", w.Code, w.Body)
	}
	if l, _, _ := f.level(cabin.MsgIDs[0]); l != attention.Later {
		t.Errorf("an unhealthy undo applied: %s", l)
	}
	if w := post(s, form("action", "undo", "id", attnEntry.ID)); undoOutcome(w) != undoGone {
		t.Errorf("the dropped entry: %d %s", w.Code, w.Body)
	}
	// What was under it still undoes.
	if u := tagOK(t, s, form("action", "undo")); u.Undid != "archive" {
		t.Errorf("the older undo: %+v", u)
	}
}

// K9: an undo names the threads its messages are in now, not those the
// correction saw: notmuch may have merged them since.
func TestUndoNamesThreadsNow(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	f.deliver("ta", "ta@x", f.msg("ta@x", "From: a@unsigned.example"))
	f.deliver("tb", "tb@x", f.msg("tb@x", "From: b@unsigned.example"))
	before := s.threadsOf(s.byName["personal"], []string{"ta@x"})
	resp := attnOK(t, setAttn(s, "personal", esc("ta@x"), "later"))
	// A reply to both joins their threads.
	f.deliver("tm", "tm@x", f.msg("tm@x", "From: c@unsigned.example", "References: <tb@x> <ta@x>", "In-Reply-To: <ta@x>"))
	now := s.threadsOf(s.byName["personal"], []string{"ta@x"})
	if len(now) != 1 || len(before) != 1 {
		t.Fatalf("threads %v then %v", before, now)
	}
	if now[0] == before[0] {
		t.Fatal("notmuch kept the corrected message's thread: the fixture shows no stale one")
	}
	c := s.Hub.Subscribe()
	undoWith(t, s, resp.ID)
	var ev ViewEvent
	json.Unmarshal(nextEvent(t, c, "view"), &ev)
	if !slices.Equal(ev.Threads, now) {
		t.Errorf("undo named %v, the thread now is %v (was %v)", ev.Threads, now, before)
	}
}

// K10: a correction at the cap that evicts another message's automatic
// verdict says so with a view no window skips, the writer's included.
func TestAttnSetEvicts(t *testing.T) {
	t.Parallel()
	const maya, mayaRow = "maya40-invite-8d2f@example.net", "personal: 🎉 You're invited: Maya turns 40"
	f := newCorrectFixture(t, func(dir string) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		b.WriteString(`{"version":1,"revision":0,"verdicts":{`)
		files := strings.Repeat("0", 64)
		row := func(id, level, at string) {
			fmt.Fprintf(&b, `%q:{"kind":"","attention":%q,"by":"rule","final":false,"verified":false,"at":%q,"files":%q}`, id, level, at, files)
		}
		// The oldest automatic verdict is the one eviction takes.
		row(maya, "later", "2020-01-02T00:00:00Z")
		for i := 1; i < 50_000; i++ {
			b.WriteString(",")
			row(fmt.Sprintf("fill-%05d@x", i), "today", "2026-06-01T00:00:00Z")
		}
		b.WriteString(`},"rules":[]}` + "\n")
		if err := os.WriteFile(filepath.Join(dir, "personal.json"), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	s := f.s
	if !slices.Contains(keys(rows(t, s, "/later")), mayaRow) {
		t.Fatalf("maya's invitation isn't in Later: %q (health %s)", keys(rows(t, s, "/later")), f.e.Health("personal"))
	}
	cabin := find(t, rows(t, s, "/"), "Cabin weekend")
	c := s.Hub.Subscribe()
	wid := strings.Repeat("b", 32)
	attnOK(t, setAttn(s, "personal", esc(cabin.MsgIDs...), "now", func(r *http.Request) { r.Header.Set("X-Pneu-Window", wid) }))
	if _, ok := f.e.Verdict("personal", maya); ok {
		t.Fatal("nothing was evicted: the fixture didn't fill the cap")
	}
	var first, second ViewEvent
	json.Unmarshal(nextEvent(t, c, "view"), &first)
	json.Unmarshal(nextEvent(t, c, "view"), &second)
	if first.From != wid || len(first.Threads) == 0 {
		t.Errorf("the correction's own view: %+v", first)
	}
	if second.From != "" || second.Threads != nil || second.Gen != first.Gen+1 {
		t.Errorf("no unnamed view after an eviction: %+v", second)
	}
	if !slices.Contains(keys(rows(t, s, "/")), mayaRow) {
		t.Error("maya's invitation, its verdict evicted, isn't back in Inbox")
	}
}

// K11: a preview is admitted before it does any work, attention's
// previews have their own slots, and past a bounded queue it is busy at
// once.
func TestAttnPreviewAdmission(t *testing.T) {
	t.Parallel()
	f := newCorrectFixture(t)
	s := f.s
	f.deliver("u1", "u1@x", f.msg("u1@x", "From: shop@unsigned.example"))
	short := func(d time.Duration) func(*http.Request) {
		return func(r *http.Request) {
			withCookie(r)
			ctx, cancel := context.WithTimeout(r.Context(), d)
			t.Cleanup(cancel)
			*r = *r.WithContext(ctx)
		}
	}
	// Unsubscribe's slots all held: attention's previews don't wait on them.
	for range unsubPreviews {
		s.unsubSlots <- struct{}{}
	}
	if w := do(s, "GET", "/attention/personal/"+url.PathEscape("u1@x"), withCookie); w.Code != 200 {
		t.Errorf("with unsubscribe's slots taken: %d %s", w.Code, w.Body)
	}
	for range unsubPreviews {
		<-s.unsubSlots
	}
	// Attention's own all held: even a message that doesn't exist waits
	// for a slot (no notmuch before admission), and is busy at its deadline.
	for range attnPreviews {
		s.attnSlots <- struct{}{}
	}
	start := time.Now()
	if w := do(s, "GET", "/attention/personal/"+url.PathEscape("nobody@nowhere.example"), short(150*time.Millisecond)); w.Code != 503 || time.Since(start) < 150*time.Millisecond {
		t.Errorf("no slot: %d %s after %v, want busy at its deadline, before any lookup", w.Code, w.Body, time.Since(start))
	}
	if len(s.attnQueue) != 0 {
		t.Errorf("the queue kept %d places", len(s.attnQueue))
	}
	// The queue full: busy at once, whatever the deadline.
	for range attnQueued {
		s.attnQueue <- struct{}{}
	}
	// One that waited for a place or a slot, none of which comes free, would
	// have been here until its deadline.
	start = time.Now()
	if w := do(s, "GET", "/attention/personal/"+url.PathEscape("u1@x"), withCookie); w.Code != 503 || time.Since(start) >= unsubPreviewWait {
		t.Errorf("queue full: %d after %v", w.Code, time.Since(start))
	}
	for range attnQueued {
		<-s.attnQueue
	}
	for range attnPreviews {
		<-s.attnSlots
	}
	if w := do(s, "GET", "/attention/personal/"+url.PathEscape("u1@x"), withCookie); w.Code != 200 {
		t.Errorf("slots free again: %d", w.Code)
	}
}
