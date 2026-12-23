package web

import (
	"bytes"
	"html"
	"log"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/testmem"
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

// realSnips is the phone's Inbox's previews as a page that waits for them
// has them, on a server of its own.
func realSnips(t *testing.T, env testmail.Env) map[string]string {
	t.Helper()
	want := phoneSnips(t, serverFor(t, env.Accounts), "/")
	for _, snip := range want {
		if snip != "" {
			return want
		}
	}
	t.Fatal("a page that waits for its previews has none")
	return nil
}

// keptSnips is how many of account's snippets s keeps, "" for every
// account's.
func keptSnips(s *Server, account string) int {
	s.snippets.mu.Lock()
	defer s.snippets.mu.Unlock()
	n := 0
	for k := range s.snippets.m {
		if account == "" || k.account == account {
			n++
		}
	}
	return n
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
	want := realSnips(t, env)
	last := env.Accounts[len(env.Accounts)-1].Name
	others := 0
	for k := range want {
		if strings.HasPrefix(k, last+"/") {
			want[k] = ""
		} else {
			others++
		}
	}
	held := `[ "$1" = show ] && [ "$NOTMUCH_CONFIG" = '` + env.Account(t, last).NotmuchConfig + `' ]`
	check := func(name string, s *Server) {
		t.Helper()
		var logged bytes.Buffer
		log.SetOutput(&logged)
		defer log.SetOutput(os.Stderr)
		got := phoneSnips(t, s, "/")
		if len(got) != len(want) {
			t.Errorf("%s: %d rows, want %d", name, len(got), len(want))
		}
		for k, w := range want {
			if got[k] != w {
				t.Errorf("%s: %s previews %q, want %q", name, k, got[k], w)
			}
		}
		if l := logged.String(); strings.Count(l, "\n") != 1 || strings.Contains(l, "secret") || strings.Contains(l, "@") || strings.Contains(l, "id:") {
			t.Errorf("%s: log %q", name, l)
		}
	}

	failing := serverFor(t, env.Accounts)
	notmuchScript(t, held+` && { echo "Error: everything about id:secret@x" >&2; exit 1; }
exec '`+real+`' "$@"
`, failing)
	check("failing", failing)

	// The others' are read already, by a page that waited for none: that
	// they are in time is then not notmuch's speed.
	slow := serverFor(t, env.Accounts)
	_, open, _ := holdNotmuch(t, slow, held)
	slow.previewWait = 0
	phoneSnips(t, slow, "/")
	wait(t, "the other account's previews", func() bool { return keptSnips(slow, "") >= others })
	slow.previewWait = previewWait
	check("slow", slow)
	if n := keptSnips(slow, last); n != 0 {
		t.Errorf("%d of the held account's previews were read", n)
	}
	open()
}

// The page waits for its previews as long as production does and no
// longer: with its reads held it is made at previewWait exactly, with no
// preview, the reads it left still going. They are kept, so the next page
// has them at once and reads nothing.
//
// The reads are held before their notmuch, not in it: a child process
// stops a bubble's clock.
func TestPhonePreviewWait(t *testing.T) {
	t.Parallel()
	testmem.Bubble(t, func(t *testing.T) {
		env := testmail.Setup(t)
		want := realSnips(t, env)
		s := serverFor(t, env.Accounts)
		s.previewWait = previewWait // New's, which TestSnapshotProductionBounds holds at 500ms
		runs := notmuchLog(t, s)
		held := make(chan struct{})
		free := sync.OnceFunc(func() { close(held) })
		defer free()
		s.onPreviewRead = func() { <-held }
		start := time.Now()
		got := phoneSnips(t, s, "/")
		if took := time.Since(start); took != previewWait {
			t.Errorf("the page gave its previews %v, want %v", took, previewWait)
		}
		if len(got) != len(want) {
			t.Errorf("%d rows, want %d", len(got), len(want))
		}
		for k, snip := range got {
			if snip != "" {
				t.Errorf("%s previews %q with its read held", k, snip)
			}
		}
		// A read that ended with the page would keep nothing now.
		free()
		s.previewReads.Wait()
		if n := keptSnips(s, ""); n < len(want) {
			t.Fatalf("the reads the page left kept %d previews of %d", n, len(want))
		}
		before := len(runs())
		start = time.Now()
		for k, snip := range phoneSnips(t, s, "/") {
			if snip != want[k] {
				t.Errorf("the next page: %s previews %q, want %q", k, snip, want[k])
			}
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("the next page waited %v", took)
		}
		if n := shows(runs()[before:]); len(n) != 0 {
			t.Errorf("the next page read again: %v", n)
		}
	})
}

// A read that ends inside the wait is on the page: notmuch is let go only
// once a read has begun, so the page has to have waited for it.
func TestPhonePreviewInTime(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	want := realSnips(t, env)
	s := serverFor(t, env.Accounts) // it waits as long as a read may take
	held, open, _ := holdNotmuch(t, s, `[ "$1" = show ]`)
	made := make(chan struct{})
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		for {
			if _, err := os.Stat(held); err == nil {
				open()
				return
			}
			select {
			case <-made:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	got := phoneSnips(t, s, "/")
	close(made)
	<-opened
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s previews %q, want %q", k, got[k], w)
		}
	}
}

// A read the page didn't wait for at all is kept, so the next page has its
// previews.
func TestPhonePreviewLateIsKept(t *testing.T) {
	t.Parallel()
	env := testmail.Setup(t)
	want := realSnips(t, env)
	s := serverFor(t, env.Accounts)
	s.previewWait = 0
	phoneSnips(t, s, "/")
	s.previewReads.Wait()
	if n := keptSnips(s, ""); n < len(want) {
		t.Fatalf("%d previews kept, want %d", n, len(want))
	}
	// This page may wait as long as a read takes, so it would have its
	// previews either way: that it runs no notmuch show is what says they
	// were kept. TestPhonePreviewWait has the next page at production's wait.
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
