package web

import (
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// previewPhone is the stand-in guard TestPhonePreview serves behind: every
// request is the paired phone, at a name that resolves nowhere but in the
// browser it's mapped for.
type previewPhone struct {
	*fakePhone
	host   string
	notify *previewNotify
}

func (p previewPhone) Host() string { return p.host }

// previewNotify answers the page's notification calls for screenshots:
// off until a subscription is posted, then the state its endpoint's last
// path segment names (waiting or on: a shot's init script stands in for
// the browser's registration and subscription, which headless Chromium
// can't make); "daily" is refused as past the day's new subscriptions.
type previewNotify struct {
	mu    sync.Mutex
	state string
}

func (p previewPhone) view(id PhoneID) NotifyView {
	p.notify.mu.Lock()
	defer p.notify.mu.Unlock()
	st := p.notify.state
	if st == "" {
		st = NotifyOff
	}
	v := NotifyView{State: st, Name: id.Name, Key: "B" + strings.Repeat("A", 86), Active: st == NotifyOn}
	if st == NotifyWaiting {
		v.Sent = "sent"
	}
	return v
}

func (p previewPhone) NotifyState(id PhoneID) NotifyView { return p.view(id) }

func (p previewPhone) Subscribe(id PhoneID, s NotifySub) (NotifyView, error) {
	p.notify.mu.Lock()
	switch s.Endpoint[strings.LastIndexByte(s.Endpoint, '/')+1:] {
	case NotifyWaiting:
		p.notify.state = NotifyWaiting
	case NotifyOn:
		p.notify.state = NotifyOn
	case "daily":
		p.notify.mu.Unlock()
		v := p.view(id)
		v.Wait = 5*3600 + 1200
		return v, ErrNotifyWait
	}
	p.notify.mu.Unlock()
	return p.view(id), nil
}

func (p previewPhone) Unsubscribe(id PhoneID) (NotifyView, error) {
	p.notify.mu.Lock()
	p.notify.state = NotifyOff
	p.notify.mu.Unlock()
	return p.view(id), nil
}

// TestPhonePreview serves the phone's pages on fixture mail for a browser
// to look at (scripts/phoneshot, docs/phone.md "As built: step 3c"), only
// with PNEU_PHONE_PREVIEW set to a directory: the phone listener's handler
// behind a stand-in guard, over TLS on a loopback port of its own, never
// the real listener's. It writes the origin to <dir>/origin and serves
// until <dir>/stop exists, or ten minutes. The cookie is phoneToken.
func TestPhonePreview(t *testing.T) {
	dir := os.Getenv("PNEU_PHONE_PREVIEW")
	if dir == "" {
		t.Skip("PNEU_PHONE_PREVIEW not set")
	}
	serial(t) // a real browser is on the other end
	s, _ := whyFixture(t)
	// The status the server writes at its start, so a page's counts (Later's
	// in the tube and the capsule) are the fixture's.
	s.writeStatus(filepath.Join(t.TempDir(), "status.json"), true)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host := "pneu-preview.test:" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	// A reset mark, as a pairing has: the shell's check-in answers with it.
	guard := pairedPhone()
	guard.id.Reset = "a1b2c3d4e5f60718.0"
	srv := httptest.NewUnstartedServer(s.PhoneHandler(previewPhone{guard, host, &previewNotify{}}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	if err := os.WriteFile(filepath.Join(dir, "origin"), []byte("https://"+host), 0o600); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Minute); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "stop")); err == nil {
			return
		}
	}
}
