# Tests: working notes for agents

Part of the working contract: AGENTS.md is the index and the rules that hold
everywhere, and this file is its detail for every `_test.go`, the JS suites,
`scripts/test` and the test helpers (`internal/testslot`, `testmem`,
`testpark`, `teststand`, `cputest`, `testmail` and its `testport`,
`testdata/fakegmi`).
Read it whole before the first edit to a test. Its rules bind as AGENTS.md's do.

The suite's contract is that `scripts/test` and `scripts/test --full` pass
every time: alone, while other worktrees run them too, and with every core
busy. Several sessions share this machine, so a loaded run is the ordinary
one.

- A run leaves nothing behind: no process, and no file outside the
  test's own directory (shared memory in /dev/shm included). A test that
  passes and leaks fails no assertion, so `scripts/test` ends each run by
  naming whatever still carries the run's mark (`PNEU_TEST_RUN`, in the
  environment of all that go test and node started), failing the run and
  stopping it; interrupted or terminated, it stops them too. That check
  is a net, not a proof: it can't see a child given an environment of its
  own, nor tell one whose environment can't be read from a stranger, and
  a pid can be reused between its look and its signal. So the rule is the
  test's to keep:
  - a stand-in written as a shell script waits only through
    `internal/teststand` (`Until`, `While`, `Idle`, `Loop`), whose waits
    also give up when the test's process is gone, exiting the script with
    status 97 and never going on as if let go. (Their limit, forty
    minutes of looks, is for a reused pid: longer than any `-timeout`, so
    that go test ends a hung test first.) Never a loop that waits for a
    file to appear: `t.Cleanup` doesn't run when go test times a test out
    or it is killed, and when it does run, the test's directory is
    removed right after it, before the loop looks. 545 such helpers of
    one test, each forking a sleep twenty times a second, once took this
    machine to a load of 290 unnoticed;
  - a stand-in opens a FIFO so that the open can't wait for a test that
    has gone: to write a line, `1<>fifo`; to read and see the test's end,
    `exec 3<>fifo 4<fifo 3<&-` with the test holding the write end from
    before the stand-in starts; in Go, `O_NONBLOCK`. One that writes more
    than a FIFO may hold (a page, under pressure) has no reading end of
    its own, or its write waits for good once the reader has gone
    (`TestTagKilledCommitsNothing`). stubgmi's opens at `STUBGMI_GATE` do
    wait, and only its lifetime, below, bounds them;
  - a plain `sleep` where a test needs one that isn't tied to it (a
    descendant that outlives its parent) is at most a minute, which is
    then the longest it can outlive a killed test;
  - a process the test didn't start itself is signalled and probed through
    a handle (`teststand.Find`) taken as its pid is said, never by a bare
    pid, which may be another's by then, nor by a pattern. A group is
    killed only while its leader, the test's own child, is not yet waited
    for: until then nothing else can have its id. A shell script reaps a
    child as it ends, so there a group is signalled from inside, as
    group 0 (`lead`, scripts/evalrun.bash);
  - `stubgmi` ends itself after forty minutes and its `STUBGMI_DURATION`,
    if that is more than none, whatever it was told;
  - a server or a browser that a script or a driver starts ends without
    that one's cleanup: the corpus's servers watch for their shell, and
    the driver of a browser in `internal/web` is a process group that its
    `close`, a cleanup from its start, kills whole, whether the driver
    quit, died or is stuck; if the test's own process is killed, the
    driver ends its browser as its stdin closes. What that leaves out: a
    driver that is stuck or killed as the test's process is, a process
    that left the group, and a `waitid` the kernel refuses, after which
    the driver alone is killed. A kill that doesn't take, or a stderr
    held past the driver's end, fails the test by name;
  - a browser run that needs a display server or shared memory has its
    own in its namespaces (run.sh and `insideNamespace` mount a tmpfs on
    /dev/shm: broadwayd leaves its segments behind);
  - after proving a test by repetition (`-count`, `--repeat`, a loaded
    run), count what is left (`pgrep -fc /tmp/Test`, `ls /dev/shm`): a
    leak of one a run is hundreds by then. And when asked what is loading
    the machine, count processes by where they came from; a list sorted
    by CPU shows the few large ones and none of the many small.
- A failure that a rerun makes go away is a fault in the test or in the
  code, and the work is to say which, by the test's name and the cause.
  Never a retry, a skip, a wider tolerance or a longer sleep. Keep the
  failing run's output (`scripts/test` does) before running again.
  One cause is the machine's and not ours: `omarchy-update` ends by
  stopping every browser the user has (`omarchy-restart-browser`, a
  SIGTERM to each `chromium` by name), a test's among them, which then
  fails with `chromium exited (0)` in the middle of a wait. The journal
  says so (`journalctl --since … | grep -i prewarm`, and pacman's log
  for the update's time): look there before looking for a fault.
- A test waits for the state it means, never for time to pass: no
  `time.Sleep` (nor `await sleep`) before an act or an assertion. The
  means, the first that fits:
  - what the code already tells (a channel, an event, a status, a file);
  - a gate in the stand-in: `FAKEGMI_GATE` and `STUBGMI_GATE` hold a gmi
    at a named step until the test lets it go, `holdNotmuch`
    (internal/web) does the same for notmuch;
  - a `testing/synctest` bubble where the behaviour under test is time
    itself (a lease, a backoff, a timeout), with `internal/testmem` for
    its sockets: a loopback socket stops a bubble's clock, testmem's
    don't. Intervals are then exact: assert the instant, not a range;
  - a clock the test steps, where a real child process or a real socket
    rules a bubble out (`internal/gmi`'s `pullClock`, `internal/push`'s
    `testArmed`, `cmd/pneu`'s `remoteEnv.afterFunc`). The test moves it
    only once it has seen the workers back at their wait;
  - `testpark.Wait` for a goroutine that must be seen waiting on a mutex
    or a lock, which none of the above can show.
- A bound is replaced by what it stood for. "X within a second" nearly
  always meant "X came by mechanism M (a cancel, the lease's end, a
  SIGINT) and not by a slower N that would get there anyway (the fake's
  own cleanup, another timeout, the pull's own end)". A long ceiling in
  its place lets N pass the test. Keep what N acts on closed for the whole
  test (a gate still shut when the assertion runs), take N out of the
  fake, or observe M itself. A ceiling that remains is a hang guard: it
  fails by name ("no X within 30s") and nothing slower than the thing
  tested can satisfy it.
- A browser page that is loaded (`readyState` `complete`) may not have
  been revealed: `pagereveal` comes just before the first frame, which on
  most pages measured was after the load. A check of what a reveal does
  waits for the reveal. And Chromium gives the page come to no view
  transition when either page is seconds slow, so a test never needs the
  engine's: it checks what the two pages did for one (`sliding` and
  `slid`, internal/web's shellbrowser_test.go), given or not.
- "Nothing happens" is asserted on a clock the test moved past the moment
  it would have happened. On real time (the browser tests, the corpus) a
  watch window is right, since it can't fail correct code; wait first for
  the state the negative depends on, and never shorten one.
- A production constant that no test waits out any more is pinned by its
  literal value in a test (`TestSnapshotProductionBounds` is the pattern),
  with any relation between constants the design depends on (the control
  socket's `Timeout` under its `ReloadTimeout`). Compared against the
  constant itself, a test follows any change.
- A rewritten test is shown to catch its fault: one mutation of the code
  under test that fails it every time, made and reverted outside the
  commit. A test moved off real time can go vacuous without a sign.
- Seams are per instance: an unexported field with production's value set
  where production constructs the thing, which nothing in production sets
  otherwise, in a commit of its own that says so. Never a package-level
  variable a test overwrites: it rules out `t.Parallel` and leaks into the
  next test. The same for the environment, the working directory, the
  default logger and `time.Local`.
- `internal/web`: a test's first statement is `t.Parallel()`. One that
  can't be (it reads back the process's log, sets the environment or
  `time.Local`, replaces `embeddedShell`) says so in a comment that begins
  `Serial:`. Each test builds its own server and fixture; none shares a
  directory, a port or a notmuch binary (`notmuch.Account.Binary`).
- Ports: `127.0.0.1:0` when the test holds the listener;
  `testport.Port(t)` when code must be told a number. Never a fixed one,
  and never 8080, lieer's own: a real `gmi auth` on this machine may hold
  it.
- Every fixture that runs `stubgmi` or `testdata/fakegmi` calls
  `testmail.StubEnv(t)` first, so no `STUBGMI_` or `FAKEGMI_` variable of
  the outer environment reaches one, and the stub's consent is instant: it
  binds no port and opens no browser. A test that wants the browser
  consent sets `STUBGMI_AUTH` with a `STUBGMI_AUTH_PORT` of its own.
  Nothing a test runs may reach the real `xdg-open`, the real port 8080,
  the real tailscaled or a real push service.
- A test that starts a browser calls `testslot.Browser(t, 1)` after
  `t.Parallel` and its skips, before any timer of its own: a machine-wide
  limit (two fifths of the CPUs, at least 4; `PNEU_TEST_BROWSERS`
  overrides) whichever worktree the run is in. Only in the process
  `go test` started, never in a test's re-run of itself.
- How work grows is bounded in steps where the code can count them
  (`internal/attention`'s htmltext, `internal/imgstore`'s occurrences,
  `internal/unsub`'s DKIM header index), and in the thread's CPU time
  (`cputest.Linear`, `cputest.Within`; `web/linear.js` for the JS) where
  it is a library's. Never a ratio of wall-clock times.
- The hostile corpus has its own rules on top (AGENTS.md, "Code rules";
  testdata/hostile/README.md): `cases.json`, run.sh's comparison and every
  pinned count and skip inventory stay as they are, and a count that
  varies is a race in the harness to be found.
- `scripts/test [--full] [--go|--js] [--repeat N] [--shuffle] [--slow N]
  [packages]`. `--repeat` runs fresh processes and stops at the first
  failure, keeping its output; `--shuffle` prints the seed to replay;
  `--slow` lists the slowest tests. A change to a test's timing is proved
  by the package at `-count=30` alone and at `-count=15` under
  `taskset -c 0-1` (few cores is how a loaded machine is reproduced
  without starving the other sessions), and `-race` once.
