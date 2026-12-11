package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/config"
)

func TestAccountAttention(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	os.WriteFile(cfg, []byte(`{"port":7317,"accounts":[{"name":"personal","email":"me@example.com","notmuchConfig":"/n","gmiDir":"/g"}]}`), 0o644)
	judge := filepath.Join(dir, "judge")
	os.WriteFile(judge, []byte("#!/bin/sh\n"), 0o755)
	plain := filepath.Join(dir, "plain")
	os.WriteFile(plain, []byte("x"), 0o644)

	get := func() *config.Attention {
		t.Helper()
		c, err := config.Load(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return c.Accounts[0].Attention
	}
	run := func(args ...string) error {
		return account(append([]string{"attention", "--config", cfg}, args...))
	}

	// No flags only says.
	if err := run("personal"); err != nil {
		t.Fatal(err)
	}
	if a := get(); a != nil {
		t.Fatalf("no flags changed the config: %+v", a)
	}
	if err := run("personal", "--github", "octo"); err == nil {
		t.Fatal("--github with attention off")
	}
	if err := run("personal", "--rules"); err != nil {
		t.Fatal(err)
	}
	if a := get(); a == nil || !a.Equal(config.Attention{}) {
		t.Fatalf("rules only: %+v", a)
	}
	if b, _ := os.ReadFile(cfg); !strings.Contains(string(b), `"attention": {}`) {
		t.Fatalf("rules only wrote %s", b)
	}
	if err := run("personal", "--model", "claude"); err != nil {
		t.Fatal(err)
	}
	if a := get(); a == nil || !a.Equal(config.Attention{Model: "claude"}) {
		t.Fatalf("claude: %+v", a)
	}
	// The owners, set and kept across a change of model, and cleared.
	if err := run("personal", "--github", "octo, Example-Org"); err != nil {
		t.Fatal(err)
	}
	if a := get(); a == nil || !a.Equal(config.Attention{Model: "claude", GitHub: []string{"octo", "Example-Org"}}) {
		t.Fatalf("github: %+v", a)
	}
	if err := run("personal", "--exec", judge); err != nil {
		t.Fatal(err)
	}
	if a := get(); a == nil || !a.Equal(config.Attention{Model: "exec", Exec: judge, GitHub: []string{"octo", "Example-Org"}}) {
		t.Fatalf("exec: %+v", a)
	}
	var seventeen []string
	for i := range 17 {
		seventeen = append(seventeen, fmt.Sprintf("o%d", i))
	}
	for _, bad := range []string{"has space", "under_score", strings.Repeat("a", 40), "a,A", strings.Join(seventeen, ",")} {
		if err := run("personal", "--github", bad); err == nil {
			t.Errorf("--github %q accepted", bad)
		}
	}
	if err := run("personal", "--github", ""); err != nil {
		t.Fatal(err)
	}
	if a := get(); a == nil || !a.Equal(config.Attention{Model: "exec", Exec: judge}) {
		t.Fatalf("github cleared: %+v", a)
	}
	if b, _ := os.ReadFile(cfg); strings.Contains(string(b), "github") {
		t.Fatalf("cleared, but written: %s", b)
	}
	if err := run("personal", "--off"); err != nil {
		t.Fatal(err)
	}
	if a := get(); a != nil {
		t.Fatalf("off: %+v", a)
	}

	// Refused, and the config left as it was.
	for _, args := range [][]string{
		{"personal", "--model", "exec"},
		{"personal", "--model", "haiku"},
		{"personal", "--exec", "judge"},
		{"personal", "--exec", plain},
		{"personal", "--exec", filepath.Join(dir, "missing")},
		{"personal", "--model", "claude", "--off"},
		{"personal", "--rules", "--model", "claude"},
		{"personal", "--off", "--github", "x"},
		{"personal", "--exec", judge, "--model", "claude"},
		{"nobody", "--rules"},
		{"bad name", "--rules"},
		{},
	} {
		if err := run(args...); err == nil {
			t.Errorf("%q: accepted", args)
		}
		if a := get(); a != nil {
			t.Fatalf("%q changed the config: %+v", args, a)
		}
	}

	// A client refuses, pointing at its server; its config is untouched.
	client := filepath.Join(dir, "client.json")
	body := `{"server":{"ssh":"box","node":"n1","port":7320}}`
	os.WriteFile(client, []byte(body), 0o644)
	err := account([]string{"attention", "--config", client, "personal"})
	if err == nil || !strings.Contains(err.Error(), "client of box") || !strings.Contains(err.Error(), "pneu account attention personal") ||
		!strings.Contains(err.Error(), "ClearAllForwardings=yes") || errors.As(err, new(usageError)) {
		t.Fatalf("on a client: %v", err)
	}
	if b, _ := os.ReadFile(client); string(b) != body {
		t.Fatalf("client config rewritten: %s", b)
	}
}

// No flags: the settings, the owners, and the notes file's state, never
// its text.
func TestAccountAttentionShow(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	os.WriteFile(cfg, []byte(`{"port":7317,"accounts":[{"name":"personal","email":"me@example.com","notmuchConfig":"/n","gmiDir":"/g","attention":{"model":"claude","github":["octo"]}}]}`), 0o644)
	notes := filepath.Join(dir, "attention.txt")
	var o recordOut
	show := func() string {
		t.Helper()
		o.lines = nil
		if err := showAttention(cfg, "personal", &o); err != nil {
			t.Fatal(err)
		}
		return strings.Join(o.lines, "\n")
	}
	if got := show(); !strings.Contains(got, "Anthropic") || !strings.Contains(got, "repositories of octo are Now") || !strings.Contains(got, "attention.txt: none") {
		t.Errorf("%s", got)
	}
	os.WriteFile(notes, []byte("Schools are today: a secret word, wombat."), 0o600)
	if got := show(); !strings.Contains(got, "in use, 41 bytes") || strings.Contains(got, "wombat") {
		t.Errorf("%s", got)
	}
	os.Chmod(notes, 0o666)
	if got := show(); !strings.Contains(got, "refused (others can write it") {
		t.Errorf("%s", got)
	}
}

type recordOut struct {
	termOut
	lines []string
}

func (r *recordOut) say(format string, a ...any) {
	r.lines = append(r.lines, fmt.Sprintf(format, a...))
}

// N10: a github that isn't an array of names is refused, a change of
// model doesn't drop it unseen, and --github replaces it.
func TestAccountAttentionBadGitHub(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	os.WriteFile(cfg, []byte(`{"port":7317,"accounts":[{"name":"personal","email":"me@example.com","notmuchConfig":"/n","gmiDir":"/g","attention":{"github":null}}]}`), 0o644)
	if _, err := config.Load(cfg); err == nil || !strings.Contains(err.Error(), "account personal") {
		t.Errorf("load: %v", err)
	}
	var o recordOut
	if err := doAttention(cfg, "personal", attentionChange{mode: &config.Attention{Model: "claude"}}, &o); err == nil {
		t.Error("a change of model wrote over a bad github")
	}
	owners := []string{"octo"}
	if err := doAttention(cfg, "personal", attentionChange{github: &owners}, &o); err != nil {
		t.Fatal(err)
	}
	if c, err := config.Load(cfg); err != nil || !c.Accounts[0].Attention.Equal(config.Attention{GitHub: owners}) {
		t.Errorf("%+v %v", c, err)
	}
}
