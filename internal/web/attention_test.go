package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/attention/model"
	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/testmem"
	assets "github.com/jmckible/pneu/web"
)

// levelAttention is an attention engine with fixed verdicts by message-id,
// read as the engine reads them (unjudged is today). gen is per account;
// set bumps it as a write does.
type levelAttention struct {
	noCorrections
	mu     sync.Mutex
	on     map[string]bool
	health map[string]attention.Health
	model  map[string]string
	levels map[string]attention.Level
	gen    map[string]uint64
}

// noCorrections is a fake engine's corrections: none, as with attention
// off.
type noCorrections struct{}

func (noCorrections) ModelStatus(string) attention.ModelStatus {
	return attention.ModelStatus{State: attention.ModelOff}
}
func (noCorrections) Notes(string) attention.Notes { return attention.Notes{} }
func (noCorrections) Verdict(string, string) (attention.Verdict, bool) {
	return attention.Verdict{}, false
}
func (noCorrections) BuzzCheck(string, string, []string) bool { return false }
func (noCorrections) SetUser(string, []string, attention.Level) (attention.Inverse, error) {
	return attention.Inverse{}, attention.ErrOff
}
func (noCorrections) Preview(context.Context, string, string) (attention.Preview, error) {
	return attention.Preview{}, attention.ErrOff
}
func (noCorrections) Recent(context.Context, string, string) ([]attention.RecentMail, error) {
	return nil, attention.ErrOff
}
func (noCorrections) CreateRule(attention.Preview, attention.Level) (attention.Inverse, error) {
	return attention.Inverse{}, attention.ErrOff
}
func (noCorrections) Apply(attention.Inverse) (attention.Undone, error) {
	return attention.Undone{}, attention.ErrOff
}
func (noCorrections) Quiet(string, []string) {}

func (f *levelAttention) On(a string) bool { return f.on[a] }
func (f *levelAttention) Health(a string) attention.Health {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.healthLocked(a)
}
func (f *levelAttention) healthLocked(a string) attention.Health {
	switch {
	case !f.on[a]:
		return attention.HealthOff
	case f.health[a] != "":
		return f.health[a]
	}
	return attention.HealthOK
}
func (f *levelAttention) Model(a string) string { return f.model[a] }
func (f *levelAttention) Kick(string)           {}
func (f *levelAttention) Snapshot(a string) attention.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.on[a] {
		return attention.Snapshot{}
	}
	return attention.MakeSnapshot(f.healthLocked(a) == attention.HealthOK, f.gen[a], maps.Clone(f.levels))
}

// set is a verdict write on account a.
func (f *levelAttention) set(a, id string, l attention.Level) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.levels[id] = l
	if f.gen == nil {
		f.gen = map[string]uint64{}
	}
	f.gen[a]++
}

func (f *levelAttention) setHealth(a string, h attention.Health) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.health == nil {
		f.health = map[string]attention.Health{}
	}
	f.health[a] = h
}

// The fixture's personal account sorted by attention, work off. Kitchen's
// two messages sit at different levels; the thread is at the higher.
func attnFixture(t *testing.T) (*Server, *levelAttention) {
	t.Helper()
	s := serverFor(t, testmail.Setup(t).Accounts)
	f := &levelAttention{on: map[string]bool{"personal": true}, levels: map[string]attention.Level{
		"20260923151204.m4g1c@mail.quillmate.example":      attention.Now,
		"0100019a7c3e-kitchen-1@delgadobuild.example":      attention.Now,
		"0100019a9d11-kitchen-2@delgadobuild.example":      attention.Later,
		"issue-112.a8c1f0@send.weekendreader.example":      attention.Never,
		"appt-88421-invite@brightsmile.example":            attention.Later,
		"maya40-invite-8d2f@example.net":                   attention.Later,
		"DW-20260814094820-fwd@whitfield-property.example": attention.Never,
		// work is off: its verdicts, if it had any, change nothing.
		"deploy-summary-20260918@ci.northwind.example": attention.Never,
	}}
	s.Attention = f
	return s, f
}

var (
	laterOrder = []string{
		"personal: Invitation: Dental cleaning @ Thu Oct 15, 2026 9am - 10am (PDT)",
		"personal: 🎉 You're invited: Maya turns 40",
	}
	noiseOrder = []string{
		"personal: The Weekend Reader - Issue 112: the case for boring software",
		"personal: Fwd: Signed lease addendum",
	}
)

// nowOrder is the fixture's threads at now, newest first: Inbox's first
// section.
var nowOrder = []string{
	"personal: Your Quillmate sign-in link",
	"personal: Kitchen quote - revised",
}

// nowFirst is keys in Inbox's order: the threads at now, then the rest,
// each in the order given.
func nowFirst(keys []string) []string {
	var now, rest []string
	for _, k := range keys {
		if slices.Contains(nowOrder, k) {
			now = append(now, k)
		} else {
			rest = append(rest, k)
		}
	}
	return append(now, rest...)
}

func attnInbox() []string {
	return nowFirst(slices.DeleteFunc(slices.Clone(inboxOrder), func(k string) bool {
		return slices.Contains(laterOrder, k) || slices.Contains(noiseOrder, k)
	}))
}

func TestAttentionLists(t *testing.T) {
	t.Parallel()
	s, _ := attnFixture(t)
	inbox, later, noise := rows(t, s, "/"), rows(t, s, "/later"), rows(t, s, "/noise")
	if got := keys(inbox); !slices.Equal(got, attnInbox()) {
		t.Errorf("inbox:\n got %q\nwant %q", got, attnInbox())
	}
	if got := keys(later); !slices.Equal(got, laterOrder) {
		t.Errorf("later: %q", got)
	}
	if got := keys(noise); !slices.Equal(got, noiseOrder) {
		t.Errorf("noise: %q", got)
	}
	// Each thread in exactly one list, and all three are the inbox.
	all := append(append(keys(inbox), keys(later)...), keys(noise)...)
	slices.Sort(all)
	want := slices.Clone(inboxOrder)
	slices.Sort(want)
	if !slices.Equal(all, want) {
		t.Errorf("the three lists aren't the inbox once:\n got %q\nwant %q", all, want)
	}
	// data-attn only on the sorted account's rows; nothing else about a row
	// changes (its class, ids and links are the plain inbox's).
	plain := map[string]listRow{}
	s.Attention = nil
	for _, r := range rows(t, s, "/") {
		plain[r.Account+"/"+r.Thread] = r
	}
	for _, rs := range [][]listRow{inbox, later, noise} {
		for _, r := range rs {
			p := plain[r.Account+"/"+r.Thread]
			wantAttn := ""
			if r.Account == "personal" {
				wantAttn = "?"
			}
			if (r.Attn != "") != (wantAttn != "") {
				t.Errorf("%s/%s data-attn %q", r.Account, r.Subject, r.Attn)
			}
			r.Attn = ""
			if !reflectEqual(r, p) {
				t.Errorf("row changed: %+v vs %+v", r, p)
			}
		}
	}
	if k := find(t, inbox, "Kitchen quote"); k.Attn != "now" {
		t.Errorf("kitchen at %q, want now (the higher of its messages)", k.Attn)
	}
	if d := find(t, later, "Invitation: Dental"); d.Attn != "later" {
		t.Errorf("dental at %q", d.Attn)
	}
	if n := find(t, noise, "The Weekend Reader"); n.Attn != "never" {
		t.Errorf("weekend reader at %q", n.Attn)
	}
	if w := find(t, inbox, "Deploy summary"); w.Attn != "" {
		t.Errorf("work (off) row has data-attn %q", w.Attn)
	}
	if c := find(t, inbox, "Cabin weekend"); c.Attn != "today" {
		t.Errorf("unjudged thread at %q, want today", c.Attn)
	}
}

// verdictAttention is levelAttention with whole verdicts: who decided
// each message's level, and what it is.
type verdictAttention struct {
	*levelAttention
	verdicts map[string]attention.Verdict
}

func (f verdictAttention) Verdict(_, id string) (attention.Verdict, bool) {
	v, ok := f.verdicts[id]
	return v, ok
}

// whyFixture is attnFixture with whole verdicts on Later's and Noise's
// mail, one by each decider: the model, the user's rule, pneu's own rule,
// the user. Kitchen's message at Later doesn't place its thread, which is
// at Now.
func whyFixture(t *testing.T) (*Server, *levelAttention) {
	t.Helper()
	s, f := attnFixture(t)
	s.Attention = verdictAttention{f, map[string]attention.Verdict{
		"appt-88421-invite@brightsmile.example":            {Attention: attention.Later, Kind: attention.KindTransactional, By: attention.ByModel},
		"maya40-invite-8d2f@example.net":                   {Attention: attention.Later, Kind: attention.KindPerson, By: attention.ByRule, Ruled: true, Final: true},
		"issue-112.a8c1f0@send.weekendreader.example":      {Attention: attention.Never, Kind: attention.KindBulk, By: attention.ByRule},
		"DW-20260814094820-fwd@whitfield-property.example": {Attention: attention.Never, By: attention.ByUser, Final: true},
		"0100019a9d11-kitchen-2@delgadobuild.example":      {Attention: attention.Later, Kind: attention.KindBulk, By: attention.ByUser},
	}}
	return s, f
}

// Later and Noise say why each row is there (docs/inbox.md, 5): the kind
// in a word when the verdict has one, then who decided, from the verdict
// that placed the thread, the user's own rule marked. Inbox and every
// other list are as they were. The phone's Later and Noise draw Archive
// all while they have rows; the desk's is a key, and no other list has
// it.
func TestLaterNoiseWhy(t *testing.T) {
	t.Parallel()
	s, f := whyFixture(t)
	for target, want := range map[string]map[string]string{
		"/later": {
			"Invitation: Dental cleaning @ Thu Oct 15, 2026 9am - 10am (PDT)": "why: transactional · model",
			"🎉 You're invited: Maya turns 40":                                 "why mine: person · your rule",
		},
		"/noise": {
			"The Weekend Reader - Issue 112: the case for boring software": "why: bulk · rule",
			"Fwd: Signed lease addendum":                                   "why: you",
		},
	} {
		rs := rows(t, s, target)
		if len(rs) != len(want) {
			t.Fatalf("%s: %q", target, keys(rs))
		}
		for _, r := range rs {
			if r.Why != want[r.Subject] {
				t.Errorf("%s %q: why %q, want %q", target, r.Subject, r.Why, want[r.Subject])
			}
		}
	}
	for _, target := range []string{"/", "/all", "/search?q=kitchen"} {
		if page := getOK(t, s, target); strings.Contains(page, `class="why`) || strings.Contains(page, "sweep") {
			t.Errorf("%s has a why-line or Archive all", target)
		}
	}

	// The phone's button: Noise's trashes; Later's clears, each row its
	// usual way, and app.js redraws its words from the rows.
	sweep := func(label string) string {
		return `<div class="sweep"><button type="button" class="sweep-all" aria-describedby="split"><span class="nm">` + label + `</span></button><span class="split" id="split" hidden></span></div>`
	}
	h := s.PhoneHandler(pairedPhone())
	for target, want := range map[string]string{"/later": sweep("Clear"), "/noise": sweep("Trash all"), "/": "", "/all": ""} {
		w := phoneGet(h, target)
		if body := w.Body.String(); w.Code != 200 || (want == "") != !strings.Contains(body, "sweep") || want != "" && !strings.Contains(body, want) {
			t.Errorf("the phone's %s: %d, its sweep wrong (want %q)", target, w.Code, want)
		}
	}
	// The phone draws no why-line, on Inbox's Now rows either.
	for _, target := range []string{"/", "/later", "/noise"} {
		if strings.Contains(phoneGet(h, target).Body.String(), `class="why`) {
			t.Errorf("the phone's %s has a why-line", target)
		}
	}
	if desk := getOK(t, s, "/noise"); strings.Contains(desk, "sweep") {
		t.Error("the desk's Noise draws the sweep's button")
	}
	// Each Later and Noise row carries its usual, on the desk and the
	// phone alike (usualOf: fixed words). Inbox's rows carry it on the
	// phone alone, where a swipe reads it, and no other list's does.
	for target, want := range map[string]map[string]string{
		"/later": {
			"Invitation: Dental cleaning @ Thu Oct 15, 2026 9am - 10am (PDT)": "trash",   // transactional
			"🎉 You're invited: Maya turns 40":                                 "archive", // a person's
		},
		"/noise": {
			"The Weekend Reader - Issue 112: the case for boring software": "trash", // bulk
			"Fwd: Signed lease addendum":                                   "trash", // no kind, but at never
		},
	} {
		got := map[string]string{}
		for _, r := range rows(t, s, target) {
			got[r.Subject] = r.Usual
		}
		for subj, u := range want {
			if g, ok := got[subj]; !ok || g != u {
				t.Errorf("%s %q: usual %q, want %q", target, subj, g, u)
			}
		}
		if w := phoneGet(h, target); strings.Count(w.Body.String(), "data-usual=") != strings.Count(getOK(t, s, target), "data-usual=") {
			t.Errorf("%s: the phone's and the desk's rows carry their usual differently", target)
		}
	}
	if strings.Contains(getOK(t, s, "/"), "data-usual") || strings.Contains(getOK(t, s, "/all"), "data-usual") || strings.Contains(phoneGet(h, "/all").Body.String(), "data-usual") {
		t.Error("a row of the desk's Inbox, or of All, carries a usual")
	}
	// The phone's Inbox: each row a level placed has one of the two words,
	// and a row none placed has no word.
	tags := regexp.MustCompile(`<li class="row[^>]*>`).FindAllString(phoneGet(h, "/").Body.String(), -1)
	sorted := 0
	for _, tag := range tags {
		word := strings.Contains(tag, ` data-usual="archive"`) || strings.Contains(tag, ` data-usual="trash"`)
		if strings.Contains(tag, ` data-attn="`) {
			sorted++
		}
		if word != strings.Contains(tag, ` data-attn="`) || strings.Count(tag, " data-usual=") > 1 || !word && strings.Contains(tag, " data-usual=") {
			t.Errorf("the phone's Inbox row %s", tag)
		}
	}
	if sorted == 0 || sorted == len(tags) {
		t.Errorf("the phone's Inbox: %d rows, %d sorted: want some of each", len(tags), sorted)
	}
	// An empty Noise has nothing to archive.
	f.set("personal", "issue-112.a8c1f0@send.weekendreader.example", attention.Later)
	f.set("personal", "DW-20260814094820-fwd@whitfield-property.example", attention.Later)
	if w := phoneGet(h, "/noise"); strings.Contains(w.Body.String(), "sweep") || len(rowRE.FindAllString(w.Body.String(), -1)) != 0 {
		t.Errorf("the phone's empty Noise: %s", w.Body)
	}
}

// The phone's thread page names what its mail usually gets, the strip's
// mark (docs/phone-native.md "The strip, for the thumb"): Trash only when
// every inbox message is machine mail by its verdict, its kind or its
// being at never; Archive for a
// person's, an unjudged or a kindless one among them, and on an account
// attention doesn't sort; nothing on a thread with no inbox message. The
// desk's page never carries it.
func TestThreadUsual(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	verdicts := map[string]attention.Verdict{}
	s.Attention = verdictAttention{f, verdicts}
	h := s.PhoneHandler(pairedPhone())
	kitchen := threadURL(t, s, "/", "Kitchen quote")
	deploy := threadURL(t, s, "/", "Deploy summary")
	survey := threadURL(t, s, "/all", "Survey files for lot 14")
	usualRE := regexp.MustCompile(`<main class="thread"[^>]*>`)
	usual := func(target string) string {
		t.Helper()
		w := phoneGet(h, target)
		m := usualRE.FindString(w.Body.String())
		if w.Code != 200 || m == "" {
			t.Fatalf("the phone's %s: %d, %.300s", target, w.Code, w.Body)
		}
		if desk := usualRE.FindString(getOK(t, s, target)); strings.Contains(desk, "data-usual") {
			t.Errorf("the desk's %s carries the mark: %s", target, desk)
		}
		if strings.Count(m, "data-usual") > 1 {
			t.Fatalf("data-usual twice: %s", m)
		}
		if i := strings.Index(m, ` data-usual="`); i >= 0 {
			v := m[i+len(` data-usual="`):]
			return v[:strings.IndexByte(v, '"')]
		}
		return ""
	}
	const k1, k2 = "0100019a7c3e-kitchen-1@delgadobuild.example", "0100019a9d11-kitchen-2@delgadobuild.example"
	for _, c := range []struct {
		name   string
		k1, k2 *attention.Verdict
		want   string
	}{
		{"unjudged", nil, nil, "archive"},
		{"all machine mail", &attention.Verdict{Attention: attention.Now, Kind: attention.KindTransactional}, &attention.Verdict{Attention: attention.Later, Kind: attention.KindBulk}, "trash"},
		{"notification and noise", &attention.Verdict{Attention: attention.Now, Kind: attention.KindNotification}, &attention.Verdict{Attention: attention.Later, Kind: attention.KindNoise}, "trash"},
		{"a person's among them", &attention.Verdict{Attention: attention.Now, Kind: attention.KindPerson}, &attention.Verdict{Attention: attention.Later, Kind: attention.KindBulk}, "archive"},
		{"an unjudged one among them", nil, &attention.Verdict{Attention: attention.Later, Kind: attention.KindBulk}, "archive"},
		{"one of no kind", &attention.Verdict{Attention: attention.Now, Kind: attention.KindNone, By: attention.ByUser}, &attention.Verdict{Attention: attention.Later, Kind: attention.KindBulk}, "archive"},
		// At never, mail is machine mail whatever its kind: the user's
		// rule or correction said nobody needs it.
		{"no kind, but at never", &attention.Verdict{Attention: attention.Never, By: attention.ByRule, Ruled: true}, &attention.Verdict{Attention: attention.Later, Kind: attention.KindBulk}, "trash"},
		{"a person's, at never", &attention.Verdict{Attention: attention.Never, Kind: attention.KindPerson, By: attention.ByUser}, &attention.Verdict{Attention: attention.Never, By: attention.ByUser}, "trash"},
		{"at never beside one of no kind", &attention.Verdict{Attention: attention.Never, By: attention.ByUser}, &attention.Verdict{Attention: attention.Later, By: attention.ByUser}, "archive"},
	} {
		clear(verdicts)
		if c.k1 != nil {
			verdicts[k1] = *c.k1
		}
		if c.k2 != nil {
			verdicts[k2] = *c.k2
		}
		if got := usual(kitchen); got != c.want {
			t.Errorf("%s: kitchen's mark %q, want %q", c.name, got, c.want)
		}
	}
	// Work isn't sorted: Archive, whatever a verdict would say.
	verdicts["deploy-summary-20260918@ci.northwind.example"] = attention.Verdict{Attention: attention.Never, Kind: attention.KindBulk}
	if got := usual(deploy); got != "archive" {
		t.Errorf("the unsorted account's mark %q", got)
	}
	// Nothing in the inbox: nothing to file, no mark.
	if got := usual(survey); got != "" {
		t.Errorf("a thread with no inbox message is marked %q", got)
	}
	// Attention off everywhere: Archive.
	s.Attention = nil
	if got := usual(kitchen); got != "archive" {
		t.Errorf("attention off: kitchen's mark %q", got)
	}
}

func reflectEqual(a, b listRow) bool {
	return a.Class == b.Class && a.Account == b.Account && a.Thread == b.Thread && a.URL == b.URL && a.Subject == b.Subject &&
		slices.Equal(a.MsgIDs, b.MsgIDs) && slices.Equal(a.ThreadIDs, b.ThreadIDs) && a.Gmail == b.Gmail && a.Count == b.Count && a.Attn == b.Attn
}

// With attention off on every account, Inbox is byte for byte what it
// was, the tube has no Later or Noise, and those two are empty lists.
func TestAttentionOffEverywhere(t *testing.T) {
	t.Parallel()
	s := serverFor(t, testmail.Setup(t).Accounts)
	before := getOK(t, s, "/")
	s.Attention = &levelAttention{on: map[string]bool{}}
	if after := getOK(t, s, "/"); after != before {
		t.Errorf("inbox changed with attention off:\n%s\nvs\n%s", before, after)
	}
	if strings.Contains(before, "/later") || strings.Contains(before, "/noise") || strings.Contains(before, `data-station="2"`) || strings.Contains(before, `data-station="3"`) || strings.Contains(before, "data-attn") {
		t.Error("attention off, but the page has Later or data-attn")
	}
	for _, p := range []string{"/later", "/noise"} {
		for _, a := range []Attention{nil, &levelAttention{on: map[string]bool{}}} {
			s.Attention = a
			body := getOK(t, s, p)
			if rs := rows(t, s, p); len(rs) != 0 {
				t.Errorf("%s with attention off: %q", p, keys(rs))
			}
			if !strings.Contains(body, `class="empty-mark"`) {
				t.Errorf("%s: no empty mark", p)
			}
		}
	}
}

// An account whose verdicts can't be trusted sends everything to Inbox.
func TestAttentionUnhealthy(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	for _, h := range []attention.Health{attention.HealthStore, attention.HealthWrite, attention.HealthMail, attention.HealthFull, attention.HealthLocked} {
		f.setHealth("personal", h)
		if got := keys(rows(t, s, "/")); !slices.Equal(got, inboxOrder) {
			t.Errorf("%s: inbox %q", h, got)
		}
		for _, p := range []string{"/later", "/noise"} {
			if rs := rows(t, s, p); len(rs) != 0 {
				t.Errorf("%s: %s has %q", h, p, keys(rs))
			}
		}
		if strings.Contains(getOK(t, s, "/"), "data-attn") {
			t.Errorf("%s: data-attn on an unsorted inbox", h)
		}
	}
}

// sortedBoth is the three lists with work sorted too: its deploy summary
// is at never.
func sortedBoth() (inbox, later, noise []string) {
	for _, k := range inboxOrder {
		switch {
		case slices.Contains(laterOrder, k):
			later = append(later, k)
		case slices.Contains(noiseOrder, k), k == "work: Deploy summary for 2026-09-18":
			noise = append(noise, k)
		default:
			inbox = append(inbox, k)
		}
	}
	return nowFirst(inbox), later, noise
}

// listPages pages through path to its end, checking each page as it goes.
func listPages(t *testing.T, s *Server, path string, each func(target, body string)) []string {
	t.Helper()
	var got []string
	for page := 0; ; page++ {
		target := path
		if page > 0 {
			target += "?page=" + strconv.Itoa(page)
		}
		body := getOK(t, s, target)
		got = append(got, keys(rows(t, s, target))...)
		if each != nil {
			each(target, body)
		}
		if !strings.Contains(body, `rel="next"`) {
			return got
		}
		if page > 40 {
			t.Fatalf("%s: no end", path)
		}
	}
}

// Paging through the lists, read in one-thread chunks, never repeats or
// skips a thread, whichever account a page boundary falls in, and two
// threads with the same date in both accounts (Café, Übersetzungen) keep
// their order across a boundary between them.
func TestAttentionPaging(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	f.on["work"] = true
	s.scans.chunk = 1
	inbox, later, noise := sortedBoth()
	cafe := slices.Index(inbox, "personal: Café à Montréal — dimanche ?")
	if inbox[cafe+1] != "work: Übersetzungen für die Oberfläche — Polnisch fertig" {
		t.Fatalf("the tie isn't adjacent: %q", inbox)
	}
	split := false
	for per := 1; per <= 8; per++ {
		s.PerPage = per
		split = split || (cafe+1)%per == 0
		for path, want := range map[string][]string{"/": inbox, "/later": later, "/noise": noise} {
			got := listPages(t, s, path, func(target, body string) {
				if strings.Contains(body, `data-oldest="`) && !strings.Contains(body, `data-oldest=""`) {
					t.Errorf("%s: an oldest date on a sorted list", target)
				}
			})
			if !slices.Equal(got, want) {
				t.Errorf("per %d, %s paged:\n got %q\nwant %q", per, path, got, want)
			}
		}
	}
	if !split {
		t.Fatal("no page size split the tie")
	}
}

// An inbox over the bound is sorted down to a date: the lists show what
// was read, every other account's mail in full (nothing found is dropped
// to keep a frontier), and their last page says what isn't sorted.
func TestAttentionBound(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	s.scans.bound, s.scans.chunk = 4, 3
	unsortedRE := regexp.MustCompile(`<p class="note unsorted">Mail before ([A-Z][a-z]{2} [0-9]{1,2}, [0-9]{4}) isn't sorted here · <a href="/all">All</a> has it</p>`)
	// personal's newest four end at the Weekend Reader; Dental and Maya,
	// its later threads, are past it.
	body := getOK(t, s, "/later")
	if rs := rows(t, s, "/later"); len(rs) != 0 {
		t.Errorf("later: %q", keys(rs))
	}
	m := unsortedRE.FindStringSubmatch(body)
	if m == nil || !strings.Contains(body, `data-unsorted="`+m[1]+`"`) {
		t.Fatalf("later doesn't say what isn't sorted:\n%s", body)
	}
	if got := keys(rows(t, s, "/noise")); !slices.Equal(got, noiseOrder[:1]) {
		t.Errorf("noise: %q", got)
	}
	// Inbox: personal's sorted three, and work (off) whole, older mail too.
	s.PerPage = 4
	var want []string
	for _, k := range inboxOrder {
		if strings.HasPrefix(k, "work: ") || slices.Contains([]string{"personal: Your Quillmate sign-in link", "personal: Action required: verify your mailbox", "personal: (no subject)"}, k) {
			want = append(want, k)
		}
	}
	want = nowFirst(want)
	lines := 0
	got := listPages(t, s, "/", func(target, body string) {
		if unsortedRE.MatchString(body) {
			lines++
			if strings.Contains(body, `rel="next"`) {
				t.Errorf("%s: the line before the last page", target)
			}
		}
	})
	if !slices.Equal(got, want) || lines != 1 {
		t.Errorf("inbox (%d lines):\n got %q\nwant %q", lines, got, want)
	}
	// Both sorted and both over: each keeps what it found.
	f.on["work"] = true
	if got := keys(rows(t, s, "/noise")); !slices.Equal(got, []string{noiseOrder[0], "work: Deploy summary for 2026-09-18"}) {
		t.Errorf("noise, both over: %q", got)
	}
	// Under the bound, no line (a write, so the snapshot is read again).
	s.scans.bound = snapBound
	f.set("personal", "maya40-invite-8d2f@example.net", attention.Later)
	f.set("work", "deploy-summary-20260918@ci.northwind.example", attention.Never)
	if b := getOK(t, s, "/later"); strings.Contains(b, "unsorted") {
		t.Error("a whole inbox says it isn't sorted")
	}
}

// A page past maxListPage, or past an int, is past the end: empty, a way
// back, no next, and nothing searched.
func TestListPageBound(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	for _, path := range []string{"/", "/later", "/all", "/search?q=tag:inbox"} {
		for _, page := range []string{"10001", "1000000000000", "9223372036854775807", "99999999999999999999999"} {
			sep := "?"
			if strings.Contains(path, "?") {
				sep = "&"
			}
			target := path + sep + "page=" + page
			runs := s.scans.runs.Load()
			body := getOK(t, s, target)
			if rs := rows(t, s, target); len(rs) != 0 || strings.Contains(body, `rel="next"`) || !strings.Contains(body, `page=10000" rel="prev"`) && !strings.Contains(body, `rel="prev" href="`) {
				t.Errorf("%s: %d rows", target, len(rs))
			}
			if s.scans.runs.Load() != runs {
				t.Errorf("%s scanned", target)
			}
		}
	}
	_ = f
	if !pageInRange(maxListPage, PerPage) || pageInRange(maxListPage+1, PerPage) || pageInRange(-1, PerPage) || pageInRange(1, 0) || pageInRange(maxListPage, math.MaxInt/2) {
		t.Error("pageInRange")
	}
}

// The Later station carries every thread Later holds, read or not, from
// the last status doc's laterThreads; Noise none; and none before any doc,
// with nothing in Later, or with a doc that has no laterThreads. The SSE
// status event keeps it after (tube.js).
func TestAttentionLaterCount(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	if body := getOK(t, s, "/"); strings.Contains(body, `class="ct"`) {
		t.Error("a count before any status doc")
	}
	path := filepath.Join(t.TempDir(), "status.json")
	s.writeStatus(path, true)
	doc := s.pubStatus.last
	// Every thread Later lists, read or not.
	if doc.LaterThreads == nil || doc.LaterMore || *doc.LaterThreads == 0 || *doc.LaterThreads != len(rows(t, s, "/later")) {
		t.Fatalf("laterThreads %v, more %v, the list %d", doc.LaterThreads, doc.LaterMore, len(rows(t, s, "/later")))
	}
	n := *doc.LaterThreads
	body := getOK(t, s, "/")
	want := fmt.Sprintf(`<span class="nm">Later</span><span class="ct"><span class="sr-only">, threads </span>%d</span></a>`, n)
	if !strings.Contains(body, want) {
		t.Errorf("Later without its count %d", n)
	}
	if strings.Count(body, `class="ct"`) != 1 {
		t.Error("another station has a count")
	}
	// Active, the cap follows the count.
	if !strings.Contains(getOK(t, s, "/later"), fmt.Sprintf(`%d</span><span class="cap" aria-hidden="true"></span></a>`, n)) {
		t.Error("active Later without its count before the cap")
	}
	// The file, the stream and hello carry the same pair.
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if json.Unmarshal(b, &file) != nil || file["laterThreads"] != float64(n) || file["laterMore"] != nil {
		t.Errorf("status.json: laterThreads %v, laterMore %v", file["laterThreads"], file["laterMore"])
	}
	if _, h := s.subscribe(); h.Status == nil || h.Status.LaterThreads == nil || *h.Status.LaterThreads != n {
		t.Errorf("hello's status %+v", h.Status)
	}
	// Read, a thread stays in the pile; laterUnread is there while one of
	// them is unread, and left out once none is.
	if file["laterUnread"] != true {
		t.Errorf("status.json: laterUnread %v", file["laterUnread"])
	}
	for _, r := range rows(t, s, "/later") {
		if err := s.Accounts[0].Tag(context.Background(), []string{"-unread"}, r.ThreadIDs); err != nil {
			t.Fatal(err)
		}
	}
	s.writeStatus(path, true)
	if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), "laterUnread") {
		t.Errorf("Later all read, status.json: %s (%v)", b, err)
	}
	if d := s.pubStatus.last; d.LaterThreads == nil || *d.LaterThreads != n {
		t.Errorf("a read thread left the count: %v", d.LaterThreads)
	}
	// Nothing at later: no count, and the field says 0.
	for id, l := range f.levels {
		if l == attention.Later {
			f.set("personal", id, attention.Today)
		}
	}
	s.writeStatus(path, true)
	if d := s.pubStatus.last; d.LaterThreads == nil || *d.LaterThreads != 0 {
		t.Errorf("nothing at later: %v", d.LaterThreads)
	}
	if body := getOK(t, s, "/"); strings.Contains(body, `class="ct"`) {
		t.Error("a count with none at later")
	}
	// A status without the field takes it off: no account sorted.
	f.set("personal", "appt-88421-invite@brightsmile.example", attention.Later)
	s.writeStatus(path, true)
	if body := getOK(t, s, "/"); !strings.Contains(body, `, threads </span>1</span>`) {
		t.Error("no count of 1")
	}
	f.setHealth("personal", attention.HealthMail)
	s.writeStatus(path, true)
	if d := s.pubStatus.last; d.LaterThreads != nil || d.LaterMore {
		t.Errorf("unsorted, laterThreads %v", d.LaterThreads)
	}
	if body := getOK(t, s, "/"); strings.Contains(body, `class="ct"`) {
		t.Error("a count from a status without laterThreads")
	}
}

var stationRE = regexp.MustCompile(`data-station="([0-9q])"`)

// The tube: 2 Later and 3 Noise under Inbox, only while some account has
// attention on (even unhealthy: the stations stay).
func TestAttentionTube(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	f.health = map[string]attention.Health{"personal": attention.HealthStore}
	body := getOK(t, s, "/later")
	var got []string
	for _, m := range stationRE.FindAllStringSubmatch(body, -1) {
		got = append(got, m[1])
	}
	if want := []string{"q", "1", "2", "3", "4", "5", "6", "7", "8"}; !slices.Equal(got, want) {
		t.Errorf("stations %q, want %q", got, want)
	}
	for _, want := range []string{
		`<span class="nm">Inbox</span></a><a href="/later" data-station="2" title="Later (2)" class="active" aria-current="page"><kbd>2</kbd><svg class="ico" aria-hidden="true" viewBox="0 0 14 14">`,
		`<span class="nm">Later</span><span class="cap" aria-hidden="true"></span></a>`,
		`<a href="/noise" data-station="3" title="Noise (3)"><kbd>3</kbd>`,
		`<span class="nm">Noise</span></a><a href="/starred" data-station="4" title="Starred (4)">`,
		`<span class="nm">All</span></a></span><span class="drop" aria-hidden="true"></span>`,
		`<main class="list" data-view="later">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("later page missing %s", want)
		}
	}
	// The hello says so, and says none with attention off everywhere.
	if _, h := s.subscribe(); h.Stations == nil || !*h.Stations {
		t.Errorf("hello stations %v", h.Stations)
	}
	f.on = map[string]bool{}
	if _, h := s.subscribe(); h.Stations == nil || *h.Stations {
		t.Errorf("hello stations with attention off %v", h.Stations)
	}
	f.on = map[string]bool{"personal": true}
	// A thread page carries the stations too.
	if th := getOK(t, s, "/t/personal/000000000000000f"); !strings.Contains(th, `href="/noise" data-station="3"`) {
		t.Error("thread page without the attention stations")
	}
}

func TestAttentionStatus(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	doc := s.statusSnapshot(true)
	// Kitchen's unread message is at later, so the bar counts it there,
	// though the list shows the thread at now.
	want := AttentionCounts{Now: 1, Today: 4 + 5, Later: 3, Never: 1}
	if doc.Attention == nil || *doc.Attention != want {
		t.Fatalf("attention %+v, want %+v", doc.Attention, want)
	}
	if !slices.Equal(doc.NowSenders, []string{"Quillmate"}) {
		t.Errorf("nowSenders %q", doc.NowSenders)
	}
	if doc.Unread != want.Now+want.Today+want.Later+want.Never {
		t.Errorf("unread %d doesn't add up", doc.Unread)
	}
	// Later's count is every thread at later, read or not, beside the
	// unread ones; nothing past the bound.
	if doc.LaterThreads == nil || *doc.LaterThreads != 2 || doc.LaterMore {
		t.Errorf("laterThreads %v, more %v", doc.LaterThreads, doc.LaterMore)
	}
	for _, a := range doc.Accounts {
		if (a.Attention != nil) != (a.Name == "personal") {
			t.Errorf("%s: attention %+v", a.Name, a.Attention)
		}
	}
	if p := doc.Accounts[0]; p.Attention == nil || *p.Attention != (AttentionCounts{Now: 1, Today: 4, Later: 3, Never: 1}) || p.Unread != 9 {
		t.Errorf("personal %+v, unread %d", p.Attention, p.Unread)
	}

	// Cached: the same revision and generation don't scan again.
	runs := s.scans.runs.Load()
	s.statusSnapshot(true)
	if s.scans.runs.Load() != runs {
		t.Errorf("an unchanged inbox was read again")
	}
	f.set("personal", "CAH7x2Lq-nosubject@mail.ortega.example", attention.Now)
	doc = s.statusSnapshot(true)
	if s.scans.runs.Load() == runs || doc.Attention.Now != 2 || !slices.Equal(doc.NowSenders, []string{"Quillmate", "Sam"}) {
		t.Errorf("after a verdict change: %+v, %q", doc.Attention, doc.NowSenders)
	}
	runs = s.scans.runs.Load()
	acct := s.byName["personal"]
	if err := acct.Tag(context.Background(), []string{"-unread"}, []string{"20260923151204.m4g1c@mail.quillmate.example"}); err != nil {
		t.Fatal(err)
	}
	doc = s.statusSnapshot(true)
	if s.scans.runs.Load() == runs || doc.Attention.Now != 1 || !slices.Equal(doc.NowSenders, []string{"Sam"}) {
		t.Errorf("after a tag write: %+v, %q", doc.Attention, doc.NowSenders)
	}

	// Off or unhealthy everywhere: no attention, as before.
	f.setHealth("personal", attention.HealthMail)
	b, _ := json.Marshal(s.statusSnapshot(true))
	if strings.Contains(string(b), "attention") || strings.Contains(string(b), "nowSenders") || strings.Contains(string(b), "later") {
		t.Errorf("unsorted, but %s", b)
	}
}

// Each account's caches are its own: a verdict written on one doesn't
// rescan the other.
func TestAttentionScanPerAccount(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	f.on["work"] = true
	var mu sync.Mutex
	scanned := map[string]int{}
	s.scans.afterRead = func(k scanKey) { mu.Lock(); scanned[k.account]++; mu.Unlock() }
	s.statusSnapshot(true)
	rows(t, s, "/")
	if scanned["personal"] != 2 || scanned["work"] != 2 {
		t.Fatalf("first: %v", scanned)
	}
	f.set("personal", "CAH7x2Lq-nosubject@mail.ortega.example", attention.Now)
	s.statusSnapshot(true)
	rows(t, s, "/")
	if scanned["personal"] != 4 || scanned["work"] != 2 {
		t.Errorf("a write on personal: %v", scanned)
	}
}

// A scan ends when mail arrives between its chunks: with A B C read of
// A B C D and X arriving at the front, the next chunk repeats C, and the
// offset reaches the bound with fewer threads than it. The scan stops
// there, never asks for a limit of none, and the revision check reads it
// again, X included.
func TestAttentionScanEnds(t *testing.T) {
	t.Parallel()
	s, _ := attnFixture(t)
	s.scans.bound, s.scans.chunk, s.scans.timeout = 4, 3, 5*time.Second
	dir := t.TempDir()
	line := func(name string, ts int) string {
		return fmt.Sprintf(`{"thread":"00000000000000%s%s","timestamp":%d,"date_relative":"","matched":1,"total":1,"authors":"%s","subject":"%s","query":["id:\"%s@x\"",null],"tags":["inbox"]}`,
			name, name, ts, name, name, name)
	}
	before := []string{line("a", 400), line("b", 300), line("c", 200), line("d", 100)}
	for name, ls := range map[string][]string{"before": before, "after": append([]string{line("e", 500)}, before...)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(ls, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runs := notmuchScript(t, `D='`+dir+`'
printf '%s\n' "$*" >> "$LOG"
case "$1" in
count) if [ -e "$D/arrived" ]; then printf '0\tu\t2\n'; else printf '0\tu\t1\n'; fi; exit 0;;
search) ;;
*) exit 1;;
esac
n=$(cat "$D/searches" 2>/dev/null || echo 0); n=$((n+1)); echo "$n" > "$D/searches"
[ "$n" -eq 2 ] && touch "$D/arrived"
list="$D/before"; [ -e "$D/arrived" ] && list="$D/after"
off=0; lim=0
for a; do case "$a" in --offset=*) off=${a#--offset=};; --limit=*) lim=${a#--limit=};; esac; done
if [ "$lim" -gt 0 ]; then rows=$(tail -n +$((off+1)) "$list" | head -n "$lim"); else rows=$(tail -n +$((off+1)) "$list"); fi
printf '[%s]\n' "$(printf '%s\n' "$rows" | paste -sd, -)"
`, s)
	a := s.byName["personal"]
	v, stable, err := s.scan(context.Background(), a, scanInbox)
	got := runs()
	if err != nil || !stable {
		t.Fatalf("%v, stable %v, %d runs", err, stable, len(got))
	}
	t.Logf("%d notmuch runs", len(got))
	if len(got) > 10 {
		t.Fatalf("%d notmuch runs: %q", len(got), got[:10])
	}
	for _, r := range got {
		if strings.Contains(r, "--limit=0") || strings.HasPrefix(r, "search") && !strings.Contains(r, "--limit=") {
			t.Errorf("a search with no limit: %s", r)
		}
	}
	in := v.(*inboxSnap)
	var subjects []string
	for _, th := range in.threads {
		subjects = append(subjects, th.Subject)
	}
	if !slices.Equal(subjects, []string{"e", "a", "b", "c"}) || in.cut != 200 {
		t.Errorf("read %q, cut %d", subjects, in.cut)
	}
}

// A scan the mail or the verdicts move under is done again, so what's
// published is one moment's: the four add up to the unread beside them. A
// scan that never holds still publishes no attention at all, and an inbox
// snapshot that never holds still no laterThreads. Each status write
// reads the unread tally and, beside it, the inbox snapshot (Later's
// count), one scan each when nothing moves.
func TestAttentionScanMoves(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	acct := s.byName["personal"]
	moves := []func(){
		func() { f.set("personal", "20260923151204.m4g1c@mail.quillmate.example", attention.Never) },
		func() {
			if err := acct.Tag(context.Background(), []string{"-unread"}, []string{"CAH7x2Lq-nosubject@mail.ortega.example"}); err != nil {
				t.Error(err)
			}
		},
	}
	var mu sync.Mutex
	scanned := map[scanKind]int{}
	// The tally's reads move the mail; the inbox's, beside them, may see
	// a move or not, and ends still all the same.
	s.scans.afterRead = func(k scanKey) {
		mu.Lock()
		defer mu.Unlock()
		scanned[k.kind]++
		if k.kind == scanUnread && len(moves) > 0 {
			moves[0]()
			moves = moves[1:]
		}
	}
	doc := s.statusSnapshot(true)
	settle(t, s)
	mu.Lock()
	if scanned[scanUnread] != 3 || scanned[scanInbox] < 1 || scanned[scanInbox] > 3 {
		t.Errorf("scans %v, want 3 of the tally and 1 to 3 of the inbox", scanned)
	}
	mu.Unlock()
	if doc.LaterThreads == nil {
		t.Error("no laterThreads after the moves")
	}
	p := doc.Accounts[0]
	if doc.Attention == nil || p.Attention == nil || p.Attention.Now != 0 || p.Attention.Never != 2 {
		t.Fatalf("after the moves: %+v %+v", doc.Attention, p.Attention)
	}
	if c := *p.Attention; c.Now+c.Today+c.Later+c.Never != p.Unread || p.Unread != 8 {
		t.Errorf("personal %+v doesn't add up to %d", c, p.Unread)
	}
	// Nothing moving: one of each, then none.
	f.set("personal", "maya40-invite-8d2f@example.net", attention.Later)
	clear(scanned)
	s.statusSnapshot(true)
	s.statusSnapshot(true)
	if mu.Lock(); scanned[scanUnread] != 1 || scanned[scanInbox] != 1 {
		t.Errorf("still: scans %v", scanned)
	}
	mu.Unlock()
	// Moving every time: snapTries scans each, then no attention and no
	// laterThreads; unread is counted all the same.
	f.set("personal", "maya40-invite-8d2f@example.net", attention.Later)
	i := 0
	s.scans.afterRead = func(scanKey) {
		mu.Lock()
		defer mu.Unlock()
		i++
		f.set("personal", "maya40-invite-8d2f@example.net", []attention.Level{attention.Now, attention.Later}[i%2])
	}
	doc = s.statusSnapshot(true)
	settle(t, s)
	if mu.Lock(); i != 2*snapTries || doc.Attention != nil || doc.NowSenders != nil || doc.Accounts[0].Attention != nil || doc.Accounts[0].Unread != 8 || doc.LaterThreads != nil {
		t.Errorf("unsettled (%d scans): %+v %q %+v", i, doc.Attention, doc.NowSenders, doc.Accounts[0])
	}
	mu.Unlock()
}

// settle waits for every scan in flight to end.
func settle(t *testing.T, s *Server) {
	t.Helper()
	s.scans.mu.Lock()
	flying := slices.Collect(maps.Values(s.scans.flying))
	s.scans.mu.Unlock()
	for _, f := range flying {
		select {
		case <-f.done:
		case <-time.After(time.Minute):
			t.Fatal("a scan never ended")
		}
	}
}

// A tally that misses the rewrite's deadline leaves attention out, so the
// bar reads unread alone rather than every thread at today; an inbox
// snapshot that misses it leaves laterThreads out, and holds nothing else
// back. The scans go on, and the next rewrite has them.
//
// The scans are held between their notmuch runs, so the clock moves; the
// reads that aren't held take none of the deadline, being children.
func TestAttentionTallyLate(t *testing.T) {
	t.Parallel()
	testmem.Bubble(t, func(t *testing.T) {
		s, f := attnFixture(t)
		release := make(chan struct{})
		free := sync.OnceFunc(func() { close(release) })
		defer free()
		s.scans.afterRead = func(scanKey) { <-release }
		start := time.Now()
		doc := s.statusSnapshot(true)
		// Both scans began with the rewrite, so the inbox's deadline passes
		// with the tally's, and leaves no grace to wait out.
		if took := time.Since(start); took != statusReadTimeout {
			t.Errorf("the rewrite took %v with its tally held, want %v", took, statusReadTimeout)
		}
		free()
		if doc.Attention != nil || doc.NowSenders != nil || doc.Accounts[0].Attention != nil || doc.Unread != 14 || doc.Accounts[0].Unread != 9 || doc.LaterThreads != nil || doc.LaterMore {
			t.Fatalf("late: %+v %q %+v %v", doc.Attention, doc.NowSenders, doc.Accounts[0], doc.LaterThreads)
		}
		settle(t, s) // the flight, released, finishes on its own
		if doc = s.statusSnapshot(true); doc.Attention == nil || doc.Attention.Now != 1 || doc.LaterThreads == nil || *doc.LaterThreads != 2 {
			t.Errorf("after: %+v %v", doc.Attention, doc.LaterThreads)
		}

		// The inbox alone late: the unread counts are published as ever.
		stalled := make(chan struct{})
		unstall := sync.OnceFunc(func() { close(stalled) })
		defer unstall()
		s.scans.afterRead = func(k scanKey) {
			if k.kind == scanInbox {
				<-stalled
			}
		}
		f.set("personal", "CAH7x2Lq-nosubject@mail.ortega.example", attention.Now)
		start = time.Now()
		if doc = s.statusSnapshot(true); doc.Attention == nil || doc.Attention.Now != 2 || doc.NowSenders == nil || doc.LaterThreads != nil {
			t.Errorf("the inbox late: %+v %q %v", doc.Attention, doc.NowSenders, doc.LaterThreads)
		}
		if took := time.Since(start); took != laterGrace {
			t.Errorf("the rewrite took %v with its inbox held, want %v", took, laterGrace)
		}
		unstall()
		synctest.Wait()
		select {
		case <-s.statusTags:
		default:
			t.Error("the late count asked for no rewrite")
		}
	})
}

// Later's count never holds the unread counts back: each sorted
// account's inbox is read beside the rest of the rewrite, which waits for
// it laterGrace once it has everything else, all the accounts' together,
// never a scan's deadline per account. A count that lands after asks for
// another rewrite, which has it.
func TestAttentionLaterGrace(t *testing.T) {
	t.Parallel()
	testmem.Bubble(t, func(t *testing.T) {
		s, f := attnFixture(t)
		f.on["work"] = true
		release := make(chan struct{})
		free := sync.OnceFunc(func() { close(release) })
		defer free()
		s.scans.afterRead = func(k scanKey) {
			if k.kind == scanInbox {
				<-release
			}
		}
		asked := func() bool {
			synctest.Wait()
			select {
			case <-s.statusTags:
				return true
			default:
				return false
			}
		}
		start := time.Now()
		doc := s.statusSnapshot(true)
		if took := time.Since(start); took != laterGrace {
			t.Errorf("the rewrite took %v with both inboxes stalled; the grace is %v", took, laterGrace)
		}
		if doc.Attention == nil || doc.Attention.Now != 1 || doc.Accounts[0].Attention == nil || doc.Accounts[1].Attention == nil || doc.LaterThreads != nil || doc.LaterMore {
			t.Fatalf("stalled: %+v %+v %v", doc.Attention, doc.Accounts, doc.LaterThreads)
		}
		if asked() {
			t.Fatal("a rewrite asked for before any count landed")
		}
		free()
		if !asked() {
			t.Fatal("the counts landed and asked for no rewrite")
		}
		if doc = s.statusSnapshot(true); doc.LaterThreads == nil || *doc.LaterThreads != 2 || doc.LaterMore {
			t.Errorf("the next rewrite: %v %v", doc.LaterThreads, doc.LaterMore)
		}
		// Landed in time, nothing more is asked for, its inbox read
		// beforehand.
		s, _ = attnFixture(t)
		if _, stable, err := s.scan(t.Context(), s.byName["personal"], scanInbox); err != nil || !stable {
			t.Fatalf("the inbox: %v, %v", stable, err)
		}
		if doc = s.statusSnapshot(true); doc.LaterThreads == nil || *doc.LaterThreads != 2 {
			t.Errorf("in time: %v", doc.LaterThreads)
		}
		if asked() {
			t.Error("a count in time asked for another rewrite")
		}
	})
}

// A request that joins a flight gets a result of its own moment or none:
// a flight that held still at the generation before the request's (a
// correction written as the flight checked) is asked again, never handed
// back as current.
func TestAttentionScanJoinedLate(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	a := s.byName["personal"]
	hook := &snapHook{levelAttention: f}
	s.Attention = hook
	joined := make(chan struct{})
	s.scans.joined = func(scanKey) { close(joined) }
	type res struct {
		in     *inboxSnap
		stable bool
		err    error
	}
	late := make(chan res, 1)
	// The flight's check reads the verdicts' generation; right after,
	// a correction moves Dental out of Later, and a request asks.
	correct := func() {
		f.set("personal", "appt-88421-invite@brightsmile.example", attention.Today)
		go func() {
			v, stable, err := s.scan(context.Background(), a, scanInbox)
			in, _ := v.(*inboxSnap)
			late <- res{in, stable, err}
		}()
		<-joined
	}
	var arm sync.Once
	s.scans.afterRead = func(scanKey) { arm.Do(func() { hook.once.Store(&correct) }) }
	v, stable, err := s.scan(context.Background(), a, scanInbox)
	if first := v.(*inboxSnap); err != nil || !stable || first.later != 2 {
		t.Fatalf("the first: %v %v %d", err, stable, first.later)
	}
	r := <-late
	if r.err != nil || !r.stable || r.in.later != 1 {
		t.Errorf("the request after the correction: %v, stable %v, later %d, want 1", r.err, r.stable, r.in.later)
	}
	if n := s.scans.runs.Load(); n != 2 {
		t.Errorf("%d scans", n)
	}
}

// snapHook is levelAttention whose next Snapshot, once armed, runs a func
// after reading the verdicts and before handing them back.
type snapHook struct {
	*levelAttention
	once atomic.Pointer[func()]
}

func (h *snapHook) Snapshot(a string) attention.Snapshot {
	snap := h.levelAttention.Snapshot(a)
	if f := h.once.Swap(nil); f != nil {
		(*f)()
	}
	return snap
}

// An inbox cut at the bound is cut whatever the date of its oldest thread
// kept: one with none (a timestamp of 0) still says more, in Later's
// count and the snapshot's fold.
func TestAttentionBoundUndated(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	s.scans.bound, s.scans.chunk = 4, 3
	dir := t.TempDir()
	var lines []string
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		lines = append(lines, fmt.Sprintf(`{"thread":"00000000000000%s%s","timestamp":0,"date_relative":"","matched":1,"total":1,"authors":"%s","subject":"%s","query":["id:\"%s@x\"",null],"tags":["inbox"]}`,
			name, name, name, name, name))
	}
	if err := os.WriteFile(filepath.Join(dir, "list"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	notmuchScript(t, `case "$1" in
count) printf '0\tu\t1\n'; exit 0;;
search) ;;
*) exit 1;;
esac
off=0; lim=0
for a; do case "$a" in --offset=*) off=${a#--offset=};; --limit=*) lim=${a#--limit=};; esac; done
rows=$(tail -n +$((off+1)) '`+filepath.Join(dir, "list")+`' | head -n "$lim")
printf '[%s]\n' "$(printf '%s\n' "$rows" | paste -sd, -)"
`, s)
	f.set("personal", "b@x", attention.Later)
	a := s.byName["personal"]
	v, stable, err := s.scan(context.Background(), a, scanInbox)
	if err != nil || !stable {
		t.Fatalf("%v, stable %v", err, stable)
	}
	if in := v.(*inboxSnap); !in.over || in.cut != 0 || len(in.threads) != 4 || in.later != 1 {
		t.Fatalf("over %v, cut %d, %d threads, later %d", in.over, in.cut, len(in.threads), in.later)
	}
	tally := s.tallyLater(a)
	if !tally.wait(nil) || tally.n != 1 || !tally.more {
		t.Errorf("Later's count %d, more %v", tally.n, tally.more)
	}
	fold := s.fold(map[string]*inboxSnap{"personal": v.(*inboxSnap)}, nil)
	if len(fold) != 1 || fold[0].View != "later" || fold[0].Count != "1" || !fold[0].More {
		t.Errorf("fold %+v", fold)
	}
}

// Requests at once share one scan; one leaving doesn't cancel it.
func TestAttentionScanShared(t *testing.T) {
	t.Parallel()
	s, _ := attnFixture(t)
	release := make(chan struct{})
	s.scans.afterRead = func(scanKey) { <-release }
	a := s.byName["personal"]
	ctx, cancel := context.WithCancel(context.Background())
	left := make(chan error, 1)
	go func() { _, _, err := s.scan(ctx, a, scanInbox); left <- err }()
	type res struct {
		v      any
		stable bool
	}
	done := make(chan res, 4)
	for range 4 {
		go func() { v, st, _ := s.scan(context.Background(), a, scanInbox); done <- res{v, st} }()
	}
	time.Sleep(100 * time.Millisecond)
	cancel()
	if err := <-left; err == nil {
		t.Error("a waiter that left got an answer")
	}
	close(release)
	var first any
	for range 4 {
		r := <-done
		if !r.stable || (first != nil && r.v != first) {
			t.Error("waiters didn't share one stable scan")
		}
		first = r.v
	}
	if n := s.scans.runs.Load(); n != 1 {
		t.Errorf("%d scans", n)
	}
}

// A change of an account's effective sorting reaches every page: its
// account line, every list, the bar. So does a pass that changed verdicts.
func TestAttentionEvents(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	s.Syncer = &fakeSyncer{pushes: map[string]int{}}
	c := s.Hub.Subscribe()
	drain := func() bool {
		select {
		case <-s.statusNow:
			return true
		default:
			return false
		}
	}
	drain()
	gen := s.view.gen
	f.setHealth("personal", attention.HealthMail)
	s.AttentionHealth("personal")
	if !strings.Contains(string(nextEvent(t, c, "account")), `"attention":{"mode":"rules","health":"mail-unreadable"}`) {
		t.Error("account event without the health")
	}
	nextEvent(t, c, "view")
	if s.view.gen != gen+1 || !drain() {
		t.Errorf("health: gen %d → %d, status", gen, s.view.gen)
	}
	s.AttentionChanged("personal")
	nextEvent(t, c, "view")
	if s.view.gen != gen+2 || !drain() {
		t.Errorf("change: gen %d → %d", gen, s.view.gen)
	}
}

func TestAttentionAccountView(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	f.model = map[string]string{"personal": "claude"}
	if v := s.attentionView("personal"); v == nil || v.Mode != "claude" || v.Health != "" || v.Model != nil || v.Notes == nil || *v.Notes != (NotesView{}) {
		t.Errorf("personal %+v", v)
	}
	if v := s.attentionView("work"); v != nil {
		t.Errorf("work (off) %+v", v)
	}
	f.model = map[string]string{"personal": "something-new"}
	f.health = map[string]attention.Health{"personal": attention.HealthFull}
	if v := s.attentionView("personal"); v == nil || *v != (AttentionView{Mode: "rules", Health: "store-full"}) {
		t.Errorf("personal %+v", v)
	}
	// The page's data-accounts carries it (a fake syncer gives views).
	s.Syncer = &fakeSyncer{pushes: map[string]int{}}
	body := html.UnescapeString(getOK(t, s, "/"))
	if !strings.Contains(body, `"attention":{"mode":"rules","health":"store-full"}`) {
		t.Errorf("data-accounts without attention")
	}
}

// modelAttention is levelAttention with a model status.
type modelAttention struct {
	*levelAttention
	status attention.ModelStatus
	notes  attention.Notes
}

func (m modelAttention) ModelStatus(string) attention.ModelStatus { return m.status }
func (m modelAttention) Notes(string) attention.Notes             { return m.notes }

// The model's state reaches the view only as enums, and only with a model.
func TestAttentionModelView(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	f.model = map[string]string{"personal": "exec"}
	for _, c := range []struct {
		st   attention.ModelStatus
		want *ModelView
	}{
		{attention.ModelStatus{State: attention.ModelOK}, nil},
		{attention.ModelStatus{State: attention.ModelWaiting, Reason: model.CodeTimeout}, &ModelView{"waiting", "timeout"}},
		{attention.ModelStatus{State: attention.ModelCapped}, &ModelView{"capped", ""}},
		{attention.ModelStatus{State: attention.ModelDisabled, Reason: model.CodeAPIKey}, &ModelView{"disabled", "api-key"}},
	} {
		s.Attention = modelAttention{f, c.st, attention.Notes{}}
		v := s.attentionView("personal")
		if v == nil || v.Mode != "exec" || (v.Model == nil) != (c.want == nil) || (c.want != nil && *v.Model != *c.want) {
			t.Errorf("%+v: %+v", c.st, v)
		}
	}
	// The notes: whether they're used, or the code that refused them;
	// with a model only.
	for _, c := range []struct {
		n    attention.Notes
		want NotesView
		json string
	}{
		{attention.Notes{}, NotesView{}, `"notes":{"used":false}`},
		{attention.Notes{Used: true}, NotesView{Used: true}, `"notes":{"used":true}`},
		{attention.Notes{Reason: model.NotesWritable}, NotesView{Reason: "writable"}, `"notes":{"used":false,"reason":"writable"}`},
	} {
		s.Attention = modelAttention{f, attention.ModelStatus{State: attention.ModelOK}, c.n}
		v := s.attentionView("personal")
		b, _ := json.Marshal(v)
		if v == nil || v.Notes == nil || *v.Notes != c.want || !strings.Contains(string(b), c.json) {
			t.Errorf("%+v: %s", c.n, b)
		}
	}
	f.model = map[string]string{}
	s.Attention = modelAttention{f, attention.ModelStatus{State: attention.ModelDisabled, Reason: model.CodeNoBinary}, attention.Notes{Used: true}}
	if v := s.attentionView("personal"); v == nil || v.Model != nil || v.Notes != nil {
		t.Errorf("rules alone: %+v", v)
	}
}

// The real engine: the user's verdicts place threads, and the account's
// generation moves with them. Its health reaching and leaving ok reaches
// the pages through OnHealth, with no verdict changed.
func TestAttentionRealEngine(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	s := serverFor(t, env.Accounts)
	p := s.byName["personal"]
	dir := attention.Dir(t.TempDir())
	e := attention.New(attention.Options{Dir: dir, OnHealth: s.AttentionHealth, OnChange: s.AttentionChanged,
		Accounts: []attention.Account{{Name: "personal", Maildir: p.Maildir, Mail: p}}})
	defer e.Close()
	s.Attention = e
	gen := e.Snapshot("personal").Gen
	if _, err := e.SetUser("personal", []string{"maya40-invite-8d2f@example.net"}, attention.Never); err != nil {
		t.Fatal(err)
	}
	if e.Snapshot("personal").Gen == gen {
		t.Error("a verdict didn't move the generation")
	}
	if got := keys(rows(t, s, "/noise")); !slices.Equal(got, []string{"personal: 🎉 You're invited: Maya turns 40"}) {
		t.Errorf("noise %q", got)
	}
	if slices.Contains(keys(rows(t, s, "/")), "personal: 🎉 You're invited: Maya turns 40") {
		t.Error("maya still in the inbox")
	}
	if got := rows(t, s, "/later"); len(got) != 0 {
		t.Errorf("later %q", keys(got))
	}
	doc := s.statusSnapshot(true)
	if doc.Attention == nil || doc.Attention.Never != 1 || doc.Accounts[1].Attention != nil {
		t.Errorf("status %+v", doc.Attention)
	}
	// The verdict file going unwritable (its directory read-only) unsorts
	// the account: Maya is back in Inbox, and a view event says so.
	c := s.Hub.Subscribe()
	before := s.view.gen
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if _, err := e.SetUser("personal", []string{"maya40-invite-8d2f@example.net"}, attention.Later); err == nil {
		t.Fatal("a write into a read-only directory")
	}
	nextEvent(t, c, "view")
	if s.view.gen == before || !slices.Contains(keys(rows(t, s, "/")), "personal: 🎉 You're invited: Maya turns 40") {
		t.Error("unwritable, but the inbox is still sorted")
	}
	os.Chmod(dir, 0o700)
	before = s.view.gen
	if _, err := e.SetUser("personal", []string{"maya40-invite-8d2f@example.net"}, attention.Never); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, c, "view")
	if s.view.gen == before || slices.Contains(keys(rows(t, s, "/")), "personal: 🎉 You're invited: Maya turns 40") {
		t.Error("written again, but the inbox isn't sorted")
	}
}

// Everything that mirrors the tube agrees with navViews: tube.js PATHS
// and STATIONS, app.js VIEWS, triage.js LIST_PATHS, and the route table.
func TestTubeMirrors(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		b, err := fs.ReadFile(assets.Static, "static/"+name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	tube, app, triage := read("tube.js"), read("app.js"), read("triage.js")
	line := func(src, prefix string) string {
		i := strings.Index(src, prefix)
		if i < 0 {
			t.Fatalf("no %s", prefix)
		}
		return src[i : i+strings.IndexByte(src[i:], '\n')]
	}
	paths, views, lists := line(tube, "var PATHS = "), line(app, "var VIEWS = "), line(triage, "var LIST_PATHS = ")
	stations := []string{"q"}
	for _, l := range navViews {
		if !strings.Contains(paths, "'"+l.Href+"': '"+l.Key+"'") || !strings.Contains(views, l.Key+": '"+l.Href+"'") ||
			!strings.Contains(lists, "'"+l.Href+"': true") {
			t.Errorf("%s (%s) missing from a mirror", l.Href, l.Key)
		}
		if !slices.ContainsFunc(Routes, func(rt Route) bool { return rt.Pattern == l.Href || l.Href == "/" && rt.Pattern == "/{$}" }) {
			t.Errorf("%s has no route", l.Href)
		}
		stations = append(stations, l.Key)
	}
	want := "var STATIONS = ['" + strings.Join(stations, "', '") + "'];"
	if got := line(tube, "var STATIONS = "); strings.TrimSpace(got) != want {
		t.Errorf("STATIONS %s, want %s", got, want)
	}
	if n := strings.Count(paths, ": '"); n != len(navViews) {
		t.Errorf("tube.js PATHS has %d entries", n)
	}
	// Every key goes to its view from anywhere (a list, a thread, compose):
	// the global map and ANYWHERE bind each, and only Later and Noise wait
	// for their station.
	global, anywhere, attn := line(app, "      1: goView, "), line(app, "var ANYWHERE = "), line(app, "var ATTN_VIEWS = ")
	for _, l := range navViews {
		if !strings.Contains(global, l.Key+": goView,") || !strings.Contains(anywhere, l.Key+": true,") {
			t.Errorf("key %s isn't bound everywhere", l.Key)
		}
		if strings.Contains(attn, "'"+l.Href+"': true") != l.Attn {
			t.Errorf("ATTN_VIEWS and navViews disagree on %s", l.Href)
		}
	}
	if n := strings.Count(global, ": goView"); n != len(navViews) {
		t.Errorf("%d keys go to a view", n)
	}
}

// The help overlay's Views are the tube's, in its order: each row a key
// and its station's name first.
func TestHelpViews(t *testing.T) {
	t.Parallel()
	b, err := fs.ReadFile(assets.Static, "static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "    ['Views', [\n")
	if i < 0 {
		t.Fatal("no Views in HELP")
	}
	block := src[i : i+strings.Index(src[i:], "    ]],")]
	rows := regexp.MustCompile(`\['([^']*)', '([^']*)'\],`).FindAllStringSubmatch(block, -1)
	if len(rows) != len(navViews) {
		t.Fatalf("%d views in HELP, %d in navViews", len(rows), len(navViews))
	}
	for i, l := range navViews {
		if rows[i][1] != l.Key || !strings.HasPrefix(rows[i][2], l.Name) {
			t.Errorf("HELP row %d is %s %q, the tube's %s %s", i, rows[i][1], rows[i][2], l.Key, l.Name)
		}
	}
}
