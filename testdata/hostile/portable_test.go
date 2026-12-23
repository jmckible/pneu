package hostile_test

import (
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/testslot"
)

// portable runs portable/run.sh on page, a path under the repo root,
// skipping when it says Chromium or a tool it needs is absent (exit 77).
func portable(t *testing.T, page string) (string, int) {
	served(t)
	if testing.Short() {
		t.Skip("launches a headless browser")
	}
	testslot.Browser(t, 1)
	out, err := exec.Command("./portable/run.sh", page).CombinedOutput()
	code := 0
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("portable/run.sh: %v", err)
	}
	if code == 77 {
		t.Skipf("%s", out)
	}
	t.Logf("\n%s", out)
	return string(out), code
}

// pneu's own frame behind the checks any renderer can be held to
// (README.md, "Another renderer").
func TestPortableChecksPassPneu(t *testing.T) {
	t.Parallel()
	if _, code := portable(t, "testdata/hostile/portable/pneu.html"); code != 0 {
		t.Fatalf("portable/run.sh exited %d", code)
	}
}

// The control renders each case unsanitized in a frame that runs
// scripts. The portable checks must fail it on each count, or they
// would pass anything.
func TestPortableChecksFailTheControl(t *testing.T) {
	t.Parallel()
	out, code := portable(t, "testdata/hostile/portable/raw.html")
	if code != 1 {
		t.Fatalf("portable/run.sh exited %d on the control, want 1", code)
	}
	for _, want := range []string{
		"FAIL 01-inline-script.html: a script ran",
		"requests left the page",
		"http://tracker.invalid/14-open.gif",
		"a message reached the page's own origin",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the control's verdict lacks %q", want)
		}
	}
}
