package notmuch

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/teststand"
)

const pngB64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// weirdID exercises query quoting: an embedded quote, a space-ish %, parens.
const weirdID = `we"ird%20(id)@example.com`

var fixture = map[string]string{
	"1:2,": `From: Alice <alice@example.com>
To: me@example.com
Subject: Hello
Date: Mon, 01 Jan 2024 10:00:00 +0000
Message-ID: <a1@example.com>

Plain body one.
`,
	"2:2,": `From: Me <me@example.com>
To: alice@example.com
Subject: Re: Hello
Date: Mon, 01 Jan 2024 11:00:00 +0000
Message-ID: <a2@example.com>
In-Reply-To: <a1@example.com>
References: <a1@example.com>

Reply body.
`,
	"3:2,": `From: Bob <bob@example.com>
To: me@example.com
Subject: HTML news
Date: Tue, 02 Jan 2024 10:00:00 +0000
Message-ID: <` + weirdID + `>
MIME-Version: 1.0
Content-Type: multipart/related; boundary="REL"

--REL
Content-Type: multipart/alternative; boundary="ALT"

--ALT
Content-Type: text/plain; charset=iso-8859-1
Content-Transfer-Encoding: quoted-printable

caf=E9
--ALT
Content-Type: text/html; charset=utf-8
Content-Transfer-Encoding: quoted-printable

<html><body><p>Hi =E2=9C=93</p><img src=3D"cid:img1@x"></body></html>
--ALT--
--REL
Content-Type: image/png
Content-ID: <img1@x>
Content-Disposition: inline; filename="dot.png"
Content-Transfer-Encoding: base64

` + pngB64 + `
--REL--
`,
	"4:2,": `From: Carol <carol@example.com>
To: me@example.com, bob@example.com
Subject: Re: HTML news
Date: Wed, 03 Jan 2024 10:00:00 +0000
Message-ID: <a4@example.com>
In-Reply-To: <` + weirdID + `>
References: <` + weirdID + `>
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="MIX"

--MIX
Content-Type: text/plain

see attached
--MIX
Content-Type: message/rfc822

From: Dan <dan@example.com>
Subject: inner
Message-ID: <inner@example.com>
Date: Wed, 03 Jan 2024 09:00:00 +0000

inner body
--MIX
Content-Type: application/pdf; name="x.pdf"
Content-Disposition: attachment; filename="x.pdf"
Content-Transfer-Encoding: base64

JVBERi0xLjQK
--MIX--
`,
}

func setup(t *testing.T) Account {
	t.Helper()
	if _, err := exec.LookPath("notmuch"); err != nil {
		t.Skip("notmuch not on PATH")
	}
	dir := t.TempDir()
	mail := filepath.Join(dir, "mail")
	for _, sub := range []string{"cur", "new", "tmp"} {
		if err := os.MkdirAll(filepath.Join(mail, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range fixture {
		if err := os.WriteFile(filepath.Join(mail, "cur", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := filepath.Join(dir, "notmuch-config")
	conf := fmt.Sprintf("[database]\npath=%s\n[user]\nname=Me\nprimary_email=me@example.com\n[new]\ntags=\n[search]\nexclude_tags=spam;trash\n[maildir]\nsynchronize_flags=false\n", mail)
	if err := os.WriteFile(cfg, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	a := Account{Name: "test", Email: "me@example.com", ConfigPath: cfg}
	ctx := context.Background()
	if _, err := a.run(ctx, nil, "new", "--quiet"); err != nil {
		t.Fatal(err)
	}
	if err := a.Tag(ctx, []string{"+inbox", "+unread"}, []string{"a1@example.com", "a2@example.com", weirdID, "a4@example.com"}); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestIDQuery(t *testing.T) {
	if got := idQuery(`a"b@c`); got != `id:"a""b@c"` {
		t.Fatal(got)
	}
}

func TestReadPath(t *testing.T) {
	a := setup(t)
	ctx := context.Background()

	t.Run("Search", func(t *testing.T) {
		res, err := a.Search(ctx, "tag:inbox", SearchOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 2 {
			t.Fatalf("want 2 threads, got %d", len(res))
		}
		r := res[0]
		if r.Account != "test" || r.Subject != "HTML news" || r.Matched != 2 || r.Total != 2 || r.Timestamp != 1704276000 || r.Query[0] == nil || r.Query[1] != nil || !slices.Contains(r.Tags, "attachment") {
			t.Fatalf("newest thread: %+v", r)
		}
		page, err := a.Search(ctx, "tag:inbox", SearchOpts{Limit: 1, Offset: 1})
		if err != nil || len(page) != 1 || page[0].Subject != "Hello" {
			t.Fatalf("paged: %+v %v", page, err)
		}
	})

	t.Run("Count", func(t *testing.T) {
		if n, err := a.Count(ctx, "tag:unread", false); err != nil || n != 4 {
			t.Fatalf("messages %d %v", n, err)
		}
		if n, err := a.Count(ctx, "tag:unread", true); err != nil || n != 2 {
			t.Fatalf("threads %d %v", n, err)
		}
	})

	t.Run("Show", func(t *testing.T) {
		msgs, err := a.Show(ctx, idQuery("a4@example.com"))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 2 || msgs[0].ID != weirdID || msgs[1].ID != "a4@example.com" || msgs[0].Depth != 0 || msgs[1].Depth != 1 {
			t.Fatalf("thread shape: %+v", msgs)
		}
		if msgs[0].Match || !msgs[1].Match || msgs[0].Account != "test" {
			t.Fatal("match flags / account")
		}

		html := msgs[0]
		if got := html.CIDs(); got["img1@x"] != 5 {
			t.Fatalf("cid map %v", got)
		}
		var sawHTML, sawLatin bool
		Walk(html.Body, func(p *Part) bool {
			switch p.ContentType {
			case "text/html":
				sawHTML = p.HasContent && strings.Contains(p.Content, "Hi ✓") && p.ID == 4
			case "text/plain":
				sawLatin = p.Content == "café"
			case "image/png":
				if p.HasContent || p.ContentLength == 0 || p.Filename != "dot.png" || p.ContentDisposition != "inline" || p.ContentTransferEncoding != "base64" {
					t.Errorf("png part %+v", p)
				}
			}
			return true
		})
		if !sawHTML || !sawLatin {
			t.Fatalf("html %v latin %v: %+v", sawHTML, sawLatin, html.Body)
		}

		fwd := msgs[1].Body[0]
		if fwd.ContentType != "multipart/mixed" || len(fwd.Children) != 3 {
			t.Fatalf("mixed: %+v", fwd)
		}
		rfc := fwd.Children[1]
		if rfc.ContentType != "message/rfc822" || len(rfc.Messages) != 1 || rfc.Messages[0].Headers["Subject"] != "inner" || rfc.Messages[0].Body[0].ID != 4 {
			t.Fatalf("rfc822: %+v", rfc)
		}
		if pdf := fwd.Children[2]; pdf.ID != 5 || pdf.Filename != "x.pdf" || pdf.HasContent {
			t.Fatalf("pdf: %+v", pdf)
		}

		// Date order across the other thread.
		msgs, err = a.Show(ctx, "subject:Hello and not subject:news")
		if err != nil || len(msgs) != 2 || msgs[0].ID != "a1@example.com" || msgs[1].Depth != 1 {
			t.Fatalf("thread A: %+v %v", msgs, err)
		}
	})

	t.Run("Message", func(t *testing.T) {
		m, err := a.Message(ctx, weirdID)
		if err != nil || m.ID != weirdID || m.Account != "test" || m.CIDs()["img1@x"] != 5 {
			t.Fatalf("message: %+v %v", m, err)
		}
		if _, err := a.Message(ctx, "nope@example.com"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing: %v", err)
		}
	})

	t.Run("Part", func(t *testing.T) {
		want, _ := base64.StdEncoding.DecodeString(pngB64)
		b, ct, err := a.Part(ctx, weirdID, 5)
		if err != nil || ct != "image/png" || !bytes.Equal(b, want) {
			t.Fatalf("png: ct=%q len=%d err=%v", ct, len(b), err)
		}
		b, ct, err = a.Part(ctx, "a4@example.com", 5)
		if err != nil || ct != "application/pdf" || string(b) != "%PDF-1.4\n" {
			t.Fatalf("pdf: ct=%q %q err=%v", ct, b, err)
		}
		// Text parts come back as UTF-8 whatever the source charset.
		b, ct, err = a.Part(ctx, weirdID, 3)
		if err != nil || string(b) != "café" || ct != "text/plain; charset=utf-8" {
			t.Fatalf("latin1: ct=%q %q err=%v", ct, b, err)
		}
		if _, _, err := a.Part(ctx, weirdID, 99); err == nil {
			t.Fatal("missing part should error")
		}
	})

	t.Run("Reply", func(t *testing.T) {
		r, err := a.Reply(ctx, "a4@example.com", true)
		if err != nil {
			t.Fatal(err)
		}
		h := r.Headers
		if h.Subject != "Re: HTML news" || h.From != "Me <me@example.com>" || h.InReplyTo != "<a4@example.com>" ||
			!strings.Contains(h.References, "<a4@example.com>") || !strings.Contains(h.To, "carol@example.com") ||
			!strings.Contains(h.To+h.Cc, "bob@example.com") || r.Original.ID != "a4@example.com" {
			t.Fatalf("reply-all: %+v", h)
		}
		r, err = a.Reply(ctx, "a4@example.com", false)
		if err != nil || strings.Contains(r.Headers.To+r.Headers.Cc, "bob@") {
			t.Fatalf("reply-sender: %+v %v", r.Headers, err)
		}
	})

	t.Run("Address", func(t *testing.T) {
		got, err := a.Address(ctx, "from:alice or from:bob")
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		if !slices.Equal(got, []string{"Alice <alice@example.com>", "Bob <bob@example.com>"}) {
			t.Fatalf("%q", got)
		}
	})

	t.Run("Errors", func(t *testing.T) {
		_, err := a.Search(ctx, "date:garbage..", SearchOpts{})
		var ne *Error
		if !errors.As(err, &ne) || ne.Stderr == "" {
			t.Fatalf("want *Error with stderr, got %v", err)
		}
	})
}

func TestTag(t *testing.T) {
	a := setup(t)
	ctx := context.Background()

	if err := a.Tag(ctx, []string{"-inbox", "+needs reply", "+a%b"}, []string{weirdID}); err != nil {
		t.Fatal(err)
	}
	msgs, err := a.Show(ctx, idQuery(weirdID))
	if err != nil {
		t.Fatal(err)
	}
	tags := msgs[0].Tags
	if slices.Contains(tags, "inbox") || !slices.Contains(tags, "needs reply") || !slices.Contains(tags, "a%b") {
		t.Fatalf("tags %v", tags)
	}
	// The other message in the thread is untouched: ids, never thread:.
	if !slices.Contains(msgs[1].Tags, "inbox") {
		t.Fatal("tag leaked to sibling")
	}
	for _, bad := range [][]string{{"inbox"}, {"+"}} {
		if err := a.Tag(ctx, bad, []string{"a1@example.com"}); err == nil {
			t.Fatalf("change %q should be rejected", bad)
		}
	}
	if err := a.Tag(ctx, []string{"+x"}, []string{"a\nb"}); err == nil {
		t.Fatal("newline in id should be rejected")
	}
}

// holdLock keeps a `notmuch tag --batch` open (it holds the Xapian write lock
// for as long as its stdin is open) and returns the release func, which the
// test's end calls too.
func holdLock(t *testing.T, a Account) func() {
	t.Helper()
	cmd := exec.Command("notmuch", "tag", "--batch")
	cmd.Env = append(os.Environ(), "NOTMUCH_CONFIG="+a.ConfigPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	w, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		w.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("holder: %v: %s", err, stderr.String())
		}
	})
	t.Cleanup(release)
	fmt.Fprintln(w, "+holder -- "+idQuery("a1@example.com"))
	// Asked of the lock file itself: a write that is merely slow says
	// nothing of who holds the lock.
	f, err := os.Open(filepath.Join(filepath.Dir(a.ConfigPath), "mail", ".notmuch", "xapian", "flintlock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for i := 0; ; i++ {
		const ofdGetlk = 36 // F_OFD_GETLK, which syscall doesn't name
		lk := syscall.Flock_t{Type: syscall.F_WRLCK}
		if err := syscall.FcntlFlock(f.Fd(), ofdGetlk, &lk); err != nil {
			t.Fatal(err)
		}
		if lk.Type != syscall.F_UNLCK {
			break
		}
		if i > 500 {
			t.Fatal("holder never took the lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return release
}

func TestTagLocked(t *testing.T) {
	a := setup(t)

	release := holdLock(t, a)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	err := a.Tag(ctx, []string{"+late"}, []string{"a2@example.com"})
	cancel()
	if !errors.Is(err, ErrLocked) {
		release()
		t.Fatalf("want ErrLocked, got %v", err)
	}
	t.Logf("locked error: %v", err)

	// Released mid-wait: Tag succeeds once the writer goes away.
	var released atomic.Bool
	time.AfterFunc(300*time.Millisecond, func() { released.Store(true); release() })
	if err := a.Tag(context.Background(), []string{"+late"}, []string{"a2@example.com"}); err != nil {
		t.Fatal(err)
	}
	if !released.Load() {
		t.Fatal("Tag did not wait for the lock")
	}
	if n, _ := a.Count(context.Background(), "tag:late", false); n != 1 {
		t.Fatal("tag not applied")
	}
}

// A write given no deadline has TagTimeout's: one that never ends, for the
// lock or anything else, is ErrLocked once it has passed.
func TestTagDefaultDeadline(t *testing.T) {
	if TagTimeout != 10*time.Second {
		t.Errorf("TagTimeout %v", TagTimeout)
	}
	a := setup(t)
	dir := t.TempDir()
	opened := filepath.Join(dir, "opened")
	a.Binary = filepath.Join(dir, "notmuch")
	if err := os.WriteFile(a.Binary, []byte("#!/bin/sh\n"+teststand.Until(opened)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Opened only for a write that nothing ended, so the test does.
	guard := time.AfterFunc(time.Minute, func() { os.WriteFile(opened, nil, 0o600) })
	defer guard.Stop()
	defer func(d time.Duration) { TagTimeout = d }(TagTimeout)
	TagTimeout = 300 * time.Millisecond
	start := time.Now()
	err := a.Tag(context.Background(), []string{"+late"}, []string{"a2@example.com"})
	if took := time.Since(start); !errors.Is(err, ErrLocked) || took < TagTimeout {
		t.Errorf("a write that never ends: %v after %v", err, took)
	}
}

func TestMessageIDs(t *testing.T) {
	a := setup(t)
	ctx := context.Background()
	got, err := a.MessageIDs(ctx, IDsQuery([]string{"a1@example.com", weirdID, "a4@example.com"}))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a4@example.com", weirdID, "a1@example.com"}; !slices.Equal(got, want) {
		t.Fatalf("got %q want %q (newest first)", got, want)
	}
	if got, err := a.MessageIDs(ctx, "tag:nothing"); err != nil || len(got) != 0 {
		t.Fatalf("empty: %q %v", got, err)
	}
}

// A Message-ID that itself begins with "id:" comes back whole, not as the
// other message it would name without its prefix.
func TestMessageIDsPrefixed(t *testing.T) {
	a := setup(t)
	ctx := context.Background()
	cfg, err := os.ReadFile(a.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	mail := strings.TrimPrefix(strings.Split(string(cfg), "\n")[1], "path=")
	for name, id := range map[string]string{"p1:2,": "id:notice@example.com", "p2:2,": "notice@example.com"} {
		msg := "From: a@example.com\nSubject: x\nDate: Mon, 01 Jan 2024 12:00:00 +0000\nMessage-ID: <" + id + ">\n\nbody\n"
		if err := os.WriteFile(filepath.Join(mail, "cur", name), []byte(msg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.run(ctx, nil, "new", "--quiet"); err != nil {
		t.Fatal(err)
	}
	got, err := a.MessageIDs(ctx, IDsQuery([]string{"id:notice@example.com"}))
	if err != nil || !slices.Equal(got, []string{"id:notice@example.com"}) {
		t.Fatalf("got %q %v", got, err)
	}
}

// AllFiles counts spam and trash; with first it gives one file a
// message, lined up with AllMessageIDs, and without it every copy.
func TestAllFiles(t *testing.T) {
	a := setup(t)
	ctx := context.Background()
	cfg, err := os.ReadFile(a.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	mail := strings.TrimPrefix(strings.Split(string(cfg), "\n")[1], "path=")
	if err := os.WriteFile(filepath.Join(mail, "cur", "1-copy:2,"), []byte(fixture["1:2,"]), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.run(ctx, nil, "new", "--quiet"); err != nil {
		t.Fatal(err)
	}
	if err := a.Tag(ctx, []string{"+spam"}, []string{"a1@example.com"}); err != nil {
		t.Fatal(err)
	}
	ids, err := a.AllMessageIDs(ctx, "*")
	if err != nil {
		t.Fatal(err)
	}
	first, err := a.AllFiles(ctx, "*", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != len(ids) || !slices.Contains(ids, "a1@example.com") {
		t.Fatalf("%d first files for %d messages", len(first), len(ids))
	}
	for i, id := range ids {
		files, err := a.AllFiles(ctx, IDsQuery([]string{id}), false)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(files, first[i]) {
			t.Errorf("%s: first file %q not among %q", id, first[i], files)
		}
		want := 1
		if id == "a1@example.com" {
			want = 2
		}
		if len(files) != want {
			t.Errorf("%s: %d files, want %d", id, len(files), want)
		}
	}
}

func TestIsLockErr(t *testing.T) {
	for _, s := range []string{
		"A Xapian exception occurred opening database: Unable to get write lock on /x/.notmuch/xapian: already locked",
		"Unable to acquire database write lock",
	} {
		if !isLockErr(s) {
			t.Error(s)
		}
	}
	if isLockErr("Syntax error in query") {
		t.Error("false positive")
	}
}

// A message whose Date notmuch can't parse is indexed at timestamp 0; it
// must not become the oldest date.
func TestOldestSkipsUndated(t *testing.T) {
	a := setup(t)
	ctx := context.Background()
	want, err := a.Oldest(ctx)
	if err != nil || want.IsZero() {
		t.Fatalf("Oldest = %v, %v", want, err)
	}
	cfg, err := os.ReadFile(a.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	mail := strings.TrimPrefix(strings.SplitN(string(cfg), "\n", 3)[1], "path=")
	undated := "From: Spam <spam@example.com>\nSubject: no date\nMessage-ID: <undated@example.com>\n\nbody\n"
	if err := os.WriteFile(filepath.Join(mail, "cur", "9:2,"), []byte(undated), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.run(ctx, nil, "new", "--quiet"); err != nil {
		t.Fatal(err)
	}
	if n, _ := a.Count(ctx, "date:@0..@0", false); n != 1 {
		t.Fatalf("the undated message isn't indexed at timestamp 0 (%d at @0)", n)
	}
	if got, err := a.Oldest(ctx); err != nil || !got.Equal(want) {
		t.Fatalf("Oldest = %v, %v; want %v", got, err, want)
	}
}

// OldestMatch is the oldest message the query matches, skips an undated
// one, and says nothing for no match.
func TestOldestMatch(t *testing.T) {
	a := setup(t)
	ctx := context.Background()
	if got, err := a.OldestMatch(ctx, "tag:spam"); err != nil || !got.IsZero() {
		t.Fatalf("OldestMatch(no spam) = %v, %v", got, err)
	}
	all, err := a.Oldest(ctx)
	if err != nil || all.IsZero() {
		t.Fatalf("Oldest = %v, %v", all, err)
	}
	if got, err := a.OldestMatch(ctx, "*"); err != nil || !got.Equal(all) {
		t.Fatalf("OldestMatch(*) = %v, %v; want %v", got, err, all)
	}
	if err := a.Tag(ctx, []string{"+late"}, []string{"a1@example.com"}); err != nil {
		t.Fatal(err)
	}
	got, err := a.OldestMatch(ctx, "tag:late")
	if want := time.Date(2024, 1, 1, 10, 0, 0, 0, time.UTC); err != nil || !got.Equal(want) {
		t.Fatalf("OldestMatch(tag:late) = %v, %v; want %v", got, err, want)
	}
	cfg, err := os.ReadFile(a.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	mail := strings.TrimPrefix(strings.SplitN(string(cfg), "\n", 3)[1], "path=")
	undated := "From: Spam <spam@example.com>\nSubject: no date\nMessage-ID: <undated@example.com>\n\nbody\n"
	if err := os.WriteFile(filepath.Join(mail, "cur", "9:2,"), []byte(undated), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.run(ctx, nil, "new", "--quiet"); err != nil {
		t.Fatal(err)
	}
	if got, err := a.OldestMatch(ctx, "*"); err != nil || !got.Equal(all) {
		t.Fatalf("OldestMatch(*) with an undated message = %v, %v; want %v", got, err, all)
	}
	if _, err := a.OldestMatch(ctx, "date:notadate"); err == nil {
		t.Error("a bad query isn't an error")
	}
}

// A group's Where is judged as its line runs: a line sees the lines before
// it, and a message that doesn't match is left alone.
func TestTagGroupsWhere(t *testing.T) {
	a := setup(t)
	ctx := context.Background()
	err := a.TagGroups(ctx, []TagGroup{
		{Changes: []string{"+x"}, IDs: []string{"a1@example.com"}},
		{Changes: []string{"+y"}, IDs: []string{"a1@example.com", weirdID}, Where: "tag:x"},
		{Changes: []string{"+z"}, IDs: []string{weirdID}, Where: "tag:inbox and not tag:x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.MessageTags(ctx, IDsQuery([]string{"a1@example.com", weirdID}))
	if err != nil {
		t.Fatal(err)
	}
	if a1, w := got["a1@example.com"], got[weirdID]; !slices.Contains(a1, "y") || slices.Contains(w, "y") || !slices.Contains(w, "z") {
		t.Fatalf("tags %v", got)
	}
}

// MessageTags counts Spam and Trash, and reads while another process holds
// the write lock (a gmi pull): it never waits on it.
func TestMessageTags(t *testing.T) {
	a := setup(t)
	ctx := context.Background()
	if err := a.Tag(ctx, []string{"+trash"}, []string{weirdID}); err != nil {
		t.Fatal(err)
	}
	release := holdLock(t, a)
	defer release()
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	got, err := a.MessageTags(c, IDsQuery([]string{weirdID, "a1@example.com", "nobody@example.com"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !slices.Contains(got[weirdID], "trash") || !slices.Contains(got["a1@example.com"], "inbox") {
		t.Fatalf("tags %v", got)
	}
}

// deadlineOnCue is a context whose deadline passes when done is closed.
type deadlineOnCue struct {
	context.Context
	done chan struct{}
}

func (c deadlineOnCue) Deadline() (time.Time, bool) { return time.Now().Add(time.Hour), true }
func (c deadlineOnCue) Done() <-chan struct{}       { return c.done }
func (c deadlineOnCue) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// A tag write killed on its deadline commits nothing, even under an
// inherited XAPIAN_FLUSH_THRESHOLD that would have Xapian commit every
// 100 changes: the write sets its own. The wrapper hands notmuch the
// first 300 lines and holds its stdin open, and the deadline comes once
// notmuch is past those lines, so that its SIGKILL lands mid-batch and
// after every commit they would have made. notmuch being past them shows
// in the blank lines that follow, which it skips: twice what the FIFO
// holds, so the last is written only once notmuch has read on.
func TestTagKilledCommitsNothing(t *testing.T) {
	a := setup(t)
	dir := t.TempDir()
	mail := filepath.Join(filepath.Dir(a.ConfigPath), "mail", "cur")
	var ids []string
	for i := range 400 {
		id := fmt.Sprintf("bulk%d@example.com", i)
		ids = append(ids, id)
		msg := fmt.Sprintf("From: b@example.com\nTo: me@example.com\nSubject: bulk %d\nDate: Mon, 01 Jan 2024 10:00:00 +0000\nMessage-ID: <%s>\n\nb\n", i, id)
		if err := os.WriteFile(filepath.Join(mail, fmt.Sprintf("bulk%d:2,", i)), []byte(msg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.run(context.Background(), nil, "new", "--quiet"); err != nil {
		t.Fatal(err)
	}
	real, err := exec.LookPath("notmuch")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "notmuch")
	feeding, past := filepath.Join(dir, "feeding"), filepath.Join(dir, "past")
	if err := os.WriteFile(feeding, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Both ends are opened here, by way of a read-write open, so that
	// neither open waits for the other; and the feeder has no reading end
	// of its own, so that its write ends with notmuch, however little of it
	// the FIFO takes.
	body := `#!/bin/sh
fifo=` + dir + `/fifo
rm -f "$fifo"; mkfifo "$fifo"
exec 3<&0 4<>"$fifo" 5<"$fifo" 6>"$fifo" 4<&-
( head -n 300; exec </dev/null; head -c 131072 /dev/zero | tr '\0' '\n' && : >` + teststand.Quote(past) + `; ` + teststand.While(feeding) + ` ) <&3 >&6 2>/dev/null 3<&- 5<&- 6>&- &
exec "` + real + `" "$@" <&5 3<&- 5<&- 6>&-
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(feeding) })
	t.Setenv("XAPIAN_FLUSH_THRESHOLD", "100")
	slow := a
	slow.Binary = script
	ctx := deadlineOnCue{context.Background(), make(chan struct{})}
	tagged := make(chan error, 1)
	go func() { tagged <- slow.Tag(ctx, []string{"+killed"}, ids) }()
	for guard := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(past); err == nil {
			break
		}
		if len(tagged) > 0 || time.Now().After(guard) {
			close(ctx.done)
			t.Fatalf("notmuch never got past the lines it was given (%v)", <-tagged)
		}
	}
	close(ctx.done)
	if err := <-tagged; !errors.Is(err, ErrLocked) {
		t.Fatalf("want the deadline's ErrLocked, got %v", err)
	}
	if n, err := a.Count(context.Background(), "tag:killed", false); err != nil || n != 0 {
		t.Fatalf("a killed write committed %d messages (%v)", n, err)
	}
}

// Texts reads exactly the messages named, a trashed one and one with an
// awkward id included, never the rest of their threads, with each plain
// part's text and no HTML part's content; none named, no run.
func TestTexts(t *testing.T) {
	a := setup(t)
	ctx := context.Background()
	if err := a.Tag(ctx, []string{"+trash"}, []string{weirdID}); err != nil {
		t.Fatal(err)
	}
	msgs, err := a.Texts(ctx, []string{weirdID, "a2@example.com", "nobody@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*Message{}
	for i := range msgs {
		got[msgs[i].ID] = &msgs[i]
	}
	if len(got) != 2 || got[weirdID] == nil || got["a2@example.com"] == nil {
		t.Fatalf("%d messages", len(msgs))
	}
	if p := PlainPart(got[weirdID].Body); p == nil || p.Content != "café" {
		t.Errorf("plain part %+v", p)
	}
	if p := PlainPart(got["a2@example.com"].Body); p == nil || p.Content != "Reply body.\n" {
		t.Errorf("plain part %+v", p)
	}
	Walk(got[weirdID].Body, func(p *Part) bool {
		if strings.EqualFold(p.ContentType, "text/html") && p.Content != "" {
			t.Errorf("HTML content read: %q", p.Content)
		}
		return true
	})
	a.Binary = "/nonexistent/notmuch"
	if msgs, err := a.Texts(ctx, nil); msgs != nil || err != nil {
		t.Fatalf("none named: %v %v", msgs, err)
	}
}

// Texts reads at most TextsMax of output: a text attachment comes out of
// notmuch show too, and past the bound the batch fails whole, the run
// stopped rather than read to its end. Under it, the same batch reads.
func TestTextsBounded(t *testing.T) {
	if TextsMax != 8<<20 {
		t.Fatalf("TextsMax %d", TextsMax)
	}
	a := setup(t)
	ctx := context.Background()
	line := strings.Repeat("a", 299) + "\n"
	big := "From: Alice <alice@example.com>\nTo: me@example.com\nSubject: Big\nDate: Wed, 02 Dec 2026 09:00:00 +0000\nMessage-ID: <big@example.com>\n" +
		"MIME-Version: 1.0\nContent-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain\n\nThe note.\n--b\n" +
		"Content-Type: text/plain; name=log.txt\nContent-Disposition: attachment; filename=log.txt\n\n" +
		strings.Repeat(line, TextsMax/len(line)+1) + "--b--\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(a.ConfigPath), "mail", "cur", "big:2,"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.run(ctx, nil, "new", "--quiet"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	msgs, err := a.Texts(ctx, []string{"big@example.com", "a2@example.com"})
	if !errors.Is(err, ErrOutputBound) || msgs != nil {
		t.Fatalf("past the bound: %d messages, %v", len(msgs), err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the bounded run took %v", d)
	}
	if msgs, err := a.Texts(ctx, []string{"a2@example.com"}); err != nil || len(msgs) != 1 {
		t.Fatalf("under the bound: %d messages, %v", len(msgs), err)
	}
	// The bound is on the bytes read, whatever the batch.
	one, err := a.texts(ctx, []string{"a2@example.com"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := a.run(ctx, nil, "show", "--format=json", "--entire-thread=false", "--exclude=false", "--", IDsQuery([]string{"a2@example.com"}))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.texts(ctx, []string{"a2@example.com"}, len(raw)); err != nil || len(got) != len(one) {
		t.Errorf("at the bound: %d messages, %v", len(got), err)
	}
	if _, err := a.texts(ctx, []string{"a2@example.com"}, len(raw)-1); !errors.Is(err, ErrOutputBound) {
		t.Errorf("a byte under: %v", err)
	}
}
