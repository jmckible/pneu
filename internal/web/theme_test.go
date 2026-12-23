package web

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/testmem"
)

func TestThemeCSS(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.ThemePath = filepath.Join(t.TempDir(), "absent.css") // never the real ~/.config file
	w := do(s, "GET", "/theme.css", withCookie)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/css; charset=utf-8" || w.Body.Len() != 0 {
		t.Fatalf("missing theme: %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	p := filepath.Join(t.TempDir(), "theme.css")
	os.WriteFile(p, []byte(":root{--bg:#000}"), 0o600)
	s.ThemePath = p
	w = do(s, "GET", "/theme.css", withCookie)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "--bg:#000") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("theme: %d %q", w.Code, w.Body.String())
	}
	if !strings.Contains(getOK(t, s, "/"), `href="/theme.css"`) {
		t.Fatal("base.html does not link /theme.css")
	}
}

// The watcher looks once every interval: a change is broadcast at the look
// after it, once, and nothing at any other.
func TestWatchThemeBroadcasts(t *testing.T) {
	t.Parallel()
	testmem.Bubble(t, func(t *testing.T) {
		s := phoneServer(t)
		dir := t.TempDir()
		p := filepath.Join(dir, "theme.css")
		if err := os.WriteFile(p, []byte(":root{--bg:#000}"), 0o600); err != nil {
			t.Fatal(err)
		}
		s.ThemePath = p
		c := s.Hub.Subscribe()
		defer s.Hub.unsubscribe(c)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { s.WatchTheme(ctx, ThemePoll); close(done) }()
		defer func() { cancel(); <-done }()
		// From here on the test is halfway between two looks.
		synctest.Wait()
		time.Sleep(ThemePoll / 2)
		// next is what the next look broadcast, "" for nothing; before it,
		// nothing may be.
		next := func() string {
			t.Helper()
			synctest.Wait()
			select {
			case m := <-c:
				t.Fatalf("an event before the look: %q", m)
			default:
			}
			time.Sleep(ThemePoll)
			synctest.Wait()
			select {
			case m := <-c:
				return string(m)
			default:
				return ""
			}
		}

		if m := next(); m != "" {
			t.Fatalf("event with no change: %q", m)
		}
		// The hook's atomic replace: write aside, rename over. Same size, and
		// possibly the same mtime second, so the new inode is what shows it.
		tmp := filepath.Join(dir, "theme.css.tmp")
		if err := os.WriteFile(tmp, []byte(":root{--bg:#111}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, p); err != nil {
			t.Fatal(err)
		}
		if m := next(); !strings.HasPrefix(m, "event: theme\ndata: {\"at\":") {
			t.Fatalf("after rename: %q, want a theme event", m)
		}
		// Two, so the changes are an odd number of looks apart and a watcher
		// that skips every other look misses one of them.
		for range 2 {
			if m := next(); m != "" {
				t.Fatalf("second event for one change: %q", m)
			}
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if m := next(); !strings.HasPrefix(m, "event: theme") {
			t.Fatalf("after remove: %q, want a theme event", m)
		}
	})
}
