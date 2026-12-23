package teststand

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// run starts script, with a last command that says it was let go, and
// returns a channel that gets its exit status once it has ended.
func run(t *testing.T, script string) <-chan int {
	t.Helper()
	cmd := exec.Command("sh", "-c", script+"\nexit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	status, done := make(chan int, 1), make(chan struct{})
	go func() { cmd.Wait(); status <- cmd.ProcessState.ExitCode(); close(done) }()
	t.Cleanup(func() { cmd.Process.Kill(); <-done })
	return status
}

// ended fails unless the script ends with status want: 0 let go, gaveUp
// not, with nothing after its wait run.
func ended(t *testing.T, done <-chan int, want int, what string) {
	t.Helper()
	select {
	case got := <-done:
		if got != want {
			t.Fatalf("%s: the stand-in exited %d, want %d", what, got, want)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: the stand-in is still waiting", what)
	}
}

func waiting(t *testing.T, done <-chan int, what string) {
	t.Helper()
	select {
	case <-done:
		t.Fatalf("%s: the stand-in ended", what)
	case <-time.After(300 * time.Millisecond): // a watch: it can't fail a stand-in that waits
	}
}

func TestUntil(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "d")
	os.Mkdir(dir, 0o700)
	path := filepath.Join(dir, "go")
	done := run(t, Until(path))
	waiting(t, done, "nothing there yet")
	os.WriteFile(path, nil, 0o600)
	ended(t, done, 0, "the file came")

	// The leak this package is for: the file written and its directory
	// removed before a look could fall between them.
	done = run(t, Until(filepath.Join(dir, "never")))
	waiting(t, done, "nothing there yet")
	os.RemoveAll(dir)
	ended(t, done, gaveUp, "the directory went")
}

func TestWhile(t *testing.T) {
	t.Parallel()
	// Any name a test's directory can have is one sh word.
	dir := filepath.Join(t.TempDir(), "it's $HOME\n\"here\"")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "held")
	os.WriteFile(path, nil, 0o600)
	done := run(t, While(path))
	waiting(t, done, "held")
	os.Remove(path)
	ended(t, done, 0, "let go")
}

// A stand-in ends with the process that wrote its wait, and at the limit,
// with nothing else to end it.
func TestLoopEnds(t *testing.T) {
	t.Parallel()
	gone := strings.Replace(Idle(), "/proc/"+strconv.Itoa(os.Getpid())+" ]", "/proc/0 ]", 1)
	if gone == Idle() {
		t.Fatalf("no process in %q", Idle())
	}
	ended(t, run(t, gone), gaveUp, "its process gone")

	short := strings.Replace(Idle(), `-ge `+strconv.Itoa(rounds), `-ge 3`, 1)
	if short == Idle() {
		t.Fatalf("no limit in %q", Idle())
	}
	ended(t, run(t, short), gaveUp, "its limit")
	waiting(t, run(t, Idle()), "idle")
}

// go test ends a hung test before its stand-in's limit: the longest
// -timeout a run here has is scripts/test --full's.
func TestLimitPastTimeouts(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../scripts/test")
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(b), "flags+=(-timeout=")
	arg, _, _ := strings.Cut(after, ")")
	timeout, err := time.ParseDuration(arg)
	if !ok || err != nil {
		t.Fatalf("scripts/test's -timeout: %q, %v", arg, err)
	}
	if limit := rounds * 50 * time.Millisecond; limit != 40*time.Minute || limit <= timeout {
		t.Errorf("a wait's limit is %v, go test's %v", limit, timeout)
	}
}
