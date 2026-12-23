package testmail

import (
	"os"
	"strings"
	"testing"
)

// StubEnv gives t's runs of stubgmi and of testdata/fakegmi an environment
// of the test's own: every STUBGMI_ and FAKEGMI_ variable the suite was
// started with is cleared, and the stub's consent is instant, which binds no
// port. It changes this process's environment, since the engine builds a
// run's from that. Every fixture that runs either calls it first; a test
// sets its own variables after, and one that wants the stub's browser
// consent sets STUBGMI_AUTH with a STUBGMI_AUTH_PORT from testport.Port.
func StubEnv(t testing.TB) {
	t.Helper()
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "STUBGMI_") || strings.HasPrefix(k, "FAKEGMI_") {
			t.Setenv(k, "")
		}
	}
	t.Setenv("STUBGMI_AUTH", "instant")
}
