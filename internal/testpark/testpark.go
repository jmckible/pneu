// Package testpark lets a test see that a goroutine has reached the place
// where it should wait, and is waiting there: what a sleep before "it
// hasn't returned" only bets on. Tests only.
package testpark

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// At reports whether some goroutine is parked (not running, runnable or in
// a system call) with every one of marks in its stack trace. A mark is a
// call as a trace writes it, "phone.(*Server).join(", or a state,
// "[select".
func At(marks ...string) bool {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
next:
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		head, _, _ := strings.Cut(g, "\n")
		if strings.Contains(head, "[run") || strings.Contains(head, "[syscall") {
			continue
		}
		for _, m := range marks {
			if !strings.Contains(g, m) {
				continue next
			}
		}
		return true
	}
	return false
}

// Wait returns once a goroutine is parked at marks (At). It fails the test
// if done, closed or given its value when the call that should wait
// returns, is ready first: the call didn't wait.
func Wait[T any](t testing.TB, done <-chan T, marks ...string) {
	t.Helper()
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		parked := At(marks...)
		select {
		case v := <-done:
			t.Fatalf("returned (%v) instead of waiting at %q", v, marks)
		default:
		}
		if parked {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("no goroutine ever waited at %q", marks)
		}
	}
}
