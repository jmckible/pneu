package web

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// The phone's capsule (docs/inbox.md, 6 "The phone"): on every list of the
// phone's online pages, and on no other page; its second half is Later on
// Inbox, while attention is on, and the way home on every other view. Its
// Later half and the views sheet's Later row say the
// count as touch.js laterWords does (web/touch.test.js holds the same
// table), from the last published status.
func TestPhonePiles(t *testing.T) {
	t.Parallel()
	tpl, err := parseTemplate("base.html")
	if err != nil {
		t.Fatal(err)
	}
	render := func(name string, p any) string {
		var b bytes.Buffer
		if err := tpl.ExecuteTemplate(&b, name, p); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	text := regexp.MustCompile(`<[^>]*>`)
	for _, c := range []struct {
		n          int
		more       bool
		unread     bool
		cap, label string
		sheet      string
	}{
		{0, false, false, "", "Later", ""},
		{0, true, false, "0+", "Later, 0+ threads", ", threads 0+"},
		{1, false, false, "1", "Later, 1 thread", ", threads 1"},
		{34, false, false, "34", "Later, 34 threads", ", threads 34"},
		{1, false, true, "1", "Later, 1 thread, unread", ", threads 1, unread"},
		{34, false, true, "34", "Later, 34 threads, some unread", ", threads 34, some unread"},
		{1, true, true, "1+", "Later, 1+ threads, some unread", ", threads 1+, some unread"},
		{999, false, false, "999", "Later, 999 threads", ", threads 999"},
		{999, true, false, "999+", "Later, 999+ threads", ", threads 999+"},
		{1000, false, false, "999+", "Later, 1,000 threads", ", threads 1,000"},
		{123456, true, false, "999+", "Later, 123,456+ threads", ", threads 123,456+"},
	} {
		p := Page{Phone: true, View: "inbox", Attention: true, LaterThreads: c.n, LaterMore: c.more, LaterUnread: c.unread}
		got := render("phone-piles", p)
		n := regexp.MustCompile(`<span id="later-n" aria-hidden="true">([^<]*)</span>`).FindStringSubmatch(got)
		say := regexp.MustCompile(`<span id="later-say" class="sr-only">([^<]*)</span>`).FindStringSubmatch(got)
		if n == nil || say == nil || n[1] != c.cap || say[1] != c.label {
			t.Errorf("%d %v: the capsule %s", c.n, c.more, got)
		}
		if strings.Contains(got, `<a id="to-later" href="/later" data-unread>`) != c.unread {
			t.Errorf("%d unread %v: the capsule %s", c.n, c.unread, got)
		}
		ct := regexp.MustCompile(`<span class="ct" id="later-ct"( data-unread)?>(.*?)</span></a>`).FindStringSubmatch(render("phone-stations", p))
		if ct == nil || text.ReplaceAllString(ct[2], "") != c.sheet || (ct[1] != "") != c.unread {
			t.Errorf("%d %v: the sheet's count %q", c.n, c.more, ct)
		}
	}
	// Every other view goes home, attention on or off; nothing else of the
	// capsule changes.
	for _, view := range []string{"later", "noise", "starred", "trash", "search"} {
		got := render("phone-piles", Page{Phone: true, View: view, Attention: view != "starred", LaterThreads: 34})
		if !strings.Contains(got, `<a id="to-home" href="/"><svg`) || !strings.Contains(got, `<span class="sr-only">Inbox</span></a>`) ||
			strings.Contains(got, "to-later") || strings.Contains(got, "34") || !strings.HasPrefix(got, `<div id="piles"><button type="button" id="to-views" aria-label="Views" aria-haspopup="dialog" aria-controls="views">`) {
			t.Errorf("%s: %s", view, got)
		}
	}
	// The sheet: Inbox, Later and Noise a group while attention is on, a
	// break before Starred; with it off, Inbox heads Starred's group.
	on := render("phone-stations", Page{Phone: true, View: "inbox", Attention: true})
	off := render("phone-stations", Page{Phone: true, View: "inbox"})
	if !strings.Contains(on, `<span class="nm">Noise</span></a><hr><a class="item station" href="/starred">`) || strings.Count(on, "<hr>") != 2 ||
		!strings.Contains(off, `<span class="nm">Inbox</span></a><a class="item station" href="/starred">`) || strings.Count(off, "<hr>") != 1 {
		t.Errorf("the groups:\n%s\n%s", on, off)
	}

	// The pages: every list on the phone, empty ones included, under the
	// local inbox's own top; no thread and no desk page.
	s, _ := whyFixture(t)
	n := 7
	s.pubStatus.last = &StatusDoc{LaterThreads: &n}
	phone := s.PhoneHandler(pairedPhone())
	nav := func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
	}
	const home = `<a id="to-home" href="/">`
	for target, want := range map[string]struct{ half, title, small string }{
		"/":        {`<a id="to-later" href="/later">`, "Inbox", "Inbox"},
		"/?page=2": {`<a id="to-later" href="/later">`, "Inbox", "Inbox"},
		"/later":   {home, "Later", "Later"}, "/noise": {home, "Noise", "Noise"}, "/starred": {home, "Starred", "Starred"}, "/sent": {home, "Sent", "Sent"},
		"/all": {home, "All", "All"}, "/spam": {home, "Spam", "Spam"}, "/trash": {home, "Trash", "Trash"},
		"/search":                        {home, "Search", "Search"},
		"/search?q=nothing-matches-this": {home, `Search</h1><p class="query">nothing-matches-this</p>`, "nothing-matches-this"},
		"/search?q=tag%3Ainbox":          {home, `Search</h1><p class="query">tag:inbox</p>`, "tag:inbox"},
	} {
		w := doPhone(phone, "GET", target, "", withSession, nav)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, want.half) || strings.Count(body, `id="to-later"`)+strings.Count(body, `id="to-home"`) != 1 {
			t.Errorf("phone %s: %d, piles %v", target, w.Code, strings.Contains(body, `id="piles"`))
		}
		for _, one := range []string{`<div id="page"><div id="head"><h1>` + want.title, `<p id="mini"><span class="nm">` + want.small + `</span></p><div id="nav-mark">`,
			`<button class="line" type="button" aria-label="Sync details"></button></div>`, `<button type="button" id="to-find"`, `<button type="button" id="to-compose"`} {
			if strings.Count(body, one) != 1 {
				t.Errorf("phone %s lacks %s", target, one)
			}
		}
		if strings.Contains(body, `id="bar"`) || strings.Contains(body, "Sync now") {
			t.Errorf("phone %s has a bar", target)
		}
		if target == "/" && !strings.Contains(body, `<span id="later-n" aria-hidden="true">7</span><span id="later-say" class="sr-only">Later, 7 threads</span>`) {
			t.Errorf("the Inbox's Later says no 7")
		}
		if d := do(s, "GET", target, withCookie); regexp.MustCompile(`id="(?:piles|controls|nav|page|head|ink)"|later-ct`).MatchString(d.Body.String()) {
			t.Errorf("desk %s draws the phone's", target)
		}
	}
	// Later and Noise with nothing in them keep it.
	e, _ := attnFixture(t)
	ephone := e.PhoneHandler(pairedPhone())
	for _, target := range []string{"/later", "/noise"} {
		if w := doPhone(ephone, "GET", target, "", withSession, nav); w.Code != 200 || !strings.Contains(w.Body.String(), `class="empty-mark"`) ||
			!strings.Contains(w.Body.String(), `<a id="to-home" href="/">`) {
			t.Errorf("empty %s: %d, empty %v, piles %v", target, w.Code, strings.Contains(w.Body.String(), `class="empty-mark"`), strings.Contains(w.Body.String(), `id="piles"`))
		}
	}
	s.Attention = nil
	// With attention off Inbox's is the views alone.
	if w := doPhone(phone, "GET", "/", "", withSession, nav); w.Code != 200 || !strings.Contains(w.Body.String(), `id="to-views"`) || strings.Contains(w.Body.String(), "to-later") || strings.Contains(w.Body.String(), "to-home") {
		t.Errorf("attention off: %d, piles %v", w.Code, strings.Contains(w.Body.String(), `id="piles"`))
	}
}
