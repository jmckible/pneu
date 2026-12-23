package gmi

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// A nudge turns into one sync, no sooner than NudgeGap after the last one
// started; nudges before it collapse into it.
func TestNudge(t *testing.T) { synctest.Test(t, testNudge) }

func testNudge(t *testing.T) {
	f := newFixture(t)
	var l runLog
	e := mustNew(t, []Account{f.account("personal")}, f.opts(Options{OnSynced: l.add}))
	if err := e.Nudge("nobody"); !errors.Is(err, ErrUnknownAccount) {
		t.Fatal(err)
	}
	start(t, e)
	settle()
	l.want(t, 1, "the first sync")
	for range 20 {
		if err := e.Nudge("personal"); err != nil {
			t.Fatal(err)
		}
	}
	quiet()
	rs := l.want(t, 2, "20 nudges collapse into one sync")
	if gap := rs[1].Started.Sub(rs[0].Started); gap != NudgeGap {
		t.Fatalf("nudged sync %v after the last start, want the %v gap", gap, NudgeGap)
	}
	// Long after the last sync, a nudge runs at once.
	at := time.Now()
	e.Nudge("personal")
	settle()
	if d := l.want(t, 3, "an immediate nudged sync")[2].Started.Sub(at); d != 0 {
		t.Fatalf("eligible nudge waited %v", d)
	}
	if n := f.count("sync"); n != 3 {
		t.Fatalf("gmi ran %d times for 3 syncs", n)
	}
}

// A nudge made while a sync runs is kept: that sync may have missed the
// mail, so another follows, NudgeGap after the first started.
func TestNudgeDuringSync(t *testing.T) { synctest.Test(t, testNudgeDuringSync) }

func testNudgeDuringSync(t *testing.T) {
	f := newFixture(t)
	var l runLog
	g := f.gate(t)
	e := mustNew(t, []Account{f.account("personal")}, f.opts(Options{OnSynced: l.add}))
	start(t, e)
	g.wait()
	e.Nudge("personal")
	g.open()
	quiet()
	rs := l.want(t, 2, "the follow-up")
	if gap := rs[1].Started.Sub(rs[0].Started); gap != NudgeGap {
		t.Fatalf("follow-up %v after the first started, want %v", gap, NudgeGap)
	}
	assertSerialized(t, f.runs())
}

// Any sync answers a pending nudge: SyncNow runs at once (it ignores the
// gap) and leaves nothing for the nudge to run.
func TestSyncClearsNudge(t *testing.T) { synctest.Test(t, testSyncClearsNudge) }

func testSyncClearsNudge(t *testing.T) {
	f := newFixture(t)
	var l runLog
	e := mustNew(t, []Account{f.account("personal")}, f.opts(Options{OnSynced: l.add}))
	start(t, e)
	settle()
	at := time.Now()
	e.Nudge("personal")
	e.SyncNow("personal")
	settle()
	if d := l.want(t, 2, "SyncNow's sync")[1].Started.Sub(at); d != 0 {
		t.Fatalf("SyncNow waited %v", d)
	}
	quiet()
	l.want(t, 2, "the nudge a sync answered")
	// A push runs gmi sync, which pulls: it answers a nudge too. Nudge
	// just after a sync starts, so the debounced push comes due before the
	// nudge does.
	e.SyncNow("personal")
	settle()
	l.want(t, 3, "another sync")
	e.Nudge("personal")
	e.RequestPush("personal")
	quiet()
	if rs := l.want(t, 4, "the nudge a push answered"); rs[3].Op != OpPush {
		t.Fatalf("the last run is a %s, want the push", rs[3].Op)
	}
}

// Inside the failure backoff a nudge waits for it: push never makes a
// failing account sync faster than the engine's own backoff allows.
func TestNudgeRespectsBackoff(t *testing.T) { synctest.Test(t, testNudgeRespectsBackoff) }

func testNudgeRespectsBackoff(t *testing.T) {
	f := newFixture(t)
	t.Setenv("FAKEGMI_EXIT", "1")
	var l runLog
	// One failure: the delay is twice the interval, well past NudgeGap.
	const backoff = 4 * NudgeGap
	e := mustNew(t, []Account{f.account("personal")}, f.opts(Options{Interval: backoff / 2, MaxBackoff: time.Hour, OnSynced: l.add}))
	start(t, e)
	settle()
	l.want(t, 1, "the failed sync")
	e.Nudge("personal")
	time.Sleep(backoff)
	settle()
	rs := l.want(t, 2, "the next sync")
	if gap := rs[1].Started.Sub(rs[0].Started.Add(rs[0].Duration)); gap != backoff {
		t.Fatalf("nudge ran %v after a failure, want the %v backoff", gap, backoff)
	}
	if st, _ := e.Status("personal"); st.Failures != 2 {
		t.Fatalf("%d failures, want 2", st.Failures)
	}
}

// The poll goes on as before around nudges.
func TestNudgeKeepsPoll(t *testing.T) { synctest.Test(t, testNudgeKeepsPoll) }

func testNudgeKeepsPoll(t *testing.T) {
	f := newFixture(t)
	var l runLog
	const interval = 5 * NudgeGap
	e := mustNew(t, []Account{f.account("personal")}, f.opts(Options{Interval: interval, OnSynced: l.add}))
	start(t, e)
	settle()
	e.Nudge("personal")
	time.Sleep(NudgeGap + 3*interval)
	settle()
	rs := l.want(t, 5, "the first sync, the nudge's and three polls")
	for i, want := range []time.Duration{NudgeGap, interval, interval, interval} {
		if gap := rs[i+1].Started.Sub(rs[i].Started); gap != want {
			t.Fatalf("sync %d came %v after the one before, want %v", i+1, gap, want)
		}
	}
}

// NudgeGap counts from when gmi starts, not from when the sync began
// waiting: a sync held up by the flock (a manual pneu gmi) and then run
// briefly is followed by a nudge's sync only NudgeGap after that start.
func TestNudgeGapFromGmiStart(t *testing.T) { synctest.Test(t, testNudgeGapFromGmiStart) }

func testNudgeGapFromGmiStart(t *testing.T) {
	f := newFixture(t)
	a := f.account("personal")
	var l runLog
	o := f.opts(Options{OnSynced: l.add})
	// The engine logs that it found the flock held just before it blocks
	// on it. Blocked there it would hold the clock still, so it waits here
	// while the time passes.
	waiting, goOn := make(chan struct{}), make(chan struct{})
	o.Logf = func(format string, args ...any) {
		t.Logf(format, args...)
		if strings.Contains(format, "waiting for") {
			close(waiting)
			<-goOn
		}
	}
	e := mustNew(t, []Account{a}, o)
	start(t, e)
	settle()
	l.want(t, 1, "the first sync")
	release, err := Lock(DefaultLockPath(a.GmiDir), time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := f.gate(t)
	asked := time.Now()
	e.SyncNow("personal")
	<-waiting
	time.Sleep(2 * NudgeGap) // the sync waits on the flock past the gap
	release()
	close(goOn)
	g.wait()
	e.Nudge("personal") // during that sync
	g.open()
	quiet()
	rs := l.want(t, 3, "the held sync and the nudged one")
	if d := rs[1].Started.Sub(asked); d != 2*NudgeGap {
		t.Fatalf("the held sync started %v after it was asked for, want %v", d, 2*NudgeGap)
	}
	if gap := rs[2].Started.Sub(rs[1].Started); gap != NudgeGap {
		t.Fatalf("nudged sync %v after gmi started, want the %v gap", gap, NudgeGap)
	}
}
