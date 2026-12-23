package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmem"
)

// phoneLimit is the phone listener's read limit and its write limit
// (internal/phone's TestListenerLimits holds both at this).
const phoneLimit = 30 * time.Second

// memServer serves h over TLS on a network in memory, for a bubble, by
// HTTP/2 or not. limited gives it the phone listener's own limits, which on
// a bubble's clock nothing but a wait uses up: no handshake, however slow
// the machine, takes any of them.
func memServer(t *testing.T, h http.Handler, h2, limited bool) *httptest.Server {
	t.Helper()
	n := testmem.New()
	ln, err := n.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ts := &httptest.Server{Listener: ln, Config: &http.Server{Handler: h}, EnableHTTP2: h2}
	if limited {
		ts.Config.ReadHeaderTimeout, ts.Config.ReadTimeout, ts.Config.WriteTimeout = phoneLimit/3, phoneLimit, phoneLimit
	}
	ts.StartTLS()
	ts.Client().Transport.(*http.Transport).DialContext = n.Dial
	t.Cleanup(ts.Close)
	return ts
}

// lateBody is a request's body: its first half is there at once, the rest
// once after has passed since it was made.
type lateBody struct {
	first, rest *strings.Reader
	due         *time.Timer
	came        bool
	once        sync.Once
	closed      chan struct{}
}

func late(body string, after time.Duration) *lateBody {
	half := len(body) / 2
	return &lateBody{first: strings.NewReader(body[:half]), rest: strings.NewReader(body[half:]),
		due: time.NewTimer(after), closed: make(chan struct{})}
}

func (b *lateBody) Read(p []byte) (int, error) {
	if b.first.Len() > 0 {
		return b.first.Read(p)
	}
	if !b.came {
		select {
		case <-b.due.C:
			b.came = true
		case <-b.closed:
			return 0, io.ErrClosedPipe
		}
	}
	return b.rest.Read(p)
}

func (b *lateBody) Close() error {
	b.once.Do(func() { b.due.Stop(); close(b.closed) })
	return nil
}
