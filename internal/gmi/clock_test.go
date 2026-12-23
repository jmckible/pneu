package gmi

import (
	"bufio"
	"context"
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

// eventually waits for something a process or goroutine is on its way to
// do, by the real clock in a bubble too, whose own stands still meanwhile.
// The minute only ends a hang, naming it: a caller says or arranges that
// nothing slower than what it waits for can make cond true.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	ts := syscall.NsecToTimespec(int64(time.Millisecond))
	for range 60_000 {
		if cond() {
			return
		}
		syscall.Nanosleep(&ts, nil)
	}
	t.Fatalf("never happened: %s", what)
}

// handClock is a pullClock that moves only when the test moves it, so a
// first pull's stall and progress are exact whatever gmi really takes.
type handClock struct {
	t   *testing.T
	mu  sync.Mutex
	at  time.Time
	tks []*handTicker
}

type handTicker struct {
	every      time.Duration
	idle, tick chan struct{} // its watcher has come to wait; let it go on
	stopped    chan struct{}
	waiting    bool // idle was received since the last tick; advance's own
}

func newHandClock(t *testing.T) *handClock { return &handClock{t: t, at: time.Now()} }

func (c *handClock) clock() pullClock { return pullClock{now: c.now, ticker: c.ticker} }

func (c *handClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *handClock) ticker(d time.Duration) (func(context.Context) bool, func()) {
	tk := &handTicker{every: d, idle: make(chan struct{}), tick: make(chan struct{}), stopped: make(chan struct{})}
	c.mu.Lock()
	c.tks = append(c.tks, tk)
	c.mu.Unlock()
	next := func(ctx context.Context) bool {
		select {
		case tk.idle <- struct{}{}:
		case <-ctx.Done():
			return false
		}
		select {
		case <-tk.tick:
			return true
		case <-ctx.Done():
			return false
		}
	}
	return next, func() { close(tk.stopped) }
}

// rest returns once the ticker's watcher waits for a tick, all it did for
// the last one done, or has stopped.
func (tk *handTicker) rest() {
	if !tk.waiting {
		select {
		case <-tk.idle:
			tk.waiting = true
		case <-tk.stopped:
		}
	}
}

// running are the tickers not stopped yet: a pull has two, its watchdog's
// and its progress's, until the watchdog stops it.
func (c *handClock) running() []*handTicker {
	c.mu.Lock()
	defer c.mu.Unlock()
	var on []*handTicker
	for _, tk := range c.tks {
		select {
		case <-tk.stopped:
		default:
			on = append(on, tk)
		}
	}
	return on
}

// advance moves the clock by d and gives each ticker one tick, as a real
// one does whose reader comes late. The clock moves only while every
// watcher waits, and advance returns once each has acted on its tick:
// nothing a watcher does straddles two instants. advance(0) has the
// watchdog count what has been read so far as read now.
func (c *handClock) advance(d time.Duration) {
	tks := c.running()
	for _, tk := range tks {
		tk.rest()
	}
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
	for _, tk := range tks {
		select {
		case tk.tick <- struct{}{}:
			tk.waiting = false
		case <-tk.stopped:
		}
		tk.rest()
	}
}

// watching waits until both of a running pull's watchers have their tickers,
// a second apart as in production with its ten-minute StallTimeout.
func (c *handClock) watching() {
	c.t.Helper()
	eventually(c.t, "the pull's watchdog and progress watch to start", func() bool { return len(c.running()) == 2 })
	for _, tk := range c.running() {
		if tk.every != time.Second {
			c.t.Fatalf("a watcher ticks every %v, want 1s", tk.every)
		}
	}
}

// alive fails the test if the watchdog has stopped the pull.
func (c *handClock) alive(when string) {
	c.t.Helper()
	if n := len(c.running()); n != 2 {
		c.t.Fatalf("%s: the pull was stopped (%d of its 2 watchers left)", when, n)
	}
}

// stubGate holds the stub's first pulls at each step it names
// (STUBGMI_GATE). SIGINT gets through it, as it does to lieer.
type stubGate struct {
	t                *testing.T
	started, release int
	buf              []byte
	opened           bool
}

// newStubGate holds every pull spawned from now until open.
func newStubGate(t *testing.T) *stubGate {
	t.Helper()
	base := t.TempDir() + "/gate"
	fifo := func(p string) int {
		must(t, syscall.Mkfifo(p, 0o600))
		// Read-write: neither end's open waits for the other.
		fd, err := syscall.Open(p, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		must(t, err)
		t.Cleanup(func() { syscall.Close(fd) })
		return fd
	}
	g := &stubGate{t: t, started: fifo(base + ".started"), release: fifo(base + ".release")}
	t.Setenv("STUBGMI_GATE", base)
	return g
}

// wait returns once a pull is held at step, the next it reaches. Call it
// after start: its cleanup opens the gate, and has to come before start's,
// which waits for the run.
func (g *stubGate) wait(step string) {
	g.t.Helper()
	g.t.Cleanup(g.open)
	eventually(g.t, "the pull held at "+step, func() bool {
		b := make([]byte, 64)
		if n, err := syscall.Read(g.started, b); err == nil {
			g.buf = append(g.buf, b[:n]...)
		}
		return strings.Contains(string(g.buf), "\n")
	})
	at, rest, _ := strings.Cut(string(g.buf), "\n")
	g.buf = []byte(rest)
	if at != step {
		g.t.Fatalf("the pull is held at %s, want %s", at, step)
	}
}

// step lets the held pull go on to its next step.
func (g *stubGate) step() { g.write("\n") }

// open lets the held pull go on to its end and holds no later one.
func (g *stubGate) open() {
	if !g.opened {
		g.opened = true
		os.Setenv("STUBGMI_GATE", "") // newStubGate's t.Setenv restores it
		g.write(strings.Repeat("\n", 1000))
	}
}

func (g *stubGate) write(s string) {
	if _, err := syscall.Write(g.release, []byte(s)); err != nil {
		g.t.Error(err)
	}
}
