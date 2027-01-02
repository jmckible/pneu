package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/control"
	assets "github.com/jmckible/pneu/web"
)

// The shell's page (docs/phone-local.md, "As built: 1a"): to a session,
// one document, the same bytes for every phone and every server of a
// build, carrying nothing of the request, the session, the origin, the
// view or the accounts, under phone-shell and no-store.
func TestPhoneShell(t *testing.T) {
	t.Parallel()
	mail := newServer(t) // two accounts, its own epoch
	empty := phoneServer(t)
	other := pairedPhone()
	other.id.Name, other.id.Node = "ipad", "nPHONE2CNTRL"
	other.id.Session = hashHex(strings.Repeat("7", 64))
	var bodies []string
	for _, c := range []struct {
		h    http.Handler
		mods []func(*http.Request)
	}{
		{mail.PhoneHandler(pairedPhone()), []func(*http.Request){withSession, navigate}},
		{mail.PhoneHandler(pairedPhone()), []func(*http.Request){withSession}},
		{empty.PhoneHandler(other), []func(*http.Request){withPhoneCookie(strings.Repeat("7", 64)), navigate}},
	} {
		w := doPhone(c.h, "GET", PhoneShellPath, "", c.mods...)
		if w.Code != 200 || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyPhoneShell, CacheNoStore)) {
			t.Fatalf("shell: %d %v", w.Code, w.Header())
		}
		bodies = append(bodies, w.Body.String())
	}
	sh, err := embeddedShell()
	if err != nil {
		t.Fatal(err)
	}
	page := sh.page
	for i, b := range bodies {
		if b != string(page) {
			t.Fatalf("shell %d isn't the one document:\n%s", i, b)
		}
	}
	body := string(page)
	// data-phone on the root and the body, for the tokens, data-shell on
	// the root, which touch.js waits on, and each static icon's name, which
	// the list and the sheets clone them by; no other data-.
	icons := []string{"archive", "trash", "starred", "unread", "read", "spam", "more", "now", "inbox", "later", "noise", "attach", "compose", "reply", "reply-all", "forward", "send", "undo", "tick", "alert", "pneu"}
	if strings.Count(body, "data-") != 3+len(icons) || !strings.Contains(body, `<html lang="en" data-phone data-shell>`) || !strings.Contains(body, `<body data-phone>`) {
		t.Errorf("the shell's data attributes:\n%s", body)
	}
	for _, name := range icons {
		if strings.Count(body, `data-ico="`+name+`"`) != 1 {
			t.Errorf("the shell's icon %s", name)
		}
	}
	for _, bad := range []string{"personal", "work", "robin", phoneHost, "host.tailnet", "https:", mail.view.epoch, empty.view.epoch, "iphone", "ipad", "/static/", control.Instance()} {
		if strings.Contains(body, bad) {
			t.Errorf("the shell says %q", bad)
		}
	}
	files := sh.files
	icon, err := templateFS.ReadFile("templates/phone-icon.png")
	if err != nil {
		t.Fatal(err)
	}
	iconSum := sha256.Sum256(icon)
	for _, want := range []string{
		`<meta charset="utf-8">`,
		`<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">`,
		`<meta name="apple-mobile-web-app-capable" content="yes">`,
		`<meta name="apple-mobile-web-app-title" content="pneu">`,
		`<title>pneu</title>`,
		`<link rel="apple-touch-icon" href="` + PhoneIconPath + "?v=" + hex.EncodeToString(iconSum[:4]) + `">`,
		`<link rel="apple-touch-startup-image"`,
		`<link rel="manifest" href="/phone/app/app.webmanifest">`,
		// The tokens first: the others take their colours and type from
		// them. The scripts all in the head, each after what it reads as
		// it loads (triage.js before touch.js), the shell's own last.
		`<link rel="stylesheet" href="/phone/app/phone-tokens.css?v=` + files["phone-tokens.css"].sum + `">` + "\n" +
			`<link rel="stylesheet" href="/phone/app/phone-sheets.css?v=` + files["phone-sheets.css"].sum + `">` + "\n" +
			`<link rel="stylesheet" href="/phone/app/shell.css?v=` + files["shell.css"].sum + `">` + "\n" +
			`<link rel="expect" href="#icons" blocking="render">` + "\n" + // touch.js turn draws from the icons before the first frame
			`<script src="/phone/app/triage.js?v=` + files["triage.js"].sum + `"></script>` + "\n" +
			`<script src="/phone/app/dialog.js?v=` + files["dialog.js"].sum + `"></script>` + "\n" +
			`<script src="/phone/app/attn.js?v=` + files["attn.js"].sum + `"></script>` + "\n" +
			`<script src="/phone/app/resume.js?v=` + files["resume.js"].sum + `"></script>` + "\n" +
			`<script src="/phone/app/toast.js?v=` + files["toast.js"].sum + `"></script>` + "\n" +
			`<script src="/phone/app/touch.js?v=` + files["touch.js"].sum + `"></script>` + "\n" +
			`<script src="/phone/app/shell-list.js?v=` + files["shell-list.js"].sum + `"></script>` + "\n" +
			`<script src="/phone/app/shell-act.js?v=` + files["shell-act.js"].sum + `"></script>` + "\n" +
			`<script src="/phone/app/shell.js?v=` + files["shell.js"].sum + `"></script>` + "\n</head>",
		`<div id="fallback">` + "\n" + `<div id="in-app">` + "\n<p>pneu couldn't start. Close it and open it again, or open the inbox online.</p>\n" +
			`<p><a href="/">Open the inbox online</a></p>` + "\n</div>\n" + `<div id="in-browser">` + "\n" +
			"<p>This phone is paired. Tap Share, then Add to Home Screen, and open pneu from the new icon. You can close this tab.</p>\n</div>\n</div>",
		// The navigation row over the page: the small title and the one
		// mark at its right end, all of it for the eye alone.
		`<div id="nav" aria-hidden="true" hidden><p id="mini">Inbox</p><div id="nav-mark"><svg class="mark" `,
		"</svg></div></div>\n" + `<main id="list" hidden>` + "\n<h1>Inbox</h1>\n" + `<p id="sync"><span id="launch"></span></p>`,
		// Under the rows, More in the inbox, to the online Inbox's second
		// page; the rows' last thing, with nothing after them in main.
		`<ol id="rows"></ol>` + "\n" + `<a href="/?page=1" id="more" hidden>More in the inbox</a>` + "\n" + `<svg class="empty-mark" `,
		`</svg>` + "\n</main>",
		// The capsule (docs/inbox.md, 6 "The phone"): the views, and Later
		// with empty targets for the count shell.js writes.
		"</main>\n" + `<div id="controls" hidden>` + "\n" + `<div id="piles"><button type="button" id="to-views" aria-label="Views" aria-haspopup="dialog" aria-controls="views"><svg`,
		`</svg></button><a id="to-later" href="/later"><svg`,
		`</svg><span id="later-n" aria-hidden="true"></span><span id="later-say" class="sr-only">Later</span></a></div>` + "\n" + `<button type="button" id="to-find" aria-label="Search" aria-haspopup="dialog" aria-controls="find"><svg`,
		`</svg><span class="word">Search</span></button>` + "\n" + `<button type="button" id="to-compose" aria-label="New message"><svg`,
		// Inbox, Later and Noise a group, Later's count an empty target.
		`<span class="nm">Later</span><span class="ct" id="later-ct"></span></a>`,
		`<span class="nm">Noise</span></a><hr><a class="item station" href="/starred">`,
		"</svg></button>\n</div>\n" + `<div id="status" role="status" aria-live="polite"></div>`,
		`<dialog id="views" class="sheet" aria-label="Views"><div class="box"><nav class="items" aria-label="Views">`,
		// The views sheet's last row, the shell's alone, and the question
		// it asks in its place (docs/phone-native.md "Ruled", 2026-12-21).
		`</nav><hr><button type="button" class="item" id="erase" hidden>Erase this phone's copy</button>` + "\n" +
			`<div id="ask" role="alertdialog" aria-labelledby="ask-q" hidden><p id="ask-q">Erase the inbox saved on this phone?</p>` +
			`<button type="button" id="erase-no">Cancel</button><button type="button" id="erase-yes">Erase</button></div>` +
			`<hr><button class="item cancel" type="button">Close</button></div></dialog>`,
		`<dialog id="find" class="sheet top" aria-label="Search mail"><form class="box" action="/search" method="get" role="search"><input type="search" name="q" value="" `,
		`<template id="icons">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the shell lacks %s", want)
		}
	}
	// Its links: the fallback's, More in the inbox, the capsule's Later,
	// and the online lists as the views sheet names them, the Inbox the
	// one it is on; no count but Later's empty one, and nothing of
	// notifications.
	var links []string
	for _, m := range regexp.MustCompile(`<a [^>]*href="([^"]*)"([^>]*)>`).FindAllStringSubmatch(body, -1) {
		links = append(links, m[1]+m[2])
	}
	if !slices.Equal(links, []string{"/", `/?page=1 id="more" hidden`, "/later", `/ aria-current="page"`, "/later", "/noise", "/starred", "/sent", "/all", "/spam", "/trash"}) {
		t.Errorf("the shell links %q", links)
	}
	if strings.Count(body, `class="ct"`) != 1 || strings.Count(body, "<hr>") != 4 || strings.Count(body, "<footer") != 0 {
		t.Errorf("the shell's counts or groups:\n%s", body)
	}
	for _, not := range []string{"threads", "unread,", "otification", "nstate", "data-fold"} {
		if strings.Contains(body, not) {
			t.Errorf("the shell's sheets say %s", not)
		}
	}
	if strings.Count(body, "<dialog") != 2 || strings.Count(body, "<form") != 1 || strings.Count(body, "<input") != 1 || strings.Count(body, "<button") != 8 {
		t.Errorf("the shell's sheets:\n%s", body)
	}
	if strings.Count(body, "<script") != 9 || strings.Count(body, `rel="stylesheet"`) != 3 || strings.Count(body, "apple-touch-startup-image") != 2*len(launchSizes) {
		t.Errorf("the shell's scripts or launch images:\n%s", body)
	}
	// HEAD, as for any page: the headers, no body.
	if w := doPhone(mail.PhoneHandler(pairedPhone()), "HEAD", PhoneShellPath, "", withSession, navigate); w.Code != 200 || w.Body.Len() != 0 ||
		w.Header().Get(PolicyHeader) != string(PolicyPhoneShell) {
		t.Errorf("HEAD: %d %v", w.Code, w.Header())
	}
	// The policy's worker-src names the two scripts on the listener's
	// origin; a writer that doesn't know its origin names none.
	if got := phoneShellCSP(""); !strings.Contains(got, "worker-src 'none';") || strings.Contains(got, "/phone/") {
		t.Errorf("no origin: %s", got)
	}
	// Without a session it isn't the shell: a fetch is refused, and a
	// navigation gets the gate.
	h := mail.PhoneHandler(pairedPhone())
	if w := doPhone(h, "GET", PhoneShellPath, ""); w.Code != 403 || strings.Contains(w.Body.String(), "<") {
		t.Errorf("a fetch without a session: %d", w.Code)
	}
}

// The gate's page links the manifest wherever it answers (docs/phone.md,
// "As built: pairing by QR"): the browser, with no session, reads the
// manifest from the page the icon is added from, and the icon opens the
// shell whichever page that was.
func TestPhoneShellGate(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	const link = `<link rel="manifest" href="/phone/app/app.webmanifest">`
	for name, f := range map[string]*fakePhone{"pairing": pairingPhone(), "paired, no cookie": pairedPhone()} {
		h := s.PhoneHandler(f)
		for _, c := range []struct {
			path string
			want bool
		}{{PhoneShellPath, true}, {PhoneShellPath + "?x=1", true}, {"/", true}, {"/t/a/b", true}, {"/phone/x", true}, {"/phone/app", true}, {"//phone/app/", true}, {"/phone/app/x", true}} {
			r := httptest.NewRequest("GET", "https://"+phoneHost+c.path, nil)
			r.Host = phoneHost
			navigate(r)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			body := w.Body.String()
			if w.Code != 200 || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyPhonePair, CacheNoStore)) {
				t.Errorf("%s, %s: %d %v", name, c.path, w.Code, w.Header())
			}
			if strings.Contains(body, link) != c.want {
				t.Errorf("%s, %s: manifest linked %v\n%s", name, c.path, !c.want, body)
			}
			if strings.Contains(body, "shell.js") {
				t.Errorf("%s, %s: the gate names the shell's script", name, c.path)
			}
		}
	}
	// A paired phone without a session gets the signin page at the
	// shell's path, whatever query came with it: no link back to loop.
	for _, q := range []string{"", "?x=1", "?q=a%2Fb"} {
		w := doPhone(s.PhoneHandler(pairedPhone()), "GET", PhoneShellPath+q, "", navigate)
		if b := w.Body.String(); !isSignin(b) || strings.Contains(b, "<a ") {
			t.Errorf("signin page for %q:\n%s", q, b)
		}
	}
}

// The shell's files: only at the URL naming their SHA-256, that answer
// pinned and whole; anything else on their paths a 404 under no-store.
// Never under /static/, but the shared ones, which the online pages link
// there too: the same bytes at both.
func TestPhoneShellAssets(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	h := s.PhoneHandler(pairedPhone())
	sh, err := embeddedShell()
	if err != nil {
		t.Fatal(err)
	}
	files := sh.files
	const css, js = "text/css; charset=utf-8", "text/javascript; charset=utf-8"
	types := map[string]string{"attn.js": js, "dialog.js": js, "phone-sheets.css": css, "phone-tokens.css": css, "resume.js": js, "shell-act.js": js, "shell-list.js": js,
		"shell.css": css, "shell.js": js, "toast.js": js, "touch.js": js, "triage.js": js}
	shared := []string{"attn.js", "dialog.js", "phone-sheets.css", "phone-tokens.css", "resume.js", "toast.js", "touch.js", "triage.js"}
	if !slices.Equal(slices.Sorted(maps.Keys(types)), slices.Sorted(maps.Keys(shellFiles))) || len(files) != len(types) {
		t.Fatalf("the shell's files: %v", slices.Sorted(maps.Keys(shellFiles)))
	}
	for name, ctype := range types {
		f := files[name]
		raw, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		if f.sum != hex.EncodeToString(sum[:]) || len(f.sum) != 64 || f.sum != strings.ToLower(f.sum) {
			t.Fatalf("%s: sum %q", name, f.sum)
		}
		base := PhoneShellPath + name
		good := base + "?v=" + f.sum
		otherSum := files["shell.css"].sum
		if name == "shell.css" {
			otherSum = files["shell.js"].sum
		}
		if f.ctype != ctype || shellFiles[name].static != slices.Contains(shared, name) {
			t.Errorf("%s: %+v", name, shellFiles[name])
		}
		for _, c := range []struct {
			why, method, target string
			mods                []func(*http.Request)
		}{
			{"GET", "GET", good, []func(*http.Request){withSession}},
			{"HEAD", "HEAD", good, []func(*http.Request){withSession}},
			{"a range", "GET", good, []func(*http.Request){withSession, header("Range", "bytes=0-3")}},
			{"a conditional", "GET", good, []func(*http.Request){withSession, header("If-None-Match", "*")}},
		} {
			w := doPhone(h, c.method, c.target, "", c.mods...)
			if w.Code != 200 || w.Header().Get("Content-Type") != ctype || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyData, CachePinned)) ||
				w.Header().Get("Content-Range") != "" {
				t.Errorf("%s %s: %d %v", name, c.why, w.Code, w.Header())
			}
			if want := map[bool]string{true: "", false: string(raw)}[c.method == "HEAD"]; w.Body.String() != want {
				t.Errorf("%s %s: %d bytes", name, c.why, w.Body.Len())
			}
		}
		for _, q := range []string{"", "?", "?v=", "?v=" + otherSum, "?v=" + strings.Repeat("0", 64), "?v=" + strings.ToUpper(f.sum), "?v=" + f.sum[:16],
			"?v=" + f.sum + "&v=" + f.sum, "?v=" + f.sum + "&x=1", "?x=1&v=" + f.sum, "?v=" + f.sum + "&", "?V=" + f.sum, "?v=" + f.sum + "%00", "?%76=" + f.sum} {
			w := doPhone(h, "GET", base+q, "", withSession)
			if w.Code != 404 || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyData, CacheNoStore)) || strings.Contains(w.Body.String(), string(raw)) {
				t.Errorf("%s%s: %d %v", base, q, w.Code, w.Header())
			}
			if w := doPhone(h, "HEAD", base+q, "", withSession); w.Code != 404 {
				t.Errorf("HEAD %s%s: %d", base, q, w.Code)
			}
		}
		// A session, as for every static file on the phone.
		if w := doPhone(h, "GET", good, ""); w.Code != 403 {
			t.Errorf("%s without a session: %d", name, w.Code)
		}
		if slices.Contains(shared, name) {
			// Under /static/ too, for the online pages, at its own pinned
			// URL: the same bytes as the shell's.
			u, err := staticURL(name)
			if err != nil {
				t.Fatal(err)
			}
			w := doPhone(h, "GET", u, "", withSession)
			if w.Code != 200 || w.Body.String() != string(raw) || w.Header().Get("Cache-Control") != string(CachePinned) {
				t.Errorf("phone %s: %d %v", u, w.Code, w.Header())
			}
			if w := doPhone(h, "GET", good, "", withSession); w.Body.String() != string(raw) {
				t.Errorf("%s: not the bytes /static/ serves", good)
			}
			continue
		}
		// Never under /static/, on any listener.
		if w := doPhone(h, "GET", "/static/"+name, "", withSession); w.Code != 404 {
			t.Errorf("phone /static/%s: %d", name, w.Code)
		}
		if w := do(s, "GET", "/static/"+name, withCookie); w.Code != 404 {
			t.Errorf("loopback /static/%s: %d", name, w.Code)
		}
		if _, err := staticURL(name); err == nil {
			t.Errorf("/static/ pins %s", name)
		}
	}
}

// phone-sheets.css is the phone's alone, every rule under
// body[data-phone], and fetches nothing. The rules it says again for the
// shell, under :where() so they weigh nothing on the online pages, are
// app.css's own: each declaration is one of an unscoped rule there for
// the same name. And app.css keeps no phone rule for the names that
// moved, so each is in one place.
func TestPhoneSheets(t *testing.T) {
	t.Parallel()
	read := func(name string) (string, []cssRule) {
		b, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		rules, err := cssRules(string(b))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return string(b), rules
	}
	raw, sheets := read("phone-sheets.css")
	if code := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(raw, ""); strings.Contains(code, "url(") || strings.Contains(code, "@import") || strings.Contains(code, "!important") {
		t.Error("phone-sheets.css fetches, or says !important")
	}
	_, app := read("app.css")
	has := func(sel string, d [2]string) bool {
		for _, r := range app {
			if r.at != "" || !slices.Contains(r.decls, d) {
				continue
			}
			for _, one := range strings.Split(strings.ReplaceAll(r.sel, "dialog:is(#unsub, #attn)", "dialog#attn"), ", ") {
				if one == sel || one == sel[strings.LastIndexByte(sel, ' ')+1:] {
					return true
				}
			}
		}
		return false
	}
	const base = ":where(body[data-phone]) "
	n := 0
	for _, r := range sheets {
		sel, again := strings.CutPrefix(r.sel, base)
		if !again {
			// The lists' motion is keyed on the root too, which carries
			// data-phone as the body does.
			for _, one := range regexp.MustCompile(`, (?:html|body|:root)`).Split(r.sel, -1) {
				if !strings.Contains(one, "[data-phone]") && !strings.HasPrefix(r.at, "@keyframes") {
					t.Errorf("%q isn't under body[data-phone]", r.sel)
				}
			}
			continue
		}
		if strings.HasPrefix(sel, ":where(") {
			continue // box-sizing and touch-action, app.css's for every element and button
		}
		for _, d := range r.decls {
			n++
			if !has(sel, d) {
				t.Errorf("app.css has no unscoped %s { %s: %s }", sel, d[0], d[1])
			}
		}
	}
	if n < 50 {
		t.Errorf("%d declarations read", n)
	}
	for _, r := range app {
		if strings.Contains(r.sel, "data-phone") && !strings.HasPrefix(r.sel, ":root[data-phone] #status") &&
			(strings.Contains(r.sel, "dialog.sheet") || strings.Contains(r.sel, "#attn") || strings.Contains(r.sel, "#status")) {
			t.Errorf("app.css still has %q", r.sel)
		}
	}
}

// webStatic is a file of web/static as the repository holds it.
func webStatic(name string) ([]byte, error) {
	return assets.Static.ReadFile("static/" + name)
}

// The manifest: a Pairing route, fixed public bytes, and no Home Screen
// exemption: a request that doesn't say it is the page's own is refused
// as on any other route (iOS sends it same-origin).
func TestPhoneManifest(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	var m map[string]string
	if err := json.Unmarshal([]byte(phoneManifest), &m); err != nil ||
		!maps.Equal(m, map[string]string{"name": "pneu", "short_name": "pneu", "start_url": "/phone/app/", "scope": "/", "display": "standalone"}) {
		t.Fatalf("manifest %v %v", m, err)
	}
	dest := header("Sec-Fetch-Dest", "manifest")
	for name, c := range map[string]struct {
		f    *fakePhone
		mods []func(*http.Request)
	}{
		"pairing":           {pairingPhone(), []func(*http.Request){dest}},
		"paired":            {pairedPhone(), []func(*http.Request){withSession, dest}},
		"paired, no cookie": {pairedPhone(), []func(*http.Request){dest}},
	} {
		w := doPhone(s.PhoneHandler(c.f), "GET", PhoneManifestPath, "", c.mods...)
		if w.Code != 200 || w.Body.String() != phoneManifest || w.Header().Get("Content-Type") != "application/manifest+json" ||
			!maps.Equal(pinned(w.Header()), wantHeaders(PolicyData, CacheRevalidate)) {
			t.Errorf("%s: %d %v %q", name, w.Code, w.Header(), w.Body)
		}
	}
	h := s.PhoneHandler(pairedPhone())
	for name, mods := range map[string][]func(*http.Request){
		"no Sec-Fetch-Site":   {withSession, dest, func(r *http.Request) { r.Header.Del("Sec-Fetch-Site") }},
		"none":                {withSession, dest, header("Sec-Fetch-Site", "none")},
		"none, a navigation":  {withSession, navigate},
		"same-site":           {withSession, dest, header("Sec-Fetch-Site", "same-site")},
		"cross-site":          {withSession, dest, header("Sec-Fetch-Site", "cross-site")},
		"two Sec-Fetch-Site":  {withSession, dest, func(r *http.Request) { r.Header.Add("Sec-Fetch-Site", "same-origin") }},
		"HEAD":                {withSession, dest},
		"with Service-Worker": {withSession, sw},
	} {
		method := "GET"
		if name == "HEAD" {
			method = "HEAD"
		}
		if w := doPhone(h, method, PhoneManifestPath, "", mods...); w.Code < 400 || strings.Contains(w.Body.String(), "standalone") {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	for _, rt := range Routes {
		if rt.Pattern == PhoneManifestPath && (rt.HomeScreen || !rt.Pairing || !rt.PhoneOnly) {
			t.Errorf("manifest route %+v", rt)
		}
	}
}

// The shell's worker script: only to a browser's worker fetch, under
// phone-shell-worker and no-store, never Service-Worker-Allowed; the
// script with this listener's manifest in it.
func TestPhoneShellWorker(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	h := s.PhoneHandler(pairedPhone())
	want, err := s.currentShell().workerScript(phoneOrigin)
	if err != nil {
		t.Fatal(err)
	}
	w := doPhone(h, "GET", PhoneShellWorkerPath, "", withSession, sw)
	if w.Code != 200 || w.Body.String() != string(want) || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyPhoneShellWorker, CacheNoStore)) ||
		w.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || w.Header().Get("Service-Worker-Allowed") != "" {
		t.Fatalf("worker: %d %v", w.Code, w.Header())
	}
	for name, c := range map[string]struct {
		method, target string
		mods           []func(*http.Request)
	}{
		"no Service-Worker":   {"GET", PhoneShellWorkerPath, []func(*http.Request){withSession}},
		"Service-Worker: x":   {"GET", PhoneShellWorkerPath, []func(*http.Request){withSession, sw, header("Service-Worker", "x")}},
		"two Service-Workers": {"GET", PhoneShellWorkerPath, []func(*http.Request){withSession, sw, func(r *http.Request) { r.Header.Add("Service-Worker", "script") }}},
		"no session":          {"GET", PhoneShellWorkerPath, []func(*http.Request){sw}},
		"a navigation":        {"GET", PhoneShellWorkerPath, []func(*http.Request){withSession, navigate}},
		"a launch's header":   {"GET", PhoneShellWorkerPath, []func(*http.Request){withSession, sw, navigate}},
		"a query":             {"GET", PhoneShellWorkerPath + "?x", []func(*http.Request){withSession, sw}},
		"an empty query":      {"GET", PhoneShellWorkerPath + "?", []func(*http.Request){withSession, sw}},
		"an escaped letter":   {"GET", "/phone/app/%77orker.js", []func(*http.Request){withSession, sw}},
		"a dot segment":       {"GET", "/phone/app/./worker.js", []func(*http.Request){withSession, sw}},
		"HEAD":                {"HEAD", PhoneShellWorkerPath, []func(*http.Request){withSession, sw}},
		"another site":        {"GET", PhoneShellWorkerPath, []func(*http.Request){withSession, sw, header("Sec-Fetch-Site", "same-site")}},
	} {
		if w := doPhone(h, c.method, c.target, "", c.mods...); w.Code < 400 || strings.Contains(w.Body.String(), "use strict") {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}

// workerManifest is the manifest a served shell worker script carries.
func workerManifest(t *testing.T, script string) shellManifest {
	t.Helper()
	const lead = "var SHELL = "
	i := strings.Index(script, lead)
	j := strings.Index(script[i+1:], ";\n")
	if i < 0 || j < 0 || strings.Count(script, lead) != 1 {
		t.Fatalf("no manifest in the script:\n%s", script)
	}
	var m shellManifest
	dec := json.NewDecoder(strings.NewReader(script[i+len(lead) : i+1+j]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("the manifest: %v", err)
	}
	return m
}

// The manifest in the worker script: each URL's hash is the hash of what
// that URL serves to a session, the document's headers are what the
// server sends with it (less the process's instance), the same bytes on
// every request, and a new version when any shell byte changes.
// The marks the shell draws along their stroke (shell.css, shell-act.js
// drawPull) are base.html's "mark" with each path's length 1, so that an
// offset of 1 is none of a wall and 0 all of it: the navigation row's, and
// the empty list's ink over its faint copy, which is the mark as the
// launch image draws it. The line under the title has none.
func TestShellMarkTraced(t *testing.T) {
	t.Parallel()
	mark, err := markSource()
	if err != nil {
		t.Fatal(err)
	}
	b, err := templateFS.ReadFile("templates/base.html")
	if err != nil {
		t.Fatal(err)
	}
	_, traced, ok := strings.Cut(string(b), `{{define "mark-traced"}}`)
	traced, _, ok2 := strings.Cut(traced, "{{end}}")
	if !ok || !ok2 || strings.Count(mark, `<path d="`) != 2 || traced != strings.ReplaceAll(mark, `<path d="`, `<path pathLength="1" d="`) {
		t.Fatalf("mark-traced isn't mark with each path's length 1:\n%s", traced)
	}
	sh, err := embeddedShell()
	if err != nil {
		t.Fatal(err)
	}
	body := string(sh.page)
	for _, want := range []string{
		`<div id="nav-mark"><svg class="mark" viewBox="0 0 15 15">` + traced + `</svg></div>`,
		`<p id="sync"><span id="launch"></span></p>`,
		`<svg class="empty-mark" aria-hidden="true" viewBox="0 0 15 15">` + mark + `<g id="ink">` + traced + `</g></svg>`,
	} {
		if strings.Count(body, want) != 1 {
			t.Errorf("the shell lacks %s", want)
		}
	}
	// Two marks traced, two paths each, and the toast's ring and tick.
	if strings.Count(body, `pathLength="1"`) != 6 {
		t.Errorf("the shell has %d paths of length 1", strings.Count(body, `pathLength="1"`))
	}
}

// The marks' motion is none under Reduce Motion (docs/phone-local.md "As
// built: 3c"): every rule keyed by what moves (data-mark, data-pull, set
// by shell.js say) and every rule that runs one of the marks' animations
// is under prefers-reduced-motion: no-preference, so with Reduce Motion a
// pull draws its mark by its distance alone, and nothing retraces, pops,
// fades or draws itself.
func TestShellMarkMotion(t *testing.T) {
	t.Parallel()
	var rules []cssRule
	for _, name := range []string{"phone-sheets.css", "shell.css"} {
		b, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		more, err := cssRules(string(b))
		if err != nil {
			t.Fatal(err)
		}
		rules = append(rules, more...)
	}
	const moving = "@media (prefers-reduced-motion: no-preference)"
	keyed, animated := 0, 0
	for _, r := range rules {
		if strings.HasPrefix(r.at, "@keyframes") {
			continue
		}
		anim := strings.Contains(r.last("animation"), "mark-")
		if strings.Contains(r.sel, "[data-mark") || strings.Contains(r.sel, "[data-pull]") {
			keyed++
			if r.at != moving {
				t.Errorf("%q is under %q", r.sel, r.at)
			}
		}
		if anim {
			animated++
			if r.at != moving {
				t.Errorf("%q animates the mark under %q", r.sel, r.at)
			}
		}
	}
	if keyed == 0 || animated < 5 {
		t.Errorf("%d rules keyed by the marks' motion, %d animating them", keyed, animated)
	}
}

func TestShellWorkerManifest(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	h := s.PhoneHandler(pairedPhone())
	script := doPhone(h, "GET", PhoneShellWorkerPath, "", withSession, sw).Body.String()
	for range 3 {
		if again := doPhone(h, "GET", PhoneShellWorkerPath, "", withSession, sw).Body.String(); again != script {
			t.Fatal("the script differs between requests")
		}
	}
	m := workerManifest(t, script)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(m.Version) {
		t.Errorf("version %q", m.Version)
	}
	sum := func(b []byte) string { x := sha256.Sum256(b); return hex.EncodeToString(x[:]) }

	// The document, as a launch gets it and as the worker's install does.
	for _, mods := range [][]func(*http.Request){{withSession, navigate}, {withSession}} {
		w := doPhone(h, "GET", PhoneShellPath, "", mods...)
		if w.Code != 200 || m.Document.URL != PhoneShellPath || m.Document.SHA256 != sum(w.Body.Bytes()) || m.Document.Type != w.Header().Get("Content-Type") {
			t.Fatalf("document %+v against %d %v", m.Document, w.Code, w.Header())
		}
		served := w.Header().Clone()
		for _, k := range []string{InstanceHeader, "Content-Length", "Content-Type"} {
			served.Del(k)
		}
		injected := http.Header{}
		for _, kv := range m.Document.Headers {
			injected.Add(kv[0], kv[1])
		}
		if len(served) != len(injected) {
			t.Errorf("headers: served %v, injected %v", served, injected)
		}
		for k, v := range served {
			if !slices.Equal(injected[k], v) {
				t.Errorf("header %s: served %q, injected %q", k, v, injected[k])
			}
		}
		if injected.Get(PolicyHeader) != string(PolicyPhoneShell) || injected.Get("Cache-Control") != string(CacheNoStore) ||
			injected.Get("Content-Security-Policy") != phoneShellCSP(phoneOrigin) || injected.Get(InstanceHeader) != "" {
			t.Errorf("injected %v", injected)
		}
	}
	// Each file at its URL, and exactly the shell's files.
	var names []string
	for _, f := range m.Files {
		w := doPhone(h, "GET", f.URL, "", withSession)
		if w.Code != 200 || f.SHA256 != sum(w.Body.Bytes()) || f.Type != w.Header().Get("Content-Type") || f.Headers != nil {
			t.Errorf("file %+v against %d %v", f, w.Code, w.Header())
		}
		names = append(names, strings.TrimPrefix(f.URL[:strings.IndexByte(f.URL, '?')], PhoneShellPath))
	}
	if !slices.Equal(names, []string{"attn.js", "dialog.js", "phone-sheets.css", "phone-tokens.css", "resume.js", "shell-act.js", "shell-list.js", "shell.css",
		"shell.js", "toast.js", "touch.js", "triage.js"}) || !slices.Equal(names, slices.Sorted(maps.Keys(shellFiles))) {
		t.Errorf("files %v", names)
	}

	// Another listener's origin: its own policy, so its own version.
	sh := s.currentShell()
	other, err := sh.manifest("https://other.tailnet-example.ts.net:7321")
	if err != nil || other.Version == m.Version || other.Document.SHA256 != m.Document.SHA256 {
		t.Errorf("another origin: %v %v", other.Version, err)
	}

	// The worker script's own headers are part of the version: a repaired
	// policy is new script bytes, which the browser installs.
	own, err := classHeaders(PolicyPhoneShellWorker, phoneOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if mw, err := sh.manifestWith(phoneOrigin, own); err != nil || mw.Version != m.Version {
		t.Errorf("the version isn't made with the worker's own headers: %v", err)
	}
	ownHeaders := http.Header{}
	for _, kv := range own {
		ownHeaders.Add(kv[0], kv[1])
	}
	if ownHeaders.Get("Content-Security-Policy") != phoneShellWorkerCSP || ownHeaders.Get(PolicyHeader) != string(PolicyPhoneShellWorker) {
		t.Errorf("the worker's own headers %v", ownHeaders)
	}
	for i := range own {
		changed := slices.Clone(own)
		changed[i][1] += " "
		if mw, err := sh.manifestWith(phoneOrigin, changed); err != nil || mw.Version == m.Version {
			t.Errorf("%s changed: the same version", own[i][0])
		}
	}

	// A changed byte in any shell file: a new version, the document and
	// that file hashed again, and the old URL no longer served.
	for _, name := range slices.Sorted(maps.Keys(shellFiles)) {
		raw := map[string][]byte{}
		for n, f := range sh.files {
			raw[n] = f.raw
		}
		raw[name] = append(slices.Clone(raw[name]), '\n')
		next, err := buildShell(raw)
		if err != nil {
			t.Fatal(err)
		}
		s.shell.Store(next)
		got := doPhone(h, "GET", PhoneShellWorkerPath, "", withSession, sw).Body.String()
		nm := workerManifest(t, got)
		if got == script || nm.Version == m.Version || nm.Document.SHA256 == m.Document.SHA256 {
			t.Errorf("%s changed: version %s", name, nm.Version)
		}
		for i, f := range nm.Files {
			if changed := f.SHA256 != m.Files[i].SHA256; changed != strings.HasPrefix(f.URL, PhoneShellPath+name+"?") {
				t.Errorf("%s changed: %s", name, f.URL)
			}
		}
		if w := doPhone(h, "GET", m.Document.URL, "", withSession); sum(w.Body.Bytes()) != nm.Document.SHA256 {
			t.Errorf("%s changed: the document served isn't the one listed", name)
		}
		s.shell.Store(sh)
	}
	if again := doPhone(h, "GET", PhoneShellWorkerPath, "", withSession, sw).Body.String(); again != script {
		t.Error("the embedded shell again isn't the same script")
	}

	// A build missing any one of the files is no shell.
	for _, name := range slices.Sorted(maps.Keys(shellFiles)) {
		raw := map[string][]byte{}
		for n, f := range sh.files {
			if n != name {
				raw[n] = f.raw
			}
		}
		if _, err := buildShell(raw); err == nil {
			t.Errorf("a shell without %s", name)
		}
	}
}

// The shipped worker, read: one place for the manifest; the three
// listeners and no other; nothing that loads code, keeps anything but
// Cache Storage, talks to another context or reads a request's body or
// headers; a fetch only of a listed URL or of the launch as it came. And
// the script as served parses.
func TestShellWorkerScript(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("templates/shell-worker.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(src), shellWorkerMark) != 1 {
		t.Fatalf("the manifest's place appears %d times", strings.Count(string(src), shellWorkerMark))
	}
	code := stripComments(string(src))
	for _, bad := range []string{"importScripts", "import(", "eval", "Function(", "setTimeout(", "XMLHttpRequest", "WebSocket", "EventSource", "sendBeacon",
		"indexedDB", "localStorage", "sessionStorage", "BroadcastChannel", "postMessage", "MessageChannel", "Worker(", "self.on", "onfetch", "onmessage",
		"'message'", "'push'", "'notificationclick'", "'sync'", "'periodicsync'", "'pushsubscriptionchange'", "showNotification", "openWindow",
		"clone(", "r.body", "request.body", "r.headers", "request.headers", "formData", ".json(", ".text(", ".blob(",
		"http:", "https:", "'/", "\"/", "innerHTML"} {
		if strings.Contains(code, bad) {
			t.Errorf("the shell's worker says %q", bad)
		}
	}
	var got []string
	for _, l := range regexp.MustCompile(`addEventListener\('([a-z]+)'`).FindAllStringSubmatch(code, -1) {
		got = append(got, l[1])
	}
	if strings.Join(got, ",") != "install,activate,fetch" || strings.Count(code, "addEventListener") != 3 {
		t.Errorf("listeners %v", got)
	}
	if n := strings.Count(code, "fetch("); n != 2 ||
		!strings.Contains(code, "fetch(url, { cache: 'no-store', credentials: 'same-origin', redirect: 'manual' })") ||
		!strings.Contains(code, "  return fetch(request);\n}") {
		t.Errorf("fetch( %d times, or not as listed", n)
	}
	if strings.Count(code, ".unregister()") != 1 || strings.Count(code, ".update()") != 1 {
		t.Error("the worker unregisters or updates more than once")
	}
	for _, want := range []string{
		"if (r.method !== 'GET') return;",
		"if (r.url === DOC_URL) {",
		"if (r.mode !== 'navigate' || r.destination !== 'document') return;",
		"var f = FILES.get(r.url);",
		"if (!f || r.mode === 'navigate') return;",
		"crypto.subtle.digest('SHA-256', buf)",
		"caches.match(url, { cacheName: CACHE })",
		"n.indexOf(PREFIX) === 0 && n !== CACHE",
		"await self.skipWaiting();",
		"await self.clients.claim();",
		"if (!r.buf) return Response.error();",
		"if (r.buf) await store(url, r.buf);",
		"if (v.doc) return new Response(v.doc,",
		"if (v === WRONG) {",
		"await self.registration.unregister();",
		"e.waitUntil(answered.then(checkUpdate, checkUpdate));",
		"try { await caches.delete(CACHE); }",
		"[['Content-Type', SHELL.document.type]].concat(SHELL.document.headers)",
		"[['Content-Type', f.type], ['Cache-Control', 'no-store'], ['X-Content-Type-Options', 'nosniff']]",
	} {
		if !strings.Contains(code, want) {
			t.Errorf("the shell's worker lacks %q", want)
		}
	}
	// The script as a listener serves it parses (node, where installed).
	node, err := exec.LookPath("node")
	if err != nil {
		t.Log("node not installed: the served script isn't parsed")
		return
	}
	s := phoneServer(t)
	served := doPhone(s.PhoneHandler(pairedPhone()), "GET", PhoneShellWorkerPath, "", withSession, sw).Body.Bytes()
	path := filepath.Join(t.TempDir(), "worker.js")
	if err := os.WriteFile(path, served, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, "--check", path).CombinedOutput(); err != nil {
		t.Errorf("the served script doesn't parse: %v\n%s", err, out)
	}
}

// The phone origin's two worker pairs are one line in each page script
// that polices registrations, the same in all three and the same as the
// server's paths; no other static script names the shell's path, but
// triage.js, once, as the way back there. And
// the shell's script reads nothing of its URL, draws only text and
// registers only the shell's pair.
func TestWorkerPairsAgree(t *testing.T) {
	t.Parallel()
	want := "[['" + PhoneWorkerPath + "', '" + PhoneWorkerScope + "'], ['" + PhoneShellWorkerPath + "', '" + PhoneShellPath + "']]"
	line := regexp.MustCompile(`(?m)^\s*var WORKER_PAIRS = (.*);$`)
	for _, name := range []string{"notify.js", "app.js", "shell.js"} {
		b, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		m := line.FindAllStringSubmatch(string(b), -1)
		if len(m) != 1 || m[0][1] != want {
			t.Errorf("%s: WORKER_PAIRS %v, want %s", name, m, want)
		}
	}
	scripts, err := fs.Glob(assets.Static, "static/*.js")
	if err != nil || len(scripts) < 10 {
		t.Fatalf("static scripts: %d, %v", len(scripts), err)
	}
	for _, name := range scripts {
		b, err := fs.ReadFile(assets.Static, name)
		if err != nil {
			t.Fatal(err)
		}
		switch name {
		case "static/notify.js", "static/app.js", "static/shell.js":
			continue
		}
		if name == "static/triage.js" {
			if strings.Count(string(b), "\n  var SHELL_PATH = '"+PhoneShellPath+"';\n") != 1 {
				t.Errorf("triage.js's SHELL_PATH isn't %s", PhoneShellPath)
			}
			b = []byte(strings.Replace(string(b), "'"+PhoneShellPath+"'", "", 1))
		}
		if strings.Contains(string(b), "/phone/app/") {
			t.Errorf("%s names the shell's path", name)
		}
	}
	// Mail is kept in one place, the copy's database, and goes nowhere
	// else: none of the three scripts names another store or another way
	// out; shell-list.js and shell-act.js none of the caches nor the
	// worker, and shell-list.js not the network. shell-act.js has the
	// tab's storage and the event stream, each counted below.
	bad := []string{"location.hash", "location.search", "location.href", "location.pathname", "location.assign",
		"location =", "window.open", "innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "XMLHttpRequest", "deleteDatabase",
		"localStorage", "sessionStorage", "caches.open", "caches.match", "caches.put", "eval", "Function(", ".hidden", "document.cookie",
		"sendBeacon", "BroadcastChannel", "postMessage", "WebSocket", "EventSource", "cookieStore", "MessageChannel", "SharedWorker"}
	for name, more := range map[string][]string{"shell.js": nil, "shell-list.js": {"caches", "fetch(", "serviceWorker", "location"},
		"shell-act.js": {"caches", "serviceWorker", "location", "indexedDB", "pneuList", "history", "X-Pneu-Window"}} {
		b, err := webStatic(name)
		if err != nil {
			t.Fatal(err)
		}
		code := stripComments(string(b))
		for _, w := range append(slices.Clone(bad), more...) {
			if name == "shell-act.js" && (w == "sessionStorage" || w == "EventSource") || name == "shell.js" && w == "location.assign" {
				continue
			}
			if strings.Contains(code, w) {
				t.Errorf("%s says %q", name, w)
			}
		}
	}
	act, err := webStatic("shell-act.js")
	if err != nil {
		t.Fatal(err)
	}
	code := stripComments(string(act))
	for want, n := range map[string]int{"window.sessionStorage": 1, "sessionStorage": 1, "new EventSource('/events')": 1, "EventSource": 1, "fetch(": 2,
		"fetch(path, { method: 'HEAD', cache: 'no-store', credentials: 'same-origin', redirect: 'manual', signal: ctl.signal })": 1, "touch.FROM_KEY, from": 1,
		"fetch(url, { method: 'POST', cache: 'no-store', credentials: 'same-origin', redirect: 'manual',": 1, "setTimeout(function () { ctl.abort(); }, WRITE_MS)": 1,
		"var WRITE_MS = 40000;": 1, "write('/tag', ": 1, "write('/attention', ": 1, "write('/attention/rule', ": 1, "attempt('/tag', ": 1, "send('/sync', '')": 1,
		"send(": 4, "attempt(": 3, "page.visit('/search?q=' + encodeURIComponent(q), 'Search needs a connection.');": 1,
		"page.visit('/' + view, 'This list needs a connection.');": 1, "page.visit(": 2, "postSync()": 3} {
		if got := strings.Count(code, want); got != n {
			t.Errorf("shell-act.js says %q %d times, want %d", want, got, n)
		}
	}
	// The tab's storage under the online pages' keys and no other.
	var keys []string
	for _, m := range regexp.MustCompile(`\b(get|set|remove)Item\(([^,)]*)`).FindAllStringSubmatch(code, -1) {
		keys = append(keys, m[2])
	}
	slices.Sort(keys)
	if got := strings.Join(slices.Compact(keys), " "); got != "FLASH_KEY SYNC_KEY UNDO_KEY k touch.FROM_KEY touch.SHELL_KEY" ||
		!strings.Contains(code, "[UNDO_KEY, FLASH_KEY, SYNC_KEY, touch.FROM_KEY, touch.POP_KEY, touch.SHELL_KEY].forEach(function (k) { s.removeItem(k); });") {
		t.Errorf("shell-act.js's storage keys: %s", got)
	}
	app, err := webStatic("app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"UNDO_KEY = 'pneu:undo'", "FLASH_KEY = 'pneu:flash'", "SYNC_KEY = 'pneu:phone-sync'"} {
		if !strings.Contains(code, "var "+k+";") || !strings.Contains(string(app), k+";") {
			t.Errorf("shell-act.js and app.js don't both say %s", k)
		}
	}
	b, err := webStatic("shell.js")
	if err != nil {
		t.Fatal(err)
	}
	code = stripComments(string(b))
	for _, want := range []string{
		"if (navigator.standalone !== true) return false;",
		"if (ref === '') return true;",
		"return new URL(ref).origin === origin;",
		"var SHELL_WORKER = WORKER_PAIRS[1];",
		"sw.register(SHELL_WORKER[0], { scope: SHELL_WORKER[1], updateViaCache: 'none' })",
		"return reg.update();",
		"if (fingers > 0 || !want && (!next || going)) return;",
		"to = x && tri.threadPath(x.row.url);",
		"if (to) go(to, true, 'This thread needs a connection.');",
		"visit(a.getAttribute('href'), 'This list needs a connection.');",
		"if (tri.listURL(to) === to) go(to, false, line);",
		"var COMPOSE = '/compose';",
		"function write() { go(COMPOSE, false, 'A new message needs a connection.'); }",
		"location.assign(w.to);",
		".textContent = ",
		"var SHELL_NUMBER = 1;",
		"fetch(url, { cache: 'no-store', credentials: 'same-origin', redirect: 'manual', headers: headers, signal: ctl.signal })",
		"var timer = setTimeout(function () { ctl.abort(); }, FETCH_MS);",
		"var FETCH_MS = 20000;",
		"ask(CHECKIN, {}, MAX_ANSWER)",
		"ask(SHELL_WORKER[0], { 'Service-Worker': 'script' }, 0)",
		"ask(SNAPSHOT_PATH, {}, SNAPSHOT_MAX)",
		"var SNAPSHOT_PATH = '/phone/snapshot';",
		"return k.indexOf('pneu-shell-') === 0;",
		"return r.scope === origin + SHELL_WORKER[1];",
		"next = function () { location.replace('/'); };",
		"if (typeof module === 'object' && module.exports) {",
	} {
		if !strings.Contains(code, want) {
			t.Errorf("shell.js lacks %q", want)
		}
	}
	// Its one request, for the check-in, the worker script's probe and the
	// snapshot; the database only through shell-list.js; the shell's
	// caches only listed and deleted; one way to leave the page each, a
	// reload, retiring's move to / and what a tap asked for (go: a row, a
	// list, compose's one path); the
	// history entry's state its scroll alone.
	for want, n := range map[string]int{"fetch(": 1, "ask(": 4, "indexedDB": 0, "caches.": 2, "location.replace(": 1, "location.reload(": 1, "location.assign(": 1, " go(": 4,
		"history.": 2, "history.replaceState({ scroll: y }, '')": 1,
		".unregister()": 2} {
		if got := strings.Count(code, want); got != n {
			t.Errorf("shell.js says %q %d times, want %d", want, got, n)
		}
	}
	// Retiring waits for the register and update chain, unregisters,
	// deletes the shell's caches, and forgets the mark last, before it
	// moves.
	if !regexp.MustCompile(`eraseCopy\(\)\.then\(function \(\) \{\s*return registering;\s*\}\)\.then\(unregisterShell\)\.then\(deleteCaches\)\.then\(forgetMark\)\.then\(`).MatchString(code) {
		t.Error("shell.js doesn't retire in order")
	}
	// Refused, it returns before anything else; admitted, its first act
	// is the mark shell.css shows main from.
	if !regexp.MustCompile(`if \(!admitted\(\)\) return;\s*document\.documentElement\.setAttribute\('data-admitted', ''\);`).MatchString(code) {
		t.Error("shell.js doesn't mark the root right after admitting")
	}
	if strings.Count(code, ".register(") != 1 {
		t.Error("shell.js registers more than its own worker")
	}
}

// WorkerGate answers Service-Worker for exactly its two paths: the flag
// on a third route, in a test's table, gates nothing in.
func TestShellWorkerGate(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		target string
		ok     bool
	}{
		{PhoneWorkerPath, true}, {PhoneShellWorkerPath, true},
		{"/phone/app/third.js", false}, {PhoneShellPath, false}, {PhoneManifestPath, false}, {"/phone/app/shell.js", false},
		{"/phone/app/worker.js/", false}, {"//phone/app/worker.js", false},
	} {
		r := phoneReqTo(c.target)
		sw(r)
		if got := WorkerGate(r, true); got != c.ok {
			t.Errorf("phone %s: %v", c.target, got)
		}
		if WorkerGate(r, false) {
			t.Errorf("off the phone %s: let through", c.target)
		}
	}
	// As sent means origin-form: a request target naming a scheme, a host
	// or userinfo is another spelling, whatever its path.
	for _, target := range []string{"https://" + phoneHost + PhoneShellWorkerPath, "http://" + phoneHost + PhoneWorkerPath, "https://u@" + phoneHost + PhoneShellWorkerPath, "x:" + PhoneShellWorkerPath} {
		r, err := http.NewRequest("GET", target, nil)
		if err != nil {
			t.Fatal(err)
		}
		sw(r)
		if WorkerGate(r, true) {
			t.Errorf("%s: let through", target)
		}
	}
	s := phoneServer(t)
	routes := slices.Clone(Routes)
	third := Route{Method: "GET", Pattern: "/phone/app/third.js", PhoneOnly: true, Worker: true, Cache: CacheNoStore,
		Types: map[Policy][]string{PolicyPhoneShellWorker: {"text/javascript"}, PolicyData: {"text/plain"}}, Handler: handler((*Server).phoneShellWorker)}
	routes = append(routes, third)
	for i := range routes {
		if routes[i].Pattern == "/phone/pair.css" {
			routes[i].Worker = true
		}
	}
	h := s.phoneHandler(pairedPhone(), routes)
	for _, target := range []string{"/phone/app/third.js", "/phone/pair.css"} {
		for name, mods := range map[string][]func(*http.Request){"with Service-Worker": {withSession, sw}, "without": {withSession}} {
			if w := doPhone(h, "GET", target, "", mods...); w.Code != 404 || strings.Contains(w.Body.String(), "use strict") {
				t.Errorf("a third flagged route %s, %s: %d", target, name, w.Code)
			}
		}
	}
	// The two real ones still answer through that table.
	for _, p := range []string{PhoneWorkerPath, PhoneShellWorkerPath} {
		if w := doPhone(h, "GET", p, "", withSession, sw); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

// The shell's routes are the phone's alone: loopback, the peer listener and
// a client daemon's matcher answer none of them.
func TestPhoneShellOnlyOnPhone(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	sh, err := embeddedShell()
	if err != nil {
		t.Fatal(err)
	}
	files := sh.files
	targets := []string{PhoneShellPath, PhoneManifestPath, PhoneShellWorkerPath, PhoneCheckinPath, PhoneSnapshotPath}
	for name, f := range files {
		targets = append(targets, shellAssetURL(f, name))
	}
	client := ClientRoutes(func(*Route) http.Handler { return http.NotFoundHandler() })
	for _, target := range targets {
		for name, mod := range map[string]func(*http.Request){
			"loopback":                      withCookie,
			"loopback, with Service-Worker": func(r *http.Request) { withCookie(r); sw(r) },
		} {
			if w := do(s, "GET", target, mod); w.Code != 404 {
				t.Errorf("%s %s: %d", name, target, w.Code)
			}
		}
		if w := doPeer(s.PeerHandler(newGuard()), "GET", target, "", nil); w.Code != 404 {
			t.Errorf("peer %s: %d", target, w.Code)
		}
		r := httptest.NewRequest("GET", target, nil)
		if _, pat := client.Handler(r); pat != "" || RouteOf(r) != nil {
			t.Errorf("client %s: matched %q", target, pat)
		}
	}
}

// The shell and its files are one URL each: another spelling of the path,
// or a query on the shell, is a 404 to a session, never the document or a
// pinned answer.
func TestPhoneShellOneURL(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	h := s.PhoneHandler(pairedPhone())
	sh, err := embeddedShell()
	if err != nil {
		t.Fatal(err)
	}
	files := sh.files
	v := "?v=" + files["shell.css"].sum
	for _, target := range []string{
		PhoneShellPath + "?x=1", PhoneShellPath + "?", "/phone/%61pp/",
		"/phone/app/shell%2Ecss" + v, "/phone/%61pp/shell.css" + v,
	} {
		w := doPhone(h, "GET", target, "", withSession)
		if w.Code != 404 || w.Header().Get("Cache-Control") != string(CacheNoStore) || strings.Contains(w.Body.String(), "<html") {
			t.Errorf("%s: %d %q", target, w.Code, w.Header().Get("Cache-Control"))
		}
	}
	if w := doPhone(h, "GET", PhoneShellPath+"shell.css"+v, "", withSession); w.Code != 200 || w.Header().Get("Cache-Control") != string(CachePinned) {
		t.Errorf("the file at its URL: %d %q", w.Code, w.Header().Get("Cache-Control"))
	}
}

// The checker holds phone-shell to the shell's route on the phone, and
// refuses it everywhere else.
func TestPhoneShellClassOnlyOnItsRoute(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	w := doPhone(s.PhoneHandler(pairedPhone()), "GET", PhoneShellPath, "", withSession)
	if w.Code != 200 || w.Header().Get(PolicyHeader) != string(PolicyPhoneShell) {
		t.Fatalf("shell: %d %v", w.Code, w.Header())
	}
	var shell, list *Route
	for i := range Routes {
		switch Routes[i].Pattern {
		case phoneShellPattern:
			shell = &Routes[i]
		case "/{$}":
			list = &Routes[i]
		}
	}
	r := phoneReqTo(PhoneShellPath)
	phone := Checker{Phone: true, Origin: phoneOrigin}
	if err := phone.Check(shell, 200, w.Header(), r); err != nil {
		t.Errorf("the checker refused the shell: %v", err)
	}
	if err := phone.Check(list, 200, w.Header(), r); err == nil {
		t.Error("the checker took phone-shell on the list's route")
	}
	if err := (Checker{Origin: s.Auth.Origin}).Check(shell, 200, w.Header(), r); err == nil {
		t.Error("the checker took phone-shell off the phone")
	}
}
