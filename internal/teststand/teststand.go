// Package teststand writes the waits of the stand-ins tests start as shell
// scripts (a fake gmi, git, notmuch or browser), so that none outlives its
// test. It is for tests only: nothing but a _test.go file imports it.
//
// A stand-in that waits for its test to let it go must not depend on the
// test doing so. A test's cleanups don't run when go test times it out or
// it is killed, and one that does run is followed at once by the removal
// of the test's directory: a loop waiting for a file to appear there never
// sees it, and spins for good. Hundreds of those, each forking a sleep
// twenty times a second, once took a 20-core machine to a load of 290.
// Every wait here therefore also ends when the test's process is gone. A
// pid can be reused, or stay as a zombie, so the waits have a limit too:
// a count of looks, forty minutes of them on an idle machine and more on
// a loaded one, longer than any run's -timeout (scripts/test --full's 30
// minutes), so that go test always ends a hung test before the test's
// stand-in gives up and lets it pass.
//
// A wait that gives up is not one that was let go: it exits the script (or
// the subshell it is in) with status 97, and nothing after it runs.
package teststand

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// rounds is the limit: forty minutes of looks, a twentieth of a second
// apart.
const rounds = 40 * 60 * 20

// gaveUp is the status of a script whose wait wasn't let go.
const gaveUp = 97

// Loop is sh that waits while cond, a shell condition, holds, looking
// twenty times a second. It exits the script if this process has gone or
// the limit is reached first. It uses the variable n. A path in cond goes
// through Quote.
func Loop(cond string) string { return loop(cond, "") }

// loop is Loop, giving up as well once gone, a shell condition with its
// closing ||, holds.
func loop(cond, gone string) string {
	return fmt.Sprintf(`n=0; while %s; do if %s[ ! -e /proc/%d ] || [ "$n" -ge %d ]; then exit %d; fi; sleep 0.05; n=$((n+1)); done`,
		cond, gone, os.Getpid(), rounds, gaveUp)
}

// Until is sh that waits for the file at path to exist, and gives up when
// its directory is gone.
func Until(path string) string {
	return loop("[ ! -e "+Quote(path)+" ]", "[ ! -d "+Quote(filepath.Dir(path))+" ] || ")
}

// While is sh that waits while the file at path exists: the test removes
// it, or the directory it is in goes.
func While(path string) string {
	return Loop("[ -e " + Quote(path) + " ]")
}

// Idle is sh that waits for as long as a stand-in may: until it is
// killed, which is what its test is for.
func Idle() string { return Loop(":") }

// Quote is s as one sh word, whatever is in it.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
