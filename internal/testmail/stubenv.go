package testmail

import (
	"os"
	"strings"
	"testing"
)

// StubEnv gives t's runs of stubgmi an environment of the test's own: every
// STUBGMI_ variable the suite was started with is cleared, and consent is
// instant, which binds no port. A test that wants the stub's browser
// consent sets STUBGMI_AUTH after this, with a STUBGMI_AUTH_PORT from
// testport.Port.
func StubEnv(t testing.TB) {
	t.Helper()
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "STUBGMI_") {
			t.Setenv(k, "")
		}
	}
	t.Setenv("STUBGMI_AUTH", "instant")
}
