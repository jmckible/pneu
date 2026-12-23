// Package cputest bounds how a test's work grows, in the CPU time of the
// thread that does it: a loaded machine's wait for a core moves the wall
// clock and not this. It is for work a test can't count, a library's
// above all; where the code can count its own steps, a test bounds those.
package cputest

import (
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// guard is the most the large input's runs may take together, so work
// gone quadratic fails at once and not after fifteen of them.
const guard = 5 * time.Second

// Linear fails t unless run's work grows with its input: large is sixteen
// times small, and may take 64 times as long (a quadratic run takes 256)
// and 5ms more. A busy sibling core or a cold cache only ever adds to a
// run, so each input's time is the least of its runs: small's of five or
// more, large's of as many as it needs, fifteen at most. run does its work
// on the goroutine that calls it.
func Linear[T any](t testing.TB, run func(T), small, large T) {
	t.Helper()
	least := func(best time.Duration, in T) time.Duration {
		return min(best, spent(t, func() { run(in) }))
	}
	s, l := time.Duration(1<<62), time.Duration(1<<62)
	for range 5 {
		s = least(s, small)
	}
	var total time.Duration
	for range 15 {
		d := spent(t, func() { run(large) })
		if l, total = min(l, d), total+d; total > guard {
			break
		}
		if l <= 64*s+5*time.Millisecond {
			return
		}
		s = least(s, small)
	}
	t.Errorf("%v of CPU for the small input, %v for one sixteen times it (%.0f times)", s, l, float64(l)/float64(s))
}

// Within fails t if f takes more than limit of CPU: a guard against a
// hang, beside a bound that counts. A race build gets raceSlow times it.
func Within(t testing.TB, limit time.Duration, f func()) {
	t.Helper()
	limit *= raceSlow
	if d := spent(t, f); d > limit {
		t.Errorf("%v of CPU, over %v", d, limit)
	}
}

// spent is the CPU time f takes on its thread, user and system.
func spent(t testing.TB, f func()) time.Duration {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	start := threadCPU(t)
	f()
	return threadCPU(t) - start
}

// threadCPU is the CPU time the calling thread has had. It is
// clock_gettime's thread clock, which brings the count up to date as it
// reads: getrusage's moves only at the scheduler's tick.
func threadCPU(t testing.TB) time.Duration {
	t.Helper()
	const clockThreadCPUTime = 3 // Linux's CLOCK_THREAD_CPUTIME_ID, which syscall doesn't name
	var ts syscall.Timespec
	if _, _, errno := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, clockThreadCPUTime, uintptr(unsafe.Pointer(&ts)), 0); errno != 0 {
		t.Fatal(errno)
	}
	return time.Duration(ts.Nano())
}
