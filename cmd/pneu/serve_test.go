package main

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/imgproxy"
	"github.com/jmckible/pneu/internal/imgstore"
	"github.com/jmckible/pneu/internal/link/linktest"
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
