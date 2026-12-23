package webpush_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/webpush"
	"github.com/jmckible/pneu/internal/webpush/internal/testhook"
	"github.com/jmckible/pneu/internal/webpush/webpushtest"
)

func code(t *testing.T, err error, want webpush.Code) {
	t.Helper()
	if got := webpush.CodeOf(err); got != want {
		t.Fatalf("code %q, want %q", got, want)
	}
}

func TestSend(t *testing.T) { testmem.Bubble(t, testSend) }

func testSend(t *testing.T) {
	f := webpushtest.NewOn(t, testmem.New())
	c := f.NewClient(t, webpush.Options{})
	s := f.Subscribe(t)
	payload := []byte(`{"from":"Ada","subject":"Lunch?","path":"/t/work/0000000000001234","now":2}`)
	topic := f.Key.Topic("work", "0000000000001234")
	if err := c.Send(context.Background(), s.Subscription, webpush.Message{Payload: payload, Topic: topic}); err != nil {
		t.Fatalf("send: %v", err)
	}
	rs := f.Requests()
	if len(rs) != 1 {
		t.Fatalf("%d requests", len(rs))
	}
	r := rs[0]
	if r.Refused != "" || r.Status != 201 {
		t.Fatalf("the fake refused it: %s", r.Refused)
	}
	if r.Proto != "HTTP/2.0" {
		t.Fatalf("sent over %s, want HTTP/2 on the send's own connection", r.Proto)
	}
	letGo(t, f)
	at := time.Now()
	synctest.Wait()
	if n := f.OpenConns(); n != 0 || !time.Now().Equal(at) { // and the far side saw it go
		t.Fatalf("%d connections still open on the fake's side", n)
	}
	if !bytes.Equal(r.Plaintext, payload) {
		t.Fatal("payload didn't decrypt to what was sent")
	}
	if r.BodyLen != webpush.BodySize || r.Padding != webpush.Padded-len(payload)-1 || r.RS != 4096 {
		t.Fatalf("body %d, padding %d, rs %d", r.BodyLen, r.Padding, r.RS)
	}
	h := r.Header
	for k, want := range map[string]string{
		"Ttl": "3600", "Urgency": "high", "Topic": topic, "Content-Encoding": "aes128gcm",
		"Content-Type": "application/octet-stream", "User-Agent": "pneu",
	} {
		if got := h.Values(k); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
	for _, k := range []string{"Accept-Encoding", "Cookie", "Crypto-Key", "Encryption", "Proxy-Authorization", "Referer", "Origin"} {
		if h.Get(k) != "" {
			t.Errorf("sent %s", k)
		}
	}
	if r.Host != "web.push.apple.com" || r.Path != strings.TrimPrefix(s.Endpoint, "https://web.push.apple.com") {
		t.Fatal("request target isn't the endpoint")
	}
	if r.Claims.Aud != "https://web.push.apple.com" || r.Claims.Sub != webpushtest.Contact ||
		r.Claims.Exp != f.Clock.Now().Add(webpush.TokenLife).Unix() || r.Key != f.Key.PublicKey() {
		t.Fatalf("claims %+v", r.Claims)
	}
	// Pinned: the connect went to the address the check passed.
	if d := f.Dials(); len(d) != 1 || d[0] != "11.22.33.44:443" {
		t.Fatalf("dials %v", d)
	}
}

func TestSendOptions(t *testing.T) {
	f := webpushtest.New(t)
	c := f.NewClient(t, webpush.Options{})
	s := f.Subscribe(t)
	if err := c.Send(context.Background(), s.Subscription, webpush.Message{TTL: 90 * time.Second, Urgency: webpush.UrgencyLow}); err != nil {
		t.Fatal(err)
	}
	r := f.Requests()[0]
	if r.TTL() != 90 || r.Header.Get("Urgency") != "low" || len(r.Header.Values("Topic")) != 0 || len(r.Plaintext) != 0 {
		t.Fatal("options not sent as given")
	}
}

// TestSendStatuses: every answer a push service gives, into its code.
func TestSendStatuses(t *testing.T) {
	f := webpushtest.New(t)
	c := f.NewClient(t, webpush.Options{})
	s := f.Subscribe(t)
	for _, tc := range []struct {
		name  string
		fl    webpushtest.Failure
		want  webpush.Code
		after time.Duration
	}{
		{"bad request", webpushtest.Failure{Status: 400}, webpush.CodeBadRequest, 0},
		{"unauthorized", webpushtest.Failure{Status: 401}, webpush.CodeUnauthorized, 0},
		{"forbidden", webpushtest.Failure{Status: 403}, webpush.CodeUnauthorized, 0},
		{"not found", webpushtest.Failure{Status: 404}, webpush.CodeGone, 0},
		{"gone", webpushtest.Failure{Status: 410}, webpush.CodeGone, 0},
		{"too large", webpushtest.Failure{Status: 413}, webpush.CodeTooLarge, 0},
		{"rate limited", webpushtest.Failure{Status: 429, RetryAfter: "120"}, webpush.CodeRateLimited, 2 * time.Minute},
		{"rate limited, a date", webpushtest.Failure{Status: 429, RetryAfter: "Sat, 03 Oct 2026 12:10:00 GMT"}, webpush.CodeRateLimited, 10 * time.Minute},
		{"rate limited, too long", webpushtest.Failure{Status: 429, RetryAfter: "86400"}, webpush.CodeRateLimited, time.Hour},
		{"rate limited, nonsense", webpushtest.Failure{Status: 429, RetryAfter: "soon"}, webpush.CodeRateLimited, 0},
		{"server error", webpushtest.Failure{Status: 500}, webpush.CodeUnavailable, 0},
		{"unavailable", webpushtest.Failure{Status: 503, RetryAfter: "7"}, webpush.CodeUnavailable, 7 * time.Second},
		{"200", webpushtest.Failure{Status: 200}, webpush.CodeUnknown, 0},
		{"202", webpushtest.Failure{Status: 202}, webpush.CodeUnknown, 0},
		{"a body with the answer", webpushtest.Failure{Status: 400, Body: "reason: " + s.Endpoint}, webpush.CodeBadRequest, 0},
		{"Retry-After on a 400", webpushtest.Failure{Status: 400, RetryAfter: "5"}, webpush.CodeBadRequest, 0},
		{"dropped", webpushtest.Failure{Drop: true}, webpush.CodeNetwork, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.Fail(tc.fl)
			err := c.Send(context.Background(), s.Subscription, webpush.Message{})
			code(t, err, tc.want)
			var we *webpush.Error
			if errors.As(err, &we) && we.After != tc.after {
				t.Fatalf("after %v, want %v", we.After, tc.after)
			}
			if strings.Contains(err.Error(), "reason") || strings.Contains(err.Error(), s.Endpoint[20:]) {
				t.Fatal("the error carries the service's words or the endpoint")
			}
		})
	}
}

// TestRedirectNotFollowed: a 3xx is an answer, and the request it points
// to is never made, not even to another valid endpoint on the same host.
func TestRedirectNotFollowed(t *testing.T) {
	f := webpushtest.New(t)
	c := f.NewClient(t, webpush.Options{})
	s, other := f.Subscribe(t), f.Subscribe(t)
	for _, st := range []int{301, 302, 303, 307, 308} {
		before := len(f.Requests())
		f.Fail(webpushtest.Failure{Status: st, Location: other.Endpoint})
		code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeRedirect)
		if n := len(f.Requests()) - before; n != 1 {
			t.Fatalf("%d: %d requests: the redirect was followed", st, n)
		}
	}
}

func TestGone(t *testing.T) {
	f := webpushtest.New(t)
	c := f.NewClient(t, webpush.Options{})
	s := f.Subscribe(t)
	f.Unsubscribe(s)
	code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeGone)
}

// TestVAPIDRefusals: the fake verifies the token as a push service does,
// so a wrong key, an exp out of bounds or a wrong aud is refused.
func TestVAPIDRefusals(t *testing.T) {
	f := webpushtest.New(t)
	other, _ := webpush.GenerateKey()

	t.Run("another key", func(t *testing.T) {
		c := f.NewClient(t, webpush.Options{Key: other})
		code(t, c.Send(context.Background(), f.Subscribe(t).Subscription, webpush.Message{}), webpush.CodeUnauthorized)
	})
	t.Run("clock ahead: exp past 24 hours", func(t *testing.T) {
		c := f.NewClient(t, webpush.Options{Now: func() time.Time { return f.Clock.Now().Add(13 * time.Hour) }})
		code(t, c.Send(context.Background(), f.Subscribe(t).Subscription, webpush.Message{}), webpush.CodeUnauthorized)
		if r := f.Requests(); r[len(r)-1].Refused != "vapid: exp" {
			t.Fatalf("refused for %q", r[len(r)-1].Refused)
		}
	})
	t.Run("clock behind: exp already past", func(t *testing.T) {
		c := f.NewClient(t, webpush.Options{Now: func() time.Time { return f.Clock.Now().Add(-13 * time.Hour) }})
		code(t, c.Send(context.Background(), f.Subscribe(t).Subscription, webpush.Message{}), webpush.CodeUnauthorized)
	})
	t.Run("exp within bounds after the clock moves", func(t *testing.T) {
		c := f.NewClient(t, webpush.Options{})
		s := f.Subscribe(t)
		f.Clock.Advance(30 * 24 * time.Hour)
		if err := c.Send(context.Background(), s.Subscription, webpush.Message{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("mailto contact", func(t *testing.T) {
		c := f.NewClient(t, webpush.Options{Contact: "mailto:ops@example.com"})
		if err := c.Send(context.Background(), f.Subscribe(t).Subscription, webpush.Message{}); err != nil {
			t.Fatal(err)
		}
	})
}

// TestAddressRefused: the push host resolving anywhere but a public
// address is refused before any connect.
func TestAddressRefused(t *testing.T) {
	f := webpushtest.New(t)
	c := f.NewClient(t, webpush.Options{})
	s := f.Subscribe(t)
	for _, addrs := range [][]string{
		{"127.0.0.1"}, {"::1"}, {"10.1.2.3"}, {"172.20.0.1"}, {"192.168.0.10"}, {"169.254.169.254"},
		{"100.88.1.2"}, {"fd7a:115c:a1e0::5"}, {"fe80::1"}, {"::ffff:192.168.0.1"}, {"0.0.0.0"},
		{"11.22.33.44", "127.0.0.1"}, {"64:ff9b::a00:1"}, {"64:ff9b:1::a00:1"},
	} {
		var as []netip.Addr
		for _, a := range addrs {
			as = append(as, netip.MustParseAddr(a))
		}
		f.Resolve(as...)
		code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeAddress)
	}
	if d := f.Dials(); len(d) != 0 {
		t.Fatalf("connected: %v", d)
	}
	if len(f.Requests()) != 0 {
		t.Fatal("a request arrived")
	}
	f.Resolve()
	code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeNotSent) // nothing resolved: nothing went out
	f.Resolve(webpushtest.PublicAddr)
	if err := c.Send(context.Background(), s.Subscription, webpush.Message{}); err != nil {
		t.Fatal(err)
	}
}

// TestBodyNeverRead: an answer whose body never ends doesn't hold the
// send: only the status is read.
func TestBodyNeverRead(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		f := webpushtest.NewOn(t, testmem.New())
		c := f.NewClient(t, webpush.Options{Timeout: 5 * time.Second})
		s := f.Subscribe(t)
		for _, st := range []int{201, 503} {
			f.Fail(webpushtest.Failure{Status: st, Body: strings.Repeat("x", 1<<16), Trickle: true})
			start := time.Now()
			err := c.Send(context.Background(), s.Subscription, webpush.Message{})
			if st == 201 && err != nil || st == 503 && webpush.CodeOf(err) != webpush.CodeUnavailable {
				t.Fatalf("%d: %v", st, err)
			}
			if d := time.Since(start); d != 0 {
				t.Fatalf("%d: the send waited %v on the body", st, d)
			}
			letGo(t, f)
		}
	})
}

func TestTimeoutAndCancel(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		f := webpushtest.NewOn(t, testmem.New())
		c := f.NewClient(t, webpush.Options{Timeout: 200 * time.Millisecond})
		s := f.Subscribe(t)
		f.Fail(webpushtest.Failure{Stall: true})
		start := time.Now()
		code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeNetwork)
		if d := time.Since(start); d != 200*time.Millisecond {
			t.Fatalf("timed out after %v", d)
		}
		letGo(t, f)

		// The caller's own cancel is returned as itself (a revocation joining
		// its sends tells it apart from a failure).
		c2 := f.NewClient(t, webpush.Options{Timeout: time.Minute})
		f.Fail(webpushtest.Failure{Stall: true})
		start = time.Now()
		ctx, cancel := context.WithCancel(context.Background())
		go func() { time.Sleep(50 * time.Millisecond); cancel() }()
		if err := c2.Send(ctx, s.Subscription, webpush.Message{}); !errors.Is(err, context.Canceled) || time.Since(start) != 50*time.Millisecond {
			t.Fatalf("cancel: %v after %v", err, time.Since(start))
		}
		letGo(t, f)
	})
}

func TestMessageRefused(t *testing.T) {
	f := webpushtest.New(t)
	c := f.NewClient(t, webpush.Options{})
	s := f.Subscribe(t)
	for name, m := range map[string]webpush.Message{
		"payload over the cap": {Payload: make([]byte, webpush.MaxPayload+1)},
		"TTL over an hour":     {TTL: time.Hour + time.Second},
		"TTL negative":         {TTL: -time.Second},
		"TTL under a second":   {TTL: time.Millisecond},
		"TTL not whole":        {TTL: 1500 * time.Millisecond},
		"urgency unknown":      {Urgency: "urgent"},
		"urgency upper case":   {Urgency: "HIGH"},
		"topic too long":       {Topic: strings.Repeat("a", 33)},
		"topic padding":        {Topic: "abc="},
		"topic plus":           {Topic: "a+b"},
		"topic space":          {Topic: "a b"},
		"topic newline":        {Topic: "a\nb"},
	} {
		code(t, c.Send(context.Background(), s.Subscription, m), webpush.CodeMessage)
		_ = name
	}
	code(t, c.Send(context.Background(), webpush.Subscription{}, webpush.Message{}), webpush.CodeSubscription)
	if len(f.Requests()) != 0 || len(f.Dials()) != 0 {
		t.Fatal("a refused message reached the network")
	}
	if err := c.Send(context.Background(), s.Subscription, webpush.Message{Payload: make([]byte, webpush.MaxPayload)}); err != nil {
		t.Fatalf("the largest payload: %v", err)
	}
}

func TestConcurrentSends(t *testing.T) {
	f := webpushtest.New(t)
	c := f.NewClient(t, webpush.Options{})
	subs := []*webpushtest.Sub{f.Subscribe(t), f.Subscribe(t), f.Subscribe(t)}
	var wg sync.WaitGroup
	errs := make(chan error, 30)
	for i := range 30 {
		wg.Go(func() {
			errs <- c.Send(context.Background(), subs[i%3].Subscription, webpush.Message{Payload: []byte{byte(i)}})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	seen := map[byte]bool{}
	for _, r := range f.Requests() {
		if r.Refused != "" || len(r.Plaintext) != 1 {
			t.Fatalf("%v", r)
		}
		seen[r.Plaintext[0]] = true
	}
	if len(seen) != 30 {
		t.Fatalf("%d distinct payloads", len(seen))
	}
}

// TestOneRequestPerSend: a refused stream or a GOAWAY never makes Go's
// transport send the POST again on its own.
func TestOneRequestPerSend(t *testing.T) {
	for _, m := range []webpushtest.Mode{webpushtest.ModeRefuseStream, webpushtest.ModeGoAway} {
		f := webpushtest.New(t)
		c := f.NewClient(t, webpush.Options{})
		s := f.Subscribe(t)
		f.SetMode(m)
		code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeNetwork)
		letGo(t, f)
		if n := f.RawStreams(); n != 1 {
			t.Fatalf("mode %d: %d request streams for one Send", m, n)
		}
	}
}

// TestMalformedLocation: a 3xx is classified by its status; a Location
// nothing could parse doesn't turn it into a network failure.
func TestMalformedLocation(t *testing.T) {
	f := webpushtest.New(t)
	c := f.NewClient(t, webpush.Options{})
	s := f.Subscribe(t)
	for _, loc := range []string{"http://[::1", "%zz", "https://web.push.apple.com/\x00", ""} {
		f.Fail(webpushtest.Failure{Status: 302, Location: loc})
		code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeRedirect)
	}
}

// TestRetryAfterBounded: After is measured at the answer and never
// outlives the message.
func TestRetryAfterBounded(t *testing.T) {
	f := webpushtest.New(t)
	s := f.Subscribe(t)

	c := f.NewClient(t, webpush.Options{})
	f.Fail(webpushtest.Failure{Status: 429, RetryAfter: "3600"})
	err := c.Send(context.Background(), s.Subscription, webpush.Message{TTL: 10 * time.Second})
	var we *webpush.Error
	if !errors.As(err, &we) || we.Code != webpush.CodeRateLimited || we.After != 10*time.Second {
		t.Fatalf("a 10s message came back with %v", we)
	}

	// stepper is a clock that answers start first, then start+step.
	type stepper struct {
		mu    sync.Mutex
		calls int
	}
	start := f.Clock.Now()
	step := func(st *stepper, d time.Duration) func() time.Time {
		return func() time.Time {
			st.mu.Lock()
			defer st.mu.Unlock()
			st.calls++
			if st.calls == 1 {
				return start
			}
			return start.Add(d)
		}
	}

	// Both clocks move 5s between signing and the answer: a date 60s
	// after the start is 55s away, and 55s is within the TTL.
	var wall, mono stepper
	c2 := f.NewClient(t, webpush.Options{Now: step(&wall, 5*time.Second)})
	testhook.Install(c2, testhook.Hooks{Mono: step(&mono, 5*time.Second)})
	f.Fail(webpushtest.Failure{Status: 503, RetryAfter: start.Add(60 * time.Second).UTC().Format(http.TimeFormat)})
	err = c2.Send(context.Background(), s.Subscription, webpush.Message{})
	if !errors.As(err, &we) || we.After != 55*time.Second {
		t.Fatalf("after %v, want 55s", we.After)
	}

	// Five seconds into a five-second TTL, nothing is left.
	wall, mono = stepper{}, stepper{}
	f.Fail(webpushtest.Failure{Status: 503, RetryAfter: "1"})
	err = c2.Send(context.Background(), s.Subscription, webpush.Message{TTL: 5 * time.Second})
	if !errors.As(err, &we) || we.After != 0 {
		t.Fatalf("after %v, want 0", we.After)
	}

	// The wall clock steps back 5s during a send: elapsed time is the
	// monotonic clock's (real here), so a 10s message has under 10s left,
	// never 15.
	var back stepper
	c3 := f.NewClient(t, webpush.Options{Now: step(&back, -5*time.Second)})
	f.Fail(webpushtest.Failure{Status: 429, RetryAfter: "3600"})
	err = c3.Send(context.Background(), s.Subscription, webpush.Message{TTL: 10 * time.Second})
	if !errors.As(err, &we) || we.After > 10*time.Second || we.After < 9*time.Second {
		t.Fatalf("a wall step back gave %v", we.After)
	}

	// A clock read for elapsed time that goes backwards counts as none.
	var bmono stepper
	testhook.Install(c3, testhook.Hooks{Mono: step(&bmono, -5*time.Second)})
	f.Fail(webpushtest.Failure{Status: 429, RetryAfter: "3600"})
	err = c3.Send(context.Background(), s.Subscription, webpush.Message{TTL: 10 * time.Second})
	if !errors.As(err, &we) || we.After != 10*time.Second {
		t.Fatalf("a backward elapsed clock gave %v", we.After)
	}
}

// TestNothingLogged: the standard logger hears nothing from a send,
// whatever the far side does, synthetic capabilities included.
func TestNothingLogged(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		var buf bytes.Buffer
		var mu sync.Mutex
		log.SetOutput(lockedWriter{&mu, &buf})
		defer log.SetOutput(os.Stderr)

		f := webpushtest.NewOn(t, testmem.New())
		s := f.Subscribe(t)
		c := f.NewClient(t, webpush.Options{Timeout: 300 * time.Millisecond})
		secret := strings.TrimPrefix(s.Endpoint, "https://web.push.apple.com/")

		if err := c.Send(context.Background(), s.Subscription, webpush.Message{Payload: []byte("hello")}); err != nil {
			t.Fatal(err)
		}
		f.Fail(webpushtest.Failure{Stall: true})
		code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeNetwork)
		f.Fail(webpushtest.Failure{Status: 500, Body: "echo " + s.Endpoint, Trickle: true})
		code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeUnavailable)
		for _, m := range []webpushtest.Mode{webpushtest.ModeRefuseStream, webpushtest.ModeGoAway} {
			f.SetMode(m)
			code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeNetwork)
		}
		// HTTP/1.1, and the far side writes the endpoint's path back on the
		// connection after its answer.
		f.SetMode(webpushtest.ModeHTTP1Unsolicited)
		if err := c.Send(context.Background(), s.Subscription, webpush.Message{}); err != nil {
			t.Fatalf("over HTTP/1.1: %v", err)
		}
		time.Sleep(time.Minute) // past the unsolicited bytes
		mu.Lock()
		defer mu.Unlock()
		if buf.Len() != 0 {
			leaked := strings.Contains(buf.String(), secret[:16])
			t.Fatalf("the standard logger got %d bytes (an endpoint in them: %v)", buf.Len(), leaked)
		}
	})
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// letGo fails the test unless the client has itself closed every
// connection it made: asked as soon as Send returns, when nothing else can
// have.
func letGo(t *testing.T, f *webpushtest.Fake) {
	t.Helper()
	for i, c := range f.Conns() {
		if c.Closed().IsZero() {
			t.Fatalf("the client left connection %d of %d open", i+1, len(f.Conns()))
		}
	}
}

// TestEarlyBytesNotLogged: over HTTP/1.1, an answer the far side sends
// the moment the handshake is done, before any request, never reaches
// the standard logger (net/http logs bytes that arrive before it expects
// an answer, quoted). Twenty sends, as the window is a race.
func TestEarlyBytesNotLogged(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		var buf bytes.Buffer
		var mu sync.Mutex
		log.SetOutput(lockedWriter{&mu, &buf})
		defer log.SetOutput(os.Stderr)

		f := webpushtest.NewOn(t, testmem.New())
		s := f.Subscribe(t)
		c := f.NewClient(t, webpush.Options{Timeout: time.Second})
		f.SetMode(webpushtest.ModeHTTP1Early)
		for range 200 {
			// The early answer is read as the answer: a 200 isn't a 201.
			if err := c.Send(context.Background(), s.Subscription, webpush.Message{}); err == nil {
				t.Fatal("the early answer was taken for an acceptance")
			}
			letGo(t, f)
		}
		time.Sleep(time.Minute) // nothing is still on its way
		mu.Lock()
		defer mu.Unlock()
		if buf.Len() != 0 {
			t.Fatalf("the standard logger got %d bytes (the marker in them: %v)", buf.Len(),
				strings.Contains(buf.String(), webpushtest.EarlyMarker))
		}
		if n := f.OpenConns(); n != 0 {
			t.Fatalf("%d connections still open on the fake's side", n)
		}
	})
}

// TestTimeoutMidHandshake: a send that runs out of time during the TLS
// handshake returns at its deadline and leaves no connection behind,
// even though the far side would complete the handshake later.
func TestTimeoutMidHandshake(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		f := webpushtest.NewOn(t, testmem.New())
		s := f.Subscribe(t)
		const timeout = 100 * time.Millisecond
		c := f.NewClient(t, webpush.Options{Timeout: timeout})
		f.SetMode(webpushtest.ModeSlowHandshake)
		start := time.Now()
		code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeNotSent) // in the handshake: nothing of the request went out
		if el := time.Since(start); el != timeout {
			t.Fatalf("Send took %v, not its %v timeout", el, timeout)
		}
		letGo(t, f)
		time.Sleep(time.Minute) // long past the far side's handshake, which it would hold open
		if n := f.OpenConns(); n != 0 {
			t.Fatalf("%d connections still open on the fake's side", n)
		}
	})
}

// TestStalledPeerBufferedData: the far side answers, sends data the
// client never reads, and then reads nothing; Send still returns, and
// at once.
func TestStalledPeerBufferedData(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		f := webpushtest.NewOn(t, testmem.New())
		s := f.Subscribe(t)
		const timeout = 400 * time.Millisecond
		c := f.NewClient(t, webpush.Options{Timeout: timeout})
		f.SetMode(webpushtest.ModeStallData)
		start := time.Now()
		if err := c.Send(context.Background(), s.Subscription, webpush.Message{}); err != nil {
			t.Fatalf("the 201 came back as %v", err)
		}
		// The 201 came at once, and so does Send: the socket closes before
		// the body, so the body's close has nothing to wait on.
		if el := time.Since(start); el != 0 {
			t.Fatalf("Send waited %v on a stalled peer", el)
		}
		letGo(t, f)
		// Had it had to wait, the socket itself had the send's deadline.
		if dl := f.Conns()[0].Deadline(); !dl.Equal(start.Add(timeout)) {
			t.Fatalf("the socket's deadline is %v from the send's", dl.Sub(start.Add(timeout)))
		}
		if f.RawStreams() != 1 {
			t.Fatalf("%d request streams", f.RawStreams())
		}
	})
}

// TestEarly201NotDelivered: a 201 that comes before the body is all out
// is not an acceptance. Over HTTP/1.1 the fake answers before reading a
// byte and never reads one: the send waits out its deadline and fails
// as network. Over HTTP/2 the fake grants no credit and answers each
// HEADERS at once; Go's client applies the zero credit only if its
// reader wins a race with its writer (processSettings needs the write
// lock the HEADERS write holds), so a send either had its body withheld
// (network) or written and flushed before the 201 counted (accepted),
// and each is held to its own outcome. TestAcceptedOnlyOnceSent forces
// the HTTP/2 orderings through the trace.
func TestEarly201NotDelivered(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		f := webpushtest.NewOn(t, testmem.New())
		s := f.Subscribe(t)
		const timeout = 300 * time.Millisecond
		c := f.NewClient(t, webpush.Options{Timeout: timeout})
		f.SetMode(webpushtest.ModeEarly201H1)
		start := time.Now()
		code(t, c.Send(context.Background(), s.Subscription, webpush.Message{}), webpush.CodeNetwork)
		if el := time.Since(start); el != timeout {
			t.Fatalf("Send took %v, not its %v timeout", el, timeout)
		}
		letGo(t, f)
		f.SetMode(webpushtest.ModeEarly201H2)
		withheld, held := 0, f.OpenConns() // the HTTP/1.1 one is never let go
		for range 10 {
			before := f.EarlyData()
			err := c.Send(context.Background(), s.Subscription, webpush.Message{})
			letGo(t, f)
			for deadline := time.Now().Add(2 * time.Second); f.OpenConns() > held; {
				// Until the fake has counted all it read.
				if time.Now().After(deadline) {
					t.Fatal("the HTTP/2 connection still open after the send")
				}
				time.Sleep(5 * time.Millisecond)
			}
			if f.EarlyData() == before {
				withheld++
				code(t, err, webpush.CodeNetwork)
			} else if err != nil {
				t.Fatalf("a body sent whole before its 201 came back %v", webpush.CodeOf(err))
			}
		}
		t.Logf("HTTP/2: %d of 10 bodies withheld", withheld)
		// The caller's own cancel during the wait is the caller's error.
		f.SetMode(webpushtest.ModeEarly201H1)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if err := c.Send(ctx, s.Subscription, webpush.Message{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a cancelled wait came back as %v", err)
		}
	})
}

// TestHTTP1WhenTransportHasNoHTTP2: with GODEBUG=http2client=0 the
// transport speaks HTTP/1.1 alone, so the handshake mustn't offer h2;
// against a server that prefers h2 the send still goes through, over
// HTTP/1.1, its body seen whole.
func TestHTTP1WhenTransportHasNoHTTP2(t *testing.T) {
	t.Setenv("GODEBUG", "http2client=0")
	f := webpushtest.New(t)
	s := f.Subscribe(t)
	c := f.NewClient(t, webpush.Options{})
	if err := c.Send(context.Background(), s.Subscription, webpush.Message{Payload: []byte("hi")}); err != nil {
		t.Fatal(err)
	}
	if rs := f.Requests(); len(rs) != 1 || rs[0].Proto != "HTTP/1.1" || string(rs[0].Plaintext) != "hi" {
		t.Fatal("not one HTTP/1.1 request that decrypted")
	}
}
