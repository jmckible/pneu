package web

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/prefetch"
	"github.com/jmckible/pneu/internal/testmail"
)

const (
	arrivalID  = "arrival-1@shop.example"
	arrivalImg = "https://cdn.shop.example/hero.png"
	arrivalBg  = "https://cdn.shop.example/bg.png"
	arrivalPix = "https://cdn.shop.example/pixel.gif"
	arrivalA   = "https://shop.example/sale"
)

// deliver puts a message into the personal account's maildir, its file
// at t, and indexes it: mail that arrived after the proxy's start.
func deliver(t *testing.T, env testmail.Env, at time.Time) {
	t.Helper()
	a := env.Account(t, "personal")
	body := "From: Shop <news@shop.example>\r\nTo: robin@hale.example\r\nSubject: New arrivals\r\n" +
		"Date: Mon, 14 Dec 2026 09:00:00 +0000\r\nMessage-ID: <" + arrivalID + ">\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: text/html; charset=\"utf-8\"\r\n\r\n" +
		`<html><body><img src="` + arrivalImg + `" width="600" height="300">` +
		`<img src="` + arrivalPix + `" width="1" height="1">` +
		`<p style="background:url('` + arrivalBg + `')">New</p><a href="` + arrivalA + `">Sale</a></body></html>` + "\r\n"
	p := filepath.Join(a.Root, "gmail", "mail", "cur", "arrival1:2,")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	a.Notmuch(t, "new", "--quiet")
}

// runPrefetch runs the worker over the fixture's accounts with the
// server as its mail and kicks personal; it is stopped and joined at the
// test's end.
func runPrefetch(t *testing.T, fx imgFixture) {
	t.Helper()
	p := prefetch.New(fx.s, fx.store, []string{"personal", "work"})
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	p.Kick("personal")
}

// wait polls until ok, or fails the test.
func wait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("waited for %s", what)
}

// End to end: a message arrives after the proxy's start, a pass prefetches
// it through the store with the server's mail, and /body then says
// scanned with its images mapped: the image and the background, never the
// declared pixel or the link.
func TestPrefetchArrival(t *testing.T) {
	t.Parallel()
	fx := newImgFixture(t)
	// The fixture's mail came before the start, the arrival after it.
	start := time.Now().Add(time.Hour)
	if err := fx.store.SetStart("personal", start); err != nil {
		t.Fatal(err)
	}
	deliver(t, fx.env, start.Add(time.Hour))
	if b := getBody(t, fx.s, "personal", arrivalID); b.State != "pending" || len(b.Images) != 0 {
		t.Fatalf("before the pass: %+v", b)
	}
	runPrefetch(t, fx)
	var b bodyFields
	wait(t, "scanned", func() bool { b = getBody(t, fx.s, "personal", arrivalID); return b.State == "scanned" })
	base := "/img/personal/" + b.Gen + "/"
	if len(b.Images) != 2 || b.Images[arrivalImg] == "" || b.Images[arrivalBg] == "" || len(b.Failed) != 0 {
		t.Errorf("/body: %+v", b)
	}
	for u, p := range b.Images {
		if len(p) <= len(base) || p[:len(base)] != base {
			t.Errorf("%s mapped to %s", u, p)
		}
		if w := do(fx.s, "GET", p, imageReq); w.Code != 200 || w.Body.String() != string(imgBytes(u)) {
			t.Errorf("GET %s: %d", p, w.Code)
		}
	}
	for u, n := range map[string]int{arrivalImg: 1, arrivalBg: 1, arrivalPix: 0, arrivalA: 0} {
		if c := fx.f.count(u); c != n {
			t.Errorf("%s fetched %d times", u, c)
		}
	}
	// Mail from before the start is legacy, and the pass claimed none of it.
	if b := getBody(t, fx.s, "personal", reader); b.State != "legacy" || fx.store.Seen("personal", reader) {
		t.Errorf("old mail: %+v, seen %v", b, fx.store.Seen("personal", reader))
	}
	wait(t, "the cursor", func() bool { return fx.store.Cursor("personal") != "" })
}

// A message held when it arrived that the reader takes out of trash
// through /tag before any pass saw it is claimed by the write, and a pass
// never fetches for it: pending, a click.
func TestUnheldByTagNeverFetched(t *testing.T) {
	t.Parallel()
	fx := newImgFixture(t)
	start := time.Now().Add(time.Hour)
	if err := fx.store.SetStart("personal", start); err != nil {
		t.Fatal(err)
	}
	deliver(t, fx.env, start.Add(time.Hour))
	r := tagOK(t, fx.s, form("account", "personal", "ids", esc(arrivalID), "action", "trash"))
	if fx.store.Seen("personal", arrivalID) {
		t.Fatal("claimed by a write that holds it")
	}
	tagOK(t, fx.s, form("action", "undo", "id", r.ID))
	if !fx.store.Seen("personal", arrivalID) {
		t.Fatal("the undo that took it out of trash didn't claim it")
	}
	runPrefetch(t, fx)
	wait(t, "the cursor", func() bool { return fx.store.Cursor("personal") != "" })
	if b := getBody(t, fx.s, "personal", arrivalID); b.State != "pending" || len(b.Images) != 0 {
		t.Errorf("/body: %+v", b)
	}
	if n := fx.f.count(arrivalImg) + fx.f.count(arrivalBg); n != 0 {
		t.Errorf("fetched %d times", n)
	}
}

// unholding: a group that takes mail out of spam or trash and into
// neither.
func TestUnholding(t *testing.T) {
	t.Parallel()
	op := tagOp{Account: "personal"}
	for _, tc := range []struct {
		changes []string
		claims  bool
	}{
		{[]string{"-trash", "+inbox"}, true},
		{[]string{"-spam"}, true},
		{[]string{"+trash", "-inbox", "-spam"}, false},
		{[]string{"+spam", "-inbox", "-trash"}, false},
		{[]string{"-spam", "+trash"}, false},
		{[]string{"-inbox"}, false},
	} {
		op.Groups = []notmuch.TagGroup{{Changes: tc.changes, IDs: []string{"x@y"}}}
		if got := len(op.unholding()) > 0; got != tc.claims {
			t.Errorf("%v: claims %v", tc.changes, got)
		}
	}
}
