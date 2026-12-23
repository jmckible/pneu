// Package testslot is a machine-wide limit on the browsers tests run at
// once, whichever worktree and process each run is. It is for tests only:
// nothing but a _test.go file imports it.
//
// A slot is an exclusive flock(2) on one of K files in one directory per
// user, the same for every checkout and whatever a test has set HOME,
// TMPDIR or XDG_RUNTIME_DIR to. The files are created once and never
// removed: a leftover one is harmless, and one removed while held would
// let another process take its slot twice over. The kernel drops a lock
// when its holder dies, SIGKILL included, and the descriptors are
// close-on-exec, so a browser that outlives its test holds no slot.
//
// K is two fifths of the machine's online CPUs, at least 4.
// PNEU_TEST_BROWSERS overrides it; set it the same for every run on the
// machine, since each counts only the slots it knows of.
package testslot

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	envCount   = "PNEU_TEST_BROWSERS"
	onlineCPUs = "/sys/devices/system/cpu/online"
)

// Browser blocks until this process holds weight of the machine's browser
// slots, and gives them back when t's cleanups run. weight is how many
// browsers' worth of load the caller starts.
//
// Call it once per test, after t.Parallel and the test's skips, before
// any timer the test holds itself to (the wait can be minutes) and before
// registering the cleanup that stops the browser, so that the slot goes
// back last.
//
// Call it only in the process go test started. A test that runs itself
// again (TestShellWorkerBrowser's WebKit half, under unshare) holds the
// slot outside for the run inside: were the inner run to ask too, every
// slot could be held by an outer run waiting on an inner one.
func Browser(t testing.TB, weight int) {
	t.Helper()
	online, _ := os.ReadFile(onlineCPUs)
	k, err := count(os.Getenv(envCount), string(online))
	if err != nil {
		t.Fatal(err)
	}
	p := pool{dir: fmt.Sprintf("/tmp/pneu-test-slots-%d", os.Getuid()), k: k, poll: 100 * time.Millisecond}
	p.browser(t, weight)
}

type pool struct {
	dir  string
	k    int
	poll time.Duration
}

func (p pool) browser(t testing.TB, weight int) {
	t.Helper()
	start := time.Now()
	held, err := p.take(weight)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { release(held) })
	if waited := time.Since(start); waited > time.Second {
		t.Logf("testslot: queued %s for %d of %d browser slots", waited.Round(100*time.Millisecond), weight, p.k)
	}
}

// take waits for weight slots. Waiters stand in a line, the lock on the
// queue file: only its head tries for slots, or a caller that wants two
// could wait forever behind a stream of callers that want one.
func (p pool) take(weight int) ([]*os.File, error) {
	if weight < 1 || weight > p.k {
		return nil, fmt.Errorf("testslot: weight %d of %d slots", weight, p.k)
	}
	if err := ensureDir(p.dir, os.Getuid()); err != nil {
		return nil, err
	}
	head, err := p.lock("queue", 0)
	if err != nil {
		return nil, err
	}
	defer head.Close()
	for {
		held, err := p.try(weight)
		if held != nil || err != nil {
			return held, err
		}
		time.Sleep(p.poll/2 + rand.N(p.poll))
	}
}

// try takes weight slots, or none: nil and no error when too few are free.
func (p pool) try(weight int) ([]*os.File, error) {
	var held []*os.File
	for i := 0; i < p.k && len(held) < weight; i++ {
		f, err := p.lock(fmt.Sprintf("slot.%d", i), syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			continue
		}
		if err != nil {
			release(held)
			return nil, err
		}
		held = append(held, f)
	}
	if len(held) < weight {
		release(held)
		return nil, nil
	}
	return held, nil
}

func (p pool) lock(name string, how int) (*os.File, error) {
	path := filepath.Join(p.dir, name)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|how)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// systemd-tmpfiles removes files in /tmp by age, held or not.
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func release(held []*os.File) {
	for _, f := range held {
		f.Close()
	}
}

// ensureDir makes dir, or refuses one that isn't uid's alone: /tmp is
// everyone's to write.
func ensureDir(dir string, uid int) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.IsDir():
		return fmt.Errorf("testslot: %s is not a directory (%s)", dir, fi.Mode())
	case !ok || int(st.Uid) != uid:
		return fmt.Errorf("testslot: %s belongs to another user", dir)
	case fi.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("testslot: %s is open to others (%s)", dir, fi.Mode())
	}
	return nil
}

// count is K, from the override or the kernel's list of online CPUs. The
// list and not runtime.NumCPU, which counts only the CPUs this process
// may run on: a run under taskset would believe in fewer slots.
func count(override, online string) (int, error) {
	if override != "" {
		n, err := strconv.Atoi(override)
		if err != nil || n < 1 {
			return 0, fmt.Errorf("testslot: %s=%q is not a count of browsers", envCount, override)
		}
		return n, nil
	}
	cpus, ok := cpuList(online)
	if !ok {
		cpus = runtime.NumCPU()
	}
	return max(4, cpus*2/5), nil
}

// cpuList counts the CPUs in a kernel list, such as "0-3,8,10-11".
func cpuList(s string) (int, bool) {
	n := 0
	for part := range strings.SplitSeq(strings.TrimSpace(s), ",") {
		lo, hi, ranged := strings.Cut(part, "-")
		if !ranged {
			hi = lo
		}
		a, errA := strconv.Atoi(lo)
		b, errB := strconv.Atoi(hi)
		if errA != nil || errB != nil || b < a {
			return 0, false
		}
		n += b - a + 1
	}
	return n, true
}
