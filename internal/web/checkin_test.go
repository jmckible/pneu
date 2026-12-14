package web

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The check-in's two answers, byte for byte: a session gets its record's
// reset number and the oldest shell; anything else only that it has no
// session. Either way a 200 of data, application/json, no-store.
func TestPhoneCheckin(t *testing.T) {
	s := phoneServer(t)
	var rt *Route
	for i := range Routes {
		if Routes[i].Pattern == PhoneCheckinPath {
			if rt != nil {
				t.Fatal("two check-in routes")
			}
			rt = &Routes[i]
		}
	}
	if rt == nil || rt.Method != "GET" || !rt.PhoneOnly || !rt.Pairing || rt.Phone || rt.HomeScreen || rt.Worker || rt.Versioned ||
		rt.Cache != CacheNoStore || len(rt.Types) != 1 || !slices.Equal(rt.Types[PolicyData], []string{"application/json", "text/plain"}) {
		t.Fatalf("the check-in's entry: %+v", rt)
	}

	paired := pairedPhone()
	paired.id.Reset = 41
	const none = `{"version":1,"session":false}`
	for _, c := range []struct {
		name  string
		f     *fakePhone
		mods  []func(*http.Request)
		want  string
		reset uint64
	}{
		{"the session", paired, []func(*http.Request){withSession}, `{"version":1,"session":true,"reset":41,"oldest":1}`, 41},
		{"no cookie", paired, nil, none, 0},
		{"another token", paired, []func(*http.Request){withPhoneCookie(strings.Repeat("0", 64))}, none, 0},
		{"a short one", paired, []func(*http.Request){withPhoneCookie(phoneToken[:63])}, none, 0},
		{"a phone still pairing, with the token", pairingPhone(), []func(*http.Request){withSession}, none, 0},
	} {
		w := doPhone(s.PhoneHandler(c.f), "GET", PhoneCheckinPath, "", c.mods...)
		if w.Code != 200 || w.Body.String() != c.want || w.Header().Get("Content-Type") != "application/json" ||
			w.Header().Get("Content-Length") != strconv.Itoa(len(c.want)) || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyData, CacheNoStore)) {
			t.Errorf("%s: %d %q %v", c.name, w.Code, w.Body, w.Header())
		}
	}
	// The number is the record's as Identify gives it, on every request.
	paired.mu.Lock()
	paired.id.Reset = 1 << 53
	paired.mu.Unlock()
	if w := doPhone(s.PhoneHandler(paired), "GET", PhoneCheckinPath, "", withSession); w.Body.String() != `{"version":1,"session":true,"reset":9007199254740992,"oldest":1}` {
		t.Errorf("the bound: %q", w.Body)
	}

	h := s.PhoneHandler(paired)
	// Not a page: a navigation the user started is refused, with a
	// session or without; HEAD is no method of it.
	for _, mods := range [][]func(*http.Request){{withSession, navigate}, {navigate}} {
		if w := doPhone(h, "GET", PhoneCheckinPath, "", mods...); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "{") {
			t.Errorf("a none navigation: %d %q", w.Code, w.Body)
		}
	}
	for _, mods := range [][]func(*http.Request){{withSession}, nil} {
		if w := doPhone(h, "HEAD", PhoneCheckinPath, "", mods...); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("HEAD: %d", w.Code)
		}
	}
	// Another site's request is refused before anything.
	if w := doPhone(h, "GET", PhoneCheckinPath, "", withSession, header("Sec-Fetch-Site", "same-site")); w.Code != http.StatusForbidden {
		t.Errorf("same-site: %d", w.Code)
	}
	// Only at its path as spelled, with no query, not even "?". Without a
	// session, a path that isn't the route's is refused as any other.
	for _, target := range []string{PhoneCheckinPath + "?", PhoneCheckinPath + "?x=1", PhoneCheckinPath + "?v=1", "/phone/%63heckin", PhoneCheckinPath + "/", "/phone/checkin.json"} {
		for _, mods := range [][]func(*http.Request){{withSession}, nil} {
			w := doPhone(h, "GET", target, "", mods...)
			if w.Code != http.StatusNotFound && (mods != nil || w.Code != http.StatusForbidden) || strings.Contains(w.Body.String(), "{") {
				t.Errorf("%s, session %v: %d %q", target, mods != nil, w.Code, w.Body)
			}
		}
	}
	if w := doPhone(h, "POST", PhoneCheckinPath, "", withSession); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
}

// The shell carries its number on one line, and the server never calls
// its own shell too old: oldestShell <= SHELL_NUMBER, both at least 1.
func TestShellNumber(t *testing.T) {
	b, err := webStatic("shell.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*var SHELL_NUMBER = ([0-9]+);$`).FindAllStringSubmatch(string(b), -1)
	if len(m) != 1 || strings.Count(string(b), "SHELL_NUMBER =") != 1 {
		t.Fatalf("SHELL_NUMBER lines %v", m)
	}
	n, err := strconv.Atoi(m[0][1])
	if err != nil || n < 1 || oldestShell < 1 || oldestShell > n {
		t.Fatalf("SHELL_NUMBER %s, oldestShell %d", m[0][1], oldestShell)
	}
}

// The 303 that completes pairing clears the origin's cache and storage,
// and nothing else of pairing does: not the number again, not an ended
// attempt, not a bad form, not the code's post.
func TestPairingClearsSite(t *testing.T) {
	s := phoneServer(t)
	f := pairingPhone()
	h := s.PhoneHandler(f)
	for name, c := range map[string]struct {
		cont PairContinue
		body string
		code int
	}{
		"waiting":  {PairContinue{Outcome: ContinueWaiting, Number: "482913"}, "attempt=a", http.StatusConflict},
		"gone":     {PairContinue{Outcome: ContinueGone}, "attempt=a", http.StatusGone},
		"bad form": {PairContinue{Outcome: ContinueSet, Token: phoneToken}, "attempt=a&attempt=b", http.StatusBadRequest},
	} {
		f.cont = c.cont
		if w := doPhone(h, "POST", "/phone/pair/continue", c.body); w.Code != c.code || w.Header().Get("Clear-Site-Data") != "" {
			t.Errorf("%s: %d %v", name, w.Code, w.Header())
		}
	}
	f.entry = PairEntry{Outcome: PairRight, Number: "482913", Attempt: "a"}
	if w := doPhone(h, "POST", "/phone/pair", "code=ABCD-EFGH"); w.Code != 200 || w.Header().Get("Clear-Site-Data") != "" {
		t.Errorf("the code: %d %v", w.Code, w.Header())
	}
	f.cont = PairContinue{Outcome: ContinueSet, Token: phoneToken}
	w := doPhone(h, "POST", "/phone/pair/continue", "attempt=a")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" || len(w.Header().Values("Set-Cookie")) != 1 {
		t.Fatalf("continue: %d %v", w.Code, w.Header())
	}
	if v := w.Header().Values("Clear-Site-Data"); len(v) != 1 || v[0] != ClearSiteData {
		t.Fatalf("Clear-Site-Data %q", v)
	}
	// The pairing gate's own pages, and the pairing routes, never.
	for _, target := range []string{"/", PhoneShellPath, "/phone/pair.css", PhoneManifestPath, PhoneCheckinPath} {
		for _, mods := range [][]func(*http.Request){nil, {header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document")}} {
			if w := doPhone(h, "GET", target, "", mods...); w.Header().Get("Clear-Site-Data") != "" {
				t.Errorf("%s: cleared", target)
			}
		}
	}
}

// The mark is the phone writer's, on that route's 303 alone: the desk's
// writer, another route and another status ignore it, and whatever a
// handler set itself is replaced.
func TestClearSiteOnPairingWriter(t *testing.T) {
	var cont, pair *Route
	for i := range Routes {
		switch Routes[i].Method + " " + Routes[i].Pattern {
		case "POST " + phoneContinuePath:
			cont = &Routes[i]
		case "POST /phone/pair":
			pair = &Routes[i]
		}
	}
	for _, c := range []struct {
		name  string
		phone bool
		rt    *Route
		code  int
		want  bool
	}{
		{"the phone's 303", true, cont, http.StatusSeeOther, true},
		{"the desk's writer", false, cont, http.StatusSeeOther, false},
		{"another route", true, pair, http.StatusSeeOther, false},
		{"no route", true, nil, http.StatusSeeOther, false},
		{"a 302", true, cont, http.StatusFound, false},
		{"a 200", true, cont, http.StatusOK, false},
	} {
		for _, marked := range []bool{false, true} {
			rec := httptest.NewRecorder()
			pw := &policyWriter{ResponseWriter: rec, r: httptest.NewRequest("POST", phoneContinuePath, nil), route: c.rt, phone: c.phone}
			pw.Header().Set("Clear-Site-Data", `"*"`)
			if marked {
				clearSiteOnPairing(pw)
			}
			pw.Header().Set("Content-Type", "text/plain; charset=utf-8")
			pw.WriteHeader(c.code)
			got := rec.Header().Values("Clear-Site-Data")
			if want := c.want && marked; want != (len(got) == 1 && got[0] == ClearSiteData) || !want && len(got) != 0 {
				t.Errorf("%s, marked %v: %q", c.name, marked, got)
			}
		}
	}
}

// Checker holds Clear-Site-Data on the phone to a navigation on a route
// that isn't a pairing one, and to pairing's 303, with the one value.
func TestCheckerClearSite(t *testing.T) {
	var cont, list, checkin *Route
	for i := range Routes {
		switch Routes[i].Method + " " + Routes[i].Pattern {
		case "POST " + phoneContinuePath:
			cont = &Routes[i]
		case "GET /{$}":
			list = &Routes[i]
		case "GET " + PhoneCheckinPath:
			checkin = &Routes[i]
		}
	}
	c := Checker{Origin: phoneOrigin, Phone: true}
	nav := func() *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		return r
	}
	fetch := httptest.NewRequest("GET", "/", nil)
	post := httptest.NewRequest("POST", phoneContinuePath, nil)
	hdr := func(p Policy, ctype string, cs ...string) http.Header {
		h := http.Header{}
		h.Set(PolicyHeader, string(p))
		if ctype != "" {
			h.Set("Content-Type", ctype)
		}
		for _, v := range cs {
			h.Add("Clear-Site-Data", v)
		}
		return h
	}
	redirect := func(cs ...string) http.Header {
		h := hdr(PolicyData, "", cs...)
		h.Set("Location", "/")
		return h
	}
	for _, k := range []struct {
		name   string
		rt     *Route
		status int
		h      http.Header
		r      *http.Request
		ok     bool
	}{
		{"pairing's 303", cont, http.StatusSeeOther, redirect(ClearSiteData), post, true},
		{"pairing's 303 without it", cont, http.StatusSeeOther, redirect(), post, true},
		{"pairing's 409", cont, http.StatusConflict, hdr(PolicyData, "text/plain", ClearSiteData), post, false},
		{"another value", cont, http.StatusSeeOther, redirect(`"*"`), post, false},
		{"twice", cont, http.StatusSeeOther, redirect(ClearSiteData, ClearSiteData), post, false},
		{"a session's navigation", list, 200, hdr(PolicyPhoneApp, "text/html", ClearSiteData), nav(), true},
		{"an unrouted navigation", nil, 404, hdr(PolicyData, "text/plain", ClearSiteData), nav(), true},
		{"a fetch", list, 200, hdr(PolicyPhoneApp, "text/html", ClearSiteData), fetch, false},
		{"a pairing route's navigation", checkin, 200, hdr(PolicyData, "application/json", ClearSiteData), nav(), false},
		{"the gate's page", &phoneGate, 200, hdr(PolicyPhonePair, "text/html", ClearSiteData), nav(), false},
	} {
		if err := c.Check(k.rt, k.status, k.h, k.r); (err == nil) != k.ok {
			t.Errorf("%s: %v", k.name, err)
		}
	}
	// Off the phone the rule isn't this one's.
	if err := (Checker{Origin: "http://pneu.localhost:7317"}).Check(list, 200, hdr(PolicyApp, "text/html", ClearSiteData), fetch); err != nil {
		t.Errorf("the desk: %v", err)
	}
}
