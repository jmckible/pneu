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
// Every wait here therefore also ends when the test's process is gone,
// and after ten minutes, go test's own limit, whatever else happens.
package teststand

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// rounds is ten minutes of looks, a twentieth of a second apart.
const rounds = 12000

// Loop is sh that waits while cond, a shell condition, holds, looking
// twenty times a second; and no longer than this process lives, nor than
// ten minutes. It uses the variable n.
func Loop(cond string) string {
	return fmt.Sprintf(`n=0; while %s && [ -e /proc/%d ] && [ "$n" -lt %d ]; do sleep 0.05; n=$((n+1)); done`,
		cond, os.Getpid(), rounds)
}

// Until is sh that waits for the file at path to exist, and gives up when
// its directory is gone.
func Until(path string) string {
	return Loop("[ ! -e " + quote(path) + " ] && [ -d " + quote(filepath.Dir(path)) + " ]")
}

// While is sh that waits while the file at path exists: the test removes
// it, or the directory it is in goes.
func While(path string) string {
	return Loop("[ -e " + quote(path) + " ]")
}

// Idle is sh that waits for as long as a stand-in may: until it is
// killed, which is what its test is for.
func Idle() string { return Loop(":") }

// quote is path as one sh word. The paths are a test's own (t.TempDir).
func quote(path string) string {
	if strings.ContainsAny(path, "'\n") {
		panic("teststand: a path sh can't quote simply: " + path)
	}
	return "'" + path + "'"
}
