package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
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
	page, err := shellPage()
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range bodies {
		if b != string(page) {
			t.Fatalf("shell %d isn't the one document:\n%s", i, b)
		}
	}
	body := string(page)
	for _, bad := range []string{"personal", "work", "robin", phoneHost, "host.tailnet", "https:", "data-", mail.view.epoch, empty.view.epoch, "iphone", "ipad", "/static/", control.Instance()} {
		if strings.Contains(body, bad) {
			t.Errorf("the shell says %q", bad)
		}
	}
	files, err := shellAssets()
	if err != nil {
		t.Fatal(err)
	}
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
		`<link rel="stylesheet" href="/phone/app/shell.css?v=` + files["shell.css"].sum + `">`,
		`<script src="/phone/app/shell.js?v=` + files["shell.js"].sum + `"></script>`,
		`<a href="/">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the shell lacks %s", want)
		}
	}
	if strings.Count(body, "<script") != 1 || strings.Count(body, "apple-touch-startup-image") != 2*len(launchSizes) {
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

// The gate's page links the manifest only when it answers for the
// shell's own path: Safari, with no session, reads the manifest from
// there when the icon is added. Nowhere else.
func TestPhoneShellGate(t *testing.T) {
	s := phoneServer(t)
	const link = `<link rel="manifest" href="/phone/app/app.webmanifest">`
	for name, f := range map[string]*fakePhone{"pairing": pairingPhone(), "paired, no cookie": pairedPhone()} {
		h := s.PhoneHandler(f)
		for _, c := range []struct {
			path string
			want bool
		}{{PhoneShellPath, true}, {PhoneShellPath + "?x=1", true}, {"/", false}, {"/t/a/b", false}, {"/phone/x", false}, {"/phone/app", false}, {"//phone/app/", false}, {"/phone/app/x", false}} {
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
	// The tap page links back to the shell: its path alone, whatever
	// query came with it, one the gate's own link builder would refuse
	// included.
	for _, q := range []string{"", "?x=1", "?q=a%2Fb"} {
		w := doPhone(s.PhoneHandler(pairedPhone()), "GET", PhoneShellPath+q, "", navigate)
		if !strings.Contains(w.Body.String(), `href="/phone/app/"`) || !strings.Contains(w.Body.String(), "Continue to pneu") {
			t.Errorf("tap page for %q:\n%s", q, w.Body)
		}
	}
}

// The shell's two files: only at the URL naming their SHA-256, that
// answer pinned and whole; anything else on their paths a 404 under
// no-store. Never under /static/.
func TestPhoneShellAssets(t *testing.T) {
	s := newServer(t)
	h := s.PhoneHandler(pairedPhone())
	files, err := shellAssets()
	if err != nil {
		t.Fatal(err)
	}
	for name, ctype := range map[string]string{"shell.css": "text/css; charset=utf-8", "shell.js": "text/javascript; charset=utf-8"} {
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

// webStatic is a file of web/static as the repository holds it.
func webStatic(name string) ([]byte, error) {
	return assets.Static.ReadFile("static/" + name)
}

// The manifest: a Pairing route, fixed public bytes, and no Home Screen
// exemption: a request that doesn't say it is the page's own is refused
// as on any other route (iOS sends it same-origin).
func TestPhoneManifest(t *testing.T) {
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
// phone-shell-worker and no-store, never Service-Worker-Allowed; in 1a a
// script with no listeners at all.
func TestPhoneShellWorker(t *testing.T) {
	s := phoneServer(t)
	h := s.PhoneHandler(pairedPhone())
	w := doPhone(h, "GET", PhoneShellWorkerPath, "", withSession, sw)
	if w.Code != 200 || w.Body.String() != string(shellWorkerJS) || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyPhoneShellWorker, CacheNoStore)) ||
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
	code := stripComments(string(shellWorkerJS))
	for _, bad := range []string{"addEventListener", "on", "fetch", "importScripts", "import", "register", "caches", "indexedDB", "postMessage", "skipWaiting", "clients"} {
		if strings.Contains(strings.ReplaceAll(code, "'use strict';", ""), bad) {
			t.Errorf("the shell's worker says %q", bad)
		}
	}
	// Nothing registers it yet: no shipped script names it.
	scripts, err := fs.Glob(assets.Static, "static/*.js")
	if err != nil || len(scripts) < 10 {
		t.Fatalf("static scripts: %d, %v", len(scripts), err)
	}
	for _, name := range scripts {
		b, err := fs.ReadFile(assets.Static, name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "/phone/app/") {
			t.Errorf("%s names the shell's worker", name)
		}
	}
}

// WorkerGate answers Service-Worker for exactly its two paths: the flag
// on a third route, in a test's table, gates nothing in.
func TestShellWorkerGate(t *testing.T) {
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

// The five routes are the phone's alone: loopback, the peer listener and
// a client daemon's matcher answer none of them.
func TestPhoneShellOnlyOnPhone(t *testing.T) {
	s := newServer(t)
	files, err := shellAssets()
	if err != nil {
		t.Fatal(err)
	}
	targets := []string{PhoneShellPath, PhoneShellPath + "shell.css?v=" + files["shell.css"].sum, PhoneShellPath + "shell.js?v=" + files["shell.js"].sum,
		PhoneManifestPath, PhoneShellWorkerPath}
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
	s := phoneServer(t)
	h := s.PhoneHandler(pairedPhone())
	files, err := shellAssets()
	if err != nil {
		t.Fatal(err)
	}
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
