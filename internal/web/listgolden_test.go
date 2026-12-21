package web

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmail"
)

var updateLists = flag.Bool("update-lists", false, "rewrite testdata/lists")

// The list pages' bytes are kept in testdata/lists, written from the
// pages as they were before the phone's snapshot shared their data
// (listData): every view on the desk and on the phone listener, sorted
// and unsorted, paged, over the sorting bound and with an account
// failing, on a fixed clock, zone and view generation. Each file is the
// status line and the body, unpinned as the harness's pages are, so an
// edit to a static file leaves them alone (TestStaticPinned holds the
// pins).
func TestListPagesGolden(t *testing.T) {
	zone := time.FixedZone("golden", -7*3600)
	saved := time.Local
	time.Local = zone
	t.Cleanup(func() { time.Local = saved })
	now := time.Date(2026, 10, 2, 9, 30, 0, 0, zone)
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	env := testmail.Setup(t)
	failing := slices.Clone(env.Accounts)
	failing[1].NotmuchConfig = filepath.Join(t.TempDir(), "gone", "notmuch-config")
	sorted := func(s *Server) { w, _ := whyFixture(t); s.Attention = w.Attention }
	views := []string{"/", "/later", "/noise", "/starred", "/sent", "/all", "/search?q=tag%3Ainbox"}
	for _, c := range []struct {
		name     string
		accounts []testmail.Account
		prep     func(*Server)
		targets  []string
	}{
		{"unsorted", env.Accounts, func(*Server) {}, views},
		{"sorted", env.Accounts, sorted, views},
		{"failing", failing, sorted, []string{"/", "/later", "/all"}},
		{"failing-unsorted", failing, func(*Server) {}, []string{"/"}},
		{"paged", env.Accounts, func(s *Server) { sorted(s); s.PerPage = 4 }, []string{"/", "/?page=1", "/?page=4", "/later?page=1", "/all?page=2"}},
		{"paged-unsorted", env.Accounts, func(s *Server) { s.PerPage = 4 }, []string{"/", "/?page=3", "/all?page=2"}},
		// Last: an inbox over the bound, which stays set.
		{"bound", env.Accounts, func(s *Server) {
			sorted(s)
			s.PerPage = 3
			b, c := snapBound, snapChunk
			t.Cleanup(func() { snapBound, snapChunk = b, c })
			snapBound, snapChunk = 4, 3
		}, []string{"/", "/?page=1", "/later", "/noise"}},
	} {
		s := serverFor(t, c.accounts)
		s.now = func() time.Time { return now }
		s.view.epoch = "00000000000000e1"
		c.prep(s)
		phone := s.PhoneHandler(pairedPhone())
		for _, target := range c.targets {
			for _, on := range []string{"desk", "phone"} {
				var code int
				var body []byte
				if on == "desk" {
					w := do(s, "GET", target, withCookie)
					code, body = w.Code, w.Body.Bytes()
				} else {
					w := doPhone(phone, "GET", target, "", withSession, header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document"))
					code, body = w.Code, w.Body.Bytes()
				}
				got := append([]byte(fmt.Sprintf("%d %s\n", code, http.StatusText(code))), unpinned(body)...)
				name := c.name + "-" + on + strings.NewReplacer("/", "_", "?", "_", "=", "", "%3A", "-").Replace(target) + ".html"
				path := filepath.Join("testdata", "lists", name)
				if *updateLists {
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
					t.Errorf("%s %s (%s) differs from %s:\n%s", on, target, c.name, path, firstDiff(want, got))
				}
			}
		}
	}
}

// firstDiff is the lines around the first difference of a and b.
func firstDiff(a, b []byte) string {
	al, bl := strings.Split(string(a), "\n"), strings.Split(string(b), "\n")
	for i := range max(len(al), len(bl)) {
		if i >= len(al) || i >= len(bl) || al[i] != bl[i] {
			get := func(l []string) string {
				if i < len(l) {
					return l[i]
				}
				return "(none)"
			}
			return fmt.Sprintf("line %d\nwant %q\n got %q", i+1, get(al), get(bl))
		}
	}
	return "(lengths differ)"
}
