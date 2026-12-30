package web

import (
	"context"
	"fmt"
	"html"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/testmail"
)

// The inbox in sections (docs/inbox.md, 2).

var (
	secRE  = regexp.MustCompile(`<li class="sec" data-sec="(now|today)"><svg class="ico" aria-hidden="true" viewBox="0 0 14 14"><g [^>]*>.*?</g></svg>(Now|Today)</li>`)
	mainRE = regexp.MustCompile(`(?s)<main class="list".*</main>`)
)

// items is a list page's <li>s in order: "now" and "today" for a section's
// header, a row's key otherwise.
func items(t *testing.T, body string) []string {
	t.Helper()
	type at struct {
		i int
		k string
	}
	var out []at
	for _, m := range secRE.FindAllStringSubmatchIndex(body, -1) {
		k := body[m[2]:m[3]]
		if name := body[m[4]:m[5]]; strings.ToLower(name) != k {
			t.Errorf("header %s named %s", k, name)
		}
		out = append(out, at{m[0], k})
	}
	for _, m := range rowRE.FindAllStringSubmatchIndex(body, -1) {
		sub := subjectRE.FindStringSubmatch(body[m[22]:m[23]])
		out = append(out, at{m[0], body[m[4]:m[5]] + ": " + html.UnescapeString(sub[1])})
	}
	if n := strings.Count(body, "<li class="); n != len(out) {
		t.Fatalf("%d <li>s, %d read", n, len(out))
	}
	slices.SortFunc(out, func(a, b at) int { return a.i - b.i })
	var keys []string
	for _, x := range out {
		keys = append(keys, x.k)
	}
	return keys
}

// Inbox is Now, then Today, each newest first, each under its header; a
// header is an <li> that isn't a row, on a page that has rows of its
// section, and the rows are as they were.
func TestInboxSections(t *testing.T) {
	t.Parallel()
	s, _ := attnFixture(t)
	body := getOK(t, s, "/")
	want := append(append(append([]string{"now"}, nowOrder...), "today"), attnInbox()[len(nowOrder):]...)
	if got := items(t, body); !slices.Equal(got, want) {
		t.Errorf("inbox:\n got %q\nwant %q", got, want)
	}
	if !strings.Contains(body, `<main class="list" data-view="inbox" data-sections>`) {
		t.Error("a sectioned inbox doesn't say so")
	}
	// Later and Noise are one list each: no headers, no fold.
	for _, p := range []string{"/later", "/noise"} {
		b := getOK(t, s, p)
		if strings.Contains(b, `class="sec"`) || strings.Contains(b, "data-sections") || strings.Contains(b, `class="fold"`) {
			t.Errorf("%s has sections", p)
		}
	}
	// Paged: a header only over its own rows on the page, and the first
	// page's first row is the first now thread.
	s.PerPage = 3
	pages := [][]string{}
	listPages(t, s, "/", func(target, b string) { pages = append(pages, items(t, b)) })
	if !slices.Equal(pages[0], []string{"now", nowOrder[0], nowOrder[1], "today", attnInbox()[2]}) {
		t.Errorf("page 1: %q", pages[0])
	}
	for i, p := range pages[1:] {
		if p[0] != "today" || slices.Contains(p, "now") || slices.Index(p[1:], "today") >= 0 {
			t.Errorf("page %d: %q", i+2, p)
		}
	}
}

// The order is applied before each account's prefix: a now thread older
// than every today thread on the first page is still on it. Taken by time
// alone, personal's first two would be Quillmate and a today thread, and
// Kitchen (July) would wait for a later page.
func TestInboxNowBeforePrefix(t *testing.T) {
	t.Parallel()
	s, _ := attnFixture(t)
	s.PerPage = 2
	if got := keys(rows(t, s, "/")); !slices.Equal(got, nowOrder) {
		t.Errorf("first page %q, want %q", got, nowOrder)
	}
	s.PerPage = 1
	if got := keys(rows(t, s, "/?page=1")); !slices.Equal(got, nowOrder[1:]) {
		t.Errorf("second page of one %q", got)
	}
}

// With no account sorted (here one is on but unhealthy) Inbox is the
// plain list: the markup attention off renders, with no headers, no fold
// and no data-sections. That this is the markup from before sections is
// testdata/hostile/app-list.html's to say: a plain list as the template
// renders it, checked in before them and still current
// (TestHarnessThreadPage).
func TestInboxPlainUnchanged(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	s.Attention = nil
	plain := mainRE.FindString(getOK(t, s, "/"))
	if plain == "" {
		t.Fatal("no list")
	}
	s.Attention = f
	f.setHealth("personal", attention.HealthStore)
	if got := mainRE.FindString(getOK(t, s, "/")); got != plain {
		t.Errorf("an unsorted inbox changed:\n%s\nvs\n%s", got, plain)
	}
	for _, page := range []string{"/?page=10001", "/?page=1"} {
		s.Attention = nil
		before := mainRE.FindString(getOK(t, s, page))
		s.Attention = f
		if got := mainRE.FindString(getOK(t, s, page)); got != before {
			t.Errorf("%s changed:\n%s\nvs\n%s", page, got, before)
		}
	}
}

// Paging a sectioned Inbox, one account sorted and one not, at every page
// size, reads every thread exactly once, in the order of the whole list,
// and only the sorted account's rows carry data-attn.
func TestInboxPagingMixed(t *testing.T) {
	t.Parallel()
	s, _ := attnFixture(t)
	s.scans.chunk = 1
	want := attnInbox()
	for per := 1; per <= len(want)+1; per++ {
		s.PerPage = per
		var got []listRow
		listPages(t, s, "/", func(target, body string) {
			if !strings.Contains(body, "data-sections") {
				t.Errorf("per %d, %s: not sectioned", per, target)
			}
			got = append(got, rows(t, s, target)...)
		})
		if k := keys(got); !slices.Equal(k, want) {
			t.Errorf("per %d paged:\n got %q\nwant %q", per, k, want)
		}
		seen := map[string]bool{}
		for _, r := range got {
			id := r.Account + "/" + r.Thread
			if seen[id] {
				t.Errorf("per %d: %s twice", per, id)
			}
			seen[id] = true
			if (r.Attn != "") != (r.Account == "personal") {
				t.Errorf("per %d: %s data-attn %q", per, id, r.Attn)
			}
		}
	}
}

// The fold is the snapshot's alone since docs/inbox.md 6: Later and Noise,
// each with its name, the first authors of its newest three threads and
// every thread it holds, read or not. No page draws it, desk or phone.
func TestInboxFold(t *testing.T) {
	t.Parallel()
	s, f := attnFixture(t)
	fold := func() []foldRow { return s.listData(context.Background(), "inbox", inboxQuery, 0).fold }
	want := []foldRow{
		{View: "later", Name: "Later", Href: "/later", Authors: "Bright Smile Dental, Maya Chen", Count: "2", Unread: true},
		{View: "noise", Name: "Noise", Href: "/noise", Authors: "The Weekend Reader, Dana Whitfield", Count: "2", Unread: true},
	}
	if got := fold(); !slices.Equal(got, want) {
		t.Errorf("fold %+v, want %+v", got, want)
	}
	body := getOK(t, s, "/")
	h := s.PhoneHandler(pairedPhone())
	phone := phoneGet(h, "/").Body.String()
	for name, b := range map[string]string{"desk": body, "phone": phone} {
		if strings.Contains(b, `class="fold"`) || strings.Contains(b, "data-fold") || !strings.Contains(b, "data-sections") {
			t.Errorf("%s: the page draws a fold, or has no sections", name)
		}
	}
	if !slices.Equal(secRE.FindAllString(phone, -1), secRE.FindAllString(body, -1)) {
		t.Error("the phone's headers differ from the desk's")
	}

	// Read or not: a pile is every thread in it.
	acct := s.Accounts[0]
	if err := acct.Tag(context.Background(), []string{"-unread"}, []string{"appt-88421-invite@brightsmile.example", "maya40-invite-8d2f@example.net"}); err != nil {
		t.Fatal(err)
	}
	want[0].Unread = false
	if got := fold(); !slices.Equal(got, want) {
		t.Errorf("read threads left the fold, or are unread in it: %+v", got)
	}

	// A list with nothing has no entry; with neither, the fold is empty.
	for id, l := range f.levels {
		if l == attention.Never {
			f.set("personal", id, attention.Later)
		}
	}
	if got := fold(); len(got) != 1 || got[0].View != "later" || got[0].Authors != "The Weekend Reader, Bright Smile Dental, Dana Whitfield" || got[0].Count != "4" {
		t.Errorf("noise empty: %+v", got)
	}
	for id := range f.levels {
		f.set("personal", id, attention.Today)
	}
	if got := fold(); len(got) != 0 {
		t.Errorf("an empty Later and Noise: %+v", got)
	}
	if b := getOK(t, s, "/"); !strings.Contains(b, "data-sections") {
		t.Error("no sections")
	}
}

// An empty Inbox over full Later: the page is the empty mark alone, and
// Later's count is in the tube once a status says it, every thread.
func TestInboxFoldEmpty(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	s := serverFor(t, env.Accounts[:1])
	f := &levelAttention{on: map[string]bool{"personal": true}, levels: map[string]attention.Level{}}
	ts, err := s.Accounts[0].Search(context.Background(), "tag:inbox", notmuch.SearchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	for _, th := range ts {
		for _, id := range matchedIDs(th.Query[0]) {
			f.levels[id] = attention.Later
		}
	}
	s.Attention = f
	body := getOK(t, s, "/")
	if rs := rows(t, s, "/"); len(rs) != 0 || strings.Contains(body, `class="sec"`) {
		t.Errorf("rows on an empty inbox: %q", keys(rs))
	}
	if fold := s.listData(context.Background(), "inbox", inboxQuery, 0).fold; len(fold) != 1 || fold[0].View != "later" || fold[0].Count != commas(len(ts)) {
		t.Errorf("fold on an empty inbox: %+v", fold)
	}
	if !strings.Contains(body, `class="empty-mark"`) || strings.Contains(body, `class="fold"`) || strings.Contains(body, `class="ct"`) {
		t.Error("no empty mark, or a fold, or a count before any status")
	}
	s.writeStatus(filepath.Join(t.TempDir(), "status.json"), true)
	want := fmt.Sprintf(`<span class="nm">Later</span><span class="ct"><span class="sr-only">, threads </span>%d</span></a>`, len(ts))
	if b := getOK(t, s, "/"); !strings.Contains(b, want) {
		t.Errorf("the tube has no Later count of %d", len(ts))
	}
}

// Past the snapshot's bound a list holds what was sorted, and its count
// says it is at least that: the snapshot's fold and the tube alike, `0+`
// included.
func TestInboxFoldBound(t *testing.T) {
	t.Parallel()
	s, _ := attnFixture(t)
	s.scans.bound, s.scans.chunk = 4, 3
	// personal's newest four end at the Weekend Reader: nothing at later,
	// one at never.
	want := []foldRow{{View: "noise", Name: "Noise", Href: "/noise", Authors: "The Weekend Reader", Count: "1", More: true, Unread: true}}
	if fold := s.listData(context.Background(), "inbox", inboxQuery, 0).fold; !slices.Equal(fold, want) {
		t.Errorf("fold past the bound: %+v", fold)
	}
	if n := len(rows(t, s, "/noise")); n != 1 {
		t.Errorf("noise holds %d", n)
	}
	s.writeStatus(filepath.Join(t.TempDir(), "status.json"), true)
	if d := s.pubStatus.last; d.LaterThreads == nil || *d.LaterThreads != 0 || !d.LaterMore {
		t.Fatalf("status past the bound: %v %v", d.LaterThreads, d.LaterMore)
	}
	if b := getOK(t, s, "/"); !strings.Contains(b, `<span class="nm">Later</span><span class="ct"><span class="sr-only">, threads </span>0+</span></a>`) {
		t.Error("the tube has no 0+ on Later")
	}
}
