package testmem

import (
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

// Watched tells the far side's close from this side's deadline, at the
// instant of the first.
func TestWatched(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		start := time.Now()
		c, s := pair(t)
		w := Watch(c)
		go io.Copy(io.Discard, w)
		select {
		case <-w.Ended():
			t.Fatal("ended while open")
		case <-time.After(time.Second):
		}
		s.Close()
		if at, err := w.End(); err != io.EOF || at.Sub(start) != time.Second {
			t.Fatalf("the far side's close: %v after %v", err, at.Sub(start))
		}
		c.Close()

		c, s = pair(t)
		defer s.Close()
		defer c.Close()
		w = Watch(c)
		w.SetReadDeadline(start.Add(3 * time.Second))
		go io.Copy(io.Discard, w)
		if at, err := w.End(); !errors.Is(err, os.ErrDeadlineExceeded) || at.Sub(start) != 3*time.Second {
			t.Fatalf("its own deadline: %v after %v", err, at.Sub(start))
		}
	})
}
