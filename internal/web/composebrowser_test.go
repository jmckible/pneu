package web

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmail"
)

// TestComposeBrowser drives the compose page in headless Chromium, through
// TestShellWorkerBrowser's driver: what compose.js does with the page, the
// browser's storage and its history, which its pure half can't show. The
// server is the desk's, on the fixture mail and a loopback port of its own;
// its syncer sends nothing.
func TestComposeBrowser(t *testing.T) {
	bin, err := exec.LookPath(cmp.Or(os.Getenv("CHROMIUM"), "chromium"))
	if err != nil {
		t.Skip("chromium not installed")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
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
	// reach the page. stall: uploads never arrive; aborted counts those the
	// page gave up.
	var loseAnswer, stall atomic.Bool
	var aborted atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stall.Load() && r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/outbox/") && !strings.HasSuffix(r.URL.Path, "/discard") {
			io.Copy(io.Discard, r.Body) // unread, it would hide the page's going
			<-r.Context().Done()
			aborted.Add(1)
			return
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
		p.js(`window.kept = true`)
		p.follow("/compose?account=personal&again=1") // the same URL would replace the entry
		stall.Store(false)
		for i := 0; aborted.Load() == 0 && i < 100; i++ {
			time.Sleep(50 * time.Millisecond)
		}
		if aborted.Load() != 1 {
			t.Error("the upload outlived its page")
		}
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
		time.Sleep(200 * time.Millisecond) // long enough to have left
		p.want(`location.pathname`, "/compose")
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
		for i := 0; fx.sync.sends() == before && i < 100; i++ {
			time.Sleep(50 * time.Millisecond)
		}
		p.open("/compose?account=personal")
		p.wait(`chips()`, `plan.txt|8 B|no longer here`)
		p.send()
		p.wait(`location.pathname`, "/")
		p.wait(`localStorage.getItem('pneu:draft:compose:personal')`, "null")
		if got := fx.sync.sends() - before; got != 1 {
			t.Errorf("sent %d times", got)
		}
	})

	check("a file the browser's storage won't keep", func(t *testing.T) {
		p.js(`Storage.prototype.setItem = function () { throw new DOMException('full', 'QuotaExceededError'); }`)
		p.set("subject", "typed")
		time.Sleep(400 * time.Millisecond) // past a keystroke's save
		p.want(`document.body.textContent.includes('This draft isn’t saved')`, "false")
		p.attach("plan.txt", "the plan")
		p.wait(`document.body.textContent.includes('This draft isn’t saved')`, "true")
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
const composeJS = `((field, stored, chips) => %s)(
	(n) => document.querySelector('main.compose form').elements.namedItem(n),
	(k) => JSON.parse(localStorage.getItem('pneu:draft:' + k)) || {},
	() => [...document.querySelectorAll('ul.files li')].map((li) => ['name', 'size', 'state'].map((c) => li.querySelector('.' + c).textContent).join('|')).join(' '))`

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
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
		if got, err = p.eval(js); err == nil && got == want {
			return
		}
	}
	p.t.Fatalf("%s: %q (%v), want %q", js, got, err, want)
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
}

func (p *composeBrowser) arrived(path string) {
	p.t.Helper()
	p.wait(`!window.leaving && document.readyState + ' ' + location.pathname + location.search`, "complete "+path)
}

// follow leaves as the page's own links do, and waits for the next page.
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

// attach gives the picker a file, as choosing one does.
func (p *composeBrowser) attach(name, text string) {
	p.t.Helper()
	p.js(fmt.Sprintf(`const dt = new DataTransfer(), el = document.querySelector('input.picker'); dt.items.add(new File([%q], %q, { type: 'text/plain' })); el.files = dt.files; el.dispatchEvent(new Event('change'))`, text, name))
}

func (p *composeBrowser) send() {
	p.t.Helper()
	p.js(`setTimeout(() => document.querySelector('main.compose button.send').click(), 0)`)
}
