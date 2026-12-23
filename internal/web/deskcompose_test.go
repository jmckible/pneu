package web

import (
	"bytes"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/testmail"
)

var updateCompose = flag.Bool("update-compose", false, "rewrite testdata/compose")

// The desk's compose pages' bytes are kept in testdata/compose, written
// from the pages as they were before the phone's card shared their
// template (docs/phone-compose.md, section 8: the desk is unchanged).
// Each file is the status line and the body, with the page's fresh
// Message-ID and the static files' versions blanked: those change on
// every load and with every served file, the page's markup doesn't.
func TestDeskComposeGolden(t *testing.T) {
	t.Parallel()
	s := serverFor(t, testmail.Setup(t).Accounts)
	s.view.epoch = "00000000000000e1"
	idRE := regexp.MustCompile(`&lt;[0-9a-f]{32}@pneu\.[A-Za-z0-9.-]+&gt;|<[0-9a-f]{32}@pneu\.[A-Za-z0-9.-]+>`)
	verRE := regexp.MustCompile(`\?v=[0-9a-f]+`)
	for _, target := range []string{
		"/compose",
		"/compose?account=work",
		"/reply/personal/" + url.PathEscape(cabin3),
		"/reply/personal/" + url.PathEscape(cabin3) + "?all=1",
		"/reply/personal/" + url.PathEscape(weekender),
	} {
		w := do(s, "GET", target, withCookie)
		body := w.Body.String()
		if n := len(idRE.FindAllString(body, -1)); n != 1 {
			t.Fatalf("%s: %d generated Message-IDs, want the form's one", target, n)
		}
		body = verRE.ReplaceAllString(idRE.ReplaceAllString(body, "MESSAGE-ID"), "?v=")
		got := []byte(fmt.Sprintf("%d %s\n%s", w.Code, http.StatusText(w.Code), body))
		name := strings.NewReplacer("/", "_", "?", "_", "=", "", "%40", "@").Replace(strings.TrimPrefix(target, "/")) + ".html"
		path := filepath.Join("testdata", "compose", name)
		if *updateCompose {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from %s:\n%s", target, path, firstDiff(want, got))
		}
	}
}
