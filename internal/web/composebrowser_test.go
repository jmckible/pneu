package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/testslot"
)

// TestComposeBrowser drives the compose page in headless Chromium, through
// TestShellWorkerBrowser's driver: what compose.js does with the page, the
// browser's storage and its history, which its pure half can't show. The
// server is the desk's, on the fixture mail and a loopback port of its own;
// its syncer sends nothing.
func TestComposeBrowser(t *testing.T) {
	t.Parallel()
	bin := chromium(t)
	testslot.Browser(t, 1)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := serverAt(t, testmail.Setup(t).Accounts, ln.Addr().String())
	fx := tagFixture{s: s, sync: &fakeSyncer{pushes: map[string]int{}}}
	s.Syncer = fx.sync
	if err := s.Auth.StartLaunch(""); err != nil {
		t.Fatal(err)
	}
	// loseAnswer: the next send reaches the server and its answer doesn't
	// reach the page. stall: uploads are never answered; stalled counts
	// those that have reached the server whole, aborted those the page gave up. slowBody: a reply's HTML original waits for holdBody, and
	// with longBody is 2,000 lines.
	var loseAnswer, stall, slowBody, longBody atomic.Bool
	holdBody := make(chan struct{})
	var answer atomic.Pointer[fileEntry] // what the next uploads are answered with, stored nowhere
	var stalled, aborted atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stall.Load() && r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/outbox/") && !strings.HasSuffix(r.URL.Path, "/discard") {
			// Unread, it would hide the page's going from the context; one
			// that breaks off is the page's going.
			if _, err := io.Copy(io.Discard, r.Body); err == nil {
				stalled.Add(1)
				<-r.Context().Done()
			}
			aborted.Add(1)
			return
		}
		if e := answer.Load(); e != nil && r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/outbox/") {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(e)
			return
		}
		if slowBody.Load() && strings.HasPrefix(r.URL.Path, "/body/") {
			select {
			case <-holdBody:
			case <-r.Context().Done():
				return
			}
			if longBody.Load() {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{"html": "<pre>" + strings.Repeat("a &amp; b\n", 1999) + "&lt;b&gt;line&lt;/b&gt; &amp; 1999 &amp;amp;</pre>"})
				return
			}
		}
		if r.URL.Path == "/events" {
			// None: a page in the back-forward cache holds its stream, and the
			// browser allows the host six connections.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path == "/send" && loseAnswer.CompareAndSwap(true, false) {
			s.ServeHTTP(httptest.NewRecorder(), r)
			w.WriteHeader(http.StatusNoContent) // the browser stays where it is
			return
		}
		s.ServeHTTP(cacheable{w}, r)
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

	var p *composeBrowser
	check := func(name string, f func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			p = &composeBrowser{t, d, s.Auth.Origin}
			p.open("/compose?account=personal")
			p.js(`localStorage.clear(); sessionStorage.clear()`)
			p.open("/compose?account=personal")
			f(t)
		})
	}
	p = &composeBrowser{t, d, s.Auth.Origin}
	p.open("/open?nonce=" + s.Auth.nonce)

	check("a file attached, then restored", func(t *testing.T) {
		p.set("subject", "Plans")
		p.attach("plan.txt", "the plan")
		p.wait(`chips()`, `plan.txt|8 B|`)
		id := p.js(`field('message_id').value`)
		p.wait(`stored('compose:personal').subject`, "Plans")
		p.open("/compose?account=personal")
		p.want(`field('subject').value`, "Plans")
		p.want(`chips()`, `plan.txt|8 B|`)
		p.want(`field('message_id').value`, id)
	})

	check("back on a page whose draft moved on", func(t *testing.T) {
		p.set("subject", "Old")
		p.wait(`stored('compose:personal').subject`, "Old")
		stall.Store(true)
		p.attach("half.txt", "half")
		p.want(`chips()`, "half.txt|4 B|0%")
		p.until("the upload at the server", func() bool { return stalled.Load() == 1 })
		p.js(`window.kept = true`)
		p.follow("/compose?account=personal&again=1") // the same URL would replace the entry
		stall.Store(false)
		p.until("the upload given up with its page", func() bool { return aborted.Load() == 1 })
		p.want(`chips()`, "half.txt|4 B|didn’t finish: attach it again")
		p.js(`document.querySelector('ul.files .remove').click()`)
		p.attach("new.txt", "new file")
		p.wait(`chips()`, `new.txt|8 B|`)
		p.set("subject", "New")
		p.set("cc", "sam@ortega.example")
		p.back()
		p.wait(`window.kept === true`, "true") // the first page itself, from the cache
		p.wait(`field('subject').value`, "New")
		p.want(`chips()`, `new.txt|8 B|`)
		p.want(`field('cc').value + !!field('cc').closest('[hidden]')`, "sam@ortega.examplefalse")
		p.want(`Object.keys(stored('compose:personal').files).length`, "1")

		// Discarded on the second page, the first is done.
		p.follow("/compose?account=personal&again=1")
		p.js(`localStorage.removeItem('pneu:draft:compose:personal'); sessionStorage.clear()`)
		p.back()
		p.wait(`location.pathname`, "/")
		p.wait(`localStorage.getItem('pneu:draft:compose:personal')`, "null")
	})

	check("back on an untouched page", func(t *testing.T) {
		p.js(`window.kept = true`)
		p.follow("/")
		p.back()
		p.wait(`window.kept === true && location.pathname`, "/compose")
		// Its only leaving is follow's, and it has done what it does on a
		// return.
		p.past(0)
		p.want(`window.went + location.pathname`, "1/compose")
	})

	check("From changed, and the send failed", func(t *testing.T) {
		p.open("/compose?account=work")
		p.set("subject", "Work's own")
		p.wait(`stored('compose:work').subject`, "Work's own")
		p.open("/compose?account=personal")
		p.set("to", "sam@ortega.example")
		p.set("subject", "From work after all")
		p.set("account", "work")
		setSend(fx, "Traceback", errors.New("exit 1"))
		defer setSend(fx, "", nil)
		p.send()
		p.wait(`(document.querySelector('main.compose .error') || {}).textContent`, "Not sent: exit 1")
		p.want(`stored('compose:work').subject`, "Work's own")
		p.want(`stored('compose:personal').subject + ', ' + stored('compose:personal').account`, "From work after all, work")
		p.open("/compose?account=personal")
		p.want(`field('subject').value + ', ' + field('account').value`, "From work after all, work")
	})

	check("a sent draft whose answer was lost and files are gone", func(t *testing.T) {
		before := fx.sync.sends()
		p.set("to", "sam@ortega.example")
		p.set("subject", "Once")
		p.attach("plan.txt", "the plan")
		p.wait(`chips()`, `plan.txt|8 B|`)
		loseAnswer.Store(true)
		p.send()
		p.wait(`stored('compose:personal').sent`, "true")
		p.until("the send", func() bool { return fx.sync.sends() > before })
		p.open("/compose?account=personal")
		p.wait(`chips()`, `plan.txt|8 B|no longer here`)
		p.send()
		p.wait(`location.pathname`, "/")
		p.wait(`localStorage.getItem('pneu:draft:compose:personal')`, "null")
		if got := fx.sync.sends() - before; got != 1 {
			t.Errorf("sent %d times", got)
		}
	})

	check("a draft submitted weeks ago", func(t *testing.T) {
		// At 28 days the server may still have its record, so it goes; the
		// time kept is still the first submit's. At 29.5, it doesn't.
		for _, c := range []struct {
			hours int
			goes  bool
		}{{28 * 24, true}, {29*24 + 12, false}} {
			at := time.Now().Add(-time.Duration(c.hours) * time.Hour).UnixMilli()
			p.open("/")
			p.js(fmt.Sprintf(`localStorage.setItem('pneu:draft:compose:personal', JSON.stringify({ to: 'sam@ortega.example', cc: '', bcc: '', subject: 'Weeks ago', body: '', at: 1, id: '<%032d@pneu.server>', idAt: %d, sent: true }))`, c.hours, at))
			p.open("/compose?account=personal")
			before := fx.sync.sends()
			loseAnswer.Store(c.goes)
			p.send()
			if !c.goes {
				p.wait(`(document.getElementById('status') || {}).textContent.startsWith('Not sent again: ')`, "true")
				p.want(`field('body').form.inert`, "false")
			}
			if c.goes {
				p.until("the send", func() bool { return fx.sync.sends() > before })
			}
			if got := fx.sync.sends() - before; (got == 1) != c.goes {
				t.Errorf("%d hours: sent %d times", c.hours, got)
			}
			p.want(`stored('compose:personal').idAt`, strconv.FormatInt(at, 10))
		}
	})

	check("a file the browser's storage won't keep", func(t *testing.T) {
		p.js(`Storage.prototype.setItem = function () { throw new DOMException('full', 'QuotaExceededError'); }`)
		p.set("subject", "typed")
		p.past(autosave)
		p.want(`document.body.textContent.includes('This draft isn’t saved')`, "false")
		p.attach("plan.txt", "the plan")
		p.wait(`document.body.textContent.includes('This draft isn’t saved')`, "true")
	})

	// ---- images in the text ----

	const body, value = `field('body')`, `field('body').value`
	caret := `field('body').value.slice(0, field('body').selectionStart) + '|' + document.activeElement.name`

	check("an image dropped on the body, undone and redone", func(t *testing.T) {
		p.js(body + `.focus()`)
		p.typed("hi")
		p.dragOver(body, gifFile("shot.gif"))
		p.want(`field('body').form.dataset.drop`, "text")
		p.drop(body, gifFile("shot.gif"))
		p.want(`field('body').form.dataset.drop`, "undefined")
		p.wait(`chips()`, "shot.gif|6 B|in the text")
		p.want(value, "hi\n[image: shot.gif]\n")
		p.want(caret, "hi\n[image: shot.gif]\n|body")
		p.want(`document.querySelector('ul.files img').draggable`, "false")
		p.wait(`stored('compose:personal').files[0].id.length + stored('compose:personal').body`, "64hi\n[image: shot.gif]\n")
		p.typed("yo")
		p.undo()
		p.want(value, "hi\n[image: shot.gif]\n")
		p.undo()
		p.want(value+` + chips()`, "hi")
		p.wait(`stored('compose:personal').files.length`, "0")
		p.undo()
		p.want(value, "")
		p.redo()
		p.want(value, "hi")
		p.redo()
		p.want(value+` + chips()`, "hi\n[image: shot.gif]\nshot.gif|6 B|in the text")

		// The chip's remove takes the markers alone, and an undo has them back.
		p.typed("[image: shot.gif]")
		p.js(`document.querySelector('ul.files .remove').click()`)
		p.want(value+` + chips()`, "hi\n")
		p.want(caret, "hi\n|body")
		p.undo()
		p.want(value+` + chips()`, "hi\n[image: shot.gif]\n[image: shot.gif]shot.gif|6 B|in the text")
		p.redo()
		p.want(value+` + chips()`, "hi\n")
	})

	check("each edit, undone and redone", func(t *testing.T) {
		const a, b = "[image: a.gif]", "[image: b.gif]"
		long := strings.Repeat("line\n", 30) + b + strings.Repeat("\nline", 30)
		steps := func(what, before, after string) {
			t.Helper()
			for i, step := range []struct {
				run  func()
				want string
			}{{func() {}, after}, {p.undo, before}, {p.redo, after}, {p.undo, before}, {p.redo, after}} {
				step.run()
				if got := p.js(value); got != step.want {
					t.Errorf("%s, step %d:\n%q, want\n%q", what, i, got, step.want)
					return
				}
			}
		}
		for _, mid := range []string{"KEEP THIS", "", long} {
			for _, c := range [][2]string{
				{a + "\n" + mid + "\n" + a + "\n", mid + "\n"},
				{a + "\n" + mid + "\n" + a, mid + "\n"},
				{a + "\n" + mid + "\n" + a + "\nend", mid + "\nend"},
				{"top\n" + a + "\n" + mid + "\n" + a + "\n\nend\n", "top\n" + mid + "\n\nend\n"},
				{"top\n" + a + "\n" + mid + "\n" + a, "top\n" + mid + "\n"},
				{a + "\n" + mid, mid},
				{mid + "\n" + a, mid + "\n"},
				{mid + "\n" + a + "\n", mid + "\n"},
				{mid + "\n" + a + "\n" + mid, mid + "\n" + mid},
			} {
				p.draft(c[0], "a.gif", "b.gif")
				p.js(`[...document.querySelectorAll('ul.files li')].find((li) => li.textContent.includes('a.gif')).querySelector('.remove').click()`)
				steps(fmt.Sprintf("a.gif out of %q", c[0]), c[0], c[1])
			}
		}
		many := make([]browserFile, 60)
		for i := range many {
			many[i] = gifFile(fmt.Sprintf("%d.gif", i))
		}
		for _, files := range [][]browserFile{{gifFile("c.gif")}, many} {
			var in []string
			for _, f := range files {
				in = append(in, "[image: "+f[0]+"]")
			}
			c := strings.Join(in, "\n")
			for _, at := range [][2]string{
				{"|", c + "\n"}, {"hi|", "hi\n" + c + "\n"}, {"hi\n|", "hi\n" + c + "\n"}, {"|hi", c + "\nhi"},
				{"one tw|o", "one tw\n" + c + "\no"}, {"one|\ntwo", "one\n" + c + "\ntwo"}, {"one\n|\ntwo\n", "one\n" + c + "\ntwo\n"},
				{"hi|\n> q", "hi\n" + c + "\n\n> q"}, {"> q|\n\n", "> q\n" + c + "\n\n"}, {"> q|", "> q\n" + c + "\n"},
				{a + "|\nhi", a + "\n" + c + "\nhi"}, {"hi|\n" + a, "hi\n" + c + "\n\n" + a}, {"hi\n|\n" + a + "\n", "hi\n" + c + "\n\n" + a + "\n"},
			} {
				before := strings.Replace(at[0], "|", "", 1)
				p.draft(before, "a.gif")
				p.js(fmt.Sprintf(`field('body').focus(); field('body').setSelectionRange(%d, %[1]d)`, strings.Index(at[0], "|")))
				p.drop(body, files...)
				p.wait(value+` !== `+strconv.Quote(before), "true")
				steps(fmt.Sprintf("%d images in %q", len(files), at[0]), before, at[1])
			}
		}

		// The caret above another marker has a line of its own to type on.
		p.draft("hi\n"+a, "a.gif")
		p.js(`field('body').focus(); field('body').setSelectionRange(2, 2)`)
		p.drop(body, gifFile("c.gif"))
		p.wait(`chips()`, "a.gif|6 B|in the text · no longer here: attach it again c.gif|6 B|in the text")
		p.typed("yo")
		p.want(value, "hi\n[image: c.gif]\nyo\n"+a)
	})

	check("drops: several, others, elsewhere, text", func(t *testing.T) {
		// The field with the focus keeps it, and its selection.
		p.set("to", "sam@ortega.example")
		p.js(`field('to').focus(); field('to').setSelectionRange(1, 3)`)
		p.drop(body, gifFile("a.gif"), browserFile{"plan.txt", "text/plain", "the plan"}, gifFile("a.gif"), browserFile{"fake.png", "image/png", "no image"})
		p.wait(`chips()`, "a.gif|6 B|in the text a-2.gif|6 B|in the text plan.txt|8 B| fake.png|8 B|")
		p.want(value, "[image: a.gif]\n[image: a-2.gif]\n")
		p.want(`document.activeElement.name + field('to').selectionStart + field('to').selectionEnd`, "to13")
		p.want(`stored('compose:personal').files.map((f) => f.inline)`, "true,true,false,false")

		// Elsewhere on the page an image is attached, under its own name.
		p.dragOver(`document.body`, gifFile("a.gif"))
		p.want(`field('body').form.dataset.drop`, "attach")
		p.js(`document.body.dispatchEvent(new DragEvent('dragleave', { bubbles: true }))`)
		p.want(`field('body').form.dataset.drop`, "undefined")
		p.drop(`document.body`, gifFile("a.gif"))
		p.wait(`chips()`, "a.gif|6 B|in the text a-2.gif|6 B|in the text plan.txt|8 B| fake.png|8 B| a.gif|6 B|")
		p.want(value, "[image: a.gif]\n[image: a-2.gif]\n")

		// Text is the browser's to drop.
		for _, event := range []string{"dragover", "drop"} {
			p.want(fmt.Sprintf(`const dt = new DataTransfer(); dt.setData('text/plain', 'x'); dt.setData('text/uri-list', 'http://evil.example/'); field('body').dispatchEvent(new DragEvent(%q, { bubbles: true, cancelable: true, dataTransfer: dt }))`, event), "true")
		}
		p.want(`document.querySelectorAll('ul.files li').length`, "5")

	})

	check("paste", func(t *testing.T) {
		p.js(body + `.focus()`)
		p.want(`paste({ 'text/plain': 'words' }, ['image.png', 'image/png', 'GIF89a'])`, "true") // the browser's to paste
		p.want(`chips()`, "")
		p.want(`paste({ 'text/html': '<img src=x>' }, ['image.png', 'image/png', 'GIF89a'])`, "false")
		p.wait(`chips()`, "image.png|6 B|in the text")
		p.want(value, "[image: image.png]\n")
		p.want(`paste({}, ['image.png', 'image/png', 'GIF87a'])`, "false")
		p.wait(value, "[image: image.png]\n[image: image-2.png]\n")
	})

	check("a marker gone mid-upload", func(t *testing.T) {
		stall.Store(true)
		defer stall.Store(false)
		reached, gaveUp := stalled.Load(), aborted.Load()
		p.set("to", "sam@ortega.example")
		p.js(body + `.focus()`)
		p.drop(body, gifFile("shot.gif"))
		p.wait(`chips().replace(/\d+%/, 'n%')`, "shot.gif|6 B|in the text · n%")
		// The chip says so before the upload has left the page, and one
		// given up first would never be the server's to see given up.
		p.until("the upload at the server", func() bool { return stalled.Load() > reached })
		p.js(`document.querySelector('ul.files .remove').click()`)
		p.want(value+` + chips()`, "")
		p.undo()
		p.want(`chips().replace(/\d+%/, 'n%')`, "shot.gif|6 B|in the text · n%")
		p.redo()
		stall.Store(false)
		// Nor does it hold up the next file.
		p.attach("plan.txt", "the plan")
		p.wait(`chips()`, "plan.txt|8 B|")
		p.undo()
		p.wait(`chips()`, "shot.gif|6 B|in the text plan.txt|8 B|") // uploaded again
		p.redo()
		p.want(`chips()`, "plan.txt|8 B|")
		p.until("the uploads given up", func() bool { return aborted.Load() > gaveUp })
		before := fx.sync.sends()
		p.js(`window.leaving = true`)
		p.send()
		p.arrived("/")
		if got := fx.sync.sends() - before; got != 1 {
			t.Fatalf("sent %d times", got)
		}
		if raw := string(fx.sync.sent[before].raw); strings.Contains(raw, "shot.gif") || !strings.Contains(raw, "plan.txt") {
			t.Errorf("sent\n%s", raw)
		}
	})

	check("back on a page with an image to undo to", func(t *testing.T) {
		p.js(body + `.focus()`)
		p.typed("hi")
		p.drop(body, gifFile("shot.gif"))
		p.wait(`chips()`, "shot.gif|6 B|in the text")
		p.js(`document.querySelector('ul.files .remove').click(); window.kept = true`)
		p.follow("/compose?account=personal&again=1")
		p.want(value, "hi\n")
		p.set("subject", "Moved on")
		p.back()
		p.wait(`window.kept === true && field('subject').value`, "Moved on")
		p.want(value+` + chips()`, "hi\n")
		// The body let go of the focus as the page went, and has it again,
		// the caret where it was.
		p.want(`document.activeElement.name + field('body').selectionStart`, "body3")
		// Chromium can still undo the removal, so the image is still there.
		p.undo()
		p.want(value+` + chips()`, "hi\n[image: shot.gif]\nshot.gif|6 B|in the text")
	})

	check("back on a page whose text moved on", func(t *testing.T) {
		p.js(body + `.focus()`)
		p.typed("hi")
		p.drop(body, gifFile("shot.gif"))
		p.wait(`chips()`, "shot.gif|6 B|in the text")
		p.js(`document.querySelector('ul.files .remove').click(); window.kept = true`)
		p.follow("/compose?account=personal&again=1")
		p.set("body", "[image: shot.gif]\nis what I typed") // text: this page has no such image
		p.want(`chips()`, "")
		p.back()
		p.wait(`window.kept === true && field('body').value`, "[image: shot.gif]\nis what I typed")
		p.want(`chips()`, "")
		p.set("subject", "Still text")
		p.wait(`stored('compose:personal').subject + stored('compose:personal').files.length`, "Still text0")
	})

	check("back on a page with the same text under another id", func(t *testing.T) {
		p.js(body + `.focus()`)
		p.typed("hi")
		p.drop(body, gifFile("shot.gif"))
		p.wait(`chips()`, "shot.gif|6 B|in the text")
		p.js(`document.querySelector('ul.files .remove').click(); window.kept = true`)
		p.follow("/compose?account=personal&again=1")
		// Discarded there, and typed again: another draft, another outbox.
		other := "<" + strings.Repeat("a", 32) + "@pneu.server>"
		p.js(`const d = stored('compose:personal'); d.id = ` + strconv.Quote(other) + `; localStorage.setItem('pneu:draft:compose:personal', JSON.stringify(d))`)
		p.back()
		p.wait(`window.kept === true && field('message_id').value`, other)
		p.js(body + `.focus()`)
		p.undo()
		p.want(value+` + chips()`, "hi\n[image: shot.gif]\n")
	})

	// hold keeps the first bytes of what is dropped from the page until
	// release, after which past waits for their reads.
	const hold = `window.held = []; window.reads = []; const read = Blob.prototype.arrayBuffer; Blob.prototype.arrayBuffer = function () { return new Promise((done) => held.push(() => { const r = read.call(this); reads.push(r); done(r) })) }`
	const release = `held.splice(0).forEach((go) => go())`

	check("a drop read after the page moved on", func(t *testing.T) {
		p.js(hold)
		p.js(body + `.focus()`)
		p.typed("one two")
		p.js(`field('body').setSelectionRange(3, 3)`)
		p.drop(body, gifFile("a.gif"))
		p.js(`field('body').setSelectionRange(0, 0)`)
		p.js(release)
		p.wait(value, "one\n[image: a.gif]\n two")
		// Typed since: the caret as it is.
		p.js(`field('body').setSelectionRange(0, 0)`)
		p.drop(body, gifFile("b.gif"))
		p.js(`field('body').setSelectionRange(99, 99)`)
		p.typed("!")
		p.js(release)
		p.wait(value, "one\n[image: a.gif]\n two!\n[image: b.gif]\n")

		// The page left and back, then given another page's draft.
		p.set("body", "hi")
		p.js(`window.kept = true`)
		p.drop(body, gifFile("left.gif"))
		p.follow("/")
		p.back()
		p.wait(`window.kept === true && field('body').value`, "hi")
		p.drop(body, gifFile("taken.gif"))
		p.js(`const d = stored('compose:personal'); d.subject = 'Elsewhere'; localStorage.setItem('pneu:draft:compose:personal', JSON.stringify(d)); dispatchEvent(new StorageEvent('storage', { key: 'pneu:draft:compose:personal' }))`)
		p.want(`field('subject').value`, "Elsewhere")
		p.want(`held.length`, "2")
		p.js(release)
		p.past(0)
		p.want(value+` + chips()`, "hi")
		p.js(`field('body').form.addEventListener('submit', (e) => e.preventDefault())`)
		p.send() // nothing is being read
		p.wait(`field('body').form.inert`, "true")

		// Discarded.
		p.open("/compose?account=personal")
		p.js(hold)
		p.drop(body, gifFile("gone.gif"))
		p.js(`history.back = () => {}; document.querySelector('main.compose button.discard').click()`)
		p.js(release)
		p.past(0)
		p.want(value+` + chips()`, "hi")
	})

	const openHelp = `document.activeElement.blur(); document.body.dispatchEvent(new KeyboardEvent('keydown', { key: '?', bubbles: true, cancelable: true }))`
	const modal, closeHelp = `!!document.querySelector('dialog:modal')`, `document.querySelector('dialog:modal').close()`

	check("under a dialog", func(t *testing.T) {
		p.js(hold)
		p.js(openHelp)
		p.want(modal, "true")
		for _, at := range []string{body, `document.body`, `document.querySelector('dialog:modal')`} {
			p.dragOver(at, gifFile("a.gif"))
			p.want(`field('body').form.dataset.drop`, "undefined")
			p.drop(at, gifFile("a.gif"))
		}
		p.want(`held.length`, "0") // nothing dropped is even read
		p.js(closeHelp)
		p.past(0)
		p.want(value+` + chips()`, "")

		// Opened while a drop was being read.
		p.js(body + `.focus()`)
		p.typed("hi")
		p.drop(body, gifFile("a.gif"))
		p.js(openHelp)
		p.js(release)
		p.past(0)
		p.want(value, "hi")
		p.js(closeHelp)
		p.wait(value, "hi\n[image: a.gif]\n")
		p.js(body + `.focus()`)
		p.undo()
		p.want(value, "hi")
		p.undo()
		p.want(value, "")
	})

	check("an image taken out, and storage that refuses", func(t *testing.T) {
		p.js(body + `.focus()`)
		p.typed("hi")
		p.drop(body, gifFile("shot.gif"))
		p.wait(`stored('compose:personal').files.map((f) => !!f.id)`, "true")
		p.js(`window.told = []; const flash = Pneu.flash; Pneu.flash = (text, kind) => (told.push(text), flash(text, kind)); Storage.prototype.setItem = function () { throw new DOMException('full', 'QuotaExceededError') }`)
		later := func(what, want string) {
			t.Helper()
			p.past(autosave)
			if got := p.js(`told.filter((text) => text.includes('This draft isn’t saved')).length + ' ' + told.length`); got != want {
				t.Fatalf("%s: told %s, want %s", what, got, want)
			}
		}
		p.typed("x")
		later("typing", "0 0")
		p.undo()
		p.js(`document.querySelector('ul.files .remove').click()`)
		p.want(`chips()`, "")
		later("the chip's remove", "1 1")
		p.typed("y")
		later("typing on", "1 1")
		p.undo()
		p.undo()
		p.want(`chips()`, "shot.gif|6 B|in the text")
		later("as it was stored", "1 1")
		p.redo()
		p.want(`chips()`, "")
		later("taken out again", "2 2")
	})

	check("an upload answered as another file", func(t *testing.T) {
		p.js(body + `.focus()`)
		for _, e := range []fileEntry{{Name: "other.gif", Type: "image/gif"}, {Name: "shot.gif", Type: "application/octet-stream"}} {
			e.ID, e.Size = strings.Repeat("a", 64), 6
			answer.Store(&e)
			p.drop(body, gifFile("shot.gif"))
			p.wait(`chips()`, "shot.gif|6 B|in the text · the server didn’t take it as this image")
			p.want(value, "[image: shot.gif]\n")
			p.send()
			p.wait(`(document.getElementById('status') || {}).textContent`, "Not sent: “shot.gif” didn’t upload. Retry or remove it.")
			answer.Store(nil)
			p.js(`document.querySelector('ul.files .retry').click()`)
			p.wait(`chips()`, "shot.gif|6 B|in the text")
			p.open("/")
			p.js(`localStorage.clear()`)
			p.open("/compose?account=personal")
		}
	})

	check("an image in the text, and the send failed", func(t *testing.T) {
		p.set("to", "sam@ortega.example")
		p.drop(body, gifFile("shot.gif"), gifFile("gone.gif"))
		p.wait(`chips()`, "shot.gif|6 B|in the text gone.gif|6 B|in the text")
		p.js(`document.querySelectorAll('ul.files .remove')[1].click()`)
		setSend(fx, "Traceback", errors.New("exit 1"))
		p.send()
		p.wait(`(document.querySelector('main.compose .error') || {}).textContent`, "Not sent: exit 1")
		setSend(fx, "", nil)
		p.wait(value+` + chips()`, "[image: shot.gif]\nshot.gif|6 B|in the text")
		p.want(`stored('compose:personal').files.map((f) => f.name + f.inline + !!f.id)`, "shot.giftruetrue")
		before := fx.sync.sends()
		p.js(`window.leaving = true`)
		p.send()
		p.arrived("/")
		if raw := string(fx.sync.sent[before].raw); strings.Count(raw, "Content-ID: ") != 1 || strings.Count(raw, `<img src="cid:`) != 1 {
			t.Errorf("sent\n%s", raw)
		}
	})

	check("an image in the text, restored and sent", func(t *testing.T) {
		p.set("to", "sam@ortega.example")
		p.drop(body, gifFile("Überblick €.gif"), gifFile("gone.gif"))
		p.wait(`chips()`, "Überblick €.gif|6 B|in the text gone.gif|6 B|in the text")
		p.js(`document.querySelectorAll('ul.files .remove')[1].click()`)
		p.wait(`stored('compose:personal').files.map((f) => f.name + !!f.id)`, "Überblick €.giftrue")
		p.open("/compose?account=personal")
		p.want(value+` + chips()`, "[image: Überblick €.gif]\nÜberblick €.gif|6 B|in the text")
		before := fx.sync.sends()
		p.js(`window.leaving = true`)
		p.send()
		p.arrived("/")
		raw := string(fx.sync.sent[before].raw)
		if strings.Count(raw, "Content-ID: ") != 1 || strings.Count(raw, `<img src="cid:`) != 1 || strings.Contains(raw, "gone.gif") {
			t.Errorf("sent\n%s", raw)
		}
	})

	check("files from the disk", func(t *testing.T) {
		// A real drag: a folder is one only here.
		dir := t.TempDir()
		folder, shot, plan := filepath.Join(dir, "stuff"), filepath.Join(dir, "shot.png"), filepath.Join(dir, "plan.txt")
		for _, err := range []error{os.Mkdir(folder, 0o700), os.WriteFile(shot, pngOf(t, 20), 0o600), os.WriteFile(plan, []byte("the plan"), 0o600)} {
			if err != nil {
				t.Fatal(err)
			}
		}
		p.dragDisk(body, false, shot)
		p.want(`field('body').form.dataset.drop`, "text")
		p.dragDisk(body, false, plan)
		p.want(`field('body').form.dataset.drop`, "attach")
		p.dragDisk(body, true, shot, folder, plan)
		p.wait(`chips().replace(/\d+ B/, 'n B')`, "shot.png|n B|in the text plan.txt|8 B|")
		p.want(`document.body.textContent.includes('“stuff” is a folder')`, "true")
		p.dragDisk(`field('subject')`, true, folder, shot)
		p.wait(`chips().replace(/\d+ B/g, 'n B')`, "shot.png|n B|in the text plan.txt|n B| shot.png|n B|")
	})

	check("a drop during a send", func(t *testing.T) {
		p.js(`field('body').form.addEventListener('submit', (e) => e.preventDefault())`)
		p.send()
		p.wait(`field('body').form.inert`, "true")
		p.dragOver(`document.body`, gifFile("a.gif"))
		p.want(`field('body').form.dataset.drop`, "undefined")
		p.drop(`document.body`, gifFile("a.gif")) // prevented, as each drop is
		p.want(`chips()`, "")
	})

	check("a reply's late quote", func(t *testing.T) {
		reply := "/reply/personal/" + url.PathEscape(weekender)
		late := func() {
			t.Helper()
			select {
			case holdBody <- struct{}{}:
			case <-time.After(patience):
				t.Fatal("the page never asked for the original")
			}
			p.wait(value+`.includes('\n> ')`, "true")
		}
		fresh := func() {
			t.Helper()
			p.open("/") // the page saves its draft as it goes
			p.js(`localStorage.clear()`)
			p.open(reply)
		}
		slowBody.Store(true)
		for _, long := range []bool{false, true} {
			longBody.Store(long)
			fresh()
			p.want(`document.activeElement.name`, "body")
			p.typed("hi")
			p.drop(body, gifFile("shot.gif"))
			p.wait(`chips()`, "shot.gif|6 B|in the text")
			p.typed("yo")
			was := p.js(value)
			p.js(`field('body').setSelectionRange(1, 2)`)
			p.js(`field('to').focus(); field('to').setSelectionRange(1, 3)`)
			late()
			p.want(`document.activeElement.name + field('to').selectionStart + field('to').selectionEnd + ' ' + field('body').selectionStart + field('body').selectionEnd`, "to13 12")
			if long {
				p.want(value+`.split('\n> <b>line</b> & 1999 &amp;').length`, "2")
			}
			p.js(body + `.focus()`)
			with := p.js(value)
			if !strings.HasPrefix(with, was) {
				t.Fatalf("the quote moved what was there:\n%s", with)
			}
			p.undo()
			p.want(value, was)
			p.undo() // the yo
			p.undo()
			p.want(value+`.startsWith('hi\n\nOn ') + chips()`, "true")
			p.redo()
			p.redo()
			p.redo()
			p.want(value, with)
		}

		// Under a dialog it waits, for an edit it can undo.
		for _, long := range []bool{false, true} {
			longBody.Store(long)
			fresh()
			p.typed("hi")
			was := p.js(value)
			p.js(openHelp)
			select {
			case holdBody <- struct{}{}:
			case <-time.After(patience):
				t.Fatal("the page never asked for the original")
			}
			p.wait(`performance.getEntriesByType('resource').some((e) => e.name.includes('/body/') && e.responseEnd > 0)`, "true")
			p.past(0)
			p.want(value, was)
			p.js(closeHelp)
			p.wait(value+`.includes('\n> ')`, "true")
			with := p.js(value)
			p.js(body + `.focus()`)
			p.undo()
			p.want(value, was)
			p.undo()
			p.want(value+`.startsWith('\n\nOn ')`, "true")
			p.redo()
			p.redo()
			p.want(value, with)
		}

		// Nor does it close the addresses being picked from.
		fresh()
		p.typed("hi")
		p.js(`field('to').focus(); field('to').value = ''`)
		p.typed("sam")
		p.wait(`!!document.querySelector('ul.suggest:not([hidden]) li')`, "true")
		late()
		p.want(`!!document.querySelector('ul.suggest:not([hidden]) li')`, "true")
		p.typed("x")
		p.want(`field('to').value`, "samx")

		// Nothing typed: no draft, and the caret still at the top.
		longBody.Store(false)
		fresh()
		late()
		slowBody.Store(false)
		p.want(`document.activeElement.name + field('body').selectionStart`, "body0")
		p.past(autosave)
		p.want(`localStorage.length`, "0")
	})
}

// cacheable drops the server's no-store, which keeps a page out of this
// Chromium's back-forward cache: whether it does is the browser's choice
// (Chromium has shipped both), and a page that is kept is what's tested.
type cacheable struct{ http.ResponseWriter }

func (c cacheable) WriteHeader(status int) {
	c.Header().Del("Cache-Control")
	c.ResponseWriter.WriteHeader(status)
}

func (c cacheable) Unwrap() http.ResponseWriter { return c.ResponseWriter }
func (c cacheable) Flush()                      { http.NewResponseController(c.ResponseWriter).Flush() }

// composeBrowser is the page a check drives. Values are compared as the
// strings the page's String() makes of them.
type composeBrowser struct {
	t      *testing.T
	d      shellDriver
	origin string
}

// composeJS is what every expression has to hand.
const composeJS = `((field, stored, chips, paste) => %s)(
	(n) => document.querySelector('main.compose form').elements.namedItem(n),
	(k) => JSON.parse(localStorage.getItem('pneu:draft:' + k)) || {},
	() => [...document.querySelectorAll('ul.files li')].map((li) => ['name', 'size', 'state'].map((c) => li.querySelector('.' + c).textContent).join('|')).join(' '),
	(data, ...files) => {
		const dt = new DataTransfer();
		for (const k in data) dt.setData(k, data[k]);
		for (const [name, type, text] of files) dt.items.add(new File([text], name, { type }));
		return document.querySelector('main.compose textarea').dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: dt }));
	})`

func (p *composeBrowser) eval(js string) (string, error) {
	b, err := p.d.do("eval", map[string]any{"js": fmt.Sprintf(composeJS, "String("+js+")")})
	if err != nil {
		return "", err
	}
	var v string
	err = json.Unmarshal(b, &v)
	return v, err
}

// js runs one expression, or statements joined as one by a comma or an
// assignment.
func (p *composeBrowser) js(js string) string {
	p.t.Helper()
	v, err := p.eval("(() => { " + returning(js) + " })()")
	if err != nil {
		p.t.Fatalf("%s: %v", js, err)
	}
	return v
}

// returning makes the last of js's statements its value.
func returning(js string) string {
	i := strings.LastIndex(js, "; ") + 1
	return js[:i] + " return " + strings.TrimSpace(js[i:])
}

func (p *composeBrowser) want(js, want string) {
	p.t.Helper()
	if got := p.js(js); got != want {
		p.t.Fatalf("%s: %q, want %q", js, got, want)
	}
}

// wait is want once it holds, through the navigations on the way to it.
func (p *composeBrowser) wait(js, want string) {
	p.t.Helper()
	var got string
	var err error
	for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
		if got, err = p.eval(js); err == nil && got == want {
			return
		}
	}
	// A page that wasn't kept says why, which no wait on the page can.
	var why []string
	if b, err := p.d.do("notCached", nil); err == nil {
		json.Unmarshal(b, &why)
	}
	if len(why) > 0 {
		p.t.Fatalf("%s: %q (%v), want %q; not restored from the back-forward cache: %s", js, got, err, want, strings.Join(why, "; "))
	}
	p.t.Fatalf("%s: %q (%v), want %q", js, got, err, want)
}

// autosave is how long after an edit compose.js saves the draft (saveSoon).
const autosave = 300 * time.Millisecond

// past returns once the page is past whatever it was about to do, so that a
// check that nothing happened can look (shellPhone.past): what hold kept
// from it has been read, any timer it had due within d has fired, and two
// frames have been drawn, each with the tasks behind it.
func (p *composeBrowser) past(d time.Duration) {
	p.t.Helper()
	js := fmt.Sprintf(`(async () => {
	const task = (ms) => new Promise((r) => setTimeout(r, ms));
	await Promise.all(window.reads || []);
	await task(%d);
	for (let i = 0; i < 2; i++) { await new Promise((r) => requestAnimationFrame(r)); await task(0); }
})()`, d.Milliseconds())
	if _, err := p.d.do("eval", map[string]any{"js": js}); err != nil {
		p.t.Fatal(err)
	}
}

// until waits for what the server's side of a check says.
func (p *composeBrowser) until(what string, ok func() bool) {
	p.t.Helper()
	for end := time.Now().Add(patience); !ok(); time.Sleep(25 * time.Millisecond) {
		if time.Now().After(end) {
			p.t.Fatalf("never: %s", what)
		}
	}
}

func (p *composeBrowser) open(path string) {
	p.t.Helper()
	p.js(`window.leaving = true`)
	if _, err := p.d.do("navigate", map[string]any{"url": p.origin + path}); err != nil {
		p.t.Fatal(err)
	}
	// The load it answered may be the last page's, still on its way.
	if strings.HasPrefix(path, "/open?") {
		path = "/"
	}
	p.arrived(path)
	// went counts the times the page asks to leave, as it asks.
	p.js(`window.went = 0; navigation.addEventListener('navigate', () => { window.went++ })`)
}

func (p *composeBrowser) arrived(path string) {
	p.t.Helper()
	p.wait(`!window.leaving && document.readyState + ' ' + location.pathname + location.search`, "complete "+path)
}

// follow leaves as the page's own links do, and waits for the next page.
// It leaves at once, a field the check has just changed still to tell the
// browser at the next frame: what keeps the page in the back-forward cache
// is app.js letting go of the focus at pagehide, not the timing.
func (p *composeBrowser) follow(path string) {
	p.t.Helper()
	p.js(`window.leaving = true; setTimeout(() => { location.href = ` + strconv.Quote(path) + ` }, 0)`)
	p.arrived(path)
}

func (p *composeBrowser) back() {
	p.t.Helper()
	p.js(`setTimeout(() => history.back(), 0)`)
}

func (p *composeBrowser) set(field, value string) {
	p.t.Helper()
	p.js(fmt.Sprintf(`field(%q).value = %q; field(%[1]q).dispatchEvent(new Event('input', { bubbles: true }))`, field, value))
}

// draft opens the page on a stored draft: body, and the images its markers
// can name, whose bytes the server never had.
func (p *composeBrowser) draft(body string, images ...string) {
	p.t.Helper()
	d := map[string]any{"to": "", "cc": "", "bcc": "", "subject": "", "body": body, "at": 1}
	var files []fileEntry
	for _, name := range images {
		files = append(files, fileEntry{ID: strings.Repeat("a", 64), Name: name, Type: "image/gif", Size: 6, Inline: true})
	}
	d["files"] = files
	b, err := json.Marshal(d)
	if err != nil {
		p.t.Fatal(err)
	}
	p.open("/") // the page saves its draft as it goes
	p.js(`localStorage.setItem('pneu:draft:compose:personal', ` + strconv.Quote(string(b)) + `)`)
	p.open("/compose?account=personal")
	p.want(`field('body').value`, body)
}

// attach gives the picker a file, as choosing one does.
func (p *composeBrowser) attach(name, text string) {
	p.t.Helper()
	p.js(fmt.Sprintf(`const dt = new DataTransfer(), el = document.querySelector('input.picker'); dt.items.add(new File([%q], %q, { type: 'text/plain' })); el.files = dt.files; el.dispatchEvent(new Event('change'))`, text, name))
}

func (p *composeBrowser) send() {
	p.t.Helper()
	p.js(`setTimeout(() => document.querySelector('main.compose button.send').click(), 0)`)
}

// browserFile is a file as the page gets one: name, type, bytes.
type browserFile [3]string

func gifFile(name string) browserFile { return browserFile{name, "image/gif", "GIF89a"} }

// drag fires one drag event on target, with files, and says whether the
// page took it.
func (p *composeBrowser) drag(event, target string, files []browserFile) string {
	p.t.Helper()
	list, err := json.Marshal(files)
	if err != nil {
		p.t.Fatal(err)
	}
	return p.js(fmt.Sprintf(`const dt = new DataTransfer(); for (const [name, type, text] of %s) dt.items.add(new File([text], name, { type })); !%s.dispatchEvent(new DragEvent(%q, { bubbles: true, cancelable: true, dataTransfer: dt }))`, list, target, event))
}

// Each is taken whatever comes of it: one that isn't would be the
// browser's, which opens the file.
func (p *composeBrowser) dragOver(target string, files ...browserFile) {
	p.t.Helper()
	if p.drag("dragover", target, files) != "true" {
		p.t.Fatal("the page left a dragover to the browser")
	}
}

func (p *composeBrowser) drop(target string, files ...browserFile) {
	p.t.Helper()
	if p.drag("drop", target, files) != "true" {
		p.t.Fatal("the page left a drop to the browser")
	}
}

// dragDisk drags what is at paths over target's middle, and lets go there
// with drop.
func (p *composeBrowser) dragDisk(target string, drop bool, paths ...string) {
	p.t.Helper()
	var at struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(p.js(`const r = `+target+`.getBoundingClientRect(); JSON.stringify({ x: r.x + r.width / 2, y: r.y + r.height / 2 })`)), &at); err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.d.do("drag", map[string]any{"paths": paths, "x": at.X, "y": at.Y, "drop": drop}); err != nil {
		p.t.Fatal(err)
	}
}

func (p *composeBrowser) key(key string, ctrl, shift bool) {
	p.t.Helper()
	if _, err := p.d.do("key", map[string]any{"key": key, "ctrl": ctrl, "shift": shift}); err != nil {
		p.t.Fatal(err)
	}
}

func (p *composeBrowser) typed(s string) {
	p.t.Helper()
	for _, r := range s {
		p.key(string(r), false, false)
	}
}

func (p *composeBrowser) undo() { p.t.Helper(); p.key("z", true, false) }
func (p *composeBrowser) redo() { p.t.Helper(); p.key("z", true, true) }
