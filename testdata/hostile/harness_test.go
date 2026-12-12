// Package hostile_test runs the browser harness over the hostile corpus.
// `go test ./...` skips testdata/, so run it by path: go test ./testdata/hostile
package hostile_test

import (
	"errors"
	"os"
	"os/exec"
	"testing"
)

// run runs run.sh with engine, skipping when it says the engine or a
// tool it needs is absent (exit 77).
func run(t *testing.T, engine string) {
	if testing.Short() {
		t.Skip("launches a headless browser")
	}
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

func TestHostileCorpusInChromium(t *testing.T) { run(t, "chromium") }

// WebKit is the phone's engine (docs/phone.md, "As built: step 3a"). It
// runs headless in namespaces of its own, reaching only its loopback.
func TestHostileCorpusInWebKit(t *testing.T) { run(t, "webkit") }
