package main

import (
	"errors"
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

	if err := run("personal"); err != nil {
		t.Fatal(err)
	}
	if a := get(); a == nil || *a != (config.Attention{}) {
		t.Fatalf("rules only: %+v", a)
	}
	if b, _ := os.ReadFile(cfg); !strings.Contains(string(b), `"attention": {}`) {
		t.Fatalf("rules only wrote %s", b)
	}
	if err := run("personal", "--model", "claude"); err != nil {
		t.Fatal(err)
	}
	if a := get(); a == nil || *a != (config.Attention{Model: "claude"}) {
		t.Fatalf("claude: %+v", a)
	}
	if err := run("personal", "--exec", judge); err != nil {
		t.Fatal(err)
	}
	if a := get(); a == nil || *a != (config.Attention{Model: "exec", Exec: judge}) {
		t.Fatalf("exec: %+v", a)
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
		{"personal", "--exec", judge, "--model", "claude"},
		{"nobody"},
		{"bad name"},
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
