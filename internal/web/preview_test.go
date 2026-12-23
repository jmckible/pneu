package web

import (
	"bytes"
	"html"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmail"
)

var snipSpanRE = regexp.MustCompile(`<span class="snip">(.*?)</span>`)

// phoneSnips is a phone page's rows' previews by account/thread, "" for a
// row that draws none.
func phoneSnips(t *testing.T, s *Server, path string) map[string]string {
	t.Helper()
	w := phoneGet(s.PhoneHandler(pairedPhone()), path)
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d", path, w.Code)
	}
	out := map[string]string{}
	for _, m := range listItemRE.FindAllStringSubmatch(w.Body.String(), -1) {
		attrs := map[string]string{}
		for _, a := range liAttrRE.FindAllStringSubmatch(m[2], -1) {
			attrs[a[1]] = html.UnescapeString(a[2])
		}
		if m[1] == "sec" {
			continue
		}
		snip := ""
		if sm := snipSpanRE.FindStringSubmatch(m[3]); sm != nil {
			snip = html.UnescapeString(sm[1])
			if snip == "" {
				t.Errorf("%s: an empty preview is drawn", path)
			}
		}
		out[attrs["data-account"]+"/"+attrs["data-thread"]] = snip
	}
	return out
}

// The phone's rows carry the snapshot's own snippets, sorted or not, and
// the two share one cache; the desk's list reads no message and says none.
func TestPhonePreviewIsTheSnapshots(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	for _, sorted := range []bool{false, true} {
		s := serverFor(t, env.Accounts)
		if sorted {
			w, _ := whyFixture(t)
			s.Attention = w.Attention
		}
		runs := notmuchLog(t, s)
		// Not Sent: it reads messages on the desk too, for who they went to.
		for _, v := range []string{"/", "/all", "/later", "/starred", "/search?q=the"} {
			if w := do(s, "GET", v, withCookie); w.Code != http.StatusOK || strings.Contains(w.Body.String(), `class="snip"`) || strings.Contains(w.Body.String(), `class="face"`) {
				t.Errorf("the desk's %s: %d, or it draws the phone's rows", v, w.Code)
			}
		}
		if n := shows(runs()); len(n) != 0 {
			t.Errorf("the desk's lists read messages: %v", n)
		}
		got := phoneSnips(t, s, "/")
		n0 := len(runs())
		_, doc := getSnapshot(t, s)
		if n := shows(runs()[n0:]); len(n) != 0 {
			t.Errorf("the snapshot read again what the page had: %v", n)
		}
		some := false
		for _, r := range doc.Rows {
			snip, ok := got[r.Account+"/"+r.Thread]
			if !ok || snip != r.Snip {
				t.Errorf("%s: the page says %q (%v), the snapshot %q", r.Subject, snip, ok, r.Snip)
			}
			some = some || snip != ""
		}
		if !some || len(got) != len(doc.Rows) {
			t.Errorf("%d rows, %d in the snapshot, any preview %v", len(got), len(doc.Rows), some)
		}
	}
}

// In every other list the preview is of the thread's newest message that
// list holds: Sent's what was sent, Trash's what was thrown away. It is
// text, whatever it says.
func TestPhonePreviewMessage(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	personal := env.Account(t, "personal")
	deliverMail(t, personal, []string{"p1@x", "p3@x"}, map[string]string{
		"p1": mailMsg("p1@x", "Tue, 01 Dec 2026 09:00:00 +0000", "Previews", "", "", "The first one asks.\n"),
		"p2": mailMsg("p2@x", "Tue, 01 Dec 2026 10:00:00 +0000", "Re: Previews", "p1@x", "", "The reply that was sent.\n"),
		"p3": mailMsg("p3@x", "Tue, 01 Dec 2026 11:00:00 +0000", "Re: Previews", "p2@x", "", "<img src=x onerror=alert(1)> & \"so on\"\n"),
		"p4": mailMsg("p4@x", "Tue, 01 Dec 2026 12:00:00 +0000", "Re: Previews", "p3@x", "", "Thrown away.\n"),
	})
	for id, tag := range map[string]string{"p2@x": "+sent", "p4@x": "+trash"} {
		cmd := exec.Command("notmuch", "tag", tag, "--", "id:"+id)
		cmd.Env = append(os.Environ(), "NOTMUCH_CONFIG="+personal.NotmuchConfig)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	s := serverFor(t, env.Accounts)
	for path, want := range map[string]string{
		"/":      `<img src=x onerror=alert(1)> & "so on"`,
		"/sent":  "The reply that was sent.",
		"/trash": "Thrown away.",
	} {
		found := false
		for _, snip := range phoneSnips(t, s, path) {
			found = found || snip == want
		}
		if !found {
			t.Errorf("%s: no row previews %q", path, want)
		}
	}
	if b := phoneGet(s.PhoneHandler(pairedPhone()), "/").Body.String(); strings.Contains(b, "<img src=x") || !strings.Contains(b, "&lt;img src=x") {
		t.Error("a preview is markup")
	}
}

// A preview that can't be read leaves its row without one, and one that
// is slow is not waited for past previewWait: the other account's are
// there, and nothing of the mail is logged.
func TestPhonePreviewFails(t *testing.T) {
	// Serial: reads back the process's log.
	env := testmail.Setup(t)
	real, err := exec.LookPath("notmuch")
	if err != nil {
		t.Skip("notmuch not on PATH")
	}
	healthy := serverFor(t, env.Accounts)
	want := phoneSnips(t, healthy, "/")
	last := healthy.Accounts[len(healthy.Accounts)-1].Name
	release := filepath.Join(t.TempDir(), "release")
	for name, body := range map[string]string{
		"failing": `echo "Error: everything about id:secret@x" >&2; exit 1`,
		"slow":    `while [ ! -e '` + release + `' ]; do sleep 0.02; done`,
	} {
		s := serverFor(t, env.Accounts)
		s.previewWait = time.Second
		notmuchScript(t, `[ "$1" = show ] && [ "$NOTMUCH_CONFIG" = '`+env.Account(t, last).NotmuchConfig+`' ] && { `+body+`; }
exec '`+real+`' "$@"
`, s)
		var logged bytes.Buffer
		log.SetOutput(&logged)
		start := time.Now()
		got := phoneSnips(t, s, "/")
		took := time.Since(start)
		log.SetOutput(os.Stderr)
		// The page is made: the read it left behind may end.
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		s.previewReads.Wait()
		os.Remove(release)
		if took > 10*time.Second {
			t.Errorf("%s: the page took %v", name, took)
		}
		if len(got) != len(want) {
			t.Errorf("%s: %d rows, want %d", name, len(got), len(want))
		}
		for k, w := range want {
			if strings.HasPrefix(k, last+"/") {
				w = ""
			}
			if got[k] != w {
				t.Errorf("%s: %s previews %q, want %q", name, k, got[k], w)
			}
		}
		if l := logged.String(); strings.Count(l, "\n") != 1 || strings.Contains(l, "secret") || strings.Contains(l, "@") || strings.Contains(l, "id:") {
			t.Errorf("%s: log %q", name, l)
		}
	}
}

// A read the page didn't wait for is kept, so the next page has its
// previews.
func TestPhonePreviewLateIsKept(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	want := phoneSnips(t, serverFor(t, env.Accounts), "/")
	s := serverFor(t, env.Accounts)
	s.previewWait = 0
	phoneSnips(t, s, "/")
	kept := func() int {
		s.snippets.mu.Lock()
		defer s.snippets.mu.Unlock()
		return len(s.snippets.m)
	}
	for end := time.Now().Add(previewRead); kept() < len(want) && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	s.previewWait = previewRead
	runs := notmuchLog(t, s)
	for k, got := range phoneSnips(t, s, "/") {
		if got != want[k] {
			t.Errorf("%s previews %q, want %q", k, got, want[k])
		}
	}
	if n := shows(runs()); len(n) != 0 {
		t.Errorf("the next page read again: %v", n)
	}
}
