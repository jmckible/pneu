package testmem

import (
	"bytes"
	"io"
	"sync"
	"testing"
	"time"
)

// Stream is a body read as it arrives, from the moment it is followed: read
// only once it should have been cut, one cut sooner looks the same.
type Stream struct {
	mu    sync.Mutex
	lines int
	last  time.Time

	ended chan struct{}
	at    time.Time
	err   error
}

// Follow reads body to its end. The test closes body, or a bubble it is in
// never ends.
func Follow(body io.Reader) *Stream {
	s := &Stream{ended: make(chan struct{})}
	go func() {
		defer close(s.ended)
		buf := make([]byte, 4<<10)
		for {
			n, err := body.Read(buf)
			if n > 0 {
				s.mu.Lock()
				s.lines += bytes.Count(buf[:n], []byte("\n"))
				s.last = time.Now()
				s.mu.Unlock()
			}
			if err != nil {
				s.at, s.err = time.Now(), err
				return
			}
		}
	}()
	return s
}

// Got is how many lines have reached the reader, and when anything last did.
func (s *Stream) Got() (lines int, last time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lines, s.last
}

// Ended is closed once the body has ended, however it did.
func (s *Stream) Ended() <-chan struct{} { return s.ended }

// CutAt fails the test unless the body, of which something comes every
// every, kept coming until want and broke off then, not cleanly.
func (s *Stream) CutAt(t testing.TB, want time.Time, every time.Duration, what string) {
	t.Helper()
	select {
	case <-s.ended:
	case <-time.After(time.Until(want) + 30*time.Second):
		t.Fatalf("%s: the stream is still open", what)
	}
	if s.err == io.EOF {
		t.Fatalf("%s: the stream ended cleanly", what)
	}
	if !s.at.Equal(want) {
		t.Fatalf("%s: the stream was cut %v from when it should have been: %v", what, s.at.Sub(want), s.err)
	}
	if _, last := s.Got(); last.Before(want.Add(-every)) {
		t.Fatalf("%s: the stream had delivered nothing for %v when it was cut", what, want.Sub(last))
	}
}
