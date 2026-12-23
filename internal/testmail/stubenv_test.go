package testmail

import (
	"os"
	"strings"
	"testing"
)

func TestStubEnv(t *testing.T) {
	t.Setenv("STUBGMI_FAIL", "token")
	t.Setenv("STUBGMI_AUTH", "browser")
	t.Setenv("FAKEGMI_EXIT", "1")
	StubEnv(t)
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if (strings.HasPrefix(k, "STUBGMI_") || strings.HasPrefix(k, "FAKEGMI_")) && v != "" && kv != "STUBGMI_AUTH=instant" {
			t.Errorf("%s is still set", kv)
		}
	}
}
