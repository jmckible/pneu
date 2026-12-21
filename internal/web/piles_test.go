package web

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// The phone's capsule (docs/inbox.md, 6 "The phone"): on Inbox, Later and
// Noise of the phone's online pages while attention is on, and on no other
// view or page; its Later half and the views sheet's Later row say the
// count as touch.js laterWords does (web/touch.test.js holds the same
// table), from the last published status.
func TestPhonePiles(t *testing.T) {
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
		cap, label string
		sheet      string
	}{
		{0, false, "", "Later", ""},
		{0, true, "0+", "Later, 0+ threads", ", threads 0+"},
		{1, false, "1", "Later, 1 thread", ", threads 1"},
		{34, false, "34", "Later, 34 threads", ", threads 34"},
		{999, false, "999", "Later, 999 threads", ", threads 999"},
		{999, true, "999+", "Later, 999+ threads", ", threads 999+"},
		{1000, false, "999+", "Later, 1000 threads", ", threads 1000"},
		{123456, true, "999+", "Later, 123456+ threads", ", threads 123456+"},
	} {
		p := Page{Phone: true, View: "inbox", Attention: true, LaterThreads: c.n, LaterMore: c.more}
		got := render("phone-piles", p)
		n := regexp.MustCompile(`<span id="later-n" aria-hidden="true">([^<]*)</span>`).FindStringSubmatch(got)
		say := regexp.MustCompile(`<span id="later-say" class="sr-only">([^<]*)</span>`).FindStringSubmatch(got)
		if n == nil || say == nil || n[1] != c.cap || say[1] != c.label {
			t.Errorf("%d %v: the capsule %s", c.n, c.more, got)
		}
		ct := regexp.MustCompile(`<span class="ct" id="later-ct">(.*?)</span></a>`).FindStringSubmatch(render("phone-stations", p))
		if ct == nil || text.ReplaceAllString(ct[1], "") != c.sheet {
			t.Errorf("%d %v: the sheet's count %q", c.n, c.more, ct)
		}
	}
	// Later and Noise go home; nothing else of the capsule changes.
	for _, view := range []string{"later", "noise"} {
		got := render("phone-piles", Page{Phone: true, View: view, Attention: true, LaterThreads: 34})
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

	// The pages: the three views on the phone with attention on, empty
	// lists included; no other view, no thread, no desk page, and nothing
	// with attention off.
	s, _ := whyFixture(t)
	n := 7
	s.pubStatus.last = &StatusDoc{LaterThreads: &n}
	phone := s.PhoneHandler(pairedPhone())
	nav := func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
	}
	for target, want := range map[string]string{
		"/": `<a id="to-later" href="/later">`, "/later": `<a id="to-home" href="/">`, "/noise": `<a id="to-home" href="/">`,
		"/search?q=nothing-matches-this": "",
		"/starred":                       "", "/sent": "", "/all": "", "/spam": "", "/trash": "", "/search?q=tag%3Ainbox": "",
	} {
		w := doPhone(phone, "GET", target, "", withSession, nav)
		body := w.Body.String()
		if w.Code != 200 || strings.Contains(body, `id="piles"`) != (want != "") || want != "" && !strings.Contains(body, want) {
			t.Errorf("phone %s: %d, piles %v", target, w.Code, strings.Contains(body, `id="piles"`))
		}
		if target == "/" && !strings.Contains(body, `<span id="later-n" aria-hidden="true">7</span><span id="later-say" class="sr-only">Later, 7 threads</span>`) {
			t.Errorf("the Inbox's Later says no 7")
		}
		if d := do(s, "GET", target, withCookie); strings.Contains(d.Body.String(), "piles") || strings.Contains(d.Body.String(), "later-ct") {
			t.Errorf("desk %s draws the capsule", target)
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
	if w := doPhone(phone, "GET", "/", "", withSession, nav); w.Code != 200 || strings.Contains(w.Body.String(), `id="piles"`) {
		t.Errorf("attention off: %d, piles %v", w.Code, strings.Contains(w.Body.String(), `id="piles"`))
	}
}
