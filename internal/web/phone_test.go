package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const (
	phoneHost   = "host.tailnet-example.ts.net:7321"
	phoneOrigin = "https://" + phoneHost
	phoneToken  = "5d0b9a3c7e1f2a4b6c8d0e2f4a6b8c0d1e3f5a7b9c1d3e5f7a9b1c3d5e7f9a1b"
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
	codes      []string
	attempts   []string
	identifies atomic.Int32
	clear      atomic.Bool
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
func (f *fakePhone) TakeClearSite(PhoneID) bool { return f.clear.CompareAndSwap(true, false) }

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

// The table three ways, each pinned: what loopback serves, what a peer
// serves, and what a phone serves. A route is on the phone only by its
// own flag, and in this step only the phone's own four are: no mail, no
// app page, no /events, no /static/.
func TestListenerRoutes(t *testing.T) {
	s := phoneServer(t)
	// The patterns each mux matches: the phone's page shares the inbox's
	// "/", which the handler walk below tells apart.
	served := func(mux *http.ServeMux) map[string]bool {
		out := map[string]bool{}
		for _, rt := range Routes {
			key := rt.Method + " " + rt.Pattern
			if _, pat := mux.Handler(httptest.NewRequest(rt.Method, samplePath(rt.Pattern), nil)); pat == key {
				out[key] = true
			}
		}
		return out
	}
	all := map[string]bool{}
	for _, rt := range Routes {
		if !rt.PhoneOnly {
			all[rt.Method+" "+rt.Pattern] = true
		}
	}
	except := func(drop ...string) map[string]bool {
		out := maps.Clone(all)
		for _, d := range drop {
			if !out[d] {
				t.Fatalf("%s isn't in the table", d)
			}
			delete(out, d)
		}
		return out
	}
	client := []string{"GET /client/link", "POST /client/retry", "GET /client/static/"}
	for name, c := range map[string]struct{ got, want map[string]bool }{
		"loopback": {served(s.serveRoutes()), except(append(client, "GET /peer/hello")...)},
		"peer":     {served(s.peerRoutes()), except(append(client, "GET /open", "GET /theme.css")...)},
		"phone":    {served(s.phoneRoutes()), map[string]bool{"GET /{$}": true, "POST /phone/pair": true, "POST /phone/pair/continue": true, "GET /phone/pair.css": true}},
	} {
		if !maps.Equal(c.got, c.want) {
			t.Errorf("%s serves:\n got %v\nwant %v", name, slices.Sorted(maps.Keys(c.got)), slices.Sorted(maps.Keys(c.want)))
		}
	}
	var phoneOnly []string
	for _, rt := range Routes {
		if rt.PhoneOnly {
			phoneOnly = append(phoneOnly, rt.Method+" "+rt.Pattern)
		}
	}
	if !slices.Equal(phoneOnly, []string{"GET /{$}", "POST /phone/pair", "POST /phone/pair/continue", "GET /phone/pair.css"}) {
		t.Errorf("PhoneOnly routes %v", phoneOnly)
	}
	for _, rt := range Routes {
		if rt.Phone {
			t.Errorf("%s %s is on the phone: no mail or app route is, in this step", rt.Method, rt.Pattern)
		}
		if rt.PhoneOnly && (rt.Local || rt.Upstream || rt.PeerOnly || rt.ClientOnly) {
			t.Errorf("%s %s: a phone route with another listener's flag", rt.Method, rt.Pattern)
		}
	}

	// And through the handler, with a live session: every route of the
	// table that isn't the phone's answers as something else (404, 405,
	// or the phone's own page for the inbox's "/"), never as itself.
	f := pairedPhone()
	var mu sync.Mutex
	var answered []*Route
	check := s.Auth.check
	s.Auth.check = func(rt *Route, status int, h http.Header, r *http.Request) {
		check(rt, status, h, r)
		mu.Lock()
		answered = append(answered, rt)
		mu.Unlock()
	}
	h := s.PhoneHandler(f)
	for i := range Routes {
		rt := &Routes[i]
		if onPhone(rt) {
			continue
		}
		mu.Lock()
		answered = nil
		mu.Unlock()
		w := doPhone(h, rt.Method, samplePath(rt.Pattern), "", withPhoneCookie(phoneToken))
		mu.Lock()
		got := answered
		mu.Unlock()
		if len(got) != 1 || got[0] == rt || got[0] != nil && !got[0].PhoneOnly {
			t.Errorf("%s %s on the phone: %d answered by %v", rt.Method, rt.Pattern, w.Code, got)
		}
		if p := w.Header().Get(PolicyHeader); !phoneClass(Policy(p)) {
			t.Errorf("%s %s on the phone: class %q", rt.Method, rt.Pattern, p)
		}
	}
	for _, p := range []string{"/static/app.js", "/events", "/theme.css", "/open?nonce=x", "/t/personal/0001", "/status", "/peer/hello", "/client/link", "/sw.js"} {
		if w := doPhone(h, "GET", p, "", withPhoneCookie(phoneToken)); w.Code != http.StatusNotFound {
			t.Errorf("phone GET %s: %d", p, w.Code)
		}
	}
}

func TestPhoneGuard(t *testing.T) {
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

	// The session: the paired page.
	w := doPhone(h, "GET", "/", "", session, navigate)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "paired with pneu as <strong>iphone</strong>") || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyPhonePair, CacheNoStore)) {
		t.Fatalf("home: %d %v\n%s", w.Code, w.Header(), w.Body)
	}
	if strings.Contains(w.Body.String(), "<script") || w.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("a phone page with script, or HSTS")
	}
	// Another phone's cookie, a planted one beside ours, or none.
	for name, mods := range map[string][]func(*http.Request){
		"wrong token": {withPhoneCookie(strings.Repeat("0", 64))},
		"none":        nil,
		"short":       {withPhoneCookie(phoneToken[:63])},
	} {
		w := doPhone(h, "GET", "/t/personal/0001?q=a", "", append(mods, navigate)...)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `href="/t/personal/0001?q=a"`) || !strings.Contains(w.Body.String(), "Continue to pneu") {
			t.Errorf("%s: no tap page: %d\n%s", name, w.Code, w.Body)
		}
		// Not a navigation: refused.
		if w := doPhone(h, "GET", "/", "", mods...); w.Code != http.StatusForbidden {
			t.Errorf("%s, a fetch: %d", name, w.Code)
		}
	}
	if w := doPhone(h, "GET", "/", "", withPhoneCookie(strings.Repeat("0", 64)), session, navigate); w.Code != 200 || !strings.Contains(w.Body.String(), "paired with pneu") {
		t.Fatalf("a planted cookie beside the session: %d", w.Code)
	}
	// The tap page's link is a local path, or "/".
	for _, p := range []string{"/%2f%2fevil.example", "//evil.example/x"} {
		w := doPhone(h, "GET", p, "", navigate)
		if !strings.Contains(w.Body.String(), `href="/"`) {
			t.Errorf("tap link for %q:\n%s", p, w.Body)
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
	}
}

func TestPhonePairing(t *testing.T) {
	s := phoneServer(t)
	f := pairingPhone()
	h := s.PhoneHandler(f)

	// Without a session, a navigation anywhere gets the pairing form: no
	// script, its own class.
	for _, p := range []string{"/", "/t/a/b", "/phone/x"} {
		w := doPhone(h, "GET", p, "", navigate)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, `action="/phone/pair"`) || strings.Contains(body, "<script") ||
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
	for o, want := range map[PairOutcome]string{PairEnded: "too many", PairExpired: "expired", PairUsed: "already entered", PairNotPairing: "paired already", PairFailed: "record this try"} {
		f.entry = PairEntry{Outcome: o}
		if w := doPhone(h, "POST", "/phone/pair", "code=x"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), want) {
			t.Errorf("outcome %d: %d\n%s", o, w.Code, w.Body)
		}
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
	// Confirmed: the cookie, exactly, and home.
	f.cont = PairContinue{Outcome: ContinueSet, Token: phoneToken}
	w = doPhone(h, "POST", "/phone/pair/continue", "attempt=att-secret")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("continue: %d %v", w.Code, w.Header())
	}
	cs := w.Header().Values("Set-Cookie")
	if len(cs) != 1 || cs[0] != PhoneCookie+"="+phoneToken+"; Path=/; Max-Age=34560000; HttpOnly; Secure; SameSite=Strict" {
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

// The phone listener's writer answers only its own classes: a handler
// that builds an app page, a part or a PDF gets a fixed 500 instead, its
// body dropped.
func TestPhoneWriterRefusesDeskClasses(t *testing.T) {
	for _, p := range []Policy{"", PolicyApp, PolicyCompose, PolicyPart, PolicyPDF, PolicyStaticSVG} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/", nil)
		w := &policyWriter{ResponseWriter: rec, r: r, phone: true}
		if p != "" {
			usePolicy(w, p)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Disposition", "inline")
		w.WriteHeader(200)
		if _, err := w.Write([]byte("<p>mail</p>")); err == nil {
			t.Errorf("%q: body written", p)
		}
		if rec.Code != 500 || rec.Header().Get(PolicyHeader) != "data" || strings.Contains(rec.Body.String(), "mail") ||
			rec.Header().Get("Content-Disposition") != "" || rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("%q: %d %v %q", p, rec.Code, rec.Header(), rec.Body)
		}
	}
}

func TestPhoneOrigin(t *testing.T) {
	s := phoneServer(t)
	r := httptest.NewRequest("GET", "/", nil)
	r = r.WithContext(context.WithValue(r.Context(), phoneKey{}, phoneReq{origin: phoneOrigin}))
	if got := s.origin(r); got != phoneOrigin {
		t.Fatalf("origin %q", got)
	}
}
