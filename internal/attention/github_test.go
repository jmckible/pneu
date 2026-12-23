package attention

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/attention/model"
	"github.com/jmckible/pneu/internal/unsub/unsubtest"
)

// docs/inbox.md, 1: GitHub's events, its bots, and its people.

const (
	widgets   = "example-org/widgets <widgets.example-org.github.com>"
	tidyBot   = `"tidy-bot[bot]" <notifications@github.com>`
	lee       = "Lee Park <notifications@github.com>"
	ghHeaders = "from:cc:list-id:to:subject:date:message-id"
)

// gh is a GitHub notice from from with reason (header and Cc) on the
// widgets list, its text body; signed by github.com over From, Cc and
// List-Id unless unsigned.
func (f *fixture) gh(id, from, reason, body string, unsigned bool) string {
	f.n++
	date := time.Date(2026, 12, 1, 0, f.n, 0, 0, time.UTC).Format(time.RFC1123Z)
	m := strings.Join([]string{"From: " + from, "List-Id: " + widgets, "List-Unsubscribe: <mailto:u@github.com>",
		"Cc: Robin <robin@hale.example>, <" + reason + "@noreply.github.com>", "X-GitHub-Reason: " + reason,
		"To: robin@hale.example", "Subject: s " + id, "Date: " + date, "Message-ID: <" + id + ">",
		"Content-Type: text/plain; charset=utf-8"}, "\n") + "\n\n" + body
	if unsigned {
		return m
	}
	return unsubtest.Sign(m, f.key, "github.com", "k1", ghHeaders)
}

// texts counts the bodies deciding reads.
func (f *fixture) texts() func() int {
	var mu sync.Mutex
	n := 0
	f.mail.onMessage = func() { mu.Lock(); n++; mu.Unlock() }
	return func() int { mu.Lock(); defer mu.Unlock(); r := n; n = 0; return r }
}

func ev(n int) string { return fmt.Sprintf("example-org/widgets/pull/12/issue_event/%d@github.com", n) }

func TestGitHubEvents(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		id, msg string
		level   Level
		final   bool
		read    bool // the text is read
	}{
		{ev(1), f.gh(ev(1), tidyBot, "author", "Merged #12 into main.\n\n-- \nReply to this email directly.\n", false), Never, true, true},
		{ev(2), f.gh(ev(2), lee, "mention", "Closed #12.\n", false), Never, true, true},
		{ev(3), f.gh(ev(3), tidyBot, "assign", "Closed #12 as completed via #13.\n", false), Never, true, true},
		{ev(4), f.gh(ev(4), tidyBot, "assign", "\n  \nReopened #12.\n", false), Never, true, true},
		{ev(5), f.gh(ev(5), tidyBot, "assign", "Assigned #12 to @lee.\n", false), Never, true, true},
		{ev(6), f.gh(ev(6), tidyBot, "assign", "Unassigned @lee.\n", false), Never, true, true},
		{"example-org/widgets/issue/7/issue_event/6@github.com",
			f.gh("example-org/widgets/issue/7/issue_event/6@github.com", lee, "subscribed", "Closed #7 as not planned.\n", false), Never, true, true},
		// GitHub's events are under issue/N; issues/N is a comment's.
		{"example-org/widgets/issues/7/issue_event/8@github.com",
			f.gh("example-org/widgets/issues/7/issue_event/8@github.com", lee, "subscribed", "Closed #7 as not planned.\n", false), Later, true, false},
		// A review request has the event's id and not its words.
		{ev(7), f.gh(ev(7), tidyBot, "review_requested", "@tidy-bot requested your review on: example-org/widgets#12 Tidy the docs.\n", false), Today, false, true},
		{ev(8), f.gh(ev(8), lee, "review_requested", "@lee requested your review on: example-org/widgets#12 Tidy the docs.\n", false), Now, true, true},
		// The words, not first, or not GitHub's exactly.
		{ev(9), f.gh(ev(9), lee, "mention", "Thanks!\nMerged #12 into main.\n", false), Now, true, true},
		{ev(10), f.gh(ev(10), lee, "author", "Closed #12abc\n", false), Today, true, true},
		{ev(11), f.gh(ev(11), lee, "author", "Merged #12\n", false), Today, true, true},
		{ev(12), f.gh(ev(12), lee, "author", "closed #12.\n", false), Today, true, true},
		// The words without the id: a comment that says them.
		{"example-org/widgets/pull/12/c900@github.com",
			f.gh("example-org/widgets/pull/12/c900@github.com", lee, "author", "Closed #12.\n", false), Today, true, false},
		{"example-org/widgets/pull/12/issue_event/x@github.com",
			f.gh("example-org/widgets/pull/12/issue_event/x@github.com", lee, "author", "Closed #12.\n", false), Today, true, false},
		// Not verified: never read, and not GitHub's.
		{ev(13), f.gh(ev(13), tidyBot, "author", "Merged #12 into main.\n", true), Later, false, false},
	}
	for i, c := range cases {
		f.deliver(fmt.Sprintf("e%02d", i), c.id, c.msg)
	}
	// Two files: only one file's text can be read, so not an event.
	dup := f.gh(ev(14), tidyBot, "author", "Merged #12 into main.\n", false)
	f.deliver("e98", ev(14), dup)
	f.deliver("e99", ev(14), dup)
	e := f.engine(Options{})
	e.accts["personal"].github = map[string]bool{"example-org": true}
	texts := f.texts()
	for _, c := range cases {
		v := f.decide(e, c.id)
		if v.Attention != c.level || v.Final != c.final {
			t.Errorf("%s: %+v, want %s final=%v", c.id, v, c.level, c.final)
		}
		wantRead := 0
		if c.read {
			wantRead = 1
		}
		if n := texts(); n != wantRead {
			t.Errorf("%s: %d texts read, want %d", c.id, n, wantRead)
		}
	}
	if v := f.decide(e, ev(14)); v.Attention != Today || v.Final {
		t.Errorf("two files: %+v", v)
	}
	if n := texts(); n != 0 {
		t.Errorf("two files: %d texts read", n)
	}
}

// A bot is today or later by reason, never now, and not final; a person
// is as before. A user's rule at now holds a bot at today.
func TestGitHubBots(t *testing.T) {
	f := newFixture(t)
	ids := map[string]string{
		"b1@x": f.gh("b1@x", tidyBot, "mention", "Question for you.\n", false),
		"b2@x": f.gh("b2@x", tidyBot, "subscribed", "Nightly report.\n", false),
		"b3@x": f.gh("b3@x", tidyBot, "assign", "Please look.\n", false),
		"p1@x": f.gh("p1@x", lee, "mention", "Question for you.\n", false),
		"p2@x": f.gh("p2@x", `"[bot] fan" <notifications@github.com>`, "mention", "Hi.\n", false),
		"p3@x": f.gh("p3@x", lee, "subscribed", "Hi.\n", false),
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		f.deliver(strings.TrimSuffix(id, "@x"), id, ids[id])
	}
	e := f.engine(Options{})
	e.accts["personal"].github = map[string]bool{"example-org": true}
	want(t, "a bot's mention", f.decide(e, "b1@x"), KindNotification, Today, false, true)
	want(t, "a bot's report", f.decide(e, "b2@x"), KindNotification, Later, false, true)
	want(t, "a bot's assignment", f.decide(e, "b3@x"), KindNotification, Today, false, true)
	want(t, "a person's mention", f.decide(e, "p1@x"), KindNotification, Now, true, true)
	want(t, "[bot] not at the end", f.decide(e, "p2@x"), KindNotification, Now, true, true)
	want(t, "a person's report", f.decide(e, "p3@x"), KindNotification, Later, true, true)

	p, err := e.Preview(context.Background(), "personal", "p3@x")
	if err != nil || p.List != "widgets.example-org.github.com" || p.Domain != "github.com" || !p.GitHub || p.Bot {
		t.Fatalf("preview %+v %v", p, err)
	}
	if pb, err := e.Preview(context.Background(), "personal", "b2@x"); err != nil || !pb.GitHub || !pb.Bot {
		t.Fatalf("a bot's preview %+v %v", pb, err)
	}
	if _, err := e.CreateRule(p, Now); err != nil {
		t.Fatal(err)
	}
	if v := f.decide(e, "b2@x"); v.Attention != Today || !v.Ruled || !v.Final {
		t.Errorf("a bot under a rule at now: %+v", v)
	}
	if v := f.decide(e, "p3@x"); v.Attention != Now || !v.Ruled {
		t.Errorf("a person under a rule at now: %+v", v)
	}
}

// A bot's notice goes to the model, whose answer may be today, later or
// never; without one it stays at the rule's level. An event never goes.
func TestGitHubBotModel(t *testing.T) {
	f := newFixture(t)
	f.deliver("m1", "b1@x", f.gh("b1@x", tidyBot, "subscribed", "Question for you: which release?\n", false))
	f.deliver("m2", ev(1), f.gh(ev(1), tidyBot, "author", "Merged #12 into main.\n", false))
	f.deliver("m3", "p1@x", f.gh("p1@x", lee, "subscribed", "Hi.\n", false))

	e := f.engine(Options{})
	f.pass(e)
	if v, _ := e.Verdict("personal", "b1@x"); v.By != ByRule || v.Attention != Later || v.Final {
		t.Errorf("no model: %+v", v)
	}
	e.Close()

	fm := &fakeModel{answer: model.Answer{Kind: "notification", Attention: "today"}}
	e = f.modelEngine(fm, Options{})
	f.pass(e)
	drain(e)
	if got := fm.subjects(); !slices.Equal(got, []string{"b1@x"}) {
		t.Errorf("calls %v, want the bot's alone", got)
	}
	if v, _ := e.Verdict("personal", "b1@x"); v.By != ByModel || v.Attention != Today {
		t.Errorf("the model raised it: %+v", v)
	}
	if v, _ := e.Verdict("personal", ev(1)); v.By != ByRule || v.Attention != Never || !v.Final {
		t.Errorf("an event: %+v", v)
	}
}

// A notice whose text won't read waits alone: the pass goes on, the
// account stays healthy, and the next pass decides it.
func TestGitHubTextDefers(t *testing.T) {
	f := newFixture(t)
	// Newest first: o2, the notice, o1.
	f.deliver("d0", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	f.deliver("d1", ev(1), f.gh(ev(1), tidyBot, "author", "Merged #12 into main.\n", false))
	f.deliver("d2", "o2@x", f.msg("o2@x", "From: shop@shop.example"))
	e := f.engine(Options{})
	f.mail.breakMessage(ev(1), true)
	f.pass(e)
	if v, ok := e.Verdict("personal", ev(1)); ok {
		t.Errorf("decided without its text: %+v", v)
	}
	for _, id := range []string{"o1@x", "o2@x"} {
		if _, ok := e.Verdict("personal", id); !ok {
			t.Errorf("%s: the pass stopped", id)
		}
	}
	if h := e.Health("personal"); h != HealthOK {
		t.Errorf("health %s", h)
	}
	f.mail.breakMessage(ev(1), false)
	f.pass(e)
	if v, _ := e.Verdict("personal", ev(1)); v.Attention != Never {
		t.Errorf("after: %+v", v)
	}
}

// A store from before HeaderRules decides GitHub's automatic verdicts
// again, once, as an owners change does: never a user's verdict or rule,
// never other mail, and never as an arrival, even where it raises a
// verdict to one that buzzes. A notice whose text won't read keeps its
// verdict until it does.
func TestGitHubHeaderRules(t *testing.T) {
	f := newFixture(t)
	f.deliver("h1", "b1@x", f.gh("b1@x", tidyBot, "mention", "Question for you.\n", false))
	f.deliver("h2", "p1@x", f.gh("p1@x", lee, "mention", "Question for you.\n", false))
	f.deliver("h3", ev(1), f.gh(ev(1), tidyBot, "author", "Merged #12 into main.\n", false))
	f.deliver("h4", ev(2), f.gh(ev(2), tidyBot, "author", "Closed #12.\n", false))
	f.deliver("h5", "b2@x", f.gh("b2@x", tidyBot, "mention", "Question for you.\n", false))
	f.deliver("h6", "n1@x", f.msg("n1@x", "From: news@news.example", "List-Unsubscribe: <https://news.example/u>"))
	open := func(o Options) *Engine {
		o.Dir, o.Verifier, o.Now = f.dir, f.v, f.now
		o.Accounts = []Account{{Name: "personal", Maildir: f.nm.Maildir, Mail: f.mail, GitHub: []string{"example-org"}}}
		return New(o)
	}
	e := open(Options{})
	f.pass(e)
	if _, err := e.SetUser("personal", []string{"b2@x"}, Now); err != nil {
		t.Fatal(err)
	}
	e.Close()

	// The file as the build before wrote it: GitHub's mail decided by the
	// old rule, and no headerRules.
	fl, err := load(f.dir, "personal")
	if err != nil || fl.HeaderRules != HeaderRules {
		t.Fatalf("%+v %v", fl, err)
	}
	old := func(id string, level Level) {
		v := fl.Verdicts[id]
		v.Attention, v.Final = level, true
		fl.Verdicts[id] = v
	}
	old("b1@x", Now)
	old(ev(1), Today)
	old(ev(2), Today)
	old("p1@x", Today)
	arrival := f.now().Add(-time.Minute)
	p1 := fl.Verdicts["p1@x"]
	p1.Arrived = arrival
	fl.Verdicts["p1@x"] = p1
	news := fl.Verdicts["n1@x"]
	fl.HeaderRules = 0
	if err := save(f.dir, "personal", fl); err != nil {
		t.Fatal(err)
	}
	if b, err := readPrivate(filePath(f.dir, "personal"), MaxFile); err != nil || strings.Contains(string(b), "headerRules") {
		t.Fatalf("an old file: %s %v", b, err)
	}

	var mu sync.Mutex
	var buzzed []string
	e = open(Options{OnBuzz: func(_ string, ids []string) { mu.Lock(); buzzed = append(buzzed, ids...); mu.Unlock() }})
	f.mail.breakMessage(ev(2), true)
	f.pass(e)
	if v, _ := e.Verdict("personal", "b1@x"); v.Attention != Today || v.Final || v.By != ByRule {
		t.Errorf("a bot's mention: %+v", v)
	}
	if v, _ := e.Verdict("personal", ev(1)); v.Attention != Never || !v.Final {
		t.Errorf("an event: %+v", v)
	}
	if v, _ := e.Verdict("personal", ev(2)); v.Attention != Today {
		t.Errorf("an event whose text didn't read: %+v", v)
	}
	v, _ := e.Verdict("personal", "p1@x")
	if v.Attention != Now || !v.Arrived.Equal(arrival) || !v.Buzzes() {
		t.Errorf("a person's mention: %+v", v)
	}
	if v, _ := e.Verdict("personal", "b2@x"); v.By != ByUser || v.Attention != Now {
		t.Errorf("the user's: %+v", v)
	}
	if v, _ := e.Verdict("personal", "n1@x"); v.Attention != news.Attention || v.By != news.By || v.Files != news.Files {
		t.Errorf("other mail: %+v, was %+v", v, news)
	}
	if h := e.Health("personal"); h != HealthOK {
		t.Errorf("health %s", h)
	}
	f.mail.breakMessage(ev(2), false)
	f.pass(e)
	if v, _ := e.Verdict("personal", ev(2)); v.Attention != Never {
		t.Errorf("the event, read: %+v", v)
	}
	mu.Lock()
	if len(buzzed) != 0 {
		t.Errorf("a re-decision buzzed: %v", buzzed)
	}
	mu.Unlock()
	fl, err = load(f.dir, "personal")
	if err != nil || fl.HeaderRules != HeaderRules || fl.OwnersRev != fl.Revision {
		t.Errorf("file %+v %v", fl, err)
	}
	e.Close()
	f.lookups()

	// Once: the next start decides nothing again.
	e = open(Options{})
	defer e.Close()
	f.pass(e)
	if n := len(f.lookups()); n != 0 {
		t.Errorf("decided again: %d lookups", n)
	}
	if again, err := load(f.dir, "personal"); err != nil || again.Revision != fl.Revision || again.OwnersRev != fl.OwnersRev {
		t.Errorf("the next start moved the file: %+v, was %+v (%v)", again, fl, err)
	}
}

// The rules' bump leaves a user's rule over other mail as it was: its
// verdict moves to the new revision without asking the verifier, which
// would fail for now and hold the rule's now at today.
func TestGitHubHeaderRulesKeepARule(t *testing.T) {
	f := newFixture(t)
	f.deliver("r1", "r1@x", f.sign(f.msg("r1@x", "From: news@news.example"), "news.example"))
	e := f.engine(Options{})
	p, err := e.Preview(context.Background(), "personal", "r1@x")
	if err != nil || p.From != "news@news.example" {
		t.Fatalf("preview %+v %v", p, err)
	}
	if _, err := e.CreateRule(p, Now); err != nil {
		t.Fatal(err)
	}
	f.pass(e)
	if v, _ := e.Verdict("personal", "r1@x"); v.Attention != Now || !v.Ruled || !v.Verified {
		t.Fatalf("under the rule: %+v", v)
	}
	e.Close()
	fl, err := load(f.dir, "personal")
	if err != nil {
		t.Fatal(err)
	}
	fl.HeaderRules = 0
	if err := save(f.dir, "personal", fl); err != nil {
		t.Fatal(err)
	}

	f.slow["news.example"] = true
	f.lookups()
	e = f.engine(Options{})
	f.pass(e)
	if l := f.lookups(); len(l) != 0 {
		t.Errorf("the verifier was asked: %v", l)
	}
	v, _ := e.Verdict("personal", "r1@x")
	if v.Attention != Now || !v.Ruled || !v.Verified || v.Rev != fl.Revision+1 {
		t.Errorf("after the bump: %+v", v)
	}
}

// A GitHub bot is no correspondent: written to, its signed mail with no
// reason or bulk header still isn't now.
func TestGitHubBotNotKnown(t *testing.T) {
	f := newFixture(t)
	f.mail.sent = append(f.mail.sent, "notifications@github.com")
	f.deliver("k1", "b1@x", f.sign(f.msg("b1@x", "From: "+tidyBot), "github.com"))
	f.deliver("k2", "p1@x", f.sign(f.msg("p1@x", "From: "+lee), "github.com"))
	e := f.engine(Options{})
	want(t, "a bot written to", f.decide(e, "b1@x"), KindNone, Today, false, false)
	want(t, "a person written to", f.decide(e, "p1@x"), KindPerson, Now, true, true)
}

// Copies agree on a sender's name except where it makes a GitHub bot.
func TestGitHubBotAgreement(t *testing.T) {
	f := newFixture(t)
	both := func(name, id, from1, from2, domain string) {
		m := f.msg(id, "From: "+from1)
		f.deliver(name+"a", id, f.sign(m, domain))
		f.deliver(name+"b", id, f.sign(strings.Replace(m, "From: "+from1, "From: "+from2, 1), domain))
	}
	both("n", "p1@x", "Lee Park <friend@friend.example>", "Lee <friend@friend.example>", "friend.example")
	both("g", "p2@x", lee, "Lee <notifications@github.com>", "github.com")
	both("b", "b1@x", lee, tidyBot, "github.com")
	for id, agree := range map[string]bool{"p1@x": true, "p2@x": true, "b1@x": false} {
		m, err := readMessage(f.nm.Maildir, f.files(id))
		if err != nil {
			t.Fatal(err)
		}
		if len(m.copies) != 2 || m.agree != agree {
			t.Errorf("%s: %d copies, agree %v, want %v", id, len(m.copies), m.agree, agree)
		}
		m.close()
	}
	e := f.engine(Options{})
	want(t, "a correspondent by two names", f.decide(e, "p1@x"), KindPerson, Now, true, true)
}

// The text is read only from the one file deciding read: a second that
// fileKey can't tell from it defers the notice.
func TestGitHubTextOneFile(t *testing.T) {
	f := newFixture(t)
	f.deliver("t1", ev(1), f.gh(ev(1), tidyBot, "author", "Merged #12 into main.\n", false))
	one := f.files(ev(1))
	name, _, _ := strings.Cut(filepath.Base(one[0]), ":")
	two := append(slices.Clone(one), filepath.Join(filepath.Dir(filepath.Dir(one[0])), "new", name))
	if fileKey(two) != fileKey(one) {
		t.Fatal("fileKey tells the two apart")
	}
	f.mail.filenames = func([]string) []string { return two }
	e := f.engine(Options{})
	f.pass(e)
	if v, ok := e.Verdict("personal", ev(1)); ok {
		t.Errorf("read from two files: %+v", v)
	}
	f.mail.filenames = nil
	f.pass(e)
	if v, _ := e.Verdict("personal", ev(1)); v.Attention != Never {
		t.Errorf("one file: %+v", v)
	}
}

// A pass that deferred schedules another itself, retryFloor later, then
// twice that: the notice is decided once its text reads, with no kick.
func TestGitHubDeferWakes(t *testing.T) {
	f := newFixture(t)
	f.deliver("w1", ev(1), f.gh(ev(1), tidyBot, "author", "Merged #12 into main.\n", false))
	f.mail.breakMessage(ev(1), true)
	// In a bubble time moves only once a pass, notmuch included, is over.
	synctest.Test(t, func(t *testing.T) {
		var reads atomic.Int32
		f.mail.onMessage = func() { reads.Add(1) }
		e := f.engine(Options{})
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() { e.Run(ctx); close(stopped) }()
		defer func() { cancel(); <-stopped }()
		e.Kick("personal")
		synctest.Wait()
		for i, wait := range []time.Duration{retryFloor, 2 * retryFloor} {
			n := reads.Load()
			if n == 0 {
				t.Fatal("the kicked pass never read the notice")
			}
			time.Sleep(wait - time.Nanosecond)
			synctest.Wait()
			if reads.Load() != n {
				t.Fatalf("retry %d came before %v", i+1, wait)
			}
			if i == 1 {
				f.mail.breakMessage(ev(1), false)
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			if reads.Load() == n {
				t.Fatalf("retry %d never read the notice", i+1)
			}
		}
		if v, ok := e.Verdict("personal", ev(1)); !ok || v.Attention != Never {
			t.Errorf("once the text read again: %+v %v", v, ok)
		}
	})
}
