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
				shellChecks(t, func(origin, spki string) (shellDriver, error) { return startChromium(t, bin, origin, spki) })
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

// seenReq is one request the server saw.
type seenReq struct {
	Method, Target, Mode, Dest, Body, Probe string
	Worker                                  bool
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
}

func newShellRig(t *testing.T) *shellRig {
	s, _ := whyFixture(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	rig := &shellRig{t: t, s: s, addr: addr, origin: "https://" + addr}
	phone := s.PhoneHandler(previewPhone{pairedPhone(), addr, &previewNotify{}})
	rig.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		rig.mu.Lock()
		rig.seen = append(rig.seen, seenReq{Method: r.Method, Target: r.RequestURI, Mode: r.Header.Get("Sec-Fetch-Mode"), Dest: r.Header.Get("Sec-Fetch-Dest"),
			Body: string(body), Probe: r.Header.Get("X-Pneu-Probe"), Worker: hasWorkerHeader(r)})
		rig.mu.Unlock()
		phone.ServeHTTP(w, r)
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
// whether it showed itself, and the files it links.
const shellState = `(() => {
  const css = document.querySelector('link[rel=stylesheet]'), js = document.querySelector('script[src]');
  const line = document.getElementById('launch'), main = document.querySelector('main');
  return { path: location.pathname, line: line ? line.textContent : null, shown: !!main && !main.hidden,
    css: css ? css.getAttribute('href') : null, js: js ? js.getAttribute('src') : null, title: document.title,
    controlled: !!(navigator.serviceWorker && navigator.serviceWorker.controller) };
})()`

type launch struct {
	Path, Line, CSS, JS, Title string
	Shown, Controlled          bool
}

func (p *shellPhone) launch() launch {
	p.t.Helper()
	var l launch
	if err := json.Unmarshal([]byte(p.until("the page", shellState, 10*time.Second, func(string) bool { return true })), &l); err != nil {
		p.t.Fatal(err)
	}
	return l
}

// settled is the launch once its line is drawn.
func (p *shellPhone) settled() launch {
	p.t.Helper()
	p.until("the shell's line", shellState, 10*time.Second, func(v string) bool { return strings.Contains(v, "Nothing is saved") })
	return p.launch()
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

// policed waits for the page at / to have finished its worker check:
// notify.js asks for the notifications' state only once its strays are
// unregistered.
func (p *shellPhone) policed() {
	p.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		for _, r := range p.rig.take() {
			if r.Method == "GET" && r.Target == "/phone/notify/state" {
				return
			}
		}
	}
	p.t.Fatal("the page at / never asked for the notifications' state")
}

// shellChecks runs every check against one engine.
func shellChecks(t *testing.T, start func(origin, spki string) (shellDriver, error)) {
	rig := newShellRig(t)
	d, err := start(rig.origin, rig.spki())
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	v1 := rig.s.currentShell()
	v2 := later(t, v1, "shell.css", "\n/* a later build */\n")
	p := &shellPhone{t: t, d: d, rig: rig}
	shellURLs := func(sh *shellSet) (string, string) {
		return shellAssetURL(sh.files["shell.css"], "shell.css"), shellAssetURL(sh.files["shell.js"], "shell.js")
	}
	css1, js1 := shellURLs(v1)
	css2, _ := shellURLs(v2)
	worker := rig.origin + PhoneShellWorkerPath
	shellReg := rig.origin + PhoneShellPath + " " + worker
	var touch bool

	check := func(name string, f func(t *testing.T, p *shellPhone)) {
		if !t.Run(name, func(t *testing.T) { f(t, &shellPhone{t: t, d: d, rig: rig}) }) {
			t.FailNow()
		}
	}
	p.do("standalone", map[string]any{"on": true})

	check("the worker installs and controls the next load", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		if l := p.settled(); l.Controlled || !strings.HasPrefix(l.Line, "This launch came from the server.") || !l.Shown || l.CSS != css1 || l.JS != js1 {
			t.Fatalf("first launch %+v", l)
		}
		p.until("the worker in control", `navigator.serviceWorker.controller && navigator.serviceWorker.controller.scriptURL`, 20*time.Second,
			func(v string) bool { return v == strconv.Quote(worker) })
		if got := p.registrations(); !slices.Equal(got, []string{shellReg}) {
			t.Fatalf("registrations %v", got)
		}
		p.rig.take()
		p.open(PhoneShellPath)
		l := p.settled()
		if !l.Controlled || !strings.HasPrefix(l.Line, "This launch came from the phone.") || l.CSS != css1 || l.JS != js1 {
			t.Fatalf("second launch %+v", l)
		}
		if got, ok := p.fromWorker(); ok && !slices.Equal(got, []string{rig.origin + PhoneShellPath, rig.origin + css1, rig.origin + js1}) {
			t.Fatalf("the worker answered %v", got)
		}
		for _, r := range p.rig.take() {
			if r.Target == PhoneShellPath || r.Target == js1 || r.Target == css1 {
				p.t.Logf("note: the server saw %s %s (mode %s) on a controlled launch", r.Method, r.Target, r.Mode)
			}
		}
	})

	check("with the server stopped, the shell still launches from the phone", func(t *testing.T, p *shellPhone) {
		p.rig.stop()
		defer p.rig.start()
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || !l.Shown || !strings.HasPrefix(l.Line, "This launch came from the phone.") || l.CSS != css1 || l.JS != js1 {
			t.Fatalf("offline launch %+v", l)
		}
	})

	check("a cache entry replaced with other bytes is never served", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		p.settled()
		// Script in the origin writes the cache: other bytes at a URL the
		// worker answers.
		tamper := func(url, body, ctype string) {
			js := fmt.Sprintf(`caches.keys().then(ks => ks.filter(k => k.startsWith('pneu-shell-'))).then(ks => ks.length !== 1 ? 'caches ' + ks :
  caches.open(ks[0]).then(c => c.put(%q, new Response(%q, { headers: { 'Content-Type': %q } }))).then(() => 'ok'))`, url, body, ctype)
			if v := p.value(js); v != `"ok"` {
				t.Fatalf("tamper %s: %s", url, v)
			}
		}
		tamper(rig.origin+js1, "document.title = 'tampered';", "text/javascript")
		p.rig.take()
		p.open(PhoneShellPath)
		if l := p.settled(); l.Title == "tampered" || !l.Shown || !l.Controlled || l.JS != js1 {
			t.Fatalf("the script, the server up: %+v", l)
		}
		var targets []string
		for _, r := range p.rig.take() {
			targets = append(targets, r.Target)
		}
		if !slices.Contains(targets, js1) {
			t.Fatalf("the script wasn't fetched from the server: %v", targets)
		}
		// The server down: the document from the phone, the script an
		// error, so the shell never shows itself.
		p.rig.stop()
		p.open(PhoneShellPath)
		time.Sleep(time.Second)
		l := p.launch()
		p.rig.start()
		if l.Title == "tampered" || l.Shown || l.Line != "" || !l.Controlled || l.JS != js1 {
			t.Fatalf("the script, the server down: %+v", l)
		}
		// The document: from the server, as the request was.
		tamper(rig.origin+PhoneShellPath, "<!doctype html><title>tampered</title>", "text/html")
		p.rig.take()
		p.open(PhoneShellPath)
		if l := p.settled(); l.Title == "tampered" || !l.Shown || l.JS != js1 {
			t.Fatalf("the document, the server up: %+v", l)
		}
		var nav bool
		for _, r := range p.rig.take() {
			nav = nav || r.Target == PhoneShellPath && r.Mode == "navigate"
		}
		if !nav {
			t.Fatal("the document wasn't fetched from the server")
		}
	})

	check("requests the shell makes elsewhere, and a navigation to /, reach the server untouched", func(t *testing.T, p *shellPhone) {
		// Put back what the last check took: a cache of this version
		// with its own bytes (the worker installs it again on a new
		// version; here the page's own fetches through the worker do).
		p.open(PhoneShellPath)
		p.settled()
		restore := fmt.Sprintf(`caches.keys().then(ks => caches.open(ks.find(k => k.startsWith('pneu-shell-')))).then(c =>
  Promise.all([%q, %q].map(u => fetch(u).then(r => r.arrayBuffer()).then(b => c.put(u, new Response(b)))))).then(() => 'ok')`,
			rig.origin+js1, rig.origin+PhoneShellPath)
		if v := p.value(restore); v != `"ok"` {
			t.Fatalf("restore: %s", v)
		}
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

	check("a page at / leaves the shell's registration in place", func(t *testing.T, p *shellPhone) {
		p.rig.take()
		p.open("/")
		p.policed()
		if got := p.registrations(); !slices.Equal(got, []string{shellReg}) {
			t.Fatalf("registrations after /: %v", got)
		}
	})

	stray := `navigator.serviceWorker.register('/phone/app/worker.js', { scope: '/phone/app/x/' }).then(() => 'ok', e => String(e))`
	strayReg := rig.origin + "/phone/app/x/ " + worker
	check("a third registration made by hand is removed by the shell and by a page at /", func(t *testing.T, p *shellPhone) {
		for _, where := range []string{PhoneShellPath, "/"} {
			p.open(PhoneShellPath)
			p.settled()
			if v := p.value(stray); v != `"ok"` {
				t.Fatalf("register by hand: %s", v)
			}
			p.until("the third registration", registrations, 10*time.Second, func(v string) bool { return strings.Contains(v, strayReg) })
			p.rig.take()
			p.open(where)
			if where == "/" {
				p.policed()
			}
			p.until("the third registration removed from "+where, registrations, 10*time.Second, func(v string) bool {
				return v == `[`+strconv.Quote(shellReg)+`]`
			})
		}
	})

	check("a new version takes over and the page reloads once, not under a finger", func(t *testing.T, p *shellPhone) {
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || l.CSS != css1 {
			t.Fatalf("before: %+v", l)
		}
		time.Sleep(2500 * time.Millisecond) // past the browser's own update check
		if v := p.value(`(window.__changed = false, navigator.serviceWorker.addEventListener('controllerchange', () => { window.__changed = true; }), 'ok')`); v != `"ok"` {
			t.Fatal(v)
		}
		_, err := p.d.do("touch", map[string]any{"phase": "start"})
		touch = err == nil
		if !touch {
			p.t.Logf("skipped: the finger (%v)", err)
		}
		p.rig.s.shell.Store(v2)
		p.value(`navigator.serviceWorker.getRegistration('/phone/app/').then(r => r.update()).then(() => 'ok', e => String(e))`)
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
		p.until("the reload", `document.querySelector('link[rel=stylesheet]').getAttribute('href')`, 20*time.Second,
			func(v string) bool { return v == strconv.Quote(css2) })
		l := p.settled()
		time.Sleep(3 * time.Second)
		if n := p.loads(); n != 2 || !l.Controlled || l.CSS != css2 {
			t.Fatalf("after: %d loads (the launch and one reload), %+v", n, l)
		}
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || l.CSS != css2 || !strings.HasPrefix(l.Line, "This launch came from the phone.") {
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
		p.rig.take()
		for range 2 {
			p.open(PhoneShellPath)
			if l := p.settled(); !l.Controlled || l.CSS != css2 {
				t.Fatalf("launch: %+v", l)
			}
			p.value(`navigator.serviceWorker.getRegistration('/phone/app/').then(r => r.update()).then(() => 'ok', e => String(e))`)
			p.until("the install over", `navigator.serviceWorker.getRegistration('/phone/app/').then(r => !r.installing && !r.waiting)`, 20*time.Second,
				func(v string) bool { return v == "true" })
		}
		var asked bool
		for _, r := range p.rig.take() {
			asked = asked || r.Target == js3
		}
		if !asked {
			t.Fatal("the bad version's file was never asked for")
		}
		if n := p.loads(); n != 1 {
			t.Fatalf("%d loads", n)
		}
		if got := p.registrations(); !slices.Equal(got, []string{shellReg}) {
			t.Fatalf("registrations %v", got)
		}
		p.rig.stop()
		defer p.rig.start()
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || l.CSS != css2 || !l.Shown {
			t.Fatalf("offline: %+v", l)
		}
	})

	check("without navigator.standalone, or from another origin, the shell goes to /", func(t *testing.T, p *shellPhone) {
		p.rig.s.shell.Store(v2)
		p.do("standalone", map[string]any{"on": false})
		p.open(PhoneShellPath)
		p.until("off to /", `[location.pathname, location.search]`, 10*time.Second, func(v string) bool { return v == `["/",""]` })
		if v := p.value(`'phone' in document.body.dataset`); v != "true" {
			t.Fatalf("/ isn't the phone's page: %s", v)
		}
		p.do("standalone", map[string]any{"on": true})
		// A link on another origin (another port: same-site, which the
		// server would refuse; the worker answers it, and the shell
		// leaves).
		elsewhere := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><title>elsewhere</title><a id="go" href="%s%s">go</a>`, p.rig.origin, PhoneShellPath)
		}))
		elsewhere.EnableHTTP2 = true
		elsewhere.StartTLS()
		defer elsewhere.Close()
		p.do("navigate", map[string]any{"url": elsewhere.URL + "/"})
		p.value(`(document.getElementById('go').click(), 'ok')`)
		p.until("from elsewhere to /", `[location.origin, location.pathname, document.referrer]`, 10*time.Second, func(v string) bool {
			return v == fmt.Sprintf(`[%q,"/",""]`, p.rig.origin)
		})
	})
	if !touch {
		t.Log("skipped: the finger part of the new version's check (the engine has no touch input)")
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
	shellChecks(t, func(origin, _ string) (shellDriver, error) {
		cmd := exec.Command("python3", "-I", "../../scripts/shellworker.py", origin, phoneToken)
		cmd.Env = []string{"HOME=" + home, "XDG_RUNTIME_DIR=" + run, "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
			"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_DATA_HOME=" + filepath.Join(home, ".local/share"),
			"PATH=/usr/bin:/bin", "LANG=C.UTF-8", "GDK_BACKEND=broadway", "BROADWAY_DISPLAY=:5", "NO_AT_BRIDGE=1"}
		return startLineDriver(t, cmd)
	})
}
