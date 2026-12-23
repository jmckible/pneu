package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/remote"
	"github.com/jmckible/pneu/internal/teststand"
)

// stdinRun runs `pneu account <verb> --stdin` on req and parses every
// line it wrote as a client would. auth's stdin stays open, as a client
// keeps it for the callback.
func stdinRun(t *testing.T, verb, req string) ([]remote.Event, error) {
	t.Helper()
	var out bytes.Buffer
	var in io.Reader = strings.NewReader(req)
	if verb == "auth" {
		pr, pw := io.Pipe()
		go pw.Write([]byte(req + "\n"))
		defer pw.Close()
		in = pr
	}
	err := accountStdin(remote.Verb(verb), in, &out)
	return parseAll(t, out.Bytes()), err
}

func parseAll(t *testing.T, b []byte) []remote.Event {
	t.Helper()
	var evs []remote.Event
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if line == "" {
			continue
		}
		e, err := remote.ParseEvent([]byte(line))
		if err != nil {
			t.Fatalf("the server wrote a line its client refuses: %q: %v", line, err)
		}
		evs = append(evs, e)
	}
	return evs
}

func lastEvent(evs []remote.Event) remote.Event {
	if len(evs) == 0 {
		return remote.Event{}
	}
	return evs[len(evs)-1]
}

func texts(evs []remote.Event) string {
	var b strings.Builder
	for _, e := range evs {
		b.WriteString(e.Kind + ":" + e.Text + e.URL + "\n")
	}
	return b.String()
}

// The server's half end to end: add with an OAuth client sent as JSON,
// status, and auth whose consent URL comes back as an event and is never
// opened on the server (consentOpen "print").
func TestAccountStdin(t *testing.T) {
	home := sandbox(t)
	marker := filepath.Join(home, "xdg-open-ran")
	bin := filepath.Dir(must(exec.LookPath("gmi")))
	os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755)

	clean, _ := gmi.CleanClientSecret([]byte(clientJSON))
	req := `{"name":"work","address":"me@work.example","fullName":"Pat Doe","clientSecret":` + strconv.Quote(string(clean)) + `}`
	evs, err := stdinRun(t, "add", req)
	if err != nil || lastEvent(evs).Kind != remote.Result {
		t.Fatalf("add: %v\n%s", err, texts(evs))
	}
	if fi, err := os.Stat(filepath.Join(home, ".config", "pneu", "work", "client_secret.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("client secret: %v %v", fi, err)
	}
	if !strings.Contains(texts(evs), "progress:Next: pneu account auth work") {
		t.Errorf("add said:\n%s", texts(evs))
	}

	evs, err = stdinRun(t, "auth", `{"name":"work","force":false,"consentOpen":"print"}`)
	if err != nil || lastEvent(evs).Kind != remote.Result {
		t.Fatalf("auth: %v\n%s", err, texts(evs))
	}
	var urls []string
	for _, e := range evs {
		if e.Kind == remote.Consent {
			urls = append(urls, e.URL)
		}
	}
	if len(urls) != 1 || !gmi.ValidConsentURL(urls[0]) {
		t.Errorf("consent URLs %q", urls)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("xdg-open ran on the server")
	}
	if gmi.FileState(filepath.Join(home, "mail", "work", "gmail")) != gmi.StateNeedsPull {
		t.Error("auth didn't authorize")
	}

	evs, err = stdinRun(t, "status", `{"name":"work"}`)
	if err != nil || lastEvent(evs).Kind != remote.Result || !strings.Contains(texts(evs), "progress:work") {
		t.Errorf("status: %v\n%s", err, texts(evs))
	}
	evs, err = stdinRun(t, "status", `{"name":"nope"}`)
	if !errors.As(err, new(reported)) || lastEvent(evs) != (remote.Event{Kind: remote.Error, Text: "no such account"}) {
		t.Errorf("status of no account: %v\n%s", err, texts(evs))
	}
}

// Requests that aren't exactly a verb's shape are refused before anything
// is done, with one error event.
func TestAccountStdinStrict(t *testing.T) {
	home := sandbox(t)
	cfg := filepath.Join(home, ".config", "pneu", "config.json")
	ok := `{"name":"work","address":"me@work.example","fullName":"","clientSecret":""}`
	for name, req := range map[string]string{
		"oversize":     `{"name":"work","address":"me@work.example","fullName":"","clientSecret":"` + strings.Repeat("a", remote.MaxRequest) + `"}`,
		"unknown key":  strings.Replace(ok, `"fullName"`, `"fullname":"","fullName"`, 1),
		"duplicate":    strings.Replace(ok, `"name":"work"`, `"name":"work","name":"home"`, 1),
		"case variant": strings.Replace(ok, `"name"`, `"Name"`, 1),
		"trailing":     ok + `{}`,
		"trailing txt": ok + "\nrm -rf ~",
		"missing":      `{"name":"work","address":"me@work.example","fullName":""}`,
		"not json":     `name=work`,
		"bad name":     strings.Replace(ok, `"work"`, `"../x"`, 1),
		"bad secret":   strings.Replace(ok, `"clientSecret":""`, `"clientSecret":"{\"web\":{}}"`, 1),
		"newline name": strings.Replace(ok, `"fullName":""`, `"fullName":"x\n[database]\npath=/"`, 1),
	} {
		evs, err := stdinRun(t, "add", req)
		if !errors.As(err, new(reported)) || len(evs) == 0 || lastEvent(evs).Kind != remote.Error {
			t.Errorf("%s: %v\n%s", name, err, texts(evs))
		}
		if _, err := os.Stat(cfg); err == nil {
			t.Fatalf("%s: a refused request wrote the config", name)
		}
	}
	for verb, req := range map[string]string{
		"auth":   `{"name":"work","force":false,"consentOpen":"xdg-open"}`,
		"gmi":    `{}`,
		"peer":   `{}`,
		"status": `{"name":"work","extra":1}`,
	} {
		if evs, err := stdinRun(t, verb, req); !errors.As(err, new(reported)) || lastEvent(evs).Kind != remote.Error {
			t.Errorf("%s: %v\n%s", verb, err, texts(evs))
		}
	}
	// A client's config refuses the server's side outright.
	os.MkdirAll(filepath.Dir(cfg), 0o700)
	os.WriteFile(cfg, []byte(`{"port":7317,"server":{"ssh":"server","node":"nSERVER1CNTRL","port":7320}}`), 0o600)
	evs, err := stdinRun(t, "status", `{"name":""}`)
	if !errors.As(err, new(reported)) || !strings.Contains(lastEvent(evs).Text, "client of server") {
		t.Errorf("on a client: %v\n%s", err, texts(evs))
	}
}

// A client that goes away while lieer waits on consent: the heartbeat's
// write fails, or its stdin ends before a callback came, and lieer's whole
// group is interrupted, so the account's lock and port 8080 aren't held
// for the full wait. lieer here is a stand-in that waits without a port,
// so no other test's 8080 gets in the way.
func TestAccountStdinClientGone(t *testing.T) {
	home := sandbox(t)
	secret := filepath.Join(t.TempDir(), "client.json")
	os.WriteFile(secret, []byte(clientJSON), 0o644)
	if _, err := capture(t, func() error { return account([]string{"add", "work", "me@work.example", "--client-secret", secret}) }); err != nil {
		t.Fatal(err)
	}
	pids := filepath.Join(home, "pids")
	bin := filepath.Dir(must(exec.LookPath("gmi")))
	os.Remove(filepath.Join(bin, "gmi"))
	// lieer, and a descendant of it that ignores SIGINT (Z1).
	kidFile := filepath.Join(home, "kid")
	kin := newKin(t)
	os.WriteFile(filepath.Join(bin, "gmi"), []byte(`#!/bin/sh
`+kin.join()+`
echo $$ >> '`+pids+`'
sh -c 'trap "" INT; echo $$ > "$0.tmp"; mv "$0.tmp" "$0"; exec sleep 60' '`+kidFile+`' &
`+teststand.Loop("[ ! -s "+teststand.Quote(kidFile)+" ]")+`
echo "Please visit this URL to authorize this application: https://accounts.google.com/o/oauth2/auth?state=abc"
trap 'exit 1' INT
`+teststand.Idle()+`
`), 0o755)
	oldBeat, oldWait, oldGrace := heartbeat, consentWait, groupGrace
	// The wait's own limit is far off, so only the client's going ends it.
	heartbeat, consentWait, groupGrace = 20*time.Millisecond, 8*time.Second, 300*time.Millisecond
	t.Cleanup(func() { heartbeat, consentWait, groupGrace = oldBeat, oldWait, oldGrace })
	req := `{"name":"work","force":false,"consentOpen":"print"}` + "\n"
	gmiDir := filepath.Join(home, "mail", "work", "gmail")
	for _, how := range []string{"heartbeat", "stdin"} {
		os.Remove(pids)
		pr, pw := io.Pipe()
		go pw.Write([]byte(req))
		w := &goneAfter{}
		if how == "stdin" {
			w.onConsent = func() { pw.Close() }
			w.keep = true
		}
		start := time.Now()
		err := accountStdin(remote.Auth, pr, w)
		pw.Close()
		if !errors.As(err, new(reported)) || !strings.Contains(err.Error(), "went away") {
			t.Errorf("%s: err = %v\n%s", how, err, w.String())
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s: took %v", how, d)
		}
		if !ran(pids) || !ran(kidFile) || kin.alive() {
			t.Errorf("%s: lieer ran %v, its descendant %v; still running %v", how, ran(pids), ran(kidFile), kin.alive())
		}
		os.Remove(kidFile)
		release, err := gmi.Lock(gmi.DefaultLockPath(gmiDir), 100*time.Millisecond, nil)
		if err != nil {
			t.Errorf("%s: the account's lock is still held: %v", how, err)
		} else {
			release()
		}
	}
}

// kin is a stand-in and all it starts, which a test asks after without a
// pid: by the time it asks, a pid may be another process's. Each holds a
// FIFO open for writing, inherited from the first, and the kernel closes it
// as the process dies.
type kin struct {
	t    *testing.T
	fifo string
}

func newKin(t *testing.T) kin {
	t.Helper()
	k := kin{t, filepath.Join(t.TempDir(), "kin")}
	if err := syscall.Mkfifo(k.fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	return k
}

// join is the shell line that makes a script, and what it then starts, kin.
func (k kin) join() string { return "exec 9<>'" + k.fifo + "'" }

// alive is whether any is, at this moment.
func (k kin) alive() bool {
	k.t.Helper()
	fd, err := syscall.Open(k.fifo, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		k.t.Error(err)
		return true
	}
	defer syscall.Close(fd)
	// Nothing is ever written: EOF with no writer left, EAGAIN with one.
	n, err := syscall.Read(fd, make([]byte, 1))
	if err != nil && err != syscall.EAGAIN {
		k.t.Error(err)
	}
	return n != 0 || err != nil
}

// ran is whether a stand-in wrote its pid to file: it did run.
func ran(file string) bool {
	b, _ := os.ReadFile(file)
	return len(strings.TrimSpace(string(b))) > 0
}

// goneAfter takes writes until the consent URL's, then fails as a closed
// pipe would; keep: it goes on taking them, and onConsent runs instead.
type goneAfter struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	gone      bool
	keep      bool
	onConsent func()
}

func (g *goneAfter) Write(b []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gone && !g.keep {
		return 0, io.ErrClosedPipe
	}
	if !g.gone && bytes.Contains(b, []byte(`"consent-url"`)) {
		g.gone = true
		if g.onConsent != nil {
			g.onConsent()
		}
	}
	return g.buf.Write(b)
}

func (g *goneAfter) String() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.String()
}

// fakeConsentGmi is a gmi that announces a consent URL and waits for done
// to exist, as lieer waits on its callback.
func fakeConsentGmi(t *testing.T) (done string) {
	t.Helper()
	bin := t.TempDir()
	done = filepath.Join(t.TempDir(), "done")
	os.WriteFile(filepath.Join(bin, "gmi"), []byte(`#!/bin/sh
echo "Please visit this URL to authorize this application: https://accounts.google.com/o/oauth2/auth?state=abc&redirect_uri=http%3A%2F%2Flocalhost%3A8080%2F"
`+teststand.Until(done)+`
`), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return done
}

// lieerGot is what fakeLieer was asked for.
type lieerGot struct {
	asked chan struct{} // closed at the first request
	mu    sync.Mutex
	n     int
	uri   string
	host  string
}

func (g *lieerGot) request() (uri, host string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.uri, g.host
}

func (g *lieerGot) requests() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.n
}

// fakeLieer is lieer's consent server: it records what it's asked and lets
// the fake gmi finish.
func fakeLieer(t *testing.T, done string) *lieerGot {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &lieerGot{asked: make(chan struct{})}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.uri, g.host = r.RequestURI, r.Host
		if g.n++; g.n == 1 {
			close(g.asked)
		}
		g.mu.Unlock()
		io.WriteString(w, "The authentication flow has completed.")
		os.WriteFile(done, nil, 0o600)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	old := lieerCallback
	lieerCallback = ln.Addr().String()
	t.Cleanup(func() { lieerCallback = old })
	return g
}

// consentWith runs eventOut.consent with line fed to the client's stdin
// once the consent URL is out.
func consentWith(t *testing.T, line string) (error, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	defer pw.Close()
	w := &goneAfter{keep: true, onConsent: func() { go pw.Write([]byte(line)) }}
	o := &eventOut{w: w, c: ctx, cancel: cancel, callback: make(chan url.Values, 1)}
	go o.readCallback(bufio.NewReader(pr))
	err := o.consent(t.TempDir(), "", nil, "auth", "-c", "x")
	return err, w.String()
}

const callbackQuery = "state=abc&code=4%2F0Ad&scope=https%3A%2F%2Fmail.google.com%2F&authuser=0"

// wantReplay fails unless lieer was asked once, for query rebuilt
// from its allowlisted keys, with the Host the browser's redirect had.
func (g *lieerGot) wantReplay(t *testing.T, query string) {
	t.Helper()
	q, _ := url.ParseQuery(query)
	if uri, host := g.request(); g.requests() != 1 || uri != "/?"+q.Encode() || host != "localhost:8080" {
		t.Errorf("lieer got %d requests, the last %q (Host %q)", g.requests(), uri, host)
	}
}

// The callback line is replayed to lieer's loopback as GET /?<query>;
// anything else ends the consent and lieer with it.
func TestConsentReplay(t *testing.T) {
	got := fakeLieer(t, fakeConsentGmi(t))
	err, out := consentWith(t, string(remote.CallbackLine(callbackQuery)))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got.wantReplay(t, callbackQuery)
	if !strings.Contains(out, `"consent-url"`) {
		t.Errorf("no consent URL event:\n%s", out)
	}
}

func TestConsentReplayRefusals(t *testing.T) {
	for name, line := range map[string]string{
		"extra key":        `{"callback":"state=abc&code=c&next=https://evil.example"}` + "\n",
		"extra field":      `{"callback":"state=abc&code=c","x":""}` + "\n",
		"not json":         "state=abc&code=c\n",
		"no state":         `{"callback":"code=c"}` + "\n",
		"oversized":        `{"callback":"state=abc&code=` + strings.Repeat("a", remote.MaxCallback) + `"}` + "\n",
		"no newline, huge": strings.Repeat("a", 3*remote.MaxCallback),
	} {
		got := fakeLieer(t, fakeConsentGmi(t))
		start := time.Now()
		err, out := consentWith(t, line)
		if err == nil || !strings.Contains(err.Error(), "callback") || time.Since(start) > 7*time.Second {
			t.Errorf("%s: %v (%v)\n%s", name, err, time.Since(start), out)
		}
		if uri, _ := got.request(); uri != "" {
			t.Errorf("%s: relayed %q", name, uri)
		}
	}
}

// A callback that came before the consent URL began to go out isn't this
// consent's, even when the URL is out by the time consent looks at it: the
// line is read before gmi starts, and handed over once the URL is written.
func TestConsentCallbackBeforeURL(t *testing.T) {
	got := fakeLieer(t, fakeConsentGmi(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gate := &urlGate{writing: make(chan struct{}), outcome: make(chan error, 1)}
	gate.outcome <- nil
	read := make(chan url.Values, 1)
	o := &eventOut{w: gate, c: ctx, cancel: cancel, callback: read}
	o.readCallback(bufio.NewReader(bytes.NewReader(remote.CallbackLine(callbackQuery))))
	handed := make(chan url.Values, 1)
	o.callback = handed
	go func() {
		select {
		case <-gate.writing:
		case <-ctx.Done():
			return
		}
		o.mu.Lock() // the URL's write is over
		o.mu.Unlock()
		handed <- <-read
	}()
	if err := o.consent(t.TempDir(), "", nil, "auth", "-c", "x"); err == nil || !strings.Contains(err.Error(), "before the consent URL") {
		t.Errorf("err = %v", err)
	}
	if uri, _ := got.request(); uri != "" {
		t.Errorf("relayed %q", uri)
	}
}

// A consent URL that is announced but queued behind another event's write
// hasn't begun to go out: a callback read then is refused.
func TestConsentCallbackURLQueued(t *testing.T) {
	got := fakeLieer(t, fakeConsentGmi(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	beat := &beatGate{writing: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(beat.release) })
	o := &eventOut{w: beat, c: ctx, cancel: cancel, callback: make(chan url.Values, 1)}
	go o.emit(remote.Event{Kind: remote.Waiting})
	<-beat.writing // the heartbeat holds the output lock
	ended := make(chan error, 1)
	dir := t.TempDir()
	go func() { ended <- o.consent(dir, "", nil, "auth", "-c", "x") }()
	defer func() { cancel(); release(); <-ended }()
	waitURLQueued(t)
	o.readCallback(bufio.NewReader(bytes.NewReader(remote.CallbackLine(callbackQuery))))
	release()
	err := <-ended
	ended <- err
	if err == nil || !strings.Contains(err.Error(), "before the consent URL") {
		t.Errorf("err = %v", err)
	}
	if uri, _ := got.request(); uri != "" {
		t.Errorf("relayed %q", uri)
	}
}

// beatGate holds the first heartbeat's write: it closes writing when that
// write begins, and the write returns once release is closed.
type beatGate struct{ writing, release chan struct{} }

func (g *beatGate) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte(`"waiting"`)) {
		close(g.writing)
		<-g.release
	}
	return len(b), nil
}

// waitURLQueued returns once the goroutine reading gmi's output is parked
// on a mutex: with the output lock held, that is the consent URL's event
// waiting for it. The runtime's own account of its goroutines is the only
// thing that says so.
func waitURLQueued(t *testing.T) {
	t.Helper()
	buf := make([]byte, 1<<20)
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			state, _, _ := strings.Cut(g, "\n")
			if strings.Contains(state, "[sync.Mutex.Lock") && strings.Contains(g, "(*consentOpener).Write") {
				return
			}
		}
	}
	t.Fatal("the consent URL never came to wait for the output lock")
}

// urlGate holds the consent URL's write: it closes writing when that write
// begins, and the write returns what outcome gives it.
type urlGate struct {
	writing chan struct{}
	outcome chan error
}

func (g *urlGate) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte(`"consent-url"`)) {
		close(g.writing)
		if err := <-g.outcome; err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

// lateDone is a context whose end a select can't see until something has
// asked Err: of an end and another event both ready, the select took the
// other, as it may. bound ends the wait of a consent that never asks.
type lateDone struct {
	context.Context
	asked atomic.Bool
	bound context.Context
}

func (c *lateDone) Done() <-chan struct{} {
	if c.asked.Load() {
		return c.Context.Done()
	}
	return c.bound.Done()
}

func (c *lateDone) Err() error {
	c.asked.Store(true)
	return c.Context.Err()
}

// A callback that comes while the consent URL's write is in flight waits
// for its outcome, and is replayed only if the write succeeded and the
// client is still there.
func TestConsentCallbackDuringURLWrite(t *testing.T) {
	const laterQuery = "state=abc&code=later"
	for _, c := range []struct {
		name string
		// again: a second callback (no client can send it) is handed over
		// during the write. It's taken only once consent is done with the
		// first, so by then a replay that didn't wait has reached lieer.
		again   bool
		outcome error
		// gone: the client goes before the write ends, and consent sees the
		// write's success first (lateDone).
		gone  bool
		query string // replayed, once
		want  string // the error, when nothing is
	}{
		{name: "written", query: callbackQuery},
		{name: "written, after a second callback", again: true, query: laterQuery},
		// emit ends the command's context on a failed write; here it
		// doesn't, so only the outcome holds the callback back.
		{name: "failed", again: true, outcome: io.ErrClosedPipe, want: "the client went away"},
		{name: "written, the client gone", gone: true, want: "the client went away"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := fakeLieer(t, fakeConsentGmi(t))
			oldWait, oldContext := consentWait, consentContext
			t.Cleanup(func() { consentWait, consentContext = oldWait, oldContext })
			consentWait = 30 * time.Second // a callback that's lost fails the test, not the suite
			if c.gone {
				consentContext = func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
					ctx, cancel := oldContext(ctx, d)
					bound, stop := context.WithTimeout(context.Background(), d)
					return &lateDone{Context: ctx, bound: bound}, func() { cancel(); stop() }
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			gate := &urlGate{writing: make(chan struct{}), outcome: make(chan error, 1)}
			// Unbuffered: a send returns once consent has taken the callback.
			o := &eventOut{w: gate, c: ctx, cancel: cancel, callback: make(chan url.Values)}
			if c.outcome != nil {
				o.cancel = func() {}
			}
			ended := make(chan error, 1)
			dir := t.TempDir()
			go func() { ended <- o.consent(dir, "", nil, "auth", "-c", "x") }()
			// However this ends, the write and consent do before the cleanups.
			finish := func(outcome error) error {
				select {
				case gate.outcome <- outcome:
				default:
				}
				err := <-ended
				ended <- err
				return err
			}
			defer func() { cancel(); finish(io.ErrClosedPipe) }()

			select {
			case <-gate.writing:
			case err := <-ended:
				ended <- err
				t.Fatalf("ended before the URL: %v", err)
			}
			o.readCallback(bufio.NewReader(bytes.NewReader(remote.CallbackLine(callbackQuery))))
			if c.again {
				q, _ := url.ParseQuery(laterQuery)
				select {
				case o.callback <- q:
				case <-got.asked:
				case err := <-ended:
					ended <- err
					t.Fatalf("ended with the URL's write in flight: %v", err)
				case <-time.After(20 * time.Second): // consent can't end while the write holds emit
					t.Fatal("consent stopped waiting with the URL's write in flight")
				}
			}
			if n := got.requests(); n != 0 {
				t.Fatalf("replayed with the URL's write in flight")
			}
			if c.gone {
				cancel()
			}
			err := finish(c.outcome)
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				got.wantReplay(t, c.query)
				return
			}
			if err == nil || err.Error() != c.want {
				t.Errorf("err = %v, want %q", err, c.want)
			}
			if uri, _ := got.request(); uri != "" {
				t.Errorf("relayed %q", uri)
			}
		})
	}
}

// Past the stream's bounds the consent URL isn't written, and emit says so:
// a nil would let a callback through.
func TestConsentURLPastBounds(t *testing.T) {
	var out bytes.Buffer
	o := &eventOut{w: &out, cancel: func() {}, n: remote.MaxEvents - 1}
	if err := o.emit(remote.Event{Kind: remote.Consent, URL: consentURL}); !errors.Is(err, errNoRoom) || out.Len() != 0 {
		t.Errorf("err = %v, wrote %q", err, out.String())
	}
}

// And the consent ends saying so, not that its client went away: the
// client is there, and never asked lieer anything.
func TestConsentURLPastBoundsEnds(t *testing.T) {
	got := fakeLieer(t, fakeConsentGmi(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	o := &eventOut{w: &out, c: ctx, cancel: cancel, callback: make(chan url.Values, 1), n: remote.MaxEvents - 1}
	err := o.consent(t.TempDir(), "", nil, "auth", "-c", "x")
	if !errors.Is(err, errNoRoom) || out.Len() != 0 || got.requests() != 0 {
		t.Errorf("err = %v, wrote %q, lieer asked %d times", err, out.String(), got.requests())
	}
}

// Y3: the token check (`gmi pull -t`) holds the account's lock, so it runs
// under the client's context in a group of its own, with its own bound: a
// client gone, or no answer in verifyWait, kills it and frees the lock.
func TestAccountStdinVerifyStalled(t *testing.T) {
	home := sandbox(t)
	secret := filepath.Join(t.TempDir(), "client.json")
	os.WriteFile(secret, []byte(clientJSON), 0o644)
	if _, err := capture(t, func() error { return account([]string{"add", "work", "me@work.example", "--client-secret", secret}) }); err != nil {
		t.Fatal(err)
	}
	if _, err := capture(t, func() error { return account([]string{"auth", "work"}) }); err != nil {
		t.Fatal(err)
	}
	// Now a gmi whose label listing never answers; it records its pid.
	pids := filepath.Join(home, "pids")
	bin := filepath.Dir(must(exec.LookPath("gmi")))
	// A new file, not a write over the stub: its old inode may still be
	// mapped (ETXTBSY) by a gmi that's just exiting.
	if err := os.Remove(filepath.Join(bin, "gmi")); err != nil {
		t.Fatal(err)
	}
	kin := newKin(t)
	if err := os.WriteFile(filepath.Join(bin, "gmi"), []byte("#!/bin/sh\n"+kin.join()+"\necho $$ >> '"+pids+"'\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldBeat, oldVerify := heartbeat, verifyWait
	t.Cleanup(func() { heartbeat, verifyWait = oldBeat, oldVerify })
	gmiDir := filepath.Join(home, "mail", "work", "gmail")
	req := `{"name":"work","force":false,"consentOpen":"print"}` + "\n"
	for _, c := range []struct {
		how    string
		verify time.Duration
		want   string
	}{
		{"client gone", time.Minute, "canceled"},
		{"no answer", 300 * time.Millisecond, "no answer from Gmail"},
	} {
		os.Remove(pids)
		heartbeat, verifyWait = 50*time.Millisecond, c.verify
		pr, pw := io.Pipe()
		go pw.Write([]byte(req))
		var out io.Writer = &bytes.Buffer{}
		if c.how == "client gone" {
			// Gone once the check has started: only the heartbeat can tell.
			out = &failWhen{pids: pids, log: &bytes.Buffer{}}
		}
		start := time.Now()
		err := accountStdin(remote.Auth, pr, out)
		pw.Close()
		if !errors.As(err, new(reported)) || !strings.Contains(err.Error(), c.want) || time.Since(start) > 10*time.Second {
			t.Errorf("%s: %v after %v\n%s", c.how, err, time.Since(start), fmt.Sprint(out.(fmt.Stringer)))
		}
		if !ran(pids) {
			t.Fatalf("%s: gmi never ran", c.how)
		}
		if kin.alive() {
			t.Errorf("%s: gmi pull -t still running", c.how)
		}
		release, err := gmi.Lock(gmi.DefaultLockPath(gmiDir), 100*time.Millisecond, nil)
		if err != nil {
			t.Errorf("%s: the account's lock is still held: %v", c.how, err)
		} else {
			release()
		}
	}
}

// failWhen fails every write once the pids file exists: the client went
// away after gmi started.
type failWhen struct {
	pids string
	log  *bytes.Buffer
}

func (f *failWhen) String() string { return f.log.String() }

func (f *failWhen) Write(b []byte) (int, error) {
	if _, err := os.Stat(f.pids); err == nil {
		return 0, io.ErrClosedPipe
	}
	return f.log.Write(b)
}

// Z1: a descendant of gmi that ignores SIGINT outlives the leader; the
// group is killed whole, and the account's lock is free only once it's
// gone.
func TestGroupOutlivedByDescendant(t *testing.T) {
	home := sandbox(t)
	secret := filepath.Join(t.TempDir(), "client.json")
	os.WriteFile(secret, []byte(clientJSON), 0o644)
	if _, err := capture(t, func() error { return account([]string{"add", "work", "me@work.example", "--client-secret", secret}) }); err != nil {
		t.Fatal(err)
	}
	if _, err := capture(t, func() error { return account([]string{"auth", "work"}) }); err != nil {
		t.Fatal(err)
	}
	kidFile := filepath.Join(home, "kid")
	bin := filepath.Dir(must(exec.LookPath("gmi")))
	os.Remove(filepath.Join(bin, "gmi"))
	// The leader exits on SIGINT; its background child ignores it (and a
	// non-interactive sh starts it with SIGINT ignored anyway).
	kin := newKin(t)
	os.WriteFile(filepath.Join(bin, "gmi"), []byte(`#!/bin/sh
`+kin.join()+`
sh -c 'trap "" INT; echo $$ > "$0.tmp"; mv "$0.tmp" "$0"; exec sleep 60' '`+kidFile+`' &
trap 'exit 1' INT
`+teststand.Idle()+`
`), 0o755)
	oldBeat, oldGrace := heartbeat, groupGrace
	heartbeat, groupGrace = 50*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { heartbeat, groupGrace = oldBeat, oldGrace })

	// Another taker of the lock notes whether the descendant still lives
	// when it gets it.
	lockPath := gmi.DefaultLockPath(filepath.Join(home, "mail", "work", "gmail"))
	kidAlive := make(chan bool, 1)
	go func() {
		for {
			if _, err := os.Stat(kidFile); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		release, err := gmi.Lock(lockPath, 30*time.Second, nil)
		if err != nil {
			kidAlive <- true
			return
		}
		kidAlive <- kin.alive()
		release()
	}()
	pr, pw := io.Pipe()
	go pw.Write([]byte(`{"name":"work","force":false,"consentOpen":"print"}` + "\n"))
	out := &failWhen{pids: kidFile, log: &bytes.Buffer{}} // gone once the kid runs
	err := accountStdin(remote.Auth, pr, out)
	pw.Close()
	if !errors.As(err, new(reported)) {
		t.Errorf("err = %v\n%s", err, out)
	}
	select {
	case alive := <-kidAlive:
		if alive {
			t.Error("the lock was free while gmi's descendant still ran")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the lock never came free")
	}
	if !ran(kidFile) || kin.alive() {
		t.Errorf("the descendant ran %v; still running %v", ran(kidFile), kin.alive())
	}
}
