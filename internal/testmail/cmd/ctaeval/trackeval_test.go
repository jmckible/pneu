package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/testslot"
	"github.com/jmckible/pneu/internal/web"
)

// trackeval's half of scripts/trackeval.mjs: its server and summary
// (scripts/trackeval.test.mjs).
func TestTrackevalNode(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	out, err := exec.Command("node", "--test", "../../../../scripts/trackeval.test.mjs").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test: %v\n%s", err, out)
	}
}

// Built as trackeval, the extractor's messages carry that name.
func TestTrackevalMainErrors(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "trackeval")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-config", "/nonexistent/secret-cfg.json", "-account", "p", "-out", filepath.Join(t.TempDir(), "o")}, "trackeval: cannot read the pneu config\n"},
		{[]string{"-config", stubConfig(t), "-account", "p", "-out", filepath.Join(t.TempDir(), "o")}, "trackeval: notmuch search failed\n"},
	} {
		out, err := exec.Command(bin, c.args...).CombinedOutput()
		if err == nil || string(out) != c.want {
			t.Errorf("%v: %q (%v), want %q", c.args, out, err, c.want)
		}
	}
}

// writeBodies makes the extractor's output by hand: a bodies dir in a new
// temp dir holding html under the given sender domains.
func writeBodies(t *testing.T, domains []string, html []string) string {
	t.Helper()
	dir := t.TempDir()
	bodies := filepath.Join(dir, "bodies")
	os.Mkdir(bodies, 0o700)
	man := []Entry{}
	for i, h := range html {
		e := Entry{File: fmt.Sprintf("%04d.html", i), Domain: domains[i]}
		os.WriteFile(filepath.Join(bodies, e.File), []byte(h), 0o600)
		man = append(man, e)
	}
	b, _ := json.Marshal(man)
	os.WriteFile(filepath.Join(bodies, "manifest.json"), b, 0o600)
	return dir
}

// With no bodies the browser half prints a zero summary and starts no
// browser.
func TestTrackevalBrowserHalfEmpty(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	cmd := exec.Command("node", "../../../../scripts/trackeval.mjs", writeBodies(t, nil, nil))
	cmd.Env = append(os.Environ(), "CHROMIUM=/nonexistent/chromium")
	out, err := cmd.CombinedOutput()
	want := `{"messages":0,"errors":0,"blockedRequests":0,"trackersMore":0,"imageHosts":[],"imageHostsMore":0,"linkHosts":[],"linkHostsMore":0,"params":[],"paramsMore":0}` + "\n"
	if err != nil || string(out) != want {
		t.Errorf("%q (%v), want %q", out, err, want)
	}
}

// The browser half on invented mail: receipt pixels by host and by shape,
// kept images from src and CSS, once a message, none from a CSS comment or
// an @font-face (the frame's own traversal), an <img>'s first remote
// srcset candidate beside a data: src and never a <source>'s, an http: one
// or a <div src>'s, unwrap parameters encoded and not, and the
// rarity rules. A bare query token, a parameter one sender uses (in two
// messages) and a host one message names are all '(other)'; no value,
// path or sender domain is printed. Links are read as the frame leaves
// them, so utm_source, which it strips, is never counted.
func TestTrackevalBrowserHalf(t *testing.T) {
	if testing.Short() {
		t.Skip("launches headless chromium")
	}
	for _, bin := range []string{"chromium", "node"} {
		if _, err := exec.LookPath(bin); err != nil && (bin != "chromium" || os.Getenv("CHROMIUM") == "") {
			t.Skip(bin + " not installed")
		}
	}
	domains := []string{"sender-one.example", "sender-two.example", "sender-two.example"}
	html := []string{
		`<style>@font-face { font-family: f; src: url(https://cdn.shared.example/font.woff) }</style>
<p><img src="https://cdn.shared.example/logo.png" width="200" height="50">
<img src="https://px.shared.example/open/SECRET-PATH-0.gif" width="1" height="1">
<img src="https://mltrk.io/pixel/SECRET-PATH-1">
<a href="https://links.shared.example/c?utm_source=VALUE-utm-a&amp;u=https%3A%2F%2Fdest.example%2FSECRET-PATH-2&amp;bare-token-x">one</a>
<a href="https://once-only.example/x?solo_param=VALUE-solo">two</a>
<div style="background-image:url('https://cdn.shared.example/bg.png')">x</div>
<div style="/* background-image:url('https://cdn.shared.example/commented.png') */ color: red">z</div></p>`,
		`<p><img src="https://cdn.shared.example/hero.png" width="600" height="200">
<img src="https://px.shared.example/open/SECRET-PATH-3.gif" style="display:none">
<img src="https://mltrk.io/pixel/SECRET-PATH-4">
<img src="https://unique-recipient-7f3a.single.example/a.png" width="100" height="100">
<img src="https://cdn.shared.example/hero.png" width="600" height="200">
<img src="data:image/gif;base64,R0lGODlhAQABAAAAACw=" srcset="https://cdn.shared.example/lazy.png 1x, https://cdn.shared.example/lazy-2x.png 2x" width="20" height="20">
<picture><source srcset="https://cdn.shared.example/source.png"><img src="data:image/gif;base64,R0lGODlhAQABAAAAACw=" width="20" height="20"></picture>
<img src="http://cdn.shared.example/plain-http.png" width="20" height="20">
<div src="https://cdn.shared.example/div-src.png">y</div>
<a href="https://links.shared.example/c?utm_source=VALUE-utm-b&amp;u=https://dest.example/SECRET-PATH-5">three</a></p>`,
		`<p><a href="https://links.shared.example/d?b_only=VALUE-b1">four</a></p>`,
	}
	testslot.Browser(t, 1)
	cmd := exec.Command("node", "../../../../scripts/trackeval.mjs", writeBodies(t, domains, html))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("trackeval.mjs: %v\n%s", err, stderr.String())
	}
	want := `{"messages":3,"errors":0,"blockedRequests":0,"trackersMore":0,` +
		`"imageHosts":[` +
		`{"host":"mltrk.io","messages":2,"droppedHost":2,"droppedShape":0,"kept":0},` +
		`{"host":"px.shared.example","messages":2,"droppedHost":0,"droppedShape":2,"kept":0},` +
		`{"host":"cdn.shared.example","messages":2,"droppedHost":0,"droppedShape":0,"kept":4},` +
		`{"host":"(other)","messages":1,"droppedHost":0,"droppedShape":0,"kept":1}],"imageHostsMore":0,` +
		`"linkHosts":[` +
		`{"host":"links.shared.example","messages":3,"links":3,"urlParams":{"u":2}},` +
		`{"host":"(other)","messages":1,"links":1,"urlParams":{}}],"linkHostsMore":0,` +
		`"params":[` +
		`{"name":"(other)","senders":2,"links":3},` +
		`{"name":"u","senders":2,"links":2}],"paramsMore":0}` + "\n"
	if string(out) != want {
		t.Errorf("got  %s\nwant %s", out, want)
	}
	for _, s := range []string{"VALUE-", "SECRET-PATH", "dest.example", "bare-token", "solo_param", "b_only", "once-only", "unique-recipient", "single.example", "sender-one", "sender-two", "/open/", "logo.png"} {
		if bytes.Contains(out, []byte(s)) || bytes.Contains(stderr.Bytes(), []byte(s)) {
			t.Errorf("output contains %q", s)
		}
	}
}

// fixtureConfig writes a pneu config naming the fixture account ta.
func fixtureConfig(t *testing.T, ta testmail.Account) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"accounts": []map[string]string{{
		"name": ta.Name, "email": ta.Email, "notmuchConfig": ta.NotmuchConfig, "gmiDir": filepath.Join(ta.Root, "gmail"),
	}}})
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

var urlInBody = regexp.MustCompile(`https?://[^\s"'<>()]+`)

// The script end to end on the fixture, both accounts: one JSON object
// with only the promised fields, the fixture's receipt pixels counted, and
// nothing of the mail in it: no subject, address, Message-ID, sender
// domain, URL path or parameter value, and (every fixture host being in
// one message) no hostname. Its temp dir is gone afterwards.
func TestTrackevalScript(t *testing.T) {
	if testing.Short() {
		t.Skip("launches headless chromium")
	}
	for _, bin := range []string{"chromium", "node", "go"} {
		if _, err := exec.LookPath(bin); err != nil && (bin != "chromium" || os.Getenv("CHROMIUM") == "") {
			t.Skip(bin + " not installed")
		}
	}
	env := testmail.Setup(t)
	for _, ta := range env.Accounts {
		t.Run(ta.Name, func(t *testing.T) {
			tmp := t.TempDir()
			testslot.Browser(t, 1)
			cmd := exec.Command("../../../../scripts/trackeval", ta.Name, "50")
			cmd.Env = append(os.Environ(), "TRACKEVAL_CONFIG="+fixtureConfig(t, ta), "TMPDIR="+tmp)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("trackeval: %v\n%s", err, stderr.String())
			}
			if left, _ := filepath.Glob(filepath.Join(tmp, "trackeval.*")); len(left) > 0 {
				t.Errorf("temp dir left behind: %v", left)
			}

			acct := account(ta)
			ids, err := acct.MessageIDs(context.Background(), Query)
			if err != nil {
				t.Fatal(err)
			}
			var secrets []string
			bodies := 0
			for _, id := range ids {
				m, _ := acct.Message(context.Background(), id)
				body, ok := web.HTMLBody(&m)
				if !ok {
					continue
				}
				bodies++
				secrets = append(secrets, m.Headers["Subject"], id, senderDomain(m.Headers["From"]))
				if i := strings.Index(m.Headers["From"], "<"); i >= 0 {
					secrets = append(secrets, strings.Trim(m.Headers["From"][i:], "<>"))
				}
				for _, raw := range urlInBody.FindAllString(strings.ReplaceAll(body, "&amp;", "&"), -1) {
					u, err := url.Parse(raw)
					if err != nil {
						continue
					}
					secrets = append(secrets, u.Hostname())
					if len(u.Path) > 1 {
						secrets = append(secrets, u.Path)
					}
					for _, vs := range u.Query() {
						secrets = append(secrets, vs...)
					}
				}
			}

			if bytes.Count(out, []byte("\n")) != 1 {
				t.Errorf("not one line: %s", out)
			}
			var got struct {
				Messages, Errors, BlockedRequests int
				ImageHosts                        []map[string]any
				LinkHosts                         []map[string]any
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(out, &keys); err != nil {
				t.Fatalf("not JSON: %s", out)
			}
			names := make([]string, 0, len(keys))
			for k := range keys {
				names = append(names, k)
			}
			slices.Sort(names)
			if want := []string{"blockedRequests", "errors", "imageHosts", "imageHostsMore", "linkHosts", "linkHostsMore", "messages", "params", "paramsMore", "trackersMore"}; !slices.Equal(names, want) {
				t.Errorf("fields %v", names)
			}
			json.Unmarshal(out, &got)
			if got.Messages != bodies || got.Errors != 0 || got.BlockedRequests != 0 {
				t.Errorf("messages %d errors %d blocked %d, want %d 0 0", got.Messages, got.Errors, got.BlockedRequests, bodies)
			}
			shape := 0.0
			for _, h := range append(got.ImageHosts, got.LinkHosts...) {
				if h["host"] != "(other)" {
					t.Errorf("a one-message host printed: %v", h["host"])
				}
				if n, ok := h["droppedShape"].(float64); ok {
					shape += n
				}
			}
			if shape == 0 {
				t.Error("the fixture's 1x1 pixel was not counted")
			}
			for _, s := range secrets {
				// Too short to tell from a count or a key.
				if len(s) < 4 || (len(s) < 6 && strings.Trim(s, "0123456789") == "") {
					continue
				}
				if bytes.Contains(out, []byte(s)) || bytes.Contains(stderr.Bytes(), []byte(s)) {
					t.Errorf("output contains %q", s)
				}
			}
		})
	}
}
