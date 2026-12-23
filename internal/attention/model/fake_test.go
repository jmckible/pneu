package model

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The fake: this test binary, run through a link named "claude" or "prog"
// in a directory of its own, plays the CLI (or an exec program). Its
// environment is built from scratch by the code under test, so it takes
// its mode from the file "mode" beside the link, and records what it was
// given (args, environment, working directory, stdin) in "record.json"
// there. Its envelopes are shaped like the CLI's, sanitized: no paths,
// ids or addresses.

func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "claude", "prog":
		os.Exit(fake())
	}
	os.Exit(m.Run())
}

type record struct {
	Args  []string  `json:"args"`
	Env   []string  `json:"env"`
	Dir   string    `json:"dir"`
	Files []string  `json:"files"` // the working directory's entries
	Stdin string    `json:"stdin"`
	Core  [2]uint64 `json:"core"` // RLIMIT_CORE, soft and hard
	// The --system-prompt-file's path, what it held, and its mode.
	PromptFile string `json:"promptFile"`
	Prompt     string `json:"prompt"`
	PromptMode uint32 `json:"promptMode"`
}

func fakeInit(tools []string, mcp any, key string) string {
	b, _ := json.Marshal(map[string]any{"type": "system", "subtype": "init", "cwd": "/w", "tools": tools,
		"mcp_servers": mcp, "model": "claude-haiku-5-5", "permissionMode": "default", "apiKeySource": key,
		"claude_code_version": "2.1.345", "slash_commands": []string{"review"}, "plugins": []any{}, "skills": []any{}})
	return string(b)
}

func fakeResult(output any, created int) string {
	b, _ := json.Marshal(map[string]any{"type": "result", "subtype": "success", "is_error": false, "num_turns": 2,
		"result": "", "structured_output": output, "stop_reason": "tool_use",
		"usage": map[string]any{"input_tokens": 2, "cache_creation_input_tokens": created, "cache_read_input_tokens": 0,
			"output_tokens": 200, "service_tier": "standard"}})
	return string(b)
}

const fakeAssistant = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"StructuredOutput","input":{"kind":"bulk","attention":"later"}}]}}`
const fakeThinking = `{"type":"system","subtype":"thinking_tokens","estimated_tokens":10}`

var goodAnswer = map[string]string{"kind": "bulk", "attention": "later"}

func fake() int {
	dir := filepath.Dir(os.Args[0])
	if len(os.Args) > 1 && os.Args[1] == "--sleeper" {
		// Refused at once if the test, its reader, has gone.
		alive, err := os.OpenFile(filepath.Join(dir, aliveName), os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return 1
		}
		defer alive.Close()
		os.NewFile(3, "up").Write([]byte("up"))
		onLeash(dir)
		return 0
	}
	modeB, _ := os.ReadFile(filepath.Join(dir, "mode"))
	mode := strings.TrimSpace(string(modeB))
	// extra: bytes sent beside stdin (the notes, in the prompt), for the
	// token modes.
	extraB, _ := os.ReadFile(filepath.Join(dir, "extra"))
	extra, _ := strconv.Atoi(strings.TrimSpace(string(extraB)))
	stdin, _ := io.ReadAll(os.Stdin)
	cwd, _ := os.Getwd()
	ents, _ := os.ReadDir(cwd)
	var core syscall.Rlimit
	syscall.Getrlimit(syscall.RLIMIT_CORE, &core)
	r := record{Args: os.Args[1:], Env: os.Environ(), Dir: cwd, Stdin: string(stdin), Core: [2]uint64{core.Cur, core.Max}}
	for _, e := range ents {
		r.Files = append(r.Files, e.Name())
	}
	for i := 1; i+1 < len(os.Args); i++ {
		if os.Args[i] == "--system-prompt-file" {
			r.PromptFile = os.Args[i+1]
			b, _ := os.ReadFile(r.PromptFile)
			r.Prompt = string(b)
			if fi, err := os.Lstat(r.PromptFile); err == nil {
				r.PromptMode = uint32(fi.Mode())
			}
		}
	}
	rb, _ := json.Marshal(r)
	os.WriteFile(filepath.Join(dir, "record.json"), rb, 0o600)

	init := fakeInit([]string{"StructuredOutput"}, []any{}, "none")
	result := fakeResult(goodAnswer, 1221)
	lines := []string{init, fakeThinking, fakeAssistant, result}
	say := func(ls ...string) int {
		for _, l := range ls {
			fmt.Println(l)
		}
		return 0
	}
	// sleeper is back once the sleeper is up, and says so in a file, or is
	// gone without having been.
	sleeper := func(setsid bool) {
		r, w, _ := os.Pipe()
		cmd := exec.Command(os.Args[0], "--sleeper")
		cmd.Stdout = os.Stdout
		cmd.ExtraFiles = []*os.File{w}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: setsid}
		cmd.Start()
		w.Close()
		if n, _ := r.Read(make([]byte, 2)); n > 0 {
			os.WriteFile(filepath.Join(dir, "sleeper.up"), nil, 0o600)
		}
	}
	switch mode {
	case "ok":
		return say(lines...)
	case "tools":
		return say(fakeInit([]string{"StructuredOutput", "Bash"}, []any{}, "none"), result)
	case "no-tools":
		return say(fakeInit([]string{}, []any{}, "none"), result)
	case "mcp":
		return say(fakeInit([]string{"StructuredOutput"}, []any{map[string]string{"name": "x", "status": "connected"}}, "none"), result)
	case "api-key":
		return say(fakeInit([]string{"StructuredOutput"}, []any{}, "ANTHROPIC_API_KEY"), result)
	case "key-twice":
		return say(strings.Replace(init, `"apiKeySource":"none"`, `"apiKeySource":"none","apiKeySource":"ANTHROPIC_API_KEY"`, 1), result)
	case "tokens":
		return say(init, fakeResult(goodAnswer, TokenAllowance+len(stdin)+extra))
	case "tokens-edge":
		return say(init, fakeResult(goodAnswer, TokenAllowance+len(stdin)+extra-2))
	case "two-results":
		return say(init, result, result)
	case "no-init":
		return say(fakeThinking, fakeAssistant, result)
	case "init-late":
		return say(fakeThinking, init, result)
	case "two-inits":
		return say(init, init, result)
	case "result-not-last":
		return say(init, result, `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}`)
	case "garbage":
		return say(init, "this is not json", result)
	case "blank-line":
		return say(init, "", result)
	case "result-trailing":
		return say(init, result+` {"type":"x"}`)
	case "long-line":
		return say(init, `{"type":"assistant","pad":"`+strings.Repeat("a", maxLine)+`"}`, result)
	case "big-output":
		pad := `{"type":"assistant","pad":"` + strings.Repeat("a", 64<<10) + `"}`
		for i := 0; i < 64; i++ {
			fmt.Println(pad)
		}
		return 0
	case "big-stderr":
		fmt.Fprint(os.Stderr, strings.Repeat("e", maxErr+1))
		return say(lines...)
	case "hang":
		onLeash(dir)
		return 0
	// An init that shows tools, then the run goes wrong in another way:
	// the isolation failure is still the outcome.
	case "tools-exit":
		say(fakeInit([]string{"StructuredOutput", "Bash"}, []any{}, "none"), result)
		return 1
	case "tools-garbage":
		return say(fakeInit([]string{"StructuredOutput", "Bash"}, []any{}, "none"), "garbage", result)
	case "tools-big":
		say(fakeInit([]string{"StructuredOutput", "Bash"}, []any{}, "none"))
		pad := `{"type":"assistant","pad":"` + strings.Repeat("a", 64<<10) + `"}`
		for i := 0; i < 64; i++ {
			fmt.Println(pad)
		}
		return 0
	case "tools-hang":
		say(fakeInit([]string{"StructuredOutput", "Bash"}, []any{}, "none"))
		onLeash(dir)
		return 0
	case "mcp-late":
		return say(init, fakeThinking, fakeInit([]string{"StructuredOutput"}, []any{map[string]string{"name": "x"}}, "none"), result)
	case "tokens-exit":
		say(init, fakeResult(goodAnswer, TokenAllowance+len(stdin)))
		return 1
	case "newlines":
		say(init)
		os.Stdout.Write([]byte(strings.Repeat("\n", maxClaudeOut-len(init)-1)))
		return 0
	case "grandchild":
		sleeper(false)
		return say(lines...)
	case "escaped":
		sleeper(true)
		return say(lines...)
	case "exit":
		say(lines...)
		return 1
	case "failed":
		b, _ := json.Marshal(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true,
			"usage": map[string]any{"input_tokens": 2, "cache_creation_input_tokens": 1000, "cache_read_input_tokens": 0}})
		return say(init, string(b))
	case "no-usage":
		return say(init, strings.Replace(result, `"usage"`, `"usage_"`, 1))
	case "extra-keys":
		return say(init, fakeResult(map[string]string{"kind": "bulk", "attention": "later", "why": "x"}, 1221))
	case "dup-keys":
		return say(init, strings.Replace(result, `"structured_output":{"attention":"later","kind":"bulk"}`,
			`"structured_output":{"attention":"later","kind":"bulk","kind":"person"}`, 1))
	case "now":
		return say(init, fakeResult(map[string]string{"kind": "person", "attention": "now"}, 1221))
	case "string-output":
		return say(init, fakeResult(`{"kind":"bulk","attention":"later"}`, 1221))
	case "exec-ok":
		fmt.Println(`{"kind":"person","attention":"today"}`)
		return 0
	case "exec-trailing":
		fmt.Println(`{"kind":"person","attention":"today"} {"kind":"noise","attention":"never"}`)
		return 0
	case "exec-now":
		fmt.Println(`{"kind":"person","attention":"now"}`)
		return 0
	}
	fmt.Fprintln(os.Stderr, "fake: unknown mode", mode)
	return 2
}

// Two FIFOs beside the link stand for a fake's processes, whose pids a test
// neither asks about nor signals: by the time it could, a pid may be
// another process's. One that outstays its run is on the leash, reading it
// until the test, which holds the other end, is over. The sleeper holds the
// writing end of alive, which the kernel closes as it dies.
const leashName, aliveName = "leash", "alive"

// onLeash returns once the test has let go of the leash, or at once if it
// already has: a plain open would wait for good for a test that has gone.
func onLeash(dir string) {
	if f, err := os.OpenFile(filepath.Join(dir, leashName), os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
		io.Copy(io.Discard, f)
	}
}

// sleeperAlive says whether the sleeper p's fake started, which must have
// come up, is alive at this moment.
func sleeperAlive(t *testing.T, p string) bool {
	t.Helper()
	if _, err := os.Stat(filepath.Join(filepath.Dir(p), "sleeper.up")); err != nil {
		t.Fatalf("the sleeper never came up: %v", err)
	}
	fd, err := syscall.Open(filepath.Join(filepath.Dir(p), aliveName), syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	// Nothing is ever written: EOF with no writer left, EAGAIN with one.
	switch n, err := syscall.Read(fd, make([]byte, 1)); {
	case n == 0 && err == nil:
		return false
	case err == syscall.EAGAIN:
		return true
	default:
		t.Fatalf("reading %s: %d %v", aliveName, n, err)
		return false
	}
}

// fakeAt makes a directory holding this test binary, hard-linked (or
// copied) under name (a backend runs no symlink), in the given mode, and
// returns its path.
func fakeAt(t *testing.T, name, mode string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	// Neither open waits for a far end. The leash's write end is this
	// process's alone, so its death ends what is on it too.
	for fifo, how := range map[string]int{leashName: os.O_RDWR, aliveName: os.O_RDONLY | syscall.O_NONBLOCK} {
		at := filepath.Join(filepath.Dir(p), fifo)
		if err := syscall.Mkfifo(at, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(at, how, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
	}
	placeSelf(t, p)
	setMode(t, p, mode)
	return p
}

// placeSelf puts this test binary at p: a new hard link, else a copy.
func placeSelf(t *testing.T, p string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if os.Link(self, p) == nil {
		return
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func setMode(t *testing.T, p, mode string) {
	t.Helper()
	os.Remove(filepath.Join(filepath.Dir(p), "record.json"))
	if err := os.WriteFile(filepath.Join(filepath.Dir(p), "mode"), []byte(mode), 0o600); err != nil {
		t.Fatal(err)
	}
}

func recorded(t *testing.T, p string) record {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(p), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r record
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// A fake whose test has gone ends, wherever it was: here the FIFOs are
// there and nobody holds their other ends. Its environment is the code
// under test's, so scripts/test can't see one that doesn't.
func TestFakeEndsWithoutItsTest(t *testing.T) {
	for _, args := range [][]string{nil, {"--sleeper"}} {
		p := fakeAt(t, "prog", "hang")
		for _, name := range []string{leashName, aliveName} {
			at := filepath.Join(filepath.Dir(p), name)
			if err := os.Remove(at); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(at, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(p, args...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		hung := time.AfterFunc(30*time.Second, func() { cmd.Process.Kill() })
		cmd.Wait()
		if !hung.Stop() {
			t.Errorf("a fake (%q) with no test still ran after 30s", args)
		}
	}
}
