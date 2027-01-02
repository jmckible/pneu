package web

import (
	"encoding/json"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/testmail"
)

// forwardForm is GET /forward's form and the files it names.
func forwardForm(t *testing.T, s http.Handler, account, id string) (composeForm, []forwardFile) {
	t.Helper()
	code, body := get(t, s, "/forward/"+account+"/"+url.PathEscape(id))
	if code != http.StatusOK {
		t.Fatalf("forward: %d\n%s", code, body)
	}
	var files []forwardFile
	if err := json.Unmarshal([]byte(attrs(textareaRE.FindStringSubmatch(body)[1])["data-forward"]), &files); err != nil {
		t.Fatal(err)
	}
	return parseForm(t, body), files
}

// leaseMessage is the fixture's message with a PDF.
func leaseMessage(t *testing.T, s *Server) notmuch.Message {
	t.Helper()
	m, err := s.byName["personal"].Message(t.Context(), "DW-20260814094820-fwd@whitfield-property.example")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestForward(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	m := leaseMessage(t, fx.s)
	f, files := forwardForm(t, fx.s, "personal", m.ID)
	v := f.values
	if v.Get("to") != "" || v.Get("cc") != "" || v.Get("in_reply_to") != "" || v.Get("references") != "" || f.disabled {
		t.Errorf("a forward is addressed, threaded or locked: %v", v)
	}
	if got := v.Get("subject"); got != "Fwd: Signed lease addendum" {
		t.Errorf("subject %q: a second Fwd:, or none", got)
	}
	if f.draftKey != "forward:personal:"+m.ID {
		t.Errorf("draft key %q", f.draftKey)
	}
	body := v.Get("body")
	if !strings.Contains(body, "---------- Forwarded message ----------\nFrom: Dana Whitfield <") || !strings.Contains(body, "\n\nRobin, forwarding the countersigned") || strings.Contains(body, "\n>") {
		t.Errorf("body %q", body)
	}
	if len(files) != 1 || files[0].Name != "addendum-signed.pdf" || files[0].Type != "application/pdf" {
		t.Fatalf("files %+v", files)
	}
	// Shown as HTML, the browser takes the text from there.
	if f, files := forwardForm(t, fx.s, "personal", weekender); f.quote != "/body/personal/"+url.PathEscape(weekender) || files == nil || !strings.HasSuffix(f.values.Get("body"), "\n\n") {
		t.Errorf("html: quote-from %q files %v body %q", f.quote, files, f.values.Get("body"))
	}
	for _, target := range []string{"/forward/personal/nope@nowhere.example", "/forward/work/" + url.PathEscape(cabin3), "/forward/nobody/" + url.PathEscape(cabin3)} {
		if code, _ := get(t, fx.s, target); code != http.StatusNotFound {
			t.Errorf("%s: %d", target, code)
		}
	}
}

// The page's copy of a forward's file is the part's bytes, and goes out.
func TestForwardSendsFiles(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	m := leaseMessage(t, fx.s)
	f, files := forwardForm(t, fx.s, "personal", m.ID)
	n, err := strconv.Atoi(files[0].From[strings.LastIndex(files[0].From, "/")+1:])
	if err != nil {
		t.Fatal(err)
	}
	want, _, err := fx.s.byName["personal"].Part(t.Context(), m.ID, n)
	if err != nil {
		t.Fatal(err)
	}
	box := "/outbox/" + draftOf(f.values.Get("message_id"))
	w := postOutbox(fx.s, box+files[0].From)
	var e fileEntry
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &e) != nil {
		t.Fatalf("copy: %d %s", w.Code, w.Body)
	}
	if e != (fileEntry{ID: shaHex(want), Name: "addendum-signed.pdf", Type: "application/pdf", Size: int64(len(want))}) {
		t.Errorf("entry %+v", e)
	}
	base := box + "/part/personal/" + url.PathEscape(m.ID)
	for _, path := range []string{base + "/1", base + "/99", base + "/x", box + "/part/work/" + url.PathEscape(m.ID) + "/" + strconv.Itoa(n), "/outbox/nope" + files[0].From} {
		if w := postOutbox(fx.s, path); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	f.values.Set("to", "sam@example.org")
	f.values.Set("files", manifest(t, e))
	if w := postSend(fx.s, f.values); w.Code != http.StatusSeeOther {
		t.Fatalf("send: %d %s", w.Code, w.Body)
	}
	sent := lastSent(t, fx.sync, "personal")
	if sent.Header.Get("In-Reply-To") != "" || !strings.HasPrefix(sent.Header.Get("Content-Type"), "multipart/mixed") {
		t.Errorf("sent headers %v", sent.Header)
	}
}

// A refused forward stays its own draft; only a whole forward key is one.
func TestForwardKeepsDraftKey(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	f, _ := forwardForm(t, fx.s, "personal", cabin3)
	for key, want := range map[string]string{
		f.draftKey:                 f.draftKey,
		"forward:personal:":        "compose:work",
		"forward:nobody:" + cabin3: "compose:work",
		"forward:personal:a b":     "compose:work",
		"reply:personal:" + cabin3: "compose:work",
	} {
		f.values.Set("account", "work") // From changed: the draft stays where it was opened
		f.values.Set("draft_key", key)
		w := postSend(fx.s, f.values)
		if got := parseForm(t, w.Body.String()); w.Code != http.StatusBadRequest || got.draftKey != want {
			t.Errorf("%q: %d, key %q, want %q", key, w.Code, got.draftKey, want)
		}
	}
}

// replyAllAdds says what notmuch reply does, for every message there is.
func TestReplyAllAddsAgrees(t *testing.T) {
	t.Parallel()
	s := serverFor(t, testmail.Setup(t).Accounts)
	seen := map[bool]int{}
	for _, acct := range s.Accounts {
		ms, err := acct.Headers(t.Context(), "*")
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range ms {
			m, err := acct.Message(t.Context(), h.ID)
			if err != nil {
				t.Fatal(err)
			}
			reach := func(all bool) []string {
				r, err := acct.Reply(t.Context(), h.ID, all)
				if err != nil {
					t.Fatal(err)
				}
				var out []string
				for _, l := range []string{r.Headers.To, r.Headers.Cc, r.Headers.Bcc} {
					if as, err := mail.ParseAddressList(l); err == nil {
						for _, a := range as {
							out = append(out, strings.ToLower(a.Address))
						}
					}
				}
				return out
			}
			one := reach(false)
			want := slices.ContainsFunc(reach(true), func(a string) bool { return !slices.Contains(one, a) })
			if got := replyAllAdds(m.Headers, s.mine()); got != want {
				t.Errorf("%s %s: %v, notmuch says %v (%v)", acct.Name, h.ID, got, want, m.Headers)
			}
			seen[want]++
		}
	}
	if seen[true] < 3 || seen[false] < 3 {
		t.Errorf("the fixture tries too little: %v", seen)
	}
}

func TestReplyAllAdds(t *testing.T) {
	t.Parallel()
	mine := []string{"me@x.example", "me@work.example"}
	for _, c := range []struct {
		name string
		h    map[string]string
		want bool
	}{
		{"one sender", map[string]string{"From": "A <a@x.example>", "To": "me@x.example"}, false},
		{"to both of mine", map[string]string{"From": "a@x.example", "To": "Me@X.example, me@work.example"}, false},
		{"the sender copied", map[string]string{"From": "a@x.example", "To": "me@x.example", "Cc": "A@x.example"}, false},
		{"one more", map[string]string{"From": "a@x.example", "To": "me@x.example", "Cc": "b@x.example"}, true},
		{"mine, to one", map[string]string{"From": "me@x.example", "To": "a@x.example"}, false},
		{"mine, to two", map[string]string{"From": "me@x.example", "To": "a@x.example, b@x.example"}, false},
		{"mine, to one and a copy", map[string]string{"From": "me@x.example", "To": "a@x.example", "Cc": "b@x.example"}, true},
		{"a list's own Reply-To", map[string]string{"From": "a@x.example", "Reply-To": "l@x.example", "To": "l@x.example"}, true},
		{"a Reply-To elsewhere", map[string]string{"From": "a@x.example", "Reply-To": "b@x.example", "To": "me@x.example"}, false},
		{"undisclosed", map[string]string{"From": "a@x.example", "To": "undisclosed-recipients:;"}, false},
		{"unreadable", map[string]string{"From": "a@x.example", "To": "b@x.example <<, c@x.example"}, true},
	} {
		if got := replyAllAdds(c.h, mine); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
