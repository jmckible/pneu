package attention

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/attention/model"
	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/unsub/unsubtest"
)

// docs/attention.md "As built: what the levels mean".

// read takes the unread tag off a delivered message.
func (f *fixture) read(id string) {
	f.t.Helper()
	f.acct.Notmuch(f.t, "tag", "-unread", "--", testmail.QuoteID(id))
}

// move renames a message's one file, so its verdict's files differ and the
// next pass decides it again.
func (f *fixture) move(p, name string) string {
	f.t.Helper()
	q := filepath.Join(filepath.Dir(p), name+":2,")
	if err := os.Rename(p, q); err != nil {
		f.t.Fatal(err)
	}
	f.acct.Notmuch(f.t, "new", "--quiet")
	return q
}

// Mail already read when pneu first judges it is today, final and kept,
// ahead of GitHub, a known correspondent and bulk headers; it never goes
// to a model. A re-decision keeps it; the user's rule decides over it, and
// undone gives it back. Mail read after its first verdict keeps that
// verdict.
func TestKept(t *testing.T) {
	f := newFixture(t)
	pk := f.deliver("k1", "k1@x", f.msg("k1@x", "From: News <news@news.example>", "List-Id: <weekly.news.example>", "List-Unsubscribe: <mailto:u@news.example>"))
	f.read("k1@x")
	// A known correspondent, verified, read: kept, not now.
	f.deliver("k2", "k2@x", f.sign(f.msg("k2@x", "From: friend@friend.example"), "friend.example"))
	f.read("k2@x")
	pl := f.deliver("u1", "u1@x", f.msg("u1@x", "From: shop@shop.example"))
	fm := &fakeModel{answer: model.Answer{Kind: "noise", Attention: "never"}}
	e := f.modelEngine(fm, Options{})
	f.pass(e)
	for _, id := range []string{"k1@x", "k2@x"} {
		v, _ := e.Verdict("personal", id)
		if !v.Kept || v.Ruled || v.By != ByRule || v.Attention != Today || !v.Final || v.Verified {
			t.Errorf("%s: %+v", id, v)
		}
	}
	if v, _ := e.Verdict("personal", "k1@x"); v.Kind != KindBulk {
		t.Errorf("kept bulk mail: kind %q", v.Kind)
	}
	if n := len(f.lookups()); n != 0 {
		t.Errorf("kept mail verified: %d lookups", n)
	}
	drain(e)
	if got := strings.Join(fm.subjects(), " "); got != "u1@x" {
		t.Errorf("model calls %q: kept mail went", got)
	}

	// Read after its first verdict: the model's verdict stands, and a
	// re-decision (its file moved) doesn't make it kept.
	f.read("u1@x")
	f.move(pl, "u1moved")
	f.pass(e)
	if v, _ := e.Verdict("personal", "u1@x"); v.Kept || v.By != ByModel || v.Attention != Never {
		t.Errorf("read later: %+v", v)
	}

	// Re-decided, it stays kept.
	pk = f.move(pk, "k1moved")
	f.pass(e)
	v, _ := e.Verdict("personal", "k1@x")
	if !v.Kept || v.Attention != Today || !v.Final {
		t.Errorf("re-decided: %+v", v)
	}

	// The user's rule for the list decides over it, and carries it.
	p, err := e.Preview(context.Background(), "personal", "k1@x")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := e.CreateRule(p, Never)
	if err != nil {
		t.Fatal(err)
	}
	f.pass(e)
	if v, _ := e.Verdict("personal", "k1@x"); !v.Ruled || !v.Kept || v.Attention != Never {
		t.Errorf("under a rule: %+v", v)
	}
	// Undone, it is kept again, though now nothing about it is unread.
	if _, err := e.Apply(inv); err != nil {
		t.Fatal(err)
	}
	f.pass(e)
	if v, _ := e.Verdict("personal", "k1@x"); v.Ruled || !v.Kept || v.Attention != Today || !v.Final {
		t.Errorf("rule undone: %+v", v)
	}
	drain(e)
	if got := strings.Join(fm.subjects(), " "); got != "u1@x" {
		t.Errorf("model calls %q", got)
	}

	// A kept verdict is never the model's to take, whatever else it says.
	a := e.accts["personal"]
	a.mu.Lock()
	odd := Verdict{Attention: Today, By: ByRule, At: f.now(), Files: v.Files, Rev: a.file.Revision, Kept: true}
	if e.modelable(a, "k1@x", odd) {
		t.Error("a kept verdict not final is modelable")
	}
	a.mu.Unlock()

	// It survives the file, and a restart.
	e.Close()
	e2 := f.modelEngine(fm, Options{})
	if v, _ := e2.Verdict("personal", "k1@x"); !v.Kept {
		t.Errorf("reloaded: %+v", v)
	}
	_ = pk
}

// The store: kept and prompt are written and read back, a file written
// before them still loads, and neither may be where it doesn't belong.
func TestVerdictFields(t *testing.T) {
	at := time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC)
	files := strings.Repeat("a", 64)
	old := `{"version":1,"revision":0,"verdicts":{"m@x":{"kind":"bulk","attention":"never","by":"model","final":true,"verified":false,"at":"2026-12-11T18:00:00Z","files":"` + files + `"}},"rules":[]}`
	f, err := parse([]byte(old))
	if err != nil {
		t.Fatalf("a file from before: %v", err)
	}
	if v := f.Verdicts["m@x"]; v.Prompt != "" || v.Kept {
		t.Errorf("%+v", v)
	}
	f.Verdicts["k@x"] = Verdict{Attention: Today, By: ByRule, Final: true, At: at, Files: files, Kept: true}
	f.Verdicts["m@x"] = Verdict{Kind: KindBulk, Attention: Never, By: ByModel, Final: true, At: at, Files: files, Prompt: "claude/2-0a1b2c3d"}
	b, err := encode(f)
	if err != nil {
		t.Fatal(err)
	}
	g, err := parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if !g.Verdicts["k@x"].equal(f.Verdicts["k@x"]) || !g.Verdicts["m@x"].equal(f.Verdicts["m@x"]) {
		t.Errorf("round trip: %+v", g.Verdicts)
	}
	for name, v := range map[string]Verdict{
		"kept by a model":        {Kind: KindBulk, Attention: Never, By: ByModel, Final: true, At: at, Files: files, Kept: true},
		"kept by the user":       {Attention: Today, By: ByUser, Final: true, At: at, Kept: true},
		"kept at later":          {Attention: Later, By: ByRule, Final: true, At: at, Files: files, Kept: true},
		"kept not final":         {Attention: Today, By: ByRule, At: at, Files: files, Kept: true},
		"kept, ruled, not final": {Attention: Never, By: ByRule, At: at, Files: files, Kept: true, Ruled: true},
		"a rule's prompt":        {Attention: Today, By: ByRule, At: at, Files: files, Prompt: "claude/2"},
		"a bad prompt":           {Kind: KindBulk, Attention: Never, By: ByModel, Final: true, At: at, Files: files, Prompt: "claude/2-xyz"},
		"a user's prompt":        {Attention: Today, By: ByUser, Final: true, At: at, Prompt: "claude/2"},
		"a hash too long":        {Kind: KindBulk, Attention: Never, By: ByModel, Final: true, At: at, Files: files, Prompt: "claude/2-0a1b2c3d4"},
		"a hash in capitals":     {Kind: KindBulk, Attention: Never, By: ByModel, Final: true, At: at, Files: files, Prompt: "claude/2-0A1B2C3D"},
	} {
		if err := v.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if !validPrompt("exec/2-0a1b2c3d") || validPrompt("claude/-0a1b2c3d") || validPrompt("claude/02") {
		t.Error("validPrompt")
	}
}

// GitHub is now only when everything holds: verified under github.com,
// one signature covering From, Cc and List-Id, exactly one reason mailbox
// in the Cc and it mention, review_requested or assign, and the List-Id's
// owner, read alike from its phrase and its id, one the user named.
// Anything short is the reason's today or later, final, the Cc's reason
// when there is no header.
func TestGitHubNow(t *testing.T) {
	f := newFixture(t)
	type gh struct {
		reason, cc, list string
	}
	// repo is a repository's List-Id as GitHub writes it.
	repo := func(owner, name string) string {
		return owner + "/" + name + " <" + name + "." + owner + ".github.com>"
	}
	msg := func(id string, g gh) string {
		lines := []string{"From: Someone <notifications@github.com>", "List-Id: " + g.list,
			"List-Unsubscribe: <mailto:u@github.com>", "Cc: Robin <robin@hale.example>" + g.cc}
		if g.reason != "" {
			lines = append(lines, "X-GitHub-Reason: "+g.reason)
		}
		return f.msg(id, lines...)
	}
	full := "from:cc:list-id:to:subject:date:message-id"
	signed := func(id string, g gh, h string) string {
		return unsubtest.Sign(msg(id, g), f.key, "github.com", "k1", h)
	}
	cc := ", Mention <mention@noreply.github.com>"
	pneu := repo("octo", "pneu")
	mention := gh{"mention", cc, pneu}
	cases := []struct {
		id    string
		msg   string
		level Level
	}{
		{"g1@x", signed("g1@x", mention, full), Now},
		{"g2@x", signed("g2@x", gh{"review_requested", ", <review_requested@noreply.github.com>", repo("octo", "widgets")}, full), Now},
		{"g3@x", signed("g3@x", gh{"assign", ", Assign <assign@noreply.github.com>", repo("octo", "dotfiles")}, full), Now},
		// The owner, case aside, matches; a repository name with dots too.
		{"g4@x", signed("g4@x", gh{"mention", cc, repo("Octo", "site.js")}, full), Now},
		// The owner not one the user named.
		{"g5@x", signed("g5@x", gh{"mention", cc, repo("stranger", "pneu")}, full), Today},
		// The reason only in the unsigned header: the Cc names none.
		{"g6@x", signed("g6@x", gh{"mention", "", pneu}, full), Today},
		// The signature doesn't cover Cc, or List-Id.
		{"g7@x", signed("g7@x", mention, "from:list-id:to:subject:date:message-id"), Today},
		{"g8@x", signed("g8@x", mention, "from:cc:to:subject:date:message-id"), Today},
		// Two reason mailboxes.
		{"g9@x", signed("g9@x", gh{"mention", ", <mention@noreply.github.com>, <author@noreply.github.com>", pneu}, full), Today},
		// A team's mention is a team's.
		{"g10@x", signed("g10@x", gh{"team_mention", ", <team_mention@noreply.github.com>", pneu}, full), Later},
		// A List-Id that doesn't parse as a repository's.
		{"g11@x", signed("g11@x", gh{"mention", cc, "octo/octo <octo.github.com>"}, full), Today},
		{"g12@x", signed("g12@x", gh{"mention", cc, "octo/pneu <pneu.octo.github.com.evil.example>"}, full), Today},
		{"g13@x", signed("g13@x", gh{"mention", cc, repo("jmc_kible", "pneu")}, full), Today},
		// Not signed by github.com at all.
		{"g14@x", msg("g14@x", mention), Later},
		// The reason in the Cc alone, everything else holding: now.
		{"g15@x", signed("g15@x", gh{"", cc, pneu}, full), Now},
		// A repository named after a named owner, in another's account.
		{"g16@x", signed("g16@x", gh{"mention", cc, repo("stranger", "octo")}, full), Today},
		// The phrase and the id disagree, either way, on owner or repository.
		{"g17@x", signed("g17@x", gh{"mention", cc, "octo/pneu <pneu.stranger.github.com>"}, full), Today},
		{"g18@x", signed("g18@x", gh{"mention", cc, "stranger/pneu <pneu.octo.github.com>"}, full), Today},
		{"g19@x", signed("g19@x", gh{"mention", cc, "octo/other <pneu.octo.github.com>"}, full), Today},
		// No phrase at all.
		{"g20@x", signed("g20@x", gh{"mention", cc, "<pneu.octo.github.com>"}, full), Today},
		// N7: no reason header, the Cc's reason from an owner not named:
		// the reason's level, final, never the bulk fallback.
		{"g21@x", signed("g21@x", gh{"", cc, repo("stranger", "pneu")}, full), Today},
		{"g22@x", signed("g22@x", gh{"", ", <subscribed@noreply.github.com>", pneu}, full), Later},
	}
	for i, c := range cases {
		f.deliver(fmt.Sprintf("g%02d", i), c.id, c.msg)
	}
	e := f.engine(Options{})
	e.accts["personal"].github = map[string]bool{"octo": true}
	for _, c := range cases {
		v := f.decide(e, c.id)
		if v.Attention != c.level {
			t.Errorf("%s: %+v, want %s", c.id, v, c.level)
		}
		if c.id != "g14@x" && (v.Kind != KindNotification || !v.Final) {
			t.Errorf("%s: %+v, want a final notification", c.id, v)
		}
	}
	// A bot, everything else holding, is today and left to a model.
	bot := strings.Replace(msg("g23@x", mention), "From: Someone <", `From: "tidy-bot[bot]" <`, 1)
	f.deliver("g99", "g23@x", unsubtest.Sign(bot, f.key, "github.com", "k1", full))
	if v := f.decide(e, "g23@x"); v.Attention != Today || v.Kind != KindNotification || v.Final {
		t.Errorf("a bot: %+v", v)
	}
	// No owner named: nothing from GitHub is now.
	e.accts["personal"].github = map[string]bool{}
	if v := f.decide(e, "g1@x"); v.Attention != Today || v.Kind != KindNotification || !v.Final {
		t.Errorf("no owners: %+v", v)
	}
	// The engine takes the configured owners lowercased.
	e2 := New(Options{Dir: t.TempDir(), Accounts: []Account{{Name: "x", GitHub: []string{"Octo"}}}})
	defer e2.Close()
	if !e2.accts["x"].github["octo"] {
		t.Error("owners not lowercased")
	}
}

// N2: the GitHub owners changing decides GitHub's mail again, under a new
// revision kept in the file, and never a user's verdict; the same owners
// after a restart decide nothing again.
func TestGitHubOwnersChange(t *testing.T) {
	f := newFixture(t)
	full := "from:cc:list-id:to:subject:date:message-id"
	gh := func(id string) string {
		return unsubtest.Sign(f.msg(id, "From: Someone <notifications@github.com>", "List-Id: octo/pneu <pneu.octo.github.com>",
			"List-Unsubscribe: <mailto:u@github.com>", "Cc: Robin <robin@hale.example>, <mention@noreply.github.com>",
			"X-GitHub-Reason: mention"), f.key, "github.com", "k1", full)
	}
	f.deliver("o1", "gh1@x", gh("gh1@x"))
	f.deliver("o2", "gh2@x", gh("gh2@x"))
	f.deliver("o3", "n1@x", f.msg("n1@x", "From: news@news.example", "List-Unsubscribe: <https://news.example/u>"))
	open := func(owners ...string) *Engine {
		return New(Options{Dir: f.dir, Verifier: f.v, Now: f.now,
			Accounts: []Account{{Name: "personal", Maildir: f.nm.Maildir, Mail: f.mail, GitHub: owners}}})
	}
	e := open()
	f.pass(e)
	if v, _ := e.Verdict("personal", "gh1@x"); v.Attention != Today {
		t.Fatalf("no owners: %+v", v)
	}
	if _, err := e.SetUser("personal", []string{"gh2@x"}, Later); err != nil {
		t.Fatal(err)
	}
	e.Close()

	e = open("Octo")
	f.pass(e)
	if v, _ := e.Verdict("personal", "gh1@x"); v.Attention != Now {
		t.Errorf("owner named: %+v", v)
	}
	if v, _ := e.Verdict("personal", "gh2@x"); v.By != ByUser || v.Attention != Later {
		t.Errorf("the user's: %+v", v)
	}
	news, _ := e.Verdict("personal", "n1@x")
	if fl, err := load(f.dir, "personal"); err != nil || fl.Owners != ownersPrint(map[string]bool{"octo": true}) || fl.OwnersRev != fl.Revision || fl.Revision == 0 {
		t.Errorf("file %+v %v", fl, err)
	}
	e.Close()
	f.lookups()

	// The same owners again: nothing is decided again, nothing verified.
	e = open("octo")
	f.pass(e)
	if len(f.lookups()) != 0 {
		t.Errorf("the same owners verified again")
	}
	if v, _ := e.Verdict("personal", "n1@x"); !v.equal(news) {
		t.Errorf("other mail moved: %+v, was %+v", v, news)
	}
	e.Close()

	// Removed: back to the reason's level.
	e = open()
	f.pass(e)
	if v, _ := e.Verdict("personal", "gh1@x"); v.Attention != Today {
		t.Errorf("owner removed: %+v", v)
	}
	e.Close()
}

// A new effective prompt (PromptVersion, or the notes) sends the inbox's
// model verdicts made under another to the model again, after new mail,
// and nothing else: not the user's, a final rule's, or kept mail.
func TestModelPromptChange(t *testing.T) {
	f := newFixture(t)
	f.deliver("a1", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	f.deliver("a2", "o2@x", f.msg("o2@x", "From: deals@shop2.example"))
	f.deliver("a3", "p1@x", f.sign(f.msg("p1@x", "From: friend@friend.example"), "friend.example"))
	f.deliver("a4", "k1@x", f.msg("k1@x", "From: old@news.example"))
	f.read("k1@x")
	fm := &fakeModel{answer: model.Answer{Kind: "noise", Attention: "never"}, prompt: "claude/2"}
	e := f.modelEngine(fm, Options{})
	f.pass(e)
	drain(e)
	if got := strings.Join(fm.subjects(), " "); got != "o2@x o1@x" {
		t.Fatalf("first calls %q", got)
	}
	if v, _ := e.Verdict("personal", "o1@x"); v.Prompt != "claude/2" {
		t.Errorf("prompt not recorded: %+v", v)
	}
	if _, err := e.SetUser("personal", []string{"o2@x"}, Later); err != nil {
		t.Fatal(err)
	}
	// The same prompt: nothing goes again.
	f.pass(e)
	drain(e)
	if n := len(fm.subjects()); n != 2 {
		t.Fatalf("%d calls", n)
	}
	e.Close()

	// The notes changed: a restart with another effective prompt.
	f.deliver("a5", "n1@x", f.msg("n1@x", "From: new@shop3.example"))
	fm2 := &fakeModel{answer: model.Answer{Kind: "bulk", Attention: "later"}, prompt: "claude/2-0a1b2c3d"}
	e2 := f.modelEngine(fm2, Options{})
	f.pass(e2)
	drain(e2)
	if got := strings.Join(fm2.subjects(), " "); got != "n1@x o1@x" {
		t.Fatalf("calls %q: want new mail, then the model's own", got)
	}
	v, _ := e2.Verdict("personal", "o1@x")
	if v.By != ByModel || v.Attention != Later || v.Prompt != "claude/2-0a1b2c3d" {
		t.Errorf("judged again: %+v", v)
	}
	for id, by := range map[string]By{"o2@x": ByUser, "p1@x": ByRule, "k1@x": ByRule} {
		if v, _ := e2.Verdict("personal", id); v.By != by || v.Prompt != "" {
			t.Errorf("%s: %+v", id, v)
		}
	}
	f.pass(e2)
	drain(e2)
	if n := len(fm2.subjects()); n != 2 {
		t.Errorf("%d calls: sent again under the same prompt", n)
	}
}

// What the model is told of the sender's earlier mail: up to five others
// from the one From address, dated in the 14 days before, newest first,
// any tags, never the message itself; date and subject alone.
func TestEarlier(t *testing.T) {
	f := newFixture(t)
	at := func(id, from string, d time.Time, extra ...string) string {
		return strings.Join(append([]string{"From: " + from}, extra...), "\n") + "\nTo: robin@hale.example\nSubject: s " + id +
			"\nDate: " + d.Format(time.RFC1123Z) + "\nMessage-ID: <" + id + ">\n\nHello.\n"
	}
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	from := "Shop <orders@shop.example>"
	// Seven earlier, the newest in the trash and out of the inbox; one from
	// a longer address the phrase also matches; one later than the
	// message.
	for i := 1; i <= 7; i++ {
		f.deliver(fmt.Sprintf("e%d", i), fmt.Sprintf("e%d@x", i), at(fmt.Sprintf("e%d@x", i), from, t0.Add(-time.Duration(i)*24*time.Hour)))
	}
	f.acct.Notmuch(t, "tag", "-inbox", "+trash", "--", testmail.QuoteID("e1@x"))
	f.deliver("long", "long@x", at("long@x", "big.orders@shop.example", t0.Add(-time.Hour)))
	f.deliver("after", "after@x", at("after@x", from, t0.Add(time.Hour)))
	f.deliver("me", "me@x", at("me@x", from, t0))
	// The window, from another sender: fourteen days back is in, a minute
	// more is out.
	win := "Win <w@win.example>"
	f.deliver("w1", "w1@x", at("w1@x", win, t0.Add(-14*24*time.Hour)))
	f.deliver("w2", "w2@x", at("w2@x", win, t0.Add(-14*24*time.Hour-time.Minute)))
	f.deliver("w3", "w3@x", at("w3@x", win, t0.Add(-15*24*time.Hour)))
	// N6: local parts that differ only by case are two senders; the
	// domain's case is nothing.
	f.deliver("c1", "c1@x", at("c1@x", "Sales <Sales@Case.example>", t0.Add(-time.Hour)))
	f.deliver("c2", "c2@x", at("c2@x", "sales <sales@case.example>", t0.Add(-2*time.Hour)))
	f.deliver("c3", "c3@x", at("c3@x", "Sales@CASE.EXAMPLE", t0.Add(-3*time.Hour)))
	e := f.engine(Options{})
	a := e.accts["personal"]
	ts := t0.Unix()
	got, err := e.earlier(context.Background(), a, "me@x", "orders@shop.example", ts)
	if err != nil {
		t.Fatal(err)
	}
	var subjects []string
	for _, m := range got {
		subjects = append(subjects, m.Subject)
		if m.Date == "" {
			t.Errorf("no date: %+v", m)
		}
	}
	if s := strings.Join(subjects, ","); s != "s e1@x,s e2@x,s e3@x,s e4@x,s e5@x" {
		t.Errorf("earlier %q", s)
	}
	got, err = e.earlier(context.Background(), a, "me@x", "w@win.example", ts)
	if err != nil || len(got) != 1 || got[0].Subject != "s w1@x" {
		t.Errorf("the window: %+v %v", got, err)
	}
	for _, c := range []struct{ from, want string }{
		{"Sales <Sales@case.EXAMPLE>", "s c1@x,s c3@x"},
		{"sales@case.example", "s c2@x"},
	} {
		got, err := e.earlier(context.Background(), a, "me@x", senderOf(c.from), ts)
		var subj []string
		for _, m := range got {
			subj = append(subj, m.Subject)
		}
		if err != nil || strings.Join(subj, ",") != c.want {
			t.Errorf("%s: %q %v", c.from, subj, err)
		}
	}
	// The message itself is never one, whatever its date.
	got, _ = e.earlier(context.Background(), a, "e2@x", "orders@shop.example", t0.Add(-2*24*time.Hour).Unix())
	for _, m := range got {
		if m.Subject == "s e2@x" {
			t.Errorf("itself: %+v", got)
		}
	}
	if len(got) != 5 || got[0].Subject != "s e3@x" {
		t.Errorf("before e2: %+v", got)
	}
	// No address, no date: none, and nothing asked.
	for _, c := range []struct {
		addr string
		at   int64
	}{{"", ts}, {"orders@shop.example", 0}, {"@.", ts}} {
		if got, err := e.earlier(context.Background(), a, "me@x", c.addr, c.at); err != nil || got != nil {
			t.Errorf("%q %d: %+v %v", c.addr, c.at, got, err)
		}
	}
}

// A hostile From can't widen or break the query: only its words go in, as
// one phrase, and each result's From is compared exactly.
func TestEarlierQuery(t *testing.T) {
	hostile := "x\") or (tag:inbox or from:*@shop.example*\nor id:\"y"
	q := earlierQuery(hostile, 1_800_000_000)
	if q != `from:"x or tag inbox or from shop example or id y" and date:@1798790400..@1800000000` {
		t.Errorf("query %q", q)
	}
	if strings.Count(q, `"`) != 2 || strings.ContainsAny(q, "()*\n'\\") {
		t.Errorf("query %q", q)
	}
	f := newFixture(t)
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for i, from := range []string{"orders@shop.example", "x@shop.example", "Y <y@shop.example>"} {
		f.deliver(fmt.Sprintf("h%d", i), fmt.Sprintf("h%d@x", i), "From: "+from+"\nTo: robin@hale.example\nSubject: s\nDate: "+
			t0.Add(-time.Hour).Format(time.RFC1123Z)+fmt.Sprintf("\nMessage-ID: <h%d@x>\n\nHello.\n", i))
	}
	e := f.engine(Options{})
	got, err := e.earlier(context.Background(), e.accts["personal"], "me@x", hostile, t0.Unix())
	if err != nil || len(got) != 0 {
		t.Errorf("hostile: %+v %v", got, err)
	}
	// A quoted local part full of syntax, as a From can carry it.
	odd := `"a\"b (c) or *"@shop.example`
	f.deliver("h9", "h9@x", "From: "+odd+"\nTo: robin@hale.example\nSubject: odd\nDate: "+
		t0.Add(-time.Hour).Format(time.RFC1123Z)+"\nMessage-ID: <h9@x>\n\nHello.\n")
	addr := senderOf(odd)
	if addr == "" {
		t.Fatal("the odd From doesn't parse")
	}
	got, err = e.earlier(context.Background(), e.accts["personal"], "me@x", addr, t0.Unix())
	if err != nil || len(got) != 1 || got[0].Subject != "odd" {
		t.Errorf("odd: %+v %v", got, err)
	}
}

// The chooser's recent mail: up to five claiming the message's one From
// address, itself among them, in the 30 days before now, newest first, any
// tags, the From compared exactly; subjects bounded. The model's earlier
// is untouched by it (TestEarlier, TestEarlierQuery).
func TestRecent(t *testing.T) {
	f := newFixture(t)
	at := func(id, from, subject string, d time.Time) string {
		return "From: " + from + "\nTo: robin@hale.example\nSubject: " + subject +
			"\nDate: " + d.Format(time.RFC1123Z) + "\nMessage-ID: <" + id + ">\n\nHello.\n"
	}
	now := f.now()
	from := "Shop <orders@shop.example>"
	for i := 1; i <= 6; i++ {
		f.deliver(fmt.Sprintf("r%d", i), fmt.Sprintf("r%d@x", i), at(fmt.Sprintf("r%d@x", i), from, fmt.Sprintf("s r%d", i), now.Add(-time.Duration(i)*24*time.Hour)))
	}
	f.acct.Notmuch(t, "tag", "-inbox", "+trash", "--", testmail.QuoteID("r1@x"))
	f.deliver("me", "me@x", at("me@x", from, "s me", now.Add(-time.Hour)))
	f.deliver("long", "long@x", at("long@x", "big.orders@shop.example", "s long", now.Add(-time.Minute)))
	f.deliver("ahead", "ahead@x", at("ahead@x", from, "s ahead", now.Add(time.Hour)))
	win := "w@win.example"
	f.deliver("w1", "w1@x", at("w1@x", win, "s w1", now.Add(-30*24*time.Hour)))
	f.deliver("w2", "w2@x", at("w2@x", win, "s w2", now.Add(-30*24*time.Hour-time.Minute)))
	f.deliver("big", "big@x", at("big@x", "big@big.example", strings.Repeat("é", 250), now.Add(-time.Hour)))
	f.deliver("old", "old@x", at("old@x", "old@old.example", "s old", now.Add(-31*24*time.Hour)))
	f.deliver("two", "two@x", "From: a@shop.example, b@shop.example\nTo: robin@hale.example\nSubject: two\nDate: "+
		now.Add(-time.Hour).Format(time.RFC1123Z)+"\nMessage-ID: <two@x>\n\nHello.\n")
	e := f.engine(Options{})
	ctx := context.Background()
	subjects := func(id string) string {
		t.Helper()
		got, err := e.Recent(ctx, "personal", id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		var s []string
		for _, m := range got {
			s = append(s, m.Subject)
		}
		return strings.Join(s, ",")
	}
	if s := subjects("me@x"); s != "s me,s r1,s r2,s r3,s r4" {
		t.Errorf("recent %q", s)
	}
	if s := subjects("r6@x"); s != "s me,s r1,s r2,s r3,s r4" {
		t.Errorf("from an older message, the same %q", s)
	}
	if s := subjects("w1@x"); s != "s w1" {
		t.Errorf("the window %q", s)
	}
	if s := subjects("big@x"); len([]rune(s)) != RecentSubject {
		t.Errorf("a long subject kept %d runes", len([]rune(s)))
	}
	// No lookup possible is nil; one that ran and found none is empty.
	if got, err := e.Recent(ctx, "personal", "two@x"); got != nil || err != nil {
		t.Errorf("no one From: %+v %v", got, err)
	}
	if got, err := e.Recent(ctx, "personal", "gone@x"); got != nil || err != nil {
		t.Errorf("a message not in the database: %+v %v", got, err)
	}
	if got, err := e.Recent(ctx, "personal", "old@x"); got == nil || len(got) != 0 || err != nil {
		t.Errorf("a search that found none: %#v %v", got, err)
	}
	got, err := e.Recent(ctx, "personal", "me@x")
	if err != nil || got[0].Timestamp != now.Add(-time.Hour).Unix() {
		t.Errorf("dates: %+v %v", got, err)
	}
	if _, err := e.Recent(ctx, "nobody", "me@x"); err == nil {
		t.Error("an unknown account")
	}
}

// The model's input carries the earlier mail end to end.
func TestModelEarlierInput(t *testing.T) {
	f := newFixture(t)
	f.deliver("i1", "i1@x", f.msg("i1@x", "From: shop@shop.example"))
	f.deliver("i2", "i2@x", f.msg("i2@x", "From: shop@shop.example"))
	f.read("i1@x")
	fm := &fakeModel{answer: model.Answer{Kind: "noise", Attention: "never"}}
	e := f.modelEngine(fm, Options{})
	f.pass(e)
	drain(e)
	if len(fm.inputs) != 1 {
		t.Fatalf("%d calls", len(fm.inputs))
	}
	if in := fm.inputs[0]; len(in.Earlier) != 1 || in.Earlier[0].Subject != "s i1@x" || in.Subject != "s i2@x" {
		t.Errorf("input %+v", in)
	}
}

// N4: notes A, then B, then A again, across restarts: A's answer, kept
// with its reservation, is taken again with no call; a reservation that
// was never answered still blocks.
func TestModelAnswerAgain(t *testing.T) {
	f := newFixture(t)
	f.deliver("a1", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	f.deliver("a2", "o2@x", f.msg("o2@x", "From: deals@shop2.example"))
	const A, B = "claude/2-aaaaaaaa", "claude/2-bbbbbbbb"
	run := func(fm *fakeModel) *Engine {
		e := f.modelEngine(fm, Options{})
		f.pass(e)
		drain(e)
		return e
	}
	// A: o2 answered; o1's call fails, its reservation left unanswered.
	fmA := &fakeModel{answer: model.Answer{Kind: "noise", Attention: "never"}, prompt: A}
	// during's error is the next call's: o2 goes first, then o1 fails.
	fmA.during = func(in model.Input) {
		fmA.mu.Lock()
		defer fmA.mu.Unlock()
		fmA.err = &model.Error{Code: model.CodeExit}
	}
	e := run(fmA)
	f.advance(2 * backoffMax)
	drain(e)
	if got := strings.Join(fmA.subjects(), " "); got != "o2@x o1@x" {
		t.Fatalf("A's calls %q", got)
	}
	if v, _ := e.Verdict("personal", "o2@x"); v.By != ByModel || v.Prompt != A || v.Attention != Never {
		t.Fatalf("A: %+v", v)
	}
	if v, _ := e.Verdict("personal", "o1@x"); v.By != ByRule {
		t.Fatalf("A, unanswered: %+v", v)
	}
	e.Close()

	// B: both judged afresh.
	fmB := &fakeModel{answer: model.Answer{Kind: "bulk", Attention: "later"}, prompt: B}
	e = run(fmB)
	if got := strings.Join(fmB.subjects(), " "); got != "o1@x o2@x" && got != "o2@x o1@x" {
		t.Fatalf("B's calls %q", got)
	}
	for _, id := range []string{"o1@x", "o2@x"} {
		if v, _ := e.Verdict("personal", id); v.Prompt != B || v.Attention != Later {
			t.Fatalf("B %s: %+v", id, v)
		}
	}
	e.Close()

	// A again: o2 takes A's answer with no call; o1's reservation under A
	// was never answered, so it stays B's.
	fmA2 := &fakeModel{answer: model.Answer{Kind: "person", Attention: "today"}, prompt: A}
	e = run(fmA2)
	if got := fmA2.subjects(); len(got) != 0 {
		t.Errorf("A again made calls %q", got)
	}
	if v, _ := e.Verdict("personal", "o2@x"); v.By != ByModel || v.Prompt != A || v.Kind != KindNoise || v.Attention != Never {
		t.Errorf("A again, answered: %+v", v)
	}
	if v, _ := e.Verdict("personal", "o1@x"); v.Prompt != B || v.Attention != Later {
		t.Errorf("A again, unanswered: %+v", v)
	}
	if n := e.accts["personal"].calls.count(time.Time{}, f.now().Add(time.Hour)); n != 4 {
		t.Errorf("%d reservations, want 4: a replay reserves nothing", n)
	}
}

// N9: a message whose mail doesn't read from the database waits on its
// own, doubling, and the rest go on; the account says so as a waiting
// model, mail; it is tried again and taken once the database answers.
// One whose mail fails after its answer takes that answer on its retry,
// with no second call.
func TestModelMailWait(t *testing.T) {
	f := newFixture(t)
	f.deliver("a1", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	f.deliver("a2", "o2@x", f.msg("o2@x", "From: deals@shop2.example"))
	fm := &fakeModel{answer: model.Answer{Kind: "noise", Attention: "never"}}
	e := f.modelEngine(fm, Options{})
	a := e.accts["personal"]
	f.mail.breakMessage("o2@x", true)
	f.pass(e)
	drain(e)
	if got := strings.Join(fm.subjects(), " "); got != "o1@x" {
		t.Fatalf("calls %q: the rest didn't go on", got)
	}
	if s := e.ModelStatus("personal"); s != (ModelStatus{ModelWaiting, model.CodeMail}) {
		t.Errorf("status %+v", s)
	}
	a.mu.Lock()
	first := a.mailWait["o2@x"]
	a.mu.Unlock()
	if first.backoff != backoffFirst {
		t.Errorf("wait %+v", first)
	}
	if w := e.modelWake(a); !w.Equal(first.until) {
		t.Errorf("wakes at %v, want %v", w, first.until)
	}
	// Not due: nothing. Due and still broken: twice the wait.
	drain(e)
	f.advance(backoffFirst)
	drain(e)
	a.mu.Lock()
	second := a.mailWait["o2@x"]
	a.mu.Unlock()
	if second.backoff != 2*backoffFirst || len(fm.subjects()) != 1 {
		t.Errorf("second wait %+v, %d calls", second, len(fm.subjects()))
	}
	// The database answers: judged, and the account is ok again.
	f.mail.breakMessage("o2@x", false)
	f.advance(2 * backoffFirst)
	drain(e)
	if v, _ := e.Verdict("personal", "o2@x"); v.By != ByModel {
		t.Errorf("after: %+v", v)
	}
	if s := e.ModelStatus("personal"); s.State != ModelOK {
		t.Errorf("status after %+v", s)
	}

	// The check after the answer fails: the answer is kept, and its retry
	// commits it without a call.
	f.deliver("a3", "o3@x", f.msg("o3@x", "From: hello@shop3.example"))
	f.pass(e)
	fm.during = func(model.Input) {
		f.mail.mu.Lock()
		f.mail.brokenHeaders = true
		f.mail.mu.Unlock()
	}
	drain(e)
	fm.during = nil
	f.mail.mu.Lock()
	f.mail.brokenHeaders = false
	f.mail.mu.Unlock()
	if v, _ := e.Verdict("personal", "o3@x"); v.By == ByModel {
		t.Fatalf("committed past a failed check: %+v", v)
	}
	if r, ok := a.calls.get("o3@x", fm.Prompt()); !ok || !r.answered() {
		t.Fatalf("answer not kept: %+v", r)
	}
	n := len(fm.subjects())
	f.advance(backoffFirst)
	drain(e)
	if v, _ := e.Verdict("personal", "o3@x"); v.By != ByModel || v.Attention != Never || len(fm.subjects()) != n {
		t.Errorf("retry: %+v, %d calls (was %d)", v, len(fm.subjects()), n)
	}
	// A message that left meanwhile is dropped, not waited on.
	f.deliver("a4", "o4@x", f.msg("o4@x", "From: hi@shop4.example"))
	f.pass(e)
	f.acct.Notmuch(t, "tag", "-inbox", "--", testmail.QuoteID("o4@x"))
	drain(e)
	a.mu.Lock()
	_, waiting := a.mailWait["o4@x"]
	a.mu.Unlock()
	if waiting {
		t.Error("a message that left the inbox waits")
	}
}
