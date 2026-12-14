package phonelab

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newLab(t *testing.T) (*Lab, *httptest.Server, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	l, err := New(&out, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(l.Handler())
	t.Cleanup(srv.Close)
	return l, srv, &out
}

func get(t *testing.T, url string) (*http.Response, []byte) {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, b
}

// manifest reads the SHELL the worker script was given.
func manifest(t *testing.T, script []byte) Manifest {
	t.Helper()
	_, rest, ok := strings.Cut(string(script), "const SHELL = ")
	if !ok {
		t.Fatal("worker.js has no SHELL")
	}
	line, _, _ := strings.Cut(rest, ";\n")
	var m Manifest
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("SHELL: %v", err)
	}
	return m
}

// The worker serves only bytes whose hash it was given, so the hashes it
// is given must be the bytes the server sends: all of them, or its install
// fails.
func TestManifestNamesWhatIsServed(t *testing.T) {
	l, srv, _ := newLab(t)
	res, script := get(t, srv.URL+"/local/worker.js")
	if got := res.Header.Get("Content-Security-Policy"); got != workerCSP {
		t.Errorf("worker CSP = %q", got)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("worker Cache-Control = %q", got)
	}
	m := manifest(t, script)
	if m.Version != 1 || len(m.Files) != 4 || m.CSP != pageCSP {
		t.Fatalf("manifest = version %d, %d files, csp %q", m.Version, len(m.Files), m.CSP)
	}
	for key, f := range m.Files {
		res, body := get(t, srv.URL+key)
		if res.StatusCode != 200 || sum(body) != f.SHA256 {
			t.Errorf("%s: status %d, hash differs from the manifest's", key, res.StatusCode)
		}
		if got := res.Header.Get("Content-Type"); got != f.Type {
			t.Errorf("%s: type %q, manifest %q", key, got, f.Type)
		}
		if got := res.Header.Values("Set-Cookie"); len(got) != 1 || !strings.HasPrefix(got[0], labCookie+"=1; ") {
			t.Errorf("%s: Set-Cookie %q, want only the lab's own", key, got)
		}
	}

	// A new version is new worker bytes and a new document; a bad one has
	// exactly one file that isn't what the manifest says.
	l.Command("shell bad")
	_, script2 := get(t, srv.URL+"/local/worker.js")
	m2 := manifest(t, script2)
	if m2.Version != 2 || m2.Files["/local/"].SHA256 == m.Files["/local/"].SHA256 {
		t.Fatalf("shell bad: version %d, document unchanged", m2.Version)
	}
	var off []string
	for key, f := range m2.Files {
		if res, body := get(t, srv.URL+key); sum(body) != f.SHA256 {
			off = append(off, key)
			if res.Header.Get("Cache-Control") == pinned {
				t.Errorf("%s: the broken file is pinned", key)
			}
		}
	}
	if len(off) != 1 || !strings.HasPrefix(off[0], "/static/local.js?") {
		t.Errorf("shell bad: files off their hash = %v", off)
	}
	l.Command("shell")
	_, script3 := get(t, srv.URL+"/local/worker.js")
	for key, f := range manifest(t, script3).Files {
		if _, body := get(t, srv.URL+key); sum(body) != f.SHA256 {
			t.Errorf("shell: %s is off its hash", key)
		}
	}
}

func TestCacheRules(t *testing.T) {
	l, srv, _ := newLab(t)
	for path, want := range map[string]string{
		"/":                              "no-store",
		"/online/":                       "no-store",
		"/local/":                        "no-store",
		"/thread/":                       "no-store",
		"/local/app.webmanifest":         "no-store",
		"/swr/thread/":                   "no-store",
		"/data/rows.json":                "no-store",
		"/swr/":                          "private, max-age=0, stale-while-revalidate=604800",
		l.assets["lab.js"].url("lab.js"): pinned,
		"/static/lab.js":                 "no-cache",
		"/static/lab.js?v=0000":          "no-cache",
	} {
		res, _ := get(t, srv.URL+path)
		if res.StatusCode != 200 || res.Header.Get("Cache-Control") != want {
			t.Errorf("%s: status %d, Cache-Control %q, want %q", path, res.StatusCode, res.Header.Get("Cache-Control"), want)
		}
	}
	for _, path := range []string{"/online/x", "/local/x", "/static/nope.js", "/lab/t"} {
		if res, _ := get(t, srv.URL+path); res.StatusCode == 200 {
			t.Errorf("%s answered 200", path)
		}
	}
	// The local document carries no rows; the online one carries them all.
	_, local := get(t, srv.URL+"/local/")
	_, online := get(t, srv.URL+"/online/")
	if strings.Contains(string(local), `class="row`) || strings.Count(string(online), `class="row`) != RowCount {
		t.Error("rows: the shell has some, or the online page not all")
	}
}

func TestBumpChangesTheFirstRow(t *testing.T) {
	l, srv, _ := newLab(t)
	read := func() (int, string) {
		_, b := get(t, srv.URL+"/data/rows.json")
		var j struct {
			Gen  int
			Rows []Row
		}
		if err := json.Unmarshal(b, &j); err != nil || len(j.Rows) != RowCount {
			t.Fatalf("rows.json: %v, %d rows", err, len(j.Rows))
		}
		return j.Gen, j.Rows[0].Subject
	}
	g1, s1 := read()
	l.Command("bump")
	g2, s2 := read()
	if g2 != g1+1 || s1 == s2 {
		t.Errorf("bump: gen %d to %d, subject %q to %q", g1, g2, s1, s2)
	}
}

func TestModes(t *testing.T) {
	l, srv, _ := newLab(t)
	l.Command("slow 150ms")
	start := time.Now()
	get(t, srv.URL+"/data/rows.json")
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Errorf("slow 150ms answered in %v", d)
	}

	l.Command("hang")
	done := make(chan struct{})
	go func() {
		defer close(done)
		res, err := http.Get(srv.URL + "/online/")
		if err == nil {
			res.Body.Close()
		}
	}()
	select {
	case <-done:
		t.Fatal("hang answered")
	case <-time.After(200 * time.Millisecond):
	}
	l.Command("ok")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ok didn't release a hung request")
	}
	if got := l.Command("slow never"); !strings.HasPrefix(got, "slow takes") {
		t.Errorf("slow never: %q", got)
	}
}

func post(t *testing.T, url, site, body string) int {
	t.Helper()
	req, err := http.NewRequest("POST", url+"/lab/t", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if site != "" {
		req.Header.Set("Sec-Fetch-Site", site)
	}
	// A header that must never be written down.
	req.Header.Set("Cookie", "__Host-pneu-phone=secretsecretsecret")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func TestResults(t *testing.T) {
	l, srv, out := newLab(t)
	good := Result{ID: "abc123", Variant: "local", At: 1797300000000, Type: "navigate", Standalone: true, Controlled: true,
		Shell: 1, Gen: -1, Source: "idb", Age: 40, ConnectStart: -1, SecureStart: -1, ConnectEnd: -1, RequestStart: 2,
		ResponseStart: 5, ResponseEnd: 6, WorkerStart: 1, Interactive: 30, DCL: 41, FCP: 60, Rows: 52, Painted: 70,
		Transfer: 0, Fresh: 900, FreshResult: "same", Update: "none", Final: true}
	enc := func(rs ...Result) string {
		b, err := json.Marshal(rs)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if code := post(t, srv.URL, "same-origin", enc(good)); code != http.StatusNoContent {
		t.Fatalf("a good result: %d", code)
	}
	var got logged
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &got); err != nil || got.Result != good || got.Mode != "ok" {
		t.Fatalf("logged %s (%v)", out.String(), err)
	}
	if strings.Contains(out.String(), "secret") {
		t.Fatal("a request header reached the results")
	}

	out.Reset()
	bad := func(change func(*Result)) string {
		r := good
		change(&r)
		return enc(r)
	}
	many := make([]Result, maxResults+1)
	for i := range many {
		many[i] = good
	}
	for name, c := range map[string]struct {
		site, body string
		want       int
	}{
		"cross-site":     {"cross-site", enc(good), 403},
		"same-site":      {"same-site", enc(good), 403},
		"no site":        {"", enc(good), 403},
		"unknown field":  {"same-origin", `[{"id":"a","variant":"local","at":1,"note":"x"}]`, 400},
		"not an array":   {"same-origin", `{"id":"a"}`, 400},
		"empty":          {"same-origin", `[]`, 400},
		"too many":       {"same-origin", enc(many...), 400},
		"trailing":       {"same-origin", enc(good) + enc(good), 400},
		"a variant":      {"same-origin", bad(func(r *Result) { r.Variant = "<b>" }), 400},
		"an id":          {"same-origin", bad(func(r *Result) { r.ID = "a b\n" }), 400},
		"a source":       {"same-origin", bad(func(r *Result) { r.Source = "elsewhere" }), 400},
		"a time":         {"same-origin", bad(func(r *Result) { r.Rows = maxMillis + 1 }), 400},
		"a negative":     {"same-origin", bad(func(r *Result) { r.DCL = -2 }), 400},
		"no clock":       {"same-origin", bad(func(r *Result) { r.At = 0 }), 400},
		"an update word": {"same-origin", bad(func(r *Result) { r.Update = "maybe" }), 400},
		"a fetcher":      {"same-origin", bad(func(r *Result) { r.By = "<script>" }), 400},
		"oversize":       {"same-origin", "[" + strings.Repeat(" ", maxBody) + enc(good)[1:], 400},
	} {
		if code := post(t, srv.URL, c.site, c.body); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
	}
	if out.Len() != 0 {
		t.Errorf("a refused result was written: %s", out.String())
	}

	// A note marks the file; anything but plain words is refused.
	if got := l.Command("note wifi cold"); got != "noted" || !strings.Contains(out.String(), `"note":"wifi cold"`) {
		t.Errorf("note: %q, %s", got, out.String())
	}
	out.Reset()
	if got := l.Command(`note "quoted"`); got == "noted" || out.Len() != 0 {
		t.Errorf("a note with quotes: %q, %s", got, out.String())
	}
}

// A kept copy says what fetched it, in one of four words whatever the
// request's headers held.
func TestAskedBy(t *testing.T) {
	_, srv, _ := newLab(t)
	for _, c := range []struct{ mode, why, want string }{
		{"navigate", "", "launch"},
		{"navigate", "timer", "launch"},
		{"cors", "timer", "timer"},
		{"same-origin", "hide", "hide"},
		{"", "", "other"},
		{"cors", `"><script>`, "other"},
	} {
		req, _ := http.NewRequest("GET", srv.URL+"/swr/", nil)
		if c.mode != "" {
			req.Header.Set("Sec-Fetch-Mode", c.mode)
		}
		if c.why != "" {
			req.Header.Set("X-Lab-Why", c.why)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if !strings.Contains(string(b), `data-by="`+c.want+`"`) {
			t.Errorf("mode %q why %q: the page doesn't say %q", c.mode, c.why, c.want)
		}
	}
	// The shell is the same bytes whoever asks: it carries no such word.
	if _, b := get(t, srv.URL+"/local/"); strings.Contains(string(b), "data-by") {
		t.Error("the shell says who fetched it")
	}
}

// The trace says what a request carried in a few fixed shapes, and never
// a header's value beyond a short lowercase word.
func TestTraceMeta(t *testing.T) {
	l, srv, _ := newLab(t)
	var trace bytes.Buffer
	l.Trace = &trace
	req, _ := http.NewRequest("GET", srv.URL+"/local/app.webmanifest", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Mode", "Evil Value\"")
	req.Header.Set("Service-Worker", "script")
	req.Header.Set("Cookie", "__Host-pneu-phone=secretsecret; "+labCookie+"=1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	got := trace.String()
	if !strings.Contains(got, "GET /local/app.webmanifest  site=same-origin mode=other dest=- sw=script cookie\n") {
		t.Errorf("trace = %q", got)
	}
	if strings.Contains(got, "secret") || strings.Contains(got, "Evil") {
		t.Errorf("a header's value reached the trace: %q", got)
	}
	trace.Reset()
	get(t, srv.URL+"/online/")
	if !strings.Contains(trace.String(), "GET /online/{$}  site=- mode=- dest=- sw=- no-cookie\n") {
		t.Errorf("trace = %q", trace.String())
	}
}
