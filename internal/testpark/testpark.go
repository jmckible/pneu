// Package testpark lets a test see that a goroutine has reached the place
// where it should wait, and is waiting there: what a sleep before "it
// hasn't returned" only bets on. It is for a wait synctest.Wait can't
// settle: on a sync.Mutex or sync.Once whose holder is stalled, in a
// bubble or out of one, or beside real sockets. Elsewhere synctest.Wait
// says more. Tests only.
//
// A successful Wait proves this much: in one snapshot of every stack,
// exactly one goroutine was in the named wait state with every mark in its
// trace, and the call hadn't returned just after. A mark is a caller, not
// the thing waited on: the trace doesn't say which mutex or channel it is,
// nor that the wait lasts until what the test will release. So a test does
// something the call must not take for its release, and then asks Still,
// which proves the same goroutine is there yet; and it asserts, after the
// release, what the call was to have waited for.
package testpark

import (
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Parked is a goroutine Wait found.
type Parked struct {
	id    string // "goroutine 12"
	state string
	marks []string
}

// at is every goroutine whose wait state is state ("select", "sleep",
// "sync.Mutex.Lock": what a trace's header has in brackets, before any
// comma) with every one of marks in its trace. A mark is a call as a trace
// writes it, "phone.(*Server).join(". A goroutine that runs, could run or
// is in a system call is in no wait state.
func at(state string, marks ...string) []string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	var ids []string
next:
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		head, trace, _ := strings.Cut(g, "\n")
		id, in, ok := strings.Cut(head, " [")
		in, _, _ = strings.Cut(in, "]")
		in, _, _ = strings.Cut(in, ", ")
		if !ok || strings.TrimSuffix(in, " (durable)") != state { // as a bubble marks some
			continue
		}
		for _, m := range marks {
			if !strings.Contains(trace, m) {
				continue next
			}
		}
		ids = append(ids, id)
	}
	return ids
}

// Wait returns once exactly one goroutine is parked in state at marks. It
// fails the test if done, closed or given its value when the call that
// should wait returns, is ready first: the call didn't wait. A test that
// holds the call at a gate releases it in a cleanup or a defer, so this
// failure ends the test rather than hanging it.
func Wait[T any](t testing.TB, done <-chan T, state string, marks ...string) *Parked {
	t.Helper()
	for tries := 0; ; tries++ {
		ids := at(state, marks...)
		notDone(t, done, state, marks)
		if len(ids) == 1 {
			return &Parked{id: ids[0], state: state, marks: marks}
		}
		if tries == 20_000 {
			t.Fatalf("%d goroutines in %q at %q, want one", len(ids), state, marks)
		}
		pause()
	}
}

// pause is a millisecond of the real clock, in a bubble too: its own stands
// still while a goroutine in it waits on a mutex.
func pause() {
	ts := syscall.NsecToTimespec(int64(time.Millisecond))
	syscall.Nanosleep(&ts, nil)
}

// Still fails the test unless p's goroutine is parked where Wait found it,
// and done isn't ready. Not for a wait that polls, which is somewhere else
// for a moment at each turn.
func Still[T any](t testing.TB, p *Parked, done <-chan T) {
	t.Helper()
	parked := slices.Contains(at(p.state, p.marks...), p.id)
	notDone(t, done, p.state, p.marks)
	if !parked {
		t.Fatalf("%s no longer waits in %q at %q", p.id, p.state, p.marks)
	}
}

func notDone[T any](t testing.TB, done <-chan T, state string, marks []string) {
	t.Helper()
	select {
	case v := <-done:
		t.Fatalf("returned (%v) instead of waiting in %q at %q", v, state, marks)
	default:
	}
}
