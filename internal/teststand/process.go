package teststand

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
	"time"
)

// limit is a hang guard: for what is on its way whatever the test does.
const limit = 30 * time.Second

// Find is a handle to process pid, a stand-in's that the test didn't start
// itself, with arg in its command line. A bare pid is another process's
// once its own has ended, so a test signals and probes through this and
// nothing else: on Linux os.FindProcess opens a pidfd, which is one
// process's for good. Where it can't, it falls back on the pid without
// saying so; Find refuses then. Take it while pid can't have been reused
// yet, as soon as it is said.
func Find(pid int, arg string) (*os.Process, error) { return find(pid, arg, limit) }

func find(pid int, arg string, within time.Duration) (*os.Process, error) {
	if pid <= 1 {
		return nil, fmt.Errorf("%d is no stand-in's pid", pid)
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return nil, err
	}
	if err := p.WithHandle(func(uintptr) {}); err != nil {
		return nil, fmt.Errorf("process %d: %w", pid, err)
	}
	// One just started has its parent's command line, and then none, on the
	// way to its own.
	for end := time.Now().Add(within); ; time.Sleep(time.Millisecond) {
		cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			return nil, err
		}
		// Alive after the read, so what was read was its own.
		if !Alive(p) {
			return nil, fmt.Errorf("process %d has ended", pid)
		}
		if bytes.Contains(cmdline, []byte(arg)) {
			return p, nil
		}
		if time.Now().After(end) {
			return nil, fmt.Errorf("process %d is %q, not %s", pid, cmdline, arg)
		}
	}
}

// Alive is whether p, a handle from Find, is there still.
func Alive(p *os.Process) bool { return p.Signal(syscall.Signal(0)) == nil }

// Ended waits for p, which something has been sent to end, to be gone,
// and is false if it isn't by the limit, which bounds only the exit and
// its reaping by whoever has that to do.
func Ended(p *os.Process) bool {
	for end := time.Now().Add(limit); Alive(p); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			return false
		}
	}
	return true
}
