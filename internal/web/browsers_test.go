package web

import (
	"cmp"
	"os"
	"os/exec"
	"testing"
	"time"
)

// chromium is the headless Chromium a browser test drives through node.
// The test is skipped under -short (scripts/test's quick run) or when
// either is missing.
func chromium(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("launches a headless browser")
	}
	bin, err := exec.LookPath(cmp.Or(os.Getenv("CHROMIUM"), "chromium"))
	if err != nil {
		t.Skip("chromium not installed")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	return bin
}

// patience is how long a browser test waits for what must come: it bounds
// how long a failure takes and nothing that passes, so it is far past what
// a loaded machine needs. The drivers give a page's load as long, and are
// themselves given half as long again, so that they are who says so.
const patience = time.Minute
