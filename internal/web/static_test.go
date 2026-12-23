package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// pinnedURL is the URL base.html's static func gives name.
func pinnedURL(t *testing.T, name string) string {
	t.Helper()
	u, err := staticURL(name)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// staticBytes is the file name as embedded.
func staticBytes(t *testing.T, name string) []byte {
	t.Helper()
	files, err := staticTable()
	if err != nil {
		t.Fatal(err)
	}
	f, ok := files[name]
	if !ok {
		t.Fatalf("no static %s", name)
	}
	return f.raw
}

// A URL naming the file's current hash is pinned on 200, 304 and HEAD;
// any other query, a range, a missing file and the SVG keep the route's
// rule.
func TestStaticPinned(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	app := pinnedURL(t, "app.js")
	if !regexp.MustCompile(`^/static/app\.js\?v=[0-9a-f]{16}$`).MatchString(app) {
		t.Fatalf("pinned URL %q", app)
	}
	v := strings.TrimPrefix(app, "/static/app.js?v=")
	tag := do(s, "GET", app, withCookie).Header().Get("ETag")
	with := func(k, val string) func(*http.Request) {
		return func(r *http.Request) { withCookie(r); r.Header.Set(k, val) }
	}
	for _, c := range []struct {
		name, method, target string
		mod                  func(*http.Request)
		status               int
		cache                CacheRule
	}{
		{"pinned", "GET", app, withCookie, 200, CachePinned},
		{"pinned HEAD", "HEAD", app, withCookie, 200, CachePinned},
		{"pinned 304", "GET", app, with("If-None-Match", tag), 304, CachePinned},
		{"a range is never pinned", "GET", app, with("Range", "bytes=0-9"), 206, CacheRevalidate},
		{"pinned, unsatisfiable range", "GET", app, with("Range", "bytes=99999999-"), 416, CacheRevalidate},
		{"no v", "GET", "/static/app.js", withCookie, 200, CacheRevalidate},
		{"no v, 304", "GET", "/static/app.js", with("If-None-Match", tag), 304, CacheRevalidate},
		{"wrong v", "GET", "/static/app.js?v=0000000000000000", withCookie, 200, CacheRevalidate},
		{"another file's v", "GET", "/static/app.js?v=" + strings.TrimPrefix(pinnedURL(t, "tube.js"), "/static/tube.js?v="), withCookie, 200, CacheRevalidate},
		{"two v", "GET", app + "&v=" + v, withCookie, 200, CacheRevalidate},
		{"empty v", "GET", "/static/app.js?v=", withCookie, 200, CacheRevalidate},
		{"missing file", "GET", "/static/nope.js?v=" + v, withCookie, 404, CacheRevalidate},
		{"favicon with a v", "GET", "/static/favicon.svg?v=" + v, withCookie, 200, CacheRevalidate},
	} {
		w := do(s, c.method, c.target, c.mod)
		if w.Code != c.status || w.Header().Get("Cache-Control") != string(c.cache) {
			t.Errorf("%s: %d %q, want %d %q", c.name, w.Code, w.Header().Get("Cache-Control"), c.status, c.cache)
		}
	}
	if w := do(s, "GET", "/static/favicon.svg?v="+v, withCookie); w.Header().Get(PolicyHeader) != string(PolicyStaticSVG) {
		t.Errorf("favicon: %v", w.Header())
	}
	if _, err := staticURL("favicon.svg"); err == nil {
		t.Error("the SVG has a pinned URL")
	}
	if _, err := staticURL("nope.js"); err == nil {
		t.Error("a missing file has a pinned URL")
	}
	// The writer decides, not the handler: a pinned response off a
	// Versioned route, or one carrying Clear-Site-Data, gets its route's
	// rule.
	for _, c := range []struct {
		name      string
		versioned bool
		clearSite bool
		want      CacheRule
	}{
		{"versioned", true, false, CachePinned},
		{"not versioned", false, false, CacheRevalidate},
		{"with Clear-Site-Data", true, true, CacheRevalidate},
	} {
		rec := httptest.NewRecorder()
		pw := &policyWriter{ResponseWriter: rec, r: httptest.NewRequest("GET", "/x", nil), clearSite: c.clearSite,
			route: &Route{Method: "GET", Pattern: "/x", Versioned: c.versioned, Cache: CacheRevalidate}}
		pinResponse(pw)
		pw.Header().Set("Content-Type", "text/plain")
		pw.WriteHeader(http.StatusOK)
		if got := rec.Header().Get("Cache-Control"); got != string(c.want) {
			t.Errorf("writer, %s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Every /static/ URL a page names is pinned but the favicon, and answers
// pinned: the desk's list and thread, and the phone's.
func TestPagesNamePinnedStatic(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	thread := threadURL(t, s, "/", "Cabin weekend")
	ph := s.PhoneHandler(pairedPhone())
	staticRE := regexp.MustCompile(`"(/static/[^"]*)"`)
	for _, c := range []struct {
		name  string
		page  string
		fetch func(string) http.Header
	}{
		{"desk list", getOK(t, s, "/"), func(u string) http.Header { return do(s, "GET", u, withCookie).Header() }},
		{"desk thread", getOK(t, s, thread), func(u string) http.Header { return do(s, "GET", u, withCookie).Header() }},
		{"phone list", phoneGet(ph, "/", navigate).Body.String(), func(u string) http.Header { return phoneGet(ph, u).Header() }},
		{"phone thread", phoneGet(ph, thread, navigate).Body.String(), func(u string) http.Header { return phoneGet(ph, u).Header() }},
	} {
		urls := staticRE.FindAllStringSubmatch(c.page, -1)
		if len(urls) < 10 {
			t.Fatalf("%s: %d static URLs", c.name, len(urls))
		}
		for _, m := range urls {
			u := m[1]
			h := c.fetch(u)
			if u == "/static/favicon.svg" {
				if h.Get("Cache-Control") != string(CacheRevalidate) || h.Get(PolicyHeader) != string(PolicyStaticSVG) {
					t.Errorf("%s: favicon %v", c.name, h)
				}
				continue
			}
			name, _, _ := strings.Cut(strings.TrimPrefix(u, "/static/"), "?")
			if u != pinnedURL(t, name) || h.Get("Cache-Control") != string(CachePinned) {
				t.Errorf("%s: %s answered %q", c.name, u, h.Get("Cache-Control"))
			}
		}
	}
}

// gzip goes to a GET or HEAD that takes it and asks no range, under its
// own ETag; every answer for a file with a gzip form varies on
// Accept-Encoding.
func TestStaticGzip(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	app := pinnedURL(t, "app.js")
	raw := staticBytes(t, "app.js")
	with := func(kv ...string) func(*http.Request) {
		return func(r *http.Request) {
			withCookie(r)
			for i := 0; i+1 < len(kv); i += 2 {
				r.Header.Set(kv[i], kv[i+1])
			}
		}
	}
	gz := do(s, "GET", app, with("Accept-Encoding", "br, gzip;q=0.5"))
	gzTag := gz.Header().Get("ETag")
	if gz.Code != 200 || gz.Header().Get("Content-Encoding") != "gzip" || gz.Header().Get("Vary") != "Accept-Encoding" ||
		!regexp.MustCompile(`^"[0-9a-f]{32}-gz"$`).MatchString(gzTag) || gz.Header().Get("Cache-Control") != string(CachePinned) ||
		gz.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || gz.Body.Len() >= len(raw) {
		t.Fatalf("gzip: %d %v (%d bytes)", gz.Code, gz.Header(), gz.Body.Len())
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(zr); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("the gzip body isn't the file: %v", err)
	}
	id := do(s, "GET", app, withCookie)
	idTag := id.Header().Get("ETag")
	if id.Code != 200 || id.Header().Get("Content-Encoding") != "" || id.Header().Get("Vary") != "Accept-Encoding" || !bytes.Equal(id.Body.Bytes(), raw) {
		t.Fatalf("identity: %d %v", id.Code, id.Header())
	}
	if !regexp.MustCompile(`^"[0-9a-f]{32}"$`).MatchString(idTag) || idTag == gzTag || strings.TrimSuffix(gzTag, `-gz"`) == strings.TrimSuffix(idTag, `"`) {
		t.Fatalf("ETags %s and %s", idTag, gzTag)
	}
	for _, c := range []struct {
		name string
		mod  func(*http.Request)
		code int
		gzip bool
	}{
		{"q=0", with("Accept-Encoding", "gzip;q=0"), 200, false},
		{"q=0.000", with("Accept-Encoding", "gzip; q=0.000, identity"), 200, false},
		{"another coding", with("Accept-Encoding", "br, deflate"), 200, false},
		{"upper case", with("Accept-Encoding", "GZIP"), 200, true},
		{"a range", with("Accept-Encoding", "gzip", "Range", "bytes=0-9"), 206, false},
		{"HEAD", with("Accept-Encoding", "gzip"), 200, true},
		{"gzip's tag, gzip asked", with("Accept-Encoding", "gzip", "If-None-Match", gzTag), 304, false},
		{"identity's tag, identity asked", with("If-None-Match", idTag), 304, false},
		{"identity's tag, gzip asked", with("Accept-Encoding", "gzip", "If-None-Match", idTag), 200, true},
	} {
		method := "GET"
		if c.name == "HEAD" {
			method = "HEAD"
		}
		w := do(s, method, app, c.mod)
		if w.Code != c.code || (w.Header().Get("Content-Encoding") == "gzip") != c.gzip || w.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s: %d %v", c.name, w.Code, w.Header())
		}
	}
	// A file gzip wouldn't shrink, or that isn't .js, .css or .svg, has
	// one form and no Vary.
	if w := do(s, "GET", "/static/PURIFY_VERSION", with("Accept-Encoding", "gzip")); w.Code != 200 || w.Header().Get("Content-Encoding") != "" || w.Header().Get("Vary") != "" {
		t.Errorf("PURIFY_VERSION: %d %v", w.Code, w.Header())
	}
	files, _ := staticTable()
	for name, f := range files {
		if f.gz != nil && len(f.gz) >= len(f.raw) {
			t.Errorf("%s: a gzip form no smaller", name)
		}
	}
	if files["app.css"].gz == nil || files["favicon.svg"].gz == nil {
		t.Error("app.css or the favicon has no gzip form")
	}
}

func TestAcceptsGzip(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{
		"":                     false,
		"gzip":                 true,
		"gzip, deflate, br":    true,
		"br;q=1.0, gzip;q=0.1": true,
		" GZip ; Q=1":          true,
		"gzip;q=0":             false,
		"gzip;q=0.0":           false,
		"gzip;q=nope":          false,
		"x-gzip":               false,
		"*":                    false,
		"identity":             false,
	} {
		if got := acceptsGzip([]string{v}); got != want {
			t.Errorf("%q: %v", v, got)
		}
	}
}
