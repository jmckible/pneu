package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/gmi"
)

// Mail on the phone (docs/phone.md, "As built: step 3b"): the app's pages,
// reads, writes and stream on the phone listener, behind its guard.

// withSession is a phone request with the session cookie.
var withSession = withPhoneCookie(phoneToken)

// Sec-Fetch-Site on the phone: same-origin, or none only on a GET or HEAD
// navigation the user started. same-site and cross-site are refused
// whatever they are, before anyone asks who sent them.
func TestPhoneSite(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	f := pairedPhone()
	h := s.PhoneHandler(f)
	fetch := func(site string) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", site)
			r.Header.Set("Sec-Fetch-Mode", "cors")
			r.Header.Set("Sec-Fetch-Dest", "empty")
		}
	}
	nav := func(site string) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", site)
			r.Header.Set("Sec-Fetch-Mode", "navigate")
			r.Header.Set("Sec-Fetch-Dest", "document")
		}
	}
	for _, c := range []struct {
		name, method, target string
		mod                  func(*http.Request)
		ok                   bool
	}{
		{"a launch", "GET", "/", nav("none"), true},
		{"a launch, HEAD", "HEAD", "/", nav("none"), true},
		{"a same-origin navigation", "GET", "/later", nav("same-origin"), true},
		{"a same-origin fetch", "GET", "/static/app.js", fetch("same-origin"), true},
		{"a same-origin post", "POST", "/sync", fetch("same-origin"), true},
		{"none on a fetch", "GET", "/body/personal/x", fetch("none"), false},
		{"none on a stream", "GET", "/events", fetch("none"), false},
		{"none on a post", "POST", "/tag", fetch("none"), false},
		{"none on a form's post", "POST", "/tag", nav("none"), false},
		{"none on a frame", "GET", "/part/personal/x/1", func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", "none")
			r.Header.Set("Sec-Fetch-Mode", "navigate")
			r.Header.Set("Sec-Fetch-Dest", "iframe")
		}, false},
		{"same-site navigation", "GET", "/", nav("same-site"), false},
		{"same-site fetch", "GET", "/body/personal/x", fetch("same-site"), false},
		{"same-site post", "POST", "/tag", fetch("same-site"), false},
		{"cross-site navigation", "GET", "/", nav("cross-site"), false},
		{"cross-site image", "GET", "/part/personal/x/1", func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			r.Header.Set("Sec-Fetch-Mode", "no-cors")
			r.Header.Set("Sec-Fetch-Dest", "image")
		}, false},
		{"cross-site post", "POST", "/tag", fetch("cross-site"), false},
		{"no Sec-Fetch-Site", "GET", "/", func(r *http.Request) { r.Header.Del("Sec-Fetch-Site") }, false},
	} {
		before := f.identifies.Load()
		// A stream admitted by mistake ends with its request.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		w := doPhone(h, c.method, c.target, "", withSession, c.mod, func(r *http.Request) { *r = *r.WithContext(ctx) })
		cancel()
		refused := w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), "cross-site request refused")
		if refused == c.ok {
			t.Errorf("%s: %d %q", c.name, w.Code, w.Body)
		}
		if !c.ok && f.identifies.Load() != before {
			t.Errorf("%s: Identify ran for a refused request", c.name)
		}
	}
}

// The app's pages on the phone: the inbox at /, in place of the paired
// page; the listener's origin, never a header; no mode for its frames
// (the desk's one image policy, docs/trackers.md 4d); no desk theme; the return through resume.js; the phone's twin class. The
// desk's pages say none of it.
func TestPhoneAppPages(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	h := s.PhoneHandler(pairedPhone())
	thread := threadURL(t, s, "/all", "Survey files for lot 14")
	for _, p := range []string{"/", "/later", "/noise", "/starred", "/sent", "/spam", "/trash", "/all", "/search?q=survey", thread} {
		w := phoneGet(h, p, navigate, header("Origin", "https://evil.example"), header("X-Forwarded-Host", "evil.example"))
		page := w.Body.String()
		if w.Code != 200 || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyPhoneApp, CacheNoStore)) {
			t.Fatalf("%s: %d %v", p, w.Code, w.Header())
		}
		body := page[strings.Index(page, "<body"):]
		body = body[:strings.Index(body, ">")+1]
		if !strings.HasPrefix(body, `<body data-origin="`+phoneOrigin+`" `) || !strings.HasSuffix(body, ` data-phone>`) {
			t.Errorf("%s: %s", p, body)
		}
		if strings.Contains(page, "data-images") || strings.Contains(page, "/theme.css") || !strings.Contains(page, `<script src="`+pinnedURL(t, "resume.js")+`"></script>`) || strings.Contains(page, "evil.example") {
			t.Errorf("%s: the phone's page:\n%s", p, page[:strings.Index(page, "<body")])
		}
	}
	for _, p := range []string{"/", thread} {
		desk := getOK(t, s, p)
		if strings.Contains(desk, "data-phone") || strings.Contains(desk, "resume.js") || !strings.Contains(desk, `<link rel="stylesheet" href="/theme.css">`) {
			t.Errorf("desk %s changed", p)
		}
	}
	// The thread's reads: a body, the scripts it runs, the favicon.
	bodyURL := "/body/personal/5f2e9a10-trip-photos@fastmail.example"
	if page := phoneGet(h, threadURL(t, s, "/", "Photos from the trip")).Body.String(); !strings.Contains(page, `data-body-url="`+bodyURL+`"`) {
		t.Fatalf("no body URL on the phone's page")
	}
	for target, class := range map[string]Policy{
		bodyURL:                PolicyData,
		"/static/app.js":       PolicyData,
		"/static/resume.js":    PolicyData,
		"/static/mailframe.js": PolicyData,
		"/static/app.css":      PolicyData,
		"/static/favicon.svg":  PolicyStaticSVG,
	} {
		w := phoneGet(h, target)
		if w.Code != 200 || w.Header().Get(PolicyHeader) != string(class) {
			t.Errorf("%s: %d %v", target, w.Code, w.Header())
		}
	}
	// Without the session, a fetch of any of them is refused.
	if w := doPhone(h, "GET", bodyURL, ""); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "{") {
		t.Errorf("body without a session: %d", w.Code)
	}
}

// Continue and the handoff land on the shell: each redirect passes the
// phone's checker with the listener's origin, and what the handoff's
// lands on, with the session, is the shell.
func TestPhoneContinueLandsOnShell(t *testing.T) {
	t.Parallel()
	s := phoneServer(t)
	f := pairedPhone()
	f.cont = PairContinue{Outcome: ContinueSet, Handoff: phoneHandoffToken}
	f.hand = PairHandoff{Outcome: HandoffSet, Token: phoneToken}
	h := s.PhoneHandler(f)
	w := doPhone(h, "POST", "/phone/pair/continue", "attempt=att")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != PhoneShellPath {
		t.Fatalf("continue: %d %v", w.Code, w.Header())
	}
	w = doPhone(h, "POST", PhoneHandoffPath, "", withHandoff(phoneHandoffToken))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != PhoneShellPath {
		t.Fatalf("handoff: %d %v", w.Code, w.Header())
	}
	w = doPhone(h, "GET", PhoneShellPath, "", withSession, header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document"))
	if w.Code != 200 || w.Header().Get(PolicyHeader) != string(PolicyPhoneShell) {
		t.Fatalf("after the handoff: %d %v", w.Code, w.Header())
	}
}

// phonePost is a write from the phone's page: same-origin, its Origin,
// the session, the page's window id.
func phonePost(h http.Handler, target string, f url.Values, mods ...func(*http.Request)) *httptest.ResponseRecorder {
	return doPhone(h, "POST", target, f.Encode(), append([]func(*http.Request){withSession}, mods...)...)
}

// Writes from the phone are the desk's writes: they bump the view
// generation and reach the desk's streams, and the desk's reach the
// phone's stream; an account still in its first pull refuses them on the
// phone as on the desk.
func TestPhoneWrites(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	h := f.s.PhoneHandler(pairedPhone())
	desk := f.s.Hub.Subscribe()
	defer f.s.Hub.unsubscribe(desk)
	k := find(t, rows(t, f.s, "/"), "Kitchen quote")
	ids := strings.Join(k.MsgIDs, " ")

	// The phone's stream, over a real connection, as the page opens it.
	f.s.Hub.Heartbeat = time.Hour
	ts := httptest.NewServer(h)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/events", nil)
	req.Host = phoneHost
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(&http.Cookie{Name: PhoneCookie, Value: phoneToken})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get(PolicyHeader) != "data" || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("phone /events: %d %v", resp.StatusCode, resp.Header)
	}
	stream := bufio.NewReader(resp.Body)
	next := func() (string, string) {
		t.Helper()
		for {
			var b strings.Builder
			for {
				line, err := stream.ReadString('\n')
				if err != nil {
					t.Fatal(err)
				}
				if line == "\n" {
					break
				}
				b.WriteString(line)
			}
			name, data, ok := strings.Cut(strings.TrimPrefix(b.String(), "event: "), "\ndata: ")
			if ok {
				return name, strings.TrimSpace(data)
			}
		}
	}
	if name, data := next(); name != "hello" || !strings.Contains(data, `"gen":0`) {
		t.Fatalf("first event %s %s", name, data)
	}

	// From the phone: archive, with its window's hint.
	w := phonePost(h, "/tag", form("action", "archive", "account", "personal", "ids", ids), fromWindow(window))
	var resp1 tagResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp1); err != nil || w.Code != 200 || resp1.Gen != 1 {
		t.Fatalf("phone archive: %d %s", w.Code, w.Body)
	}
	if w.Header().Get(PolicyHeader) != "data" {
		t.Fatalf("phone archive class %v", w.Header())
	}
	evs := viewEvents(t, desk)
	if len(evs) != 1 || evs[0].Gen != 1 || evs[0].From != window {
		t.Fatalf("the desk's stream saw %+v", evs)
	}
	if name, data := next(); name != "view" || !strings.Contains(data, `"gen":1`) {
		t.Fatalf("the phone's stream: %s %s", name, data)
	}
	if inInbox(t, f.s, "Kitchen quote") {
		t.Fatal("archived from the phone, still in the inbox")
	}

	// From the desk: undo it; the phone's stream sees the generation move.
	if u := tagOK(t, f.s, form("action", "undo", "id", resp1.ID)); u.Gen != 2 {
		t.Fatalf("desk undo gen %d", u.Gen)
	}
	if name, data := next(); name != "view" || !strings.Contains(data, `"gen":2`) {
		t.Fatalf("the phone's stream after the desk's undo: %s %s", name, data)
	}

	// Read-only while the first pull runs: archive, mark-read and undo,
	// refused on the phone as on the desk, and nothing reaches the engine.
	resp2 := tagResponse{}
	w = phonePost(h, "/tag", form("action", "archive", "account", "personal", "ids", ids))
	if err := json.Unmarshal(w.Body.Bytes(), &resp2); err != nil || w.Code != 200 {
		t.Fatalf("phone archive: %d %s", w.Code, w.Body)
	}
	f.sync.setStatus("personal", pulling(10, 100))
	pushes, noted := f.sync.count("personal"), len(f.sync.noted("personal"))
	for _, fv := range []url.Values{
		form("action", "archive", "account", "personal", "ids", ids),
		form("action", "read", "account", "personal", "ids", ids),
		form("action", "undo", "id", resp2.ID),
	} {
		if w := phonePost(h, "/tag", fv); w.Code != http.StatusConflict {
			t.Errorf("phone %v while pulling: %d %s", fv, w.Code, w.Body)
		}
	}
	if f.sync.count("personal") != pushes || len(f.sync.noted("personal")) != noted {
		t.Fatal("a refused phone write reached the engine")
	}
	// The other account still takes writes from the phone.
	if w := phonePost(h, "/tag", form("action", "star", "account", "work", "ids", esc(ssoPR))); w.Code != 200 {
		t.Fatalf("phone star on work: %d %s", w.Code, w.Body)
	}
	// A sync asked for from the phone.
	syncs := func() int { f.sync.mu.Lock(); defer f.sync.mu.Unlock(); return f.sync.syncs }
	before := syncs()
	if w := phonePost(h, "/sync", url.Values{}); w.Code != 200 || syncs() == before {
		t.Fatalf("phone sync: %d %s", w.Code, w.Body)
	}
}

// /events on the phone over HTTP/1.1 and HTTP/2, with the listener's write
// timeout and the hub's WriteWait scaled down together: the stream lives
// through several of them, since each write renews its own, and a write
// the phone stops reading still ends it within one.
func TestPhoneStreamWriteTimeout(t *testing.T) {
	t.Parallel()
	const wait = 200 * time.Millisecond
	for _, h2 := range []bool{false, true} {
		s := phoneServer(t)
		s.Hub.Heartbeat = 40 * time.Millisecond
		s.Hub.WriteWait = wait
		ts := httptest.NewUnstartedServer(s.PhoneHandler(pairedPhone()))
		ts.EnableHTTP2 = h2
		ts.Config.WriteTimeout = wait
		ts.Config.ReadTimeout = wait
		ts.StartTLS()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/events", nil)
		req.Host = phoneHost
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.AddCookie(&http.Cookie{Name: PhoneCookie, Value: phoneToken})
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 || (resp.ProtoMajor == 2) != h2 {
			t.Fatalf("h2 %v: %d %s", h2, resp.StatusCode, resp.Proto)
		}
		rd := bufio.NewReader(resp.Body)
		start, pings := time.Now(), 0
		for time.Since(start) < 6*wait {
			line, err := rd.ReadString('\n')
			if err != nil {
				t.Fatalf("%s: the stream ended after %v, %d pings: %v", resp.Proto, time.Since(start), pings, err)
			}
			if line == ": ping\n" {
				pings++
			}
		}
		if pings < 10 {
			t.Errorf("%s: %d pings", resp.Proto, pings)
		}
		cancel()
		resp.Body.Close()
		ts.Close()
	}
}

// A phone that stops reading: the stream's write blocks, and its own
// deadline ends it, with no listener WriteTimeout to fall back on, within
// a bound for each protocol. Over HTTP/2 the stream ends at the deadline.
// Over HTTP/1.1 net/http closes the connection on the failed write, and
// crypto/tls's Close sends close_notify under a fixed 5-second deadline of
// its own, which a full socket waits out: the handler returns by then.
func TestPhoneStreamStalls(t *testing.T) {
	t.Parallel()
	const wait = 200 * time.Millisecond
	if d := NewHub(); d.WriteWait != PhoneWriteWait || PhoneWriteWait != 30*time.Second || d.Heartbeat != 25*time.Second {
		t.Fatalf("the hub's defaults: write wait %v, heartbeat %v", d.WriteWait, d.Heartbeat)
	}
	for _, h2 := range []bool{false, true} {
		limit := wait + time.Second
		if !h2 {
			limit += 5 * time.Second // crypto/tls's close_notify
		}
		hub := NewHub()
		hub.WriteWait = wait
		ended := make(chan time.Duration, 1)
		ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r = r.WithContext(context.WithValue(r.Context(), phoneKey{}, phoneReq{origin: phoneOrigin}))
			// More than any socket or HTTP/2 window holds unread.
			first := bytes.Repeat([]byte(": stall\n"), 8<<20)
			start := time.Now()
			hub.Serve(w, r, hub.Subscribe(), first)
			ended <- time.Since(start)
		}))
		ts.EnableHTTP2 = h2
		ts.StartTLS()
		resp, err := ts.Client().Get(ts.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		if (resp.ProtoMajor == 2) != h2 {
			t.Fatalf("h2 %v: %s", h2, resp.Proto)
		}
		select {
		case d := <-ended:
			if d < wait || d > limit {
				t.Errorf("%s: ended after %v, want %v to %v", resp.Proto, d, wait, limit)
			}
		case <-time.After(limit + 5*time.Second):
			t.Errorf("%s: a stalled stream outlived its deadline", resp.Proto)
		}
		resp.Body.Close()
		ts.Close()
	}
}

// On the phone a write names the messages its page rendered: thread= is
// refused whatever comes with it (the server would resolve the thread as
// it is now, a reply that arrived after the render with it), and an undo
// names its write (without one the server would take the newest on the
// ring, which may be the desk's). The desk's own forms are as they were.
func TestPhoneTagNamesMessages(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	h := f.s.PhoneHandler(pairedPhone())
	k := find(t, rows(t, f.s, "/"), "Kitchen quote")
	ids := strings.Join(k.MsgIDs, " ")
	noted := func() int { return len(f.sync.noted("personal")) }

	before := noted()
	for _, fv := range []url.Values{
		form("action", "archive", "account", "personal", "thread", k.Thread),
		form("action", "archive", "account", "personal", "ids", ids, "thread", k.Thread),
		form("action", "trash", "account", "personal", "thread", k.Thread),
		form("action", "unstar", "account", "personal", "ids", ids, "thread", k.Thread),
		form("action", "read", "account", "personal", "ids", ids, "thread", ""),
		form("action", "undo"),
		form("action", "undo", "id", ""),
	} {
		w := phonePost(h, "/tag", fv)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"error"`) {
			t.Errorf("phone %v: %d %s", fv, w.Code, w.Body)
		}
	}
	if noted() != before || !inInbox(t, f.s, "Kitchen quote") {
		t.Fatal("a refused phone write wrote")
	}

	// The desk's latest write is out of the phone's reach without its id.
	desk := tagOK(t, f.s, form("action", "archive", "account", "personal", "ids", strings.Join(escapeIDs(k.ThreadIDs), " ")))
	if w := phonePost(h, "/tag", form("action", "undo")); w.Code != http.StatusBadRequest {
		t.Fatalf("phone undo without an id: %d %s", w.Code, w.Body)
	}
	if inInbox(t, f.s, "Kitchen quote") {
		t.Fatal("the desk's archive was undone by a phone undo naming nothing")
	}
	// The desk still undoes its newest without an id, as before.
	if w := post(f.s, form("action", "undo")); w.Code != 200 || !strings.Contains(w.Body.String(), desk.ID) {
		t.Fatalf("desk undo: %d %s", w.Code, w.Body)
	}

	// The phone's own form: ids, then its undo by id.
	a := tagResponse{}
	w := phonePost(h, "/tag", form("action", "archive", "account", "personal", "ids", ids))
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != 200 || a.ID == "" {
		t.Fatalf("phone archive: %d %s", w.Code, w.Body)
	}
	if w := phonePost(h, "/tag", form("action", "undo", "id", a.ID)); w.Code != 200 || !inInbox(t, f.s, "Kitchen quote") {
		t.Fatalf("phone undo: %d %s", w.Code, w.Body)
	}
}

// A phone's syncs are spaced per account across /sync and a first pull's
// Retry: one inside PhoneSyncGap neither queues a sync nor announces one,
// and the answer says so: which accounts were queued, and with none, in
// how many seconds one may be. The desk's are not spaced, and its answers
// are as they were.
func TestPhoneSyncSpacing(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	h := f.s.PhoneHandler(pairedPhone())
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f.s.phoneSyncs.now = func() time.Time { return now }
	syncs := func() int { f.sync.mu.Lock(); defer f.sync.mu.Unlock(); return f.sync.syncs }
	desk := f.s.Hub.Subscribe()
	defer f.s.Hub.unsubscribe(desk)
	announced := func() int {
		c := 0
		for {
			select {
			case m := <-desk:
				if bytes.HasPrefix(m, []byte("event: account\n")) {
					c++
				}
			default:
				return c
			}
		}
	}
	ask := func(target, want string) {
		t.Helper()
		w := phonePost(h, target, url.Values{})
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
			t.Fatalf("phone %s: %d %s, want %s", target, w.Code, w.Body, want)
		}
	}

	ask("/sync", `{"ok":true,"accounts":2,"queued":["personal","work"]}`)
	if syncs() != 2 || announced() != 2 {
		t.Fatalf("first phone sync: %d syncs", syncs())
	}
	now = now.Add(20*time.Second + 500*time.Millisecond) // 39.5s left: wait rounds up
	ask("/sync", `{"ok":true,"accounts":0,"queued":[],"wait":40}`)
	if syncs() != 2 || announced() != 0 {
		t.Fatalf("a phone sync inside the gap: %d syncs", syncs())
	}
	// A first pull's Retry shares the window, and says when it may run.
	f.sync.setStatus("personal", gmi.Status{State: gmi.StateNeedsPull, Failures: 1, LastErr: errors.New("killed")})
	now = now.Add(39 * time.Second)
	ask("/accounts/personal/pull", `{"ok":true,"queued":false,"wait":1}`)
	if syncs() != 2 {
		t.Fatal("a phone Retry inside the gap queued a pull")
	}
	// The desk isn't spaced, and answers as it did.
	if w := postSync(f.s); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"ok":true,"accounts":2}` || syncs() != 4 {
		t.Fatalf("desk sync: %d %s, %d syncs", w.Code, w.Body, syncs())
	}
	if w := postTo(f.s, "/accounts/personal/pull", url.Values{}); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"ok":true}` || syncs() != 5 {
		t.Fatalf("desk Retry: %d %s", w.Code, w.Body)
	}
	announced()
	// Past the gap: the Retry, then /sync takes only the other account.
	now = now.Add(time.Second)
	ask("/accounts/personal/pull", `{"ok":true,"queued":true}`)
	if syncs() != 6 {
		t.Fatalf("a phone Retry past the gap: %d syncs", syncs())
	}
	ask("/sync", `{"ok":true,"accounts":1,"queued":["work"]}`)
	if syncs() != 7 || announced() != 1 {
		t.Fatalf("phone sync after a Retry: %d syncs", syncs())
	}
}

// What a navigation the user started (Sec-Fetch-Site none) and a HEAD may
// reach on the phone, every phone route by name: a none navigation only a
// page; HEAD only a page, a static file or a part (net/http would run the
// GET handler for it: a preview's slot and token, a listing, a stream).
// The Home Screen icon and the launch images are in both: the phone's
// system reads them itself (TestPhoneIcon, TestPhoneLaunch). The shell's
// page is a page, its files static ones (TestPhoneShell).
func TestPhoneNavigationAndHead(t *testing.T) {
	t.Parallel()
	// The two compose forms are pages (docs/phone-compose.md, section 7);
	// the outbox's thumbnail is neither.
	pages := []string{"GET /{$}", "GET /later", "GET /noise", "GET /starred", "GET /sent", "GET /spam", "GET /trash", "GET /all", "GET /search", "GET /t/{account}/{thread}",
		"GET /reply/{account}/{msgid}", "GET /compose",
		"GET /phone/icon.png", "GET /phone/launch.png", "GET /phone/app/{$}"}
	heads := append(slices.Clone(pages), "GET /static/", "GET /part/{account}/{msgid}/{n}", "GET /phone/app/attn.js", "GET /phone/app/dialog.js", "GET /phone/app/phone-sheets.css", "GET /phone/app/phone-tokens.css", "GET /phone/app/resume.js", "GET /phone/app/shell-act.js", "GET /phone/app/shell-list.js", "GET /phone/app/shell.css", "GET /phone/app/shell.js", "GET /phone/app/touch.js", "GET /phone/app/triage.js")
	s := phoneServer(t)
	var hit string
	routes := slices.Clone(Routes)
	for i := range routes {
		key := routes[i].Method + " " + routes[i].Pattern
		routes[i].Handler = func(*Server) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = key; http.Error(w, "reached", http.StatusConflict) })
		}
	}
	h := s.phoneHandler(pairedPhone(), routes)
	var gotPages, gotHeads []string
	for _, rt := range routes {
		if !onPhone(&rt) {
			continue
		}
		key := rt.Method + " " + rt.Pattern
		hit = ""
		w := doPhone(h, rt.Method, samplePath(rt.Pattern), "", withSession, navigate)
		if hit == key {
			gotPages = append(gotPages, key)
		} else if w.Code != http.StatusForbidden {
			t.Errorf("none %s: %d", key, w.Code)
		}
		hit = ""
		w = doPhone(h, "HEAD", samplePath(rt.Pattern), "", withSession)
		if hit == key {
			gotHeads = append(gotHeads, key)
		} else if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("HEAD %s: %d", key, w.Code)
		}
	}
	for _, l := range [][]string{pages, heads, gotPages, gotHeads} {
		slices.Sort(l)
	}
	if !slices.Equal(gotPages, pages) {
		t.Errorf("none navigations reach %q, want %q", gotPages, pages)
	}
	if !slices.Equal(gotHeads, heads) {
		t.Errorf("HEAD reaches %q, want %q", gotHeads, heads)
	}
	// Same-origin GETs still reach every phone GET route (the page's own
	// fetches; the worker's, a worker script fetch).
	for _, rt := range routes {
		if onPhone(&rt) && rt.Method == "GET" {
			hit = ""
			if doPhone(h, "GET", samplePath(rt.Pattern), "", withSession, func(r *http.Request) {
				if rt.Worker {
					r.Header.Set("Service-Worker", "script")
				}
			}); hit != rt.Method+" "+rt.Pattern {
				t.Errorf("same-origin GET %s didn't reach it", rt.Pattern)
			}
		}
	}
}
