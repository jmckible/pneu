package web

import (
	"context"
	"html"
	"net/http/httptest"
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
	foldRE = regexp.MustCompile(`(?s)<nav class="fold" aria-label="Later and Noise">.*?</nav>`)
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
		sub := subjectRE.FindStringSubmatch(body[m[20]:m[21]])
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
	s, _ := attnFixture(t)
	defer func(c int) { snapChunk = c }(snapChunk)
	snapChunk = 1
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

// The fold: under every Inbox page, outside the rows, a link each to
// Later and Noise with their icon, name, the first authors of their
// newest three threads, every thread they hold, and on the desk the key.
func TestInboxFold(t *testing.T) {
	s, f := attnFixture(t)
	body := getOK(t, s, "/")
	want := `<nav class="fold" aria-label="Later and Noise">` + "\n" +
		`<a href="/later" data-fold="later"><svg class="ico" aria-hidden="true" viewBox="0 0 14 14"><g fill="none" stroke="currentColor" stroke-width="1.2" stroke-linecap="round" stroke-linejoin="round"><circle cx="7" cy="7" r="5.5"/><path d="M7 3.9V7l2.1 1.4"/></g></svg><span class="nm">Later</span><span class="who">Bright Smile Dental, Maya Chen</span><span class="n"><span class="sr-only">, threads </span>2</span><kbd>7</kbd></a>` + "\n" +
		`<a href="/noise" data-fold="noise"><svg class="ico" aria-hidden="true" viewBox="0 0 14 14"><g fill="none" stroke="currentColor" stroke-width="1.2" stroke-linecap="round" stroke-linejoin="round"><path d="M3.6 9.9V6.6a3.4 3.4 0 0 1 6.8 0v3.3l1.1 1.3h-9z"/><path d="M6 12.7h2"/><path d="M1.8 1.8l10.4 10.4"/></g></svg><span class="nm">Noise</span><span class="who">The Weekend Reader, Dana Whitfield</span><span class="n"><span class="sr-only">, threads </span>2</span><kbd>8</kbd></a>` + "\n" +
		`</nav>`
	if got := foldRE.FindString(body); got != want {
		t.Errorf("fold:\n%s\nwant\n%s", got, want)
	}
	if strings.Index(body, `<nav class="fold"`) < strings.Index(body, "</ol>") {
		t.Error("the fold is inside the list of rows")
	}
	// The phone's is the same but for the key.
	h := s.PhoneHandler(pairedPhone())
	phone := foldRE.FindString(phoneGet(h, "/").Body.String())
	if deskless := strings.NewReplacer("<kbd>7</kbd>", "", "<kbd>8</kbd>", "").Replace(want); phone != deskless {
		t.Errorf("phone's fold:\n%s", phone)
	}
	if ph := phoneGet(h, "/").Body.String(); !slices.Equal(secRE.FindAllString(ph, -1), secRE.FindAllString(body, -1)) {
		t.Error("the phone's headers differ from the desk's")
	}

	// Read or not: a pile is every thread in it.
	acct := s.Accounts[0]
	if err := acct.Tag(context.Background(), []string{"-unread"}, []string{"appt-88421-invite@brightsmile.example", "maya40-invite-8d2f@example.net"}); err != nil {
		t.Fatal(err)
	}
	if got := foldRE.FindString(getOK(t, s, "/")); got != want {
		t.Errorf("read threads left the fold:\n%s", got)
	}

	// Every page has it.
	s.PerPage = 3
	listPages(t, s, "/", func(target, b string) {
		if foldRE.FindString(b) != want {
			t.Errorf("%s: no fold", target)
		}
	})
	s.PerPage = PerPage

	// A list with nothing has no row; with neither, no fold.
	for id, l := range f.levels {
		if l == attention.Never {
			f.set("personal", id, attention.Later)
		}
	}
	got := foldRE.FindString(getOK(t, s, "/"))
	if strings.Contains(got, `data-fold="noise"`) || !strings.Contains(got, `<span class="who">The Weekend Reader, Bright Smile Dental, Dana Whitfield</span><span class="n"><span class="sr-only">, threads </span>4</span>`) {
		t.Errorf("noise empty:\n%s", got)
	}
	for id := range f.levels {
		f.set("personal", id, attention.Today)
	}
	if b := getOK(t, s, "/"); strings.Contains(b, `class="fold"`) || !strings.Contains(b, "data-sections") {
		t.Error("an empty Later and Noise drew a fold")
	}
}

// An empty Inbox over full Later is the case the fold is for: drawn with
// no rows, over the empty mark.
func TestInboxFoldEmpty(t *testing.T) {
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
	fold := foldRE.FindString(body)
	if !strings.Contains(fold, `data-fold="later"`) || !strings.Contains(fold, `, threads </span>`+commas(len(ts))+`</span>`) || strings.Contains(fold, `data-fold="noise"`) {
		t.Errorf("fold on an empty inbox:\n%s", fold)
	}
	if !strings.Contains(body, `class="empty-mark"`) {
		t.Error("no empty mark")
	}
}

// Past the snapshot's bound a list holds what was sorted, and its count
// says it is at least that.
func TestInboxFoldBound(t *testing.T) {
	s, _ := attnFixture(t)
	defer func(b, c int) { snapBound, snapChunk = b, c }(snapBound, snapChunk)
	snapBound, snapChunk = 4, 3
	// personal's newest four end at the Weekend Reader: nothing at later,
	// one at never.
	fold := foldRE.FindString(getOK(t, s, "/"))
	if strings.Contains(fold, `data-fold="later"`) || !strings.Contains(fold, `<span class="who">The Weekend Reader</span><span class="n"><span class="sr-only">, threads </span>1+</span>`) {
		t.Errorf("fold past the bound:\n%s", fold)
	}
	if n := len(rows(t, s, "/noise")); n != 1 {
		t.Errorf("noise holds %d", n)
	}
}

// Authors are the sender's text, escaped as a row's are.
func TestInboxFoldEscaped(t *testing.T) {
	s := newServer(t)
	w := httptest.NewRecorder()
	s.render(w, 200, "list", listPage{Sections: true, Fold: []foldRow{{View: "later", Name: "Later", Href: "/later", Key: "7", Authors: `<img src=x onerror=alert(1)>, "Q" & co`, Count: "1"}}})
	if b := w.Body.String(); !strings.Contains(b, `<span class="who">&lt;img src=x onerror=alert(1)&gt;, &#34;Q&#34; &amp; co</span>`) {
		t.Errorf("authors not escaped:\n%s", foldRE.FindString(b))
	}
}
