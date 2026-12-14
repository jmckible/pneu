package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	t.Setenv("HOME", "/h")
	dir := t.TempDir()

	missing := filepath.Join(dir, "missing.json")
	if _, err := Load(missing); err == nil || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "INSTALL.md") {
		t.Fatalf("missing config: %v, want an error naming the path and INSTALL.md", err)
	}

	p := filepath.Join(dir, "c.json")
	os.WriteFile(p, []byte(`{"accounts":[{"name":"a","email":"a@x","notmuchConfig":"~/nm","gmiDir":"/abs"}]}`), 0o600)
	c, err := Load(p)
	if err != nil || c.Port != 7317 || c.Accounts[0].NotmuchConfig != "/h/nm" || c.Accounts[0].GmiDir != "/abs" {
		t.Fatalf("file: %+v %v", c, err)
	}
	if a, ok := c.Account("a"); !ok || a.GmiDir != "/abs" {
		t.Fatalf("Account(a) = %+v %v", a, ok)
	}
	if _, ok := c.Account("b"); ok {
		t.Fatal("Account(b) found an unconfigured account")
	}

	os.WriteFile(p, []byte(`{"accounts":[{"name":"a"},{"name":"a"}]}`), 0o600)
	if _, err := Load(p); err == nil {
		t.Fatal("duplicate names should error")
	}
}

func TestPeerAndServer(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	acct := `"accounts":[{"name":"a","email":"a@x","notmuchConfig":"/n","gmiDir":"/g"}]`
	cases := map[string]string{
		`{` + acct + `}`:                                                           "",
		`{` + acct + `,"peer":{"port":7320}}`:                                      "",
		`{` + acct + `,"peer":{"port":0}}`:                                         "bad peer port",
		`{` + acct + `,"peer":{"port":70000}}`:                                     "bad peer port",
		`{` + acct + `,"peer":{"port":7317}}`:                                      "bad peer port",
		`{` + acct + `,"server":{"ssh":"server"}}`:                                 "both accounts and server",
		`{"server":{"ssh":"server","node":"n1","port":7320}}`:                      "",
		`{"server":{"ssh":"server","node":"n1","port":7320},"peer":{"port":7321}}`: "both peer and server",
		`{"server":{"ssh":"-oProxyCommand=x","node":"n1","port":7320}}`:            "bad ssh target",
		`{"server":{"ssh":"a b","node":"n1","port":7320}}`:                         "bad ssh target",
		`{"server":{"ssh":"server","node":"n-1","port":7320}}`:                     "bad node",
		`{"server":{"ssh":"server","node":"n1","port":0}}`:                         "bad port",
	}
	for body, want := range cases {
		os.WriteFile(p, []byte(body), 0o600)
		c, err := Load(p)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", body, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: %v, want %q", body, err, want)
		case want == "" && strings.Contains(body, "server") && (c.Server == nil || c.Server.Node != "n1" || c.Server.Port != 7320 || len(c.Accounts) != 0):
			t.Errorf("%s: server %+v", body, c.Server)
		case want == "" && strings.Contains(body, "peer") && (c.Peer == nil || c.Peer.Port != 7320):
			t.Errorf("%s: peer %+v", body, c.Peer)
		case want == "" && !strings.Contains(body, "peer") && c.Peer != nil:
			t.Errorf("%s: peer %+v without a block", body, c.Peer)
		}
	}
	// ReadRaw and Write keep both blocks as written.
	os.WriteFile(p, []byte(`{"port":7317,"peer":{"port":7320},"server":{"ssh":"server"}}`), 0o600)
	raw, err := ReadRaw(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(p, raw); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), `"ssh": "server"`) || !strings.Contains(string(b), `"port": 7320`) {
		t.Fatalf("round trip lost a block: %s", b)
	}
}

// One account-name rule everywhere: a plain word.
func TestValidName(t *testing.T) {
	for n, want := range map[string]bool{
		"personal": true, "work": true, "acme.co": true, "a_b-c": true, "9": true, strings.Repeat("a", 32): true,
		"": false, strings.Repeat("a", 33): false, "-x": false, ".x": false, "_x": false, "a b": false,
		"$(id)": false, "`id`": false, "a;b": false, "a/b": false, "x‮y": false, "über": false, "<b>": false, "a'b": false,
	} {
		if ValidName(n) != want {
			t.Errorf("ValidName(%q) = %v", n, !want)
		}
	}
}

func TestShellWord(t *testing.T) {
	for in, want := range map[string]string{
		"server": "server", "me@server.ts.net": "me@server.ts.net", "host:22": "host:22",
		"a b": "'a b'", "$(id)": "'$(id)'", "it's": `'it'\''s'`, "x;y": "'x;y'",
	} {
		if got := ShellWord(in); got != want {
			t.Errorf("ShellWord(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestAttention(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	acct := func(att string) string {
		return `{"accounts":[{"name":"a","email":"a@x","notmuchConfig":"/n","gmiDir":"/g"` + att + `}]}`
	}
	cases := map[string]string{
		acct(``):                                "",
		acct(`,"attention":{}`):                 "",
		acct(`,"attention":{"model":"claude"}`): "",
		acct(`,"attention":{"model":"exec","exec":"/usr/bin/judge"}`):                                         "",
		acct(`,"attention":{"model":"exec"}`):                                                                 "isn't a clean absolute path",
		acct(`,"attention":{"model":"exec","exec":"judge"}`):                                                  "isn't a clean absolute path",
		acct(`,"attention":{"model":"exec","exec":"/a/../b"}`):                                                "isn't a clean absolute path",
		acct(`,"attention":{"model":"exec","exec":"/a\u0007"}`):                                               "isn't a clean absolute path",
		acct(`,"attention":{"model":"claude","exec":"/b"}`):                                                   "exec is only for model",
		acct(`,"attention":{"exec":"/b"}`):                                                                    "exec is only for model",
		acct(`,"attention":{"model":"Claude"}`):                                                               "unknown model",
		acct(`,"attention":{"model":"codex"}`):                                                                "unknown model",
		acct(`,"attention":{"github":["octo","Example-Org"]}`):                                                "",
		acct(`,"attention":{"github":["a_b"]}`):                                                               "isn't a GitHub name",
		acct(`,"attention":{"github":[""]}`):                                                                  "isn't a GitHub name",
		acct(`,"attention":{"github":["` + strings.Repeat("a", 40) + `"]}`):                                   "isn't a GitHub name",
		acct(`,"attention":{"github":["x","X"]}`):                                                             "twice",
		acct(`,"attention":{"github":"octo"}`):                                                                "account a: attention: github must be an array",
		acct(`,"attention":{"github":[7]}`):                                                                   "account a: attention: github must be an array",
		acct(`,"attention":{"github":null}`):                                                                  "account a: attention: github must be an array",
		acct(`,"attention":{"github":{}}`):                                                                    "account a: attention: github must be an array",
		acct(`,"attention":{"github":[]}`):                                                                    "",
		acct(`,"attention":{"model":"claude","github":["x"]}`):                                                "",
		acct(`,"attention":{"github":["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p","q"]}`): "more than 16",
	}
	for body, want := range cases {
		os.WriteFile(p, []byte(body), 0o600)
		c, err := Load(p)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", body, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: %v, want %q", body, err, want)
		case want == "" && strings.Contains(body, "attention") != (c.Accounts[0].Attention != nil):
			t.Errorf("%s: attention %+v", body, c.Accounts[0].Attention)
		}
	}
	// ReadRaw and Write keep the block as written: {} stays {}, absent stays absent.
	for _, att := range []string{``, `,"attention":{}`, `,"attention":{"model":"exec","exec":"/usr/bin/judge"}`} {
		os.WriteFile(p, []byte(acct(att)), 0o600)
		raw, err := ReadRaw(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := Write(p, raw); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(p)
		switch att {
		case ``:
			if c.Accounts[0].Attention != nil || strings.Contains(string(b), "attention") {
				t.Errorf("absent: %s", b)
			}
		case `,"attention":{}`:
			if c.Accounts[0].Attention == nil || !c.Accounts[0].Attention.Equal(Attention{}) || !strings.Contains(string(b), `"attention": {}`) {
				t.Errorf("rules only: %s", b)
			}
		default:
			if c.Accounts[0].Attention == nil || !c.Accounts[0].Attention.Equal(Attention{Model: ModelExec, Exec: "/usr/bin/judge"}) {
				t.Errorf("exec: %s", b)
			}
		}
	}
}

// The phone block: a server's only, its port defaulting to 7321 and never
// another listener's.
func TestPhone(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	acct := `"accounts":[{"name":"a","email":"a@x","notmuchConfig":"/n","gmiDir":"/g"}]`
	cases := map[string]int{
		`{` + acct + `}`:                                                            -1,
		`{` + acct + `,"phone":{}}`:                                                 7321,
		`{` + acct + `,"phone":{"port":8443}}`:                                      8443,
		`{` + acct + `,"phone":{"port":443}}`:                                       443,
		`{` + acct + `,"phone":{"port":7317}}`:                                      0,
		`{` + acct + `,"peer":{"port":7320},"phone":{"port":7320}}`:                 0,
		`{` + acct + `,"phone":{"port":-1}}`:                                        0,
		`{` + acct + `,"phone":{"port":65536}}`:                                     0,
		`{"server":{"ssh":"server","node":"n1","port":7320},"phone":{"port":7321}}`: 0,
	}
	for body, want := range cases {
		os.WriteFile(p, []byte(body), 0o600)
		c, err := Load(p)
		switch {
		case want == 0 && err == nil:
			t.Errorf("%s: accepted", body)
		case want == -1 && (err != nil || c.Phone != nil):
			t.Errorf("%s: %+v %v", body, c.Phone, err)
		case want > 0 && (err != nil || c.Phone == nil || c.Phone.Port != want):
			t.Errorf("%s: %+v %v, want port %d", body, c.Phone, err, want)
		}
	}
	// The VAPID contact: the project's URL by default, never an address;
	// one given is held to the webpush package's rule (contact.Valid).
	for body, want := range map[string]string{
		`{` + acct + `,"phone":{}}`:                                      "https://pneu.mckible.com/",
		`{` + acct + `,"phone":{"contact":"https://example.com/pneu"}}`:  "https://example.com/pneu",
		`{` + acct + `,"phone":{"contact":"mailto:ops@example.com"}}`:    "mailto:ops@example.com",
		`{` + acct + `,"phone":{"contact":"http://example.com/"}}`:       "",
		`{` + acct + `,"phone":{"contact":"https://example.com:8443/"}}`: "",
		`{` + acct + `,"phone":{"contact":"mailto:ops%0A@example.com"}}`: "",
		`{` + acct + `,"phone":{"contact":"ops@example.com"}}`:           "",
		`{` + acct + `,"phone":{"contact":"https://user@example.com/"}}`: "",
	} {
		os.WriteFile(p, []byte(body), 0o600)
		c, err := Load(p)
		switch {
		case want == "" && err == nil:
			t.Errorf("%s: accepted", body)
		case want != "" && (err != nil || c.Phone.VAPIDContact() != want):
			t.Errorf("%s: %+v %v, want %s", body, c.Phone, err, want)
		}
	}
	// A client's config with a phone block is refused, so a client daemon
	// never reaches a phone listener.
	os.WriteFile(p, []byte(`{"server":{"ssh":"server","node":"n1","port":7320},"phone":{}}`), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "both phone and server") {
		t.Fatalf("client with phone: %v", err)
	}
}

// The images block: a server's only, each field optional and bounded.
func TestImages(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	acct := `"accounts":[{"name":"a","email":"a@x","notmuchConfig":"/n","gmiDir":"/g"}]`
	for body, ok := range map[string]bool{
		`{` + acct + `}`:             true,
		`{` + acct + `,"images":{}}`: true,
		`{` + acct + `,"images":{"cacheMB":2048,"requestsPerHour":100,"mbPerHour":64,"totalRequestsPerHour":200,"totalMBPerHour":128}}`: true,
		`{` + acct + `,"images":{"cacheMB":0}}`:                           true,
		`{` + acct + `,"images":{"cacheMB":1048576}}`:                     true,
		`{` + acct + `,"images":{"cacheMB":1048577}}`:                     false,
		`{` + acct + `,"images":{"cacheMB":-1}}`:                          false,
		`{` + acct + `,"images":{"requestsPerHour":-5}}`:                  false,
		`{` + acct + `,"images":{"totalRequestsPerHour":1000001}}`:        false,
		`{` + acct + `,"images":{"mbPerHour":2000000}}`:                   false,
		`{` + acct + `,"images":{"totalMBPerHour":-1}}`:                   false,
		`{` + acct + `,"images":{"cacheMB":1.5}}`:                         false,
		`{` + acct + `,"images":{"cacheMB":"1024"}}`:                      false,
		`{` + acct + `,"images":{"cacheMB":99999999999999999999}}`:        false,
		`{"server":{"ssh":"server","node":"n1","port":7320},"images":{}}`: false,
	} {
		os.WriteFile(p, []byte(body), 0o600)
		_, err := Load(p)
		if (err == nil) != ok {
			t.Errorf("%s: %v", body, err)
		}
	}
	os.WriteFile(p, []byte(`{`+acct+`,"images":{"cacheMB":2048,"totalMBPerHour":128}}`), 0o600)
	c, err := Load(p)
	if err != nil || c.Images == nil || c.Images.CacheMB != 2048 || c.Images.TotalMBPerHour != 128 || c.Images.RequestsPerHour != 0 {
		t.Fatalf("%+v %v", c.Images, err)
	}
	// Written back as read (pneu account add rewrites the file).
	if err := Write(p, c); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), `"images": {
    "cacheMB": 2048,
    "totalMBPerHour": 128
  }`) {
		t.Errorf("%s", b)
	}
	os.WriteFile(p, []byte(`{"server":{"ssh":"server","node":"n1","port":7320},"images":{"cacheMB":1}}`), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "both images and server") {
		t.Fatalf("client with images: %v", err)
	}
}
