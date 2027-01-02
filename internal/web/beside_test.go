package web

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/testslot"
)

// TestReplyBesideBrowser drives a desk reply with its thread beside the
// draft (app.js "the thread beside a reply") in headless Chromium.
func TestReplyBesideBrowser(t *testing.T) {
	t.Parallel()
	bin := chromium(t)
	testslot.Browser(t, 1)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	env := testmail.Setup(t)
	s := serverAt(t, env.Accounts, ln.Addr().String())
	if err := s.Auth.StartLaunch(""); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32        // the mail written: none, whatever is typed in the thread
	var noThread, live atomic.Bool // live: the page has its event stream
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/events" && !live.Load():
			w.WriteHeader(http.StatusNoContent)
			return
		case r.URL.Path == "/tag":
			writes.Add(1)
		case noThread.Load() && strings.HasPrefix(r.URL.Path, "/t/"):
			http.Error(w, "notmuch failed", http.StatusInternalServerError)
			return
		}
		s.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	d, err := chromiumDriver(t, bin, s.Auth.Origin, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.close)
	p := &composeBrowser{t, d, s.Auth.Origin}
	screen := func(w, h int) {
		t.Helper()
		if _, err := d.do("screen", map[string]any{"width": w, "height": h, "desk": true}); err != nil {
			t.Fatal(err)
		}
	}
	const (
		// which side has the keys, by the footer, and which sides show
		side = `document.body.dataset.keys + ' ' + ['compose', 'thread'].filter((k) => document.querySelector('main.' + k)?.getClientRects().length).join('+')`
		held = `(document.activeElement.name || document.activeElement.className)`
		open = `[...document.querySelectorAll('article.message')].map((a) => a.classList.contains('collapsed') ? '-' : 'o').join('')`
	)
	reply := "/reply/personal/" + url.PathEscape(cabin3)
	screen(1600, 900)
	p.open("/open?nonce=" + s.Auth.nonce)

	t.Run("r keeps the thread as it stood", func(t *testing.T) {
		p.t = t
		p.open("/")
		p.open(p.js(`[...document.querySelectorAll('li.row')].find((r) => r.textContent.includes('Cabin weekend in October?')).dataset.url`))
		p.wait(`document.body.dataset.keys`, "thread")
		p.js(`document.querySelector('article.message header').click()`) // the first, opened too
		p.js(`const a = [...document.querySelectorAll('article.message')]; a[a.length - 1].querySelector('header').click(), a[a.length - 1].querySelector('header').click()`)
		stood := p.js(open)
		if !strings.HasPrefix(stood, "o") || !strings.HasSuffix(stood, "o") {
			t.Fatalf("open messages %q, want the first and the last", stood)
		}
		p.js(`window.leaving = true`)
		p.key("r", false, false)
		p.wait(`location.pathname.split('/')[1] + ' ' + `+side, "reply compose compose+thread")
		p.want(held, "body")
		p.want(open, stood)
		p.wait(`document.querySelector('article.answering .name').textContent.length > 0 && document.querySelector('main.thread .here').textContent.startsWith('replying to ')`, "true")
		// The draft stands left of the thread, a quoted line's width.
		p.want(`const c = document.querySelector('main.compose').getBoundingClientRect(), r = document.querySelector('main.thread').getBoundingClientRect(); c.right <= r.left && c.width > 600 && r.width > 500`, "true")
	})

	t.Run("and where it was scrolled", func(t *testing.T) {
		p.t = t
		const top = `String(Math.round([...document.querySelectorAll('article.message')].pop().getBoundingClientRect().top))`
		screen(1600, 500)
		defer screen(1600, 900)
		p.open("/")
		p.open(p.js(`[...document.querySelectorAll('li.row')].find((r) => r.textContent.includes('November offsite venue')).dataset.url`))
		p.wait(`document.body.dataset.keys`, "thread")
		p.js(`document.querySelector('main.thread').scrollTop = 137`)
		p.past(0)
		stood := p.js(top)
		p.key("r", false, false)
		p.wait(`location.pathname.split('/')[1] + ' ' + !!document.querySelector('article.answering')`, "reply true")
		p.wait(top, stood)
	})

	t.Run("new mail comes in, unread", func(t *testing.T) {
		p.t = t
		live.Store(true)
		defer live.Store(false)
		p.open(reply)
		p.wait(`document.querySelector('main.thread .here')?.textContent`, "replying to Priya Natarajan · 3 of 3")
		p.js(`field('body').focus()`)
		p.typed("hi")
		writes.Store(0)
		msg := "From: Sam <sam@ortega.example>\nTo: robin@hale.example\nSubject: Re: Cabin weekend in October?\nDate: Sun, 14 Jun 2026 10:00:00 +0000\n" +
			"Message-ID: <cabin4@ortega.example>\nIn-Reply-To: <" + cabin3 + ">\nReferences: <" + cabin3 + ">\n\nBooked it.\n"
		acct := env.Account(t, "personal")
		if err := os.WriteFile(filepath.Join(acct.Root, "gmail", "mail", "cur", "cabin4:2,"), []byte(msg), 0o644); err != nil {
			t.Fatal(err)
		}
		acct.Notmuch(t, "new", "--quiet")
		id, err := s.byName["personal"].ThreadOf(t.Context(), cabin3)
		if err != nil {
			t.Fatal(err)
		}
		s.viewChanged("", []ThreadRef{{Account: "personal", Thread: id}})
		p.wait(`document.querySelector('main.thread .here').textContent + ' ' + document.querySelectorAll('article.message').length`, "replying to Priya Natarajan · 3 of 4 4")
		p.typed("!")
		p.want(held+` + ' ' + field('body').value.startsWith('hi!\n')`, "body true")
		p.past(0)
		if n := writes.Load(); n != 0 {
			t.Errorf("%d writes: mail that came in beside a draft was marked read", n)
		}
	})

	t.Run("keys", func(t *testing.T) {
		p.t = t
		p.open("/")
		p.js(`localStorage.clear()`) // the draft above
		p.open(reply)
		p.wait(side, "compose compose+thread")
		writes.Store(0) // opening the thread above read it
		p.typed("hi")
		p.key(".", true, false)
		p.want(side, "beside compose+thread")
		// Nothing that writes or leaves, from the thread.
		for _, k := range []string{"a", "t", "#", "!", "s", "U", "r", "R", "c", "w", "z", "X", "m", "+", "/"} {
			p.key(k, false, false)
		}
		p.past(0)
		p.want(`window.went + ' ' + `+side+` + ' ' + document.querySelectorAll('dialog[open]').length`, "0 beside compose+thread 0")
		p.key("Escape", false, false)
		p.want(side+` + ' ' + `+held, "compose compose+thread body")
		p.want(`field('body').value.startsWith('hi\n')`, "true")
		// The field that had the focus has it again.
		p.js(`field('subject').focus()`)
		p.key(".", true, false)
		p.key(".", true, false)
		p.want(held, "subject")
		// A click in the thread, then Esc: the draft stays.
		p.js(`document.querySelector('main.thread').dispatchEvent(new MouseEvent('mousedown', { bubbles: true })); document.activeElement.blur()`)
		p.want(`document.body.dataset.keys`, "beside")
		p.key("Escape", false, false)
		p.want(held, "subject")
		p.past(autosave)
		p.want(`window.went + ' ' + field('body').value.startsWith('hi\n')`, "0 true")
		if n := writes.Load(); n != 0 {
			t.Errorf("%d writes from a thread that is only read", n)
		}
	})

	t.Run("in a mail frame", func(t *testing.T) {
		p.t = t
		p.open("/reply/personal/" + url.PathEscape(weekender))
		const frame = `document.querySelector('main.thread iframe.mail')`
		p.wait(`document.querySelector('main.thread .body[data-kind=html]')?.dataset.state`, "done")
		p.wait(frame+`.contentDocument.readyState + ' ' + !!`+frame+`.contentDocument.querySelector('a')`, "complete true")
		p.js(frame + `.focus()`)
		p.wait(`document.body.dataset.keys`, "beside")
		p.key(".", true, false)
		p.want(`window.went + ' ' + `+held, "0 body")
		p.js(frame + `.focus()`)
		p.wait(`document.body.dataset.keys`, "beside")
		p.key("Escape", false, false)
		p.want(`window.went + ' ' + `+held, "0 body")
		// A file dropped on it is attached, not opened in the page's place.
		plan := filepath.Join(t.TempDir(), "plan.txt")
		if err := os.WriteFile(plan, []byte("the plan"), 0o644); err != nil {
			t.Fatal(err)
		}
		p.dragDisk(frame, true, plan)
		p.wait(`chips()`, `plan.txt|8 B|`)
		p.want(`window.went`, "0")
		p.js(`document.querySelector('ul.files li button').click()`)
	})

	t.Run("tall: the draft rises under a thread that stays", func(t *testing.T) {
		p.t = t
		screen(1100, 1400)
		defer screen(1600, 900)
		const (
			panes = `['list', 'thread', 'compose'].map((k) => document.querySelector('main.' + k)).filter(Boolean).map((m) => m.getBoundingClientRect()).map((r) => Math.round(r.top) + '-' + Math.round(r.bottom)).join(' ')`
			still = `!document.documentElement.classList.contains('reply-hold') && !document.body.className.includes('beside-')`
			first = `String(Math.round(document.querySelector('article.message').getBoundingClientRect().top))`
		)
		p.open("/")
		p.open(p.js(`[...document.querySelectorAll('li.row')].find((r) => r.textContent.includes('November offsite venue')).dataset.url`))
		p.wait(`!!document.querySelector('main.list li.row') && document.body.className.includes('stack')`, "true")
		p.js(`[...document.querySelectorAll('article.message.collapsed > header')].forEach((h) => h.click())`) // tall enough to be covered
		for range 7 {
			p.key("n", false, false)
		}
		p.past(0)
		p.js(`document.querySelector('main.thread').scrollTop = 30`)
		p.past(0)
		before, stood, opened := p.js(panes), p.js(first), p.js(open)
		p.want(`document.querySelector('article.message.selected').getBoundingClientRect().bottom > innerHeight * 0.6`, "true")
		p.key("r", false, false)
		p.wait(`location.pathname.split('/')[1] + ' ' + !!document.querySelector('article.answering') + ' ' + !!document.querySelector('main.list li.row') + ' ' + (`+still+`)`, "reply true true true")
		p.want(`!!Pneu.tube.held`, "true") // the page left was there to rise over
		var l, lb, th, tb, c, cb, l2, lb2, th2, tb2 int
		if _, err := fmt.Sscanf(before, "%d-%d %d-%d", &l, &lb, &th, &tb); err != nil {
			t.Fatalf("%q: %v", before, err)
		}
		if _, err := fmt.Sscanf(p.js(panes), "%d-%d %d-%d %d-%d", &l2, &lb2, &th2, &tb2, &c, &cb); err != nil {
			t.Fatal(err)
		}
		if l2 != l || lb2 != lb || th2 != th || tb2 != c || cb != tb || c-th < 300 || cb-c < 300 {
			t.Errorf("list %d-%d, thread %d-%d, draft %d-%d; they were %s", l2, lb2, th2, tb2, c, cb, before)
		}
		p.wait(`document.querySelector('.answering').getBoundingClientRect().bottom <= document.querySelector('main.compose').getBoundingClientRect().top`, "true")
		p.want(held+` + ' ' + `+open, "body "+opened)
		p.want(`document.querySelector('button.sum').textContent + ' ' + field('to').getClientRects().length`, "to Kai cc Owen Pryce from robin@northwind.example edit 0")
		p.js(`document.querySelector('button.sum').click()`)
		p.want(held+` + ' ' + field('to').getClientRects().length`, "to 1")

		// Discarded, the thread is as it stood.
		p.js(`document.querySelector('button.discard').click()`)
		p.wait(`location.pathname.split('/')[1] + ' ' + !!document.querySelector('main.list li.row') + ' ' + (`+still+`)`, "t true true")
		p.want(`!!Pneu.tube.held`, "true")
		p.wait(panes, before)
		p.wait(first, stood)
		p.want(open, opened)
	})

	t.Run("narrow", func(t *testing.T) {
		p.t = t
		screen(900, 700)
		p.open(reply)
		p.want(side, "compose compose")
		p.want(`!!document.querySelector('main.thread')`, "false")
		p.key(".", true, false)
		p.wait(side, "beside thread")
		p.key("Escape", false, false)
		p.want(side+` + ' ' + `+held, "compose compose body")
		p.key(".", true, false)
		// Widened, both show and the thread keeps the keys; back, it shows.
		screen(1600, 900)
		p.wait(side, "beside compose+thread")
		screen(900, 700)
		p.wait(side, "beside thread")
		screen(1600, 900)
	})

	t.Run("no thread to show", func(t *testing.T) {
		p.t = t
		noThread.Store(true)
		defer noThread.Store(false)
		p.open(reply)
		p.wait(`document.querySelector('main.compose').hasAttribute('data-beside') + ' ' + `+side, "false compose compose")
		p.want(held, "body")
	})

	t.Run("a new message", func(t *testing.T) {
		p.t = t
		p.open("/compose?account=personal")
		p.want(`document.body.classList.contains('split') + ' ' + `+side, "false compose compose")
		p.js(`field('subject').focus()`)
		p.key(".", true, false)
		p.past(0)
		p.want(side+` + ' ' + `+held, "compose compose subject")
	})
}
