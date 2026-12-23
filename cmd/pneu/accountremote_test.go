package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/remote"
	"github.com/jmckible/pneu/internal/testmail/testport"
)

const consentURL = "https://accounts.google.com/o/oauth2/auth?client_id=1-x.apps.googleusercontent.com&redirect_uri=http%3A%2F%2Flocalhost%3A8080%2F&response_type=code&state=abc"

// wantArgv is the exact argv each verb's ssh must get: pairing's options
// (no forwarding of any kind, consent included), "--", the target, the
// verb's fixed remote command.
func wantArgv(verb, target string) string {
	return "-T|-o|ForwardAgent=no|-o|ForwardX11=no|-o|ClearAllForwardings=yes|-o|ControlPath=none|-o|PermitLocalCommand=no|--|" + target + "|" + `PATH="$HOME/.local/bin:$PATH" exec pneu account ` + verb + ` --stdin`
}

// acctSSH is an ssh stand-in: argv must be exactly verb's (else exit 99).
// It saves the request line, writes stderr's file to stderr, plays
// stdout's file; then, if stdout2's file isn't empty, reads one more line
// (the callback) into callback and plays stdout2; and exits with exit.
// Each run appends its first argument to the log.
type acctSSH struct {
	bin, dir string
}

func newFakeAccountSSH(t *testing.T, verb, target, stdout, stderr string, exit int) acctSSH {
	return newFakeAuthSSH(t, verb, target, stdout, "", stderr, exit)
}

func newFakeAuthSSH(t *testing.T, verb, target, stdout, stdout2, stderr string, exit int) acctSSH {
	t.Helper()
	dir := t.TempDir()
	f := acctSSH{bin: filepath.Join(dir, "ssh"), dir: dir}
	for name, body := range map[string]string{"stdout": stdout, "stdout2": stdout2, "stderr": stderr} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
d='` + dir + `'
echo "$1" >> "$d/log"
got=""
for a in "$@"; do got="$got|$a"; done
got="${got#|}"
if [ "$got" != '` + wantArgv(verb, target) + `' ]; then echo "argv: $got" >&2; exit 99; fi
IFS= read -r req
printf '%s' "$req" > "$d/stdin"
cat "$d/stderr" >&2
cat "$d/stdout"
if [ -s "$d/stdout2" ]; then
  IFS= read -r cb
  printf '%s' "$cb" > "$d/callback"
  cat "$d/stdout2"
fi
exit ` + strconv.Itoa(exit) + "\n"
	if err := os.WriteFile(f.bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f acctSSH) log() string {
	b, _ := os.ReadFile(filepath.Join(f.dir, "log"))
	return strings.ReplaceAll(strings.TrimSpace(string(b)), "\n", ",")
}

func (f acctSSH) stdin() string {
	b, _ := os.ReadFile(filepath.Join(f.dir, "stdin"))
	return string(b)
}

func (f acctSSH) callback() string {
	b, _ := os.ReadFile(filepath.Join(f.dir, "callback"))
	return string(b)
}

// testRemote is a remoteEnv on a fake ssh, its relay on a free port on
// both loopbacks, recording every URL it would open; browse, when set,
// runs (in its own goroutine) once the consent URL is "opened". Its bounds
// are production's, on a clock that stands still until a test moves it.
type testRemote struct {
	*remoteEnv
	clock     handClock
	out, errb bytes.Buffer
	mu        sync.Mutex
	opened    []string
	listened  int
	listenErr error
	port      int
	browse    func()
	browsed   chan struct{}
}

func newTestRemote(t *testing.T, f acctSSH, target string) *testRemote {
	r := &testRemote{browsed: make(chan struct{})}
	r.remoteEnv = &remoteEnv{target: target, ssh: f.bin,
		listen: func() ([]net.Listener, error) {
			r.listened++
			if r.listenErr != nil {
				return nil, r.listenErr
			}
			r.port = freeBothPort(t)
			return listenRelay(r.port)
		},
		open: func(u string) error {
			r.mu.Lock()
			r.opened = append(r.opened, u)
			r.mu.Unlock()
			if r.browse != nil {
				go func() { defer close(r.browsed); r.browse() }()
			}
			return nil
		},
		stdout: &r.out, stderr: &r.errb,
		linger: lingerWait, relayStart: relayStartWait, consent: consentWait,
		afterFunc: r.clock.afterFunc}
	return r
}

// handClock runs its timers' functions as advance passes them, in
// advance's own goroutine: nothing happens on it but what a test does.
type handClock struct {
	mu     sync.Mutex
	now    time.Duration
	timers []*handTimer
}

type handTimer struct {
	at time.Duration
	f  func()
}

func (c *handClock) afterFunc(d time.Duration, f func()) (stop func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := &handTimer{c.now + d, f}
	c.timers = append(c.timers, tm)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		i := slices.Index(c.timers, tm)
		if i >= 0 {
			c.timers = slices.Delete(c.timers, i, i+1)
		}
		return i >= 0
	}
}

// advance moves the clock by d and reports how many timers that ran.
func (c *handClock) advance(d time.Duration) int {
	c.mu.Lock()
	c.now += d
	var due []*handTimer
	c.timers = slices.DeleteFunc(c.timers, func(tm *handTimer) bool {
		if tm.at > c.now {
			return false
		}
		due = append(due, tm)
		return true
	})
	c.mu.Unlock()
	for _, tm := range due {
		tm.f()
	}
	return len(due)
}

// left is what each timer still has to run, the shortest first.
func (c *handClock) left() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ds []time.Duration
	for _, tm := range c.timers {
		ds = append(ds, tm.at-c.now)
	}
	slices.Sort(ds)
	return ds
}

func (r *testRemote) openedN() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.opened)
}

// freeBothPort is a port of the test's own on 127.0.0.1 and ::1 (skips
// without IPv6: listenLoopback binds both or neither).
func freeBothPort(t *testing.T) int {
	t.Helper()
	l6, err := net.Listen("tcp", "[::1]:0")
	if errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT) {
		t.Skip("no IPv6 loopback here")
	}
	if err != nil {
		t.Fatal(err)
	}
	l6.Close()
	return testport.Port(t)
}

func lines(evs ...remote.Event) string {
	var b strings.Builder
	for _, e := range evs {
		b.Write(e.Line())
	}
	return b.String()
}

// Non-consent verbs: pairing's options (ClearAllForwardings=yes), no
// ssh -G, no port check; the request on stdin, the events rendered.
func TestRemoteStatus(t *testing.T) {
	f := newFakeAccountSSH(t, "status", "me@server", lines(
		remote.Event{Kind: remote.Progress, Text: "work         ready"},
		remote.Event{Kind: remote.Progress, Text: "(from the running server)"},
		remote.Event{Kind: remote.Result}), "", 0)
	r := newTestRemote(t, f, "me@server")
	if err := r.run(remote.Status, remote.StatusRequest{Name: "work"}); err != nil {
		t.Fatalf("%v\n%s%s", err, r.out.String(), r.errb.String())
	}
	if f.stdin() != `{"name":"work"}` || f.log() != "-T" || r.listened != 0 {
		t.Errorf("stdin %q, runs %q, relays %d", f.stdin(), f.log(), r.listened)
	}
	want := "This runs on me@server: " + f.bin + ` -T -o ForwardAgent=no -o ForwardX11=no -o ClearAllForwardings=yes -o ControlPath=none -o PermitLocalCommand=no -- me@server 'PATH="$HOME/.local/bin:$PATH" exec pneu account status --stdin'` + "\n  work         ready\n  (from the running server)\n"
	if r.out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", r.out.String(), want)
	}
}

// add from a client: the flags parsed and checked here, the OAuth client
// read and cleaned here, only its validated fields sent.
func TestRemoteAddFromClient(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(cfg, []byte(`{"port":7317,"server":{"ssh":"server","node":"nSERVER1CNTRL","port":7320}}`), 0o600)
	secret := filepath.Join(t.TempDir(), "client.json")
	os.WriteFile(secret, []byte(strings.Replace(clientJSON, `"client_secret":"s"`, `"client_secret":"s","redirect_uris":["http://evil.example"]`, 1)), 0o600)
	f := newFakeAccountSSH(t, "add", "server", lines(remote.Event{Kind: remote.Progress, Text: "Setting up work"}, remote.Event{Kind: remote.Result}), "", 0)
	var r *testRemote
	orig := newRemoteEnv
	newRemoteEnv = func(target string) *remoteEnv { r = newTestRemote(t, f, target); return r.remoteEnv }
	t.Cleanup(func() { newRemoteEnv = orig })
	if err := account([]string{"add", "work", "me@work.example", "--name", "Pat Doe", "--client-secret", secret, "--config", cfg}); err != nil {
		t.Fatalf("%v\n%s", err, r.errb.String())
	}
	clean, _ := gmi.CleanClientSecret([]byte(clientJSON))
	var got remote.AddRequest
	if err := json.Unmarshal([]byte(f.stdin()), &got); err != nil || got != (remote.AddRequest{Name: "work", Address: "me@work.example", FullName: "Pat Doe", ClientSecret: string(clean)}) {
		t.Errorf("request %q: %v", f.stdin(), err)
	}
	if strings.Contains(f.stdin(), "evil") {
		t.Error("an unvalidated field reached the server")
	}
	// Refused here, before ssh: a bad name, address or From name.
	for _, args := range [][]string{
		{"add", "$(id)", "me@work.example"},
		{"add", "work", "me@work.example\nx"},
		{"add", "work", "me@work.example", "--name", "Pat\n[database]"},
		{"status", "work", "home"},
		{"auth", "a;b"},
	} {
		os.Remove(filepath.Join(f.dir, "log"))
		if err := account(append(args, "--config", cfg)); err == nil || f.log() != "" {
			t.Errorf("%q: %v, ssh ran %q", args, err, f.log())
		}
	}
}

// auth: the relay bound on both loopbacks before ssh, pairing's options
// (ClearAllForwardings=yes, no -L), the consent URL opened here once, and
// Google's redirect answered here: everything that isn't this consent's
// well-formed callback gets a fixed 400 and the relay keeps waiting; the
// one that is gets a fixed page and goes to the server as one line.
func TestRemoteAuthRelay(t *testing.T) {
	const value = "c0dev4lue"
	query := "state=abc&code=" + value + "&scope=https%3A%2F%2Fmail.google.com%2F&authuser=0"
	f := newFakeAuthSSH(t, "auth", "server", lines(
		remote.Event{Kind: remote.Progress, Text: "Opening Google's consent screen for work."},
		remote.Event{Kind: remote.Consent, URL: consentURL}),
		lines(remote.Event{Kind: remote.Progress, Text: "Authorized: Gmail answers for me@work.example."}, remote.Event{Kind: remote.Result}), "", 0)
	r := newTestRemote(t, f, "server")
	var problems []string
	r.browse = func() {
		v4 := "http://127.0.0.1:" + strconv.Itoa(r.port)
		v6 := "http://[::1]:" + strconv.Itoa(r.port)
		host := "localhost:" + strconv.Itoa(r.port)
		get := func(method, u, host string, hdr map[string]string) (int, string) {
			req, _ := http.NewRequest(method, u, nil)
			req.Host = host
			for k, v := range hdr {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return 0, err.Error()
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(b)
		}
		nav := map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document", "Sec-Fetch-Site": "cross-site"}
		for name, c := range map[string]struct {
			method, url, host string
			hdr               map[string]string
		}{
			"POST":            {"POST", v4 + "/?" + query, host, nav},
			"path":            {"GET", v4 + "/callback?" + query, host, nav},
			"encoded path":    {"GET", v4 + "/%2F?" + query, host, nav},
			"extra key":       {"GET", v4 + "/?" + query + "&next=https://evil.example", host, nav},
			"wrong state":     {"GET", v4 + "/?state=guess&code=" + value, host, nav},
			"no state":        {"GET", v4 + "/?code=" + value, host, nav},
			"oversized":       {"GET", v4 + "/?" + query + "&error_description=" + strings.Repeat("a", remote.MaxCallback), host, nav},
			"duplicate":       {"GET", v4 + "/?" + query + "&code=other", host, nav},
			"fetch":           {"GET", v4 + "/?" + query, host, map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty"}},
			"image":           {"GET", v6 + "/?" + query, host, map[string]string{"Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "image"}},
			"rebound host":    {"GET", v4 + "/?" + query, "evil.example:" + strconv.Itoa(r.port), nav},
			"other port host": {"GET", v4 + "/?" + query, "localhost:1", nav},
		} {
			code, body := get(c.method, c.url, c.host, c.hdr)
			if code != http.StatusBadRequest || body != relayRefused {
				problems = append(problems, fmt.Sprintf("%s: %d %q", name, code, body))
			}
		}
		// The real redirect, on the other family.
		if code, body := get("GET", v6+"/?"+query, host, nav); code != http.StatusOK || body != relayDone {
			problems = append(problems, fmt.Sprintf("callback: %d %q", code, body))
		}
		// The one-shot is spent.
		if code, body := get("GET", v4+"/?"+query, host, nav); code != 0 && (code != http.StatusBadRequest || body != relayRefused) {
			problems = append(problems, fmt.Sprintf("second callback: %d %q", code, body))
		}
	}
	if err := r.run(remote.Auth, remote.AuthRequest{Name: "work", Force: true, ConsentOpen: remote.ConsentPrint}); err != nil {
		t.Fatalf("%v\n%s%s", err, r.out.String(), r.errb.String())
	}
	<-r.browsed
	for _, p := range problems {
		t.Error(p)
	}
	if r.listened != 1 || f.log() != "-T" {
		t.Errorf("relays %d, runs %q", r.listened, f.log())
	}
	if f.stdin() != `{"name":"work","force":true,"consentOpen":"print"}` {
		t.Errorf("stdin %q", f.stdin())
	}
	if want := strings.TrimSuffix(string(remote.CallbackLine(query)), "\n"); f.callback() != want {
		t.Errorf("callback line %q, want %q", f.callback(), want)
	}
	if r.openedN() != 1 || r.opened[0] != consentURL {
		t.Errorf("opened %q", r.opened)
	}
	if strings.Contains(r.out.String(), "-L") || strings.Contains(r.out.String(), "ClearAllForwardings=no") {
		t.Errorf("printed command:\n%s", r.out.String())
	}
	// The relay is gone with the command, on both families.
	for _, a := range []string{"127.0.0.1", "::1"} {
		if c, err := net.Dial("tcp", net.JoinHostPort(a, strconv.Itoa(r.port))); err == nil {
			c.Close()
			t.Errorf("%s still listening", a)
		}
	}
}

// Both loopbacks or no consent: either one taken refuses before ssh.
func TestRemoteAuthRefusals(t *testing.T) {
	port := freeBothPort(t)
	for _, host := range []string{"127.0.0.1", "::1"} {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			t.Fatal(err)
		}
		lns, err := listenRelay(port)
		ln.Close()
		if err == nil || !strings.Contains(err.Error(), net.JoinHostPort(host, strconv.Itoa(port))) {
			for _, l := range lns {
				l.Close()
			}
			t.Errorf("%s taken: %v", host, err)
		}
	}
	lns, err := listenRelay(port)
	if err != nil || len(lns) != 2 {
		t.Fatalf("free: %v", err)
	}
	for _, l := range lns {
		l.Close()
	}
	f := newFakeAccountSSH(t, "auth", "server", lines(remote.Event{Kind: remote.Result}), "", 0)
	r := newTestRemote(t, f, "server")
	r.listenErr = errors.New("[::1]:8080 is in use here")
	if err := r.run(remote.Auth, remote.AuthRequest{Name: "work", ConsentOpen: remote.ConsentPrint}); err == nil || !strings.Contains(err.Error(), "[::1]:8080") || f.log() != "" {
		t.Errorf("port taken: %v, runs %q", err, f.log())
	}
}

// Every ssh pneu runs, checked by the real ssh's own resolution (-G) with
// a config that adds every kind of forward, ClearAllForwardings no, and a
// Match on the remote command: the command line's ClearAllForwardings=yes
// leaves none (Y1).
func TestSSHClearsConfiguredForwards(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh")
	}
	cfg := filepath.Join(t.TempDir(), "config")
	os.WriteFile(cfg, []byte(`Host server
  LocalForward 5555 localhost:22
  RemoteForward 9000 localhost:9000
  DynamicForward 1080
  ClearAllForwardings no
  ForwardAgent yes
  ControlMaster auto
  ControlPath /tmp/pneu-test-%C
Match command "*pneu*"
  RemoteForward 9001 localhost:9001
  LocalForward 9002 localhost:9002
`), 0o600)
	e := &remoteEnv{target: "server"}
	var argvs [][]string
	for _, v := range []remote.Verb{remote.Add, remote.Auth, remote.Status} {
		a, _ := e.argv(v)
		argvs = append(argvs, a)
	}
	argvs = append(argvs, append(append(append([]string{}, sshOptions...), "--", "server"), pairCommand))
	resolve := func(argv []string) string {
		out, err := exec.Command(ssh, append([]string{"-G", "-F", cfg}, argv...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G: %v %s", err, out)
		}
		return string(out)
	}
	forward := regexp.MustCompile(`(?m)^(localforward|remoteforward|dynamicforward) `)
	has := func(out, line string) bool { return slices.Contains(strings.Split(out, "\n"), line) }
	for _, argv := range argvs {
		got := resolve(argv)
		if forward.MatchString(got) || !has(got, "clearallforwardings yes") || !has(got, "forwardagent no") || regexp.MustCompile(`(?m)^controlpath `).MatchString(got) || !has(got, "permitlocalcommand no") {
			t.Errorf("%q resolves with:\n%s", argv[len(argv)-1], got)
		}
		// The config does add them: without our option they're there,
		// the Match on the command included.
		plain := slices.Clone(argv)
		for i, a := range plain {
			if a == "ClearAllForwardings=yes" {
				plain[i] = "ClearAllForwardings=no"
			}
		}
		if got := resolve(plain); len(forward.FindAllString(got, -1)) != 5 {
			t.Errorf("control: the config's forwards didn't resolve:\n%s", got)
		}
	}
}

// A hostile server's stream: refused, nothing opened after the fault, and
// never raw text in the terminal.
func TestRemoteHostileStreams(t *testing.T) {
	good := string((remote.Event{Kind: remote.Consent, URL: consentURL}).Line())
	result := string((remote.Event{Kind: remote.Result}).Line())
	cases := map[string]struct {
		stdout string
		exit   int
		want   string // in the error
		opened int
	}{
		"oversized line":     {`{"event":"progress","text":"` + strings.Repeat("a", remote.MaxLine) + `"}` + "\n" + good + result, 0, "size cap", 0},
		"oversized no eol":   {strings.Repeat("a", remote.MaxLine*3), 0, "size cap", 0},
		"unknown event":      {`{"event":"prompt","text":"your password?"}` + "\n" + good + result, 0, "unknown event", 0},
		"extra fields":       {`{"event":"consent-url","url":"` + consentURL + `","open":"now"}` + "\n" + result, 0, "extra fields", 0},
		"not google":         {`{"event":"consent-url","url":"https://evil.example/o/oauth2/auth"}` + "\n" + result, 0, "isn't Google's", 0},
		"javascript":         {`{"event":"consent-url","url":"javascript:alert(1)"}` + "\n" + result, 0, "isn't Google's", 0},
		"file":               {`{"event":"consent-url","url":"file:///etc/passwd"}` + "\n" + result, 0, "isn't Google's", 0},
		"credentials":        {`{"event":"consent-url","url":"https://me:pw@accounts.google.com/o/oauth2/auth"}` + "\n" + result, 0, "isn't Google's", 0},
		"long url":           {`{"event":"consent-url","url":"https://accounts.google.com/` + strings.Repeat("a", 5000) + `"}` + "\n" + result, 0, "isn't Google's", 0},
		"second consent":     {good + good + result, 0, "second consent", 1},
		"no state":           {`{"event":"consent-url","url":"https://accounts.google.com/o/oauth2/auth?client_id=x"}` + "\n" + result, 0, "no state", 0},
		"after result":       {result + good, 0, "after its last word", 0},
		"after error":        {`{"event":"error","text":"x"}` + "\n" + good, 0, "after its last word", 0},
		"no result":          {good, 0, "without a result", 1},
		"nothing":            {"", 0, "without a result", 0},
		"not found":          {"", 127, "exit 127", 0},
		"ssh failed":         {"", 255, "exit 255", 0},
		"result then failed": {result, 3, "ssh failed", 0},
		"error event":        {`{"event":"error","text":"no account \"x\"\u001b[2J‮"}` + "\n", 1, `on server: no account "x"[2J`, 0},
	}
	for name, c := range cases {
		f := newFakeAccountSSH(t, "auth", "server", c.stdout, "", c.exit)
		r := newTestRemote(t, f, "server")
		err := r.run(remote.Auth, remote.AuthRequest{Name: "work", ConsentOpen: remote.ConsentPrint})
		if err == nil || !strings.Contains(err.Error(), c.want) || r.openedN() != c.opened {
			t.Errorf("%s: %v (want %q), opened %d", name, err, c.want, r.openedN())
		}
		if strings.ContainsAny(err.Error()+r.out.String(), "\x1b‮") {
			t.Errorf("%s: raw control or bidi in the output", name)
		}
	}
}

// A consent URL is taken only from auth, which has a relay.
func TestRemoteConsentOnlyForAuth(t *testing.T) {
	f := newFakeAccountSSH(t, "status", "server", lines(remote.Event{Kind: remote.Consent, URL: consentURL}, remote.Event{Kind: remote.Result}), "", 0)
	r := newTestRemote(t, f, "server")
	if err := r.run(remote.Status, remote.StatusRequest{}); err == nil || !strings.Contains(err.Error(), "runs no consent") || r.openedN() != 0 {
		t.Errorf("%v, opened %d", err, r.openedN())
	}
}

// Display text from the server, stdout or stderr, reaches the terminal
// only plain.
func TestRemoteCleansText(t *testing.T) {
	f := newFakeAccountSSH(t, "status", "server",
		`{"event":"progress","text":"a\u001b]0;pwned\u0007b‮c"}`+"\n"+string((remote.Event{Kind: remote.Result, Text: "ok x"}).Line()),
		"warning\x1b[2J from ⁦server\nsecond\r line\n", 0)
	r := newTestRemote(t, f, "server")
	if err := r.run(remote.Status, remote.StatusRequest{}); err != nil {
		t.Fatal(err)
	}
	all := r.out.String() + r.errb.String()
	if strings.ContainsAny(all, "\x1b\x07‮⁦ \r") {
		t.Errorf("raw text reached the terminal: %q", all)
	}
	if !strings.Contains(r.out.String(), "  a]0;pwnedbc\n") || !strings.Contains(r.out.String(), "okx\n") || r.errb.String() != "server: warning[2J from server\nserver: second line\n" {
		t.Errorf("out %q err %q", r.out.String(), r.errb.String())
	}
}

// The remote command never comes from what the user typed: only a Verb
// has one, and the target is a separate argument after "--".
func TestRemoteCommandFixed(t *testing.T) {
	f := newFakeAccountSSH(t, "status", "server", lines(remote.Event{Kind: remote.Result}), "", 0)
	r := newTestRemote(t, f, "server")
	for _, v := range []remote.Verb{"status; touch /tmp/pwned", "gmi", "status --config x", ""} {
		if err := r.run(v, remote.StatusRequest{}); err == nil || f.log() != "" {
			t.Errorf("%q: %v, runs %q", v, err, f.log())
		}
	}
	for _, target := range []string{"-oProxyCommand=touch /tmp/x", "server ls", "server\nls", ""} {
		r := newTestRemote(t, f, target)
		if err := r.run(remote.Status, remote.StatusRequest{}); err == nil || f.log() != "" {
			t.Errorf("target %q: %v", target, err)
		}
	}
	// Under the remote shell, each fixed command runs pneu with exactly
	// `account <verb> --stdin`.
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "pneu"), []byte("#!/bin/sh\nprintf '%s|' \"$@\"\n"), 0o755)
	for _, v := range []remote.Verb{remote.Add, remote.Auth, remote.Status} {
		c, _ := remote.Command(v)
		cmd := exec.Command("sh", "-c", c)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		if out, err := cmd.Output(); err != nil || string(out) != "account|"+string(v)+"|--stdin|" {
			t.Errorf("%s: %q %v", v, out, err)
		}
	}
}

// On a client, lieer's own runs aren't forwarded.
func TestGmiOnClientRefused(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(cfg, []byte(`{"port":7317,"server":{"ssh":"me@server","node":"nSERVER1CNTRL","port":7320}}`), 0o600)
	if err := runGmi([]string{"-config", cfg, "work", "pull"}); err == nil || !strings.Contains(err.Error(), "client of me@server") {
		t.Errorf("%v", err)
	}
}

// The relay takes one callback even while it's still listening, and none
// before its consent URL has armed it.
func TestRelayOneShot(t *testing.T) {
	lns, err := listenRelay(freeBothPort(t))
	if err != nil {
		t.Fatal(err)
	}
	rl := startRelay(lns)
	defer rl.close()
	port := lns[0].Addr().(*net.TCPAddr).Port
	u := "http://127.0.0.1:" + strconv.Itoa(port) + "/?state=abc&code=c"
	get := func() int {
		resp, err := http.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := get(); code != http.StatusBadRequest {
		t.Errorf("before arming: %d", code)
	}
	rl.arm("abc")
	if code := get(); code != http.StatusOK || <-rl.got != "state=abc&code=c" {
		t.Errorf("first: %d", code)
	}
	if code := get(); code != http.StatusBadRequest {
		t.Errorf("second: %d", code)
	}
	select {
	case q := <-rl.got:
		t.Errorf("a second callback was taken: %q", q)
	default:
	}
}

// pipeListener is a loopback listener as the relay sees one, its
// connections net.Pipes: their deadlines are on a synctest bubble's clock.
type pipeListener struct {
	addr  net.TCPAddr
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener(ip string) *pipeListener {
	return &pipeListener{addr: net.TCPAddr{IP: net.ParseIP(ip), Port: gmi.AuthPort}, conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &l.addr }

func (l *pipeListener) dial() net.Conn {
	c, s := net.Pipe()
	l.conns <- s
	return c
}

// Z3: connections a page can open to the relay are bounded in number,
// across both families, and in time; once they've gone, the real callback
// is still taken.
func TestRelayBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l4, l6 := newPipeListener("127.0.0.1"), newPipeListener("::1")
		rl := startRelay([]net.Listener{l4, l6})
		defer rl.close()
		host := "localhost:" + strconv.Itoa(gmi.AuthPort)
		// How long until the server lets go of a connection that sent
		// head, and what it answered.
		held := func(l *pipeListener, head string) (time.Duration, string) {
			start := time.Now()
			c := l.dial()
			defer c.Close()
			io.WriteString(c, head) // refused once the server has closed it
			b, _ := io.ReadAll(c)
			return time.Since(start), string(b)
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		times := map[time.Duration]int{}
		for i := range 32 {
			wg.Go(func() {
				d, _ := held([]*pipeListener{l4, l6}[i%2], "GET /?state=abc&code=c HTTP/1.1\r\nHost: "+host+"\r\n") // headers never end
				mu.Lock()
				times[d]++
				mu.Unlock()
			})
		}
		wg.Wait()
		if len(times) != 2 || times[0] != 32-relayConns || times[relayTimeout] != relayConns {
			t.Errorf("connections by how long they were held: %v; want %d at once and %d for %v", times, 32-relayConns, relayConns, relayTimeout)
		}
		// A body that never comes: ReadTimeout, and then the moment
		// net/http leaves an answered connection open.
		if d, _ := held(l4, "POST / HTTP/1.1\r\nHost: "+host+"\r\nContent-Length: 1\r\n\r\n"); d < relayTimeout || d >= 2*relayTimeout {
			t.Errorf("slow body held for %v, with a timeout of %v", d, relayTimeout)
		}
		rl.arm("abc")
		if _, answer := held(l4, "GET /?state=abc&code=c HTTP/1.1\r\nHost: "+host+"\r\n\r\n"); !strings.HasPrefix(answer, "HTTP/1.1 200 ") || !strings.HasSuffix(answer, relayDone) {
			t.Fatalf("callback after: %q", answer)
		}
	})
}

// The bounds as production has them, which the tests here never wait out,
// and that they run on the real clock.
func TestRemoteBounds(t *testing.T) {
	e := newRemoteEnv("server")
	if e.linger != 5*time.Second || e.relayStart != 3*time.Minute || e.consent != 10*time.Minute {
		t.Errorf("linger %v, start %v, consent %v", e.linger, e.relayStart, e.consent)
	}
	if relayTimeout != 5*time.Second || relayConns != 16 {
		t.Errorf("relay: %v, %d connections", relayTimeout, relayConns)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		up, _ := e.timer(e.consent)
		<-up
		if d := time.Since(start); d != e.consent {
			t.Errorf("a timer of %v took %v", e.consent, d)
		}
		up, stop := e.timer(time.Second)
		if !stop() {
			t.Error("a timer that hasn't run out couldn't be stopped")
		}
		time.Sleep(time.Minute)
		select {
		case <-up:
			t.Error("a stopped timer ran out")
		default:
		}
	})
}

// hangs is how long a step that nothing holds may take before the test
// calls it hung. Only a failure waits it out.
const hangs = 30 * time.Second

// authSession is one auth run against an ssh stand-in that does only what
// the test lets it: its body calls gate to wait for release, and say to
// tell the test how far it is.
type authSession struct {
	t            *testing.T
	r            *testRemote
	dir          string
	gates, saids *os.File
	ssh          *os.Process // the stand-in, by a handle no other process can come by
	done         chan struct{}
	err          error // once done
}

func startAuth(t *testing.T, body string) *authSession {
	t.Helper()
	dir := t.TempDir()
	fifo := func(name string) *os.File {
		p := filepath.Join(dir, name)
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
		// Read-write: neither end's open waits for the other.
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	s := &authSession{t: t, dir: dir, gates: fifo("gate"), saids: fifo("said"), done: make(chan struct{})}
	script := `#!/bin/sh
d='` + dir + `'
# Opened by way of a read-write open, which waits for no other end: if the
# test has gone, a read finds no writer and the script ends.
exec 3<>"$d/gate" 4<"$d/gate" 3<&-
gate() { read -r _ <&4 || exit 97; }
say() { echo "$1" 1<>"$d/said"; }
say $$
gate
got=""
for a in "$@"; do got="$got|$a"; done
got="${got#|}"
if [ "$got" != '` + wantArgv("auth", "server") + `' ]; then echo "argv: $got" >&2; exit 99; fi
IFS= read -r req
` + body + "\n"
	bin := filepath.Join(dir, "ssh")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s.r = newTestRemote(t, acctSSH{bin: bin, dir: dir}, "server")
	go func() {
		defer close(s.done)
		s.err = s.r.run(remote.Auth, remote.AuthRequest{Name: "work", ConsentOpen: remote.ConsentPrint})
	}()
	t.Cleanup(func() {
		if !s.running() {
			return
		}
		// A failed test's stand-in is still held: end it.
		if s.ssh != nil {
			s.ssh.Kill()
		}
		<-s.done
	})
	// Its pid is its own for as long as it waits at this gate, and a handle
	// (a pidfd) taken meanwhile is its own for good.
	s.saids.SetReadDeadline(time.Now().Add(hangs))
	var said []byte
	for b := make([]byte, 1); !bytes.HasSuffix(said, []byte("\n")); said = append(said, b[0]) {
		if _, err := s.saids.Read(b); err != nil {
			t.Fatalf("waiting for ssh to say its pid: %q, %v", said, err)
		}
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(said)))
	if err != nil {
		t.Fatal(err)
	}
	if s.ssh, err = os.FindProcess(pid); err != nil {
		t.Fatal(err)
	}
	s.release()
	return s
}

func play(evs ...remote.Event) string { return "printf '%s' '" + lines(evs...) + "'\n" }

func (s *authSession) running() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// release lets the stand-in past one gate.
func (s *authSession) release() {
	s.t.Helper()
	if _, err := s.gates.WriteString("\n"); err != nil {
		s.t.Fatal(err)
	}
}

// said waits for the stand-in to say what.
func (s *authSession) said(what string) {
	s.t.Helper()
	s.saids.SetReadDeadline(time.Now().Add(hangs))
	b := make([]byte, len(what)+1)
	if _, err := io.ReadFull(s.saids, b); err != nil || string(b) != what+"\n" {
		s.t.Fatalf("waiting for ssh to say %q: %q, %v", what, b, err)
	}
}

// timers returns once the session's timers have exactly left to run and,
// with waiting, its relay is parked in its select, where only the clock,
// the stand-in or a callback can move it.
func (s *authSession) timers(waiting bool, left ...time.Duration) {
	s.t.Helper()
	for late := time.Now().Add(hangs); ; time.Sleep(time.Millisecond) {
		// Parked first: a relay that is has set every timer it's going to.
		parked := !waiting || relayParked()
		got := s.r.clock.left()
		if !s.running() {
			s.t.Fatalf("the session ended (%v) with timers of %v due", s.err, left)
		}
		if parked && slices.Equal(got, left) {
			return
		}
		if time.Now().After(late) {
			s.t.Fatalf("timers with %v to run, want %v (relay parked: %v)", got, left, parked)
		}
	}
}

// relayParked reports whether run's relay goroutine waits in its select.
func relayParked() bool {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		head, trace, _ := strings.Cut(g, "\n")
		if strings.Contains(head, " [select") && strings.Contains(trace, ".(*remoteEnv).run.func") {
			return true
		}
	}
	return false
}

// advance moves the session's clock by d, which must run out n timers.
func (s *authSession) advance(d time.Duration, n int) {
	s.t.Helper()
	if got := s.r.clock.advance(d); got != n {
		s.t.Fatalf("%d timers ran out in the %v to %v, want %d", got, d, s.r.clock.now, n)
	}
}

// end waits for the command to return.
func (s *authSession) end() error {
	s.t.Helper()
	select {
	case <-s.done:
	case <-time.After(hangs):
		s.t.Fatal("the command hung")
	}
	return s.err
}

func relayClosed(port int) bool {
	for _, a := range []string{"127.0.0.1", "::1"} {
		if c, err := net.Dial("tcp", net.JoinHostPort(a, strconv.Itoa(port))); err == nil {
			c.Close()
			return false
		}
	}
	return true
}

// Z2: a closing event ends the session's use at once (the relay closed,
// stdin closed, ssh left to finish), and a server that keeps its stdout
// open after it is cut off at lingerWait.
func TestRemoteResultEndsSession(t *testing.T) {
	s := startAuth(t, play(remote.Event{Kind: remote.Consent, URL: consentURL})+"gate\n"+
		play(remote.Event{Kind: remote.Result})+"cat > /dev/null\nsay eof\ngate")
	s.timers(true, consentWait)
	if relayClosed(s.r.port) {
		t.Fatal("the relay closed before the result")
	}
	s.release()
	// The clock stands still and ssh is held at its gate, so what ends
	// here ends by the result and nothing else.
	s.said("eof")
	s.timers(false, lingerWait)
	if !relayClosed(s.r.port) {
		t.Error("the relay outlived the result")
	}
	s.advance(lingerWait-1, 0)
	s.timers(false, 1)
	s.advance(1, 1)
	if err := s.end(); err != nil || !strings.Contains(s.r.errb.String(), "didn't end after the result") {
		t.Errorf("%v, stderr %q", err, s.r.errb.String())
	}
}

// Z2: no consent URL within relayStartWait ends it.
func TestRemoteRelayStartBound(t *testing.T) {
	s := startAuth(t, "gate")
	s.timers(true, relayStartWait)
	s.advance(relayStartWait-1, 0)
	s.timers(true, 1)
	if relayClosed(s.r.port) {
		t.Error("the relay closed before its bound")
	}
	s.advance(1, 1)
	if err := s.end(); err == nil || !strings.Contains(err.Error(), "sent no consent URL within 3m0s") || s.r.openedN() != 0 || !relayClosed(s.r.port) {
		t.Errorf("%v, opened %d", err, s.r.openedN())
	}
}

// Z2: the consent wait runs from the URL's arrival, not from the start,
// and the start's bound is over once it has come.
func TestRemoteRelayConsentBound(t *testing.T) {
	const late = 2 * time.Minute // the URL's arrival, within relayStartWait
	s := startAuth(t, "gate\n"+play(remote.Event{Kind: remote.Consent, URL: consentURL})+"gate")
	s.timers(true, relayStartWait)
	s.advance(late, 0)
	s.release()
	s.timers(true, consentWait)
	s.advance(consentWait-late, 0) // consentWait from the start
	s.timers(true, late)
	s.advance(late-1, 0)
	s.timers(true, 1)
	if relayClosed(s.r.port) {
		t.Error("the relay closed before its bound")
	}
	s.advance(1, 1)
	if err := s.end(); err == nil || !strings.Contains(err.Error(), "didn't come within 10m0s") || s.r.openedN() != 1 || !relayClosed(s.r.port) {
		t.Errorf("%v, opened %d", err, s.r.openedN())
	}
}
