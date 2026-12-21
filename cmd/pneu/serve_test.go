package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/imgproxy"
	"github.com/jmckible/pneu/internal/imgstore"
	"github.com/jmckible/pneu/internal/link/linktest"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/prefetch"
	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/web"
	pneuweb "github.com/jmckible/pneu/web"
)

// rawHTTP1 sends one HTTP/1.1 request as written to addr and returns the
// status line and headers.
func rawHTTP1(t *testing.T, addr, req string) (*http.Response, error) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	return http.ReadResponse(bufio.NewReader(c), nil)
}

// serveLoopback runs h behind loopbackServer, the http.Server both
// daemons use, on a random loopback port.
func serveLoopback(t *testing.T, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := loopbackServer(h)
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close() })
	return ln.Addr().String()
}

// N5: at the real http.Server boundary, on the server's and the client
// daemon's loopback, OPTIONS * reaches the handler (net/http's own answer
// is 200, before Auth and the worker gate) and a service worker's fetch
// of any spelling of the worker's URL is refused.
func TestLoopbackServerGate(t *testing.T) {
	const host = "pneu.localhost:7317"
	token := strings.Repeat("ab", 32)
	srv, err := web.New(nil, host, token)
	if err != nil {
		t.Fatal(err)
	}

	keys := linktest.NewKeys(t)
	cfg := config.Config{Port: 7317, Server: &config.Server{SSH: "server", Node: linktest.ServerNode, Port: 1}}
	sockBase, _ := os.MkdirTemp("", "pneulg")
	defer os.RemoveAll(sockBase)
	c, err := startClient(cfg, keys.ClientDir, filepath.Join(sockBase, "pneu", "control"), nil, linktest.NewAPI(), web.NewAuth(host, token), "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()

	for name, h := range map[string]http.Handler{"server": srv, "client": c.d} {
		addr := serveLoopback(t, h)
		resp, err := rawHTTP1(t, addr, "OPTIONS * HTTP/1.1\r\nHost: "+host+"\r\nCookie: pneu="+token+"\r\n\r\n")
		if err != nil {
			t.Fatalf("%s: OPTIONS *: %v", name, err)
		}
		if resp.StatusCode < 400 || resp.Header.Get("Pneu-Policy") == "" {
			t.Errorf("%s: OPTIONS * answered %d, policy %q", name, resp.StatusCode, resp.Header.Get("Pneu-Policy"))
		}
		for _, path := range []string{web.PhoneWorkerPath, web.PhoneWorkerPath + "?x", web.PhoneWorkerPath + "?", "/phone/push/%77orker.js", "/"} {
			resp, err := rawHTTP1(t, addr, "GET "+path+" HTTP/1.1\r\nHost: "+host+"\r\nService-Worker: script\r\nSec-Fetch-Dest: serviceworker\r\nSec-Fetch-Site: same-origin\r\n\r\n")
			if err != nil {
				t.Fatalf("%s %s: %v", name, path, err)
			}
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s: a worker fetch of %s answered %d", name, path, resp.StatusCode)
			}
		}
	}
}

// The server's image store: its ledgers under $XDG_STATE_HOME/pneu/img,
// its cache under $XDG_CACHE_HOME/pneu/img, both 0700, and the embedded
// table parsed (a fetcher with none would refuse with no-table).
func TestImageStore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	ctx, stop := context.WithCancel(context.Background())
	st := newImageStore(ctx, config.Config{Images: &config.Images{CacheMB: 16}})
	if st == nil {
		t.Fatal("no store")
	}
	defer st.Close()
	// The server's context is the store's: once shutdown begins, nothing
	// starts (a URL the fetcher would take is answered retry, and nothing
	// reaches a host).
	stop()
	const u = "https://cdn.example.test/logo.png"
	content := `<img src="` + u + `">`
	a, err := st.Load(context.Background(), imgstore.Ask{Account: "work", Gen: imgstore.Gen("m@example.test", "body", []byte(content)),
		Content: content, URLs: []string{u}, Start: true})
	if err != nil || a.More || a.Failed[u] != imgstore.Retry || len(a.Images) != 0 {
		t.Errorf("after shutdown began: %+v %v", a, err)
	}
	for _, d := range []string{"state/pneu/img", "cache/pneu/img"} {
		fi, err := os.Lstat(filepath.Join(home, d))
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", d, fi, err)
		}
	}
	src, _ := pneuweb.Static.ReadFile("static/trackers.js")
	if _, err := imgproxy.ParseTable(src); err != nil {
		t.Fatalf("the embedded table: %v", err)
	}
}

// syncGuard admits every request as one paired phone.
type syncGuard struct{ id web.PhoneID }

func (g syncGuard) Identify(*http.Request) (web.PhoneID, bool)  { return g.id, true }
func (syncGuard) Host() string                                  { return "phone.tailnet.example:7321" }
func (syncGuard) EnterCode(web.PhoneID, string) web.PairEntry   { return web.PairEntry{} }
func (syncGuard) Continue(web.PhoneID, string) web.PairContinue { return web.PairContinue{} }
func (syncGuard) TakeClearSite(web.PhoneID) bool                { return false }
func (syncGuard) ArmClearSite(web.PhoneID)                      {}
func (syncGuard) SessionSeen(web.PhoneID)                       {}
func (syncGuard) Handoff(web.PhoneID, string, bool) web.PairHandoff {
	return web.PairHandoff{Outcome: web.HandoffGone}
}

// The daemon's OnSynced drops the account's snippets: after a sync the
// phone's next snapshot reads that account's snippets again, and only
// that account's; without one it reads none.
func TestOnSyncedDropsSnippets(t *testing.T) {
	env := testmail.Setup(t)
	var accounts []notmuch.Account
	for _, a := range env.Accounts {
		accounts = append(accounts, notmuch.Account{Name: a.Name, Email: a.Email, ConfigPath: a.NotmuchConfig})
	}
	srv, err := web.New(accounts, "pneu.localhost:7317", strings.Repeat("0", 32))
	if err != nil {
		t.Fatal(err)
	}
	real, err := exec.LookPath("notmuch")
	if err != nil {
		t.Skip("notmuch not on PATH")
	}
	dir := t.TempDir()
	runs, script := filepath.Join(dir, "runs"), filepath.Join(dir, "notmuch")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s %s\\n' \"$NOTMUCH_CONFIG\" \"$1\" >> '"+runs+"'\nexec '"+real+"' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	saved := notmuch.Binary
	notmuch.Binary = script
	t.Cleanup(func() { notmuch.Binary = saved })
	shows := func() map[string]int {
		b, _ := os.ReadFile(runs)
		out := map[string]int{}
		for _, l := range strings.Split(string(b), "\n") {
			if cfg, sub, ok := strings.Cut(l, " "); ok && sub == "show" {
				out[cfg]++
			}
		}
		return out
	}
	token := strings.Repeat("5a", 32)
	sum := sha256.Sum256([]byte(token))
	g := syncGuard{web.PhoneID{Name: "iphone", Node: "nPHONE", Paired: true, Session: hex.EncodeToString(sum[:])}}
	h := srv.PhoneHandler(g)
	snapshot := func() map[string]int {
		t.Helper()
		before := shows()
		r := httptest.NewRequest("GET", web.PhoneSnapshotPath, nil)
		r.Host = g.Host()
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.AddCookie(&http.Cookie{Name: web.PhoneCookie, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"snip":"`) {
			t.Fatalf("snapshot: %d %.200q", w.Code, w.Body)
		}
		out := map[string]int{}
		for cfg, n := range shows() {
			if n > before[cfg] {
				out[cfg] = n - before[cfg]
			}
		}
		return out
	}
	personal, work := env.Account(t, "personal").NotmuchConfig, env.Account(t, "work").NotmuchConfig
	if n := snapshot(); n[personal] != 1 || n[work] != 1 {
		t.Fatalf("the first snapshot's shows: %v", n)
	}
	if n := snapshot(); len(n) != 0 {
		t.Fatalf("kept snippets read again: %v", n)
	}
	var att *attention.Engine
	var pf *prefetch.Prefetcher
	onSynced(srv, nil, &att, &pf)("personal", gmi.Result{Op: gmi.OpSync})
	if n := snapshot(); n[personal] != 1 || len(n) != 1 {
		t.Errorf("after a sync of personal: %v", n)
	}
}

// serve installs what the account view reads of push and contacts
// (srv.Push, and newPushManager's Server.WireContacts) before it builds
// attention, whose constructor can already report a health change (a
// goroutine calling AccountChanged): installed after, the two race. The
// order is serve's own, so this reads its source.
func TestServeWiresViewBeforeAttention(t *testing.T) {
	fset := gotoken.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var serveFn, pushFn *ast.FuncDecl
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Recv == nil {
			switch f.Name.Name {
			case "serve":
				serveFn = f
			case "newPushManager":
				pushFn = f
			}
		}
	}
	if serveFn == nil || pushFn == nil {
		t.Fatal("no func serve or newPushManager in main.go")
	}
	// first is where fn first calls name (a function or a method), or
	// assigns srv.<name>.
	first := func(fn *ast.FuncDecl, name string) gotoken.Pos {
		var at gotoken.Pos
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if at != 0 {
				return false
			}
			switch n := n.(type) {
			case *ast.CallExpr:
				switch f := n.Fun.(type) {
				case *ast.Ident:
					if f.Name == name {
						at = n.Pos()
					}
				case *ast.SelectorExpr:
					if f.Sel.Name == name {
						at = n.Pos()
					}
				}
			case *ast.AssignStmt:
				for _, l := range n.Lhs {
					if sel, ok := l.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
						if x, ok := sel.X.(*ast.Ident); ok && x.Name == "srv" {
							at = n.Pos()
						}
					}
				}
			}
			return true
		})
		return at
	}
	attention := first(serveFn, "newAttention")
	if attention == 0 {
		t.Fatal("serve doesn't call newAttention")
	}
	for _, name := range []string{"Push", "newPushManager"} {
		if p := first(serveFn, name); p == 0 {
			t.Errorf("serve never reaches %s", name)
		} else if p > attention {
			t.Errorf("serve reaches %s at %s, after newAttention at %s", name, fset.Position(p), fset.Position(attention))
		}
	}
	if first(pushFn, "WireContacts") == 0 {
		t.Error("newPushManager doesn't wire contacts to the server")
	}
}
