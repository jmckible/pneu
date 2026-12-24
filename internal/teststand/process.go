package teststand

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"
)

// limit is a hang guard: for what is on its way whatever the test does.
const limit = 30 * time.Second

// Find is a handle to process pid, a stand-in's that the test didn't start
// itself, that has arg as one whole argument of its command line (its
// name, a script's path or the name a script is given). Between fork and
// exec it still has its parent's command line, so arg is one the parent
// hasn't: a script that only mentions it is no match. A bare pid is another process's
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
		for a := range bytes.SplitSeq(cmdline, []byte{0}) {
			if string(a) == arg {
				return p, nil
			}
		}
		if time.Now().After(end) {
			return nil, fmt.Errorf("process %d is %q, not %s", pid, cmdline, arg)
		}
	}
}

// Alive is whether p, a handle from Find, has yet to exit. One that has is
// not alive though nobody has waited for it, when a signal 0 still
// succeeds: a pidfd is readable from the exit on.
func Alive(p *os.Process) bool {
	exited := true
	err := p.WithHandle(func(fd uintptr) {
		poll := struct {
			fd              int32
			events, revents int16
		}{fd: int32(fd), events: 1} // POLLIN, which syscall doesn't name
		for {
			var now syscall.Timespec
			n, _, e := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&poll)), 1, uintptr(unsafe.Pointer(&now)), 0, 0, 0)
			if e != syscall.EINTR {
				exited = e != 0 || n != 0
				return
			}
		}
	})
	return err == nil && !exited
}

// Ended waits for p, which something has been sent to end, to have
// exited, reaped or not, and is false if it hasn't by the limit.
func Ended(p *os.Process) bool {
	for end := time.Now().Add(limit); Alive(p); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			return false
		}
	}
	return true
}
