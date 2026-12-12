package web

import (
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// previewPhone is the stand-in guard TestPhonePreview serves behind: every
// request is the paired phone, at a name that resolves nowhere but in the
// browser it's mapped for.
type previewPhone struct {
	*fakePhone
	host string
}

func (p previewPhone) Host() string { return p.host }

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
	s, _ := attnFixture(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host := "pneu-preview.test:" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	srv := httptest.NewUnstartedServer(s.PhoneHandler(previewPhone{pairedPhone(), host}))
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
