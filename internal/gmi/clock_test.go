package gmi

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// Timing tests run in a synctest bubble, whose clock moves only while every
// goroutine in it waits on a channel or a timer. A goroutine waiting on a
// gmi run, a pipe or a flock holds it still, so however long a spawn really
// takes, a run takes no time on this clock, and intervals between instants
// the engine recorded are exact. The fake gmi's own log is on the real
// clock: it counts and orders runs, and is never compared with the engine's.
//
// settle returns once the engine has nothing left to do at this instant,
// and quiet once a minute has passed that way: a run that was going to
// follow has run.

func settle() { synctest.Wait() }

func quiet() {
	time.Sleep(time.Minute)
	synctest.Wait()
}

// runLog records the engine's own results; Result.Started is its clock as
// it started gmi.
type runLog struct {
	mu sync.Mutex
	rs []Result
}

func (l *runLog) add(_ string, r Result) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rs = append(l.rs, r)
}

// want returns the results so far, failing unless there are n.
func (l *runLog) want(t *testing.T, n int, what string) []Result {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.rs) != n {
		t.Fatalf("%s: %d runs, want %d: %+v", what, len(l.rs), n, l.rs)
	}
	return append([]Result(nil), l.rs...)
}

// gate holds fake gmi runs between their start and their end (FAKEGMI_GATE),
// so what a test does "during a run" is during it.
type gate struct {
	t                *testing.T
	started, release *os.File
	r                *bufio.Reader
	held             int
}

// gate holds every run spawned from now until open.
func (f *fixture) gate(t *testing.T) *gate {
	t.Helper()
	base := fmt.Sprintf("%s/gate%d", f.root, len(f.fifos))
	fifo := func(p string) *os.File {
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
		// Read-write: neither end's open waits for the other.
		fh, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.fifos = append(f.fifos, fh)
		return fh
	}
	g := &gate{t: t, started: fifo(base + ".started"), release: fifo(base + ".release")}
	g.r = bufio.NewReader(g.started)
	t.Setenv("FAKEGMI_GATE", base)
	return g
}

// wait returns once one more run is held. Call it after start: its cleanup
// opens the gate, and has to come before start's, which waits for the run.
func (g *gate) wait() {
	g.t.Helper()
	if _, err := g.r.ReadString('\n'); err != nil {
		g.t.Fatal(err)
	}
	g.held++
	g.t.Cleanup(g.open)
}

// open lets the held runs go on and holds no later one.
func (g *gate) open() {
	os.Setenv("FAKEGMI_GATE", "") // the gate's t.Setenv restores it
	for ; g.held > 0; g.held-- {
		if _, err := g.release.WriteString("\n"); err != nil {
			g.t.Error(err)
		}
	}
}

// waitForFlock returns once this process is blocked in flock(2) on lf's
// file, as the kernel lists it.
func waitForFlock(t *testing.T, lf *os.File) {
	t.Helper()
	fi, err := lf.Stat()
	if err != nil {
		t.Fatal(err)
	}
	pid, ino := fmt.Sprint(os.Getpid()), fmt.Sprintf(":%d", fi.Sys().(*syscall.Stat_t).Ino)
	waitFor(t, 10*time.Second, "the engine to block on the flock", func() bool {
		b, err := os.ReadFile("/proc/locks")
		if err != nil {
			t.Fatal(err)
		}
		for l := range strings.Lines(string(b)) {
			// 1: -> FLOCK  ADVISORY  WRITE 4242 00:2e:1234 0 EOF
			w := strings.Fields(l)
			if len(w) >= 7 && w[1] == "->" && w[2] == "FLOCK" && w[5] == pid && strings.HasSuffix(w[6], ino) {
				return true
			}
		}
		return false
	})
}
