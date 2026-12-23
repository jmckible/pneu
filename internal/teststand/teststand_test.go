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

// run starts script and returns a channel closed when it has ended.
func run(t *testing.T, script string) <-chan struct{} {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() { cmd.Process.Kill(); <-done })
	return done
}

func ended(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: the stand-in is still waiting", what)
	}
}

func waiting(t *testing.T, done <-chan struct{}, what string) {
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
	ended(t, done, "the file came")

	// The leak this package is for: the file written and its directory
	// removed before a look could fall between them.
	done = run(t, Until(filepath.Join(dir, "never")))
	waiting(t, done, "nothing there yet")
	os.RemoveAll(dir)
	ended(t, done, "the directory went")
}

func TestWhile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "held")
	os.WriteFile(path, nil, 0o600)
	done := run(t, While(path))
	waiting(t, done, "held")
	os.Remove(path)
	ended(t, done, "let go")
}

// A stand-in ends with the process that wrote its wait, and at the limit,
// with nothing else to end it.
func TestLoopEnds(t *testing.T) {
	t.Parallel()
	gone := strings.Replace(Idle(), "/proc/"+strconv.Itoa(os.Getpid())+" ]", "/proc/0 ]", 1)
	if gone == Idle() {
		t.Fatalf("no process in %q", Idle())
	}
	ended(t, run(t, gone), "its process gone")

	short := strings.Replace(Idle(), `-lt `+strconv.Itoa(rounds), `-lt 3`, 1)
	if short == Idle() {
		t.Fatalf("no limit in %q", Idle())
	}
	ended(t, run(t, short), "its limit")
	waiting(t, run(t, Idle()), "idle")
}
