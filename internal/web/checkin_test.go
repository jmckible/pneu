package web

import (
	"encoding/json"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/testmail"
)

const testMark = "3f9a0c1e5b7d2468.2"

// emptySnapshot is the snapshot of a server with no accounts.
const emptySnapshot = `{"version":1,"accounts":[],"failed":[],"sections":false,"rows":[],"fold":[],"more":false,"unsorted":0}`

// The check-in's two answers, byte for byte: a session gets its pairing's
// reset mark, the oldest shell and the snapshot's hash; anything else
// only that it has no session. Either way a 200 of data,
// application/json, no-store.
func TestPhoneCheckin(t *testing.T) {
	t.Parallel()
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
	paired.id.Reset = testMark
	const none = `{"version":1,"session":false}`
	for _, c := range []struct {
		name string
		f    *fakePhone
		mods []func(*http.Request)
		want string
	}{
		{"the session", paired, []func(*http.Request){withSession}, `{"version":1,"session":true,"reset":"` + testMark + `","oldest":1,"snapshot":"` + hashHex(emptySnapshot) + `"}`},
		{"no cookie", paired, nil, none},
		{"another token", paired, []func(*http.Request){withPhoneCookie(strings.Repeat("0", 64))}, none},
		{"a short one", paired, []func(*http.Request){withPhoneCookie(phoneToken[:63])}, none},
		{"a phone still pairing, with the token", pairingPhone(), []func(*http.Request){withSession}, none},
	} {
		w := doPhone(s.PhoneHandler(c.f), "GET", PhoneCheckinPath, "", c.mods...)
		if w.Code != 200 || w.Body.String() != c.want || w.Header().Get("Content-Type") != "application/json" ||
			w.Header().Get("Content-Length") != strconv.Itoa(len(c.want)) || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyData, CacheNoStore)) {
			t.Errorf("%s: %d %q %v", c.name, w.Code, w.Body, w.Header())
		}
	}
	// The mark is the pairing's as Identify gives it, on every request,
	// and another phone's is its own.
	other := pairedPhone()
	other.id.Name, other.id.Reset = "ipad", "c0ffee0123456789.0"
	for f, want := range map[*fakePhone]string{paired: "3f9a0c1e5b7d2468.3", other: "c0ffee0123456789.0"} {
		f.mu.Lock()
		if f == paired {
			f.id.Reset = want
		}
		f.mu.Unlock()
		w := doPhone(s.PhoneHandler(f), "GET", PhoneCheckinPath, "", withSession)
		var got struct{ Reset string }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Reset != want {
			t.Errorf("%s: %q %v", f.id.Name, w.Body, err)
		}
	}

	// The mark goes into the answer as it is, so only 16 lowercase hex
	// digits, one dot and digits do; anything else, or none, is a 503 the
	// shell acts on as an outage, and its words carry nothing of it.
	const h16 = "3f9a0c1e5b7d2468"
	for _, mark := range []string{"", "1", h16, h16 + ".", ".1", h16 + ".2.3", h16 + ".-2", h16 + ".2 ", " " + h16 + ".2", h16 + `.2","x":"`, h16 + `.2\`,
		h16 + ".2\n", h16 + ".12345678", h16[:15] + ".2", h16 + "0.2", strings.ToUpper(h16) + ".2", h16[:15] + "g.2", h16[:15] + "１.2",
		"1797300000.2", "0.0", h16 + ".1e3", h16 + ".0x1", "-" + h16[1:] + ".2"} {
		f := pairedPhone()
		f.id.Reset = mark
		w := doPhone(s.PhoneHandler(f), "GET", PhoneCheckinPath, "", withSession)
		if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "{") || mark != "" && strings.Contains(w.Body.String(), mark) {
			t.Errorf("mark %q: %d %q", mark, w.Code, w.Body)
		}
	}
	for _, mark := range []string{"0000000000000000.0", h16 + ".2", "ffffffffffffffff.9999999", h16 + ".1234567"} {
		if !validMark(mark) {
			t.Errorf("%q refused", mark)
		}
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
	// Only at its path as spelled, with no query, not even "?". A target
	// the mux gives the route is the handler's 404, with a session or
	// without (a Pairing route needs none to reach its handler); one it
	// doesn't is no route: 404 to a session, and without one the 403 every
	// fetch that isn't a pairing route's gets.
	for target, without := range map[string]int{
		PhoneCheckinPath + "?":    http.StatusNotFound,
		PhoneCheckinPath + "?x=1": http.StatusNotFound,
		PhoneCheckinPath + "?v=1": http.StatusNotFound,
		"/phone/%63heckin":        http.StatusNotFound,
		PhoneCheckinPath + "/":    http.StatusForbidden,
		"/phone/checkin.json":     http.StatusForbidden,
		"/phone/checkin/x":        http.StatusForbidden,
		"/phone/" + "Checkin":     http.StatusForbidden,
		"/phone/checkin%2f":       http.StatusForbidden,
	} {
		for _, mods := range [][]func(*http.Request){{withSession}, nil} {
			want := without
			if mods != nil {
				want = http.StatusNotFound
			}
			w := doPhone(h, "GET", target, "", mods...)
			if w.Code != want || strings.Contains(w.Body.String(), "{") {
				t.Errorf("%s, session %v: %d %q, want %d", target, mods != nil, w.Code, w.Body, want)
			}
		}
	}
	if w := doPhone(h, "POST", PhoneCheckinPath, "", withSession); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
}

// Without the session the check-in reads nothing of mail or accounts, and
// a session's mark that isn't known stops it before any: on a server with
// accounts, no notmuch command runs.
func TestPhoneCheckinWithoutSessionReadsNoMail(t *testing.T) {
	t.Parallel()
	s, _ := whyFixture(t)
	runs := notmuchLog(t, s)
	unknown := pairedPhone()
	for _, f := range []*fakePhone{pairedPhone(), pairingPhone()} {
		for _, mods := range [][]func(*http.Request){{withPhoneCookie(strings.Repeat("0", 64))}, nil} {
			if w := doPhone(s.PhoneHandler(f), "GET", PhoneCheckinPath, "", mods...); w.Code != 200 || w.Body.String() != `{"version":1,"session":false}` {
				t.Fatalf("%d %q", w.Code, w.Body)
			}
		}
	}
	if w := doPhone(s.PhoneHandler(unknown), "GET", PhoneCheckinPath, "", withSession); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("an unknown mark: %d", w.Code)
	}
	if got := runs(); len(got) != 0 {
		t.Fatalf("the check-in ran notmuch: %q", got)
	}
	// The log is of the notmuch the server runs.
	paired := pairedPhone()
	paired.id.Reset = testMark
	doPhone(s.PhoneHandler(paired), "GET", PhoneCheckinPath, "", withSession)
	if len(runs()) == 0 {
		t.Fatal("the stand-in notmuch isn't the one the server runs")
	}
}

// A session's check-in logs nothing when the mail reads, and with each
// notmuch run failing logs only account names, counts and fixed words.
func TestPhoneCheckinLogs(t *testing.T) {
	// Serial: reads back the process's log.
	checkSnapshotLogs(t, func(t *testing.T, s *Server) {
		paired := pairedPhone()
		paired.id.Reset = testMark
		if w := doPhone(s.PhoneHandler(paired), "GET", PhoneCheckinPath, "", withSession); w.Code != 200 {
			t.Fatalf("check-in: %d %q", w.Code, w.Body)
		}
	})
}

// A session's check-in reads what the snapshot reads, the same commands
// on a server as cold as the snapshot's, and writes nothing: no tag, no
// new, the database's revision and its unread mail as they were.
func TestPhoneCheckinReadsWhatSnapshotReads(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	before := mailState(t, env)
	s1, s2 := serverFor(t, env.Accounts), serverFor(t, env.Accounts)
	w, _ := whyFixture(t)
	s1.Attention, s2.Attention = w.Attention, w.Attention
	paired := pairedPhone()
	paired.id.Reset = testMark
	runs := notmuchLog(t, s1, s2)
	if w := doPhone(s1.PhoneHandler(paired), "GET", PhoneCheckinPath, "", withSession); w.Code != 200 {
		t.Fatalf("check-in %d", w.Code)
	}
	checkin := runs()
	if w := doPhone(s2.PhoneHandler(paired), "GET", PhoneSnapshotPath, "", withSession); w.Code != 200 {
		t.Fatalf("snapshot %d", w.Code)
	}
	snap := runs()[len(checkin):]
	slices.Sort(checkin)
	slices.Sort(snap)
	if len(checkin) == 0 || !slices.Equal(checkin, snap) {
		t.Errorf("the check-in ran\n%q\nthe snapshot\n%q", checkin, snap)
	}
	for _, c := range checkin {
		if sub := strings.Fields(c)[1]; !slices.Contains([]string{"search", "show", "count", "config"}, sub) {
			t.Errorf("the check-in ran notmuch %s", sub)
		}
	}
	if after := mailState(t, env); after != before {
		t.Errorf("the mail changed:\n%s\n%s", before, after)
	}
}

// The shell carries its number on one line, and the server never calls
// its own shell too old: oldestShell <= SHELL_NUMBER, both at least 1.
func TestShellNumber(t *testing.T) {
	t.Parallel()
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

// The handoff arms Clear-Site-Data the first time it hands the session
// to a browser that doesn't carry it, and the 303's GET of the shell
// takes it; Continue arms nothing, and a repeat carries the cookie the
// first set and arms nothing, so it never clears what the new pairing
// made since. No answer of pairing carries the header itself.
func TestPairingArmsClearSite(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	f := pairedPhone()
	h := s.PhoneHandler(f)
	for name, c := range map[string]struct {
		cont PairContinue
		body string
		code int
	}{
		"waiting":  {PairContinue{Outcome: ContinueWaiting, Number: "482913"}, "attempt=a", http.StatusConflict},
		"gone":     {PairContinue{Outcome: ContinueGone}, "attempt=a", http.StatusGone},
		"bad form": {PairContinue{Outcome: ContinueSet, Handoff: phoneHandoffToken}, "attempt=a&attempt=b", http.StatusBadRequest},
		"set":      {PairContinue{Outcome: ContinueSet, Handoff: phoneHandoffToken}, "attempt=a", http.StatusSeeOther},
	} {
		f.cont = c.cont
		if w := doPhone(h, "POST", "/phone/pair/continue", c.body); w.Code != c.code || w.Header().Get("Clear-Site-Data") != "" || f.arms.Load() != 0 {
			t.Errorf("%s: %d %v, %d arms", name, w.Code, w.Header(), f.arms.Load())
		}
	}
	f.hand = PairHandoff{Outcome: HandoffSet, Token: phoneToken}
	hand := func(mods ...func(*http.Request)) {
		t.Helper()
		w := doPhone(h, "POST", PhoneHandoffPath, "", append([]func(*http.Request){withHandoff(phoneHandoffToken)}, mods...)...)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != PhoneShellPath || w.Header().Get("Clear-Site-Data") != "" {
			t.Fatalf("handoff: %d %v", w.Code, w.Header())
		}
	}
	page := func() string {
		t.Helper()
		w := doPhone(h, "GET", PhoneShellPath, "", withSession, header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document"))
		if w.Code != 200 {
			t.Fatalf("GET %s: %d", PhoneShellPath, w.Code)
		}
		return w.Header().Get("Clear-Site-Data")
	}
	hand()
	hand(withSession)
	hand(withSession)
	if n := f.arms.Load(); n != 1 {
		t.Fatalf("%d arms for three presses", n)
	}
	if got := page(); got != ClearSiteData {
		t.Fatalf("the 303's GET of the shell: %q", got)
	}
	if got := page(); got != "" {
		t.Fatal("cleared twice")
	}
	// A reset after it arms as before; a fourth press arms nothing.
	f.clear.Store(true)
	if got := page(); got != ClearSiteData {
		t.Fatal("the reset's arm")
	}
	hand(withSession)
	if n, got := f.arms.Load(), page(); n != 1 || got != "" {
		t.Fatalf("a fourth press: %d arms, %q", n, got)
	}
}

// An armed clearing never goes out on a Pairing route, navigation or not:
// it stays armed for the next page navigation.
func TestClearSiteNotOnPairingRoutes(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	f := pairedPhone()
	f.id.Reset = testMark
	h := s.PhoneHandler(f)
	f.clear.Store(true)
	navSame := []func(*http.Request){withSession, header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document")}
	for _, target := range []string{PhoneCheckinPath, PhoneManifestPath, "/phone/pair.css"} {
		for _, mods := range [][]func(*http.Request){navSame, {withSession}} {
			w := doPhone(h, "GET", target, "", mods...)
			if w.Code != 200 || w.Header().Get("Clear-Site-Data") != "" || !f.clear.Load() {
				t.Errorf("%s: %d %v, armed %v", target, w.Code, w.Header(), f.clear.Load())
			}
		}
	}
	if w := doPhone(h, "GET", "/", "", navSame...); w.Header().Get("Clear-Site-Data") != ClearSiteData {
		t.Fatalf("the next page navigation: %v", w.Header())
	}
}
