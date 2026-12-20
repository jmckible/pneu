package web

import (
	"cmp"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/testmail"
)

// TestTubeKeysBrowser presses 1 to 8 in headless Chromium, through
// TestComposeBrowser's driver and page, on the desk's pages from a real
// server: from a list, a thread and compose, each key goes where the tube
// says (docs/inbox.md, 6), and with attention off everywhere 2 and 3 do
// nothing while the rest still go.
func TestTubeKeysBrowser(t *testing.T) {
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
	attn := &switchedAttention{levelAttention: &levelAttention{on: map[string]bool{"personal": true}, levels: map[string]attention.Level{
		"appt-88421-invite@brightsmile.example": attention.Later,
	}}}
	s.Attention = attn
	if err := s.Auth.StartLaunch(""); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			// None: no hello reloads a page under a key, and the browser
			// allows the host six connections.
			w.WriteHeader(http.StatusNoContent)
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
	p.open("/open?nonce=" + s.Auth.nonce)

	views := map[string]string{"1": "/", "2": "/later", "3": "/noise", "4": "/starred", "5": "/sent", "6": "/all", "7": "/spam", "8": "/trash"}
	from := []string{"/all", "/t/personal/000000000000000f", "/compose?account=personal"}
	// at opens path with nothing focused that would take a digit as text.
	at := func(path string) {
		p.open(path)
		p.js(`document.activeElement && document.activeElement.blur(); window.here = true`)
	}
	for _, path := range from {
		for k := '1'; k <= '8'; k++ {
			key := string(k)
			at(path)
			p.want(`!!document.querySelector('#tube a[data-station="`+key+`"][href="`+views[key]+`"]')`, "true")
			p.key(key, false, false)
			p.wait(`!window.here && document.readyState + ' ' + location.pathname`, "complete "+views[key])
		}
	}

	attn.off.Store(true)
	for _, path := range from {
		for k := '1'; k <= '8'; k++ {
			key := string(k)
			at(path)
			if key == "2" || key == "3" {
				p.want(`!!document.querySelector('#tube a[data-station="`+key+`"]')`, "false")
				p.key(key, false, false)
				time.Sleep(300 * time.Millisecond) // long enough to have left
				p.want(`(!!window.here) + location.pathname + location.search`, "true"+path)
				continue
			}
			p.key(key, false, false)
			p.wait(`!window.here && document.readyState + ' ' + location.pathname`, "complete "+views[key])
		}
	}
}

// switchedAttention is levelAttention that off turns off everywhere, safe
// to flip while the server reads it.
type switchedAttention struct {
	*levelAttention
	off atomic.Bool
}

func (a *switchedAttention) On(account string) bool {
	return !a.off.Load() && a.levelAttention.On(account)
}

func (a *switchedAttention) Snapshot(account string) attention.Snapshot {
	if a.off.Load() {
		return attention.Snapshot{}
	}
	return a.levelAttention.Snapshot(account)
}
