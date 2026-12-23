package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func fetchFrom(site, mode, dest string) func(*http.Request) {
	return func(r *http.Request) {
		for k, v := range map[string]string{"Sec-Fetch-Site": site, "Sec-Fetch-Mode": mode, "Sec-Fetch-Dest": dest} {
			if v != "" {
				r.Header.Set(k, v)
			}
		}
	}
}

// doBounded is do with a deadline, for routes that stream (/events).
func doBounded(s http.Handler, method, target string, mods ...func(*http.Request)) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	r := httptest.NewRequest(method, target, nil).WithContext(ctx)
	r.Host = host
	if method != "GET" && method != "HEAD" {
		r.Header.Set("Origin", "http://"+host)
	}
	for _, m := range mods {
		m(r)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

const crossSiteRefusal = "cross-site request refused\n"

// Every loopback route refuses a request another site started, with a
// valid cookie (and, for a mutation, our own Origin): a strict cookie
// still rides a cross-site redirect, so a remote image that answers 302
// to the app would otherwise reach any GET route as the user (hostile
// case 67). same-site is another origin that gets the cookie: refused,
// navigation or not. Only a cross-site top-level document navigation
// (GET or HEAD) goes on to the cookie and nonce checks, where it has no
// cookie; Sec-Fetch-Site none, same-origin or absent is judged as before.
func TestCrossSiteRefused(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	refused := []func(*http.Request){
		fetchFrom("cross-site", "no-cors", "image"),
		fetchFrom("cross-site", "no-cors", "style"),
		fetchFrom("cross-site", "cors", "empty"),
		fetchFrom("cross-site", "navigate", "iframe"),
		fetchFrom("cross-site", "navigate", ""),
		fetchFrom("cross-site", "", "document"),
		fetchFrom("same-site", "no-cors", "image"),
		fetchFrom("same-site", "navigate", "iframe"),
		fetchFrom("same-site", "navigate", "document"),
	}
	n := 0
	for i := range Routes {
		rt := &Routes[i]
		if !onLoopback(rt) {
			continue
		}
		n++
		path := samplePath(rt.Pattern)
		if rt.Pattern == "/open" {
			path = "/open?nonce=x"
		}
		for j, mod := range refused {
			w := doBounded(s, rt.Method, path, withCookie, mod)
			if w.Code != http.StatusForbidden || w.Body.String() != crossSiteRefusal || w.Header().Get(PolicyHeader) != "data" {
				t.Errorf("%s %s (%d): %d %q", rt.Method, path, j, w.Code, w.Body)
			}
		}
		// A cross-site navigation: refused for a mutation (a form POST),
		// otherwise on to the cookie and nonce checks. It never carries
		// the strict cookie, and without it every route but /open (with
		// its nonce) gets the cookieless 403.
		nav := fetchFrom("cross-site", "navigate", "document")
		w := doBounded(s, rt.Method, path, withCookie, nav)
		if isRefused, want := w.Body.String() == crossSiteRefusal, rt.Method != "GET" && rt.Method != "HEAD"; isRefused != want {
			t.Errorf("%s %s cross-site navigation: %d %q", rt.Method, path, w.Code, w.Body)
		}
		if rt.Method == "GET" && rt.Pattern != "/open" {
			if w := doBounded(s, rt.Method, path, nav); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "no session") {
				t.Errorf("%s %s cross-site navigation, no cookie: %d %q", rt.Method, path, w.Code, w.Body)
			}
		}
		for _, mod := range []func(*http.Request){
			fetchFrom("same-origin", "no-cors", "image"), fetchFrom("same-origin", "cors", "empty"),
			fetchFrom("none", "navigate", "document"), nil,
		} {
			mods := []func(*http.Request){withCookie}
			if mod != nil {
				mods = append(mods, mod)
			}
			if w := doBounded(s, rt.Method, path, mods...); w.Body.String() == crossSiteRefusal {
				t.Errorf("%s %s: refused as cross-site", rt.Method, path)
			}
		}
	}
	if n < 30 {
		t.Fatalf("only %d loopback routes", n)
	}
	// Refused before anything else: not even the session is consulted.
	if w := doBounded(s, "GET", "/", fetchFrom("cross-site", "no-cors", "image")); w.Body.String() != crossSiteRefusal {
		t.Errorf("no cookie: %d %q", w.Code, w.Body)
	}
}

// pneu open's launch (Sec-Fetch-Site none) and the same URL opened from
// another app (a cross-site navigation) both open; a cross-site
// subresource for it, or a same-site navigation, is refused and leaves
// the nonce unspent.
func TestOpenCrossSite(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		mod  func(*http.Request)
	}{
		{"launch", fetchFrom("none", "navigate", "document")},
		{"from another app", fetchFrom("cross-site", "navigate", "document")},
		{"no fetch metadata", nil},
	} {
		s := newServer(t)
		_, open := startLaunch(t, s)
		if w := doBounded(s, "GET", open, fetchFrom("cross-site", "no-cors", "image")); w.Body.String() != crossSiteRefusal {
			t.Fatalf("%s: image: %d %q", c.name, w.Code, w.Body)
		}
		// Another port of pneu.localhost navigating here: same-site.
		if w := doBounded(s, "GET", open, fetchFrom("same-site", "navigate", "document")); w.Body.String() != crossSiteRefusal {
			t.Fatalf("%s: same-site navigation: %d %q", c.name, w.Code, w.Body)
		}
		var mods []func(*http.Request)
		if c.mod != nil {
			mods = append(mods, c.mod)
		}
		w := doBounded(s, "GET", open, mods...)
		if w.Code != http.StatusFound || len(w.Result().Cookies()) != 1 {
			t.Errorf("%s: %d %v", c.name, w.Code, w.Header())
		}
		if strings.Contains(w.Body.String(), "cross-site") {
			t.Errorf("%s: %q", c.name, w.Body)
		}
	}
}
