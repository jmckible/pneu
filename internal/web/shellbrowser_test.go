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
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/testslot"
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
// listener. The engines run beside each other, each on a rig, a server and
// a fixture of its own. Within one, each check is a subtest, in order: each leaves the worker and
// its registrations as the next one needs them, and each that depends on
// the copy's store seeds the store itself. The test decides every step;
// the drivers (scripts/shellworker.mjs, scripts/shellworker.py) only do
// what each step says.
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
	t.Parallel()
	for _, engine := range strings.Split(engines, ",") {
		t.Run(engine, func(t *testing.T) {
			t.Parallel()
			switch engine {
			case "chromium":
				bin, err := exec.LookPath(cmp.Or(os.Getenv("CHROMIUM"), "chromium"))
				if err != nil {
					t.Skip("chromium not installed")
				}
				if _, err := exec.LookPath("node"); err != nil {
					t.Skip("node not installed")
				}
				testslot.Browser(t, 1)
				shellChecks(t, "chromium", func(origin, spki string) (shellDriver, error) { return startChromium(t, bin, origin, spki) })
			case "webkit":
				webkitInNamespace(t)
			default:
				t.Fatalf("PNEU_SHELL_BROWSER: no engine %q (chromium, webkit)", engine)
			}
		})
	}
}

// signinShown is the gate's signin page as the Home Screen app draws it:
// the tab's words hidden, the in-app block shown, its code field drawn.
const signinShown = `[!!document.querySelector('.in-browser') && document.querySelector('.in-browser').hidden,
  !!document.querySelector('.in-app') && !document.querySelector('.in-app').hidden,
  !!document.querySelector('.in-app form[action="/phone/pair"] #code') && document.querySelector('#code').getClientRects().length > 0]`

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
	t    *testing.T
	cmd  *exec.Cmd
	in   *os.File
	from *os.File // its stdout, which out reads
	out  *bufio.Scanner
	id   int
	logs *strings.Builder
	// answers bounds a request and its answer, quits the driver's own end.
	answers, quits time.Duration
	closing        sync.Once
}

func startLineDriver(t *testing.T, cmd *exec.Cmd) (*lineDriver, error) {
	d, err := newLineDriver(t, cmd)
	if err != nil {
		return nil, err
	}
	var m struct {
		Ready bool
		Error string
	}
	line, err := d.line(time.Now().Add(d.answers))
	if err == nil && (json.Unmarshal(line, &m) != nil || !m.Ready) {
		err = fmt.Errorf("the driver: %s %s", line, m.Error)
	}
	if err != nil {
		d.close()
		return nil, fmt.Errorf("the driver was never ready: %w\n%s", err, d.logs)
	}
	return d, nil
}

func newLineDriver(t *testing.T, cmd *exec.Cmd) (*lineDriver, error) {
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
	// Wait's bound on whatever has its stderr still, once it has ended.
	cmd.WaitDelay = patience
	// A group of its own, the browser it starts in it: close.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Pipes, which take a deadline.
	d := &lineDriver{t: t, cmd: cmd, in: in.(*os.File), from: out.(*os.File), out: bufio.NewScanner(out), logs: logs,
		answers: patience + patience/2, quits: patience}
	d.out.Buffer(make([]byte, 1<<20), 1<<20)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// Whatever the test does next, a Fatal before its own close included.
	t.Cleanup(d.close)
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

// line is the driver's next line, come by end. Once one hasn't, none does.
func (d *lineDriver) line(end time.Time) ([]byte, error) {
	if err := d.from.SetReadDeadline(end); err != nil {
		return nil, err // unbounded, so not begun
	}
	ok := d.out.Scan()
	switch err := d.out.Err(); {
	case errors.Is(err, os.ErrDeadlineExceeded):
		return nil, errors.New("no answer")
	case err != nil:
		return nil, err
	case !ok:
		return nil, errors.New("the driver ended")
	}
	return d.out.Bytes(), nil
}

func (d *lineDriver) do(op string, args map[string]any) (json.RawMessage, error) {
	d.id++
	req := map[string]any{"id": d.id, "op": op}
	maps.Copy(req, args)
	b, _ := json.Marshal(req)
	// One end for both: a driver that has stopped reads nothing, and a
	// request larger than the pipe waits for it as an answer does.
	end := time.Now().Add(d.answers)
	if err := d.in.SetWriteDeadline(end); err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if _, err := d.in.Write(append(b, '\n')); err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	line, err := d.line(end)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	var ans struct {
		ID    int
		OK    bool
		Value json.RawMessage
		Error string
	}
	if err := json.Unmarshal(line, &ans); err != nil {
		return nil, err
	}
	if ans.ID != d.id {
		return nil, fmt.Errorf("%s: answer %d to request %d", op, ans.ID, d.id)
	}
	if !ans.OK {
		return nil, fmt.Errorf("%s: %s", op, ans.Error)
	}
	return ans.Value, nil
}

// close ends the driver and all it started. Its own shutdown ends its
// browser, but one that is stuck never gets there, and one that died never
// did: so its group is killed whichever way it went. Only the first call
// does anything.
func (d *lineDriver) close() { d.closing.Do(d.end) }

func (d *lineDriver) end() {
	d.do("quit", nil)
	d.in.Close()
	pid := d.cmd.Process.Pid
	exited := make(chan struct{})
	var err error
	go func() { err = waitUnreaped(pid); close(exited) }()
	select {
	case <-exited:
		if err != nil { // so not known to be a zombie: Kill has a handle
			d.cmd.Process.Kill()
			d.cmd.Wait()
			return
		}
	case <-time.After(d.quits):
	}
	// The group is the driver's own: Start made it (Setpgid) and gave a
	// child's pid, never 0 or 1, and until the one Wait, below, that pid is
	// the driver's, a zombie's if it has ended, so no other group can have it.
	killed := syscall.Kill(-pid, syscall.SIGKILL)
	select {
	case <-exited:
	case <-time.After(patience):
		d.t.Errorf("the driver, process %d, is there still (its group's kill: %v)", pid, killed)
		return
	}
	// The driver has ended, so all Wait can wait for is its stderr; after a
	// kill its error is the kill's, and doesn't say that it gave up.
	ended := time.Now()
	d.cmd.Wait()
	if time.Since(ended) >= d.cmd.WaitDelay {
		d.t.Error("something the driver started, out of its group, held its stderr past its end")
	}
}

// waitUnreaped waits for this process's child pid to exit, and leaves it a
// zombie: cmd.Wait reaps, and the pid may be another's from then on.
func waitUnreaped(pid int) error {
	const pPID = 1      // P_PID, which syscall doesn't name
	var info [16]uint64 // a siginfo_t, unread
	for {
		_, _, e := syscall.Syscall6(syscall.SYS_WAITID, pPID, uintptr(pid), uintptr(unsafe.Pointer(&info)), syscall.WEXITED|syscall.WNOWAIT, 0, 0)
		if e == 0 {
			return nil
		}
		if e != syscall.EINTR {
			return os.NewSyscallError("waitid", e)
		}
	}
}

// startChromium runs scripts/shellworker.mjs on a profile of its own,
// paired as the phone.
func startChromium(t *testing.T, bin, origin, spki string) (shellDriver, error) {
	return chromiumDriver(t, bin, origin, phoneToken, spki)
}

// chromiumDriver is startChromium with the phone's cookie given: "" is the
// desk.
func chromiumDriver(t *testing.T, bin, origin, cookie, spki string) (shellDriver, error) {
	cmd := exec.Command("node", "../../scripts/shellworker.mjs", origin, cookie, spki)
	// Not t.TempDir, whose removal fails the test: Chromium's children can
	// still be writing to the profile when it has exited.
	profile, err := os.MkdirTemp("", "pneu-chromium-")
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() {
		for range 50 {
			if os.RemoveAll(profile) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Logf("the browser's profile is left at %s", profile)
	})
	cmd.Env = append(os.Environ(), "PROFILE="+profile, "CHROMIUM="+bin)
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
	rigHandoff   = "c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4"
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
// answers ContinueSet with rigHandoff only to a request identified as
// rigRepaired, as the daemon's does once the terminal has confirmed the
// number; that handoff is live, and exchanges for rigToken2, until a
// request carries rigToken2's session. Its ArmClearSite arms only the
// record it holds now, with that record's session, and that session
// once, as the daemon's does, and counts what it refuses.
type rigPhone struct {
	previewPhone
	once      string // the session ArmClearSite last armed, under mu
	armed     atomic.Bool
	handing   atomic.Bool             // rigHandoff is live
	handed    atomic.Int32            // exchanges
	continued atomic.Pointer[PhoneID] // the id the latest Continue was asked as
	refused   atomic.Int32
}

func (g *rigPhone) Continue(id PhoneID, attempt string) PairContinue {
	g.continued.Store(&id)
	if want := rigRepaired(); !id.Paired || id.Name != want.Name || id.Session != want.Session || !g.armed.CompareAndSwap(true, false) {
		return PairContinue{Outcome: ContinueGone}
	}
	g.handing.Store(true)
	return PairContinue{Outcome: ContinueSet, Handoff: rigHandoff}
}

func (g *rigPhone) Handoff(id PhoneID, token string, exchange bool) PairHandoff {
	if want := rigRepaired(); !g.handing.Load() || token != rigHandoff || !id.Paired || id.Name != want.Name || id.Session != want.Session {
		return PairHandoff{Outcome: HandoffGone}
	}
	if !exchange {
		return PairHandoff{Outcome: HandoffLive}
	}
	g.handed.Add(1)
	return PairHandoff{Outcome: HandoffSet, Token: rigToken2}
}

func (g *rigPhone) SessionSeen(id PhoneID) {
	if id.Session == hashHex(rigToken2) {
		g.handing.Store(false)
	}
}

func (g *rigPhone) ArmClearSite(id PhoneID) {
	g.mu.Lock()
	cur := g.id
	ok := id.Paired && cur.Paired && id.Name == cur.Name && id.Session == cur.Session && id.Session != g.once
	if ok {
		g.once = id.Session
	}
	g.mu.Unlock()
	if !ok {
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
	sync   *fakeSyncer // the server's, whose first pulls a check can begin
	t      *testing.T
	s      *Server
	h      http.Handler
	addr   string
	origin string
	mu     sync.Mutex
	srv    *httptest.Server
	ln     *net.TCPListener // srv's, under its TLS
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
	// waiting counts, by path, the requests held now: one the browser gave
	// up is out of it.
	waiting map[string]int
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
	syncer := &fakeSyncer{pushes: map[string]int{}}
	s.Syncer = syncer
	addr := holdPort(t)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	rig := &shellRig{t: t, s: s, sync: syncer, addr: addr, origin: "https://" + addr, holds: map[string]chan struct{}{}, waiting: map[string]int{}}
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
		if hold != nil {
			rig.waiting[r.URL.Path]++
		}
		rig.mu.Unlock()
		if hold != nil {
			gone := false
			select {
			case <-hold:
			case <-r.Context().Done():
				gone = true
			}
			rig.mu.Lock()
			rig.waiting[r.URL.Path]--
			rig.mu.Unlock()
			if gone {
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

// holdPort is a loopback address that is this test's until it ends: a
// socket bound to it that never listens. SO_REUSEADDR, which net.Listen
// sets too, lets the two share the port while this one doesn't listen. So
// the rig's listener comes and goes on it, a connection made meanwhile is
// refused as a stopped server's is, and the kernel gives the port to no
// one else who asks for any.
func holdPort(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(sa.(*syscall.SockaddrInet4).Port))
}

func (rig *shellRig) serve(ln net.Listener) {
	srv := httptest.NewUnstartedServer(rig.h)
	srv.Listener.Close()
	srv.Listener = ln
	srv.EnableHTTP2 = true
	srv.StartTLS()
	rig.mu.Lock()
	rig.srv, rig.ln = srv, ln.(*net.TCPListener)
	rig.mu.Unlock()
}

// stop closes the listener and every connection: the server is gone.
func (rig *shellRig) stop() {
	rig.mu.Lock()
	srv, ln := rig.srv, rig.ln
	rig.srv, rig.ln = nil, nil
	rig.mu.Unlock()
	if srv != nil {
		// Closed alone, the listener would go on taking connections, and
		// hold the port, for as long as a child another test is forking
		// has a copy of it.
		if c, err := ln.SyscallConn(); err == nil {
			c.Control(func(fd uintptr) { syscall.Shutdown(int(fd), syscall.SHUT_RDWR) })
		}
		srv.CloseClientConnections()
		srv.Close()
	}
}

// start serves again on the same port.
func (rig *shellRig) start() {
	ln, err := net.Listen("tcp", rig.addr)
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

// held is how many requests for path are being held now.
func (rig *shellRig) held(path string) int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.waiting[path]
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

// stagesJS notes, in the tab, when each stage of a new version's takeover
// came: each document, and on the shell's the new worker's states, the
// controller's change and the document's end. Its value is "" until the
// page is at /, then the notes: [what, ms since the epoch] each.
const stagesJS = `(() => {
  const key = 'test-stages', all = () => JSON.parse(sessionStorage.getItem(key) || '[]');
  const note = (what, at) => sessionStorage.setItem(key, JSON.stringify(all().concat([[what, at || Date.now()]])));
  const shell = location.pathname === '/phone/app/';
  if (!window.__stages) {
    window.__stages = true;
    note('a document at ' + location.pathname, performance.timeOrigin);
    if (shell) {
      addEventListener('pagehide', () => note('that document left'));
      navigator.serviceWorker.addEventListener('controllerchange', () => note('the controller changed'));
      navigator.serviceWorker.getRegistration('/phone/app/').then((r) => {
        const follow = (w) => {
          if (!w) return;
          note('a new worker ' + w.state);
          w.addEventListener('statechange', () => note('the new worker ' + w.state));
        };
        if (!r) return;
        follow(r.installing || r.waiting);
        r.addEventListener('updatefound', () => follow(r.installing));
      });
    }
  }
  return shell ? '' : sessionStorage.getItem(key);
})()`

// stages waits for the page opened at from to come to /, and logs each
// stage on the way with its time since then.
func (p *shellPhone) stages(what string, from time.Time) {
	p.t.Helper()
	said := func(text string) bool {
		var notes [][2]any
		if json.Unmarshal([]byte(text), &notes) != nil {
			return false
		}
		for _, n := range notes {
			at, _ := n[1].(float64)
			p.t.Logf("%s: %6.2fs %v", what, (at-float64(from.UnixMilli()))/1000, n[0])
		}
		return true
	}
	// A page that never came to / says how far it got: the stages are the
	// only word of which side kept it, the shell or the engine's handoff.
	arrived := false
	defer func() {
		var text string
		if !arrived && p.eval(`sessionStorage.getItem('test-stages') || '[]'`, &text) == nil {
			said(text)
		}
	}()
	v := p.until(what+": the page at /", stagesJS, takeover, func(v string) bool { return v != `""` })
	arrived = true
	var text string
	if json.Unmarshal([]byte(v), &text) != nil || !said(text) {
		p.t.Fatalf("%s: the stages: %s", what, v)
	}
	p.value(`sessionStorage.removeItem('test-stages')`)
}

// takeover bounds a wait for a new version to take the page. Some of the
// time Chromium's new worker waits 30 to 54 seconds between installed and
// activating (stages logs it); every other stage is within two. It comes
// of the page and the old worker both calling update() on one launch: with
// either alone it was never seen (docs/phone-local.md, "Known and
// accepted (3a)").
// WebKit doesn't do it, so both calls stay.
const takeover = 75 * time.Second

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

// shellMS is a duration the shell's own script sets, in ms.
func shellMS(t *testing.T, sh *shellSet, file, name string) time.Duration {
	t.Helper()
	m := regexp.MustCompile(`(?m)^ +var (?:[A-Z_]+ = [0-9]+, )*` + name + ` = ([0-9]+)[,;]`).FindSubmatch(sh.files[file].raw)
	if m == nil {
		t.Fatalf("%s sets no %s", file, name)
	}
	ms, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return time.Duration(ms) * time.Millisecond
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

// still returns once this document is past whatever it was about to do, so
// that a check that nothing happened can look: any timer it had due within
// d has fired (one of d set now fires after them, however slow the
// machine), and two frames have been drawn, each with the tasks behind it
// (the shell's first check-in is one, shell.js afterFrame). It fails if the
// document has gone.
func (p *shellPhone) still(d time.Duration) {
	p.t.Helper()
	p.value(fmt.Sprintf(`(async () => {
  const task = (ms) => new Promise((r) => setTimeout(r, ms));
  await task(%d);
  for (let i = 0; i < 2; i++) { await new Promise((r) => requestAnimationFrame(r)); await task(0); }
})()`, d.Milliseconds()))
}

// probePath is what past asks for.
const probePath = "/phone/notify/state"

// past is still, and then a request the page makes answered: it can still
// ask, and the server answer. That says nothing of when a request the page
// sent before reaches the rig: whether the shell asked for something is
// asked's to say.
func (p *shellPhone) past(d time.Duration) {
	p.t.Helper()
	p.still(d)
	if v := p.value(`fetch('` + probePath + `', { cache: 'no-store', headers: { 'X-Pneu-Probe': 'past' } }).then(() => 'answered', (e) => String(e))`); v != `"answered"` {
		p.t.Fatalf("the page's own request: %s", v)
	}
}

// idle is past, and then the shell's store and digest work over with all
// that followed from it at once: a refresh reads the store, and digests
// what it holds, before its check-in goes out, so one begun before idle has
// asked by its end.
func (p *shellPhone) idle(d time.Duration) {
	p.t.Helper()
	p.past(d)
	p.until("the store and the digest at rest", `window.__work()`, patience, func(v string) bool { return v == "0" })
}

// askedReq is one fetch the shell's page made, as scripts/swcalls.js
// records it at the call. Out: not answered yet; Over: made while another
// for the same path was. Bytes and Whole are what the page has read of a
// snapshot.
type askedReq struct {
	Path             string
	Out, Over, Whole bool
	Status, Bytes    int
}

// asked is every fetch this document has made, or those for the paths
// given, in order.
func (p *shellPhone) asked(paths ...string) []askedReq {
	p.t.Helper()
	var all []askedReq
	if err := p.eval(`window.__asked`, &all); err != nil {
		p.t.Fatal(err)
	}
	if len(paths) == 0 {
		return all
	}
	return slices.DeleteFunc(all, func(r askedReq) bool { return !slices.Contains(paths, r.Path) })
}

// noteTaking has the page note, in order, when a new controller takes it
// ("taken"), a finger lifts ("lifted") and it begins to leave ("left"),
// each as it happens and where the next document finds it: a navigation
// is seen from its beginning, not when its load is over.
func (p *shellPhone) noteTaking() {
	p.t.Helper()
	p.value(`(() => {
  const key = 'test-taking', note = (what) => sessionStorage.setItem(key, JSON.stringify(JSON.parse(sessionStorage.getItem(key)).concat(what)));
  sessionStorage.setItem(key, '[]');
  let left = false;
  const leave = () => { if (!left) { left = true; note('left'); } };
  if (window.navigation) navigation.addEventListener('navigate', (e) => { if (!e.destination.sameDocument) leave(); });
  addEventListener('beforeunload', leave);
  addEventListener('touchend', () => note('lifted'), { capture: true, passive: true });
  navigator.serviceWorker.addEventListener('controllerchange', () => note('taken'));
  return 'ok';
})()`)
}

const takingJS = `JSON.parse(sessionStorage.getItem('test-taking') || '[]')`

// taken waits for a new controller to have taken the page, which hasn't
// begun to leave, then or once it is past what it was about to do.
func (p *shellPhone) taken(what string) {
	p.t.Helper()
	p.until("a new controller", takingJS, takeover, func(v string) bool { return v != "[]" })
	if v := p.value(takingJS); v != `["taken"]` {
		p.t.Fatalf("%s: %s", what, v)
	}
	p.past(0)
	if v, n := p.value(takingJS), p.loads(); v != `["taken"]` || n != 1 {
		p.t.Fatalf("%s: %s, %d loads", what, v, n)
	}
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

// drawnJS is whether an element is drawn: connected, its own display
// and visibility computed as shown, and no ancestor's display none (or
// content-visibility hidden, where the engine says).
const drawnJS = `((el) => {
  if (!el || !el.isConnected) return false;
  const s = getComputedStyle(el);
  if (s.display === 'none' || s.visibility !== 'visible') return false;
  if (typeof el.checkVisibility === 'function') return el.checkVisibility({ checkVisibilityCSS: true, visibilityProperty: true });
  for (let e = el.parentElement; e; e = e.parentElement) if (getComputedStyle(e).display === 'none') return false;
  return true;
})`

// The page's own view of one launch: where it is, what the line says,
// whether the shell or its fallback shows (as drawn, not as marked), the
// files it links (its stylesheets in order), the tokens' --bg and the
// body's ground as computed, every service worker call its scripts made
// (__swCalls, the drivers' recorder), and the list: the copy's state
// (data-copy), each drawn row's subject and classes, every item of the
// rows as drawn (classes, section, text), Later's count as the capsule
// and the views sheet have it, the rows and that count in the document
// drawn or not (present), whether More in the inbox is drawn, whether the
// views sheet is open, and whether it shows Erase or its ask (the sheet's
// last row: shown in it, open or not).
const shellState = `(() => {
  const drawn = ` + drawnJS + `, shows = (e) => !!e && !e.hidden;
  const css = document.querySelector('link[rel=stylesheet][href^="/phone/app/shell.css?"]'), js = document.querySelector('script[src^="/phone/app/shell.js?"]');
  const sheets = Array.from(document.querySelectorAll('link[rel=stylesheet]'), (l) => l.getAttribute('href'));
  const line = document.getElementById('launch'), main = document.querySelector('main'), fb = document.getElementById('fallback');
  const app = document.getElementById('in-app'), tab = document.getElementById('in-browser');
  const link = app && app.querySelector('a[href="/"]');
  const block = app && drawn(app) ? (tab && drawn(tab) ? 'both' : 'app') : tab && drawn(tab) ? 'tab' : '';
  const rows = Array.from(document.querySelectorAll('#rows li.row')).filter(drawn);
  const items = Array.from(document.querySelectorAll('#rows > li')).filter(drawn)
    .map((e) => e.className + '|' + (e.getAttribute('data-sec') || '') + '|' + (e.getAttribute('data-attn') || '') + '|' + e.textContent);
  return { path: location.pathname, line: line ? line.textContent : null, shown: drawn(main),
    fallback: drawn(fb) && (block === 'app' && !!link && drawn(link) && link.textContent === 'Open the inbox online' ||
      block === 'tab' && tab.textContent.includes('Add to Home Screen') && !tab.querySelector('a')), block,
    admitted: document.documentElement.hasAttribute('data-admitted'), ready: document.readyState,
    css: css ? css.getAttribute('href') : null, js: js ? js.getAttribute('src') : null, title: document.title, sheets,
    bg: getComputedStyle(document.documentElement).getPropertyValue('--bg').trim(), ground: getComputedStyle(document.body).backgroundColor,
    controlled: !!(navigator.serviceWorker && navigator.serviceWorker.controller), calls: (window.__swCalls || []).slice(),
    copy: document.documentElement.getAttribute('data-copy') || '', sync: document.documentElement.getAttribute('data-sync') || '',
    subjects: rows.map((e) => (e.querySelector('.subject') || {}).textContent || ''),
    later: ['later-n', 'later-say', 'later-ct'].map((id) => (document.getElementById(id) || {}).textContent).join(' | '),
    rows: rows.map((e) => e.className), items, present: document.querySelectorAll('#rows li.row').length + ((document.getElementById('later-n') || {}).textContent ? 1 : 0),
    more: drawn(document.getElementById('more')), views: !!(document.getElementById('views') || {}).open,
    erase: shows(document.getElementById('erase')), ask: shows(document.getElementById('ask')),
    note: drawn(document.getElementById('note')) ? document.getElementById('note').textContent : '' };
})()`

type launch struct {
	Path, Line, CSS, JS, Title, Ready     string
	Block                                 string // the fallback's block drawn: app, tab
	Bg, Ground, Copy, Sync, Note, Later   string
	Shown, Fallback, Admitted, Controlled bool
	More, Views, Erase, Ask               bool
	Present                               int
	Calls, Sheets, Subjects, Rows, Items  []string
}

// bare is a launch with no rows nor Later's count in the document, drawn
// or not.
func bare(l launch) bool {
	return l.Present == 0 && len(l.Subjects) == 0 && len(l.Items) == 0 && l.Later == " | Later | "
}

// logEntry is one state of the list the page could have drawn, as
// scripts/swcalls.js records it.
type logEntry struct {
	Copy, Line     string
	Subjects, Rows []string
	At             float64
}

// history is every state of the list this document has had.
func (p *shellPhone) history() []logEntry {
	p.t.Helper()
	var out []logEntry
	if err := p.eval(`(window.__shellLog || []).slice()`, &out); err != nil {
		p.t.Fatal(err)
	}
	return out
}

// asCurrent is whether e draws its rows as the server's current word.
func asCurrent(e logEntry) bool {
	return e.Copy == "proved" || strings.HasPrefix(e.Line, "Loaded ")
}

// tokened is whether l linked the tokens, the shared sheets and then
// shell.css at sh's URLs, and the first and last applied: --bg one of
// the tokens' two grounds, and the body
// painted with it.
func tokened(l launch, sh *shellSet) bool {
	return slices.Equal(l.Sheets, []string{shellAssetURL(sh.files["phone-tokens.css"], "phone-tokens.css"),
		shellAssetURL(sh.files["phone-sheets.css"], "phone-sheets.css"), shellAssetURL(sh.files["shell.css"], "shell.css")}) &&
		(l.Bg == "#ffffff" && l.Ground == "rgb(255, 255, 255)" || l.Bg == "#000000" && l.Ground == "rgb(0, 0, 0)")
}

func (p *shellPhone) launch() launch {
	p.t.Helper()
	var l launch
	if err := json.Unmarshal([]byte(p.until("the page", shellState, patience, func(string) bool { return true })), &l); err != nil {
		p.t.Fatal(err)
	}
	return l
}

// drawn is the launch once its line is drawn and the shell shows, the
// check-in perhaps still out: the shell shown, the fallback not. The line
// is drawn when data-sync is, in the same step (shell.js say); its words
// may be none, while the rows are current.
func (p *shellPhone) drawn() launch {
	p.t.Helper()
	p.until("the shell's line, drawn", `[document.documentElement.hasAttribute('data-sync'), `+drawnJS+`(document.querySelector('main'))]`, patience,
		func(v string) bool { return v == "[true,true]" })
	l := p.launch()
	if !l.Shown || l.Fallback || !l.Admitted || l.Sync == "" {
		p.t.Fatalf("the shell: %+v", l)
	}
	return l
}

// settled is the launch once the line says how the check went
// (data-sync, the shell's word for it, no longer checking) and goes on
// saying it: a launch checks in again at its event stream's hello. The
// document's own load is over too, a reload's as well, so what the check
// navigates to next cuts nothing short.
func (p *shellPhone) settled() launch {
	p.t.Helper()
	p.until("the check said", `(async () => {
  if (document.readyState !== 'complete') return 'checking';
  const said = () => document.documentElement.getAttribute('data-sync');
  for (let i = 0; i < 6; i++) {
    if (!said() || said() === 'checking') break;
    await new Promise((r) => setTimeout(r, 50));
  }
  return said();
})()`, patience, func(v string) bool {
		return v != "null" && v != `"checking"`
	})
	return p.drawn()
}

// online is a launch that drew the server's snapshot, proved by the
// check-in: its rows, and the line saying when or, while they are
// current, nothing (shell-list.js syncLine's QUIET).
func online(l launch) bool {
	return l.Copy == "proved" && len(l.Subjects) > 0 && (l.Line == "" || strings.HasPrefix(l.Line, "Loaded "))
}

// offline is a launch that drew the copy saved on the phone with no
// server to prove it.
func offline(l launch) bool {
	return l.Copy == "stored" && len(l.Subjects) > 0 && strings.HasPrefix(l.Line, "Saved copy from ") && strings.HasSuffix(l.Line, " · no connection")
}

// refused is a launch the shell didn't admit, once its document has
// loaded and is past where an admitted one checks in: the fallback shown,
// the shell not, and no service worker call from any script.
func (p *shellPhone) refused() launch {
	p.t.Helper()
	p.until("the document loaded", `[location.pathname, document.readyState]`, patience, func(v string) bool {
		return v == `["`+PhoneShellPath+`","complete"]`
	})
	p.past(0)
	if got := p.asked(); len(got) != 1 || got[0].Path != probePath {
		p.t.Fatalf("a launch not admitted asked for %+v", got)
	}
	l := p.launch()
	if !l.Fallback || l.Shown || l.Admitted || l.Line != "" || len(l.Calls) != 0 || l.Path != PhoneShellPath {
		p.t.Fatalf("a launch not admitted: %+v", l)
	}
	return l
}

// navigate is a navigation that may fail (the server stopped): its error
// text, "" for a load.
// openOnline opens path as a tab does, not the Home Screen app, so an old
// icon's forward (resume.js) leaves the online page where it is.
func (p *shellPhone) openOnline(path string) {
	p.t.Helper()
	p.do("standalone", map[string]any{"on": false})
	defer p.do("standalone", map[string]any{"on": true})
	p.open(path)
}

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
	p.until(what, registrations, patience, func(v string) bool { return v == string(b) })
}

// serving waits for sh's version to be the active one: nothing installing
// or waiting, the one shell cache sh's, and the registration's worker
// activated. A page WebKitGTK told of the worker activating it sometimes
// never tells of the end (a new document sees it activated), so an
// activating one in control of the page will do, but only with that cache
// alone: a page the last version controlled is the new one's before its
// activation has begun (the engine's own doing), and one with no controller
// is claimed at its end. What activation does is delete the other versions'
// caches, then claim (shell-worker.js).
func (p *shellPhone) serving(sh *shellSet) {
	p.t.Helper()
	m, err := sh.manifest(p.rig.origin)
	if err != nil {
		p.t.Fatal(err)
	}
	p.until("the version active, its cache alone", `Promise.all([navigator.serviceWorker.getRegistration('/phone/app/'), caches.keys()]).then(([r, names]) => [
  names, !!r && !!r.active && !r.installing && !r.waiting &&
    (r.active.state === 'activated' || r.active.state === 'activating' && r.active === navigator.serviceWorker.controller)])`, takeover,
		func(v string) bool { return v == `[["pneu-shell-`+m.Version+`"],true]` })
}

// controlledBy waits for the page's controller to be the shell's worker.
func (p *shellPhone) controlledBy(worker string) {
	p.t.Helper()
	p.until("the worker in control", `navigator.serviceWorker.controller && navigator.serviceWorker.controller.scriptURL`, takeover,
		func(v string) bool { return v == strconv.Quote(worker) })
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
	p.until("the check-in current", `document.documentElement.getAttribute('data-checkin')`, patience, func(v string) bool { return v == `"current"` })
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
	p.until(what+": the page at /", `[location.pathname, document.readyState]`, takeover, func(v string) bool { return v == `["/","complete"]` })
	p.until(what+": the unrelated cache alone", `caches.keys().then(ks => ks.sort())`, patience, func(v string) bool { return v == `["`+unrelatedCache+`"]` })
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
	// The page's own timers, as past waits them out: how long after a
	// refresh that left one owed the next check-in comes, and how long
	// after a finger's lift its click may.
	quiet, lifted := shellMS(t, v1, "shell.js", "QUIET_MS"), shellMS(t, v1, "touch.js", "LIFT_MS")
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
	// seed sets the store a check starts from, whatever earlier checks
	// left in it: text as the copy, proved now, or with "" no copy, taken
	// as an erase takes it (the generation advanced); and the guard's
	// mark recorded, or with mark false none. It writes from a launch
	// online once settled, when no refresh of that page is writing, and
	// the check's own launches come after it.
	seed := func(p *shellPhone, text string, mark bool) {
		p.t.Helper()
		p.open(PhoneShellPath)
		p.settled()
		id, _ := p.rig.guard.Identify(nil)
		m, c := "null", "null"
		if mark {
			m = strconv.Quote(id.Reset)
		}
		if text != "" {
			c = fmt.Sprintf(`{ text: %s, proved: Date.now(), sum: %q }`, strconv.Quote(text), hashHex(text))
		}
		js := fmt.Sprintf(`new Promise((res) => {
  const copy = %s, mark = %s;
  const o = indexedDB.open('pneu-local', 1);
  o.onerror = () => res('open failed');
  o.onsuccess = () => {
    const db = o.result, tx = db.transaction('meta', 'readwrite'), st = tx.objectStore('meta'), e = st.get('erase');
    e.onsuccess = () => {
      if (copy) st.put(copy, 'copy');
      else { st.delete('copy'); st.put((e.result || 0) + 1, 'erase'); }
      if (mark === null) st.delete('reset'); else st.put(mark, 'reset');
    };
    tx.oncomplete = () => { db.close(); res('ok'); };
    tx.onerror = () => { db.close(); res('write failed'); };
  };
})`, c, m)
		if v := p.value(js); v != `"ok"` {
			p.t.Fatalf("seed the store: %s", v)
		}
	}
	subjects := func(doc snapshotDoc) []string {
		var out []string
		for _, r := range doc.Rows {
			out = append(out, r.Subject)
		}
		return out
	}
	// classes is each row's classes as the list draws them from doc.
	classes := func(doc snapshotDoc) []string {
		var out []string
		for _, r := range doc.Rows {
			c := "row"
			for _, f := range []struct {
				on   bool
				name string
			}{{r.Unread, "unread"}, {r.Flagged, "flagged"}, {r.Attach, "attach"}} {
				if f.on {
					c += " " + f.name
				}
			}
			out = append(out, c)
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
	// neverCurrent fails if this document never drew rows, or ever drew
	// them as the server's current word.
	neverCurrent := func(p *shellPhone, what string) {
		p.t.Helper()
		h := p.history()
		if !slices.ContainsFunc(h, func(e logEntry) bool { return len(e.Subjects) > 0 }) {
			p.t.Fatalf("%s: no rows recorded: %+v", what, h)
		}
		for i, e := range h {
			if len(e.Subjects) > 0 && asCurrent(e) {
				p.t.Fatalf("%s: state %d drew rows as current: %+v", what, i, e)
			}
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
		if l.JS != js1 || l.Block != "app" {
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
		if l := p.refused(); l.Block != "tab" {
			t.Fatalf("a tab: %+v", l)
		}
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
		want := []string{rig.origin + PhoneShellPath}
		for name, f := range v1.files {
			want = append(want, rig.origin+shellAssetURL(f, name))
		}
		slices.Sort(want)
		if got, ok := p.fromWorker(); ok && !slices.Equal(slices.Sorted(slices.Values(got)), want) {
			t.Fatalf("the worker answered %v", got)
		}
		for _, r := range p.rig.take() {
			if slices.Contains(want, rig.origin+r.Target) {
				p.t.Logf("note: the server saw %s %s (mode %s) on a controlled launch", r.Method, r.Target, r.Mode)
			}
		}
	})

	check("with the server stopped, the shell still launches from the phone", func(t *testing.T, p *shellPhone) {
		b, doc := p.rig.snapshot()
		seed(p, string(b), true)
		p.rig.stop()
		defer p.rig.start()
		p.open(PhoneShellPath)
		if l := p.settled(); !l.Controlled || !offline(l) || !slices.Equal(l.Subjects, subjects(doc)) || !slices.Equal(l.Rows, classes(doc)) ||
			l.CSS != css1 || l.JS != js1 || !tokened(l, v1) {
			t.Fatalf("offline launch %+v", l)
		}
		neverCurrent(p, "offline")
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
		p.saw("the script fetched again", patience, func(r seenReq) bool { return r.Target == js1 })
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
		p.saw("the document fetched again", patience, func(r seenReq) bool { return r.Target == PhoneShellPath })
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
			patience, func(v string) bool { return v == "true" })
		p.registered("both", pushReg, shellReg)
		addStray := func() {
			p.open(PhoneShellPath)
			p.settled()
			if v := p.value(stray); v != `"ok"` {
				t.Fatalf("register by hand: %s", v)
			}
			// Installed, not only registered: its install writes the cache
			// the next launch reads.
			p.until("the third registration installed", `navigator.serviceWorker.getRegistration('/phone/app/x/').then(r => !!r && r.scope.endsWith('/x/') && !!r.active && !r.installing && !r.waiting)`,
				patience, func(v string) bool { return v == "true" })
			p.registered("the third beside both", pushReg, shellReg, strayReg)
		}
		// strayGone holds once this document's own worker check is over:
		// it removed the one, and asked for no other's removal.
		strayGone := func(what string) {
			t.Helper()
			p.registered("both, and the third removed, "+what, pushReg, shellReg)
			if v := p.value(`window.__swCalls.filter((c) => c === 'unregister').length`); v != "1" {
				t.Fatalf("%s: %s registrations unregistered", what, v)
			}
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
		// The page at / says so once its check is over.
		removed := func(what string) {
			t.Helper()
			p.until(what, `document.body.textContent.includes('A service worker was removed from this app')`, patience,
				func(v string) bool { return v == "true" })
		}
		p.openOnline("/")
		removed("app.js's line")
		p.rig.setRefuse(nil)
		if v := p.value(`[!!window.Pneu && !!window.Pneu.notify, 'phone' in document.body.dataset]`); v != "[false,true]" {
			t.Fatalf("not app.js's check: %s", v)
		}
		strayGone("by app.js")
		// The shell registers its own only once its check is over.
		for _, where := range []string{PhoneShellPath, "/", PhoneShellPath} {
			addStray()
			if where == "/" {
				p.openOnline(where)
				removed("notify.js's line")
				if v := p.value(`!!(window.Pneu && window.Pneu.notify)`); v != "true" {
					t.Fatal("not notify.js's check")
				}
			} else {
				p.open(where)
				p.until("the shell's own registering", `window.__swCalls.includes('register')`, patience, func(v string) bool { return v == "true" })
			}
			strayGone("by " + where)
		}
		if v := p.value(`navigator.serviceWorker.getRegistration('/phone/push/').then(r => r.unregister())`); v != "true" {
			t.Fatalf("unregister the push worker: %s", v)
		}
		p.registered("the shell's alone", shellReg)
	})

	check("a page the server answered keeps its document when its first worker takes it", func(t *testing.T, p *shellPhone) {
		// No worker again, and no page of its scope to keep one alive.
		p.openOnline("/")
		if v := p.value(`navigator.serviceWorker.getRegistration('/phone/app/').then((r) => r.unregister()).then((gone) =>
  caches.keys().then((ks) => Promise.all(ks.map((k) => caches.delete(k)))).then(() => gone))`); v != "true" {
			t.Fatalf("unregister: %s", v)
		}
		p.registered("no registration")
		release := p.rig.holdWorker()
		defer func() {
			if release != nil {
				release()
			}
		}()
		p.rig.take()
		p.open(PhoneShellPath)
		if l := p.settled(); l.Controlled || !online(l) || l.JS != js1 {
			t.Fatalf("the launch: %+v", l)
		}
		p.saw("the worker script asked for", patience, func(r seenReq) bool { return r.Target == PhoneShellWorkerPath })
		p.noteTaking()
		p.value(`(window.__kept = true, 'ok')`)
		release()
		release = nil
		p.taken("its first worker")
		p.controlledBy(worker)
		p.serving(v1)
		p.idle(0)
		if v, n := p.value(`[window.__kept === true, `+takingJS+`]`), p.loads(); v != `[true,["taken"]]` || n != 1 {
			t.Fatalf("the document: %s, %d loads", v, n)
		}
		p.value(`sessionStorage.removeItem('test-taking')`)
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
			p.saw("a navigation to "+path, patience, func(r seenReq) bool { return r.Target == path && r.Mode == "navigate" })
			if got, ok := p.fromWorker(); ok && len(got) > 0 {
				t.Fatalf("%s: the worker answered %v", path, got)
			}
		}
		p.rig.take()
		p.openOnline("/")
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
		p.saw("the worker script asked for", patience, func(r seenReq) bool { return r.Target == PhoneShellWorkerPath })
		p.noteTaking()
		_, err := p.d.do("touch", map[string]any{"phase": "start"})
		touch := err == nil
		if !touch {
			p.skip("the finger (the engine has no touch input)", err)
		}
		release()
		release = nil
		if touch {
			p.taken("a finger down")
			p.do("touch", map[string]any{"phase": "end"})
		}
		p.until("the reload", `document.querySelector('script[src^="/phone/app/shell.js?"]').getAttribute('src')`, takeover,
			func(v string) bool { return v == strconv.Quote(js2) })
		l := p.settled()
		// Nothing left to take the page: no worker installing or waiting.
		p.serving(v2)
		p.past(0)
		if n := p.loads(); n != 2 || !l.Controlled || l.CSS != css2 || l.JS != js2 {
			t.Fatalf("after: %d loads (the launch and one reload), %+v", n, l)
		}
		want := `["taken","lifted","left"]`
		if !touch {
			want = `["taken","left"]`
		}
		if v := p.value(takingJS); v != want {
			t.Fatalf("the reload: %s, want %s", v, want)
		}
		p.value(`sessionStorage.removeItem('test-taking')`)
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
		for range 2 {
			p.rig.take()
			p.open(PhoneShellPath)
			if l := p.settled(); !l.Controlled || l.CSS != css2 || l.JS != js2 {
				t.Fatalf("launch: %+v", l)
			}
			// Asked for by the install, each time.
			p.saw("the bad version's file asked for", patience, func(r seenReq) bool { return r.Target == js3 })
			p.until("the install over", `navigator.serviceWorker.getRegistration('/phone/app/').then(r => !r.installing && !r.waiting)`, takeover,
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
		p.until("the later shell", `document.querySelector('script[src^="/phone/app/shell.js?"]') && document.querySelector('script[src^="/phone/app/shell.js?"]').getAttribute('src')`, takeover,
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
			p.saw(fmt.Sprintf("%d: the next launch as a navigation", code), patience, func(r seenReq) bool {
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
		if l := p.refused(); !l.Controlled || l.Block != "tab" {
			t.Fatalf("not the worker's, or not a tab's words: %+v", l)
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
			p.until("the link followed", `[location.origin, location.pathname, document.referrer]`, patience, func(v string) bool {
				return v == fmt.Sprintf(`[%q,%q,%q]`, p.rig.origin, PhoneShellPath, ref)
			})
			l := p.refused()
			elsewhere.Close()
			if want := map[bool]string{true: "app", false: "tab"}[c.standalone]; !l.Controlled || l.Block != want {
				t.Fatalf("rel %q: not the worker's, or not the %s's words: %+v", c.rel, want, l)
			}
			p.sawNone("a request to / or a check-in", toRootOrCheckin)
		}
	})

	// The check-in (docs/phone-local.md, "As built: 1c").
	check("an admitted launch checks in after its paint and is current with the mark it recorded, and its returns check in one at a time", func(t *testing.T, p *shellPhone) {
		b, _ := p.rig.snapshot()
		seed(p, string(b), false)
		if v := p.value(recordedJS); v != `"absent"` {
			t.Fatalf("seeded with no mark: %s", v)
		}
		p.rig.take()
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		if v := p.value(recordedJS); v != strconv.Quote(rigMark) {
			t.Fatalf("recorded %s", v)
		}
		// Its own after the first paint, and its event stream's hello's:
		// one and the same when the hello came before the first went out.
		// Either way one goes out once the stream has been asked for.
		n, after, opened := 0, 0, false
		for _, r := range p.rig.take() {
			if r.Target == "/events" {
				opened = true
			}
			if toCheckin(r) {
				n++
				if opened {
					after++
				}
				if r.Method != "GET" || !r.Cookie || r.Worker || r.Body != "" || r.Mode == "navigate" {
					t.Fatalf("the check-in as sent: %+v", r)
				}
				if n > 2 {
					t.Fatal("a third check-in for one launch")
				}
			}
			if r.Method == "POST" && r.Target != "/sync" {
				t.Fatalf("a launch sent %s", r.Target)
			}
		}
		if !opened || after == 0 {
			t.Fatalf("the stream opened: %v, %d check-ins after it", opened, after)
		}
		release := p.rig.hold(PhoneCheckinPath)
		defer func() {
			if release != nil {
				release()
			}
		}()
		// had is what the launch asked for; since, each check-in after it.
		var had int
		if err := p.eval(`(() => { const n = window.__asked.filter((r) => r.path === '`+PhoneCheckinPath+`').length;
  document.dispatchEvent(new Event('visibilitychange')); return n; })()`, &had); err != nil {
			t.Fatal(err)
		}
		since := func() []askedReq { return p.asked(PhoneCheckinPath)[had:] }
		p.saw("a check-in on a return", patience, toCheckin)
		p.value(`(window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })), document.dispatchEvent(new Event('visibilitychange')),
  document.dispatchEvent(new Event('visibilitychange')), 'ok')`)
		// A refresh those had started would have asked by now.
		p.idle(0)
		if got := since(); len(got) != 1 || !got[0].Out {
			t.Fatalf("check-ins with one in flight: %+v", got)
		}
		p.sawNone("a second check-in with one in flight", toCheckin)
		release()
		release = nil
		p.saw("the one asked for meanwhile", patience, toCheckin)
		p.current()
		p.settled()
		p.idle(quiet)
		if got := since(); len(got) != 2 || got[0].Over || got[1].Over {
			t.Fatalf("the return's check-in and the one asked for meanwhile, one at a time: %+v", got)
		}
		p.sawNone("a third", toCheckin)
		p.value(`(window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: false })), 'ok')`)
		p.idle(0)
		if got := since(); len(got) != 2 {
			t.Fatalf("a check-in on a pageshow that isn't a return: %+v", got)
		}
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
		p.saw("the second check-in", patience, toCheckin)
		p.until("data-checkin taken off", `document.documentElement.getAttribute('data-checkin')`, patience, func(v string) bool { return v == "null" })
		// Judged: a retire it began would hold it at checking to its end.
		p.until("the failure said", `document.documentElement.getAttribute('data-sync')`, patience, func(v string) bool { return v == `"failed"` })
		p.past(0)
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
				p.saw(c.name+": the check-in", patience, toCheckin)
			}
			// The answer is judged: a retire it began would have kept
			// settled waiting to its end.
			if c.stopped {
				p.still(0)
			} else {
				p.past(0)
			}
			k := p.kept()
			undo()
			if k.Path != PhoneShellPath || k.Checkin != "" || !slices.Equal(k.Caches, before.Caches) || !slices.Equal(k.Regs, before.Regs) || k.Recorded != before.Recorded {
				t.Fatalf("%s: %+v, was %+v", c.name, k, before)
			}
		}
	})

	check("the list is the server's snapshot, drawn and saved, proved by the check-in's hash, and the next launch offline draws the copy", func(t *testing.T, p *shellPhone) {
		seed(p, "", true)
		// Web storage, cleared so that anything in it after the launch is
		// the shell's: the page at / keeps state of its own there.
		if v := p.value(`(localStorage.clear(), sessionStorage.clear(), 'ok')`); v != `"ok"` {
			t.Fatalf("clear the web storage: %s", v)
		}
		p.rig.takeMail()
		p.rig.take()
		p.open(PhoneShellPath)
		l := p.settled()
		b, doc := p.rig.snapshot()
		if !online(l) || !slices.Equal(l.Subjects, subjects(doc)) || !slices.Equal(l.Rows, classes(doc)) || copyNow(p).Sum != hashHex(string(b)) {
			t.Fatalf("online: %+v, the copy %+v", l, copyNow(p))
		}
		p.saw("the snapshot fetched for an empty store", patience, func(r seenReq) bool { return r.Target == PhoneSnapshotPath })

		// What the origin holds after a launch with mail drawn: the shell's
		// one cache, holding the document and its files and no mail; the one
		// database, its one store, its three keys; nothing in localStorage.
		m, err := p.rig.s.currentShell().manifest(p.rig.origin)
		if err != nil {
			t.Fatal(err)
		}
		wantURLs := []string{m.Document.URL}
		for _, f := range m.Files {
			wantURLs = append(wantURLs, f.URL)
		}
		slices.Sort(wantURLs)
		var words []string
		for _, s := range subjects(doc) {
			// "(no subject)" is pneu's word for none, attn.js's too.
			if len([]rune(s)) >= 8 && s != "(no subject)" {
				words = append(words, s)
			}
		}
		if len(words) == 0 {
			t.Fatal("no subject to look for")
		}
		wordsJSON, _ := json.Marshal(words)
		var inv struct {
			Caches map[string][]struct {
				URL  string
				Mail []string
			}
			DBs    []string
			Stores []string
			Keys   []string
			Copy   []string
			Erase  string
			Reset  any
			Local  int
			Sess   []string
		}
		if err := p.eval(`(async () => {
  const words = `+string(wordsJSON)+`;
  const out = { caches: {}, dbs: null, stores: [], keys: [], copy: [], erase: '', reset: null, local: localStorage.length, sess: Object.entries(sessionStorage).map(([k, v]) => k + (/^[0-9]+$/.test(v) ? ' number' : ' ' + v)) };
  for (const name of await caches.keys()) {
    const c = await caches.open(name);
    out.caches[name] = [];
    for (const req of await c.keys()) {
      const t = await (await c.match(req)).text();
      const u = new URL(req.url);
      out.caches[name].push({ url: u.origin === location.origin ? u.pathname + u.search : req.url, mail: words.filter((w) => t.includes(w)) });
    }
  }
  if (typeof indexedDB.databases === 'function') out.dbs = (await indexedDB.databases()).map((d) => d.name + ' v' + d.version).sort();
  const db = await new Promise((res, rej) => { const o = indexedDB.open('pneu-local'); o.onsuccess = () => res(o.result); o.onerror = () => rej(o.error); });
  out.stores = Array.from(db.objectStoreNames).sort();
  if (out.stores.includes('meta')) {
    const st = db.transaction('meta').objectStore('meta');
    const all = await new Promise((res) => { const k = st.getAllKeys(), v = st.getAll(); v.onsuccess = () => res([k.result, v.result]); });
    out.keys = all[0].map(String).sort();
    all[0].forEach((k, i) => {
      const v = all[1][i];
      if (k === 'copy') out.copy = v && typeof v === 'object' ? Object.keys(v).sort() : [typeof v];
      if (k === 'erase') out.erase = typeof v + ' ' + (Number.isSafeInteger(v) && v > 0);
      if (k === 'reset') out.reset = v;
    });
  }
  db.close();
  return out;
})()`, &inv); err != nil {
			t.Fatal(err)
		}
		cacheName := "pneu-shell-" + m.Version
		if len(inv.Caches) != 1 || inv.Caches[cacheName] == nil {
			t.Fatalf("caches %+v, want %s alone", inv.Caches, cacheName)
		}
		var gotURLs []string
		for _, e := range inv.Caches[cacheName] {
			gotURLs = append(gotURLs, e.URL)
			if len(e.Mail) > 0 {
				t.Fatalf("the cached %s holds mail: %q", e.URL, e.Mail)
			}
		}
		slices.Sort(gotURLs)
		if !slices.Equal(gotURLs, wantURLs) {
			t.Fatalf("the shell's cache holds %q, want %q", gotURLs, wantURLs)
		}
		if inv.DBs == nil {
			p.skip("the origin's databases listed (no indexedDB.databases)", errors.New("unsupported"))
		} else if !slices.Equal(inv.DBs, []string{"pneu-local v1"}) {
			t.Fatalf("databases %q", inv.DBs)
		}
		if id, _ := p.rig.guard.Identify(nil); !slices.Equal(inv.Stores, []string{"meta"}) || !slices.Equal(inv.Keys, []string{"copy", "erase", "reset"}) ||
			!slices.Equal(inv.Copy, []string{"proved", "sum", "text"}) || inv.Erase != "number true" || inv.Reset != id.Reset {
			t.Fatalf("pneu-local holds %+v", inv)
		}
		// The tab's own storage: that it has shown the shell, and when its
		// last Sync was taken, once one was.
		slices.Sort(inv.Sess)
		if inv.Local != 0 || !slices.Equal(inv.Sess, []string{"pneu:shell number"}) && !slices.Equal(inv.Sess, []string{"pneu:phone-sync number", "pneu:shell number"}) {
			t.Fatalf("web storage: %d in localStorage, sessionStorage %q", inv.Local, inv.Sess)
		}

		p.rig.take()
		p.open(PhoneShellPath)
		again := p.settled()
		if !online(again) || !slices.Equal(again.Items, l.Items) || again.Later != l.Later {
			t.Fatalf("the launch after: %+v, was %+v", again, l)
		}
		// Proved by the hash alone: the snapshot isn't fetched again.
		p.sawNone("the snapshot fetched for a copy the hash proves", func(r seenReq) bool { return r.Target == PhoneSnapshotPath })
		p.rig.stop()
		p.open(PhoneShellPath)
		off := p.settled()
		p.rig.start()
		// The whole list, in order, as the launch online drew it: every
		// row's subject and classes, the sections and Later's count.
		if !offline(off) || !slices.Equal(off.Subjects, l.Subjects) || !slices.Equal(off.Rows, l.Rows) || !slices.Equal(off.Items, l.Items) || off.Later != l.Later {
			t.Fatalf("offline: %+v, online: %+v", off, l)
		}
		neverCurrent(p, "offline")
		noMail(p)
	})

	check("a tag change moves the hash, and a return redraws the list from a new snapshot", func(t *testing.T, p *shellPhone) {
		b0, _ := p.rig.snapshot()
		seed(p, string(b0), true)
		p.open(PhoneShellPath)
		before := p.settled()
		if !online(before) {
			t.Fatalf("before: %+v", before)
		}
		p.rig.flag(true)
		defer p.rig.flag(false)
		b, doc := p.rig.snapshot()
		n := len(p.history())
		returns(p)
		p.until("the flag drawn", shellState, patience, func(v string) bool {
			var l launch
			return json.Unmarshal([]byte(v), &l) == nil && online(l) && strings.Count(strings.Join(l.Rows, " "), "flagged") == strings.Count(strings.Join(before.Rows, " "), "flagged")+1
		})
		if c := copyNow(p); c.Sum != hashHex(string(b)) {
			t.Fatalf("the copy %+v, the snapshot %s", c, hashHex(string(b)))
		}
		if l := p.launch(); !slices.Equal(l.Subjects, subjects(doc)) || !slices.Equal(l.Rows, classes(doc)) {
			t.Fatalf("after: %+v", l)
		}
		// After the return, the old rows stop being current once the
		// check-in names another hash, before the new ones are drawn, and
		// are never current again.
		h := p.history()[n:]
		stale, fresh := -1, -1
		for i, e := range h {
			old := slices.Equal(e.Rows, before.Rows)
			if old && e.Copy == "stored" && stale < 0 {
				stale = i
			}
			if old && stale >= 0 && asCurrent(e) {
				t.Fatalf("the old rows current again at state %d: %+v", i, h)
			}
			if slices.Equal(e.Rows, classes(doc)) && fresh < 0 {
				fresh = i
			}
		}
		if stale < 0 || fresh < stale {
			t.Fatalf("the old rows never drawn as stored before the new ones (%d, %d): %+v", stale, fresh, h)
		}
		noMail(p)
	})

	// A row's actions (docs/phone-local.md, "As built: 3a"). hold is a
	// finger held on the nth row until its sheet opens, then lifted, by
	// the events the engine would give; tap a tap on the open sheet's
	// button for that action.
	hold := func(p *shellPhone, n int) {
		p.t.Helper()
		p.value(fmt.Sprintf(`(() => {
  const a = document.querySelectorAll('#rows li.row')[%d].querySelector('a'), b = a.getBoundingClientRect();
  const at = { bubbles: true, cancelable: true, pointerId: 7, isPrimary: true, pointerType: 'touch', clientX: b.left + 40, clientY: b.top + 10 };
  const touches = (type, n) => a.dispatchEvent(Object.assign(new Event(type, { bubbles: true, cancelable: true }), { touches: Array(n) }));
  a.dispatchEvent(new PointerEvent('pointerdown', at));
  touches('touchstart', 1);
  window.__lift = () => { a.dispatchEvent(new PointerEvent('pointerup', at)); touches('touchend', 0);
    a.dispatchEvent(new PointerEvent('click', { ...at, detail: 1 })); };
  return 'ok';
})()`, n))
		p.until("the row's sheet", `!!document.querySelector('dialog#sheet[open]')`, patience, func(v string) bool { return v == "true" })
		p.value(`(window.__lift(), 'ok')`)
		if l := p.launch(); l.Path != PhoneShellPath {
			p.t.Fatalf("the hold's own click went to %s", l.Path)
		}
	}
	const sheetJS = `(() => {
  const d = document.querySelector('dialog#sheet[open]');
  return d ? { title: (d.querySelector('.title') || {}).textContent || '', note: (d.querySelector('.ntext') || {}).textContent || '',
    items: Array.from(d.querySelectorAll('.items button'), (b) => b.textContent), drawn: ` + drawnJS + `(d) && d.getBoundingClientRect().height > 100 } : null;
})()`
	type sheet struct {
		Title, Note string
		Items       []string
		Drawn       bool
	}
	tap := func(p *shellPhone, act string) {
		p.t.Helper()
		if v := p.value(fmt.Sprintf(`(() => { const b = document.querySelector('dialog#sheet[open] button[data-act=%q]'); if (!b) return 'no'; b.click(); return 'ok'; })()`, act)); v != `"ok"` {
			p.t.Fatalf("no %s on the sheet", act)
		}
	}
	const toastJS = `(() => {
  const s = document.getElementById('status'), drawn = ` + drawnJS + `;
  return s.classList.contains('show') && drawn(s) ? [s.className, Array.from(s.children, (e) => e.textContent).filter(Boolean).join(' | ')] : null;
})()`
	toast := func(p *shellPhone, want ...string) {
		p.t.Helper()
		b, _ := json.Marshal(want)
		p.until("the toast", toastJS, patience, func(v string) bool { return v == string(b) })
	}
	listed := func(p *shellPhone, what string, want []string) launch {
		p.t.Helper()
		var l launch
		p.until(what, shellState, patience, func(v string) bool {
			l = launch{}
			return json.Unmarshal([]byte(v), &l) == nil && slices.Equal(l.Subjects, want)
		})
		return l
	}
	posted := func(p *shellPhone) []string {
		var out []string
		for _, r := range p.rig.take() {
			if r.Method == "POST" && r.Target != "/sync" {
				v, _ := url.ParseQuery(r.Body)
				out = append(out, strings.TrimSpace(r.Target+" "+v.Get("action")+" "+v.Get("account")+" "+v.Get("ids")))
			}
		}
		return out
	}

	check("Archive from a held row's sheet and its Undo, an action a first pull refuses, and the list after a reload", func(t *testing.T, p *shellPhone) {
		b0, doc := p.rig.snapshot()
		seed(p, string(b0), true)
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) || !slices.Equal(l.Subjects, subjects(doc)) {
			t.Fatalf("before: %+v", l)
		}
		row := doc.Rows[0]
		all := subjects(doc)
		esc := func(ids []string) string {
			out := make([]string, len(ids))
			for i, id := range ids {
				out[i] = strings.ReplaceAll(url.QueryEscape(id), "+", "%20")
			}
			return strings.Join(out, " ")
		}
		ids := esc(append(slices.Clone(row.IDs), row.Rest...))
		open := func() sheet {
			t.Helper()
			hold(p, 0)
			var s sheet
			if err := p.eval(sheetJS, &s); err != nil {
				t.Fatal(err)
			}
			if s.Title != row.Subject || s.Note != "" || len(s.Items) < 5 || s.Items[0] != "Archive" || !s.Drawn {
				t.Fatalf("the sheet: %+v", s)
			}
			return s
		}
		open()
		p.rig.take()
		tap(p, "archive")
		listed(p, "the row gone", all[1:])
		toast(p, "show", "Archived: "+row.Subject+" | Undo")
		if got := posted(p); !slices.Equal(got, []string{"/tag archive " + row.Account + " " + ids}) {
			t.Fatalf("sent %q", got)
		}
		b1, doc1 := p.rig.snapshot()
		if slices.Equal(subjects(doc1), all) {
			t.Fatal("the server still lists it")
		}
		// The server's own bytes end the mark: the copy, then the rows.
		p.until("the copy without it", copyJS, patience, func(v string) bool { return strings.Contains(v, hashHex(string(b1))) })
		if l := listed(p, "the server's rows", subjects(doc1)); !online(l) {
			t.Fatalf("after the archive: %+v", l)
		}
		p.value(`(document.querySelector('#status button.undo').click(), 'ok')`)
		toast(p, "show", "Undid archive")
		listed(p, "the row back", all)
		p.until("the copy with it", copyJS, patience, func(v string) bool { return strings.Contains(v, hashHex(string(b0))) })

		// A first pull refuses it: nothing written, the row back.
		p.rig.sync.setStatus(row.Account, pulling(10, 100))
		open()
		tap(p, "archive")
		toast(p, "show error", "Archive failed: "+readOnlyMsg(row.Account))
		listed(p, "the refused row back", all)
		p.rig.sync.setStatus(row.Account, gmi.Status{State: gmi.StateReady, Pulled: true})
		if b, _ := p.rig.snapshot(); string(b) != string(b0) {
			t.Fatal("a refused archive changed the list")
		}

		// Archived again, and the page reloaded: the server's list, from
		// the copy and then the check-in.
		open()
		tap(p, "archive")
		toast(p, "show", "Archived: "+row.Subject+" | Undo")
		p.until("the copy without it again", copyJS, patience, func(v string) bool { return strings.Contains(v, hashHex(string(b1))) })
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) || !slices.Equal(l.Subjects, subjects(doc1)) {
			t.Fatalf("after a reload: %+v", l)
		}
		for _, e := range p.history() {
			if slices.Contains(e.Subjects, row.Subject) && !slices.Contains(subjects(doc1), row.Subject) {
				t.Fatalf("the archived row drawn after a reload: %+v", e)
			}
		}
		// Put back for the checks after.
		if v := p.value(`fetch('/tag', { method: 'POST', body: new URLSearchParams({ action: 'undo', id: JSON.parse(sessionStorage.getItem('pneu:undo')).pop().id }) }).then((r) => r.json()).then((d) => d.ok)`); v != "true" {
			t.Fatalf("the undo: %s", v)
		}
		if b, _ := p.rig.snapshot(); string(b) != string(b0) {
			t.Fatal("the list isn't as it was")
		}
		noMail(p)
	})

	// A finger (docs/phone-local.md, "As built: 3c"): the engine's own
	// touches, from which it makes the events, the scroll and the click.
	// drag puts one down at the first point and takes it to each of the
	// others; it stays down. False where the driver has none.
	type point struct{ X, Y int }
	drag := func(p *shellPhone, to ...point) bool {
		p.t.Helper()
		for i, at := range to {
			phase := "move"
			if i == 0 {
				phase = "start"
			}
			_, err := p.d.do("touch", map[string]any{"phase": phase, "x": at.X, "y": at.Y})
			if err != nil && i == 0 {
				p.skip("the finger (the engine has no touch input)", err)
				return false
			}
			if err != nil {
				p.t.Fatal(err)
			}
			time.Sleep(16 * time.Millisecond) // a finger's pace: a move a frame
		}
		return true
	}
	// lift takes it up, and waits for the page to have been told.
	lift := func(p *shellPhone) {
		p.t.Helper()
		p.value(`(window.__up = false, ['touchend', 'touchcancel'].forEach((t) => window.addEventListener(t, () => { window.__up = true; }, { capture: true, once: true })), 'ok')`)
		p.do("touch", map[string]any{"phase": "end"})
		p.until("the finger's lift", `window.__up`, patience, func(v string) bool { return v == "true" })
	}
	// line is n points from (x, y), (dx, dy) apart.
	line := func(x, y, dx, dy, n int) []point {
		out := make([]point, n)
		for i := range out {
			out[i] = point{x + i*dx, y + i*dy}
		}
		return out
	}
	check("a finger swipes a row: short of the limit it goes back, past it the row is archived, with its Undo; down the list it scrolls", func(t *testing.T, p *shellPhone) {
		b0, doc := p.rig.snapshot()
		seed(p, string(b0), true)
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) || !slices.Equal(l.Subjects, subjects(doc)) {
			t.Fatalf("before: %+v", l)
		}
		row, all := doc.Rows[1], subjects(doc)
		var y int
		if err := p.eval(`(() => { const b = document.querySelectorAll('#rows li.row')[1].getBoundingClientRect(); return Math.round(b.top + b.height / 2); })()`, &y); err != nil {
			t.Fatal(err)
		}
		// The row as it stands: its state, how far its link is from its
		// place, and the ground under it.
		const swipedJS = `(() => {
  const li = document.querySelectorAll('#rows li.row')[1], g = li.querySelector('.ground');
  return [li.getAttribute('data-swipe'), Math.round(li.querySelector('a').getBoundingClientRect().left - li.getBoundingClientRect().left), g ? g.querySelectorAll('svg').length : 0];
})()`
		atRest := func(what string) {
			t.Helper()
			p.until(what, swipedJS, patience, func(v string) bool { return v == `[null,0,0]` })
		}
		p.rig.take()
		// The click of a tap names the pointer that made it, or the mouse's
		// (1), which is no finger's: what tells a swipe's own from another
		// finger's (touch.js swallow).
		p.value(`(() => {
  window.__ids = [];
  window.addEventListener('pointerup', (e) => window.__ids.push(e.pointerId), { capture: true, once: true });
  window.addEventListener('click', (e) => { e.preventDefault(); window.__ids.push(e.pointerId, e.detail); }, { capture: true, once: true });
  return 'ok';
})()`)
		if !drag(p, line(300, y, 0, 0, 1)...) {
			return
		}
		lift(p)
		const named = `window.__ids.length === 3 && window.__ids[2] === 1 && (window.__ids[1] === window.__ids[0] || window.__ids[1] === 1)`
		p.until("the tap's click", named, patience, func(v string) bool { return v == "true" })
		p.past(lifted)

		drag(p, line(300, y, -20, 0, 6)...)
		p.until("the row under the finger", swipedJS, patience, func(v string) bool { return v == `["on",-100,1]` })
		// What is bared takes no touch of its own: it is the row's.
		if v := p.value(fmt.Sprintf(`document.elementFromPoint(350, %d) === document.querySelectorAll('#rows li.row')[1]`, y)); v != "true" {
			t.Fatal("the ground is what a finger would land on")
		}
		// Still for longer than a flick looks back (touch.js FLICK_MS).
		time.Sleep(200 * time.Millisecond)
		lift(p)
		atRest("the row back")
		p.past(lifted)
		if l := p.launch(); l.Path != PhoneShellPath || !slices.Equal(l.Subjects, all) {
			t.Fatalf("after a short swipe: %+v", l)
		}
		if got := posted(p); len(got) != 0 {
			t.Fatalf("a short swipe sent %q", got)
		}

		drag(p, line(300, y, -20, 0, 11)...)
		p.until("the row past the limit", swipedJS, patience, func(v string) bool { return v == `["past",-200,1]` })
		time.Sleep(200 * time.Millisecond) // still, as above: let go by where it is, not as a flick
		lift(p)
		toast(p, "show", "Archived: "+row.Subject+" | Undo")
		listed(p, "the row gone", append([]string{all[0]}, all[2:]...))
		if got := posted(p); len(got) != 1 || !strings.HasPrefix(got[0], "/tag archive "+row.Account+" ") {
			t.Fatalf("sent %q", got)
		}
		if _, now := p.rig.snapshot(); slices.Equal(subjects(now), all) {
			t.Fatal("the server still lists it")
		}
		p.value(`(document.querySelector('#status button.undo').click(), 'ok')`)
		toast(p, "show", "Undid archive")
		listed(p, "the row back", all)
		atRest("the row as it was")
		if b, _ := p.rig.snapshot(); string(b) != string(b0) {
			t.Fatal("the list isn't as it was")
		}

		// The same finger going up the page is the browser's.
		p.rig.take()
		drag(p, line(300, y+200, -1, -20, 10)...)
		p.until("the list scrolled", `window.scrollY > 40`, patience, func(v string) bool { return v == "true" })
		if v := p.value(`document.querySelectorAll('[data-swipe]').length`); v != "0" {
			t.Fatal("a scroll swiped a row")
		}
		lift(p)
		p.past(lifted)
		if l, got := p.launch(), posted(p); l.Path != PhoneShellPath || !slices.Equal(l.Subjects, all) || len(got) != 0 {
			t.Fatalf("after a scroll: %+v, sent %q", l, got)
		}
		noMail(p)
	})

	// To a thread and Back (docs/phone-local.md, "As built: 3b"). press is
	// a tap on sel, as a link or a button gets one; at waits for the page
	// at path, its scripts run, and gives its history entry's state.
	press := func(p *shellPhone, sel string) {
		p.t.Helper()
		if v := p.value(fmt.Sprintf(`(() => { const e = document.querySelector(%q); if (!e) return 'no'; e.click(); return 'ok'; })()`, sel)); v != `"ok"` {
			p.t.Fatalf("nothing to tap at %s", sel)
		}
	}
	at := func(p *shellPhone, path string) string {
		p.t.Helper()
		p.until("the page at "+path, `[location.pathname, document.readyState]`, patience, func(v string) bool { return v == `["`+path+`","complete"]` })
		return p.value(`history.state`)
	}

	// A pull is read from a negative scrollY, which neither engine here
	// gives: its rules are web/shell.test.js's, and the real one a phone's.
	check("a drag down at the top syncs nothing and breaks nothing, where the page can't be pulled past it", func(t *testing.T, p *shellPhone) {
		b0, doc := p.rig.snapshot()
		seed(p, string(b0), true)
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) || !slices.Equal(l.Subjects, subjects(doc)) {
			t.Fatalf("before: %+v", l)
		}
		// A launch's own sync is quiet and may go at any time: what is
		// looked for is the line a Sync has as it is asked, and its toast.
		const watchJS = `(() => {
  const l = document.getElementById('launch'), s = document.getElementById('status');
  window.__said = [];
  new MutationObserver(() => window.__said.push(l.textContent)).observe(l, { childList: true, characterData: true, subtree: true });
  new MutationObserver(() => window.__said.push(s.textContent)).observe(s, { childList: true, characterData: true, subtree: true });
  return 'ok';
})()`
		const syncedJS = `window.__said.join('|').includes('Checking')`
		p.value(watchJS)
		// The navigation row's mark at rest: none of it drawn, by the style
		// sheet alone, and not popped.
		const markJS = `(() => {
  const b = document.getElementById('nav'), m = document.querySelector('#nav-mark .mark');
  return [scrollY, b.hidden, getComputedStyle(b).display, m.style.strokeDashoffset, parseFloat(getComputedStyle(m).strokeDashoffset),
    document.documentElement.hasAttribute('data-pull'), document.querySelectorAll('[data-swipe]').length];
})()`
		const atRest = `[0,true,"block","",1,false,0]`
		if v := p.value(markJS); v != atRest {
			t.Fatalf("at rest: %s", v)
		}
		p.rig.take()
		if !drag(p, line(195, 200, 0, 25, 12)...) {
			return
		}
		if v := p.value(markJS); v != atRest {
			t.Fatalf("pulled: %s", v)
		}
		lift(p)
		p.past(lifted)
		if l, got := p.launch(), posted(p); l.Path != PhoneShellPath || !slices.Equal(l.Subjects, subjects(doc)) || len(got) != 0 {
			t.Fatalf("after the drag: %+v, sent %q", l, got)
		}
		if p.value(syncedJS) != "false" {
			t.Fatal("the drag was a Sync")
		}
		// And the list still scrolls.
		drag(p, line(300, 600, 0, -20, 10)...)
		p.until("the list scrolled", `window.scrollY > 40`, patience, func(v string) bool { return v == "true" })
		lift(p)
		noMail(p)
	})

	// The navigation row (docs/phone-native.md "Ruled", 2026-12-21): 44px
	// under the status bar's inset, fixed, the large title starting in it
	// at the inset; its one mark at its right end, 22px,
	// inset by 16, centred in the row, in the accent, undrawn at rest and
	// never under a finger; the small title only once the large one has
	// scrolled away, the mark where it was. #edge declares the page's
	// ground and paints none of it, which is what has WebKit leave the
	// blur out (docs/phone.md). Neither engine draws iOS's
	// glass: this measures where things are, and the phone judges the rest.
	check("the navigation row: the large title in it at the inset, its mark at its right end, the small title once scrolled", func(t *testing.T, p *shellPhone) {
		defer p.do("screen", map[string]any{"width": 390, "height": 844})
		const rowJS = `(() => {
  const probe = document.body.appendChild(document.createElement('div'));
  probe.style.position = 'fixed';
  probe.style.top = '0';
  probe.style.height = 'env(safe-area-inset-top)';
  probe.style.color = 'var(--accent)';
  const inset = probe.getBoundingClientRect().height, accent = getComputedStyle(probe).color;
  probe.remove();
  const r = (x) => Math.round(x * 100) / 100, box = (s) => document.querySelector(s).getBoundingClientRect();
  const h1 = box('main > h1'), nav = box('#nav'), m = box('#nav-mark'), svg = document.querySelector('#nav-mark .mark');
  const edge = document.getElementById('edge'), ground = getComputedStyle(edge), e = edge.getBoundingClientRect();
  const under = document.elementFromPoint(m.left + m.width / 2, m.top + m.height / 2);
  return { inset, ground: [ground.backgroundColor === getComputedStyle(document.body).backgroundColor, ground.webkitBackgroundClip, edge.childNodes.length, e.left, e.top, e.width === innerWidth, e.height], title: r(h1.top - inset), row: [r(nav.top), r(nav.bottom - inset)],
    mark: [r(m.width), r(m.height), r(innerWidth - m.right), r(m.top + m.height / 2 - inset - 22)],
    accent: getComputedStyle(document.getElementById('nav-mark')).color === accent, drawn: parseFloat(getComputedStyle(svg).strokeDashoffset) !== 1,
    pressed: !!under && document.getElementById('nav').contains(under), mini: getComputedStyle(document.getElementById('mini')).opacity, y: Math.round(scrollY) };
})()`
		for _, top := range []int{0, 59} {
			if _, err := p.d.do("screen", map[string]any{"width": 390, "height": 844, "top": top}); err != nil {
				p.skip("the navigation row under a status bar's inset (the engine can't set the screen's insets)", err)
				continue
			}
			p.open(PhoneShellPath)
			if l := p.settled(); !online(l) || len(l.Subjects) == 0 {
				t.Fatalf("inset %d: %+v", top, l)
			}
			p.until(fmt.Sprintf("inset %d: the screen", top), `innerWidth`, patience, func(v string) bool { return v == "390" })
			want := fmt.Sprintf(`{"accent":true,"drawn":false,"ground":[true,"text",0,0,0,true,12],"inset":%d,"mark":[22,22,16,0],"mini":"0","pressed":false,"row":[0,44],"title":0,"y":0}`, top)
			if v := p.value(rowJS); v != want {
				t.Fatalf("inset %d, at rest: %s, want %s", top, v, want)
			}
			p.value(`(window.scrollTo(0, 400), 'ok')`)
			scrolled := strings.NewReplacer(`"mini":"0"`, `"mini":"1"`, `"title":0`, `"title":-400`, `"y":0`, `"y":400`).Replace(want)
			p.until(fmt.Sprintf("inset %d: the small title", top), rowJS, patience, func(v string) bool { return v == scrolled })
			p.value(`(window.scrollTo(0, 0), 'ok')`)
			// A return to the app (touch.js nudging): the edge in a ground
			// that isn't the page's, still painting nothing, and then the
			// page's own again. WebKit takes each as a new edge and decides
			// about iOS's blur again; no engine here draws that.
			const edgeJS = `(() => { const e = getComputedStyle(document.getElementById('edge'));
  return [document.documentElement.hasAttribute('data-edge'), e.backgroundColor === getComputedStyle(document.body).backgroundColor, e.webkitBackgroundClip, e.height]; })()`
			if v := p.value(`(document.dispatchEvent(new Event('visibilitychange')), ` + edgeJS + `)`); v != `[true,false,"text","12px"]` {
				t.Fatalf("inset %d, on a return: the edge %s", top, v)
			}
			p.until(fmt.Sprintf("inset %d: the edge's own ground again", top), edgeJS, patience, func(v string) bool { return v == `[false,true,"text","12px"]` })
		}
		noMail(p)
	})

	// The empty list's mark is on the page now, not the screen, so a pull
	// takes it down with the page (shell.css): at rest it is where the
	// fixed one was and the launch image draws it, half --screen-h up from
	// the bottom (the screen's height where no size names one), centred,
	// with the page unable to scroll, and none of its ink drawn.
	check("an empty inbox's mark rests where the launch image drew it, on a page that doesn't scroll, its ink undrawn", func(t *testing.T, p *shellPhone) {
		_, doc := p.rig.snapshot()
		doc.Rows = []snapRow{}
		empty, _ := json.Marshal(doc)
		undo := serveSnapshot(p, string(empty))
		defer undo()
		p.open(PhoneShellPath)
		p.settled()
		p.until("the empty list", `document.querySelector('main').hasAttribute('data-empty') && !document.documentElement.hasAttribute('data-loading')`, patience,
			func(v string) bool { return v == "true" })
		const place = `((h) => {
  const root = document.documentElement;
  if (h) root.style.setProperty('--screen-h', h + 'px');
  const m = document.querySelector('.empty-mark'), r = m.getBoundingClientRect(), ink = getComputedStyle(document.getElementById('ink'));
  const s = parseFloat(getComputedStyle(root).getPropertyValue('--screen-h')) || innerHeight;
  const out = [r.width, r.height, Math.round((r.left - (innerWidth - 160) / 2) * 100) / 100, Math.round((innerHeight - r.bottom - (s / 2 - 80)) * 100) / 100,
    getComputedStyle(m).position, root.scrollHeight <= innerHeight, scrollY, parseFloat(ink.strokeDashoffset), root.getAttribute('data-mark')];
  root.style.removeProperty('--screen-h');
  return out;
})`
		for _, h := range []int{0, 700} {
			if v := p.value(fmt.Sprintf("%s(%d)", place, h)); v != `[160,160,0,0,"absolute",true,0,1,null]` {
				t.Fatalf("the mark, --screen-h %d: %s", h, v)
			}
		}
		noMail(p)
	})

	check("the empty mark turned by a finger rolls the heading to the list it is nearest, goes back from short of one, and opens the one it comes to rest on; with rows, or unsorted, there is none", func(t *testing.T, p *shellPhone) {
		_, doc := p.rig.snapshot()
		if !doc.Sections {
			t.Fatal("the fixture's Inbox isn't sorted")
		}
		const dial = `(() => { const d = document.querySelector('.dial'); return [getComputedStyle(d).display !== 'none', d.hasAttribute('data-turned'), getComputedStyle(document.querySelector('.empty-mark:not(#moving)')).visibility === 'hidden']; })()`
		const said = `(() => { const h = document.querySelector('main > h1'), r = h.querySelector('.roll > .in'); return r ? r.textContent : h.textContent; })()`
		p.open(PhoneShellPath)
		p.settled()
		if v := p.value(dial); v != "[false,false,false]" {
			t.Fatalf("over rows: %s", v)
		}
		show := func(doc snapshotDoc) func() {
			doc.Rows = []snapRow{}
			empty, _ := json.Marshal(doc)
			undo := serveSnapshot(p, string(empty))
			p.open(PhoneShellPath)
			p.settled()
			p.until("the empty list", `document.querySelector('main').hasAttribute('data-empty') && !document.documentElement.hasAttribute('data-loading')`, patience,
				func(v string) bool { return v == "true" })
			return undo
		}
		plain := doc
		plain.Sections, plain.Fold = false, []snapFold{}
		undo := show(plain)
		if v := p.value(dial); v != "[false,false,false]" {
			t.Fatalf("unsorted: %s", v)
		}
		undo()
		defer show(doc)()
		if v := p.value(dial); v != "[true,false,false]" {
			t.Fatalf("at rest: %s", v)
		}
		// arc is a finger 80px from the bowl's middle, taken deg degrees round.
		arc := func(deg int) []point {
			t.Helper()
			var c [2]float64
			if err := p.eval(`(() => { const b = document.querySelector('.dial').getBoundingClientRect(); return [b.left + b.width / 2, b.top + b.height / 2]; })()`, &c); err != nil {
				t.Fatal(err)
			}
			var to []point
			for i := 0; i <= 20; i++ {
				a := (120 + float64(deg*i)/20) * math.Pi / 180
				to = append(to, point{int(math.Round(c[0] + 80*math.Cos(a))), int(math.Round(c[1] + 80*math.Sin(a)))})
			}
			return to
		}
		if !drag(p, arc(40)...) {
			return
		}
		p.until("the mark turned", dial, patience, func(v string) bool { return v == "[true,true,true]" })
		if v := p.value(said); v != `"Inbox"` {
			t.Fatalf("short of a list the heading is %s", v)
		}
		lift(p)
		p.until("the mark upright", dial, patience, func(v string) bool { return v == "[true,false,false]" })
		if v := p.value(`location.pathname`); v != `"`+PhoneShellPath+`"` {
			t.Fatalf("short of a list it went to %s", v)
		}
		drag(p, arc(-110)...)
		p.until("the heading Noise", said, patience, func(v string) bool { return v == `"Noise"` })
		p.do("touch", map[string]any{"phase": "end"}) // not lift: the page it would ask is leaving
		p.until("Noise", `[location.pathname, document.readyState]`, patience, func(v string) bool { return v == `["/noise","complete"]` })
		p.rig.takeMail()
	})

	tapRow := func(p *shellPhone, r snapRow) {
		p.t.Helper()
		press(p, fmt.Sprintf(`#rows li.row > a[href=%q]`, r.URL))
	}
	// sliding watches the page's next navigation for slid, which fails
	// without it: pageswap, on the page left, carries the transition begun
	// for it if that page opts in, even one the engine then drops. A script
	// of that page's skipping it is told apart from the engine's dropping it.
	sliding := func(p *shellPhone) {
		p.t.Helper()
		if chromium {
			p.value(`(() => {
  const skipped = new WeakSet(), proto = ViewTransition.prototype, skip = proto.skipTransition;
  let begun = null;
  const say = () => sessionStorage.setItem('test-swap', !begun ? 'none' : skipped.has(begun) ? 'skipped' : 'begun');
  proto.skipTransition = function () { skipped.add(this); if (this === begun) say(); return skip.call(this); };
  addEventListener('pageswap', (e) => { begun = e.viewTransition; say(); }, { once: true });
  return 'ok';
})()`)
		}
	}
	// slid is the navigation since sliding having been a slide of those
	// types: the page left began one, this one opts in, and its own handler
	// typed its reveal. Whether the engine gave this page the transition
	// isn't asked: it gives none when either page is seconds slow, and the
	// types are then the stand-in's (scripts/swcalls.js).
	slid := func(p *shellPhone, types string) {
		p.t.Helper()
		if !chromium {
			p.skip("the pages' slide (WebKitGTK here ends its web process on one)", errors.New("opted out"))
			return
		}
		// The load can be over before the reveal, which is the first frame's.
		p.until("the page revealed", `window.__slide !== undefined`, patience, func(v string) bool { return v == "true" })
		if v := p.value(`sessionStorage.getItem('test-swap')`); v != `"begun"` {
			p.t.Fatalf("the page left began no slide, or skipped it: %s", v)
		}
		p.value(`(sessionStorage.removeItem('test-swap'), 'ok')`)
		// The last @view-transition in document order, of those the engine
		// has in force: in any grouping rule (@media, @supports, @layer)
		// whose condition holds.
		const optInJS = `(() => {
  let navigation = 'no rule';
  const walk = (rules) => { for (const r of rules) {
    if (r instanceof CSSViewTransitionRule) navigation = r.navigation;
    else if (r instanceof CSSImportRule) sheet(r.styleSheet);
    else if (r instanceof CSSMediaRule && !matchMedia(r.conditionText).matches) continue;
    else if (r instanceof CSSSupportsRule && !CSS.supports(r.conditionText)) continue;
    else if (r instanceof CSSGroupingRule) walk(r.cssRules);
  } };
  const sheet = (s) => { if (s && !s.disabled && matchMedia(s.media.mediaText || 'all').matches) walk(s.cssRules); };
  for (const s of document.styleSheets) sheet(s);
  return navigation;
})()`
		if v := p.value(optInJS); v != `"auto"` {
			p.t.Fatalf("the page doesn't opt in to a slide: @view-transition's navigation is %s", v)
		}
		if v := p.value(`window.__slide ? [...window.__slide.types] : 'no transition'`); v != types {
			p.t.Fatalf("the page came in by %s, want %s", v, types)
		}
	}
	check("a row opens its thread, and Back shows the list where it was", func(t *testing.T, p *shellPhone) {
		_, doc := p.rig.snapshot()
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) {
			t.Fatalf("before: %+v", l)
		}
		row := doc.Rows[len(doc.Rows)-1]
		p.value(`(window.scrollTo(0, 1e6), 'ok')`)
		y := p.until("the list scrolled", `Math.round(window.scrollY)`, patience, func(v string) bool { return v != "0" })
		for range 2 {
			sliding(p)
			tapRow(p, row)
			if v := at(p, row.URL); v != `{"fromList":"/phone/app/","next":[]}` {
				t.Fatalf("the thread's entry: %s", v)
			}
			if v := p.value(`[sessionStorage.getItem('pneu:from'), sessionStorage.getItem('pneu:shell'), document.querySelector('#bar a.back').getAttribute('href')]`); v != `[null,"1","/phone/app/"]` {
				t.Fatalf("the thread's page: %s", v)
			}
			slid(p, `["push"]`)
			press(p, "#bar a.back")
			at(p, PhoneShellPath)
			l := p.settled()
			if !online(l) || !slices.Equal(l.Subjects, subjects(doc)) {
				t.Fatalf("gone back to: %+v", l)
			}
			if v := p.value(`Math.round(window.scrollY)`); v != y {
				t.Fatalf("the list at %s, was at %s", v, y)
			}
		}
		// Opened anew, it is at its top.
		p.open(PhoneShellPath)
		p.settled()
		if v := p.value(`Math.round(window.scrollY)`); v != "0" {
			t.Fatalf("a new launch at %s", v)
		}
		// A notification's thread is a page whose storage has never seen
		// the shell: its Back is the shell all the same.
		p.value(`(sessionStorage.clear(), 'ok')`)
		p.open(doc.Rows[0].URL)
		at(p, doc.Rows[0].URL)
		if v := p.value(`[sessionStorage.getItem('pneu:shell'), document.querySelector('#bar a.back').getAttribute('href'), document.querySelector('#views a[href="/phone/app/"]') !== null]`); v != `[null,"/phone/app/",true]` {
			t.Fatalf("a notification's thread: %s", v)
		}
		press(p, "#bar a.back")
		at(p, PhoneShellPath)
		p.settled()
		p.rig.takeMail()
	})

	check("Archive in a thread opened from the list goes to the next thread, and from the last one back to the list, with its toast and Undo", func(t *testing.T, p *shellPhone) {
		_, doc := p.rig.snapshot()
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) {
			t.Fatalf("before: %+v", l)
		}
		n := len(doc.Rows)
		first, last := doc.Rows[n-2], doc.Rows[n-1]
		tapRow(p, first)
		if v := at(p, first.URL); v != `{"fromList":"/phone/app/","next":["`+last.URL+`"]}` {
			t.Fatalf("the thread's entry: %s", v)
		}
		press(p, `#strip button[data-act="archive"]`)
		if v := at(p, last.URL); v != `{"fromList":"/phone/app/","next":[]}` {
			t.Fatalf("the next thread's entry: %s", v)
		}
		toast(p, "show", "Archived: "+first.Subject+" | Undo")
		press(p, `#strip button[data-act="archive"]`)
		at(p, PhoneShellPath)
		toast(p, "show", "Archived: "+last.Subject+" | Undo")
		listed(p, "the list without them", subjects(doc)[:n-2])
		press(p, "#status button.undo")
		toast(p, "show", "Undid archive")
		listed(p, "the last one back", append(slices.Clone(subjects(doc)[:n-2]), last.Subject))
		// Put back for the checks after, but for having been read.
		if v := p.value(`fetch('/tag', { method: 'POST', body: new URLSearchParams({ action: 'undo', id: JSON.parse(sessionStorage.getItem('pneu:undo')).pop().id }) }).then((r) => r.json()).then((d) => d.ok)`); v != "true" {
			t.Fatalf("the undo: %s", v)
		}
		if _, now := p.rig.snapshot(); !slices.Equal(subjects(now), subjects(doc)) {
			t.Fatal("the list isn't as it was")
		}
		p.rig.takeMail()
	})

	check("the floating controls: over the list's foot and the toast, gone under a sheet; a view and a search leave for their lists", func(t *testing.T, p *shellPhone) {
		_, doc := p.rig.snapshot()
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) {
			t.Fatalf("before: %+v", l)
		}
		// Each is under a finger at its middle, and the last line of the
		// list, scrolled to its end, and a toast end above them all.
		const layout = `(() => {
			const box = (e) => e.getBoundingClientRect(), bar = ['piles', 'to-find', 'to-compose'].map((id) => document.getElementById(id));
			window.scrollTo(0, document.documentElement.scrollHeight);
			const top = Math.min(...bar.map((e) => box(e).top)), toast = document.getElementById('status');
			return {
				hit: bar.map((e) => { const b = box(e), x = document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2); return !!x && e.contains(x); }),
				over: getComputedStyle(document.getElementById('controls')).viewTransitionName === 'none' && bar.every((e) =>
					+getComputedStyle(e).zIndex > +getComputedStyle(document.body, '::after').zIndex),
				apart: bar.every((e, i) => i === 0 || box(bar[i - 1]).right < box(e).left) && box(bar[0]).left >= 8 && box(bar[2]).right <= innerWidth - 8,
				size: bar.every((e) => box(e).height === 48 && box(e).width >= 48 && box(e).bottom <= innerHeight - 8),
				foot: Math.max(...[...document.querySelectorAll('#rows > li, #more')].map((e) => box(e).bottom)) <= top,
				toast: !toast.classList.contains('show') || box(toast).bottom < top,
				shown: getComputedStyle(document.getElementById('controls')).visibility,
			};
		})()`
		const clear = `{"apart":true,"foot":true,"hit":[true,true,true],"over":true,"shown":"visible","size":true,"toast":true}`
		if v := p.value(layout); v != clear {
			t.Fatalf("the controls: %s", v)
		}
		// A toast where shell-act.js shows one: nothing here but a pull,
		// which neither engine gives, says something without a write.
		p.value(`(() => { const s = document.getElementById('status'); s.textContent = 'Synced a moment ago. Again in 12 seconds.'; s.setAttribute('class', 'show'); return 'ok'; })()`)
		if v := p.value(layout); v != clear {
			t.Fatalf("the controls with a toast: %s", v)
		}
		p.value(`(() => { const s = document.getElementById('status'); s.textContent = ''; s.setAttribute('class', ''); return 'ok'; })()`)

		// The views in the tube's order: Later and Noise under Inbox while
		// the list is sorted.
		want := []string{"/", "/later", "/noise", "/starred", "/sent", "/all", "/spam", "/trash"}
		if !doc.Sections {
			want = []string{"/", "/starred", "/sent", "/all", "/spam", "/trash"}
		}
		press(p, "#to-views")
		const sheet = `[document.getElementById('views').open, getComputedStyle(document.getElementById('controls')).visibility,
			[...document.querySelectorAll('#views a')].filter((a) => a.getClientRects().length).map((a) => a.getAttribute('href'))]`
		links, _ := json.Marshal(want)
		if v := p.value(sheet); v != `[true,"hidden",`+string(links)+`]` {
			t.Fatalf("the views sheet: %s", v)
		}
		press(p, `#views a[aria-current="page"]`)
		p.until("the sheet closed", sheet, patience, func(v string) bool { return strings.HasPrefix(v, `[false,"visible"`) })
		// turned is the heading left having rolled into the one that came
		// (touch.js turn), and all of it off the page again after.
		turned := func(words string) {
			t.Helper()
			if !chromium {
				return
			}
			p.until("the heading rolled", `window.__turn || null`, patience, func(v string) bool { return v == words })
			p.until("the change over", `[document.documentElement.hasAttribute('data-switch'), !!document.querySelector('.roll, #moving')]`, patience,
				func(v string) bool { return v == "[false,false]" })
		}
		// A list opened from another fades in (touch.js viewNote, the
		// reveal's switch), its note gone from the tab as it is read; and
		// the way home from it is the shell, the same way.
		const noted = `sessionStorage.getItem('pneu:from')`
		// From its top: a list left scrolled has no whole heading to leave.
		p.value(`(window.scrollTo(0, 0), 'ok')`)
		press(p, "#to-views")
		sliding(p)
		press(p, `#views a[href="/starred"]`)
		at(p, "/starred")
		slid(p, `["switch"]`)
		if v := p.value(noted); v != "null" {
			t.Fatalf("the view's note, read: %s", v)
		}
		turned(`["Inbox","Starred"]`)
		sliding(p)
		press(p, "#to-home")
		at(p, PhoneShellPath)
		slid(p, `["switch"]`)
		if v := p.value(noted); v != "null" {
			t.Fatalf("the shell's note, read: %s", v)
		}
		turned(`["Starred","Inbox"]`)
		p.settled()
		// Opened anew, with no tap to name it, it only cuts.
		p.open("/starred")
		at(p, "/starred")
		if chromium {
			p.until("the page revealed", `window.__slide !== undefined`, patience, func(v string) bool { return v == "true" })
			if v := p.value(`window.__slide ? [...window.__slide.types] : []`); v != "[]" {
				t.Fatalf("a view opened anew came in by %s", v)
			}
		}

		// Later's half of the capsule leaves for Later as a view's link does.
		if doc.Sections {
			p.open(PhoneShellPath)
			p.settled()
			press(p, "#to-later")
			at(p, "/later")
		}

		p.open(PhoneShellPath)
		p.settled()
		press(p, "#to-find")
		if v := p.value(`[document.getElementById('find').open, document.activeElement === document.querySelector('#find input')]`); v != "[true,true]" {
			t.Fatalf("the search sheet: %s", v)
		}
		sliding(p)
		p.value(`(() => { const i = document.querySelector('#find input'); i.value = "it's a&b + c"; i.form.requestSubmit(); return 'ok'; })()`)
		at(p, "/search")
		slid(p, `["switch"]`)
		if v := p.value(`[new URLSearchParams(location.search).get('q'), document.querySelector('#find input').value, location.href.split('?')[1]]`); v != `["it's a\u0026b + c","it's a\u0026b + c","q=it%27s%20a%26b%20%2B%20c"]` {
			t.Fatalf("searched for %s", v)
		}
		p.rig.takeMail()
	})

	check("More in the inbox: under the rows only while Inbox holds more, and it leaves for the online Inbox's second page", func(t *testing.T, p *shellPhone) {
		_, doc := p.rig.snapshot()
		if doc.More {
			t.Fatalf("the fixture's Inbox is more than a page: %+v", doc)
		}
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) || l.More {
			t.Fatalf("all of Inbox: %+v", l)
		}
		doc.More = true
		more, _ := json.Marshal(doc)
		undo := serveSnapshot(p, string(more))
		defer undo()
		p.open(PhoneShellPath)
		p.settled()
		// Drawn, the rows' last, a whole target.
		p.until("More in the inbox", `(() => {
			const m = document.getElementById('more'), rows = [...document.querySelectorAll('#rows > li')], b = m.getBoundingClientRect();
			return [`+drawnJS+`(m), m.textContent, rows.length > 0 && b.top >= rows[rows.length - 1].getBoundingClientRect().bottom - 0.5, b.height >= 44];
		})()`, patience, func(v string) bool { return v == `[true,"More in the inbox",true,true]` })
		press(p, "#more")
		at(p, "/")
		if v := p.value(`location.search`); v != `"?page=1"` {
			t.Fatalf("More in the inbox went to %s", v)
		}
		p.rig.takeMail()
	})

	check("the capsule's row at 320 and 375 pt, at the largest Text Size and with either side's inset: every control a whole target, none over another, unclipped, and the number given up first", func(t *testing.T, p *shellPhone) {
		_, doc := p.rig.snapshot()
		if !doc.Sections {
			t.Fatalf("the fixture's Inbox isn't sectioned: %+v", doc)
		}
		// The widest count the capsule draws.
		doc.Fold = []snapFold{{View: "later", Name: "Later", Count: "12,345", More: true, Unread: true, Href: "/later"}}
		wide, _ := json.Marshal(doc)
		undo := serveSnapshot(p, string(wide))
		defer undo()
		defer p.do("screen", map[string]any{"width": 390, "height": 844})
		// Where the row can't hold the whole capsule, the count goes and
		// Later is its clock alone, in the accent and named with the count,
		// the capsule its two targets (docs/inbox.md "As built: 6B").
		const row = `((left, right, digits) => {
			const box = (id) => document.getElementById(id).getBoundingClientRect();
			const ids = ['piles', 'to-views', 'to-later', 'to-find', 'to-compose'], b = Object.fromEntries(ids.map((id) => [id, box(id)]));
			const word = document.querySelector('#to-find .word'), shown = word.getClientRects().length > 0, n = document.getElementById('later-n');
			const hit = (id) => { const r = b[id], x = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2); return !!x && document.getElementById(id).contains(x); };
			const fails = [], targets = ['to-views', 'to-later', 'to-find', 'to-compose'];
			for (const id of targets) {
				if (!hit(id)) fails.push(id + ' not under a finger at its middle');
				if (b[id].height < 48 || b[id].width < 48) fails.push(id + ' is ' + b[id].width + 'x' + b[id].height);
				if (b[id].left < -0.5 || b[id].right > innerWidth + 0.5) fails.push(id + ' leaves the screen');
			}
			for (let i = 0; i < targets.length; i++) for (let j = i + 1; j < targets.length; j++) {
				const p = b[targets[i]], q = b[targets[j]];
				if (Math.min(p.right, q.right) - Math.max(p.left, q.left) > 0.5 && Math.min(p.bottom, q.bottom) - Math.max(p.top, q.top) > 0.5) fails.push(targets[i] + ' and ' + targets[j] + ' overlap');
			}
			if (Math.abs(b.piles.left - 16 - left) > 0.5) fails.push('the capsule at ' + b.piles.left);
			if (Math.abs(innerWidth - b['to-compose'].right - 16 - right) > 0.5) fails.push('compose ends at ' + b['to-compose'].right + ' of ' + innerWidth);
			const order = ['piles', 'to-find', 'to-compose'];
			for (let i = 1; i < order.length; i++) if (b[order[i]].left - b[order[i - 1]].right < 9.5) fails.push(order[i - 1] + ' and ' + order[i] + ' touch');
			if (b['to-views'].left < b.piles.left - 0.5 || b['to-later'].right > b.piles.right + 0.5 || b['to-views'].right > b['to-later'].left + 0.5) fails.push('the halves are not the capsule\'s');
			const later = document.getElementById('to-later'), drawn = n.getClientRects().length > 0;
			if (drawn !== digits) fails.push('the number drawn: ' + drawn);
			if (drawn && (n.textContent !== '999+' || n.getBoundingClientRect().right > b['to-later'].right - 11.5 || later.scrollWidth > later.clientWidth)) fails.push('the count is clipped: ' + n.textContent);
			if (!drawn && (Math.abs(b.piles.width - 96) > 0.5 || Math.abs(b['to-later'].width - 48) > 0.5)) fails.push('without its number the capsule is ' + b.piles.width + ', Later ' + b['to-later'].width);
			const probe = document.body.appendChild(document.createElement('span'));
			probe.style.color = 'var(--accent)';
			const accent = getComputedStyle(probe).color;
			probe.remove();
			if (getComputedStyle(later).color !== accent) fails.push('Later is ' + getComputedStyle(later).color + ', not the accent ' + accent);
			if (document.getElementById('later-say').textContent !== 'Later, 12,345+ threads, some unread') fails.push('Later is named ' + document.getElementById('later-say').textContent);
			const clock = later.querySelector('.ico').getBoundingClientRect();
			if (clock.left < b['to-later'].left || clock.right > b['to-later'].right) fails.push('the clock is cut');
			if (shown && (word.getBoundingClientRect().right > b['to-find'].right - 15.5 || word.scrollWidth > word.clientWidth)) fails.push('the word is cut');
			const ico = document.querySelector('#to-find .ico').getBoundingClientRect();
			if (ico.left < b['to-find'].left || ico.right > b['to-find'].right) fails.push('the magnifier is cut');
			if (document.getElementById('to-find').getAttribute('aria-label') !== 'Search') fails.push('search has lost its name');
			return { fails, word: shown, width: innerWidth };
		})`
		for _, c := range []struct {
			name          string
			width, height int
			left, right   int
			size          string
			word, digits  bool
		}{
			{"320 pt (a 375 pt iPhone with Display Zoom)", 320, 568, 0, 0, "", false, true},
			{"320 pt at the largest Text Size the type takes", 320, 568, 0, 0, "23px", false, true},
			{"375 pt", 375, 812, 0, 0, "", false, true},
			{"375 pt at the largest Text Size the type takes", 375, 812, 0, 0, "23px", false, true},
			// One width, two answers: the Text Size decides, not the screen.
			// With no Sync button beside search, no iPhone's width gives
			// the number up; one narrower than any shows that it still goes
			// first.
			{"296 pt at the default Text Size", 296, 640, 0, 0, "17px", false, true},
			{"296 pt at the largest Text Size the type takes", 296, 640, 0, 0, "23px", false, false},
			{"landscape", 812, 375, 0, 0, "", true, true},
			{"landscape, the inset on the left", 812, 375, 50, 0, "", true, true},
			{"landscape, the inset on the right", 812, 375, 0, 50, "", true, true},
			{"landscape at the largest Text Size, the inset on the left", 812, 375, 50, 0, "23px", true, true},
			{"landscape at the largest Text Size, the inset on the right", 812, 375, 0, 50, "23px", true, true},
		} {
			if _, err := p.d.do("screen", map[string]any{"width": c.width, "height": c.height, "left": c.left, "right": c.right}); err != nil {
				p.skip(c.name+" (the engine can't set the screen's insets)", err)
				continue
			}
			p.open(PhoneShellPath)
			p.settled()
			p.value(fmt.Sprintf(`(document.documentElement.style.fontSize = %q, 'ok')`, c.size))
			p.until(c.name+": the screen's width", `innerWidth`, patience, func(v string) bool { return v == strconv.Itoa(c.width) })
			var got struct {
				Fails []string
				Word  bool
				Width int
			}
			if err := p.eval(fmt.Sprintf(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => r(%s(%d, %d, %v)))))`, row, c.left, c.right, c.digits), &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Fails) > 0 || got.Word != c.word {
				t.Errorf("%s: %q, the word shown %v", c.name, got.Fails, got.Word)
			}
		}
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
		p.saw("the snapshot asked for", patience, func(r seenReq) bool { return r.Target == PhoneSnapshotPath })
		p.past(0)
		if l := p.drawn(); l.Copy != "stored" || len(l.Subjects) == 0 || l.Subjects[0] != "Changed on the phone" || !strings.HasPrefix(l.Line, "Checking") {
			t.Fatalf("the changed copy: %+v", l)
		}
		release()
		release = nil
		p.until("the server's rows", shellState, patience, func(v string) bool {
			var l launch
			return json.Unmarshal([]byte(v), &l) == nil && online(l) && slices.Equal(l.Subjects, subjects(p.snapDoc(b)))
		})
		if c := copyNow(p); c.Sum != hashHex(string(b)) {
			t.Fatalf("the copy %+v", c)
		}
		for i, e := range p.history() {
			if slices.Contains(e.Subjects, "Changed on the phone") && asCurrent(e) {
				t.Fatalf("the changed copy drawn as current at state %d: %+v", i, e)
			}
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
			p.until("the erase", copyJS, patience, func(v string) bool { return v == fmt.Sprintf(`{"erase":%d,"sum":""}`, before.Erase+1) })
			l, h := p.launch(), p.history()
			release()
			if !bare(l) || l.Copy != "" {
				t.Fatalf("%d ms: %+v", ms, l)
			}
			for i, e := range h {
				if len(e.Subjects) > 0 || e.Copy != "" {
					t.Fatalf("%d ms: state %d drew the copy: %+v", ms, i, e)
				}
			}
		}
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) {
			t.Fatalf("the launch after: %+v", l)
		}
		noMail(p)
	})

	// blockJS holds a readwrite transaction on the shell's store open,
	// asking it again on every answer until window.__block is false:
	// every other write waits behind it.
	const blockJS = `(window.__block = true, new Promise((res) => {
  const o = indexedDB.open('pneu-local', 1);
  o.onerror = () => res('open failed');
  o.onsuccess = () => {
    const db = o.result, tx = db.transaction('meta', 'readwrite'), st = tx.objectStore('meta');
    const spin = () => { if (window.__block) st.get('erase').onsuccess = spin; };
    tx.oncomplete = tx.onabort = () => db.close();
    spin();
    res('ok');
  };
}))`
	check("Erase keeps the rows until the erase is done and then takes them away, a failed one keeps them and says so, and nothing answered after it brings them back", func(t *testing.T, p *shellPhone) {
		b0, _ := p.rig.snapshot()
		seed(p, string(b0), true)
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
		p.saw("the snapshot asked for", patience, func(r seenReq) bool { return r.Target == PhoneSnapshotPath })
		before := p.drawn()
		if before.Copy != "stored" || len(before.Subjects) == 0 || !before.Erase || before.Ask {
			t.Fatalf("before: %+v", before)
		}
		was := copyNow(p)
		block := func() {
			t.Helper()
			if v := p.value(blockJS); v != `"ok"` {
				t.Fatalf("hold the store: %s", v)
			}
		}
		unblock := func() { p.value(`(window.__block = false, 'ok')`) }
		// Erase is the views sheet's last row: a tap on it closes nothing
		// and its question takes its place; the question's Erase closes
		// the sheet.
		press := func() {
			t.Helper()
			p.value(`(document.getElementById('to-views').click(), 'ok')`)
			if v := p.value(`[document.getElementById('views').open, ` + drawnJS + `(document.getElementById('erase'))]`); v != "[true,true]" {
				t.Fatalf("the views sheet's Erase: %s", v)
			}
			p.value(`(document.getElementById('erase').click(), 'ok')`)
			if l := p.launch(); !l.Ask || l.Erase || !l.Views {
				t.Fatalf("the ask: %+v", l)
			}
			if v := p.value(drawnJS + `(document.getElementById('erase-yes'))`); v != "true" {
				t.Fatalf("the ask's Erase drawn: %s", v)
			}
			p.value(`(document.getElementById('erase-yes').click(), 'ok')`)
			if l := p.launch(); l.Line != "Erasing this phone's copy…" || !slices.Equal(l.Subjects, before.Subjects) || !slices.Equal(l.Rows, before.Rows) ||
				l.Copy != before.Copy || l.Erase || l.Ask || l.Views {
				t.Fatalf("erasing: %+v", l)
			}
		}
		// An erase held past the store's bound fails: the rows, the copy
		// and the button stay, and the note says so.
		block()
		press()
		p.until("the erase failed", `(document.getElementById('note') || {}).textContent`, patience,
			func(v string) bool { return v == strconv.Quote("The saved copy couldn't be erased.") })
		unblock()
		if l := p.launch(); l.Note != "The saved copy couldn't be erased." || !l.Erase || !slices.Equal(l.Subjects, before.Subjects) || l.Copy != before.Copy ||
			strings.HasPrefix(l.Line, "Erasing") || strings.HasPrefix(l.Line, "Nothing") {
			t.Fatalf("a failed erase: %+v", l)
		}
		if c := copyNow(p); c != was {
			t.Fatalf("a failed erase changed the store: %+v, was %+v", c, was)
		}
		// waited is a tap on Erase with the store held a moment: the rows
		// stay while the erase waits, and go once it is done.
		waited := func() {
			t.Helper()
			block()
			press()
			p.past(0)
			if l := p.launch(); l.Line != "Erasing this phone's copy…" || !slices.Equal(l.Subjects, before.Subjects) || l.Copy != before.Copy {
				t.Fatalf("erasing, a moment later: %+v", l)
			}
			unblock()
			p.until("the erase done", shellState, patience, func(v string) bool {
				var l launch
				return json.Unmarshal([]byte(v), &l) == nil && l.Line == "Nothing is saved on this phone." && bare(l) && l.Copy == "" && !l.Erase
			})
			if c := copyNow(p); c.Sum != "" || c.Erase != was.Erase+1 {
				t.Fatalf("erased: the store %+v, was %+v", c, was)
			}
		}
		// over is once the snapshot held has been let go: nothing is brought
		// back, and over the whole launch the rows stayed while erasing, went
		// once it was done, and never came back.
		over := func() {
			t.Helper()
			p.settled() // the refresh that asked for it is over
			p.idle(0)
			if l, c := p.launch(), copyNow(p); !bare(l) || c.Sum != "" || l.Line != "Nothing is saved on this phone." {
				t.Fatalf("after the snapshot let go: %+v, the copy %+v", l, c)
			}
			h := p.history()
			gone, erasing := -1, 0
			for i, e := range h {
				if strings.HasPrefix(e.Line, "Erasing") {
					erasing++
					if !slices.Equal(e.Rows, before.Rows) {
						t.Fatalf("state %d: the rows changed while erasing: %+v", i, h)
					}
				}
				if gone < 0 && e.Line == "Nothing is saved on this phone." {
					gone = i
				}
				if gone >= 0 && (len(e.Rows) > 0 || e.Copy != "") {
					t.Fatalf("state %d: rows after the erase: %+v", i, h)
				}
			}
			if gone < 0 || erasing == 0 {
				t.Fatalf("never erasing, or never erased: %+v", h)
			}
		}
		// Again, in the same document.
		waited()
		release()
		release = nil
		over()

		// The snapshot answering after the erase, in a launch that erases
		// once: the failed erase above takes 5 of the 20 seconds the shell
		// gives a fetch, and one it gave up brings nothing back whatever the
		// shell does with an answer.
		seed(p, string(b0), true)
		late, _ := p.rig.snapshot()
		release = p.rig.hold(PhoneSnapshotPath)
		p.rig.take()
		p.open(PhoneShellPath)
		p.saw("the snapshot asked for again", patience, func(r seenReq) bool { return r.Target == PhoneSnapshotPath })
		if before = p.drawn(); before.Copy != "stored" || len(before.Subjects) == 0 || !before.Erase || before.Ask {
			t.Fatalf("before the late snapshot: %+v", before)
		}
		was = copyNow(p)
		waited()
		if got, n := p.asked(PhoneSnapshotPath), p.rig.held(PhoneSnapshotPath); len(got) != 1 || !got[0].Out || n != 1 {
			t.Fatalf("the snapshot held isn't out any more: %+v, %d at the server", got, n)
		}
		release()
		release = nil
		p.until("the late snapshot answered", `window.__asked.some((r) => r.path === '`+PhoneSnapshotPath+`' && !r.out)`, patience, func(v string) bool { return v == "true" })
		over()
		if got, want := p.asked(PhoneSnapshotPath), (askedReq{Path: PhoneSnapshotPath, Whole: true, Status: 200, Bytes: len(late)}); len(got) != 1 || got[0] != want {
			t.Fatalf("the late snapshot as the page read it: %+v, want %+v", got, want)
		}
		// A return still checks in, and fetches and stores nothing.
		p.rig.take()
		returns(p)
		p.current()
		p.settled()
		p.idle(0)
		if got := p.asked(PhoneSnapshotPath); len(got) != 1 {
			t.Fatalf("a return after Erase asked for the snapshot: %+v", got)
		}
		var checked, fetched bool
		for _, r := range p.rig.take() {
			checked = checked || toCheckin(r)
			fetched = fetched || r.Target == PhoneSnapshotPath
		}
		if !checked || fetched {
			t.Fatalf("a return after Erase: checked in %v, fetched the snapshot %v", checked, fetched)
		}
		if l, c := p.launch(), copyNow(p); !bare(l) || c.Sum != "" || l.Line != "Nothing is saved on this phone." {
			t.Fatalf("after the return: %+v, the copy %+v", l, c)
		}
		// And a reset mark still retires it.
		p.unrelated()
		p.rig.guard.change(func(id *PhoneID) { id.Reset = rigMarkReset })
		defer p.rig.guard.change(func(id *PhoneID) { id.Reset = rigMark })
		returns(p)
		p.retired("a reset after Erase", "")
		p.rig.guard.change(func(id *PhoneID) { id.Reset = rigMark })
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		p.controlledBy(worker)
		noMail(p)
	})

	check("a partial snapshot names the account it lacks and is never saved: a saved copy stays drawn as saved, and with none it is drawn for its load", func(t *testing.T, p *shellPhone) {
		b0, full := p.rig.snapshot()
		_, doc := p.rig.snapshot()
		doc.Failed = []string{"work"}
		doc.Rows = slices.DeleteFunc(doc.Rows, func(r snapRow) bool { return r.Account == "work" })
		partial, _ := json.Marshal(doc)
		if len(doc.Rows) == len(full.Rows) {
			t.Fatal("no row of work's to leave out")
		}
		// A saved copy: it stays drawn, saved and not proved, and the store
		// keeps it.
		seed(p, string(b0), true)
		undo := serveSnapshot(p, string(partial))
		defer undo()
		p.open(PhoneShellPath)
		l := p.settled()
		if l.Copy != "stored" || !strings.HasPrefix(l.Line, "Saved copy from ") || l.Note != "Couldn't read work." || !slices.Equal(l.Subjects, subjects(full)) ||
			copyNow(p).Sum != hashHex(string(b0)) {
			t.Fatalf("partial over a saved copy: %+v, the copy %+v", l, copyNow(p))
		}
		neverCurrent(p, "partial over a saved copy")
		undo()
		// None saved: the partial rows for this load alone.
		seed(p, "", true)
		undo = serveSnapshot(p, string(partial))
		p.open(PhoneShellPath)
		l = p.settled()
		if l.Copy != "" || l.Line != "Not saved on this phone" || l.Note != "Couldn't read work." || !slices.Equal(l.Subjects, subjects(doc)) || copyNow(p).Sum != "" {
			t.Fatalf("partial: %+v, the copy %+v", l, copyNow(p))
		}
		noMail(p)
	})

	check("a snapshot's strings are drawn as text in every field that carries them, the fold's authors nowhere, and one with a javascript: url or a why not in the words is refused whole", func(t *testing.T, p *shellPhone) {
		seed(p, "", true)
		_, doc := p.rig.snapshot()
		if !doc.Sections || len(doc.Rows) < 2 {
			t.Fatalf("the fixture's Inbox isn't sectioned: %+v", doc)
		}
		// Every string the list draws from the mail, markup that would load
		// a canary from the rig if it were ever parsed as HTML.
		evil := func(field string) string {
			s := fmt.Sprintf(`<img src="%s/canary-%s.png" onerror="window.__pwned='%[2]s'"><script>window.__pwned='%[2]s'</script>`+
				`<a href="javascript:window.__pwned='%[2]s'">x</a><link rel=stylesheet href="/canary-%[2]s.css">&amp;`, p.rig.origin, field)
			if len([]rune(s)) > 240 {
				t.Fatalf("%s: %d code points", field, len([]rune(s)))
			}
			return s
		}
		r := &doc.Rows[0]
		r.Authors, r.Subject, r.Snip = evil("authors"), evil("subject"), evil("snip")
		// The first row in Now with a why, which nothing draws.
		r.Attn, r.By, r.Sec, r.Why = "now", "rule", "now", &snapWhy{Kind: "person", By: "your rule", Mine: true}
		if r.Msg = "m"; len(r.IDs) > 0 {
			r.Msg = r.IDs[0]
		}
		// The fold's authors, which nothing draws (docs/inbox.md, 6): Later's
		// count is all the shell takes from it.
		if len(doc.Fold) == 0 || doc.Fold[0].View != "later" {
			doc.Fold = append([]snapFold{{View: "later", Name: "Later", Count: "1", Href: "/later"}}, doc.Fold...)
		}
		doc.Fold[0].Authors = evil("fold")
		doc.Fold[0].Count, doc.Fold[0].More = "1,234", false
		hostile, _ := json.Marshal(doc)
		undo := serveSnapshot(p, string(hostile))
		defer undo()
		p.rig.take()
		p.open(PhoneShellPath)
		l := p.settled()
		if !online(l) {
			t.Fatalf("hostile: %+v", l)
		}
		var got struct {
			Authors, Subject, Snip, Later *string
			Why, Fold                     bool
			Markup                        int
			Pwned                         string
			Links                         []string
		}
		fold, _ := json.Marshal(evil("fold"))
		if err := p.eval(`(() => {
  const drawn = `+drawnJS+`;
  const row = document.querySelector('#rows li.row');
  const text = (el) => drawn(el) ? el.textContent : null;
  return { authors: text(row.querySelector('.authors')), subject: text(row.querySelector('.subject')), snip: text(row.querySelector('.snip')),
    why: !!document.querySelector('#rows .why'), later: text(document.getElementById('later-n')),
    fold: document.body.textContent.includes(`+string(fold)+`),
    markup: document.querySelectorAll('#rows :is(img, script, link, style, iframe, object, embed), #controls :is(img, script, link, style, iframe, object, embed)').length,
    pwned: typeof window.__pwned,
    links: Array.from(document.querySelectorAll('#rows a'), (a) => a.protocol + a.host + ' ' + a.getAttribute('href')) };
})()`, &got); err != nil {
			t.Fatal(err)
		}
		for _, f := range []struct {
			name string
			got  *string
			want string
		}{{"authors", got.Authors, evil("authors")}, {"subject", got.Subject, evil("subject")}, {"snip", got.Snip, evil("snip")},
			{"Later's count", got.Later, "999+"}} {
			if f.got == nil || *f.got != f.want {
				t.Errorf("%s drawn as %v, want %q", f.name, f.got, f.want)
			}
		}
		if got.Why {
			t.Error("a why-line is drawn")
		}
		if got.Fold {
			t.Error("the fold's authors are drawn")
		}
		if got.Markup != 0 || got.Pwned != "undefined" {
			t.Fatalf("the markup ran: %d elements, __pwned %s", got.Markup, got.Pwned)
		}
		host := strings.TrimPrefix(p.rig.origin, "https://")
		for _, a := range got.Links {
			if !strings.HasPrefix(a, "https:"+host+" /t/") {
				t.Fatalf("a link %q", a)
			}
		}
		p.past(0)
		for _, r := range p.rig.take() {
			if strings.Contains(r.Target, "canary") {
				t.Fatalf("the page asked for %s", r.Target)
			}
		}
		undo()
		// One bad field refuses the whole snapshot: the copy saved before
		// stays, drawn as saved, never as current.
		refusedWhole := func(name string, bad snapshotDoc) {
			t.Helper()
			text, _ := json.Marshal(bad)
			undo := serveSnapshot(p, string(text))
			defer undo()
			p.open(PhoneShellPath)
			l := p.settled()
			if l.Copy != "stored" || len(l.Subjects) == 0 || l.Subjects[0] != evil("subject") || !strings.HasSuffix(l.Line, "couldn't check") ||
				copyNow(p).Sum != hashHex(string(hostile)) {
				t.Fatalf("%s: %+v", name, l)
			}
			if v := p.value(`Array.from(document.querySelectorAll('#rows a'), (a) => a.protocol).filter((x) => x !== 'https:').length`); v != "0" {
				t.Fatalf("%s: %s links not https:", name, v)
			}
			neverCurrent(p, name)
		}
		var withURL snapshotDoc
		json.Unmarshal(hostile, &withURL)
		withURL.Rows[0].Subject, withURL.Rows[0].URL = "A link elsewhere", "javascript:window.__pwned=3"
		refusedWhole("a javascript: url", withURL)
		var withWhy snapshotDoc
		json.Unmarshal(hostile, &withWhy)
		withWhy.Rows[0].Why = &snapWhy{Kind: evil("why"), By: "your rule", Mine: true}
		refusedWhole("a why not in the words", withWhy)
		p.open(PhoneShellPath)
		if l := p.settled(); !online(l) || l.Subjects[0] == evil("subject") {
			t.Fatalf("the server's again: %+v", l)
		}
		noMail(p)
	})

	check("new rows are saved under a finger and drawn only after it lifts", func(t *testing.T, p *shellPhone) {
		b0, _ := p.rig.snapshot()
		seed(p, string(b0), true)
		p.open(PhoneShellPath)
		before := p.settled()
		if !online(before) {
			t.Fatalf("before: %+v", before)
		}
		p.rig.flag(true)
		defer p.rig.flag(false)
		b, doc := p.rig.snapshot()
		p.rig.take()
		_, err := p.d.do("touch", map[string]any{"phase": "start"})
		if err != nil {
			p.skip("the finger (the engine has no touch input)", err)
			return
		}
		n := len(p.history())
		returns(p)
		p.saw("the snapshot asked for", patience, func(r seenReq) bool { return r.Target == PhoneSnapshotPath })
		p.until("the new rows saved under the finger", copyJS, patience, func(v string) bool { return strings.Contains(v, hashHex(string(b))) })
		// The refresh is over: the new rows wait for the finger alone.
		p.settled()
		p.past(0)
		if l := p.launch(); !slices.Equal(l.Rows, before.Rows) || !slices.Equal(l.Subjects, before.Subjects) {
			t.Fatalf("redrawn under a finger: %+v", l)
		}
		for i, e := range p.history()[n:] {
			if !slices.Equal(e.Rows, before.Rows) {
				t.Fatalf("state %d: redrawn under a finger: %+v", n+i, e)
			}
		}
		p.value(`(window.addEventListener('touchend', () => { window.__lifted = performance.now(); }, { capture: true, once: true }), 'ok')`)
		p.do("touch", map[string]any{"phase": "end"})
		p.until("the flag drawn", shellState, patience, func(v string) bool {
			var l launch
			return json.Unmarshal([]byte(v), &l) == nil && online(l) && slices.Equal(l.Rows, classes(doc))
		})
		var lifted float64
		if err := p.eval(`window.__lifted`, &lifted); err != nil || lifted == 0 {
			t.Fatalf("the lift's time: %v %v", lifted, err)
		}
		after := p.history()[n:]
		if !slices.ContainsFunc(after, func(e logEntry) bool { return slices.Equal(e.Rows, classes(doc)) }) {
			t.Fatalf("the new rows never recorded: %+v", after)
		}
		for i, e := range after {
			if !slices.Equal(e.Rows, before.Rows) && e.At < lifted {
				t.Fatalf("state %d drawn at %.1f, before the lift at %.1f: %+v", n+i, e.At, lifted, e)
			}
		}
		noMail(p)
	})

	check("the reset mark changing retires the shell, never under a finger, and the launch after records the new mark and stays", func(t *testing.T, p *shellPhone) {
		b0, _ := p.rig.snapshot()
		seed(p, string(b0), true)
		if v := p.value(`navigator.serviceWorker.register('/phone/push/worker.js', { scope: '/phone/push/', updateViaCache: 'none' }).then(() => 'ok', e => String(e))`); v != `"ok"` {
			t.Fatalf("the push worker: %s", v)
		}
		p.until("the push worker active", `navigator.serviceWorker.getRegistration('/phone/push/').then(r => !!(r && r.active && !r.installing && !r.waiting))`,
			patience, func(v string) bool { return v == "true" })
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
		p.until("the copy drawn before the check-in", `document.documentElement.getAttribute('data-copy')`, patience, func(v string) bool { return v == `"stored"` })
		p.saw("the check-in", patience, toCheckin)
		_, err := p.d.do("touch", map[string]any{"phase": "start"})
		touch := err == nil
		if !touch {
			p.skip("the finger (the engine has no touch input)", err)
		}
		release()
		release = nil
		if touch {
			p.until("the shell's cache gone under the finger", `caches.keys().then(ks => ks.sort())`, patience,
				func(v string) bool { return v == `["`+unrelatedCache+`"]` })
			p.until("the mark forgotten under the finger", recordedJS, patience, func(v string) bool { return v == `"absent"` })
			// Its last step: what is left is the page's going to /.
			p.past(0)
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
		// Past a check-in it might still owe, and its answer.
		p.settled()
		p.past(quiet)
		p.settled()
		p.current()
		if k := p.kept(); k.Path != PhoneShellPath || k.Checkin != "current" || len(k.Caches) != 2 {
			t.Fatalf("the launch after: %+v", k)
		}
	})

	check("no session retires the shell, and / is the gate's", func(t *testing.T, p *shellPhone) {
		b0, _ := p.rig.snapshot()
		seed(p, string(b0), true)
		p.current()
		p.unrelated()
		p.rig.guard.change(func(id *PhoneID) { id.Session = hashHex("another phone's token") })
		defer p.rig.guard.change(func(id *PhoneID) { id.Session = hashHex(phoneToken) })
		p.open(PhoneShellPath)
		p.retired("no session", pushReg)
		// The gate's signin page, in the app: the pairing form shown, the
		// tab's words hidden.
		p.until("the signin page in the app", signinShown, patience, func(v string) bool { return v == `[true,true,true]` })
		p.rig.guard.change(func(id *PhoneID) { id.Session = hashHex(phoneToken) })
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		p.controlledBy(worker)
	})

	check("a shell under the oldest the server supports retires", func(t *testing.T, p *shellPhone) {
		b0, _ := p.rig.snapshot()
		seed(p, string(b0), true)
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
		// Found only once the page has loaded: a version that takes over
		// sooner takes the scripts the page hasn't fetched yet, and leaves
		// it the fallback (docs/phone-local.md, "Known and accepted").
		release := p.rig.holdWorker()
		from := time.Now()
		p.open(PhoneShellPath)
		release()
		p.stages("a shell under the oldest", from)
		p.retired("a shell under the oldest", pushReg)
		p.rig.s.shell.Store(cur)
		p.open(PhoneShellPath)
		p.settled()
		p.current()
		p.controlledBy(worker)
	})

	check("a rollback, the check-in and the worker script both gone from pneu, retires the shell", func(t *testing.T, p *shellPhone) {
		b0, _ := p.rig.snapshot()
		seed(p, string(b0), true)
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

	check("an old icon's launch of / goes on to the shell; a tab and the shell's way back stay on /", func(t *testing.T, p *shellPhone) {
		p.rig.take()
		// Not open: / sends itself on from its head, so its own load may
		// be reported cancelled. Where the page comes to is the check.
		p.navigate("/")
		p.until("the shell after an old icon's launch", `[location.pathname, document.documentElement.hasAttribute('data-admitted'), document.readyState]`, patience,
			func(v string) bool { return v == `["/phone/app/",true,"complete"]` })
		var root bool
		for _, r := range p.rig.take() {
			root = root || r.Method == "GET" && r.Target == "/" && r.Mode == "navigate"
		}
		if !root {
			t.Fatal("the server never saw the launch of /")
		}
		// Not the app: the online list stays.
		p.openOnline("/")
		p.past(0)
		if v := p.value(`[location.pathname, document.documentElement.hasAttribute('data-launch'), !!document.querySelector('main.list')]`); v != `["/",true,true]` {
			t.Fatalf("a tab: %s", v)
		}
		// From the shell to / by a link (same-origin): no mark, no forward.
		p.open(PhoneShellPath)
		p.settled()
		p.value(`(() => { const a = document.createElement('a'); a.href = '/'; document.body.appendChild(a); a.click(); return 'ok'; })()`)
		p.until("the online list from the shell", `[location.pathname, !!document.querySelector('main.list'), document.readyState]`, patience, func(v string) bool { return v == `["/",true,"complete"]` })
		p.past(0)
		if v := p.value(`[location.pathname, document.documentElement.hasAttribute('data-launch')]`); v != `["/",false]` {
			t.Fatalf("from the shell: %s", v)
		}
	})

	check("the pairing pages in a tab are words alone, their stylesheet removed too, and send nothing; in the app the signin page is the pairing form", func(t *testing.T, p *shellPhone) {
		// Paired with a session this browser doesn't carry; then the
		// record as it was (its reset mark the one the shell recorded).
		was, _ := p.rig.guard.Identify(nil)
		p.rig.guard.set(rigRepaired())
		defer p.rig.guard.set(was)
		defer p.rig.guard.handing.Store(false)
		handed := p.rig.guard.handed.Load()
		p.do("standalone", map[string]any{"on": false})
		defer p.do("standalone", map[string]any{"on": true})
		// shown counts what a finger could press: a control or a link
		// that is drawn.
		const shown = `[...document.querySelectorAll('button, input, a, select, textarea')].filter(e => e.getClientRects().length > 0).length`
		tab := func(what, words string) {
			t.Helper()
			p.until(what, `[!!document.querySelector('.in-browser') && !document.querySelector('.in-browser').hidden && document.querySelector('.in-app').hidden,
  !document.documentElement.hasAttribute('data-app'), document.body.textContent.includes(`+strconv.Quote(words)+`)]`,
				patience, func(v string) bool { return v == `[true,true,true]` })
			if v := p.value(shown); v != "0" {
				t.Fatalf("%s: %s pressable", what, v)
			}
			if v := p.value(`(() => { const ls = document.querySelectorAll('link[rel=stylesheet]'); ls.forEach(l => l.remove()); return ls.length; })()`); v != "1" {
				t.Fatalf("%s: %s stylesheets removed", what, v)
			}
			if v := p.value(shown); v != "0" {
				t.Fatalf("%s, its stylesheet removed: %s pressable", what, v)
			}
		}
		p.open("/")
		tab("the signin page in a tab", "This phone pairs through its Home Screen icon. Open pneu from the icon.")
		// Continue in the tab: its handoff cookie, and the handoff page.
		p.rig.guard.armed.Store(true)
		p.value(`(() => { const f = document.createElement('form'); f.method = 'POST'; f.action = '/phone/pair/continue';
  const i = document.createElement('input'); i.name = 'attempt'; i.value = 'a'; f.appendChild(i); document.body.appendChild(f); f.submit(); return 'ok'; })()`)
		p.until("Continue's answer", `[location.pathname, document.readyState]`, patience, func(v string) bool { return v == `["/phone/app/","complete"]` })
		if !p.rig.guard.handing.Load() {
			t.Fatal("Continue made no handoff")
		}
		p.open("/")
		tab("the handoff page in a tab", "Tap Share, then Add to Home Screen, and open pneu from the new icon.")
		p.still(0) // the page's policy may let it ask for nothing
		if n := p.rig.guard.handed.Load(); n != handed {
			t.Fatalf("a tab exchanged the handoff (%d)", n-handed)
		}
		// In the app, with no handoff left: the signin page's pairing form.
		p.rig.guard.handing.Store(false)
		p.do("standalone", map[string]any{"on": true})
		p.open("/")
		p.until("the signin page in the app", signinShown, patience, func(v string) bool { return v == `[true,true,true]` })
	})

	check("pairing again in the app over its old shell hands the session over, and the first GET of the shell with it takes Clear-Site-Data", func(t *testing.T, p *shellPhone) {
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
		if v := p.value(`!!document.querySelector('form[action="/phone/pair"]') && !!document.querySelector('link[rel=manifest]')`); v != "true" {
			t.Fatalf("not the pairing form: %s", v)
		}
		// The terminal confirms the number: the record is paired, with the
		// new session, before the phone presses Continue, and the browser
		// still carries the old cookie. Continue's 303 to the shell's path
		// is the old worker's to answer: its shell finds no session,
		// retires and goes to /, where the gate shows the handoff page,
		// whose script, in the app, sends the handoff; its 303 to the
		// shell reaches the server, the worker gone, with the new session.
		p.rig.guard.set(rigRepaired())
		p.rig.guard.armed.Store(true)
		p.rig.take()
		p.rig.takeCleared()
		p.value(`(() => { const f = document.createElement('form'); f.method = 'POST'; f.action = '/phone/pair/continue';
  const i = document.createElement('input'); i.name = 'attempt'; i.value = 'a'; f.appendChild(i); document.body.appendChild(f); f.submit(); return 'ok'; })()`)
		p.until("the shell after pairing", `[location.pathname, document.documentElement.hasAttribute('data-admitted'), document.documentElement.getAttribute('data-checkin')]`,
			patience, func(v string) bool { return v == `["/phone/app/",true,"current"]` })
		var continued, handed bool
		var landed *seenReq
		for _, r := range p.rig.take() {
			switch {
			case r.Method == "POST" && r.Target == "/phone/pair/continue":
				continued = true
				if !r.Cookie || r.Cookie2 {
					t.Fatalf("the press: %+v", r)
				}
			case r.Method == "POST" && r.Target == PhoneHandoffPath:
				handed = continued
				if r.Cookie2 {
					t.Fatalf("the handoff: %+v", r)
				}
			case handed && landed == nil && r.Method == "GET" && r.Target == PhoneShellPath:
				landed = &r
			case r.Cookie2 && !handed:
				t.Fatalf("the new session before the handoff: %+v", r)
			}
		}
		if !handed || landed == nil || landed.Mode != "navigate" || !landed.Cookie2 || landed.Cookie {
			t.Fatalf("continued %v, handed %v, then %+v", continued, handed, landed)
		}
		if id := p.rig.guard.continued.Load(); id == nil || *id != rigRepaired() {
			t.Fatalf("Continue was asked as %+v", id)
		}
		if n, r, h := p.rig.guard.arms.Load(), p.rig.guard.refused.Load(), p.rig.guard.handed.Load(); n != 1 || r != 0 || h != 1 {
			t.Fatalf("%d arms, %d refused, %d handed, for the first press", n, r, h)
		}
		if p.rig.guard.handing.Load() {
			t.Fatal("the handoff is still live once the session was seen")
		}
		if got, want := p.rig.takeCleared(), []string{`GET /phone/app/ "cache", "storage"`}; !slices.Equal(got, want) {
			t.Fatalf("answered with Clear-Site-Data: %q", got)
		}
		if v := p.value(`fetch('/phone/checkin', { cache: 'no-store' }).then(r => r.json()).then(j => j.session + ' ' + j.reset)`); v != strconv.Quote("true "+rigMarkPair) {
			t.Fatalf("the session after: %s", v)
		}
		// What the clearing took: localStorage, the unrelated cache and
		// the push registration; the shell, admitted after it, registered
		// and recorded its own again.
		var local, cs, rec string
		var regs []string
		for end := time.Now().Add(patience); ; time.Sleep(200 * time.Millisecond) {
			local, cs, rec, regs = p.value(`localStorage.getItem('pneu-c4')`), p.value(`caches.keys()`), p.value(recordedJS), p.registrations()
			if local == "null" && !strings.Contains(cs, "pneu-c4") && rec == strconv.Quote(rigMarkPair) && slices.Equal(regs, []string{shellReg}) || time.Now().After(end) {
				break
			}
		}
		t.Logf("note: %s, after the shell's GET with the new session: localStorage %s, caches %s, the recorded mark %s, registrations %v", engine, local, cs, rec, regs)
		if local != "null" || strings.Contains(cs, "pneu-c4") || rec != strconv.Quote(rigMarkPair) || !slices.Equal(regs, []string{shellReg}) {
			t.Fatalf("%s: localStorage %s, caches %s, mark %s, registrations %v", engine, local, cs, rec, regs)
		}
		// The guard refuses an arm for any record but the one it holds,
		// and a second for that one, as the daemon does: the old
		// session's, a pairing record's, the new pairing's again.
		for _, id := range []PhoneID{rigPaired(), pairingPhone().id, rigRepaired()} {
			p.rig.guard.ArmClearSite(id)
		}
		if n, r := p.rig.guard.arms.Load(), p.rig.guard.refused.Load(); n != 1 || r != 3 {
			t.Fatalf("%d arms, %d refused, after arming the old session, a pairing and the new pairing again", n, r)
		}
		// A second press of each, carrying the new session (from this page
		// a fetch): each goes on to the shell, nothing armed, nothing
		// cleared.
		p.rig.guard.armed.Store(true)
		p.rig.take()
		for _, path := range []string{"/phone/pair/continue", PhoneHandoffPath} {
			body := "new URLSearchParams('attempt=a')"
			if path == PhoneHandoffPath {
				body = "''"
			}
			if v := p.value(`(localStorage.setItem('pneu-c4', 'y'), fetch('` + path + `', { method: 'POST', body: ` + body + `, redirect: 'manual' })).then(r => r.type)`); v != `"opaqueredirect"` {
				t.Fatalf("the second press of %s: %s", path, v)
			}
			p.saw("the second press", patience, func(r seenReq) bool { return r.Method == "POST" && r.Target == path && r.Cookie2 })
		}
		p.openOnline("/")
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
	testslot.Browser(t, 1) // for the run inside, which takes none
	cmd := exec.Command("unshare", append(ns, self, "-test.run", "^TestShellWorkerBrowser$", "-test.count", "1", "-test.v", "-test.timeout", "20m")...)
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
	// /dev/shm too, as run.sh: broadwayd leaves its segments behind, and
	// this one goes with the namespace.
	if err := syscall.Mount("tmpfs", "/dev/shm", "tmpfs", 0, ""); err != nil {
		t.Fatalf("a /dev/shm of its own: %v", err)
	}
	if _, err := os.Stat(os.TempDir()); err != nil {
		t.Fatalf("TMPDIR is under /dev/shm, which the WebKit run replaces: set another (%v)", err)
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
	for end := time.Now().Add(patience); ; time.Sleep(50 * time.Millisecond) {
		blog.mu.Lock()
		said := blog.w.(*strings.Builder).String()
		blog.mu.Unlock()
		if strings.Contains(said, "Listening on") {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("broadwayd never listened: %s", said)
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
