package webpush

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmem"
)

// spyBody fails the test on any Read and records Close.
type spyBody struct {
	t      *testing.T
	reads  atomic.Int32
	closed atomic.Bool
}

func (b *spyBody) Read(p []byte) (int, error) {
	b.reads.Add(1)
	b.t.Error("the answer's body was read")
	return 0, io.EOF
}

func (b *spyBody) Close() error { b.closed.Store(true); return nil }

// spyRT stands in for a send's exchange. It records whether the
// connection was let go before the body was closed.
type spyRT struct {
	status     int
	header     http.Header
	body       *spyBody
	reqs       int
	doneFirst  bool
	doneCalled bool
	// wire, if set, plays the body's fate in place of marking it sent.
	wire func(*http.Request, *wire)
}

func (s *spyRT) exchange(_ context.Context, _ string, r *http.Request, w *wire) (*http.Response, func(), error) {
	s.reqs++
	if s.wire != nil {
		s.wire(r, w)
	} else {
		w.mark() // the body went out whole
	}
	h := s.header
	if h == nil {
		h = http.Header{}
	}
	done := func() {
		s.doneCalled = true
		s.doneFirst = !s.body.closed.Load()
	}
	return &http.Response{StatusCode: s.status, Header: h, Body: s.body, Request: r}, done, nil
}

// TestBodyNeverReadSpy: only the status is read; the body is closed
// without a single Read.
func TestBodyNeverReadSpy(t *testing.T) {
	k, _ := GenerateKey()
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	s, err := ParseSubscription("https://web.push.apple.com/x", b64(ua.PublicKey().Bytes()), b64(auth))
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []int{201, 200, 302, 400, 404, 410, 413, 429, 503} {
		c, err := New(Options{Key: k, Contact: "https://pneu.example.com/"})
		if err != nil {
			t.Fatal(err)
		}
		rt := &spyRT{status: st, header: http.Header{"Retry-After": {"5"}, "Location": {"%zz"}}, body: &spyBody{t: t}}
		c.exchange = rt.exchange
		err = c.Send(context.Background(), s, Message{})
		if CodeOf(err) != classify(st) || rt.reqs != 1 {
			t.Fatalf("%d: %v after %d requests", st, err, rt.reqs)
		}
		if !rt.doneCalled || !rt.doneFirst {
			t.Fatalf("%d: the connection wasn't let go before the body closed", st)
		}
		if rt.body.reads.Load() != 0 || !rt.body.closed.Load() {
			t.Fatalf("%d: %d reads, closed %v", st, rt.body.reads.Load(), rt.body.closed.Load())
		}
	}
}

// TestAcceptedOnlyOnceSent: over HTTP/2 a 201 is accepted only once
// WroteRequest says the body is out without an error; one that says it
// failed is network at once; neither, network at the deadline. (The
// real transport's ordering is in TestEarly201NotDelivered, as far as a
// fake can force it.)
func TestAcceptedOnlyOnceSent(t *testing.T) {
	k, _ := GenerateKey()
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	s, err := ParseSubscription("https://web.push.apple.com/x", b64(ua.PublicKey().Bytes()), b64(auth))
	if err != nil {
		t.Fatal(err)
	}
	trace := func(r *http.Request, err error) {
		httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{Err: err})
	}
	const timeout = 200 * time.Millisecond
	for _, c := range []struct {
		name string
		h2   bool
		play func(*http.Request)
		want Code
		took time.Duration
	}{
		{"h2, written", true, func(r *http.Request) { trace(r, nil) }, "", 0},
		{"h2, written after the answer", true, func(r *http.Request) {
			go func() { time.Sleep(20 * time.Millisecond); trace(r, nil) }()
		}, "", 20 * time.Millisecond},
		{"h2, the write failed", true, func(r *http.Request) {
			go func() { time.Sleep(20 * time.Millisecond); trace(r, errors.New("stopped")) }()
		}, CodeNetwork, 20 * time.Millisecond},
		{"h2, never written", true, func(*http.Request) {}, CodeNetwork, timeout},
		// HTTP/1's WroteRequest comes before the transport's last flush.
		{"HTTP/1, WroteRequest alone", false, func(r *http.Request) { trace(r, nil) }, CodeNetwork, timeout},
	} {
		testmem.Bubble(t, func(t *testing.T) {
			cl, err := New(Options{Key: k, Contact: "https://pneu.example.com/", Timeout: timeout})
			if err != nil {
				t.Fatal(err)
			}
			rt := &spyRT{status: 201, body: &spyBody{t: t}, wire: func(r *http.Request, w *wire) {
				w.h2.Store(c.h2)
				c.play(r)
			}}
			cl.exchange = rt.exchange
			start := time.Now()
			err = cl.Send(context.Background(), s, Message{})
			el := time.Since(start)
			if CodeOf(err) != c.want {
				t.Fatalf("%s: %v", c.name, err)
			}
			if el != c.took {
				t.Fatalf("%s: took %v, want %v", c.name, el, c.took)
			}
		})
	}
}

// TestWireTail: over HTTP/1 the body is out once the writes so far end
// with it, however they were split, and not before.
func TestWireTail(t *testing.T) {
	body := make([]byte, 64)
	rand.Read(body)
	head := []byte("POST /x HTTP/1.1\r\nContent-Length: 64\r\n\r\n")
	all := append(append([]byte{}, head...), body...)
	for _, split := range [][]int{{len(all)}, {len(head), len(all)}, {10, 50, len(all) - 1, len(all)}, {1, 2, 3, len(all)}} {
		w := newWire(body)
		at := 0
		for i, end := range split {
			select {
			case <-w.sent:
				t.Fatalf("%v: sent after write %d of %d", split, i, len(split))
			default:
			}
			w.wrote(all[at:end])
			at = end
		}
		select {
		case <-w.sent:
		default:
			t.Fatalf("%v: never sent", split)
		}
	}
	// A part of the body alone, the first write, isn't the body.
	w := newWire(body)
	w.wrote(body[:32])
	select {
	case <-w.sent:
		t.Fatal("sent on half the body")
	default:
	}
	// All but the body's last byte.
	w = newWire(body)
	w.wrote(all[:len(all)-1])
	select {
	case <-w.sent:
		t.Fatal("sent short of the last byte")
	default:
	}
}

// TestFormatRedacts: no verb, on a value or a pointer, prints a Key's or
// a Subscription's fields.
func TestFormatRedacts(t *testing.T) {
	k, _ := GenerateKey()
	pemB, _ := k.MarshalPEM()
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	const token = "SyntheticCapabilityToken0123456789"
	s, err := ParseSubscription("https://web.push.apple.com/"+token, b64(ua.PublicKey().Bytes()), b64(auth))
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{token, s.P256DH()[:20], s.Auth()[:12], k.PublicKey()[:20], string(pemB[40:70])}
	// Bytes as %v, %d and %x print them.
	for _, b := range [][]byte{k.parts().topicK, k.parts().pub, s.part().secret[:]} {
		secrets = append(secrets, fmt.Sprint(b[:6])[1:12], fmt.Sprintf("%x", b[:6]))
	}
	secrets = append(secrets, fmt.Sprint(k.parts().priv.D)[:12])
	// fmt calls no method on an unexported field: those wrappers print
	// the fields' own fields, which are a pointer each.
	type private struct {
		k Key
		s Subscription
	}
	type privatePtr struct {
		k *Key
		s *Subscription
	}
	vals := []any{*k, k, s, &s, struct{ K Key }{*k}, struct{ S *Subscription }{&s}, []Key{*k},
		private{*k, s}, &private{*k, s}, privatePtr{k, &s}, []private{{*k, s}}, map[string]private{"x": {*k, s}}}
	for _, v := range vals {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d", "%x", "%q"} {
			out := fmt.Sprintf(verb, v)
			for _, sec := range secrets {
				if strings.Contains(out, sec) {
					t.Fatalf("%s of %T prints a secret", verb, v)
				}
			}
		}
	}
	// encoding/json sees no field in either.
	type exported struct {
		K  Key
		KP *Key
		S  Subscription
		SP *Subscription
	}
	for _, v := range append(vals, exported{*k, k, s, &s}) {
		b, err := json.Marshal(v)
		if err != nil {
			continue // a map key or the like json refuses: nothing printed
		}
		for _, sec := range secrets {
			if strings.Contains(string(b), sec) {
				t.Fatalf("JSON of %T carries a secret", v)
			}
		}
	}
	if b, _ := json.Marshal(exported{*k, k, s, &s}); string(b) != `{"K":{},"KP":{},"S":{},"SP":{}}` {
		t.Fatalf("JSON shape %d bytes", len(b))
	}
	// The pointer changes nothing they mean.
	s2, _ := ParseSubscription(s.Endpoint(), s.P256DH(), s.Auth())
	if !s.Equal(s2) || s.IsZero() || !(Subscription{}).IsZero() || s.Equal(Subscription{}) {
		t.Fatal("Equal and IsZero")
	}
	if (Subscription{}).Endpoint() != "" || (Subscription{}).Host() != "" {
		t.Fatal("the zero value's parts")
	}
}
