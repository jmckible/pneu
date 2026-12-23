package web

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/imgproxy"
	"github.com/jmckible/pneu/internal/imgstore"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/testmail"
)

// imgFetcher stands in for imgproxy's: no test reaches a host. Check
// refuses what isn't https and the listed host; Fetch answers a PNG-looking
// body, or the result set for a URL, held while gate is set.
type imgFetcher struct {
	mu      sync.Mutex
	fetched map[string]int
	result  map[string]imgproxy.Result
	gate    chan struct{}
}

func (f *imgFetcher) Check(u string) string {
	switch {
	case !strings.HasPrefix(u, "https://"):
		return imgproxy.CatRefusedAddress
	case strings.HasPrefix(u, "https://eotrx.substackcdn.com/"):
		return imgproxy.CatRefusedListed
	}
	return imgproxy.CatOK
}

func (f *imgFetcher) Fetch(ctx context.Context, account string, m *imgproxy.MessageBudget, u string) imgproxy.Result {
	f.mu.Lock()
	f.fetched[u]++
	r, ok := f.result[u]
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return imgproxy.Result{Cat: imgproxy.CatBusy}
		}
	}
	if !ok {
		r = imgproxy.Result{Cat: imgproxy.CatOK, Type: "image/png", Body: imgBytes(u)}
	}
	return r
}

func (f *imgFetcher) count(u string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetched[u]
}

func imgBytes(u string) []byte { return append([]byte("\x89PNG\r\n\x1a\n"), u...) }

type imgFixture struct {
	env   testmail.Env
	s     *Server
	f     *imgFetcher
	store *imgstore.Store
	cache string
}

func newImgFixture(t *testing.T) imgFixture {
	t.Helper()
	return imgFixtureWait(t, 300*time.Millisecond)
}

// imgFixtureWait is newImgFixture with an ask waiting that long for the
// fetches it joined.
func imgFixtureWait(t *testing.T, wait time.Duration) imgFixture {
	t.Helper()
	env := testmail.Setup(t)
	s := serverFor(t, env.Accounts)
	f := &imgFetcher{fetched: map[string]int{}, result: map[string]imgproxy.Result{}}
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache", "img")
	st, err := imgstore.New(imgstore.Options{StateDir: filepath.Join(dir, "state", "img"), CacheDir: cache, Fetcher: f, Wait: wait})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	s.Images = st
	return imgFixture{env, s, f, st, cache}
}

const (
	reader     = "issue-112.a8c1f0@send.weekendreader.example"
	readerHref = "https://weekendreader.example/112"
	readerPix  = "https://eotrx.substackcdn.com/open?token=wr8812"
	readerHTTP = "http://images.weekendreader.example/masthead.png"
)

var readerPost = "/img/personal/" + url.PathEscape(reader)

func postImg(s http.Handler, target, body string, mods ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", target, strings.NewReader(body))
	r.Host = host
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+host)
	withCookie(r)
	for _, m := range mods {
		m(r)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

type imgAnswer struct {
	Gen    string            `json:"gen"`
	Images map[string]string `json:"images"`
	Failed map[string]string `json:"failed"`
	More   bool              `json:"more"`
}

func askImg(t *testing.T, s http.Handler, target string, body any) imgAnswer {
	t.Helper()
	b, _ := json.Marshal(body)
	w := postImg(s, target, string(b))
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("POST %s %s: %d %s", target, b, w.Code, w.Body)
	}
	var a imgAnswer
	dec := json.NewDecoder(w.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil || a.Images == nil || a.Failed == nil {
		t.Fatalf("%v: %+v", err, a)
	}
	return a
}

// bodyJSON is /body's answer, every key it carries.
func bodyJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	if w.Code != 200 {
		t.Fatalf("/body: %d %s", w.Code, w.Body)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

type bodyFields struct {
	HTML   string            `json:"html"`
	Gen    string            `json:"gen"`
	State  string            `json:"state"`
	Images map[string]string `json:"images"`
	Failed map[string]string `json:"failed"`
}

func getBody(t *testing.T, s http.Handler, account, id string) bodyFields {
	t.Helper()
	m := bodyJSON(t, do(s, "GET", "/body/"+account+"/"+url.PathEscape(id), withCookie))
	for _, k := range []string{"gen", "state", "images", "failed"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("/body without %s", k)
		}
	}
	var b bodyFields
	raw, _ := json.Marshal(m)
	json.Unmarshal(raw, &b)
	return b
}

func imageReq(r *http.Request) { withCookie(r); r.Header.Set("Sec-Fetch-Dest", "image") }

// A server with no store: both routes 404, /body as it was.
func TestImgNoStore(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	if w := do(s, "GET", "/img/personal/"+strings.Repeat("a", 64)+"/0", imageReq); w.Code != 404 {
		t.Errorf("GET: %d", w.Code)
	}
	if w := postImg(s, readerPost, `{"gen":"`+strings.Repeat("a", 64)+`","urls":[]}`); w.Code != 404 {
		t.Errorf("POST: %d", w.Code)
	}
	m := bodyJSON(t, do(s, "GET", "/body/personal/"+url.PathEscape(reader), withCookie))
	if keys := slices.Sorted(maps.Keys(m)); !slices.Equal(keys, []string{"cids", "hold", "html"}) {
		t.Errorf("/body keys %v", keys)
	}
}

func TestImgLoadAndServe(t *testing.T) {
	t.Parallel()
	fx := newImgFixture(t)
	s := fx.s
	b := getBody(t, s, "personal", reader)
	gen := imgstore.Gen(reader, "body", []byte(b.HTML))
	if b.Gen != gen || b.State != "legacy" || len(b.Images) != 0 || len(b.Failed) != 0 {
		t.Fatalf("/body: %+v", b)
	}
	absent := "https://weekendreader.example/113"
	prefix := "https://weekendreader.example/11"
	a := askImg(t, s, readerPost, map[string]any{"gen": gen, "urls": []string{readerHref, readerPix, readerHTTP, absent, prefix, readerHref}})
	want := imgAnswer{Gen: gen, Images: map[string]string{readerHref: "/img/personal/" + gen + "/0"},
		Failed: map[string]string{readerPix: "final", readerHTTP: "final", absent: "final", prefix: "final"}}
	if fmt.Sprint(a) != fmt.Sprint(want) {
		t.Fatalf("got  %+v\nwant %+v", a, want)
	}
	if fx.f.count(readerHref) != 1 || fx.f.count(readerPix)+fx.f.count(readerHTTP)+fx.f.count(absent)+fx.f.count(prefix) != 0 {
		t.Errorf("fetched %v", fx.f.fetched)
	}
	// /body carries the map, the recorded failures, and not what was
	// answered unrecorded.
	b = getBody(t, s, "personal", reader)
	if fmt.Sprint(b.Images) != fmt.Sprint(want.Images) || fmt.Sprint(b.Failed) != fmt.Sprint(map[string]string{readerPix: "final", readerHTTP: "final"}) {
		t.Errorf("/body after: %+v", b)
	}

	path := a.Images[readerHref]
	w := do(s, "GET", path, imageReq)
	if w.Code != 200 || w.Body.String() != string(imgBytes(readerHref)) || w.Header().Get("Content-Type") != "image/png" ||
		w.Header().Get("Content-Length") != strconv.Itoa(len(imgBytes(readerHref))) || !maps.Equal(pinned(w.Header()), wantHeaders(PolicyPart, CacheNoStore)) {
		t.Fatalf("GET %s: %d %v", path, w.Code, w.Header())
	}
	for _, h := range []string{"Content-Disposition", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified", "Location"} {
		if w.Header().Get(h) != "" {
			t.Errorf("GET carries %s", h)
		}
	}
	if w := do(s, "HEAD", path, imageReq); w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "image/png" {
		t.Errorf("HEAD: %d %v", w.Code, w.Header())
	}
	// Whole, whatever the Range: no part is ever served.
	for _, rng := range []string{"bytes=0-3", "bytes=2-", "bytes=0-1,4-5", "bytes=999-"} {
		w := do(s, "GET", path, func(r *http.Request) { imageReq(r); r.Header.Set("Range", rng) })
		if w.Code != 200 || w.Body.String() != string(imgBytes(readerHref)) || w.Header().Get("Content-Range") != "" {
			t.Errorf("Range %s: %d %v", rng, w.Code, w.Header())
		}
	}
	// Any Sec-Fetch-Dest but image is refused before a file is read.
	for _, dest := range []string{"", "document", "iframe", "empty", "script", "style", "object", "embed", "IMAGE", "image "} {
		w := do(s, "GET", path, func(r *http.Request) {
			withCookie(r)
			if dest != "" {
				r.Header.Set("Sec-Fetch-Dest", dest)
			}
		})
		if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "PNG") {
			t.Errorf("Sec-Fetch-Dest %q: %d", dest, w.Code)
		}
	}
	if w := do(s, "GET", path, func(r *http.Request) { imageReq(r); r.Header.Add("Sec-Fetch-Dest", "document") }); w.Code != http.StatusForbidden {
		t.Errorf("two destinations: %d", w.Code)
	}
	base := "/img/personal/" + gen + "/"
	for _, p := range []string{
		base + "00", base + "+0", base + "0e0", base + "1e0", base + "1", base + "60", base + "-0", base + "%30",
		base + "18446744073709551616", base + "0x0", base + "0.0",
		"/img/personal/" + strings.ToUpper(gen) + "/0", "/img/personal/" + gen[:63] + "/0", "/img/personal/" + gen + "0/0",
		"/img/work/" + gen + "/0", "/img/nobody/" + gen + "/0", "/img/..%2fpersonal/" + gen + "/0", "/img/personal%2f/" + gen + "/0",
		"/img/personal/" + gen + "%2f0/0", "/img/personal/..%2f" + gen[3:] + "/0",
	} {
		if w := do(s, "GET", p, imageReq); w.Code == 200 {
			t.Errorf("%s served", p)
		}
	}
	if w := do(s, "GET", "/img/../personal/"+gen+"/0", imageReq); w.Code == 200 {
		t.Error("a dot segment served")
	}
	// Only a file the committed index names, of the index's size.
	dir := filepath.Join(fx.cache, "personal", gen)
	os.WriteFile(filepath.Join(dir, "5"), imgBytes("x"), 0o600)
	os.WriteFile(filepath.Join(dir, ".tmp-1"), imgBytes("x"), 0o600)
	for _, p := range []string{base + "5", base + ".tmp-1", base + "index.json"} {
		if w := do(s, "GET", p, imageReq); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	os.WriteFile(filepath.Join(dir, "0"), []byte("another size"), 0o600)
	if w := do(s, "GET", path, imageReq); w.Code != 404 {
		t.Errorf("a file of another size: %d", w.Code)
	}
	os.Remove(filepath.Join(dir, "0"))
	if w := do(s, "GET", path, imageReq); w.Code != 404 {
		t.Errorf("a missing file: %d", w.Code)
	}
}

// Both routes on the phone listener (docs/trackers.md 4d, "The phone"):
// GET /img is what it is on the desk, one image destination or a 403,
// the canonical path or a 404, a whole 200 under part-sandbox, never a
// redirect; HEAD and a none navigation reach it no more than any route
// but a page's; POST /img is a phone mutation like /tag. /body sends the
// desk's four fields. Every answer here goes through Checker with Phone
// and through Admit (checkResponses).
func TestImgPhone(t *testing.T) {
	t.Parallel()
	fx := newImgFixture(t)
	s := fx.s
	h := s.PhoneHandler(pairedPhone())
	bodyPath := "/body/personal/" + url.PathEscape(reader)
	desk := bodyJSON(t, do(s, "GET", bodyPath, withCookie))
	phone := bodyJSON(t, phoneGet(h, bodyPath))
	if keys := slices.Sorted(maps.Keys(phone)); !slices.Equal(keys, []string{"cids", "failed", "gen", "hold", "html", "images", "state"}) {
		t.Fatalf("phone /body keys %v", keys)
	}
	for k, v := range desk {
		if string(phone[k]) != string(v) {
			t.Errorf("phone /body %s: %s, the desk's %s", k, phone[k], v)
		}
	}
	var gen string
	json.Unmarshal(phone["gen"], &gen)

	// The POST: the listener's Origin, same-origin, the session.
	post := func(mods ...func(*http.Request)) *httptest.ResponseRecorder {
		return doPhone(h, "POST", readerPost, `{"gen":"`+gen+`","urls":["`+readerHref+`"]}`,
			append([]func(*http.Request){withSession, header("Content-Type", "application/json")}, mods...)...)
	}
	for name, mod := range map[string]func(*http.Request){
		"no Origin":          func(r *http.Request) { r.Header.Del("Origin") },
		"the desk's Origin":  header("Origin", "http://"+host),
		"another Origin":     header("Origin", "https://evil.example"),
		"same-site":          header("Sec-Fetch-Site", "same-site"),
		"cross-site":         header("Sec-Fetch-Site", "cross-site"),
		"none":               header("Sec-Fetch-Site", "none"),
		"no session":         func(r *http.Request) { r.Header.Del("Cookie") },
		"another session":    func(r *http.Request) { r.Header.Del("Cookie"); withPhoneCookie(strings.Repeat("ab", 32))(r) },
		"the desk's session": func(r *http.Request) { r.Header.Del("Cookie"); withCookie(r) },
	} {
		if w := post(mod); w.Code != http.StatusForbidden {
			t.Errorf("phone POST, %s: %d", name, w.Code)
		}
	}
	if fx.f.count(readerHref) != 0 {
		t.Fatal("a refused POST fetched")
	}
	w := post()
	var a imgAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); w.Code != 200 || err != nil || a.Gen != gen || a.Images[readerHref] != "/img/personal/"+gen+"/0" {
		t.Fatalf("phone POST: %d %s", w.Code, w.Body)
	}
	if fx.f.count(readerHref) != 1 {
		t.Errorf("fetched %d", fx.f.count(readerHref))
	}
	// The phone's /body now maps it, as the desk's does.
	var images map[string]string
	json.Unmarshal(bodyJSON(t, phoneGet(h, bodyPath))["images"], &images)
	if images[readerHref] != a.Images[readerHref] {
		t.Errorf("phone /body images %v", images)
	}

	// The GET.
	path := a.Images[readerHref]
	w = phoneGet(h, path, header("Sec-Fetch-Dest", "image"))
	if w.Code != 200 || w.Body.String() != string(imgBytes(readerHref)) || w.Header().Get("Content-Type") != "image/png" ||
		w.Header().Get(PolicyHeader) != string(PolicyPart) {
		t.Fatalf("phone GET %s: %d %v", path, w.Code, w.Header())
	}
	for _, rng := range []string{"bytes=0-3", "bytes=0-1,4-5"} {
		w := phoneGet(h, path, header("Sec-Fetch-Dest", "image"), header("Range", rng))
		if w.Code != 200 || w.Body.String() != string(imgBytes(readerHref)) || w.Header().Get("Content-Range") != "" {
			t.Errorf("phone Range %s: %d %v", rng, w.Code, w.Header())
		}
	}
	for _, dest := range []string{"", "document", "iframe", "empty", "script", "style", "embed"} {
		w := phoneGet(h, path, func(r *http.Request) {
			if dest != "" {
				r.Header.Set("Sec-Fetch-Dest", dest)
			}
		})
		if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "PNG") {
			t.Errorf("phone Sec-Fetch-Dest %q: %d", dest, w.Code)
		}
	}
	// Not the canonical path: 404, as on the desk; an escaped slash in
	// the last segment matches POST /img's pattern and is 405 to a GET;
	// a path the mux would clean answers with a redirect, which the
	// phone's writer refuses (500, no class), so none leaves.
	base := "/img/personal/" + gen + "/"
	for p, code := range map[string]int{
		base + "00": 404, base + "%30": 404, base + "1": 404, base + "0/": 404, base + "0%2f": 404,
		"/img/personal%2f/" + gen + "/0": 404, "/img/personal/" + gen + "%2f0": 405, "/img/Personal/" + gen + "/0": 404,
		"/img/work/" + gen + "/0": 404, "/img/personal/" + gen[:63] + "/0": 404,
		"/img/personal/x/../" + gen + "/0": 500, "/img/../img/personal/" + gen + "/0": 500, "//img/personal/" + gen + "/0": 500,
	} {
		w := phoneGet(h, p, header("Sec-Fetch-Dest", "image"))
		if w.Code != code || w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), "PNG") {
			t.Errorf("phone %s: %d %v, want %d", p, w.Code, w.Header(), code)
		}
	}
	// HEAD reaches only a page, a static file, a part or the Home
	// Screen's two on the phone (phoneHead): not an image, which nothing
	// of ours asks for by HEAD. A none navigation reaches only a page.
	if w := doPhone(h, "HEAD", path, "", withSession, header("Sec-Fetch-Dest", "image")); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("phone HEAD: %d", w.Code)
	}
	if w := phoneGet(h, path, header("Sec-Fetch-Site", "none"), header("Sec-Fetch-Mode", "navigate"), header("Sec-Fetch-Dest", "document")); w.Code != http.StatusForbidden {
		t.Errorf("phone none navigation: %d", w.Code)
	}
	if w := phoneGet(h, path, header("Sec-Fetch-Site", "none"), header("Sec-Fetch-Dest", "image")); w.Code != http.StatusForbidden {
		t.Errorf("phone none image: %d", w.Code)
	}
	for _, site := range []string{"same-site", "cross-site"} {
		if w := phoneGet(h, path, header("Sec-Fetch-Site", site), header("Sec-Fetch-Dest", "image")); w.Code != http.StatusForbidden {
			t.Errorf("phone %s image: %d", site, w.Code)
		}
	}
	if w := doPhone(h, "GET", path, "", header("Sec-Fetch-Dest", "image")); w.Code != http.StatusForbidden {
		t.Errorf("phone GET without the session: %d", w.Code)
	}
}

func TestImgPostRefusals(t *testing.T) {
	t.Parallel()
	fx := newImgFixture(t)
	s := fx.s
	gen := getBody(t, s, "personal", reader).Gen
	other := strings.Repeat("0", 64)
	long := "https://weekendreader.example/" + strings.Repeat("a", 2049-len("https://weekendreader.example/"))
	var many []string
	for i := range 101 {
		many = append(many, fmt.Sprintf("https://weekendreader.example/%d", i))
	}
	manyJSON, _ := json.Marshal(many)
	g := `"gen":"` + gen + `"`
	for body, want := range map[string]int{
		`{` + g + `,"urls":[]}`:                                     200,
		`{` + g + `,"urls":[],"auto":true,"retry":false}`:           200,
		`{"gen":"` + other + `","urls":[]}`:                         http.StatusConflict,
		`{"urls":[]}`:                                               400, // gen is required without a part
		`{` + g + `}`:                                               400, // urls is required
		`{"gen":"` + strings.ToUpper(gen) + `","urls":[]}`:          400,
		`{"gen":"` + gen[:63] + `","urls":[]}`:                      400,
		`{"gen":null,"urls":[]}`:                                    400,
		`{` + g + `,"urls":[],"x":1}`:                               400,
		`{` + g + `,` + g + `,"urls":[]}`:                           400,
		`{` + g + `,"urls":[]} {}`:                                  400,
		`{` + g + `,"urls":[]}x`:                                    400,
		`[]`:                                                        400,
		``:                                                          400,
		`{` + g + `,"urls":null}`:                                   400,
		`{` + g + `,"urls":[1]}`:                                    400,
		`{` + g + `,"urls":[null]}`:                                 400,
		`{` + g + `,"urls":["` + long + `"]}`:                       400,
		`{` + g + `,"urls":` + string(manyJSON) + `}`:               400,
		`{` + g + `,"urls":[],"auto":"yes"}`:                        400,
		`{` + g + `,"urls":[],"retry":1}`:                           400,
		`{` + g + `,"urls":[],"part":"3"}`:                          400,
		`{` + g + `,"urls":[],"part":-1}`:                           400,
		`{` + g + `,"urls":[],"part":1.5}`:                          400,
		`{` + g + `,"urls":[],"part":03}`:                           400,
		`{` + g + `,"urls":[],"part":99999999999}`:                  400,
		`{` + g + `,"urls":["` + strings.Repeat("x", 70000) + `"]}`: http.StatusRequestEntityTooLarge,
	} {
		w := postImg(s, readerPost, body)
		if w.Code != want {
			t.Errorf("%.80s: %d, want %d", body, w.Code, want)
		}
		if want != 200 && (w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get(PolicyHeader) != "data") {
			t.Errorf("%.80s: %v", body, w.Header())
		}
	}
	ok := `{` + g + `,"urls":[]}`
	for _, target := range []string{
		"/img/nobody/" + url.PathEscape(reader), "/img/work/" + url.PathEscape(reader), "/img/personal/nope@example.com",
		"/img/personal/..", "/img/personal/" + url.PathEscape("a/b"), "/img/personal/" + url.PathEscape(reader+"/x"),
		"/img/personal%2f..%2fwork/" + url.PathEscape(reader),
	} {
		if w := postImg(s, target, ok); w.Code == 200 {
			t.Errorf("%s: %d", target, w.Code)
		}
	}
	// A message with no HTML body has no body frame.
	if w := postImg(s, "/img/personal/"+url.PathEscape("lot14-survey-1@larkspur-survey.example"), ok); w.Code != 404 {
		t.Errorf("a text message: %d", w.Code)
	}
	// Mutations: Origin and the session, as every POST.
	if w := postImg(s, readerPost, ok, func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }); w.Code != 403 {
		t.Errorf("another origin: %d", w.Code)
	}
	if w := postImg(s, readerPost, ok, func(r *http.Request) { r.Header.Del("Cookie") }); w.Code != 403 {
		t.Errorf("no session: %d", w.Code)
	}
	if w := do(s, "GET", readerPost, withCookie); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET of the POST route: %d", w.Code)
	}
	if fx.f.count(readerHref) != 0 {
		t.Error("a refused request fetched")
	}
}

// more while a fetch is in flight, which asking again joins; the state
// rules for auto; retry the only thing that restarts a retry failure.
func TestImgPostFlow(t *testing.T) {
	t.Parallel()
	fx := newImgFixture(t)
	s, f := fx.s, fx.f
	gen := getBody(t, s, "personal", reader).Gen
	f.mu.Lock()
	f.gate = make(chan struct{})
	f.mu.Unlock()
	ask := map[string]any{"gen": gen, "urls": []string{readerHref}, "auto": true}
	if a := askImg(t, s, readerPost, ask); !a.More || len(a.Images) != 0 {
		t.Fatalf("in flight: %+v", a)
	}
	if a := askImg(t, s, readerPost, ask); !a.More || f.count(readerHref) != 1 {
		t.Fatalf("asked again: %+v, %d fetches", a, f.count(readerHref))
	}
	f.mu.Lock()
	close(f.gate)
	f.gate = nil
	f.mu.Unlock()
	var a imgAnswer
	for range 20 {
		if a = askImg(t, s, readerPost, ask); !a.More {
			break
		}
	}
	if a.More || a.Images[readerHref] == "" || f.count(readerHref) != 1 {
		t.Fatalf("after: %+v", a)
	}

	// The permit's HTML attachment, a retry failure on it, and auto.
	acct := fx.s.byName["personal"]
	permitID := "lot14-survey-2@larkspur-survey.example"
	m, err := acct.Message(context.Background(), permitID)
	if err != nil {
		t.Fatal(err)
	}
	part := attachmentPart(t, &m, "permit.html")
	partBytes := do(s, "GET", "/part/personal/"+url.PathEscape(permitID)+"/"+strconv.Itoa(part), withCookie).Body.Bytes()
	pgen := imgstore.Gen(permitID, strconv.Itoa(part), partBytes)
	logo, county := "https://tracker.invalid/permit-logo.png", "https://county.example/permits/DW-2026-0412"
	f.mu.Lock()
	f.result[logo] = imgproxy.Result{Cat: "http-5xx"}
	f.mu.Unlock()
	permitPost := "/img/personal/" + url.PathEscape(permitID)
	a = askImg(t, s, permitPost, map[string]any{"part": part, "urls": []string{logo, county}})
	if a.Gen != pgen || a.Failed[logo] != "retry" || a.Images[county] != "/img/personal/"+pgen+"/0" {
		t.Fatalf("part: %+v (gen %s)", a, pgen)
	}
	if w := postImg(s, permitPost, `{"part":`+strconv.Itoa(part)+`,"gen":"`+gen+`","urls":[]}`); w.Code != http.StatusConflict {
		t.Errorf("a part with another generation: %d", w.Code)
	}
	askImg(t, s, permitPost, map[string]any{"part": part, "gen": pgen, "urls": []string{logo}})
	askImg(t, s, permitPost, map[string]any{"part": part, "gen": pgen, "urls": []string{logo}, "auto": true})
	if f.count(logo) != 1 {
		t.Errorf("a retry failure started again without retry: %d", f.count(logo))
	}
	f.mu.Lock()
	delete(f.result, logo)
	f.mu.Unlock()
	a = askImg(t, s, permitPost, map[string]any{"part": part, "gen": pgen, "urls": []string{logo}, "retry": true})
	if f.count(logo) != 2 || a.Images[logo] == "" || len(a.Failed) != 0 {
		t.Errorf("retry: %+v, %d", a, f.count(logo))
	}
	// The Markdown attachment is a frame too.
	survey := "lot14-survey-1@larkspur-survey.example"
	m1, _ := acct.Message(context.Background(), survey)
	md := attachmentPart(t, &m1, "notes.md")
	a = askImg(t, s, "/img/personal/"+url.PathEscape(survey), map[string]any{"part": md, "urls": []string{"https://tracker.invalid/md.png"}})
	if a.Images["https://tracker.invalid/md.png"] == "" {
		t.Errorf("markdown: %+v", a)
	}
	// Parts that aren't an attachment the viewer renders as a frame.
	trip := "5f2e9a10-trip-photos@fastmail.example"
	for _, c := range []struct {
		id   string
		part int
	}{
		{trip, 5},  // the body's own part
		{trip, 6},  // an inline image
		{trip, 8},  // a PDF
		{trip, 9},  // plain text
		{trip, 99}, // none
		{trip, 0},  // none
		{survey, attachmentPart(t, &m1, "measurements.csv")},
		{reader, 1}, // the body, the message's only part
	} {
		w := postImg(s, "/img/personal/"+url.PathEscape(c.id), `{"part":`+strconv.Itoa(c.part)+`,"urls":[]}`)
		if w.Code != 404 {
			t.Errorf("%s part %d: %d", c.id, c.part, w.Code)
		}
	}

	// auto: a state that loads by itself starts; held, pending and
	// scanned start nothing and answer what they have. A message with
	// three URLs, one as written and two entity-decoded.
	share := "sso-plan-share-7Hq2@docs-share.google.com"
	sharePost := "/img/work/" + url.PathEscape(share)
	icon := "https://ssl.gstatic.com/docs/doclist/images/mediatype/icon_1_document_x32.png"
	docP := "https://docs.google.com/document/d/1sSoRoLL0utPlaN4kQ7vXw2Zt9Yb3Cd5Ef6Gh/edit?usp=sharing_eip_se_dm&ts=66f0a1b2"
	docL := "https://docs.google.com/document/d/1sSoRoLL0utPlaN4kQ7vXw2Zt9Yb3Cd5Ef6Gh/edit?usp=sharing_eil_se_dm&ts=66f0a1b2"
	b := getBody(t, s, "work", share)
	sgen := b.Gen
	if b.State != "legacy" {
		t.Fatalf("no start: %+v", b)
	}
	if a := askImg(t, s, sharePost, map[string]any{"gen": sgen, "urls": []string{icon}, "auto": true}); a.Images[icon] == "" {
		t.Fatalf("legacy, auto: %+v", a)
	}
	if err := fx.store.SetStart("work", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	// The fixture's files are written now, after the start: pending.
	if b := getBody(t, s, "work", share); b.State != "pending" || b.Images[icon] == "" {
		t.Fatalf("pending: %+v", b)
	}
	a = askImg(t, s, sharePost, map[string]any{"gen": sgen, "urls": []string{docP, icon}, "auto": true})
	if f.count(docP) != 0 || a.Images[icon] == "" || a.More || len(a.Failed) != 0 {
		t.Errorf("pending, auto: %+v, %d", a, f.count(docP))
	}
	if err := fx.store.Record("work", sgen); err != nil {
		t.Fatal(err)
	}
	if b := getBody(t, s, "work", share); b.State != "scanned" {
		t.Fatalf("scanned: %+v", b)
	}
	askImg(t, s, sharePost, map[string]any{"gen": sgen, "urls": []string{docP}, "auto": true})
	if f.count(docP) != 0 {
		t.Error("scanned, auto: started")
	}
	// A click (no auto) loads whatever the state.
	if a := askImg(t, s, sharePost, map[string]any{"gen": sgen, "urls": []string{docP}}); a.Images[docP] == "" {
		t.Errorf("scanned, a click: %+v", a)
	}
	os.RemoveAll(filepath.Join(fx.cache, "work", sgen))
	if b := getBody(t, s, "work", share); b.State != "evicted" || len(b.Images) != 0 {
		t.Fatalf("evicted: %+v", b)
	}
	if a := askImg(t, s, sharePost, map[string]any{"gen": sgen, "urls": []string{icon}, "auto": true}); a.Images[icon] == "" {
		t.Errorf("evicted, auto: %+v", a)
	}
	// Held: spam or trash, whatever else; /body's maps empty whatever the
	// cache holds, and auto starts nothing.
	fx.env.Account(t, "work").Notmuch(t, "tag", "+trash", "--", testmail.QuoteID(share))
	b = getBody(t, s, "work", share)
	if b.State != "held" || len(b.Images) != 0 || len(b.Failed) != 0 || b.Gen != sgen {
		t.Fatalf("held: %+v", b)
	}
	a = askImg(t, s, sharePost, map[string]any{"gen": sgen, "urls": []string{docL}, "auto": true})
	if f.count(docL) != 0 || a.Images[icon] == "" {
		t.Errorf("held, auto: %+v %d", a, f.count(docL))
	}
	if a := askImg(t, s, sharePost, map[string]any{"gen": sgen, "urls": []string{docL}, "retry": true}); a.Images[docL] == "" {
		t.Errorf("held, the click: %+v", a)
	}
}

// The page's own ask for pending (docs/trackers.md 4d, "What a message's
// state is while its pass runs"): auto starts nothing for pending, so with
// nothing in flight it answers at once with what the index has, and while
// the prefetch pass's fetch for the URL is in flight it joins it, more
// until that returns, and then the map. The handler is 4c's, unchanged.
func TestImgAutoPendingJoins(t *testing.T) {
	t.Parallel()
	share := "sso-plan-share-7Hq2@docs-share.google.com"
	sharePost := "/img/work/" + url.PathEscape(share)
	icon := "https://ssl.gstatic.com/docs/doclist/images/mediatype/icon_1_document_x32.png"
	pending := func(fx imgFixture) bodyFields {
		t.Helper()
		if err := fx.store.SetStart("work", time.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		b := getBody(t, fx.s, "work", share)
		if b.State != "pending" || len(b.Images) != 0 {
			t.Fatalf("pending: %+v", b)
		}
		return b
	}

	// Nothing in flight: an answer at once, nothing started. The wait is
	// a minute here, so an ask that took it can't pass for a slow machine.
	const wait = time.Minute
	idle := imgFixtureWait(t, wait)
	b := pending(idle)
	began := time.Now()
	a := askImg(t, idle.s, sharePost, map[string]any{"gen": b.Gen, "urls": []string{icon}, "auto": true})
	if a.More || len(a.Images) != 0 || len(a.Failed) != 0 || idle.f.count(icon) != 0 || time.Since(began) >= wait {
		t.Fatalf("pending, nothing in flight: %+v, %d fetches, %v", a, idle.f.count(icon), time.Since(began))
	}

	// The pass's fetch in flight, held.
	fx := newImgFixture(t)
	s, f := fx.s, fx.f
	b = pending(fx)
	docP := "https://docs.google.com/document/d/1sSoRoLL0utPlaN4kQ7vXw2Zt9Yb3Cd5Ef6Gh/edit?usp=sharing_eip_se_dm&ts=66f0a1b2"
	f.mu.Lock()
	f.gate = make(chan struct{})
	f.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- fx.store.Prefetch(context.Background(), "work", b.Gen, b.HTML, []string{icon}) }()
	for i := 0; f.count(icon) == 0; i++ {
		if i > 200 {
			t.Fatal("the pass never fetched")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if b := getBody(t, s, "work", share); b.State != "pending" {
		t.Fatalf("mid-pass: %+v", b)
	}
	a = askImg(t, s, sharePost, map[string]any{"gen": b.Gen, "urls": []string{icon, docP}, "auto": true})
	if !a.More || len(a.Images) != 0 || f.count(icon) != 1 || f.count(docP) != 0 {
		t.Fatalf("pending, the pass in flight: %+v, %d and %d fetches", a, f.count(icon), f.count(docP))
	}
	f.mu.Lock()
	close(f.gate)
	f.gate = nil
	f.mu.Unlock()
	for i := 0; ; i++ {
		if a = askImg(t, s, sharePost, map[string]any{"gen": b.Gen, "urls": []string{icon, docP}, "auto": true}); !a.More {
			break
		}
		if i > 20 {
			t.Fatal("more for ever")
		}
	}
	if a.Images[icon] != "/img/work/"+b.Gen+"/0" || f.count(icon) != 1 || f.count(docP) != 0 {
		t.Fatalf("after the pass's fetch: %+v, %d and %d fetches", a, f.count(icon), f.count(docP))
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if b := getBody(t, s, "work", share); b.State != "scanned" || b.Images[icon] == "" {
		t.Errorf("after the pass: %+v", b)
	}
}

// attachmentPart is the part number the thread page lists name under.
func attachmentPart(t *testing.T, m *notmuch.Message, name string) int {
	t.Helper()
	for _, a := range analyze(m).Attachments {
		if a.Name == name {
			return a.Part
		}
	}
	t.Fatalf("no attachment %s", name)
	return 0
}
