package web

import (
	"cmp"
	"os"
	"os/exec"
	"testing"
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
