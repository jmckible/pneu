package web

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// notifyPhone is a paired phone whose listener has notifications: it
// records what the page handed over and answers a fixed view.
type notifyPhone struct {
	*fakePhone
	mu    sync.Mutex
	subs  []NotifySub
	offs  int
	err   error
	state string
}

func (n *notifyPhone) NotifyState(id PhoneID) NotifyView {
	n.mu.Lock()
	defer n.mu.Unlock()
	return NotifyView{State: n.state, Name: id.Name, Key: "BKey"}
}

func (n *notifyPhone) Subscribe(id PhoneID, s NotifySub) (NotifyView, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.subs = append(n.subs, s)
	return NotifyView{State: NotifyWaiting, Name: id.Name, Key: "BKey", Sent: "sending", Wait: 7}, n.err
}

func (n *notifyPhone) Unsubscribe(id PhoneID) (NotifyView, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.offs++
	return NotifyView{State: NotifyOff, Name: id.Name, Key: "BKey"}, n.err
}

func sw(r *http.Request) {
	r.Header.Set("Service-Worker", "script")
	r.Header.Set("Sec-Fetch-Dest", "serviceworker")
}

// The worker: only a browser's worker fetch (Service-Worker: script)
// gets it, under phone-worker (default-src 'none') and no-store, with no
// Service-Worker-Allowed; the session is needed as for any route.
func TestPhoneWorkerRoute(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	h := s.PhoneHandler(pairedPhone())
	w := doPhone(h, "GET", PhoneWorkerPath, "", withSession, sw)
	if w.Code != 200 || w.Body.String() != string(phoneWorkerJS) || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyPhoneWorker, CacheNoStore)) ||
		w.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || w.Header().Get("Service-Worker-Allowed") != "" {
		t.Fatalf("worker: %d %v", w.Code, w.Header())
	}
	for name, mods := range map[string][]func(*http.Request){
		"no Service-Worker":    {withSession},
		"Service-Worker: x":    {withSession, header("Service-Worker", "x")},
		"no session":           {sw},
		"a navigation":         {withSession, navigate},
		"two Service-Workers":  {withSession, sw, func(r *http.Request) { r.Header.Add("Service-Worker", "script") }},
		"another site's fetch": {withSession, sw, header("Sec-Fetch-Site", "same-site")},
	} {
		if w := doPhone(h, "GET", PhoneWorkerPath, "", mods...); w.Code < 400 || strings.Contains(w.Body.String(), "addEventListener") {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := doPhone(h, "HEAD", PhoneWorkerPath, "", withSession, sw); w.Code < 400 {
		t.Errorf("HEAD: %d", w.Code)
	}
}

// iOS's own check for a newer worker script says nothing of where it came
// from: it gets either script with the session, and leaving Sec-Fetch-Site
// out gets nothing else anything.
func TestPhoneWorkerCheck(t *testing.T) {
	t.Parallel()
	h := phoneServer(t).PhoneHandler(pairedPhone())
	// The request as the phone sends it: the cookie, Service-Worker, and
	// no Sec-Fetch field.
	bare := func(r *http.Request) {
		for k := range r.Header {
			if strings.HasPrefix(k, "Sec-Fetch-") {
				r.Header.Del(k)
			}
		}
	}
	script := header("Service-Worker", "script")
	// A stream that wasn't refused ends with its context, and fails.
	brief := func(r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		t.Cleanup(cancel)
		*r = *r.WithContext(ctx)
	}
	for _, p := range []string{PhoneWorkerPath, PhoneShellWorkerPath} {
		page := doPhone(h, "GET", p, "", withSession, sw)
		w := doPhone(h, "GET", p, "", withSession, script, bare)
		if w.Code != 200 || w.Body.String() != page.Body.String() || !maps.Equal(pinned(w.Header()), pinned(page.Header())) {
			t.Errorf("%s: %d %v", p, w.Code, w.Header())
		}
		for name, c := range map[string]struct {
			method, target string
			want           int
			mods           []func(*http.Request)
		}{
			"no session":             {"GET", p, 403, []func(*http.Request){script, bare}},
			"no Service-Worker":      {"GET", p, 403, []func(*http.Request){withSession, bare}},
			"Service-Worker: x":      {"GET", p, 404, []func(*http.Request){withSession, header("Service-Worker", "x"), bare}},
			"a query":                {"GET", p + "?x", 404, []func(*http.Request){withSession, script, bare}},
			"HEAD":                   {"HEAD", p, 404, []func(*http.Request){withSession, script, bare}},
			"POST":                   {"POST", p, 404, []func(*http.Request){withSession, script, bare}},
			"another host":           {"GET", p, 421, []func(*http.Request){withSession, script, bare, func(r *http.Request) { r.Host = "elsewhere.test" }}},
			"an empty site":          {"GET", p, 403, []func(*http.Request){withSession, script, bare, header("Sec-Fetch-Site", "")}},
			"none":                   {"GET", p, 403, []func(*http.Request){withSession, script, bare, header("Sec-Fetch-Site", "none")}},
			"same-site":              {"GET", p, 403, []func(*http.Request){withSession, script, bare, header("Sec-Fetch-Site", "same-site")}},
			"cross-site":             {"GET", p, 403, []func(*http.Request){withSession, script, bare, header("Sec-Fetch-Site", "cross-site")}},
			"two sites, first empty": {"GET", p, 403, []func(*http.Request){withSession, script, func(r *http.Request) { r.Header["Sec-Fetch-Site"] = []string{"", "same-origin"} }}},
		} {
			if w := doPhone(h, c.method, c.target, "", c.mods...); w.Code != c.want {
				t.Errorf("%s, %s: %d, want %d", p, name, w.Code, c.want)
			}
		}
	}
	for _, rt := range Routes {
		if !onPhone(&rt) || rt.Method != "GET" || rt.Worker {
			continue
		}
		target := samplePath(rt.Pattern)
		if w := doPhone(h, "GET", target, "", withSession, script, bare, brief); w.Code != 404 {
			t.Errorf("%s with Service-Worker: %d", rt.Pattern, w.Code)
		}
		if w := doPhone(h, "GET", target, "", withSession, bare, brief); !rt.HomeScreen && w.Code != 403 {
			t.Errorf("%s without: %d", rt.Pattern, w.Code)
		}
	}
}

// Only the worker route answers a request carrying Service-Worker, on
// every listener: a page's script can make itself a worker only from a
// URL that answers one (docs/phone.md, "The service worker").
func TestServiceWorkerRefused(t *testing.T) {
	t.Parallel()
	// Every route of the table, its handler a stub: a Service-Worker
	// request reaches only the worker's, and that one nothing else.
	for _, rt := range Routes {
		hit := false
		h := routed(&rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
		for _, withSW := range []bool{true, false} {
			hit = false
			r := phoneReqTo(samplePath(rt.Pattern))
			if withSW {
				sw(r)
			}
			h.ServeHTTP(&discard{h: http.Header{}}, r)
			if hit != (withSW == rt.Worker) {
				t.Errorf("%s %s, Service-Worker %v: reached %v", rt.Method, rt.Pattern, withSW, hit)
			}
		}
	}
	s := newServer(t)
	// A stream that wasn't refused ends with its context, and fails.
	sw := func(r *http.Request) {
		sw(r)
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		t.Cleanup(cancel)
		*r = *r.WithContext(ctx)
	}
	for _, rt := range Routes {
		target := samplePath(rt.Pattern)
		if rt.Method != "GET" {
			continue
		}
		if !rt.PhoneOnly && !rt.ClientOnly && !rt.PeerOnly {
			if w := do(s, "GET", target, func(r *http.Request) { withCookie(r); sw(r) }); w.Code < 400 {
				t.Errorf("loopback %s: %d", rt.Pattern, w.Code)
			}
		}
		if onPeer(&rt) {
			if w := doPeer(s.PeerHandler(newGuard()), "GET", target, "", sw); w.Code < 400 {
				t.Errorf("peer %s: %d", rt.Pattern, w.Code)
			}
		}
		if onPhone(&rt) && !rt.Worker {
			if w := doPhone(s.PhoneHandler(pairedPhone()), "GET", target, "", withSession, sw); w.Code < 400 {
				t.Errorf("phone %s: %d", rt.Pattern, w.Code)
			}
		}
	}
	for _, p := range []string{"/sw.js", "/static/app.js", "/phone/push/other.js", "/phone/push/", "/phone/push/worker.js/x"} {
		if w := doPhone(s.PhoneHandler(pairedPhone()), "GET", p, "", withSession, sw); w.Code < 400 {
			t.Errorf("phone %s: %d", p, w.Code)
		}
		if w := do(s, "GET", p, func(r *http.Request) { withCookie(r); sw(r) }); w.Code < 400 {
			t.Errorf("loopback %s: %d", p, w.Code)
		}
	}
	// The worker route is the phone's alone.
	if w := do(s, "GET", PhoneWorkerPath, func(r *http.Request) { withCookie(r); sw(r) }); w.Code != 404 {
		t.Errorf("loopback worker: %d", w.Code)
	}
	if w := doPeer(s.PeerHandler(newGuard()), "GET", PhoneWorkerPath, "", sw); w.Code != 404 {
		t.Errorf("peer worker: %d", w.Code)
	}
	// And the contract holds every answer to it. Two worker routes, the
	// push worker's and the shell's, and no third.
	var worker, shellWorker *Route
	var workers []string
	for i := range Routes {
		rt := &Routes[i]
		if !rt.Worker {
			continue
		}
		workers = append(workers, rt.Pattern)
		if !rt.PhoneOnly || rt.Pairing || rt.Method != "GET" || rt.Cache != CacheNoStore {
			t.Errorf("worker route %+v", rt)
		}
		switch rt.Pattern {
		case PhoneWorkerPath:
			worker = rt
		case PhoneShellWorkerPath:
			shellWorker = rt
		}
	}
	if !slices.Equal(workers, []string{PhoneWorkerPath, PhoneShellWorkerPath}) || worker == nil || shellWorker == nil {
		t.Fatalf("worker routes %q", workers)
	}
	r := phoneReqTo(PhoneWorkerPath)
	h := http.Header{}
	PolicyPhoneWorker.Apply(h)
	h.Set("Content-Type", "text/javascript")
	c := Checker{Phone: true, Origin: phoneOrigin}
	if err := c.Check(worker, 200, h, r); err == nil {
		t.Error("the checker took the worker for a request without Service-Worker")
	}
	sw(r)
	if err := c.Check(worker, 200, h, r); err != nil {
		t.Errorf("the checker refused the worker: %v", err)
	}
	// The gate's own rule: no other spelling of the worker answers.
	for _, alias := range []string{PhoneWorkerPath + "?x", PhoneWorkerPath + "?", "/phone/push/%77orker.js"} {
		ra := phoneReqTo(alias)
		sw(ra)
		if err := c.Check(worker, 200, h, ra); err == nil {
			t.Errorf("the checker took the worker answered at %s", alias)
		}
	}
	var page *Route
	for i := range Routes {
		if Routes[i].Pattern == "/{$}" {
			page = &Routes[i]
		}
	}
	ph := http.Header{}
	PolicyPhoneApp.Apply(ph)
	ph.Set("Content-Type", "text/html")
	if err := c.Check(page, 200, ph, r); err == nil {
		t.Error("the checker took a page answering Service-Worker")
	}
	if err := (Checker{Origin: s.Auth.Origin}).Check(worker, 200, h, r); err == nil {
		t.Error("the checker took phone-worker off the phone")
	}
	// Each worker answers under its own class, at its own path, and the
	// gate's rule holds the shell's as it holds the push worker's.
	sh := http.Header{}
	PolicyPhoneShellWorker.Apply(sh)
	sh.Set("Content-Type", "text/javascript")
	rs := phoneReqTo(PhoneShellWorkerPath)
	sw(rs)
	if err := c.Check(shellWorker, 200, sh, rs); err != nil {
		t.Errorf("the checker refused the shell's worker: %v", err)
	}
	if err := c.Check(shellWorker, 200, h, rs); err == nil {
		t.Error("the checker took phone-worker on the shell's worker")
	}
	if err := c.Check(worker, 200, sh, r); err == nil {
		t.Error("the checker took phone-shell-worker on the push worker")
	}
	if err := c.Check(shellWorker, 200, sh, phoneReqTo(PhoneShellWorkerPath)); err == nil {
		t.Error("the checker took the shell's worker for a request without Service-Worker")
	}
	if err := (Checker{Origin: s.Auth.Origin}).Check(shellWorker, 200, sh, rs); err == nil {
		t.Error("the checker took phone-shell-worker off the phone")
	}
	for _, alias := range []string{PhoneShellWorkerPath + "?x", PhoneShellWorkerPath + "?", "/phone/app/%77orker.js"} {
		ra := phoneReqTo(alias)
		sw(ra)
		if err := c.Check(shellWorker, 200, sh, ra); err == nil {
			t.Errorf("the checker took the shell's worker answered at %s", alias)
		}
	}
}

// The gate comes first on every listener's outer handler: ahead of the
// phone's gate page, a cookie, /open and the mux's own redirects. A
// request carrying Service-Worker reaches the worker only as its one
// exact spelling, and on no other listener at all.
func TestWorkerGate(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	ph := s.PhoneHandler(pairedPhone())
	twice := func(r *http.Request) { r.Header.Add("Service-Worker", "script") }
	other := func(v string) func(*http.Request) {
		return func(r *http.Request) { sw(r); r.Header.Set("Service-Worker", v) }
	}
	refused := []struct {
		name, method, target string
		want                 int
		mods                 []func(*http.Request)
	}{
		{"a query", "GET", PhoneWorkerPath + "?x", 404, []func(*http.Request){withSession, sw}},
		{"an empty query", "GET", PhoneWorkerPath + "?", 404, []func(*http.Request){withSession, sw}},
		{"a doubled slash", "GET", "/" + PhoneWorkerPath, 404, []func(*http.Request){withSession, sw}},
		{"an escaped letter", "GET", strings.Replace(PhoneWorkerPath, "worker", "%77orker", 1), 404, []func(*http.Request){withSession, sw}},
		{"a dot segment", "GET", "/phone/push/./worker.js", 404, []func(*http.Request){withSession, sw}},
		{"HEAD", "HEAD", PhoneWorkerPath, 404, []func(*http.Request){withSession, sw}},
		{"POST", "POST", PhoneWorkerPath, 404, []func(*http.Request){withSession, sw}},
		{"two headers", "GET", PhoneWorkerPath, 404, []func(*http.Request){withSession, sw, twice}},
		{"Script", "GET", PhoneWorkerPath, 404, []func(*http.Request){withSession, other("Script")}},
		{"empty", "GET", PhoneWorkerPath, 404, []func(*http.Request){withSession, other("")}},
		// Without a session a navigation gets the gate's pairing page:
		// with Service-Worker it gets nothing, the worker's own spelling
		// included (past the gate, it has no session).
		{"a cookieless navigation", "GET", "/", 404, []func(*http.Request){navigate, sw}},
		{"a cookieless navigation to the worker", "GET", PhoneWorkerPath, 403, []func(*http.Request){sw, navigate}},
		{"a cookieless fetch of the worker", "GET", PhoneWorkerPath, 403, []func(*http.Request){sw}},
		{"a pairing route", "GET", "/phone/pair.css", 404, []func(*http.Request){sw}},
		{"the icon", "GET", PhoneIconPath, 404, []func(*http.Request){sw}},
		{"a launch image", "GET", PhoneLaunchPath + "?size=1125x2436&scheme=dark", 404, []func(*http.Request){sw}},
		{"OPTIONS *", "OPTIONS", "*", 404, []func(*http.Request){sw}},
	}
	for _, c := range refused {
		w := doPhone(ph, c.method, c.target, "", c.mods...)
		if w.Code != c.want || strings.Contains(w.Body.String(), "addEventListener") || strings.Contains(w.Body.String(), "<form") {
			t.Errorf("phone, %s: %d %.80q", c.name, w.Code, w.Body.String())
		}
	}
	if w := doPhone(ph, "GET", PhoneWorkerPath, "", withSession, sw); w.Code != 200 {
		t.Errorf("phone, the worker: %d", w.Code)
	}
	// The same requests without Service-Worker aren't the gate's: the
	// cookieless navigation still gets its page.
	if w := doPhone(ph, "GET", "/", "", navigate); w.Code != 200 {
		t.Errorf("phone, a cookieless navigation without Service-Worker: %d", w.Code)
	}
	// Loopback: ahead of the host check, /open and the cookie; the peer:
	// ahead of its host check and Identify.
	for _, target := range []string{PhoneWorkerPath, "/open?nonce=x", "/", "//static/app.js"} {
		for name, mod := range map[string]func(*http.Request){
			"with a cookie": func(r *http.Request) { withCookie(r); sw(r) },
			"without one":   sw,
			"another host":  func(r *http.Request) { withCookie(r); sw(r); r.Host = "elsewhere.test" },
			"a navigation":  func(r *http.Request) { navigate(r); sw(r) },
		} {
			if w := do(s, "GET", target, mod); w.Code != 404 {
				t.Errorf("loopback %s, %s: %d", target, name, w.Code)
			}
		}
		if w := doPeer(s.PeerHandler(newGuard()), "GET", target, "", sw); w.Code != 404 {
			t.Errorf("peer %s: %d", target, w.Code)
		}
		if w := doPeer(s.PeerHandler(newGuard()), "GET", target, "", func(r *http.Request) { sw(r); r.Host = "elsewhere.test" }); w.Code != 404 {
			t.Errorf("peer %s, another host: %d", target, w.Code)
		}
	}
}

// phoneReqTo is a GET of target as a server reads one: origin-form, the
// host in Host.
func phoneReqTo(target string) *http.Request {
	r := httptest.NewRequest("GET", target, nil)
	r.Host = phoneHost
	return r
}

// The shipped script: no fetch handler and no way to the network, its
// payload bounded and plain, its click opening only "/" or the thread
// route on its own origin.
func TestPhoneWorkerScript(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("templates/phone-worker.js")
	if err != nil {
		t.Fatal(err)
	}
	code := stripComments(string(src))
	for _, bad := range []string{"fetch", "importScripts", "import(", "XMLHttpRequest", "WebSocket", "EventSource", "sendBeacon",
		"indexedDB", "caches", "localStorage", "BroadcastChannel", "eval(", "innerHTML", "Worker(", "http:", "https:", "//"} {
		if strings.Contains(code, bad) {
			t.Errorf("the worker script says %q", bad)
		}
	}
	listeners := regexp.MustCompile(`addEventListener\('([a-z]+)'`).FindAllStringSubmatch(code, -1)
	var got []string
	for _, l := range listeners {
		got = append(got, l[1])
	}
	if strings.Join(got, ",") != "install,push,notificationclick,pushsubscriptionchange,message" {
		t.Errorf("listeners %v", got)
	}
	for _, want := range []string{"self.skipWaiting()", "showNotification(", "openWindow(", "self.location.origin", "THREAD_RE = /^[0-9a-f]{1,64}$/",
		"NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$/"} {
		if !strings.Contains(code, want) {
			t.Errorf("the worker script lacks %q", want)
		}
	}
	if threadIDRE.String() != "^[0-9a-f]{1,64}$" {
		t.Error("the thread route's id changed: change the worker's THREAD_RE with it")
	}
}

// stripComments drops // line comments (the script has no block ones
// and no // inside a string or regexp).
func stripComments(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if i := strings.Index(l, "//"); i >= 0 {
			l = l[:i]
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// The page's three calls: the session needed, the subscription posted
// exactly as five fields each once, the view as JSON, never an endpoint.
func TestPhoneNotifyRoutes(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	n := &notifyPhone{fakePhone: pairedPhone(), state: NotifyOff}
	h := s.PhoneHandler(n)
	w := doPhone(h, "GET", "/phone/notify/state", "", withSession)
	var v NotifyView
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.State != NotifyOff || v.Name != "iphone" || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyData, CacheNoStore)) {
		t.Fatalf("state: %d %s %v", w.Code, w.Body, w.Header())
	}
	if w := doPhone(h, "GET", "/phone/notify/state", ""); w.Code != 403 {
		t.Fatalf("state without a session: %d", w.Code)
	}
	good := url.Values{"endpoint": {"https://web.push.apple.com/x"}, "p256dh": {"p"}, "auth": {"a"}, "key": {"k"}, "ask": {"tap"}}
	w = doPhone(h, "POST", "/phone/notify/subscribe", good.Encode(), withSession)
	if w.Code != 200 || strings.Contains(w.Body.String(), "web.push.apple.com") {
		t.Fatalf("subscribe: %d %s", w.Code, w.Body)
	}
	if len(n.subs) != 1 || n.subs[0] != (NotifySub{Endpoint: "https://web.push.apple.com/x", P256DH: "p", Auth: "a", Key: "k", Tap: true}) {
		t.Fatalf("handed over %+v", n.subs)
	}
	bad := map[string]string{
		"a field twice":   good.Encode() + "&auth=b",
		"a field missing": "endpoint=x&p256dh=p&auth=a&key=k",
		"another field":   good.Encode() + "&extra=1",
		"another ask":     strings.Replace(good.Encode(), "ask=tap", "ask=maybe", 1),
	}
	for name, body := range bad {
		if w := doPhone(h, "POST", "/phone/notify/subscribe", body, withSession); w.Code != 400 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := doPhone(h, "POST", "/phone/notify/subscribe?ask=tap", good.Encode(), withSession); w.Code != 400 {
		t.Errorf("a query: %d", w.Code)
	}
	if w := doPhone(h, "POST", "/phone/notify/subscribe", good.Encode(), withSession, header("Content-Type", "application/json")); w.Code != 400 {
		t.Errorf("JSON: %d", w.Code)
	}
	if w := doPhone(h, "POST", "/phone/notify/subscribe", good.Encode(), withSession, header("Origin", "https://evil.example")); w.Code != 403 {
		t.Errorf("another origin: %d", w.Code)
	}
	if w := doPhone(h, "POST", "/phone/notify/subscribe", good.Encode()); w.Code != 403 {
		t.Errorf("no session: %d", w.Code)
	}
	if len(n.subs) != 1 {
		t.Fatalf("refused bodies reached the listener: %d", len(n.subs))
	}
	for err, code := range map[error]int{ErrNotifyBad: 400, ErrNotifyStaleKey: 409, ErrNotifyWait: 429, ErrNotifyUnavailable: 503} {
		n.err = err
		w := doPhone(h, "POST", "/phone/notify/subscribe", good.Encode(), withSession)
		if w.Code != code {
			t.Errorf("%v: %d", err, code)
		}
	}
	n.err = nil
	if w := doPhone(h, "POST", "/phone/notify/unsubscribe", "", withSession); w.Code != 200 || n.offs != 1 {
		t.Fatalf("unsubscribe: %d %d", w.Code, n.offs)
	}
	// A guard without notifications: unavailable, never a 500.
	if w := doPhone(s.PhoneHandler(pairedPhone()), "GET", "/phone/notify/state", "", withSession); w.Code != 503 {
		t.Fatalf("no notifications: %d", w.Code)
	}
}

// PhoneAppCSP names the worker URL it is given and nothing else; with
// none it is AppCSP itself.
func TestPhoneAppCSP(t *testing.T) {
	t.Parallel()
	if PhoneAppCSP("") != AppCSP {
		t.Fatal("no worker URL, yet not AppCSP")
	}
	if got := PhoneAppCSP(phoneOrigin + PhoneWorkerPath); got != "script-src 'self'; object-src 'none'; base-uri 'none'; worker-src https://host.tailnet-example.ts.net:7321/phone/push/worker.js" {
		t.Fatal(got)
	}
	if !strings.HasSuffix(AppCSP, "worker-src 'none'") {
		t.Fatal("the desk's policy names a worker")
	}
}

// discard is a ResponseWriter that keeps nothing.
type discard struct{ h http.Header }

func (d *discard) Header() http.Header         { return d.h }
func (d *discard) Write(b []byte) (int, error) { return len(b), nil }
func (d *discard) WriteHeader(int)             {}

// The hostile corpus serves the two workers, and a phone page's and the
// shell's policies, with the headers the phone listener sends
// (testdata/hostile/worker-headers.json; run.sh's server replays them,
// each worker-src naming the harness's own origin in place of {origin}).
// Rewritten with -update-harness.
func TestHarnessWorkerHeaders(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	h := s.PhoneHandler(pairedPhone())
	keep := func(hd http.Header, origin string) map[string]string {
		out := map[string]string{}
		for _, k := range []string{"Content-Type", "Content-Security-Policy", "Cache-Control", "X-Content-Type-Options", "Cross-Origin-Resource-Policy", "Referrer-Policy", "Service-Worker-Allowed"} {
			if v := hd.Get(k); v != "" {
				out[k] = strings.ReplaceAll(v, origin, "{origin}")
			}
		}
		return out
	}
	worker := doPhone(h, "GET", PhoneWorkerPath, "", withSession, sw)
	page := doPhone(h, "GET", "/", "", withSession, navigate)
	shell := doPhone(h, "GET", PhoneShellWorkerPath, "", withSession, sw)
	shellPage := doPhone(h, "GET", PhoneShellPath, "", withSession, navigate)
	if worker.Code != 200 || page.Code != 200 || shell.Code != 200 || shellPage.Code != 200 {
		t.Fatalf("worker %d, page %d, shell worker %d, shell %d", worker.Code, page.Code, shell.Code, shellPage.Code)
	}
	got, err := json.MarshalIndent(map[string]any{
		"worker":    map[string]any{"path": PhoneWorkerPath, "scope": PhoneWorkerScope, "headers": keep(worker.Header(), phoneOrigin)},
		"page":      map[string]any{"csp": strings.ReplaceAll(page.Header().Get("Content-Security-Policy"), phoneOrigin, "{origin}")},
		"shell":     map[string]any{"path": PhoneShellWorkerPath, "scope": PhoneShellPath, "headers": keep(shell.Header(), phoneOrigin)},
		"shellPage": map[string]any{"csp": strings.ReplaceAll(shellPage.Header().Get("Content-Security-Policy"), phoneOrigin, "{origin}")},
		"desk":      map[string]any{"csp": AppCSP},
	}, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := "../../testdata/hostile/worker-headers.json"
	if *updateHarness {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil || string(want) != string(got) {
		t.Fatalf("%s is stale: rerun with -update-harness\n%s", path, got)
	}
}
