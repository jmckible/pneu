package web

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// The groundwork for mail on the phone (docs/phone.md, "As built: step
// 3a"), on the routes step 3b put there.

// phoneGet is a phone GET with the session, a fetch unless mods say
// otherwise.
func phoneGet(h http.Handler, target string, mods ...func(*http.Request)) *httptest.ResponseRecorder {
	return doPhone(h, "GET", target, "", append([]func(*http.Request){withPhoneCookie(phoneToken)}, mods...)...)
}

func header(k, v string) func(*http.Request) { return func(r *http.Request) { r.Header.Set(k, v) } }

// The phone's classes: the twins carry the desk's page policy with
// worker-src naming the one worker script on the listener's origin, and
// the phone's writer maps a route's class to its twin and refuses
// part-pdf, the desk's one frameable answer. The desk's writer is
// unchanged. A phone writer that doesn't know its origin names no
// worker at all.
func TestPhoneWriterClasses(t *testing.T) {
	t.Parallel()
	onPhoneRoute := &Route{Method: "GET", Pattern: "/t/{account}/{thread}", Phone: true}
	write := func(phone bool, p Policy, ctype string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		w := &policyWriter{ResponseWriter: rec, r: httptest.NewRequest("GET", "/", nil), phone: phone, route: onPhoneRoute}
		if phone {
			w.origin = phoneOrigin
		}
		if p != "" {
			usePolicy(w, p)
		}
		w.Header().Set("Content-Type", ctype)
		w.WriteHeader(200)
		w.Write([]byte("<p>mail</p>"))
		return rec
	}
	for _, c := range []struct {
		in, phone, desk Policy
		ctype           string
	}{
		{"", PolicyPhoneApp, PolicyApp, "text/html; charset=utf-8"},
		{PolicyApp, PolicyPhoneApp, PolicyApp, "text/html; charset=utf-8"},
		{PolicyCompose, PolicyPhoneCompose, PolicyCompose, "text/html; charset=utf-8"},
		{"", PolicyData, PolicyData, "application/json"},
		{PolicyPart, PolicyPart, PolicyPart, "image/png"},
		{PolicyStaticSVG, PolicyStaticSVG, PolicyStaticSVG, "image/svg+xml"},
		{PolicyPhonePair, PolicyPhonePair, PolicyPhonePair, "text/html; charset=utf-8"},
		{PolicyPhoneWorker, PolicyPhoneWorker, PolicyPhoneWorker, "text/javascript; charset=utf-8"},
		{PolicyPhoneShellWorker, PolicyPhoneShellWorker, PolicyPhoneShellWorker, "text/javascript; charset=utf-8"},
	} {
		for _, phone := range []bool{true, false} {
			want := c.desk
			if phone {
				want = c.phone
			}
			rec := write(phone, c.in, c.ctype)
			got := pinned(rec.Header())
			delete(got, "Cache-Control")
			exp := wantHeaders(want, "")
			delete(exp, "Cache-Control")
			if rec.Code != 200 || !maps.Equal(got, exp) || rec.Body.String() != "<p>mail</p>" {
				t.Errorf("%q phone=%v: %d %v %q, want %s", c.in, phone, rec.Code, got, rec.Body, want)
			}
		}
	}
	// part-pdf on the phone: a fixed 500, the handler's body dropped.
	rec := write(true, PolicyPDF, "application/pdf")
	if rec.Code != 500 || rec.Header().Get(PolicyHeader) != "data" || strings.Contains(rec.Body.String(), "mail") ||
		rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("part-pdf on the phone: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	if rec := write(false, PolicyPDF, "application/pdf"); rec.Header().Get(PolicyHeader) != "part-pdf" {
		t.Errorf("part-pdf on the desk: %v", rec.Header())
	}
	// Only a phone route's answer takes the twin: an HTML answer no route
	// gave (the mux's canonicalizing redirect) or a route not on the phone
	// gave stays app, and is refused.
	for _, rt := range []*Route{nil, {Method: "GET", Pattern: "/t/{account}/{thread}"}} {
		onPhoneRoute = rt
		rec := write(true, "", "text/html; charset=utf-8")
		if rec.Code != 500 || rec.Header().Get(PolicyHeader) != "data" || strings.Contains(rec.Body.String(), "mail") {
			t.Errorf("app on the phone from %v: %d %v", rt, rec.Code, rec.Header())
		}
	}
}

// Checker.Check knows the mapping: on the phone a route's app and compose
// answer as their twins and part-pdf never answers; off it the twins and
// the pairing class never do.
func TestCheckerPhoneClasses(t *testing.T) {
	t.Parallel()
	var thread, part, pair *Route
	for i := range Routes {
		switch rt := &Routes[i]; rt.Method + " " + rt.Pattern {
		case "GET /t/{account}/{thread}":
			thread = rt
		case "GET /part/{account}/{msgid}/{n}":
			part = rt
		case "POST /phone/pair":
			pair = rt
		}
	}
	r := httptest.NewRequest("GET", "/x", nil)
	answer := func(p Policy, ctype, disp string) http.Header {
		h := http.Header{}
		p.Apply(h)
		h.Set("Content-Type", ctype)
		if disp != "" {
			h.Set("Content-Disposition", disp)
		}
		return h
	}
	html := "text/html; charset=utf-8"
	pdfInline, pdfAttach := "inline; filename=a.pdf", "attachment; filename=a.pdf"
	desk, phone := Checker{Origin: "http://" + host}, Checker{Origin: phoneOrigin, Phone: true}
	for _, c := range []struct {
		name  string
		c     Checker
		rt    *Route
		h     http.Header
		allow bool
	}{
		{"desk app page", desk, thread, answer(PolicyApp, html, ""), true},
		{"desk phone-app page", desk, thread, answer(PolicyPhoneApp, html, ""), false},
		{"phone phone-app page", phone, thread, answer(PolicyPhoneApp, html, ""), true},
		{"phone app page", phone, thread, answer(PolicyApp, html, ""), false},
		{"phone phone-compose on a page route", phone, thread, answer(PolicyPhoneCompose, html, ""), false},
		{"desk PDF frame", desk, part, answer(PolicyPDF, "application/pdf", pdfInline), true},
		{"phone PDF frame", phone, part, answer(PolicyPDF, "application/pdf", pdfInline), false},
		{"phone PDF attachment", phone, part, answer(PolicyPart, "application/pdf", pdfAttach), true},
		// Sandboxed but inline: the phone serves a PDF only as a download.
		{"phone inline PDF under the part sandbox", phone, part, answer(PolicyPart, "application/pdf", pdfInline), false},
		{"desk inline PDF under the part sandbox", desk, part, answer(PolicyPart, "application/pdf", pdfInline), true},
		{"phone inline image", phone, part, answer(PolicyPart, "image/png", "inline; filename=a.png"), true},
		{"phone pairing page", phone, pair, answer(PolicyPhonePair, html, ""), true},
		{"desk pairing page", desk, pair, answer(PolicyPhonePair, html, ""), false},
	} {
		if err := c.c.Check(c.rt, 200, c.h, r); (err == nil) != c.allow {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// /part on the phone is never active and never framed: a PDF is an
// attachment under the part sandbox, fetched, ranged, navigated to or
// framed. On the desk it is still the one frameable answer.
func TestPhonePart(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	h := s.PhoneHandler(pairedPhone())
	pdf := survey1 + "5"
	navigation := func(site string) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", site)
			r.Header.Set("Sec-Fetch-Mode", "navigate")
			r.Header.Set("Sec-Fetch-Dest", "document")
		}
	}
	want := wantHeaders(PolicyPart, CacheNoStore)
	for name, c := range map[string]struct {
		method string
		mods   []func(*http.Request)
		code   int
	}{
		"fetch":      {"GET", nil, 200},
		"range":      {"GET", []func(*http.Request){header("Range", "bytes=0-99")}, 206},
		"navigation": {"GET", []func(*http.Request){navigation("same-origin")}, 200},
		"frame":      {"GET", []func(*http.Request){header("Sec-Fetch-Dest", "iframe")}, 200},
		"embed":      {"GET", []func(*http.Request){header("Sec-Fetch-Dest", "embed")}, 200},
		"head":       {"HEAD", nil, 200},
	} {
		w := doPhone(h, c.method, pdf, "", append([]func(*http.Request){withPhoneCookie(phoneToken)}, c.mods...)...)
		if w.Code != c.code || !maps.Equal(pinned(w.Header()), want) || w.Header().Get("Content-Type") != "application/pdf" ||
			w.Header().Get("Content-Disposition") != "attachment; filename*=UTF-8''survey.pdf" {
			t.Errorf("%s: %d %v", name, w.Code, w.Header())
		}
		if c.code == 206 && (w.Body.Len() != 100 || !strings.HasPrefix(w.Header().Get("Content-Range"), "bytes 0-99/")) {
			t.Errorf("%s: %d bytes %q", name, w.Body.Len(), w.Header().Get("Content-Range"))
		}
	}
	// A navigation another app started reaches pages only (step 3b).
	if w := doPhone(h, "GET", pdf, "", withPhoneCookie(phoneToken), navigation("none")); w.Code != http.StatusForbidden {
		t.Errorf("navigation from a link: %d", w.Code)
	}
	// The desk's answer is unchanged.
	w := do(s, "GET", pdf, withCookie)
	if w.Code != 200 || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyPDF, CacheNoStore)) ||
		w.Header().Get("Content-Disposition") != "inline; filename*=UTF-8''survey.pdf" {
		t.Errorf("desk pdf: %d %v", w.Code, w.Header())
	}
	// And a peer's.
	pw := doPeer(s.PeerHandler(newGuard()), "GET", pdf, "", nil)
	if pw.Code != 200 || pw.Header().Get(PolicyHeader) != "part-pdf" || pw.Header().Get("Content-Disposition") != "inline; filename*=UTF-8''survey.pdf" {
		t.Errorf("peer pdf: %d %v", pw.Code, pw.Header())
	}
}

var attachLinkRE = regexp.MustCompile(`<a href="(/part/[^"]+)"( target="_blank" rel="noopener"| download="[^"]*")(?: data-view="([a-z]+)")?>`)

// The phone's thread page: it runs in the listener's origin, with no mode
// for its frames (no data-images: the desk's one image policy, 4d), and every attachment's
// link agrees with what /part serves the phone: inline exactly when the
// answer is, never the PDF viewer, never part-pdf. The desk's and a
// peer's pages are unchanged.
func TestPhoneThreadAttachments(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	h := s.PhoneHandler(pairedPhone())
	thread := threadURL(t, s, "/all", "Survey files for lot 14")
	w := phoneGet(h, thread)
	page := w.Body.String()
	if w.Code != 200 || w.Header().Get(PolicyHeader) != "phone-app" {
		t.Fatalf("phone thread: %d %v", w.Code, w.Header())
	}
	if !strings.Contains(page, `<body data-origin="`+phoneOrigin+`"`) || strings.Contains(page, "data-images") {
		t.Fatalf("phone thread body: %s", page[strings.Index(page, "<body"):][:200])
	}
	if strings.Contains(page, `data-view="pdf"`) || !strings.Contains(page, `<a href="`+survey1+`5" download="survey.pdf" data-view="file">survey.pdf</a>`) {
		t.Errorf("phone PDF link:\n%s", page)
	}
	links := attachLinkRE.FindAllStringSubmatch(page, -1)
	if len(links) < 6 {
		t.Fatalf("%d attachment links", len(links))
	}
	for _, l := range links {
		href, inline, view := l[1], strings.Contains(l[2], "_blank"), l[3]
		for _, dest := range []string{"empty", "document", "image"} {
			pw := phoneGet(h, href, header("Sec-Fetch-Dest", dest))
			p := pw.Header().Get(PolicyHeader)
			if pw.Code != 200 || p != "part-sandbox" {
				t.Errorf("%s (%s): %d %s", href, dest, pw.Code, p)
			}
			if got := strings.HasPrefix(pw.Header().Get("Content-Disposition"), "inline;"); got != inline {
				t.Errorf("%s (%s): the link says inline=%v, /part %q", href, dest, inline, pw.Header().Get("Content-Disposition"))
			}
		}
		if view == "pdf" {
			t.Errorf("%s: the PDF viewer on the phone", href)
		}
		if view == "" {
			t.Errorf("%s: a tap would start a download, which a Home Screen app can't leave", href)
		}
	}

	// The desk's page: its origin, the remote-image frames, the PDF viewer.
	desk := getOK(t, s, thread)
	if !strings.Contains(desk, `<body data-origin="http://`+host+`"`) || strings.Contains(desk, "data-images") ||
		!strings.Contains(desk, `<a href="`+survey1+`5" target="_blank" rel="noopener" data-view="pdf">survey.pdf</a>`) {
		t.Errorf("desk thread changed")
	}
	// A peer's: its client's origin, the same as the desk otherwise.
	pw := doPeer(s.PeerHandler(newGuard()), "GET", thread, "", nil)
	if peer := pw.Body.String(); pw.Code != 200 || !strings.Contains(peer, `<body data-origin="`+peerOrigin+`"`) || strings.Contains(peer, "data-images") ||
		!strings.Contains(peer, `data-view="pdf">survey.pdf</a>`) {
		t.Errorf("peer thread: %d", pw.Code)
	}
}

// partView and partInline say the same thing /part does for every type
// the viewer knows, on both sides: a PDF is the only difference, and what
// has no viewer is a file to share on the phone, a download on the desk.
func TestPartViewPhone(t *testing.T) {
	t.Parallel()
	for mt := range viewByType {
		for _, phone := range []bool{false, true} {
			_, inline := partHeaders(mt, "x", phone)
			if inline != partInline(mt, phone) {
				t.Errorf("%s phone=%v: partHeaders inline=%v", mt, phone, inline)
			}
			v := partView(mt, phone)
			if v != viewKind(mt) && !(phone && mt == "application/pdf" && v == "file") {
				t.Errorf("%s phone=%v: view %q", mt, phone, v)
			}
		}
	}
	if partInline("application/pdf", true) || !partInline("application/pdf", false) || partView("application/pdf", true) != "file" {
		t.Error("the phone's PDF")
	}
	for _, mt := range []string{"application/octet-stream", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", ""} {
		if partView(mt, true) != "file" || partView(mt, false) != "" {
			t.Errorf("%q: phone %q, desk %q", mt, partView(mt, true), partView(mt, false))
		}
	}
}

// monogram: the first letters of the name's first two words, upper-cased;
// the address's when there is no name; "?" with neither.
func TestMonogram(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, addr, want string }{
		{"Owen Pryce", "owen@northwind.example", "OP"},
		{"Kai", "kai@larchlodge.example", "K"},
		{"Tessa Lund (via Google Docs)", "x@google.com", "TL"},
		{"łukasz wiśniewski", "lukasz@tlumacze.example", "ŁW"},
		{"  Renée   François  Jr ", "", "RF"},
		{"me", "robin@hale.example", "M"},
		{"- Anna", "", "A"},
		{"", "nobody@example.com", "N"},
		{"", "+1555@sms.example", "1"},
		{"«»", "", "?"},
		{"", "", "?"},
		// Letters that draw nothing are passed over, the address after them.
		{"ㅤ", "kai@larchlodge.example", "K"},
		{"ᅟᅠ ﾠ", "", "?"},
		{"ㅤOwen ㅤPryce", "", "OP"},
		{"​Anna ⁦Bell⁩", "", "AB"},
		// A mark with no letter before it is passed over; a letter keeps
		// the marks after it (decomposed é), up to three.
		{"́émile Zola", "", "ÉZ"},
		{"émile", "", "É"},
		{"à́̂̃̄", "", "À́̂"},
		{"", "̈o@x.example", "O"},
	} {
		if got := monogram(c.name, c.addr); got != c.want {
			t.Errorf("monogram(%q, %q) = %q, want %q", c.name, c.addr, got, c.want)
		}
	}
}

// The phone's card: a monogram the page doesn't read aloud, and a sender
// with no name shown by its address. The desk's bytes for that sender
// are what they were: an empty name, the address beside it, no monogram.
func TestPhoneThreadCard(t *testing.T) {
	t.Parallel()
	pages, err := parsePages()
	if err != nil {
		t.Fatal(err)
	}
	data := threadPage{
		Page:    Page{Origin: "http://pneu.localhost:7317", Title: "Hello", Label: viewLabel{Epoch: "00000000000000e1", Gen: 1}},
		Account: "personal", Thread: "00000000000000a1", Subject: "Hello",
		Messages: []messageView{
			{ID: "a@x", MsgID: "a@x", Pos: 1, Class: "message", FromName: "Robin Hale", FromAddr: "robin@example.com", Monogram: "RH", Kind: "text"},
			{ID: "b@x", MsgID: "b@x", Pos: 2, Class: "message", FromAddr: "nobody@example.com", Monogram: "N", Kind: "text"},
			{ID: "c@x", MsgID: "c@x", Pos: 3, Class: "message me", FromName: "Me Myself", FromAddr: "me@example.com", FromMe: true, Monogram: "M", Kind: "text"},
		},
		Total: 3,
	}
	render := func(phone bool) string {
		data.Phone = phone
		var b strings.Builder
		if err := pages["thread"].ExecuteTemplate(&b, "base", data); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	desk, phone := render(false), render(true)
	for _, want := range []string{
		"<header>\n" + `<div class="from"><span class="name">Robin Hale</span> <span class="addr">&lt;robin@example.com&gt;</span></div>`,
		"<header>\n" + `<div class="from"><span class="name"></span> <span class="addr">&lt;nobody@example.com&gt;</span></div>`,
		"<header>\n" + `<div class="from"><span class="name">me</span> <span class="addr">&lt;me@example.com&gt;</span></div>`,
	} {
		if !strings.Contains(desk, want) {
			t.Errorf("desk: no %q", want)
		}
	}
	if strings.Contains(desk, `class="mono"`) {
		t.Error("desk: a monogram")
	}
	for _, want := range []string{
		"<header>\n" + `<span class="mono" aria-hidden="true">RH</span><div class="from"><span class="name">Robin Hale</span> <span class="addr">&lt;robin@example.com&gt;</span></div>`,
		"<header>\n" + `<span class="mono" aria-hidden="true">N</span><div class="from"><span class="name">nobody@example.com</span> <span class="addr">&lt;nobody@example.com&gt;</span></div>`,
		"<header>\n" + `<span class="mono" aria-hidden="true">M</span><div class="from"><span class="name">me</span> <span class="addr">&lt;me@example.com&gt;</span></div>`,
	} {
		if !strings.Contains(phone, want) {
			t.Errorf("phone: no %q", want)
		}
	}

	// The server fills it from the sender, on the phone's page only.
	s := newServer(t)
	thread := threadURL(t, s, "/", "November offsite venue")
	w := phoneGet(s.PhoneHandler(pairedPhone()), thread)
	if w.Code != 200 {
		t.Fatalf("phone: %d", w.Code)
	}
	for _, want := range []string{`<span class="mono" aria-hidden="true">K</span><div class="from"><span class="name">Kai</span>`, `<span class="mono" aria-hidden="true">OP</span><div class="from"><span class="name">Owen Pryce</span>`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("phone thread: no %q", want)
		}
	}
	if strings.Contains(getOK(t, s, thread), `class="mono"`) {
		t.Error("desk thread: a monogram")
	}
}

// The phone's thread page answers a HEAD as a GET, marking nothing read, and a thread that is gone answers 404:
// archive opens the next thread only after a HEAD of it answers 200
// (app.js nextThread; docs/phone-native.md "Archive opens the next
// thread").
func TestPhoneThreadHead(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	h := s.PhoneHandler(pairedPhone())
	thread := threadURL(t, s, "/", "Kitchen quote")
	unreadOf := func() string {
		m := unreadAttrRE.FindStringSubmatch(phoneGet(h, thread).Body.String())
		if m == nil {
			t.Fatalf("no thread main in the phone's page")
		}
		return m[4]
	}
	before := unreadOf()
	if before == "" {
		t.Fatalf("the thread has nothing unread: the case tests nothing")
	}
	fetch := []func(*http.Request){withPhoneCookie(phoneToken), header("Sec-Fetch-Mode", "cors"), header("Sec-Fetch-Dest", "empty")}
	w := doPhone(h, "HEAD", thread, "", fetch...)
	// The recorder keeps what the handler wrote; net/http's server sends
	// none of it for a HEAD.
	if w.Code != 200 || w.Header().Get(PolicyHeader) != "phone-app" {
		t.Errorf("HEAD %s: %d %v", thread, w.Code, w.Header())
	}
	if after := unreadOf(); after != before {
		t.Errorf("a HEAD marked mail read: %q, then %q", before, after)
	}
	gone := thread[:strings.LastIndex(thread, "/")+1] + "fffffffffffffff0"
	if w := doPhone(h, "HEAD", gone, "", fetch...); w.Code != http.StatusNotFound {
		t.Errorf("HEAD of a missing thread: %d", w.Code)
	}
	// Without the phone's cookie it reaches no page.
	if w := doPhone(h, "HEAD", thread, "", header("Sec-Fetch-Mode", "cors"), header("Sec-Fetch-Dest", "empty")); w.Code == 200 {
		t.Errorf("HEAD without the cookie: %d", w.Code)
	}
}
