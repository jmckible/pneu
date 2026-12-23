// Package hostile_test runs the browser harness over the hostile corpus.
// `go test ./...` skips testdata/, so run it by path: go test ./testdata/hostile
package hostile_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jmckible/pneu/internal/testslot"
)

// served reads every file run.sh serves, runs or hands its servers: the
// trees it links into the served site (testdata, this directory with the
// harness pages, the cases, run.sh and webkit.py among it, and web, with
// web/static), and internal/web/templates, which holds the phone's two
// worker scripts its server answers as the shipped ones. The browsers read them,
// not this process, so without it Go's test cache keys on none of them
// and replays a pass as (cached) after mailframe.js changes. A file this
// process opens is part of the cache's key. Only regular files: a FIFO
// or a socket under these trees would block or fail the read.
func served(t *testing.T) {
	t.Helper()
	for _, dir := range []string{"..", "../../web", "../../internal/web/templates"} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			_, err = os.ReadFile(p)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// run runs run.sh with engine, skipping when it says the engine or a
// tool it needs is absent (exit 77). Runs share nothing (run.sh has a temp
// dir, ports and, for WebKit, namespaces of its own), so the tests here run
// beside each other.
func run(t *testing.T, engine string) {
	served(t)
	if testing.Short() {
		t.Skip("launches a headless browser")
	}
	// One for WebKit too: its four processes take about half a core.
	testslot.Browser(t, 1)
	cmd := exec.Command("./run.sh")
	cmd.Env = append(os.Environ(), "ENGINE="+engine)
	out, err := cmd.CombinedOutput()
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && ee.ExitCode() == 77 {
		t.Skipf("%s", out)
	}
	t.Logf("\n%s", out)
	if err != nil {
		t.Fatalf("run.sh: %v", err)
	}
}

func TestHostileCorpusInChromium(t *testing.T) {
	t.Parallel()
	run(t, "chromium")
}

// WebKit is the phone's engine (docs/phone.md, "As built: step 3a"). It
// runs headless in namespaces of its own, reaching only its loopback.
func TestHostileCorpusInWebKit(t *testing.T) {
	t.Parallel()
	run(t, "webkit")
}
