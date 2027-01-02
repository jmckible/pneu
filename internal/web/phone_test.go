package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image/png"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	assets "github.com/jmckible/pneu/web"
	"golang.org/x/net/html"
)

const (
	phoneHandoffToken = "7a6b5c4d3e2f10f9e8d7c6b5a49382716a5b4c3d2e1f0f1e2d3c4b5a69788796"
	phoneHost         = "host.tailnet-example.ts.net:7321"
	phoneOrigin       = "https://" + phoneHost
	phoneToken        = "5d0b9a3c7e1f2a4b6c8d0e2f4a6b8c0d1e3f5a7b9c1d3e5f7a9b1c3d5e7f9a1b"
)

func hashHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// fakePhone is a phone listener that admits every request as id while ok.
type fakePhone struct {
	mu         sync.Mutex
	id         PhoneID
	ok         bool
	entry      PairEntry
	cont       PairContinue
	hand       PairHandoff // what an exchange answers; a check, Live for a Set
	handoffs   []string    // each token asked about, "check " or "take " first
	seen       atomic.Int32
	codes      []string
	attempts   []string
	identifies atomic.Int32
	clear      atomic.Bool
	arms       atomic.Int32
}

func pairingPhone() *fakePhone {
	return &fakePhone{ok: true, id: PhoneID{Name: "iphone", Node: "nPHONE1CNTRL", Pairing: strings.Repeat("ab", 32)}}
}

func pairedPhone() *fakePhone {
	return &fakePhone{ok: true, id: PhoneID{Name: "iphone", Node: "nPHONE1CNTRL", Paired: true, Session: hashHex(phoneToken)}}
}

func (f *fakePhone) Identify(*http.Request) (PhoneID, bool) {
	f.identifies.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.id, f.ok
}
func (f *fakePhone) Host() string { return phoneHost }
func (f *fakePhone) EnterCode(id PhoneID, code string) PairEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.codes = append(f.codes, code)
	return f.entry
}
func (f *fakePhone) Continue(id PhoneID, attempt string) PairContinue {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts = append(f.attempts, attempt)
	return f.cont
}
func (f *fakePhone) Handoff(id PhoneID, token string, exchange bool) PairHandoff {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !exchange {
		f.handoffs = append(f.handoffs, "check "+token)
		if f.hand.Outcome == HandoffSet {
			return PairHandoff{Outcome: HandoffLive}
		}
		return PairHandoff{Outcome: f.hand.Outcome}
	}
	f.handoffs = append(f.handoffs, "take "+token)
	return f.hand
}
func (f *fakePhone) SessionSeen(PhoneID)        { f.seen.Add(1) }
func (f *fakePhone) TakeClearSite(PhoneID) bool { return f.clear.CompareAndSwap(true, false) }
func (f *fakePhone) ArmClearSite(PhoneID) {
	f.arms.Add(1)
	f.clear.Store(true)
}

// phoneServer is a Server with no accounts behind the checker.
func phoneServer(t *testing.T) *Server {
	t.Helper()
	s, err := New(nil, host, token)
	if err != nil {
		t.Fatal(err)
	}
	checkResponses(t, s)
	return s
}

// navigate is a Home Screen launch: a top-level navigation the user
// started.
func navigate(r *http.Request) {
	r.Header.Set("Sec-Fetch-Site", "none")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
}

func withPhoneCookie(v string) func(*http.Request) {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: PhoneCookie, Value: v}) }
}

func doPhone(h http.Handler, method, target, body string, mods ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Host = phoneHost
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if method == "POST" {
		r.Header.Set("Origin", phoneOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, m := range mods {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// The listeners' route sets, each pinned by name (docs/phone.md, "As
// built: step 3b"). Loopback's and the peer's are what they were before
// mail came to the phone, and the send's settle; the phone's is each route
// chosen for it, compose's by docs/phone-compose.md.
var (
	loopbackServes = []string{
		"GET /open", "GET /static/", "GET /events", "GET /theme.css",
		"GET /{$}", "GET /later", "GET /noise", "GET /starred", "GET /sent", "GET /spam", "GET /trash", "GET /all", "GET /search",
		"GET /t/{account}/{thread}", "GET /gmail/{account}/{thread}", "GET /body/{account}/{msgid}",
		"GET /part/{account}/{msgid}/{n}", "GET /part/{account}/{msgid}/{n}/zip",
		"GET /img/{account}/{gen}/{n}", "POST /img/{account}/{msgid}", "GET /avatar/{account}/{hash}",
		"POST /tag", "POST /sync", "GET /status",
		"GET /reply/{account}/{msgid}", "GET /forward/{account}/{msgid}", "GET /compose", "POST /send", "POST /send/settle",
		"POST /outbox/{draft}", "POST /outbox/{draft}/part/{account}/{msgid}/{n}", "GET /outbox/{draft}", "POST /outbox/{draft}/discard", "GET /outbox/{draft}/{id}", "GET /addresses",
		"GET /unsubscribe/{account}/{msgid}", "GET /unsubscribe-result/{token}", "POST /unsubscribe",
		"POST /attention", "GET /attention/{account}/{msgid}", "POST /attention/rule",
		"POST /accounts/{account}/pull", "POST /accounts/{account}/reauth", "POST /accounts/{account}/reauth/cancel",
	}
	peerServes = []string{
		"GET /static/", "GET /events",
		"GET /{$}", "GET /later", "GET /noise", "GET /starred", "GET /sent", "GET /spam", "GET /trash", "GET /all", "GET /search",
		"GET /t/{account}/{thread}", "GET /gmail/{account}/{thread}", "GET /body/{account}/{msgid}",
		"GET /part/{account}/{msgid}/{n}", "GET /part/{account}/{msgid}/{n}/zip",
		"GET /img/{account}/{gen}/{n}", "POST /img/{account}/{msgid}", "GET /avatar/{account}/{hash}",
		"POST /tag", "POST /sync", "GET /status",
		"GET /reply/{account}/{msgid}", "GET /forward/{account}/{msgid}", "GET /compose", "POST /send", "POST /send/settle",
		"POST /outbox/{draft}", "POST /outbox/{draft}/part/{account}/{msgid}/{n}", "GET /outbox/{draft}", "POST /outbox/{draft}/discard", "GET /outbox/{draft}/{id}", "GET /addresses",
		"GET /unsubscribe/{account}/{msgid}", "GET /unsubscribe-result/{token}", "POST /unsubscribe",
		"POST /attention", "GET /attention/{account}/{msgid}", "POST /attention/rule",
		"POST /accounts/{account}/pull", "POST /accounts/{account}/reauth", "POST /accounts/{account}/reauth/cancel",
		"GET /peer/hello",
	}
	phoneServes = []string{
		"GET /static/", "GET /events",
		"GET /{$}", "GET /later", "GET /noise", "GET /starred", "GET /sent", "GET /spam", "GET /trash", "GET /all", "GET /search",
		"GET /t/{account}/{thread}", "GET /body/{account}/{msgid}",
		"GET /part/{account}/{msgid}/{n}", "GET /part/{account}/{msgid}/{n}/zip",
		"GET /img/{account}/{gen}/{n}", "POST /img/{account}/{msgid}", "GET /avatar/{account}/{hash}",
		"POST /tag", "POST /sync",
		"GET /reply/{account}/{msgid}", "GET /forward/{account}/{msgid}", "GET /compose", "POST /send", "POST /send/settle",
		"POST /outbox/{draft}", "POST /outbox/{draft}/part/{account}/{msgid}/{n}", "GET /outbox/{draft}", "POST /outbox/{draft}/discard", "GET /outbox/{draft}/{id}", "GET /addresses",
		"POST /attention", "GET /attention/{account}/{msgid}", "POST /attention/rule",
		"POST /accounts/{account}/pull",
		"POST /phone/pair", "POST /phone/pair/continue", "POST /phone/pair/handoff", "GET /phone/pair.css", "GET /phone/pair.js", "GET /phone/icon.png", "GET /phone/launch.png",
		"GET /phone/push/worker.js", "GET /phone/notify/state", "POST /phone/notify/subscribe", "POST /phone/notify/unsubscribe",
		"GET /phone/app/{$}", "GET /phone/app/attn.js", "GET /phone/app/dialog.js", "GET /phone/app/phone-sheets.css", "GET /phone/app/phone-tokens.css", "GET /phone/app/resume.js", "GET /phone/app/shell-act.js", "GET /phone/app/shell-list.js", "GET /phone/app/shell.css", "GET /phone/app/shell.js", "GET /phone/app/toast.js", "GET /phone/app/touch.js", "GET /phone/app/triage.js", "GET /phone/app/app.webmanifest", "GET /phone/app/worker.js",
		"GET /phone/checkin", "GET /phone/snapshot",
	}
)

// served is the table's patterns mux matches as themselves.
func served(mux *http.ServeMux) []string {
	var out []string
	for _, rt := range Routes {
		key := rt.Method + " " + rt.Pattern
		if _, pat := mux.Handler(httptest.NewRequest(rt.Method, samplePath(rt.Pattern), nil)); pat == key {
			out = append(out, key)
		}
	}
	return out
}

// The table three ways, each pinned: what loopback serves, what a peer
// serves, and what a phone serves. A route is on the phone only by its
// own flag.
func TestListenerRoutes(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	for name, c := range map[string]struct{ got, want []string }{
		"loopback": {served(s.serveRoutes()), loopbackServes},
		"peer":     {served(s.peerRoutes()), peerServes},
		"phone":    {served(s.phoneRoutes()), phoneServes},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s serves:\n got %q\nwant %q", name, c.got, c.want)
		}
	}
	var phoneOnly []string
	for _, rt := range Routes {
		if rt.PhoneOnly {
			phoneOnly = append(phoneOnly, rt.Method+" "+rt.Pattern)
		}
		if rt.PhoneOnly && (rt.Local || rt.Upstream || rt.PeerOnly || rt.ClientOnly || rt.Phone) {
			t.Errorf("%s %s: a phone route with another listener's flag", rt.Method, rt.Pattern)
		}
		if rt.Phone && (rt.PeerOnly || rt.ClientOnly || rt.Pairing) {
			t.Errorf("%s %s: on the phone and %+v", rt.Method, rt.Pattern, rt)
		}
	}
	if !slices.Equal(phoneOnly, []string{"POST /phone/pair", "POST /phone/pair/continue", "POST /phone/pair/handoff", "GET /phone/pair.css", "GET /phone/pair.js", "GET /phone/icon.png", "GET /phone/launch.png",
		"GET /phone/push/worker.js", "GET /phone/notify/state", "POST /phone/notify/subscribe", "POST /phone/notify/unsubscribe",
		"GET /phone/app/{$}", "GET /phone/app/attn.js", "GET /phone/app/dialog.js", "GET /phone/app/phone-sheets.css", "GET /phone/app/phone-tokens.css", "GET /phone/app/resume.js", "GET /phone/app/shell-act.js", "GET /phone/app/shell-list.js", "GET /phone/app/shell.css", "GET /phone/app/shell.js", "GET /phone/app/toast.js", "GET /phone/app/touch.js", "GET /phone/app/triage.js", "GET /phone/app/app.webmanifest", "GET /phone/app/worker.js",
		"GET /phone/checkin", "GET /phone/snapshot"}) {
		t.Errorf("PhoneOnly routes %v", phoneOnly)
	}

	// And through the handler, with a live session: every route of the
	// table that isn't the phone's answers as something else (404 or
	// 405), never as itself; every phone route answers as itself.
	f := pairedPhone()
	var mu sync.Mutex
	var answered []*Route
	check := s.Auth.check
	s.Auth.check = func(rt *Route, status int, h http.Header, r *http.Request, phone bool) {
		check(rt, status, h, r, phone)
		if !phone {
			t.Errorf("%s %s: answered by the desk's writer", r.Method, r.URL)
		}
		mu.Lock()
		answered = append(answered, rt)
		mu.Unlock()
	}
	h := s.PhoneHandler(f)
	ask := func(rt *Route) (*httptest.ResponseRecorder, []*Route) {
		mu.Lock()
		answered = nil
		mu.Unlock()
		target := samplePath(rt.Pattern)
		if rt.Pattern == "/events" {
			// A stream: a request already over gets its hello and ends.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			w := doPhone(h, rt.Method, target, "", withPhoneCookie(phoneToken), func(r *http.Request) { *r = *r.WithContext(ctx) })
			mu.Lock()
			defer mu.Unlock()
			return w, answered
		}
		w := doPhone(h, rt.Method, target, "", withPhoneCookie(phoneToken))
		mu.Lock()
		defer mu.Unlock()
		return w, answered
	}
	for i := range Routes {
		rt := &Routes[i]
		w, got := ask(rt)
		if onPhone(rt) != (len(got) == 1 && got[0] == rt) {
			t.Errorf("%s %s on the phone (Phone %v): %d answered by %v", rt.Method, rt.Pattern, onPhone(rt), w.Code, got)
		}
		if !onPhone(rt) && w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s on the phone: %d", rt.Method, rt.Pattern, w.Code)
		}
		if p := w.Header().Get(PolicyHeader); !phoneClass(Policy(p)) {
			t.Errorf("%s %s on the phone: class %q", rt.Method, rt.Pattern, p)
		}
	}
	for _, p := range []string{"/theme.css", "/open?nonce=x", "/status", "/gmail/personal/0001", "/unsubscribe/personal/x", "/unsubscribe-result/x", "/peer/hello", "/client/link", "/sw.js"} {
		if w := doPhone(h, "GET", p, "", withPhoneCookie(phoneToken)); w.Code != http.StatusNotFound {
			t.Errorf("phone GET %s: %d", p, w.Code)
		}
	}
	for _, p := range []string{"/unsubscribe", "/accounts/personal/reauth", "/accounts/personal/reauth/cancel"} {
		if w := doPhone(h, "POST", p, "", withPhoneCookie(phoneToken)); w.Code != http.StatusNotFound {
			t.Errorf("phone POST %s: %d", p, w.Code)
		}
	}
}

// A route added to the table tomorrow without Phone doesn't exist on the
// phone listener; with it, it does.
func TestPhoneAffirmative(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	hit := 0
	tomorrow := Route{Method: "GET", Pattern: "/tomorrow", Types: jsonTypes, Cache: CacheNoStore,
		Handler: handler(func(_ *Server, w http.ResponseWriter, _ *http.Request) { hit++; tagJSON(w, 200, struct{}{}) })}
	for _, phone := range []bool{false, true} {
		tomorrow.Phone = phone
		h := s.phoneHandler(pairedPhone(), append(slices.Clone(Routes), tomorrow))
		before := hit
		w := doPhone(h, "GET", "/tomorrow", "", withPhoneCookie(phoneToken))
		if got := w.Code == http.StatusOK && hit == before+1; got != phone {
			t.Errorf("Phone %v: %d, handler ran %v", phone, w.Code, hit != before)
		}
	}
}

func TestPhoneGuard(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	f := pairedPhone()
	h := s.PhoneHandler(f)
	session := withPhoneCookie(phoneToken)

	// Host is exactly the certificate's name and the port.
	for _, bad := range []string{"host.tailnet-example.ts.net", "host.tailnet-example.ts.net:7320", "100.64.0.1:7321", "HOST.tailnet-example.ts.net:7321", "pneu.localhost:7317", ""} {
		if w := doPhone(h, "GET", "/", "", session, func(r *http.Request) { r.Host = bad }); w.Code != http.StatusMisdirectedRequest {
			t.Errorf("host %q: %d", bad, w.Code)
		}
	}
	// Sec-Fetch-Site same-origin or none, refused otherwise before anything
	// asks who the phone is; a request without it too.
	before := f.identifies.Load()
	for _, site := range []string{"same-site", "cross-site", "", "Same-Origin"} {
		w := doPhone(h, "GET", "/", "", session, func(r *http.Request) {
			if site == "" {
				r.Header.Del("Sec-Fetch-Site")
			} else {
				r.Header.Set("Sec-Fetch-Site", site)
			}
		})
		if w.Code != http.StatusForbidden || w.Header().Get(PolicyHeader) != "data" {
			t.Errorf("Sec-Fetch-Site %q: %d", site, w.Code)
		}
	}
	// The exact origin on a POST.
	for _, o := range []string{"", "null", "http://" + phoneHost, "https://host.tailnet-example.ts.net", "https://host.tailnet-example.ts.net:7320", "https://evil.example"} {
		w := doPhone(h, "POST", "/phone/pair", "code=x", func(r *http.Request) {
			if o == "" {
				r.Header.Del("Origin")
			} else {
				r.Header.Set("Origin", o)
			}
		})
		if w.Code != http.StatusForbidden {
			t.Errorf("Origin %q: %d", o, w.Code)
		}
	}
	if n := f.identifies.Load(); n != before {
		t.Fatalf("Identify ran %d times for refused requests", n-before)
	}
	// Identify refuses: nothing served.
	f.mu.Lock()
	f.ok = false
	f.mu.Unlock()
	if w := doPhone(h, "GET", "/", "", session, navigate); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "<") {
		t.Fatalf("unidentified: %d %s", w.Code, w.Body)
	}
	f.mu.Lock()
	f.ok = true
	f.mu.Unlock()

	// The session: the inbox, as the phone's app page.
	w := doPhone(h, "GET", "/", "", session, navigate)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `<main class="list" data-view="inbox"`) || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyPhoneApp, CacheNoStore)) {
		t.Fatalf("home: %d %v\n%s", w.Code, w.Header(), w.Body)
	}
	if w.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("HSTS")
	}
	// Another phone's cookie, a planted one beside ours, or none.
	for name, mods := range map[string][]func(*http.Request){
		"wrong token": {withPhoneCookie(strings.Repeat("0", 64))},
		"none":        nil,
		"short":       {withPhoneCookie(phoneToken[:63])},
	} {
		w := doPhone(h, "GET", "/t/personal/0001?q=a", "", append(mods, navigate)...)
		if w.Code != 200 || !isSignin(w.Body.String()) {
			t.Errorf("%s: no signin page: %d\n%s", name, w.Code, w.Body)
		}
		// Not a navigation: refused.
		if w := doPhone(h, "GET", "/", "", mods...); w.Code != http.StatusForbidden {
			t.Errorf("%s, a fetch: %d", name, w.Code)
		}
	}
	if w := doPhone(h, "GET", "/", "", withPhoneCookie(strings.Repeat("0", 64)), session, navigate); w.Code != 200 || !strings.Contains(w.Body.String(), `data-view="inbox"`) {
		t.Fatalf("a planted cookie beside the session: %d", w.Code)
	}
	// The signin page, at any path, links nowhere: no way round to loop.
	for _, p := range []string{"/", PhoneShellPath, "/%2f%2fevil.example", "//evil.example/x", "/attention/personal/x", "/events", "/part/personal/x/2"} {
		w := doPhone(h, "GET", p, "", navigate)
		if b := w.Body.String(); !isSignin(b) || strings.Contains(b, "<a ") {
			t.Errorf("signin page for %q:\n%s", p, b)
		}
	}

	// Clear-Site-Data once, on a session's navigation.
	f.clear.Store(true)
	if w := doPhone(h, "GET", "/", "", session); w.Header().Get("Clear-Site-Data") != "" {
		t.Fatal("cleared on a fetch")
	}
	if w := doPhone(h, "GET", "/", "", session, navigate); w.Header().Get("Clear-Site-Data") != ClearSiteData {
		t.Fatalf("not cleared: %v", w.Header())
	}
	if w := doPhone(h, "GET", "/", "", session, navigate); w.Header().Get("Clear-Site-Data") != "" {
		t.Fatal("cleared twice")
	}

	// The stylesheet, with or without a session.
	for _, mods := range [][]func(*http.Request){{session}, nil} {
		w := doPhone(h, "GET", "/phone/pair.css", "", mods...)
		if w.Code != 200 || w.Header().Get("Content-Type") != "text/css; charset=utf-8" || !strings.Contains(w.Body.String(), "prefers-color-scheme: dark") {
			t.Errorf("css: %d %v", w.Code, w.Header())
		}
		w = doPhone(h, "GET", "/phone/pair.js", "", mods...)
		if w.Code != 200 || w.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || !strings.Contains(w.Body.String(), "function format(") {
			t.Errorf("js: %d %v", w.Code, w.Header())
		}
	}
}

func TestPhonePairing(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	f := pairingPhone()
	h := s.PhoneHandler(f)

	// Without a session, a navigation anywhere gets the pairing form: its
	// own class, and no script but its own.
	for _, p := range []string{"/", "/t/a/b", "/phone/x"} {
		w := doPhone(h, "GET", p, "", navigate)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, `action="/phone/pair"`) ||
			strings.Count(body, "<script") != 1 || !strings.Contains(body, `<script src="/phone/pair.js" defer></script>`) ||
			!strings.Contains(body, `<link rel="manifest" href="/phone/app/app.webmanifest">`) ||
			!maps.Equal(pinned(w.Header()), wantHeaders(PolicyPhonePair, CacheNoStore)) {
			t.Fatalf("%s: %d %v\n%s", p, w.Code, w.Header(), body)
		}
		if !strings.Contains(body, `<meta name="color-scheme" content="light dark">`) || !strings.Contains(body, `href="/phone/pair.css"`) {
			t.Fatalf("%s: the page doesn't follow the phone's light and dark", p)
		}
	}

	// A right code: the number and the attempt.
	f.entry = PairEntry{Outcome: PairRight, Number: "482913", Attempt: "att-secret"}
	w := doPhone(h, "POST", "/phone/pair", "code=abcd-efgh")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "482913") || !strings.Contains(w.Body.String(), `value="att-secret"`) ||
		!strings.Contains(w.Body.String(), `action="/phone/pair/continue"`) {
		t.Fatalf("right code: %d\n%s", w.Code, w.Body)
	}
	if f.codes[0] != "abcd-efgh" {
		t.Fatalf("code handed over %q", f.codes)
	}
	// A wrong code: the form again, nothing typed shown back.
	f.entry = PairEntry{Outcome: PairWrong, Left: 3}
	w = doPhone(h, "POST", "/phone/pair", "code=%3Cb%3Ezzzz")
	if w.Code != 400 || !strings.Contains(w.Body.String(), "3 more tries") || strings.Contains(w.Body.String(), "zzzz") {
		t.Fatalf("wrong code: %d\n%s", w.Code, w.Body)
	}
	for o, want := range map[PairOutcome]string{PairEnded: "too many", PairExpired: "expired", PairUsed: "already entered", PairFailed: "record this try"} {
		f.entry = PairEntry{Outcome: o}
		if w := doPhone(h, "POST", "/phone/pair", "code=x"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), want) {
			t.Errorf("outcome %d: %d\n%s", o, w.Code, w.Body)
		}
	}
	// The record is paired: the signin page's form before a new code was
	// made gets the signin page again and says why; a session in hand,
	// that the phone is paired.
	paired := pairedPhone()
	paired.entry = PairEntry{Outcome: PairNotPairing}
	ph := s.PhoneHandler(paired)
	if w := doPhone(ph, "POST", "/phone/pair", "code=x"); w.Code != http.StatusConflict || !isSignin(w.Body.String()) || !strings.Contains(w.Body.String(), html.EscapeString(phoneStillPaired)) {
		t.Errorf("paired, no session: %d\n%s", w.Code, w.Body)
	}
	if w := doPhone(ph, "POST", "/phone/pair", "code=x", withSession); w.Code != http.StatusConflict || isSignin(w.Body.String()) || !strings.Contains(w.Body.String(), "paired already") {
		t.Errorf("paired, with the session: %d\n%s", w.Code, w.Body)
	}
	// Two codes, or none: the guard never sees it.
	n := len(f.codes)
	for _, body := range []string{"code=a&code=b", "", "other=x", "code=" + strings.Repeat("A", 200)} {
		if w := doPhone(h, "POST", "/phone/pair", body); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", body, w.Code)
		}
	}
	if len(f.codes) != n {
		t.Fatal("a malformed form reached the guard")
	}

	// Continue before the terminal: the number again.
	f.cont = PairContinue{Outcome: ContinueWaiting, Number: "482913"}
	w = doPhone(h, "POST", "/phone/pair/continue", "attempt=att-secret")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "482913") || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("waiting: %d %v", w.Code, w.Header())
	}
	f.cont = PairContinue{Outcome: ContinueGone}
	if w := doPhone(h, "POST", "/phone/pair/continue", "attempt=x"); w.Code != http.StatusGone || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("gone: %d", w.Code)
	}
	// Confirmed: the handoff cookie, exactly, never the session, and on to
	// the shell's path.
	f.cont = PairContinue{Outcome: ContinueSet, Handoff: phoneHandoffToken}
	w = doPhone(h, "POST", "/phone/pair/continue", "attempt=att-secret")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != PhoneShellPath || f.arms.Load() != 0 {
		t.Fatalf("continue: %d %v", w.Code, w.Header())
	}
	cs := w.Header().Values("Set-Cookie")
	if len(cs) != 1 || cs[0] != PhoneHandoffCookie+"="+phoneHandoffToken+"; Path=/; Max-Age=600; HttpOnly; Secure; SameSite=Strict" {
		t.Fatalf("cookie %q", cs)
	}
	c, err := http.ParseSetCookie(cs[0])
	if err != nil || c.Domain != "" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || !strings.HasPrefix(c.Name, "__Host-") {
		t.Fatalf("cookie %+v %v", c, err)
	}
	if got := f.attempts[len(f.attempts)-1]; got != "att-secret" {
		t.Fatalf("attempt handed over %q", got)
	}
}

func withHandoff(v string) func(*http.Request) {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: PhoneHandoffCookie, Value: v}) }
}

// The handoff (docs/phone.md, "As built: pairing by QR"): a navigation
// without the session but with a live handoff gets the handoff page,
// which links the manifest; its form, the one way the session is set,
// answers a live handoff with the session cookie, the handoff cookie
// expired and a 303 to the shell, and anything else with one fixed
// refusal. A session in hand gets the 303 alone.
func TestPhoneHandoff(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	f := pairedPhone()
	h := s.PhoneHandler(f)
	f.hand = PairHandoff{Outcome: HandoffSet, Token: phoneToken}

	// The gate: the handoff page for a live handoff, at any page path.
	for _, p := range []string{"/", PhoneShellPath, "/t/a/b"} {
		w := doPhone(h, "GET", p, "", navigate, withHandoff(phoneHandoffToken))
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, `<form id="handoff" method="post" action="/phone/pair/handoff">`) ||
			!strings.Contains(body, "Tap Share, then Add to Home Screen, and open pneu from the new icon.") ||
			!strings.Contains(body, `<link rel="manifest" href="/phone/app/app.webmanifest">`) || strings.Contains(body, "Safari") ||
			!maps.Equal(pinned(w.Header()), wantHeaders(PolicyPhonePair, CacheNoStore)) || len(w.Header().Values("Set-Cookie")) != 0 {
			t.Fatalf("%s: %d %v\n%s", p, w.Code, w.Header(), body)
		}
	}
	// Not live, malformed or none: the signin page. A malformed cookie
	// never reaches the guard.
	f.handoffs = nil
	for name, mods := range map[string][]func(*http.Request){
		"none":      {navigate},
		"malformed": {navigate, withHandoff("ABC"), withHandoff(strings.ToUpper(phoneHandoffToken))},
	} {
		if w := doPhone(h, "GET", "/", "", mods...); w.Code != 200 || strings.Contains(w.Body.String(), `id="handoff"`) || !isSignin(w.Body.String()) {
			t.Errorf("%s: %d\n%s", name, w.Code, w.Body)
		}
	}
	if len(f.handoffs) != 0 {
		t.Fatalf("asked about %q", f.handoffs)
	}
	// At most four handoff cookies are asked about: a fifth, live or not,
	// is never read.
	f.hand = PairHandoff{Outcome: HandoffGone}
	var five []func(*http.Request)
	for i := range 5 {
		five = append(five, withHandoff(strings.Repeat(strconv.Itoa(i+1), 64)))
	}
	doPhone(h, "GET", "/", "", append(five, navigate)...)
	if len(f.handoffs) != 4 || f.handoffs[3] != "check "+strings.Repeat("4", 64) {
		t.Fatalf("asked about %q", f.handoffs)
	}
	f.handoffs = nil
	f.hand = PairHandoff{Outcome: HandoffGone}
	if w := doPhone(h, "GET", "/", "", navigate, withHandoff(phoneHandoffToken)); strings.Contains(w.Body.String(), `id="handoff"`) {
		t.Fatal("a gone handoff's page")
	}

	// The exchange.
	f.hand = PairHandoff{Outcome: HandoffSet, Token: phoneToken}
	f.handoffs = nil
	w := doPhone(h, "POST", PhoneHandoffPath, "", withHandoff(phoneHandoffToken))
	cs := w.Header().Values("Set-Cookie")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != PhoneShellPath || len(cs) != 2 ||
		cs[0] != PhoneCookie+"="+phoneToken+"; Path=/; Max-Age=34560000; HttpOnly; Secure; SameSite=Strict" ||
		cs[1] != PhoneHandoffCookie+"=; Path=/; Max-Age=0; HttpOnly; Secure; SameSite=Strict" || f.arms.Load() != 1 {
		t.Fatalf("exchange: %d %v, %d arms", w.Code, w.Header(), f.arms.Load())
	}
	if !slices.Equal(f.handoffs, []string{"take " + phoneHandoffToken}) {
		t.Fatalf("asked %q", f.handoffs)
	}
	// With the session already: the 303, the handoff expired, no session
	// set and nothing armed.
	w = doPhone(h, "POST", PhoneHandoffPath, "", withHandoff(phoneHandoffToken), withSession)
	cs = w.Header().Values("Set-Cookie")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != PhoneShellPath || len(cs) != 1 || !strings.HasPrefix(cs[0], PhoneHandoffCookie+"=;") || f.arms.Load() != 1 {
		t.Fatalf("with a session: %d %v", w.Code, w.Header())
	}
	// Spent, expired, unknown or another record's, or a form with any
	// field (a live handoff's included): one refusal, the signin page,
	// the handoff expired, no session.
	refused := func(name string, w *httptest.ResponseRecorder) {
		t.Helper()
		cs := w.Header().Values("Set-Cookie")
		if w.Code != http.StatusGone || !isSignin(w.Body.String()) || !strings.Contains(w.Body.String(), html.EscapeString(phoneHandoffGone)) ||
			len(cs) != 1 || !strings.HasPrefix(cs[0], PhoneHandoffCookie+"=;") {
			t.Errorf("%s: %d %v\n%s", name, w.Code, w.Header(), w.Body)
		}
	}
	f.hand = PairHandoff{Outcome: HandoffGone}
	for name, mods := range map[string][]func(*http.Request){
		"gone":      {withHandoff(phoneHandoffToken)},
		"none":      nil,
		"malformed": {withHandoff("x")},
	} {
		refused(name, doPhone(h, "POST", PhoneHandoffPath, "", mods...))
	}
	f.hand = PairHandoff{Outcome: HandoffSet, Token: phoneToken}
	f.handoffs = nil
	refused("a form with a field", doPhone(h, "POST", PhoneHandoffPath, "x=1", withHandoff(phoneHandoffToken)))
	if len(f.handoffs) != 0 {
		t.Fatalf("a form with a field asked about %q", f.handoffs)
	}
	// A pairing phone's handoff never sets the session: the pairing form.
	g := pairingPhone()
	g.hand = PairHandoff{Outcome: HandoffGone}
	if w := doPhone(s.PhoneHandler(g), "POST", PhoneHandoffPath, "", withHandoff(phoneHandoffToken)); w.Code != http.StatusGone ||
		!strings.Contains(w.Body.String(), `<form method="post" action="/phone/pair">`) || isSignin(w.Body.String()) {
		t.Fatalf("pairing: %d\n%s", w.Code, w.Body)
	}

	// Continue with the session in hand (Back to the number page in the
	// app, after the handoff): the 303 to the shell alone, nothing asked.
	f.attempts = nil
	w = doPhone(h, "POST", "/phone/pair/continue", "attempt=att-secret", withSession)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != PhoneShellPath || len(w.Header().Values("Set-Cookie")) != 0 || len(f.attempts) != 0 {
		t.Fatalf("continue with the session: %d %v, asked %q", w.Code, w.Header(), f.attempts)
	}
	// A paired phone's Continue with no attempt left (in a tab once the
	// app is in): the signin page, never advice to pair again.
	f.cont = PairContinue{Outcome: ContinueGone}
	w = doPhone(h, "POST", "/phone/pair/continue", "attempt=att-secret")
	if w.Code != http.StatusGone || !isSignin(w.Body.String()) || len(w.Header().Values("Set-Cookie")) != 0 {
		t.Fatalf("continue gone, paired: %d %v\n%s", w.Code, w.Header(), w.Body)
	}
}

// isSignin reports whether body is the gate's signin page: its two
// blocks, the in-app one hidden in the markup.
func isSignin(body string) bool {
	return strings.Contains(body, "<p>This phone pairs through its Home Screen icon. Open pneu from the icon.</p>") &&
		strings.Contains(body, `<div class="in-app" hidden>`) && strings.Contains(body, `<form method="post" action="/phone/pair">`)
}

// The handoff page and the signin page each hold what could finish a
// handoff or a pairing (a form, a button, a field) only in their in-app
// block, which the markup hides: a tab whose stylesheet didn't load, or
// whose script never ran, can press nothing there. The browser's block
// holds words alone, and pair.css sets no display that could show a
// hidden block (docs/agents/phone.md, the handoff page).
func TestPhonePairBlocks(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	for _, k := range []phonePage{{Kind: "handoff"}, {Kind: "signin", Message: "m"}} {
		w := httptest.NewRecorder()
		s.renderPhone(w, 200, k)
		doc, err := html.Parse(strings.NewReader(w.Body.String()))
		if err != nil {
			t.Fatal(err)
		}
		var blocks map[string]int
		var walk func(n *html.Node, in string)
		blocks = map[string]int{}
		walk = func(n *html.Node, in string) {
			if n.Type == html.ElementNode {
				class, hidden := "", false
				for _, a := range n.Attr {
					switch a.Key {
					case "class":
						class = a.Val
					case "hidden":
						hidden = true
					}
				}
				switch class {
				case "in-browser", "in-app":
					if in != "" || hidden != (class == "in-app") || n.Data != "div" {
						t.Errorf("%s: a %s block (%s, hidden %v) in %q", k.Kind, class, n.Data, hidden, in)
					}
					blocks[class]++
					in = class
				}
				switch n.Data {
				case "form", "button", "input", "a", "select", "textarea":
					if in != "in-app" {
						t.Errorf("%s: a <%s> outside the hidden in-app block (in %q)", k.Kind, n.Data, in)
					}
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c, in)
			}
		}
		walk(doc, "")
		if blocks["in-browser"] != 1 || blocks["in-app"] != 1 {
			t.Errorf("%s: blocks %v", k.Kind, blocks)
		}
	}
	css, err := templateFS.ReadFile("templates/phone.css")
	if err != nil {
		t.Fatal(err)
	}
	rules, err := cssRules(string(css))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		if strings.Contains(r.sel, "in-app") || strings.Contains(r.sel, "in-browser") || strings.Contains(r.sel, "hidden") || strings.Contains(r.sel, "div") || strings.Contains(r.sel, "*") {
			t.Errorf("pair.css selects a block: %q", r.sel)
		}
		if r.last("display") != "" && r.sel != "form" && r.sel != "button" {
			t.Errorf("pair.css sets display on %q", r.sel)
		}
	}
}

// The pairing pages' colours are phone-tokens.css's, each the token its
// comment names, in both schemes (pair.css can't link the tokens: its
// pages are served without a session).
func TestPairColours(t *testing.T) {
	t.Parallel()
	read := func(b []byte, err error) []cssRule {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		rules, err := cssRules(string(b))
		if err != nil {
			t.Fatal(err)
		}
		return rules
	}
	pair := read(templateFS.ReadFile("templates/phone.css"))
	tokens := read(assets.Static.ReadFile("static/phone-tokens.css"))
	one := func(rules []cssRule, at, sel string) cssRule {
		t.Helper()
		var found []cssRule
		for _, r := range rules {
			if r.at == at && r.sel == sel {
				found = append(found, r)
			}
		}
		if len(found) != 1 {
			t.Fatalf("%d rules %q under %q", len(found), sel, at)
		}
		return found[0]
	}
	for _, at := range []string{"", "@media (prefers-color-scheme: dark)"} {
		p, tk := one(pair, at, ":root"), one(tokens, at, ":root[data-phone]")
		for mine, theirs := range map[string]string{"--bg": "--group", "--fg": "--fg", "--muted": "--l2", "--cell": "--card", "--sep": "--sep", "--accent": "--accent"} {
			if got, want := p.last(mine), tk.last(theirs); got == "" || got != want {
				t.Errorf("%q: pair.css %s is %q, the tokens' %s %q", at, mine, got, theirs, want)
			}
		}
	}
}

// Every request with the session tells the guard it was seen, Pairing
// routes included; one without it never does.
func TestPhoneSessionSeen(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	f := pairedPhone()
	h := s.PhoneHandler(f)
	doPhone(h, "GET", PhoneCheckinPath, "", withSession)
	doPhone(h, "GET", "/", "", withSession, navigate)
	if n := f.seen.Load(); n != 2 {
		t.Fatalf("%d seen", n)
	}
	doPhone(h, "GET", PhoneCheckinPath, "")
	doPhone(h, "GET", "/", "", navigate)
	doPhone(h, "GET", "/", "", withPhoneCookie(strings.Repeat("0", 64)), navigate)
	if n := f.seen.Load(); n != 2 {
		t.Fatalf("%d seen without the session", n)
	}
}

// Every phone.html page links the manifest, so an icon added from any of
// them opens the shell.
func TestPhonePagesLinkManifest(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	for _, k := range []phonePage{{Kind: "pair"}, {Kind: "number", Number: "123456", Attempt: "a"}, {Kind: "handoff"}, {Kind: "signin"}, {Kind: "message", Message: "m"}} {
		w := httptest.NewRecorder()
		s.renderPhone(w, 200, k)
		if !strings.Contains(w.Body.String(), `<link rel="manifest" href="/phone/app/app.webmanifest">`) || strings.Contains(w.Body.String(), "Safari") {
			t.Errorf("%s:\n%s", k.Kind, w.Body)
		}
	}
}

// The phone's GET of / that the user started, with the session, is marked
// for resume.js's old-icon forward; a same-origin navigation, another
// page, a query and the desk never are.
func TestPhoneOldIconMark(t *testing.T) {
	// Serial: replaces embeddedShell.
	s := phoneServer(t)
	h := s.PhoneHandler(pairedPhone())
	same := []func(*http.Request){withSession, header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document")}
	for _, c := range []struct {
		target string
		mods   []func(*http.Request)
		want   bool
	}{
		{"/", []func(*http.Request){withSession, navigate}, true},
		{"/", same, false},
		{"/?x=1", []func(*http.Request){withSession, navigate}, false},
		{"/later", []func(*http.Request){withSession, navigate}, false},
	} {
		w := doPhone(h, "GET", c.target, "", c.mods...)
		if got := strings.Contains(w.Body.String(), "<html lang=\"en\" data-phone data-launch>"); w.Code != 200 || got != c.want {
			t.Errorf("%s %v: %d, marked %v", c.target, c.want, w.Code, got)
		}
	}
	if _, body := get(t, s, "/"); strings.Contains(body, "data-launch") {
		t.Error("the desk's / is marked")
	}
	// With no shell to go on to, never marked: an old icon stays on /.
	embedded := embeddedShell
	t.Cleanup(func() { embeddedShell = embedded })
	embeddedShell = func() (*shellSet, error) { return nil, errors.New("no shell") }
	s.shell.Store(nil)
	if s.currentShell() != nil {
		t.Fatal("a shell after all")
	}
	if w := doPhone(h, "GET", "/", "", withSession, navigate); w.Code != 200 || strings.Contains(w.Body.String(), "data-launch") {
		t.Errorf("no shell: %d, marked", w.Code)
	}
}

func TestPhoneOrigin(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	r := httptest.NewRequest("GET", "/", nil)
	r = r.WithContext(context.WithValue(r.Context(), phoneKey{}, phoneReq{origin: phoneOrigin}))
	if got := s.origin(r); got != phoneOrigin {
		t.Fatalf("origin %q", got)
	}
}

// The Home Screen icon: iOS reads it itself when the user adds the page,
// so it is served to a live phone with or without a session and whatever
// the request says of its site, except another site's. Only the launch
// images share that (TestPhoneLaunch), and the pages name the icon by
// the file's hash.
func TestPhoneIcon(t *testing.T) {
	t.Parallel()
	f := pairingPhone()
	s := phoneServer(t)
	h := s.PhoneHandler(f)
	icon, err := templateFS.ReadFile("templates/phone-icon.png")
	if err != nil {
		t.Fatal(err)
	}
	site := func(v string) func(*http.Request) {
		return func(r *http.Request) {
			if v == "" {
				r.Header.Del("Sec-Fetch-Site")
			} else {
				r.Header.Set("Sec-Fetch-Site", v)
			}
		}
	}
	for _, v := range []string{"", "none", "same-origin"} {
		for _, method := range []string{"GET", "HEAD"} {
			w := doPhone(h, method, PhoneIconPath+"?v=1", "", site(v))
			if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Header().Get(PolicyHeader) != string(PolicyData) ||
				w.Header().Get("Content-Length") != strconv.Itoa(len(icon)) {
				t.Errorf("%s icon, Sec-Fetch-Site %q: %d %v", method, v, w.Code, w.Header())
			}
			if method == "GET" && w.Body.String() != string(icon) {
				t.Errorf("icon, Sec-Fetch-Site %q: %d bytes", v, w.Body.Len())
			}
			if method == "HEAD" && w.Body.Len() != 0 {
				t.Errorf("HEAD icon carried a body")
			}
		}
	}
	// As a navigation and as an image, as the system or Safari may ask.
	for _, mods := range [][]func(*http.Request){
		{site("none"), navigate},
		{site(""), func(r *http.Request) { r.Header.Set("Sec-Fetch-Dest", "image") }},
	} {
		if w := doPhone(h, "GET", PhoneIconPath, "", mods...); w.Code != 200 {
			t.Errorf("icon: %d", w.Code)
		}
	}
	for _, v := range []string{"cross-site", "same-site", "bogus"} {
		if w := doPhone(h, "GET", PhoneIconPath, "", site(v)); w.Code != 403 {
			t.Errorf("icon, Sec-Fetch-Site %q: %d", v, w.Code)
		}
	}
	// Only a GET or HEAD, and only the path as written: the site check
	// refuses anything else before the phone is even looked up.
	before := f.identifies.Load()
	if w := doPhone(h, "POST", PhoneIconPath, "", site("")); w.Code != 403 || !strings.Contains(w.Body.String(), "cross-site") {
		t.Errorf("POST icon: %d %q", w.Code, w.Body.String())
	}
	for _, path := range []string{"//phone/icon.png", "/phone/./icon.png", "/phone/%69con.png", "/phone/icon.png/", "/phone/../phone/icon.png", "/phone/icon%2Epng"} {
		for _, v := range []string{"", "none"} {
			r := httptest.NewRequest("GET", "https://"+phoneHost+path, nil)
			r.Host = phoneHost
			if v != "" {
				r.Header.Set("Sec-Fetch-Site", v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 403 || !strings.Contains(w.Body.String(), "cross-site") {
				t.Errorf("GET %s, Sec-Fetch-Site %q: %d %q", path, v, w.Code, w.Body.String())
			}
		}
	}
	if n := f.identifies.Load(); n != before {
		t.Errorf("a refused spelling reached Identify %d times", n-before)
	}
	for _, c := range []struct {
		method, site string
		want         bool
	}{{"GET", "", true}, {"HEAD", "none", true}, {"GET", "same-origin", true}, {"POST", "", false}, {"PUT", "none", false}, {"GET", "cross-site", false}, {"GET", "same-site", false}} {
		r := httptest.NewRequest(c.method, PhoneIconPath, nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if got := phoneHomeScreenSite(r); got != c.want {
			t.Errorf("phoneHomeScreenSite(%s, %q) = %v", c.method, c.site, got)
		}
	}
	// Not a live phone's connection: nothing, the icon included.
	f.mu.Lock()
	f.ok = false
	f.mu.Unlock()
	if w := doPhone(h, "GET", PhoneIconPath, "", site("")); w.Code != 403 {
		t.Errorf("icon to a stranger: %d", w.Code)
	}
	f.mu.Lock()
	f.ok = true
	f.mu.Unlock()
	// Another host name.
	if w := doPhone(h, "GET", PhoneIconPath, "", site(""), func(r *http.Request) { r.Host = "elsewhere.example:7321" }); w.Code != 421 {
		t.Errorf("icon on another host: %d", w.Code)
	}
	// The exemption is the Home Screen's alone: every other phone route still
	// refuses a request that doesn't say it is the page's own, from a
	// phone being paired and from a paired one holding its session.
	// (Stand-in handlers: a route wrongly reached answers 409 at once,
	// where the real /events would hold the test open.)
	stubs := slices.Clone(Routes)
	for i := range stubs {
		stubs[i].Handler = func(*Server) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "reached", http.StatusConflict) })
		}
	}
	stubPairing, stubPaired := s.phoneHandler(pairingPhone(), stubs), s.phoneHandler(pairedPhone(), stubs)
	paired := s.PhoneHandler(pairedPhone())
	session := withPhoneCookie(phoneToken)
	for _, rt := range Routes {
		if !onPhone(&rt) || rt.HomeScreen {
			continue
		}
		for _, v := range []string{"", "cross-site", "same-site", "none"} {
			for name, w := range map[string]*httptest.ResponseRecorder{
				"pairing": doPhone(stubPairing, rt.Method, samplePath(rt.Pattern), "", site(v)),
				"paired":  doPhone(stubPaired, rt.Method, samplePath(rt.Pattern), "", session, site(v)),
			} {
				if w.Code != 403 || !strings.Contains(w.Body.String(), "refused") && v != "none" {
					t.Errorf("%s: %s %s, Sec-Fetch-Site %q: %d %q", name, rt.Method, rt.Pattern, v, w.Code, w.Body.String())
				}
			}
		}
	}
	var home []string
	for _, rt := range Routes {
		if rt.HomeScreen {
			home = append(home, rt.Pattern)
			if !rt.PhoneOnly || !rt.Pairing || rt.Method != "GET" {
				t.Errorf("Home Screen route %+v", rt)
			}
		}
	}
	if !slices.Equal(home, []string{PhoneIconPath, PhoneLaunchPath}) {
		t.Errorf("Home Screen routes %q", home)
	}
	// The flag set on a third route by mistake exempts nothing: the
	// handler names the two paths itself.
	for i := range stubs {
		stubs[i].HomeScreen = stubs[i].Pattern == "/phone/pair.css" || stubs[i].HomeScreen
	}
	for _, v := range []string{"", "none"} {
		if w := doPhone(s.phoneHandler(pairingPhone(), stubs), "GET", "/phone/pair.css", "", site(v)); w.Code != 403 {
			t.Errorf("a third flagged route, Sec-Fetch-Site %q: %d", v, w.Code)
		}
	}

	// Both the pairing page and the app's page name the icon by its hash,
	// so a changed file is a changed URL.
	sum := sha256.Sum256(icon)
	link := `<link rel="apple-touch-icon" href="` + PhoneIconPath + "?v=" + hex.EncodeToString(sum[:4]) + `">`
	if body := doPhone(h, "GET", "/", "", navigate).Body.String(); !strings.Contains(body, link) {
		t.Errorf("the pairing page doesn't link the icon:\n%s", body)
	}
	if w := doPhone(paired, "GET", PhoneIconPath, "", site("")); w.Code != 200 {
		t.Errorf("icon to a paired phone with no cookie: %d", w.Code)
	}
	if w := doPhone(paired, "GET", PhoneIconPath, "", session); w.Code != 200 {
		t.Errorf("icon to a paired phone's page: %d", w.Code)
	}
	body := doPhone(paired, "GET", "/", "", session, navigate).Body.String()
	for _, want := range []string{link, `<meta name="apple-mobile-web-app-capable" content="yes">`, `<meta name="apple-mobile-web-app-title" content="pneu">`} {
		if !strings.Contains(body, want) {
			t.Errorf("the phone's app page lacks %s", want)
		}
	}
	// Opaque, square, 180: iOS paints transparency black and cuts the
	// corners itself.
	img, err := png.Decode(bytes.NewReader(icon))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 180 || b.Dy() != 180 {
		t.Errorf("icon is %v", b)
	}
	if o, ok := img.(interface{ Opaque() bool }); !ok || !o.Opaque() {
		t.Error("icon isn't opaque")
	}
}
