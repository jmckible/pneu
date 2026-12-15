package web

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestShellWorkerBrowser drives the shell's worker through its life in a
// real engine (docs/phone-local.md, "As built: 1b"), only with
// PNEU_SHELL_BROWSER set to chromium, webkit or both (comma-separated),
// so go test ./... never starts a browser. An engine that isn't installed
// is skipped, never passed:
//
//	PNEU_SHELL_BROWSER=chromium,webkit go test -count=1 -v -run '^TestShellWorkerBrowser$' ./internal/web
//
// The server is the phone listener's handler behind a stand-in guard, on
// the fixture mail, over TLS on a loopback port of its own (as
// TestPhonePreview), at https://127.0.0.1:<port>; never the real
// listener. Each check is a subtest, in order: each leaves the phone as
// the next one needs it. The test decides every step; the drivers
// (scripts/shellworker.mjs, scripts/shellworker.py) only do what each
// step says.
//
// Chromium runs as scripts/phoneshot does, every host but 127.0.0.1
// resolving nowhere. WebKitGTK runs as the hostile corpus's does, in
// namespaces of its own (user, network, mount, pid) that reach nothing
// but their own loopback, on a private broadwayd: this test runs itself
// again inside them, server and all.
func TestShellWorkerBrowser(t *testing.T) {
	engines := os.Getenv("PNEU_SHELL_BROWSER")
	if engines == "" {
		t.Skip("PNEU_SHELL_BROWSER not set")
	}
	if os.Getenv(shellNSEnv) != "" {
		// Inside the namespaces: this run is WebKit's alone.
		insideNamespace(t)
		return
	}
	for _, engine := range strings.Split(engines, ",") {
		t.Run(engine, func(t *testing.T) {
			switch engine {
			case "chromium":
				bin, err := exec.LookPath(cmp.Or(os.Getenv("CHROMIUM"), "chromium"))
				if err != nil {
					t.Skip("chromium not installed")
				}
				if _, err := exec.LookPath("node"); err != nil {
					t.Skip("node not installed")
				}
				shellChecks(t, "chromium", func(origin, spki string) (shellDriver, error) { return startChromium(t, bin, origin, spki) })
			case "webkit":
				webkitInNamespace(t)
			default:
				t.Fatalf("PNEU_SHELL_BROWSER: no engine %q (chromium, webkit)", engine)
			}
		})
	}
}

// shellNSEnv marks this test's run inside WebKit's namespaces.
const shellNSEnv = "PNEU_SHELL_BROWSER_NS"

// shellDriver is one browser, driven a step at a time.
type shellDriver interface {
	do(op string, args map[string]any) (json.RawMessage, error)
	close()
}

// lineDriver speaks the drivers' protocol: one JSON request a line on
// their stdin, one answer a line on their stdout.
type lineDriver struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Scanner
	id   int
	logs *strings.Builder
}

func startLineDriver(t *testing.T, cmd *exec.Cmd) (*lineDriver, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	logs := &strings.Builder{}
	cmd.Stderr = &lockedWriter{w: logs}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	d := &lineDriver{cmd: cmd, in: in, out: bufio.NewScanner(out), logs: logs}
	d.out.Buffer(make([]byte, 1<<20), 1<<20)
	ready := make(chan error, 1)
	go func() {
		if !d.out.Scan() {
			ready <- errors.New("the driver ended before it was ready")
			return
		}
		var m struct {
			Ready bool
			Error string
		}
		if err := json.Unmarshal(d.out.Bytes(), &m); err != nil || !m.Ready {
			ready <- fmt.Errorf("the driver: %s %s", d.out.Bytes(), m.Error)
			return
		}
		ready <- nil
	}()
	select {
	case err := <-ready:
		if err != nil {
			d.close()
			return nil, fmt.Errorf("%w\n%s", err, logs)
		}
	case <-time.After(60 * time.Second):
		d.close()
		return nil, fmt.Errorf("the driver wasn't ready in 60s\n%s", logs)
	}
	return d, nil
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

func (d *lineDriver) do(op string, args map[string]any) (json.RawMessage, error) {
	d.id++
	req := map[string]any{"id": d.id, "op": op}
	maps.Copy(req, args)
	b, _ := json.Marshal(req)
	if _, err := d.in.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	got := make(chan error, 1)
	var ans struct {
		ID    int
		OK    bool
		Value json.RawMessage
		Error string
	}
	go func() {
		if !d.out.Scan() {
			got <- errors.New("the driver ended")
			return
		}
		got <- json.Unmarshal(d.out.Bytes(), &ans)
	}()
	select {
	case err := <-got:
		if err != nil {
			return nil, err
		}
	case <-time.After(60 * time.Second):
		return nil, fmt.Errorf("%s: no answer in 60s", op)
	}
	if ans.ID != d.id {
		return nil, fmt.Errorf("%s: answer %d to request %d", op, ans.ID, d.id)
	}
	if !ans.OK {
		return nil, fmt.Errorf("%s: %s", op, ans.Error)
	}
	return ans.Value, nil
}

func (d *lineDriver) close() {
	d.do("quit", nil)
	d.in.Close()
	done := make(chan struct{})
	go func() { d.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		d.cmd.Process.Kill()
		<-done
	}
}

// startChromium runs scripts/shellworker.mjs on a profile of its own.
func startChromium(t *testing.T, bin, origin, spki string) (shellDriver, error) {
	cmd := exec.Command("node", "../../scripts/shellworker.mjs", origin, phoneToken, spki)
	cmd.Env = append(os.Environ(), "PROFILE="+t.TempDir(), "CHROMIUM="+bin)
	return startLineDriver(t, cmd)
}

// seenReq is one request the server saw. Cookie: it carried the phone's
// session cookie.
type seenReq struct {
	Method, Target, Mode, Dest, Body, Probe string
	// Cookie: the session the driver starts with; Cookie2: the one the
	// rig's pairing sets.
	Worker, Cookie, Cookie2 bool
}

// The rig's marks: the record's at the start, after a reset, and the
// record a pairing makes; and the session that pairing sets.
const (
	rigMark      = "a1b2c3d4e5f60718.0"
	rigMarkReset = "a1b2c3d4e5f60718.1"
	rigMarkPair  = "9e8d7c6b5a493827.0"
	rigToken2    = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0"
)

// rigPaired is the record the rig starts as.
func rigPaired() PhoneID {
	id := pairedPhone().id
	id.Reset = rigMark
	return id
}

// rigRepaired is the record the terminal's confirmation of a new
// pairing makes: paired, with rigToken2's session.
func rigRepaired() PhoneID {
	id := rigPaired()
	id.Session, id.Reset = hashHex(rigToken2), rigMarkPair
	return id
}

// rigPhone is the rig's stand-in guard: the paired phone, whose record a
// check changes (its reset mark, its session). Its Continue, once armed,
// answers ContinueSet only to a request identified as rigRepaired, as
// the daemon's does once the terminal has confirmed the number; its
// ArmClearSite arms only the record it holds now, with that record's
// session, as the daemon's does, and counts what it refuses.
type rigPhone struct {
	previewPhone
	armed     atomic.Bool
	continued atomic.Pointer[PhoneID] // the id the latest Continue was asked as
	refused   atomic.Int32
}

func (g *rigPhone) Continue(id PhoneID, attempt string) PairContinue {
	g.continued.Store(&id)
	if want := rigRepaired(); !id.Paired || id.Name != want.Name || id.Session != want.Session || !g.armed.CompareAndSwap(true, false) {
		return PairContinue{Outcome: ContinueGone}
	}
	return PairContinue{Outcome: ContinueSet, Token: rigToken2}
}

func (g *rigPhone) ArmClearSite(id PhoneID) {
	g.mu.Lock()
	cur := g.id
	g.mu.Unlock()
	if !id.Paired || !cur.Paired || id.Name != cur.Name || id.Session != cur.Session {
		g.refused.Add(1)
		return
	}
	g.fakePhone.ArmClearSite(id)
}

// set makes id the record every request is identified as.
func (g *rigPhone) set(id PhoneID) {
	g.mu.Lock()
	g.id = id
	g.mu.Unlock()
}

// change edits the record every request is identified as.
func (g *rigPhone) change(f func(id *PhoneID)) {
	g.mu.Lock()
	f(&g.id)
	g.mu.Unlock()
}

// shellRig is the phone listener under test: its handler behind a
// recorder, on a TLS listener that can be stopped and started again on
// the same port, and the shell it serves, which a check changes as a
// later build would.
type shellRig struct {
	t      *testing.T
	s      *Server
	h      http.Handler
	addr   string
	origin string
	mu     sync.Mutex
	srv    *httptest.Server
	seen   []seenReq
	// refuse, when set, answers a request it gives a status for with that
	// status in place of the server: a session gone, a file a later build
	// no longer has, a script blocked. A redirect goes to /. None of these
	// is the server's: no Pneu-Instance.
	refuse func(*http.Request) int
	// answer, when set, answers a request it returns true for itself.
	answer func(http.ResponseWriter, *http.Request) bool
	// holds keeps every request for a path waiting until its channel is
	// closed.
	holds map[string]chan struct{}
	// guard is the stand-in guard; phone the handler over its table.
	guard *rigPhone
	phone atomic.Pointer[http.Handler]
	// cleared is each request answered with Clear-Site-Data, as its
	// target and that header.
	cleared []string
	// mail is every request for a thread, a body, a part or an image,
	// which take doesn't consume.
	mail []string
}

func newShellRig(t *testing.T) *shellRig {
	s, _ := whyFixture(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	rig := &shellRig{t: t, s: s, addr: addr, origin: "https://" + addr, holds: map[string]chan struct{}{}}
	guard := pairedPhone()
	guard.id = rigPaired()
	rig.guard = &rigPhone{previewPhone: previewPhone{guard, addr, &previewNotify{}}}
	rig.setRoutes(Routes)
	rig.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		cookie, cookie2 := false, false
		for _, c := range r.Cookies() {
			cookie = cookie || c.Name == PhoneCookie && c.Value == phoneToken
			cookie2 = cookie2 || c.Name == PhoneCookie && c.Value == rigToken2
		}
		rig.mu.Lock()
		rig.seen = append(rig.seen, seenReq{Method: r.Method, Target: r.RequestURI, Mode: r.Header.Get("Sec-Fetch-Mode"), Dest: r.Header.Get("Sec-Fetch-Dest"),
			Body: string(body), Probe: r.Header.Get("X-Pneu-Probe"), Worker: hasWorkerHeader(r), Cookie: cookie, Cookie2: cookie2})
		for _, pre := range []string{"/t/", "/body", "/part", "/img", "/attach"} {
			if strings.HasPrefix(r.URL.Path, pre) {
				rig.mail = append(rig.mail, r.RequestURI)
			}
		}
		refuse, answer, hold := rig.refuse, rig.answer, rig.holds[r.URL.Path]
		rig.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		if answer != nil && answer(w, r) {
			return
		}
		if refuse != nil {
			if code := refuse(r); code != 0 {
				w.Header().Set("Cache-Control", "no-store")
				if RedirectStatus(code) {
					w.Header().Set("Location", "/")
				}
				http.Error(w, http.StatusText(code), code)
				return
			}
		}
		(*rig.phone.Load()).ServeHTTP(w, r)
		if v := w.Header().Get("Clear-Site-Data"); v != "" {
			rig.mu.Lock()
			rig.cleared = append(rig.cleared, r.Method+" "+r.RequestURI+" "+v)
			rig.mu.Unlock()
		}
	})
	rig.serve(ln)
	t.Cleanup(rig.stop)
	return rig
}

func (rig *shellRig) serve(ln net.Listener) {
	srv := httptest.NewUnstartedServer(rig.h)
	srv.Listener.Close()
	srv.Listener = ln
	srv.EnableHTTP2 = true
	srv.StartTLS()
	rig.mu.Lock()
	rig.srv = srv
	rig.mu.Unlock()
}

// stop closes the listener and every connection: the server is gone.
func (rig *shellRig) stop() {
	rig.mu.Lock()
	srv := rig.srv
	rig.srv = nil
	rig.mu.Unlock()
	if srv != nil {
		srv.CloseClientConnections()
		srv.Close()
	}
}

// start serves again on the same port.
func (rig *shellRig) start() {
	var ln net.Listener
	var err error
	for range 50 {
		if ln, err = net.Listen("tcp", rig.addr); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		rig.t.Fatalf("listen again on %s: %v", rig.addr, err)
	}
	rig.serve(ln)
}

// spki is the base64 SHA-256 of the server's public key, which Chromium
// is told to accept.
func (rig *shellRig) spki() string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	sum := sha256.Sum256(rig.srv.Certificate().RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// setRefuse sets (or with nil, clears) the rig's refusals.
func (rig *shellRig) setRefuse(f func(*http.Request) int) {
	rig.mu.Lock()
	rig.refuse = f
	rig.mu.Unlock()
}

// setRoutes serves the phone handler over routes: Routes, or a table
// standing in for another build's.
func (rig *shellRig) setRoutes(routes []Route) {
	h := rig.s.phoneHandler(rig.guard, routes)
	rig.phone.Store(&h)
}

// setAnswer sets (or with nil, clears) the rig's own answers.
func (rig *shellRig) setAnswer(f func(http.ResponseWriter, *http.Request) bool) {
	rig.mu.Lock()
	rig.answer = f
	rig.mu.Unlock()
}

// holdWorker keeps requests for the worker script waiting until the
// function it returns is called.
func (rig *shellRig) holdWorker() func() { return rig.hold(PhoneShellWorkerPath) }

// hold keeps requests for path waiting until the function it returns is
// called.
func (rig *shellRig) hold(path string) func() {
	ch := make(chan struct{})
	rig.mu.Lock()
	rig.holds[path] = ch
	rig.mu.Unlock()
	return func() {
		rig.mu.Lock()
		delete(rig.holds, path)
		rig.mu.Unlock()
		close(ch)
	}
}

// takeCleared is each answer with Clear-Site-Data since the last
// takeCleared.
func (rig *shellRig) takeCleared() []string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	out := rig.cleared
	rig.cleared = nil
	return out
}

// takeMail is every request for mail since the last takeMail.
func (rig *shellRig) takeMail() []string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	out := rig.mail
	rig.mail = nil
	return out
}

// snapshot is the server's snapshot now, as the route sends it.
func (rig *shellRig) snapshot() ([]byte, snapshotDoc) {
	rig.t.Helper()
	w := phoneGet(rig.s.PhoneHandler(pairedPhone()), PhoneSnapshotPath)
	var doc snapshotDoc
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &doc) != nil {
		rig.t.Fatalf("the snapshot: %d %s", w.Code, w.Body)
	}
	return w.Body.Bytes(), doc
}

// flag tags the first unflagged row's messages flagged (on) or the
// flagged ones back (off): a tag change, as the user's elsewhere would
// be.
func (rig *shellRig) flag(on bool) {
	rig.t.Helper()
	_, doc := rig.snapshot()
	for _, r := range doc.Rows {
		if r.Flagged == on || len(r.IDs) == 0 {
			continue
		}
		for _, a := range rig.s.Accounts {
			if a.Name != r.Account {
				continue
			}
			args := []string{"tag", map[bool]string{true: "+flagged", false: "-flagged"}[on], "--"}
			for i, id := range r.IDs {
				if i > 0 {
					args = append(args, "or")
				}
				args = append(args, "id:"+strconv.Quote(id))
			}
			cmd := exec.Command("notmuch", args...)
			cmd.Env = append(os.Environ(), "NOTMUCH_CONFIG="+a.ConfigPath)
			if out, err := cmd.CombinedOutput(); err != nil {
				rig.t.Fatalf("notmuch tag: %v %s", err, out)
			}
			return
		}
	}
	rig.t.Fatalf("no row to flag %v", on)
}

// take is what the server has seen since the last take.
func (rig *shellRig) take() []seenReq {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	out := rig.seen
	rig.seen = nil
	return out
}

// later is the embedded shell with one file's bytes changed, as a later
// build's would be.
func later(t *testing.T, base *shellSet, name, add string) *shellSet {
	raw := map[string][]byte{}
	for n, f := range base.files {
		raw[n] = f.raw
	}
	raw[name] = append(slices.Clone(raw[name]), add...)
	sh, err := buildShell(raw)
	if err != nil {
		t.Fatal(err)
	}
	return sh
}

// shellPhone is the checks' hold on one browser.
type shellPhone struct {
	t   *testing.T
	d   shellDriver
	rig *shellRig
	// skip records a capability the engine lacks, by name; in Chromium,
	// which has them all, it fails the check.
	skip func(what string, err error)
}

func (p *shellPhone) do(op string, args map[string]any) json.RawMessage {
	p.t.Helper()
	v, err := p.d.do(op, args)
	if err != nil {
		p.t.Fatal(err)
	}
	return v
}

func (p *shellPhone) open(path string) {
	p.t.Helper()
	v := p.do("navigate", map[string]any{"url": p.rig.origin + path})
	var r struct{ ErrorText string }
	json.Unmarshal(v, &r)
	if r.ErrorText != "" {
		p.t.Fatalf("navigate %s: %s", path, r.ErrorText)
	}
}

// eval is js's value, decoded into out; an error (a document going away
// under it) is returned, not fatal.
func (p *shellPhone) eval(js string, out any) error {
	v, err := p.d.do("eval", map[string]any{"js": js})
	if err != nil {
		return err
	}
	return json.Unmarshal(v, out)
}

// until polls js until ok holds of its value, or fails after wait.
func (p *shellPhone) until(what, js string, wait time.Duration, ok func(string) bool) string {
	p.t.Helper()
	var last string
	var lastErr error
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(150 * time.Millisecond) {
		var v any
		if lastErr = p.eval(js, &v); lastErr != nil {
			continue
		}
		b, _ := json.Marshal(v)
		last = string(b)
		if ok(last) {
			return last
		}
	}
	p.t.Fatalf("%s: last %s (%v)", what, last, lastErr)
	return ""
}

func (p *shellPhone) value(js string) string {
	p.t.Helper()
	var v any
	if err := p.eval(js, &v); err != nil {
		p.t.Fatalf("%s: %v", js, err)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// fromWorker is the URLs a service worker answered since the last
// navigation or the last call, where the engine can say (Chromium).
func (p *shellPhone) fromWorker() ([]string, bool) {
	p.t.Helper()
	v, err := p.d.do("fromWorker", nil)
	if err != nil {
		p.skip("which answers came from the worker (the engine can't say)", err)
		return nil, false
	}
	var out []string
	if err := json.Unmarshal(v, &out); err != nil {
		p.t.Fatal(err)
	}
	return out, true
}

func (p *shellPhone) loads() int {
	p.t.Helper()
	n, _ := strconv.Atoi(string(p.do("loads", nil)))
	return n
}

// The page's own view of one launch: where it is, what the line says,
// whether the shell or its fallback shows (as drawn, not as marked), the
// files it links (its stylesheets in order), the tokens' --bg and the
// body's ground as computed, every service worker call its scripts made
// (__swCalls, the drivers' recorder), and the list: the copy's state
// (data-copy), and each row's subject and classes as drawn.
const shellState = `(() => {
  const css = document.querySelector('link[rel=stylesheet][href^="/phone/app/shell.css?"]'), js = document.querySelector('script[src^="/phone/app/shell.js?"]');
  const sheets = Array.from(document.querySelectorAll('link[rel=stylesheet]'), (l) => l.getAttribute('href'));
  const line = document.getElementById('launch'), main = document.querySelector('main'), fb = document.getElementById('fallback');
  const drawn = (el) => !!el && getComputedStyle(el).display !== 'none';
  const link = fb && fb.querySelector('a[href="/"]');
  return { path: location.pathname, line: line ? line.textContent : null, shown: drawn(main),
    fallback: drawn(fb) && !!link && drawn(link) && link.textContent === 'Open the inbox',
    admitted: document.documentElement.hasAttribute('data-admitted'), ready: document.readyState,
    css: css ? css.getAttribute('href') : null, js: js ? js.getAttribute('src') : null, title: document.title, sheets,
    bg: getComputedStyle(document.documentElement).getPropertyValue('--bg').trim(), ground: getComputedStyle(document.body).backgroundColor,
    controlled: !!(navigator.serviceWorker && navigator.serviceWorker.controller), calls: (window.__swCalls || []).slice(),
    copy: document.documentElement.getAttribute('data-copy') || '',
    subjects: Array.from(document.querySelectorAll('#rows li.row .subject'), (e) => e.textContent),
    rows: Array.from(document.querySelectorAll('#rows li.row'), (e) => e.className),
    note: (document.getElementById('note') || {}).textContent || '' };
})()`

type launch struct {
	Path, Line, CSS, JS, Title, Ready     string
	Bg, Ground, Copy, Note                string
	Shown, Fallback, Admitted, Controlled bool
	Calls, Sheets, Subjects, Rows         []string
}

// tokened is whether l linked the tokens and then shell.css at sh's URLs
// and both applied: --bg one of the tokens' two grounds, and the body
// painted with it.
func tokened(l launch, sh *shellSet) bool {
	return slices.Equal(l.Sheets, []string{shellAssetURL(sh.files["phone-tokens.css"], "phone-tokens.css"), shellAssetURL(sh.files["shell.css"], "shell.css")}) &&
		(l.Bg == "#ffffff" && l.Ground == "rgb(255, 255, 255)" || l.Bg == "#000000" && l.Ground == "rgb(0, 0, 0)")
}

func (p *shellPhone) launch() launch {
	p.t.Helper()
	var l launch
	if err := json.Unmarshal([]byte(p.until("the page", shellState, 10*time.Second, func(string) bool { return true })), &l); err != nil {
		p.t.Fatal(err)
	}
	return l
}

// drawn is the launch once its line is drawn, the check-in perhaps still
// out: the shell shown, the fallback not.
func (p *shellPhone) drawn() launch {
	p.t.Helper()
	p.until("the shell's line", `(document.getElementById('launch') || {}).textContent || ''`, 15*time.Second, func(v string) bool { return v != `""` })
	l := p.launch()
	if !l.Shown || l.Fallback || !l.Admitted || l.Line == "" {
		p.t.Fatalf("the shell: %+v", l)
	}
	return l
}

// settled is the launch once the line says how the check went
// (data-sync, the shell's word for it, no longer checking).
func (p *shellPhone) settled() launch {
	p.t.Helper()
	p.until("the check said", `document.documentElement.getAttribute('data-sync')`, 15*time.Second, func(v string) bool {
		return v != "null" && v != `"checking"`
	})
	return p.drawn()
}

// online is a launch that drew the server's snapshot, proved by the
// check-in: its rows, and the line saying when.
func online(l launch) bool {
	return l.Copy == "proved" && len(l.Subjects) > 0 && strings.HasPrefix(l.Line, "Updated ")
}

// offline is a launch that drew the copy saved on the phone with no
// server to prove it.
func offline(l launch) bool {
	return l.Copy == "stored" && len(l.Subjects) > 0 && strings.HasPrefix(l.Line, "Saved copy from ") && strings.HasSuffix(l.Line, " · no connection")
}

// refused is a launch the shell didn't admit, once its document has
// loaded and its scripts have had time to do anything: the fallback
// shown, the shell not, and no service worker call from any script.
func (p *shellPhone) refused() launch {
	p.t.Helper()
	p.until("the document loaded", `[location.pathname, document.readyState]`, 10*time.Second, func(v string) bool {
		return v == `["`+PhoneShellPath+`","complete"]`
	})
	time.Sleep(time.Second)
	l := p.launch()
	if !l.Fallback || l.Shown || l.Admitted || l.Line != "" || len(l.Calls) != 0 || l.Path != PhoneShellPath {
		p.t.Fatalf("a launch not admitted: %+v", l)
	}
	return l
}

// navigate is a navigation that may fail (the server stopped): its error
// text, "" for a load.
func (p *shellPhone) navigate(path string) string {
	p.t.Helper()
	var r struct{ ErrorText string }
	json.Unmarshal(p.do("navigate", map[string]any{"url": p.rig.origin + path}), &r)
	return r.ErrorText
}

// registrations is every registration on the origin, as "scope script"
// for each populated slot, sorted.
const registrations = `navigator.serviceWorker.getRegistrations().then(rs => rs.flatMap(r =>
  ['active', 'waiting', 'installing'].filter(k => r[k]).map(k => r.scope + ' ' + r[k].scriptURL)).sort())`

func (p *shellPhone) registrations() []string {
	p.t.Helper()
	var out []string
	if err := p.eval(registrations, &out); err != nil {
		p.t.Fatal(err)
	}
	return out
}

// registered waits for the registrations to be exactly want.
func (p *shellPhone) registered(what string, want ...string) {
	p.t.Helper()
	w := append([]string{}, want...)
	slices.Sort(w)
	b, _ := json.Marshal(w)
	p.until(what, registrations, 15*time.Second, func(v string) bool { return v == string(b) })
}

// activeShell is true once the shell's registration has an activated
// worker and nothing installing or waiting.
const activeShell = `navigator.serviceWorker.getRegistration('/phone/app/').then(r => !!r && !!r.active && r.active.state === 'activated' && !r.installing && !r.waiting)`

// serving waits for sh's version to be the active one: the
// registration's worker activated, nothing installing or waiting, and
// the one shell cache sh's.
func (p *shellPhone) serving(sh *shellSet) {
	p.t.Helper()
	m, err := sh.manifest(p.rig.origin)
	if err != nil {
		p.t.Fatal(err)
	}
	p.until("the version active", activeShell, 20*time.Second, func(v string) bool { return v == "true" })
	p.until("its cache alone", `caches.keys()`, 20*time.Second, func(v string) bool { return v == `["pneu-shell-`+m.Version+`"]` })
	p.until("the version active", activeShell, 20*time.Second, func(v string) bool { return v == "true" })
}

// controlledBy waits for the page's controller to be the shell's worker.
func (p *shellPhone) controlledBy(worker string) {
	p.t.Helper()
	p.until("the worker in control", `navigator.serviceWorker.controller && navigator.serviceWorker.controller.scriptURL`, 20*time.Second,
		func(v string) bool { return v == strconv.Quote(worker) })
}

// policed waits for the page at / to have finished its worker check:
// notify.js asks for the notifications' state only once its strays are
// unregistered.
func (p *shellPhone) policed() {
	p.t.Helper()
	p.saw("the page at / asking for the notifications' state", 15*time.Second, func(r seenReq) bool {
		return r.Method == "GET" && r.Target == "/phone/notify/state"
	})
}

// saw waits for the server to see a request ok holds of, among what it
// has seen since the last take.
func (p *shellPhone) saw(what string, wait time.Duration, ok func(seenReq) bool) {
	p.t.Helper()
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		for _, r := range p.rig.take() {
			if ok(r) {
				return
			}
		}
	}
	p.t.Fatalf("the server never saw %s", what)
}

// sawNone fails if the server has seen a request ok holds of since the
// last take.
func (p *shellPhone) sawNone(what string, ok func(seenReq) bool) {
	p.t.Helper()
	for _, r := range p.rig.take() {
		if ok(r) {
			p.t.Fatalf("the server saw %s: %+v", what, r)
		}
	}
}

func toRoot(r seenReq) bool { return r.Target == "/" }

func toCheckin(r seenReq) bool { return r.Target == PhoneCheckinPath }

func toRootOrCheckin(r seenReq) bool { return toRoot(r) || toCheckin(r) }

// recordedJS is the reset mark the shell recorded, read as the shell
// stores it: a string, 'absent' with the database there and no mark,
// 'no database' with none. It never makes the database.
const recordedJS = `indexedDB.databases().then(ds => !ds.some(d => d.name === 'pneu-local') ? 'no database' : new Promise(res => {
  const o = indexedDB.open('pneu-local');
  o.onerror = () => res('open failed');
  o.onsuccess = () => {
    const db = o.result;
    if (!db.objectStoreNames.contains('meta')) { db.close(); res('no store'); return; }
    const g = db.transaction('meta').objectStore('meta').get('reset');
    g.onsuccess = () => { db.close(); res(g.result === undefined ? 'absent' : g.result); };
    g.onerror = () => { db.close(); res('read failed'); };
  };
}))`

// copyGoneJS is whether the shell's copy is gone: "absent", or what is
// there.
const copyGoneJS = `indexedDB.databases().then(ds => !ds.some(d => d.name === 'pneu-local') ? 'absent' : new Promise(res => {
  const o = indexedDB.open('pneu-local', 1);
  o.onsuccess = () => {
    const db = o.result;
    if (!db.objectStoreNames.contains('meta')) { db.close(); res('absent'); return; }
    const g = db.transaction('meta').objectStore('meta').get('copy');
    g.onsuccess = () => { db.close(); res(g.result === undefined ? 'absent' : 'a copy'); };
    g.onerror = () => { db.close(); res('read failed'); };
  };
}))`

// kept is what a check-in must leave as it was: where the page is, the
// origin's caches by name, the registrations and the recorded mark; and
// whether the page holds itself current.
type kept struct {
	Path, Checkin string
	Caches, Regs  []string
	Recorded      string
}

func (p *shellPhone) kept() kept {
	p.t.Helper()
	var k struct {
		Path, Checkin string
		Caches        []string
	}
	if err := p.eval(`caches.keys().then(ks => ({ path: location.pathname, checkin: document.documentElement.getAttribute('data-checkin') || '',
  caches: ks.sort() }))`, &k); err != nil {
		p.t.Fatal(err)
	}
	return kept{Path: k.Path, Checkin: k.Checkin, Caches: k.Caches, Regs: p.registrations(), Recorded: p.value(recordedJS)}
}

// current waits for the page to hold itself current.
func (p *shellPhone) current() {
	p.t.Helper()
	p.until("the check-in current", `document.documentElement.getAttribute('data-checkin')`, 15*time.Second, func(v string) bool { return v == `"current"` })
}

// unrelatedCache is a cache of this origin that isn't the shell's,
// which retiring leaves.
const unrelatedCache = "not-the-shell"

// unrelated puts unrelatedCache in place, with one entry.
func (p *shellPhone) unrelated() {
	p.t.Helper()
	if v := p.value(`caches.open('` + unrelatedCache + `').then(c => c.put('/not-the-shell', new Response('x'))).then(() => 'ok')`); v != `"ok"` {
		p.t.Fatalf("the unrelated cache: %s", v)
	}
}

// retired waits for retiring to end at /: the shell's cache and
// registration gone, the recorded mark gone, unrelatedCache and the push
// registration (pushReg, when set) kept, and the page at / not marked
// current.
func (p *shellPhone) retired(what, pushReg string) {
	p.t.Helper()
	p.until(what+": the page at /", `location.pathname`, 30*time.Second, func(v string) bool { return v == `"/"` })
	p.until(what+": the unrelated cache alone", `caches.keys().then(ks => ks.sort())`, 10*time.Second, func(v string) bool { return v == `["`+unrelatedCache+`"]` })
	if pushReg != "" {
		p.registered(what+": the push registration alone", pushReg)
	} else {
		p.registered(what + ": no registration")
	}
	if v := p.value(recordedJS); v != `"absent"` {
		p.t.Fatalf("%s: the recorded mark %s", what, v)
	}
	if v := p.value(copyGoneJS); v != `"absent"` {
		p.t.Fatalf("%s: the copy %s", what, v)
	}
	if v := p.value(`document.documentElement.getAttribute('data-checkin')`); v != "null" {
		p.t.Fatalf("%s: data-checkin %s at /", what, v)
	}
}

// snapDoc is b parsed.
func (p *shellPhone) snapDoc(b []byte) snapshotDoc {
	var doc snapshotDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		p.t.Fatal(err)
	}
	return doc
}

// cache runs f on this origin's one shell cache, c, in the page: a
// value, or 'caches <names>' when there isn't exactly one.
func (p *shellPhone) cache(f string) string {
	p.t.Helper()
	return p.value(`caches.keys().then(ks => ks.filter(k => k.startsWith('pneu-shell-'))).then(ks => ks.length !== 1 ? 'caches ' + ks :
  caches.open(ks[0]).then(c => ` + f + `))`)
}

// shellChecks runs every check against one engine.
func shellChecks(t *testing.T, engine string, start func(origin, spki string) (shellDriver, error)) {
	rig := newShellRig(t)
	d, err := start(rig.origin, rig.spki())
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	chromium := engine == "chromium"
	v1 := rig.s.currentShell()
	v2 := later(t, later(t, v1, "shell.css", "\n/* a later build */\n"), "shell.js", "\n// a later build\n")
	shellURLs := func(sh *shellSet) (string, string) {
		return shellAssetURL(sh.files["shell.css"], "shell.css"), shellAssetURL(sh.files["shell.js"], "shell.js")
	}
	css1, js1 := shellURLs(v1)
	css2, js2 := shellURLs(v2)
	if js2 == js1 || css2 == css1 {
		t.Fatal("the later build doesn't change both files")
	}
	worker := rig.origin + PhoneShellWorkerPath
	shellReg := rig.origin + PhoneShellPath + " " + worker
	pushReg := rig.origin + PhoneWorkerScope + " " + rig.origin + PhoneWorkerPath
	var skips []string
	skip := func(t *testing.T, what string, err error) {
		t.Helper()
		if chromium {
			t.Fatalf("%s: %v", what, err)
		}
		if !slices.Contains(skips, what) {
			skips = append(skips, what)
		}
	}

	check := func(name string, f func(t *testing.T, p *shellPhone)) {
		if !t.Run(name, func(t *testing.T) {
			f(t, &shellPhone{t: t, d: d, rig: rig, skip: func(what string, err error) { skip(t, what, err) }})
		}) {
			t.FailNow()
		}
	}

	check("a launch not admitted, with no worker yet, shows the fallback, registers nothing and goes nowhere", func(t *testing.T, p *shellPhone) {
		// The script blocked: the fallback. First, while no cache holds
		// the script.
		p.do("standalone", map[string]any{"on": true})
		p.rig.setRefuse(func(r *http.Request) int {
			if r.URL.Path == PhoneShellPath+"shell.js" {
				return http.StatusNotFound
			}
			return 0
		})
		p.rig.take()
		p.open(PhoneShellPath)
		l := p.refused()
		p.rig.setRefuse(nil)
		if l.JS != js1 {
			t.Fatalf("the script blocked: %+v", l)
		}
		var asked bool
		for _, r := range p.rig.take() {
			asked = asked || r.Target == js1
			if toRoot(r) || toCheckin(r) {
				t.Fatalf("the server saw %+v", r)
			}
		}
		if !asked {
			t.Fatal("the script wasn't asked for")
		}
		if got := p.registrations(); len(got) != 0 {
			t.Fatalf("registrations %v", got)
		}
		// No navigator.standalone.
		p.do("standalone", map[string]any{"on": false})
		defer p.do("standalone", map[string]any{"on": true})
		p.rig.take()
		p.open(PhoneShellPath)
		p.refused()
		p.sawNone("a request to / or a check-in", toRootOrCheckin)
		if got := p.registrations(); len(got) != 0 {
			t.Fatalf("registrations %v", got)
		}
	})

	check("the worker installs and controls the next load", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		// The first launch's line is either: a fast install can claim the
		// page before its script reads the controller.
		if l := p.settled(); l.CSS != css1 || l.JS != js1 || !tokened(l, v1) {
			t.Fatalf("first launch %+v", l)
		}
		p.controlledBy(worker)
		p.registered("the shell's registration", shellReg)
		p.rig.take()
		p.fromWorker()
		p.open(PhoneShellPath)
		l := p.settled()
		if !l.Controlled || !online(l) || l.CSS != css1 || l.JS != js1 || !tokened(l, v1) {
			t.Fatalf("second launch %+v", l)
		}
		tokens1 := shellAssetURL(v1.files["phone-tokens.css"], "phone-tokens.css")
		list1 := shellAssetURL(v1.files["shell-list.js"], "shell-list.js")
		want := []string{rig.origin + PhoneShellPath, rig.origin + tokens1, rig.origin + list1, rig.origin + css1, rig.origin + js1}
		slices.Sort(want)
		if got, ok := p.fromWorker(); ok && !slices.Equal(slices.Sorted(slices.Values(got)), want) {
			t.Fatalf("the worker answered %v", got)
		}
		for _, r := range p.rig.take() {
			if r.Target == PhoneShellPath || r.Target == js1 || r.Target == css1 || r.Target == tokens1 || r.Target == list1 {
				p.t.Logf("note: the server saw %s %s (mode %s) on a controlled launch", r.Method, r.Target, r.Mode)
			}
		}
	})

	check("with the server stopped, the shell still launches from the phone", func(t *testing.T, p *shellPhone) {
		p.rig.stop()
		defer p.rig.start()
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || !offline(l) || l.CSS != css1 || l.JS != js1 || !tokened(l, v1) {
			t.Fatalf("offline launch %+v", l)
		}
	})

	tamper := func(p *shellPhone, url, body, ctype string) {
		p.t.Helper()
		if v := p.cache(fmt.Sprintf(`c.put(%q, new Response(%q, { headers: { 'Content-Type': %q } })).then(() => 'ok')`, url, body, ctype)); v != `"ok"` {
			p.t.Fatalf("tamper %s: %s", url, v)
		}
	}
	cached := func(p *shellPhone, url string) string {
		p.t.Helper()
		return p.cache(fmt.Sprintf(`c.match(%q).then(r => r ? r.text() : 'absent')`, url))
	}
	check("a cache entry replaced with other bytes is never served, and is repaired", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		// Script in the origin writes the cache: other bytes at a URL the
		// worker answers. The server up: the listed bytes fetched, put
		// back, and the launch from the phone.
		const bad = "document.title = 'tampered';"
		tamper(p, rig.origin+js1, bad, "text/javascript")
		p.rig.take()
		p.open(PhoneShellPath)
		if l := p.settled(); l.Title == "tampered" || !l.Controlled || l.JS != js1 {
			t.Fatalf("the script, the server up: %+v", l)
		}
		p.saw("the script fetched again", time.Second, func(r seenReq) bool { return r.Target == js1 })
		if v := cached(p, rig.origin+js1); strings.Contains(v, "tampered") || v == `"absent"` {
			t.Fatalf("the entry wasn't put back: %s", v)
		}
		// The server down: the version isn't whole and can't be made so,
		// so the launch goes to the network, which fails; never the
		// tampered script.
		// (From a blank page: WebKit keeps the last document when a load
		// fails.)
		tamper(p, rig.origin+js1, bad, "text/javascript")
		p.rig.stop()
		p.do("navigate", map[string]any{"url": "about:blank"})
		errText := p.navigate(PhoneShellPath)
		l := p.launch()
		p.rig.start()
		if errText == "" || l.Title == "tampered" || l.Shown {
			t.Fatalf("the script, the server down (%s): %+v", errText, l)
		}
		// The registration stayed: the next launch online is the phone's.
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || !online(l) || l.Title == "tampered" {
			t.Fatalf("online again: %+v", l)
		}
		p.registered("the registration kept", shellReg)
		// The document: the listed bytes from the server, put back.
		tamper(p, rig.origin+PhoneShellPath, "<!doctype html><title>tampered</title>", "text/html")
		p.rig.take()
		p.open(PhoneShellPath)
		if l := p.settled(); l.Title == "tampered" || !l.Controlled || l.JS != js1 {
			t.Fatalf("the document, the server up: %+v", l)
		}
		p.saw("the document fetched again", time.Second, func(r seenReq) bool { return r.Target == PhoneShellPath })
		if v := cached(p, rig.origin+PhoneShellPath); strings.Contains(v, "tampered") || v == `"absent"` {
			t.Fatalf("the document wasn't put back: %s", v)
		}
	})

	stray := `navigator.serviceWorker.register('/phone/app/worker.js', { scope: '/phone/app/x/' }).then(() => 'ok', e => String(e))`
	strayReg := rig.origin + "/phone/app/x/ " + worker
	check("a real push registration and the shell's survive the shell and /, and a third is removed by each", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		if v := p.value(`navigator.serviceWorker.register('/phone/push/worker.js', { scope: '/phone/push/', updateViaCache: 'none' }).then(() => 'ok', e => String(e))`); v != `"ok"` {
			t.Fatalf("the push worker: %s", v)
		}
		p.until("the push worker active", `navigator.serviceWorker.getRegistration('/phone/push/').then(r => !!(r && r.active && !r.installing && !r.waiting))`,
			15*time.Second, func(v string) bool { return v == "true" })
		p.registered("both", pushReg, shellReg)
		addStray := func() {
			p.open(PhoneShellPath)
			p.settled()
			if v := p.value(stray); v != `"ok"` {
				t.Fatalf("register by hand: %s", v)
			}
			p.until("the third registration", registrations, 10*time.Second, func(v string) bool { return strings.Contains(v, strayReg) })
		}
		// A page at / whose notify.js didn't load: app.js does the check,
		// and keeps both pairs. First, before / has ever loaded here, so
		// no cache holds notify.js.
		addStray()
		p.rig.setRefuse(func(r *http.Request) int {
			if r.URL.Path == "/static/notify.js" {
				return http.StatusNotFound
			}
			return 0
		})
		p.rig.take()
		p.open("/")
		p.until("app.js's line", `document.body.textContent.includes('A service worker was removed from this app')`, 15*time.Second,
			func(v string) bool { return v == "true" })
		p.rig.setRefuse(nil)
		if v := p.value(`[!!window.Pneu && !!window.Pneu.notify, 'phone' in document.body.dataset]`); v != "[false,true]" {
			t.Fatalf("not app.js's check: %s", v)
		}
		p.registered("both after app.js's check", pushReg, shellReg)
		time.Sleep(time.Second)
		p.registered("both, a second later", pushReg, shellReg)
		// (Each check is over once the third has gone; a second look a
		// second later sees nothing else removed after it.)
		for _, where := range []string{PhoneShellPath, "/", PhoneShellPath} {
			addStray()
			p.open(where)
			p.registered("both, and the third removed, after "+where, pushReg, shellReg)
			time.Sleep(time.Second)
			p.registered("both, a second later, after "+where, pushReg, shellReg)
		}
		if v := p.value(`navigator.serviceWorker.getRegistration('/phone/push/').then(r => r.unregister())`); v != "true" {
			t.Fatalf("unregister the push worker: %s", v)
		}
		p.registered("the shell's alone", shellReg)
	})

	check("requests the shell makes elsewhere, and other navigations, reach the server untouched", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		p.rig.take()
		p.fromWorker()
		calls := `Promise.all([
  fetch('/phone/notify/state', { credentials: 'same-origin' }).then(r => r.status),
  fetch('/phone/app/', { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/x-www-form-urlencoded' }, body: 'pneu-untouched=1' }).then(r => r.status),
  fetch('/phone/app/', { credentials: 'same-origin' }).then(r => r.status),
  fetch('/phone/app/shell.js?v=0', { credentials: 'same-origin' }).then(r => r.status),
  fetch('/phone/notify/state', { credentials: 'same-origin', headers: { 'X-Pneu-Probe': 'as sent' } }).then(r => r.status),
])`
		if v := p.value(calls); v != "[200,405,200,404,200]" {
			t.Fatalf("statuses %s", v)
		}
		seen := p.rig.take()
		want := map[string]bool{"GET /phone/notify/state": false, "GET /phone/notify/state as sent": false, "POST /phone/app/ pneu-untouched=1": false,
			"GET /phone/app/ cors": false, "GET /phone/app/shell.js?v=0": false}
		for _, r := range seen {
			k := r.Method + " " + r.Target
			switch {
			case r.Method == "POST":
				k += " " + r.Body
			case r.Target == PhoneShellPath:
				k += " " + r.Mode
			case r.Probe != "":
				k += " " + r.Probe
			}
			if _, ok := want[k]; ok {
				want[k] = true
			}
		}
		for k, ok := range want {
			if !ok {
				t.Errorf("the server didn't see %s: %+v", k, seen)
			}
		}
		if got, ok := p.fromWorker(); ok && len(got) > 0 {
			t.Fatalf("the worker answered %v", got)
		}
		// Every other navigation under the worker's scope, online: the
		// server's, as a navigation.
		for _, path := range []string{PhoneShellPath + "?x=1", PhoneShellPath + "sub", PhoneShellPath + "sub/", PhoneShellPath + "index.html"} {
			p.rig.take()
			p.navigate(path)
			p.saw("a navigation to "+path, 5*time.Second, func(r seenReq) bool { return r.Target == path && r.Mode == "navigate" })
			if got, ok := p.fromWorker(); ok && len(got) > 0 {
				t.Fatalf("%s: the worker answered %v", path, got)
			}
		}
		p.rig.take()
		p.open("/")
		if got, ok := p.fromWorker(); ok && len(got) > 0 {
			t.Fatalf("the worker answered %v", got)
		}
		var nav bool
		for _, r := range p.rig.take() {
			nav = nav || r.Method == "GET" && r.Target == "/" && r.Mode == "navigate"
		}
		if v := p.value(`[location.pathname, 'phone' in document.body.dataset, !!navigator.serviceWorker.controller]`); !nav || v != `["/",true,false]` {
			t.Fatalf("a navigation to /: seen %v, page %s", nav, v)
		}
	})

	check("a new build is found by a plain launch, takes over, and the page reloads once, not under a finger", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || l.CSS != css1 || l.JS != js1 {
			t.Fatalf("before: %+v", l)
		}
		// The server moves to v2. Its worker script is held, so the finger
		// can be down before the new version can take over; nothing here
		// calls update(): the launch does.
		release := p.rig.holdWorker()
		defer func() {
			if release != nil {
				release()
			}
		}()
		p.rig.s.shell.Store(v2)
		p.rig.take()
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || l.CSS != css1 || l.JS != js1 {
			t.Fatalf("the launch: %+v", l)
		}
		p.saw("the worker script asked for", 10*time.Second, func(r seenReq) bool { return r.Target == PhoneShellWorkerPath })
		if v := p.value(`(window.__changed = false, navigator.serviceWorker.addEventListener('controllerchange', () => { window.__changed = true; }), 'ok')`); v != `"ok"` {
			t.Fatal(v)
		}
		_, err := p.d.do("touch", map[string]any{"phase": "start"})
		touch := err == nil
		if !touch {
			p.skip("the finger (the engine has no touch input)", err)
		}
		release()
		release = nil
		if touch {
			for end := time.Now().Add(20 * time.Second); ; time.Sleep(150 * time.Millisecond) {
				if p.loads() > 1 {
					t.Fatal("reloaded under a finger")
				}
				var changed bool
				if p.eval(`window.__changed`, &changed) == nil && changed {
					break
				}
				if time.Now().After(end) {
					t.Fatal("no new controller in 20s")
				}
			}
			time.Sleep(1500 * time.Millisecond)
			if n := p.loads(); n != 1 {
				t.Fatalf("reloaded under a finger: %d loads", n)
			}
			p.do("touch", map[string]any{"phase": "end"})
		}
		p.until("the reload", `document.querySelector('script[src^="/phone/app/shell.js?"]').getAttribute('src')`, 20*time.Second,
			func(v string) bool { return v == strconv.Quote(js2) })
		l := p.settled()
		time.Sleep(3 * time.Second)
		if n := p.loads(); n != 2 || !l.Controlled || l.CSS != css2 || l.JS != js2 {
			t.Fatalf("after: %d loads (the launch and one reload), %+v", n, l)
		}
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || l.CSS != css2 || l.JS != js2 || !online(l) {
			t.Fatalf("the next launch: %+v", l)
		}
		var names []string
		if err := p.eval(`caches.keys()`, &names); err != nil || len(names) != 1 {
			t.Fatalf("caches %v %v", names, err)
		}
	})

	check("a version whose listed hash is wrong for a file never installs, and the old shell keeps launching", func(t *testing.T, p *shellPhone) {
		v3 := later(t, v2, "shell.js", "\n// a third build\n")
		bad := *v3.files["shell.js"]
		bad.raw = append(slices.Clone(bad.raw), "\n// not the bytes its hash names\n"...)
		v3.files["shell.js"] = &bad
		_, js3 := shellURLs(v3)
		p.rig.s.shell.Store(v3)
		defer p.rig.s.shell.Store(v2)
		for i := range 2 {
			p.rig.take()
			p.open(PhoneShellPath)
			if l := p.settled(); !l.Controlled || l.CSS != css2 || l.JS != js2 {
				t.Fatalf("launch: %+v", l)
			}
			if i == 0 {
				p.saw("the bad version's file asked for", 10*time.Second, func(r seenReq) bool { return r.Target == js3 })
			} else {
				time.Sleep(time.Second)
			}
			p.until("the install over", `navigator.serviceWorker.getRegistration('/phone/app/').then(r => !r.installing && !r.waiting)`, 20*time.Second,
				func(v string) bool { return v == "true" })
		}
		if n := p.loads(); n != 1 {
			t.Fatalf("%d loads", n)
		}
		p.registered("the shell's registration", shellReg)
		var names []string
		if err := p.eval(`caches.keys()`, &names); err != nil || len(names) != 1 {
			t.Fatalf("caches %v %v", names, err)
		}
		p.rig.stop()
		defer p.rig.start()
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || l.CSS != css2 || l.JS != js2 {
			t.Fatalf("offline: %+v", l)
		}
	})

	check("a version stranded by a lost entry and a server on a later build: the next launch is the later shell, the one after from the phone", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || l.JS != js2 {
			t.Fatalf("before: %+v", l)
		}
		if v := p.cache(fmt.Sprintf(`c.delete(%q)`, rig.origin+js2)); v != "true" {
			t.Fatalf("delete the script's entry: %s", v)
		}
		v4 := later(t, v2, "shell.js", "\n// a fourth build\n")
		css4, js4 := shellURLs(v4)
		p.rig.s.shell.Store(v4)
		p.open(PhoneShellPath)
		p.until("the later shell", `document.querySelector('script[src^="/phone/app/shell.js?"]') && document.querySelector('script[src^="/phone/app/shell.js?"]').getAttribute('src')`, 20*time.Second,
			func(v string) bool { return v == strconv.Quote(js4) })
		if l := p.settled(); l.CSS != css4 || l.JS != js4 {
			t.Fatalf("the launch: %+v", l)
		}
		// The later version installs and takes the page, which is its
		// own already. (Chromium brings the retired registration back
		// when the page registers, its old worker active until the later
		// one installs: the later version's cache is what says it has.)
		p.serving(v4)
		p.controlledBy(worker)
		if l := p.settled(); l.JS != js4 {
			t.Fatalf("the later version: %+v", l)
		}
		p.registered("the later shell's registration", shellReg)
		p.rig.stop()
		defer p.rig.start()
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || !offline(l) || l.CSS != css4 || l.JS != js4 {
			t.Fatalf("the launch after, offline: %+v", l)
		}
	})

	check("with only the caches emptied, one launch online makes the version whole, and the next launches offline", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		if v := p.value(`caches.keys().then(ks => Promise.all(ks.map(k => caches.delete(k)))).then(() => caches.keys()).then(ks => ks.length)`); v != "0" {
			t.Fatalf("caches left: %s", v)
		}
		p.open(PhoneShellPath)
		l := p.settled()
		if !l.Controlled {
			t.Fatalf("online: %+v", l)
		}
		p.rig.stop()
		defer p.rig.start()
		p.open(PhoneShellPath)
		if m := p.settled(); !m.Controlled || !offline(m) || m.JS != l.JS || m.CSS != l.CSS {
			t.Fatalf("offline: %+v", m)
		}
	})

	check("a worker whose files the server refuses retires, and the next navigation is the server's", func(t *testing.T, p *shellPhone) {
		for _, code := range []int{http.StatusForbidden, http.StatusNotFound} {
			p.open(PhoneShellPath)
			p.settled()
			p.controlledBy(worker)
			cur := p.launch()
			if v := p.cache(fmt.Sprintf(`c.delete(%q)`, rig.origin+cur.CSS)); v != "true" {
				t.Fatalf("delete the stylesheet's entry: %s", v)
			}
			p.rig.setRefuse(func(r *http.Request) int {
				if strings.HasPrefix(r.URL.Path, PhoneShellPath) && r.URL.Path != PhoneShellWorkerPath {
					return code
				}
				return 0
			})
			p.navigate(PhoneShellPath)
			p.registered(fmt.Sprintf("%d: no registration", code))
			p.rig.take()
			p.fromWorker()
			p.navigate(PhoneShellPath)
			p.saw(fmt.Sprintf("%d: the next launch as a navigation", code), 5*time.Second, func(r seenReq) bool {
				return r.Target == PhoneShellPath && r.Mode == "navigate"
			})
			if got, ok := p.fromWorker(); ok && len(got) > 0 {
				t.Fatalf("%d: the worker answered %v", code, got)
			}
			// The refusal over, one launch online registers the shell
			// again, and with the server stopped the launch after comes
			// from the phone.
			p.rig.setRefuse(nil)
			p.open(PhoneShellPath)
			on := p.settled()
			p.controlledBy(worker)
			p.rig.stop()
			p.open(PhoneShellPath)
			l := p.settled()
			p.rig.start()
			if !l.Controlled || !offline(l) || l.CSS != on.CSS || l.JS != on.JS || !tokened(l, p.rig.s.currentShell()) {
				t.Fatalf("%d: the launch after, offline: %+v", code, l)
			}
			if got := p.registrations(); !slices.Equal(got, []string{shellReg}) {
				if chromium {
					t.Fatalf("%d: registrations %v", code, got)
				}
				// WebKitGTK hands the retired registration back to the
				// page's register(), and serves from it, but lists it no
				// more.
				t.Logf("note: %d: the shell's registration serves, but getRegistrations lists %v", code, got)
			}
		}
	})

	check("a launch not admitted that the worker answers shows the fallback, registers nothing and goes nowhere", func(t *testing.T, p *shellPhone) {
		// A launch online, its check-in over first: what follows is this
		// one's.
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		// No navigator.standalone.
		p.do("standalone", map[string]any{"on": false})
		defer p.do("standalone", map[string]any{"on": true})
		p.rig.take()
		p.fromWorker()
		p.open(PhoneShellPath)
		if l := p.refused(); !l.Controlled {
			t.Fatalf("not the worker's: %+v", l)
		}
		if got, ok := p.fromWorker(); ok && !slices.Contains(got, rig.origin+PhoneShellPath) {
			t.Fatalf("the worker didn't answer the launch: %v", got)
		}
		p.sawNone("a request to / or a check-in", toRootOrCheckin)
		// A link on another origin (another port: same-site, which the
		// server would refuse; the worker answers it): with a referrer,
		// the Home Screen app or not; with none, not the app.
		for _, c := range []struct {
			rel        string
			standalone bool
		}{{"", true}, {"noreferrer", false}} {
			p.do("standalone", map[string]any{"on": c.standalone})
			elsewhere := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<!doctype html><title>elsewhere</title><a id="go" rel="%s" href="%s%s">go</a>`, c.rel, p.rig.origin, PhoneShellPath)
			}))
			elsewhere.EnableHTTP2 = true
			elsewhere.StartTLS()
			p.do("navigate", map[string]any{"url": elsewhere.URL + "/"})
			p.rig.take()
			p.value(`(document.getElementById('go').click(), 'ok')`)
			ref := ""
			if c.rel == "" {
				ref = elsewhere.URL + "/"
			}
			p.until("the link followed", `[location.origin, location.pathname, document.referrer]`, 10*time.Second, func(v string) bool {
				return v == fmt.Sprintf(`[%q,%q,%q]`, p.rig.origin, PhoneShellPath, ref)
			})
			l := p.refused()
			elsewhere.Close()
			if !l.Controlled {
				t.Fatalf("rel %q: not the worker's: %+v", c.rel, l)
			}
			p.sawNone("a request to / or a check-in", toRootOrCheckin)
		}
	})

	// The check-in (docs/phone-local.md, "As built: 1c"). Every admitted
	// launch above checked in and recorded the guard's mark, rigMark.
	check("an admitted launch checks in after its paint and is current with the mark it recorded, and its returns check in one at a time", func(t *testing.T, p *shellPhone) {
		p.rig.take()
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		if v := p.value(recordedJS); v != strconv.Quote(rigMark) {
			t.Fatalf("recorded %s", v)
		}
		n := 0
		for _, r := range p.rig.take() {
			if toCheckin(r) {
				n++
				if r.Method != "GET" || !r.Cookie || r.Worker || r.Body != "" || r.Mode == "navigate" {
					t.Fatalf("the check-in as sent: %+v", r)
				}
			}
		}
		if n != 1 {
			t.Fatalf("%d check-ins for one launch", n)
		}
		release := p.rig.hold(PhoneCheckinPath)
		defer func() {
			if release != nil {
				release()
			}
		}()
		p.value(`(document.dispatchEvent(new Event('visibilitychange')), 'ok')`)
		p.saw("a check-in on a return", 5*time.Second, toCheckin)
		p.value(`(window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })), document.dispatchEvent(new Event('visibilitychange')),
  document.dispatchEvent(new Event('visibilitychange')), 'ok')`)
		time.Sleep(time.Second)
		p.sawNone("a second check-in with one in flight", toCheckin)
		release()
		release = nil
		p.saw("the one asked for meanwhile", 5*time.Second, toCheckin)
		time.Sleep(1500 * time.Millisecond)
		p.sawNone("a third", toCheckin)
		p.value(`(window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: false })), 'ok')`)
		time.Sleep(time.Second)
		p.sawNone("a check-in on a pageshow that isn't a return", toCheckin)
		p.current()
	})

	// answerAs answers the check-in with status, ctype and body, and
	// Pneu-Instance instance unless it is empty.
	answerAs := func(p *shellPhone, instance string, status int, ctype, body string, h ...string) func() func() {
		return func() func() {
			p.rig.setAnswer(func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != PhoneCheckinPath {
					return false
				}
				if instance != "" {
					w.Header().Set(InstanceHeader, instance)
				}
				w.Header().Set("Content-Type", ctype)
				for i := 0; i+1 < len(h); i += 2 {
					w.Header().Set(h[i], h[i+1])
				}
				w.WriteHeader(status)
				io.WriteString(w, body)
				return true
			})
			return func() { p.rig.setAnswer(nil) }
		}
	}

	check("a check-in that fails after one that found the page current, in the same document, leaves it not current and removes nothing", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		before := p.kept()
		undo := answerAs(p, "a-pneu", http.StatusInternalServerError, "text/plain; charset=utf-8", "no")()
		defer undo()
		p.rig.take()
		p.value(`(document.dispatchEvent(new Event('visibilitychange')), 'ok')`)
		p.saw("the second check-in", 5*time.Second, toCheckin)
		p.until("data-checkin taken off", `document.documentElement.getAttribute('data-checkin')`, 10*time.Second, func(v string) bool { return v == "null" })
		time.Sleep(1500 * time.Millisecond)
		if k := p.kept(); k.Path != PhoneShellPath || k.Checkin != "" || !slices.Equal(k.Caches, before.Caches) || !slices.Equal(k.Regs, before.Regs) || k.Recorded != before.Recorded {
			t.Fatalf("after the failure: %+v, was %+v", k, before)
		}
		undo()
		p.value(`(document.dispatchEvent(new Event('visibilitychange')), 'ok')`)
		p.current()
	})

	check("an answer that isn't the server's well-formed word removes nothing, a 404 of the check-in alone and the server stopped included", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		before := p.kept()
		id, _ := p.rig.guard.Identify(nil)
		if before.Path != PhoneShellPath || !slices.ContainsFunc(before.Caches, func(c string) bool { return strings.HasPrefix(c, "pneu-shell-") }) ||
			!slices.Contains(before.Regs, shellReg) || before.Recorded != strconv.Quote(id.Reset) {
			t.Fatalf("before: %+v", before)
		}
		answer := func(status int, ctype, body string, h ...string) func() func() {
			return answerAs(p, "a-pneu", status, ctype, body, h...)
		}
		refuse := func(code int, worker bool) func() func() {
			return func() func() {
				p.rig.setRefuse(func(r *http.Request) int {
					// The shell's probe of the worker script, not the
					// browser's own update check.
					probe := worker && r.URL.Path == PhoneShellWorkerPath && r.Header.Get("Sec-Fetch-Dest") != "serviceworker"
					if r.URL.Path == PhoneCheckinPath || probe {
						return code
					}
					return 0
				})
				return func() { p.rig.setRefuse(nil) }
			}
		}
		var newer []Route
		for _, rt := range Routes {
			if rt.Pattern != PhoneCheckinPath {
				newer = append(newer, rt)
			}
		}
		for _, c := range []struct {
			name    string
			stopped bool
			setup   func() func()
		}{
			{"a 404 for the check-in alone, from pneu, the worker script still served", false, func() func() {
				p.rig.setRoutes(newer)
				return func() { p.rig.setRoutes(Routes) }
			}},
			{"a 404 not from pneu", false, refuse(http.StatusNotFound, false)},
			{"the check-in and the worker script both a 404 not from pneu", false, refuse(http.StatusNotFound, true)},
			{"no session, not from pneu", false, answerAs(p, "", 200, "application/json", `{"version":1,"session":false}`)},
			{"a 500", false, answer(http.StatusInternalServerError, "text/plain; charset=utf-8", "no")},
			{"a redirect", false, answer(http.StatusSeeOther, "text/plain; charset=utf-8", "", "Location", "/")},
			{"a redirect not from pneu", false, refuse(http.StatusFound, false)},
			{"a body of the wrong shape", false, answer(200, "application/json", `{"version":2,"session":false}`)},
			{"another mark spelled as a number", false, answer(200, "application/json", `{"version":1,"session":true,"reset":7,"oldest":1}`)},
			{"no session, as text", false, answer(200, "text/plain", `{"version":1,"session":false}`)},
			{"the server stopped", true, func() func() { p.rig.stop(); return p.rig.start }},
		} {
			undo := c.setup()
			p.rig.take()
			p.open(PhoneShellPath)
			p.settled()
			if !c.stopped {
				p.saw(c.name+": the check-in", 10*time.Second, toCheckin)
			}
			time.Sleep(1500 * time.Millisecond)
			k := p.kept()
			undo()
			if k.Path != PhoneShellPath || k.Checkin != "" || !slices.Equal(k.Caches, before.Caches) || !slices.Equal(k.Regs, before.Regs) || k.Recorded != before.Recorded {
				t.Fatalf("%s: %+v, was %+v", c.name, k, before)
			}
		}
	})

	// The copy (docs/phone-local.md, "As built: 2b"): copyJS reads the
	// record the shell keeps, as {sum, erase}, sum "" with none.
	const copyJS = `new Promise((res) => {
  const o = indexedDB.open('pneu-local', 1);
  o.onerror = () => res('open failed');
  o.onsuccess = () => {
    const db = o.result, tx = db.transaction('meta'), st = tx.objectStore('meta'), c = st.get('copy'), e = st.get('erase');
    tx.oncomplete = () => { db.close(); res({ sum: c.result && c.result.sum || '', erase: e.result || 0 }); };
    tx.onerror = () => { db.close(); res('read failed'); };
  };
})`
	type copyState struct {
		Sum   string
		Erase int
	}
	copyNow := func(p *shellPhone) copyState {
		p.t.Helper()
		var c copyState
		if err := p.eval(copyJS, &c); err != nil {
			p.t.Fatal(err)
		}
		return c
	}
	// putCopy stores text as the copy, its sum its own, proved at the
	// phone's now plus ms.
	putCopy := func(p *shellPhone, text string, ms int64) {
		p.t.Helper()
		js := fmt.Sprintf(`new Promise((res) => {
  const o = indexedDB.open('pneu-local', 1);
  o.onerror = () => res('open failed');
  o.onsuccess = () => {
    const db = o.result, tx = db.transaction('meta', 'readwrite');
    tx.objectStore('meta').put({ text: %s, proved: Date.now() + %d, sum: %q }, 'copy');
    tx.oncomplete = () => { db.close(); res('ok'); };
    tx.onerror = () => { db.close(); res('write failed'); };
  };
})`, strconv.Quote(text), ms, hashHex(text))
		if v := p.value(js); v != `"ok"` {
			p.t.Fatalf("put the copy: %s", v)
		}
	}
	subjects := func(doc snapshotDoc) []string {
		var out []string
		for _, r := range doc.Rows {
			out = append(out, r.Subject)
		}
		return out
	}
	// serveSnapshot answers the check-in with text's hash and the
	// snapshot route with text, as the server would with that inbox.
	serveSnapshot := func(p *shellPhone, text string) func() {
		id, _ := p.rig.guard.Identify(nil)
		checkin := fmt.Sprintf(`{"version":1,"session":true,"reset":%q,"oldest":1,"snapshot":%q}`, id.Reset, hashHex(text))
		p.rig.setAnswer(func(w http.ResponseWriter, r *http.Request) bool {
			var body string
			switch r.URL.Path {
			case PhoneCheckinPath:
				body = checkin
			case PhoneSnapshotPath:
				body = text
			default:
				return false
			}
			w.Header().Set(InstanceHeader, "a-pneu")
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			io.WriteString(w, body)
			return true
		})
		return func() { p.rig.setAnswer(nil) }
	}
	returns := func(p *shellPhone) {
		p.t.Helper()
		p.value(`(document.dispatchEvent(new Event('visibilitychange')), 'ok')`)
	}
	noMail := func(p *shellPhone) {
		p.t.Helper()
		if got := p.rig.takeMail(); len(got) != 0 {
			p.t.Fatalf("the shell asked for mail: %q", got)
		}
	}

	check("the list is the server's snapshot, drawn and saved, proved by the check-in's hash, and the next launch offline draws the copy", func(t *testing.T, p *shellPhone) {
		p.rig.takeMail()
		p.open(PhoneShellPath)
		l := p.settled()
		b, doc := p.rig.snapshot()
		if !online(l) || !slices.Equal(l.Subjects, subjects(doc)) || copyNow(p).Sum != hashHex(string(b)) {
			t.Fatalf("online: %+v, the copy %+v", l, copyNow(p))
		}
		p.rig.take()
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) || !slices.Equal(l.Subjects, subjects(doc)) {
			t.Fatalf("the launch after: %+v", l)
		}
		// Proved by the hash alone: the snapshot isn't fetched again.
		p.sawNone("the snapshot fetched for a copy the hash proves", func(r seenReq) bool { return r.Target == PhoneSnapshotPath })
		p.rig.stop()
		p.open(PhoneShellPath)
		l = p.settled()
		p.rig.start()
		if !offline(l) || !slices.Equal(l.Subjects, subjects(doc)) {
			t.Fatalf("offline: %+v", l)
		}
		noMail(p)
	})

	check("a tag change moves the hash, and a return redraws the list from a new snapshot", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		before := p.settled()
		p.rig.flag(true)
		defer p.rig.flag(false)
		b, doc := p.rig.snapshot()
		returns(p)
		p.until("the flag drawn", shellState, 15*time.Second, func(v string) bool {
			var l launch
			return json.Unmarshal([]byte(v), &l) == nil && online(l) && strings.Count(strings.Join(l.Rows, " "), "flagged") == strings.Count(strings.Join(before.Rows, " "), "flagged")+1
		})
		if c := copyNow(p); c.Sum != hashHex(string(b)) {
			t.Fatalf("the copy %+v, the snapshot %s", c, hashHex(string(b)))
		}
		if l := p.launch(); !slices.Equal(l.Subjects, subjects(doc)) {
			t.Fatalf("after: %+v", l)
		}
		noMail(p)
	})

	check("a copy changed on the phone, its sum made to match, is drawn as saved and never as current, and the server's replaces it", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		b, doc := p.rig.snapshot()
		doc.Rows[0].Subject = "Changed on the phone"
		tampered, _ := json.Marshal(doc)
		putCopy(p, string(tampered), -60000)
		release := p.rig.hold(PhoneSnapshotPath)
		defer func() {
			if release != nil {
				release()
			}
		}()
		p.rig.take()
		p.open(PhoneShellPath)
		p.saw("the snapshot asked for", 10*time.Second, func(r seenReq) bool { return r.Target == PhoneSnapshotPath })
		time.Sleep(time.Second)
		if l := p.drawn(); l.Copy != "stored" || len(l.Subjects) == 0 || l.Subjects[0] != "Changed on the phone" || !strings.HasPrefix(l.Line, "Checking") {
			t.Fatalf("the changed copy: %+v", l)
		}
		release()
		release = nil
		p.until("the server's rows", shellState, 15*time.Second, func(v string) bool {
			var l launch
			return json.Unmarshal([]byte(v), &l) == nil && online(l) && slices.Equal(l.Subjects, subjects(p.snapDoc(b)))
		})
		if c := copyNow(p); c.Sum != hashHex(string(b)) {
			t.Fatalf("the copy %+v", c)
		}
		noMail(p)
	})

	check("a copy past its 7 days, or dated ahead, is erased before it is drawn", func(t *testing.T, p *shellPhone) {
		b, _ := p.rig.snapshot()
		for _, ms := range []int64{-8 * 24 * 3600 * 1000, 3600 * 1000} {
			p.open(PhoneShellPath)
			p.settled()
			putCopy(p, string(b), ms)
			before := copyNow(p)
			release := p.rig.hold(PhoneCheckinPath)
			p.open(PhoneShellPath)
			p.drawn()
			p.until("the erase", copyJS, 10*time.Second, func(v string) bool { return v == fmt.Sprintf(`{"erase":%d,"sum":""}`, before.Erase+1) })
			l := p.launch()
			release()
			if len(l.Subjects) != 0 || l.Copy != "" {
				t.Fatalf("%d ms: %+v", ms, l)
			}
		}
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) {
			t.Fatalf("the launch after: %+v", l)
		}
		noMail(p)
	})

	check("Erase takes the copy away at once, and a snapshot that answers after it isn't brought back", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		p.rig.flag(true)
		defer p.rig.flag(false)
		release := p.rig.hold(PhoneSnapshotPath)
		defer func() {
			if release != nil {
				release()
			}
		}()
		p.rig.take()
		p.open(PhoneShellPath)
		p.saw("the snapshot asked for", 10*time.Second, func(r seenReq) bool { return r.Target == PhoneSnapshotPath })
		if v := p.value(`(document.getElementById('erase').click(), [getComputedStyle(document.getElementById('ask')).display !== 'none',
  getComputedStyle(document.getElementById('erase')).display === 'none'])`); v != "[true,true]" {
			t.Fatalf("the ask: %s", v)
		}
		p.value(`(document.getElementById('erase-yes').click(), 'ok')`)
		if l := p.launch(); len(l.Subjects) != 0 || l.Line != "Nothing is saved on this phone." || l.Copy != "" {
			t.Fatalf("erased: %+v", l)
		}
		release()
		release = nil
		time.Sleep(2 * time.Second)
		if l, c := p.launch(), copyNow(p); len(l.Subjects) != 0 || c.Sum != "" || l.Line != "Nothing is saved on this phone." {
			t.Fatalf("after the late snapshot: %+v, the copy %+v", l, c)
		}
		// Nothing checks in again in this document.
		p.rig.take()
		returns(p)
		time.Sleep(time.Second)
		p.sawNone("a check-in after Erase", toCheckin)
		noMail(p)
	})

	check("a partial snapshot is drawn for its load, names the account it lacks, and is never saved", func(t *testing.T, p *shellPhone) {
		_, doc := p.rig.snapshot()
		doc.Failed = []string{"work"}
		doc.Rows = slices.DeleteFunc(doc.Rows, func(r snapRow) bool { return r.Account == "work" })
		partial, _ := json.Marshal(doc)
		undo := serveSnapshot(p, string(partial))
		defer undo()
		p.open(PhoneShellPath)
		l := p.settled()
		if l.Copy != "" || l.Line != "Not saved on this phone" || l.Note != "Couldn't read work." || !slices.Equal(l.Subjects, subjects(doc)) || copyNow(p).Sum != "" {
			t.Fatalf("partial: %+v, the copy %+v", l, copyNow(p))
		}
		noMail(p)
	})

	check("a snapshot's strings are drawn as text, and one with a javascript: url is refused whole", func(t *testing.T, p *shellPhone) {
		_, doc := p.rig.snapshot()
		evil := `<img src=x onerror="window.__pwned=1"><script>window.__pwned=2</script>`
		doc.Rows[0].Subject, doc.Rows[0].Authors, doc.Rows[0].Snip = evil, evil, evil
		hostile, _ := json.Marshal(doc)
		undo := serveSnapshot(p, string(hostile))
		p.open(PhoneShellPath)
		l := p.settled()
		if !online(l) || l.Subjects[0] != evil || p.value(`[document.querySelectorAll('#rows img, #rows script').length, typeof window.__pwned]`) != `[0,"undefined"]` {
			t.Fatalf("hostile: %+v", l)
		}
		undo()
		doc.Rows[0].Subject, doc.Rows[0].URL = "A link elsewhere", "javascript:window.__pwned=3"
		bad, _ := json.Marshal(doc)
		undo = serveSnapshot(p, string(bad))
		defer undo()
		p.open(PhoneShellPath)
		l = p.settled()
		if l.Copy != "stored" || l.Subjects[0] != evil || !strings.HasSuffix(l.Line, "couldn't check") || copyNow(p).Sum != hashHex(string(hostile)) ||
			p.value(`Array.from(document.querySelectorAll('#rows a'), (a) => a.protocol).filter((x) => x !== 'https:').length`) != "0" {
			t.Fatalf("a javascript: url: %+v", l)
		}
		undo()
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) || l.Subjects[0] == evil {
			t.Fatalf("the server's again: %+v", l)
		}
		noMail(p)
	})

	check("new rows wait for the finger to lift", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		before := p.settled()
		p.rig.flag(true)
		defer p.rig.flag(false)
		p.rig.take()
		_, err := p.d.do("touch", map[string]any{"phase": "start"})
		if err != nil {
			p.skip("the finger (the engine has no touch input)", err)
			return
		}
		returns(p)
		p.saw("the snapshot asked for", 10*time.Second, func(r seenReq) bool { return r.Target == PhoneSnapshotPath })
		time.Sleep(1500 * time.Millisecond)
		if l := p.launch(); !slices.Equal(l.Rows, before.Rows) {
			t.Fatalf("redrawn under a finger: %+v", l)
		}
		p.do("touch", map[string]any{"phase": "end"})
		p.until("the flag drawn", shellState, 10*time.Second, func(v string) bool {
			var l launch
			return json.Unmarshal([]byte(v), &l) == nil && online(l) && !slices.Equal(l.Rows, before.Rows)
		})
		noMail(p)
	})

	check("the reset mark changing retires the shell, never under a finger, and the launch after records the new mark and stays", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		if v := p.value(`navigator.serviceWorker.register('/phone/push/worker.js', { scope: '/phone/push/', updateViaCache: 'none' }).then(() => 'ok', e => String(e))`); v != `"ok"` {
			t.Fatalf("the push worker: %s", v)
		}
		p.until("the push worker active", `navigator.serviceWorker.getRegistration('/phone/push/').then(r => !!(r && r.active && !r.installing && !r.waiting))`,
			15*time.Second, func(v string) bool { return v == "true" })
		p.registered("both", pushReg, shellReg)
		p.unrelated()
		release := p.rig.hold(PhoneCheckinPath)
		defer func() {
			if release != nil {
				release()
			}
		}()
		p.rig.guard.change(func(id *PhoneID) { id.Reset = rigMarkReset })
		p.rig.take()
		p.open(PhoneShellPath)
		p.drawn()
		p.until("the copy drawn before the check-in", `document.documentElement.getAttribute('data-copy')`, 10*time.Second, func(v string) bool { return v == `"stored"` })
		p.saw("the check-in", 10*time.Second, toCheckin)
		_, err := p.d.do("touch", map[string]any{"phase": "start"})
		touch := err == nil
		if !touch {
			p.skip("the finger (the engine has no touch input)", err)
		}
		release()
		release = nil
		if touch {
			p.until("the shell's cache gone under the finger", `caches.keys().then(ks => ks.sort())`, 15*time.Second,
				func(v string) bool { return v == `["`+unrelatedCache+`"]` })
			p.until("the mark forgotten under the finger", recordedJS, 15*time.Second, func(v string) bool { return v == `"absent"` })
			time.Sleep(1500 * time.Millisecond)
			if v := p.value(`[location.pathname, document.documentElement.getAttribute('data-checkin')]`); v != fmt.Sprintf(`[%q,null]`, PhoneShellPath) || p.loads() != 1 {
				t.Fatalf("under a finger: %s, %d loads", v, p.loads())
			}
			p.do("touch", map[string]any{"phase": "end"})
		}
		p.retired("a new mark", pushReg)
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		if v := p.value(recordedJS); v != strconv.Quote(rigMarkReset) {
			t.Fatalf("the launch after recorded %s", v)
		}
		p.controlledBy(worker)
		time.Sleep(2 * time.Second)
		if k := p.kept(); k.Path != PhoneShellPath || k.Checkin != "current" || len(k.Caches) != 2 {
			t.Fatalf("the launch after: %+v", k)
		}
	})

	check("no session retires the shell, and / is the gate's", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		p.unrelated()
		p.rig.guard.change(func(id *PhoneID) { id.Session = hashHex("another phone's token") })
		defer p.rig.guard.change(func(id *PhoneID) { id.Session = hashHex(phoneToken) })
		p.open(PhoneShellPath)
		p.retired("no session", pushReg)
		if v := p.value(`document.body.textContent.includes('Continue to pneu')`); v != "true" {
			t.Fatalf("not the gate's tap page: %s", v)
		}
		p.rig.guard.change(func(id *PhoneID) { id.Session = hashHex(phoneToken) })
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		p.controlledBy(worker)
	})

	check("a shell under the oldest the server supports retires", func(t *testing.T, p *shellPhone) {
		cur := p.rig.s.currentShell()
		raw := map[string][]byte{}
		for n, f := range cur.files {
			raw[n] = f.raw
		}
		low := strings.Replace(string(raw["shell.js"]), "var SHELL_NUMBER = 1;", "var SHELL_NUMBER = 0;", 1)
		if low == string(raw["shell.js"]) || oldestShell != 1 {
			t.Fatal("no shell under the oldest to build")
		}
		raw["shell.js"] = []byte(low)
		older, err := buildShell(raw)
		if err != nil {
			t.Fatal(err)
		}
		p.unrelated()
		p.rig.s.shell.Store(older)
		defer p.rig.s.shell.Store(cur)
		p.open(PhoneShellPath)
		p.retired("a shell under the oldest", pushReg)
		p.rig.s.shell.Store(cur)
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		p.controlledBy(worker)
	})

	check("a rollback, the check-in and the worker script both gone from pneu, retires the shell", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		p.unrelated()
		var older []Route
		for _, rt := range Routes {
			if !strings.HasPrefix(rt.Pattern, PhoneShellPath) && rt.Pattern != PhoneCheckinPath {
				older = append(older, rt)
			}
		}
		p.rig.setRoutes(older)
		defer p.rig.setRoutes(Routes)
		p.rig.take()
		p.open(PhoneShellPath)
		p.retired("a rollback", pushReg)
		var probed bool
		for _, r := range p.rig.take() {
			// The page's probe, not the browser's own registration
			// traffic for the script.
			probed = probed || r.Target == PhoneShellWorkerPath && r.Worker && r.Dest != "serviceworker"
		}
		if !probed {
			t.Fatal("the worker script was never asked")
		}
		p.rig.setRoutes(Routes)
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		p.controlledBy(worker)
	})

	// What Clear-Site-Data clears on a 200 navigation, as each engine
	// does it today: localStorage, Cache Storage, the recorded mark's
	// database, registrations.
	type clearedBy struct {
		Local, Caches, Recorded string
		Regs                    []string
	}
	pairCleared := map[string]clearedBy{
		"chromium": {Local: "null", Caches: "[]", Recorded: `"no database"`},
		"webkit":   {Local: "null", Caches: "[]", Recorded: `"no database"`},
	}
	check("pairing again arms Clear-Site-Data, and the first GET / with the new session takes it", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		if v := p.value(`(localStorage.setItem('pneu-c4', 'x'), caches.open('pneu-c4').then(c => c.put('/pneu-c4', new Response('x')))).then(() => 'ok')`); v != `"ok"` {
			t.Fatalf("store: %s", v)
		}
		p.registered("both", pushReg, shellReg)
		if id, _ := p.rig.guard.Identify(nil); p.value(recordedJS) != strconv.Quote(id.Reset) {
			t.Fatalf("the recorded mark before: %s, not %q", p.value(recordedJS), id.Reset)
		}
		// The phone being paired again: the pairing form, wherever it goes.
		p.rig.guard.set(pairingPhone().id)
		defer p.rig.guard.set(rigPaired())
		p.open("/")
		if v := p.value(`!!document.querySelector('form[action="/phone/pair"]')`); v != "true" {
			t.Fatalf("not the pairing form: %s", v)
		}
		// The terminal confirms the number: the record is paired, with the
		// new session, before the phone presses Continue, and the browser
		// still carries the old cookie.
		p.rig.guard.set(rigRepaired())
		p.rig.guard.armed.Store(true)
		p.rig.take()
		p.rig.takeCleared()
		p.value(`(() => { const f = document.createElement('form'); f.method = 'POST'; f.action = '/phone/pair/continue';
  const i = document.createElement('input'); i.name = 'attempt'; i.value = 'a'; f.appendChild(i); document.body.appendChild(f); f.submit(); return 'ok'; })()`)
		p.until("the inbox after pairing", `[location.pathname, !!document.querySelector('main.list')]`, 20*time.Second, func(v string) bool { return v == `["/",true]` })
		var posted bool
		var landed *seenReq
		for _, r := range p.rig.take() {
			if r.Method == "POST" && r.Target == "/phone/pair/continue" {
				posted = true
				if !r.Cookie || r.Cookie2 {
					t.Fatalf("the press: %+v", r)
				}
			}
			if posted && landed == nil && r.Method == "GET" && r.Target == "/" {
				landed = &r
			}
		}
		if !posted || landed == nil || landed.Mode != "navigate" || !landed.Cookie2 || landed.Cookie {
			t.Fatalf("posted %v, then %+v", posted, landed)
		}
		if id := p.rig.guard.continued.Load(); id == nil || *id != rigRepaired() {
			t.Fatalf("Continue was asked as %+v", id)
		}
		if n, r := p.rig.guard.arms.Load(), p.rig.guard.refused.Load(); n != 1 || r != 0 {
			t.Fatalf("%d arms, %d refused, for the first press", n, r)
		}
		if got, want := p.rig.takeCleared(), []string{`GET / "cache", "storage"`}; !slices.Equal(got, want) {
			t.Fatalf("answered with Clear-Site-Data: %q", got)
		}
		if v := p.value(`fetch('/phone/checkin', { cache: 'no-store' }).then(r => r.json()).then(j => j.session + ' ' + j.reset)`); v != strconv.Quote("true "+rigMarkPair) {
			t.Fatalf("the session after: %s", v)
		}
		want := pairCleared[engine]
		var got clearedBy
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			got = clearedBy{Local: p.value(`localStorage.getItem('pneu-c4')`), Caches: p.value(`caches.keys()`), Recorded: p.value(recordedJS), Regs: p.registrations()}
			if slices.Equal(got.Regs, want.Regs) && got.Local == want.Local && got.Caches == want.Caches && got.Recorded == want.Recorded || time.Now().After(end) {
				break
			}
		}
		t.Logf("note: %s, after the first GET / with the new session: localStorage %s, caches %s, the recorded mark %s, registrations %v",
			engine, got.Local, got.Caches, got.Recorded, got.Regs)
		if !slices.Equal(got.Regs, want.Regs) || got.Local != want.Local || got.Caches != want.Caches || got.Recorded != want.Recorded {
			t.Fatalf("%s cleared %+v, did %+v", engine, got, want)
		}
		// The guard refuses an arm for any record but the one it holds,
		// as the daemon does: the old session's, a pairing record's.
		for _, id := range []PhoneID{rigPaired(), pairingPhone().id} {
			p.rig.guard.ArmClearSite(id)
		}
		if n, r := p.rig.guard.arms.Load(), p.rig.guard.refused.Load(); n != 1 || r != 2 {
			t.Fatalf("%d arms, %d refused, after arming the old session and a pairing", n, r)
		}
		// A second press, carrying the new session (from this page a
		// fetch: its form posts would say Origin null): nothing armed,
		// nothing cleared.
		p.rig.guard.armed.Store(true)
		p.rig.take()
		if v := p.value(`(localStorage.setItem('pneu-c4', 'y'), fetch('/phone/pair/continue', { method: 'POST', body: new URLSearchParams('attempt=a'), redirect: 'manual' })).then(r => r.type)`); v != `"opaqueredirect"` {
			t.Fatalf("the second press: %s", v)
		}
		p.saw("the second press", 5*time.Second, func(r seenReq) bool { return r.Method == "POST" && r.Target == "/phone/pair/continue" && r.Cookie2 })
		p.open("/")
		if n := p.rig.guard.arms.Load(); n != 1 {
			t.Fatalf("%d arms after a press with the session", n)
		}
		if got := p.rig.takeCleared(); len(got) != 0 {
			t.Fatalf("after a press with the session, answered with Clear-Site-Data: %q", got)
		}
		if v := p.value(`localStorage.getItem('pneu-c4')`); v != `"y"` {
			t.Fatalf("a press with the session cleared localStorage: %s", v)
		}
	})

	for _, s := range skips {
		t.Logf("skipped: %s", s)
	}
}

// webkitInNamespace runs this test again inside namespaces of its own,
// where only WebKit runs: unshare for user, network, mount and pid, as
// testdata/hostile/run.sh does. The run's output is this one's.
func webkitInNamespace(t *testing.T) {
	for _, bin := range []string{"unshare", "ip", "broadwayd", "python3"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	probe := exec.Command("python3", "-I", "-c", "import gi; gi.require_version('Gtk', '3.0'); gi.require_version('WebKit2', '4.1'); gi.require_version('Soup', '3.0'); from gi.repository import WebKit2, Soup")
	if probe.Run() != nil {
		t.Skip("WebKitGTK 4.1 with Python GObject bindings not found")
	}
	ns := []string{"--user", "--map-root-user", "--net", "--mount", "--pid", "--fork", "--mount-proc"}
	if exec.Command("unshare", append(ns, "true")...).Run() != nil {
		t.Skip("unprivileged namespaces unavailable")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("unshare", append(ns, self, "-test.run", "^TestShellWorkerBrowser$", "-test.count", "1", "-test.v", "-test.timeout", "10m")...)
	cmd.Env = append(os.Environ(), "PNEU_SHELL_BROWSER=webkit", shellNSEnv+"=1")
	out, err := cmd.CombinedOutput()
	t.Logf("inside the namespaces:\n%s", out)
	if err != nil {
		t.Fatalf("the WebKit run: %v", err)
	}
	if !strings.Contains(string(out), "--- PASS: TestShellWorkerBrowser") {
		t.Fatal("the WebKit run didn't pass")
	}
}

// insideNamespace is the WebKit run: loopback up, the host's resolvers
// hidden as run.sh hides them, a private broadwayd, then the checks.
func insideNamespace(t *testing.T) {
	if os.Getuid() != 0 {
		t.Fatal("not inside the namespaces")
	}
	if out, err := exec.Command("ip", "link", "set", "lo", "up").CombinedOutput(); err != nil {
		t.Fatalf("lo: %v %s", err, out)
	}
	for _, d := range []string{"/run/systemd/resolve", "/run/avahi-daemon", "/run/nscd", "/run/dbus"} {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			if err := syscall.Mount("tmpfs", d, "tmpfs", 0, ""); err != nil {
				t.Fatalf("hide %s: %v", d, err)
			}
		}
	}
	tmp := t.TempDir()
	run := filepath.Join(tmp, "run")
	home := filepath.Join(tmp, "home")
	for _, d := range []string{run, home} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	blog := &lockedWriter{w: &strings.Builder{}}
	broadway := exec.Command("broadwayd", "--port", "18085", "--address", "127.0.0.1", ":5")
	broadway.Env = []string{"XDG_RUNTIME_DIR=" + run, "PATH=/usr/bin:/bin"}
	broadway.Stdout, broadway.Stderr = blog, blog
	if err := broadway.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { broadway.Process.Kill(); broadway.Wait() }()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		blog.mu.Lock()
		up := strings.Contains(blog.w.(*strings.Builder).String(), "Listening on")
		blog.mu.Unlock()
		if up {
			break
		}
	}
	shellChecks(t, "webkit", func(origin, _ string) (shellDriver, error) {
		cmd := exec.Command("python3", "-I", "../../scripts/shellworker.py", origin, phoneToken, filepath.Join(home, "webkit"))
		cmd.Env = []string{"HOME=" + home, "XDG_RUNTIME_DIR=" + run, "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
			"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_DATA_HOME=" + filepath.Join(home, ".local/share"),
			"PATH=/usr/bin:/bin", "LANG=C.UTF-8", "GDK_BACKEND=broadway", "BROADWAY_DISPLAY=:5", "NO_AT_BRIDGE=1"}
		return startLineDriver(t, cmd)
	})
}
