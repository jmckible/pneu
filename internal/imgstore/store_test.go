package imgstore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/cputest"
	"github.com/jmckible/pneu/internal/imgproxy"
)

// fake is the fetcher the tests use: no test reaches a host. A URL's
// Check answer and Fetch result are set per URL (ok and a PNG-looking body
// otherwise); gate, while set, holds every Fetch until it closes.
type fake struct {
	mu      sync.Mutex
	check   map[string]string
	result  map[string]imgproxy.Result
	gate    chan struct{}
	gated   map[string]bool // nil: gate holds every URL
	fetched map[string]int
	budgets []*imgproxy.MessageBudget
}

func newFake() *fake {
	return &fake{check: map[string]string{}, result: map[string]imgproxy.Result{}, fetched: map[string]int{}}
}

func (f *fake) Check(u string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.check[u]; ok {
		return c
	}
	return imgproxy.CatOK
}

func (f *fake) Fetch(ctx context.Context, account string, m *imgproxy.MessageBudget, u string) imgproxy.Result {
	f.mu.Lock()
	f.fetched[u]++
	f.budgets = append(f.budgets, m)
	gate := f.gate
	if f.gated != nil && !f.gated[u] {
		gate = nil
	}
	r, ok := f.result[u]
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return imgproxy.Result{Cat: imgproxy.CatBusy}
		}
	}
	if !ok {
		r = imgproxy.Result{Cat: imgproxy.CatOK, Type: "image/png", Body: pngOf(u)}
	}
	return r
}

func (f *fake) count(u string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetched[u]
}

func (f *fake) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.fetched {
		n += c
	}
	return n
}

// hold gates urls, or every URL with none.
func (f *fake) hold(urls ...string) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gate = make(chan struct{})
	f.gated = nil
	if len(urls) > 0 {
		f.gated = map[string]bool{}
		for _, u := range urls {
			f.gated[u] = true
		}
	}
	return f.gate
}

func (f *fake) set(u string, r imgproxy.Result) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.result[u] = r
}

func pngOf(u string) []byte { return append([]byte("\x89PNG\r\n\x1a\n"), u...) }

type dirs struct{ state, cache string }

func newDirs(t *testing.T) dirs {
	d := t.TempDir()
	return dirs{filepath.Join(d, "state", "pneu", "img"), filepath.Join(d, "cache", "pneu", "img")}
}

func open(t *testing.T, d dirs, f *fake, mod ...func(*Options)) *Store {
	t.Helper()
	o := Options{StateDir: d.state, CacheDir: d.cache, Fetcher: f, Wait: time.Minute}
	for _, m := range mod {
		m(&o)
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

const acct = "work"

// page is a frame's content naming urls as image sources.
func page(urls ...string) string {
	var b strings.Builder
	for _, u := range urls {
		fmt.Fprintf(&b, "<img src=\"%s\">\n", u)
	}
	return b.String()
}

func ask(content string, urls ...string) Ask {
	return Ask{Account: acct, Gen: Gen("m@example.com", "body", []byte(content)), Content: content, URLs: urls, Start: true}
}

func load(t *testing.T, s *Store, a Ask) Answer {
	t.Helper()
	ans, err := s.Load(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	return ans
}

// idle waits until nothing holds a generation: a fetch's worker answers
// before it lets go, and a load while it holds one reads nothing.
func idle(t *testing.T, s *Store) {
	t.Helper()
	if !poll(t, "no generation held", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.gens) == 0
	}) {
		t.FailNow()
	}
}

// poll waits for a state no channel announces.
func poll(t *testing.T, what string, cond func() bool) bool {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Errorf("never: %s", what)
			return false
		}
	}
	return true
}

// waitsForLock says a goroutine is waiting for a mutex that fn, a method of
// Store, takes itself, not in anything it calls: run's first and State's
// only one is its generation's. Only the stack tells: a mutex can't be
// asked, and a synctest bubble doesn't count the wait as one.
func waitsForLock(fn string) bool {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		head, frames, _ := strings.Cut(g, "\n")
		if !strings.Contains(head, "[sync.Mutex.Lock") {
			continue
		}
		for frame := range strings.SplitSeq(frames, "\n") {
			if strings.HasPrefix(frame, "\t") || strings.HasPrefix(frame, "sync.") || strings.HasPrefix(frame, "internal/sync.") {
				continue // where a call is, and the mutex's own
			}
			if strings.Contains(frame, "/internal/imgstore.(*Store)."+fn+"(") {
				return true
			}
			break
		}
	}
	return false
}

func readIndexFile(t *testing.T, s *Store, gen string) *index {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.genDir(acct, gen), indexName))
	if err != nil {
		t.Fatal(err)
	}
	ix, err := parseIndex(b)
	if err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return ix
}

func TestGenAndNames(t *testing.T) {
	g := Gen("m@x", "body", []byte("<p>"))
	if !ValidGen(g) || g != Gen("m@x", "body", []byte("<p>")) {
		t.Fatal(g)
	}
	for _, other := range []string{Gen("m@y", "body", []byte("<p>")), Gen("m@x", "3", []byte("<p>")), Gen("m@x", "body", []byte("<p> "))} {
		if other == g {
			t.Error("a different frame, the same generation")
		}
	}
	for _, bad := range []string{"", strings.ToUpper(g), g[:63], g + "0", "..", strings.Repeat("g", 64), g[:62] + "%2f"} {
		if ValidGen(bad) {
			t.Errorf("ValidGen(%q)", bad)
		}
	}
	for s, want := range map[string]int{"0": 0, "1": 1, "9": 9, "10": 10, "59": 59} {
		if n, ok := ParseN(s); !ok || n != want {
			t.Errorf("ParseN(%q) = %d %v", s, n, ok)
		}
	}
	for _, s := range []string{"", "00", "01", "+1", "-1", "1e0", "60", "99", "100", "18446744073709551616", " 1", "1 ", "0x1", "١"} {
		if _, ok := ParseN(s); ok {
			t.Errorf("ParseN(%q) accepted", s)
		}
	}
}

func TestOccurs(t *testing.T) {
	const u = "https://cdn.example.com/a.png"
	for _, c := range []struct {
		text string
		want bool
	}{
		{u, true},
		{`<img src="` + u + `">`, true},
		{`<img src='` + u + `'>`, true},
		{`<div style="background:url(` + u + `)">`, true},
		{"<img srcset=\"" + u + " 2x\">", true},
		{"<img srcset=\"" + u + "\t2x\">", true},
		{"x\n" + u + "\ny", true},
		{"x\f" + u + "\ry", true},
		{`<a href="` + u + `">`, true}, // an href's URL: accepted, as designed
		{`<img src=` + u + `>`, false}, // unquoted: '=' before, '>' after
		{`<img srcset="` + u + `,https://cdn.example.com/b.png 2x">`, false},
		{`<img src="` + u + `?v=2">`, false}, // a prefix of a longer URL
		{`<img src="` + u + `.webp">`, false},
		{`<img src="x` + u + `">`, false},
		{`<img src="` + strings.TrimSuffix(u, ".png") + `">`, false},
		{"", false},
	} {
		if got := occurs(c.text, u); got != c.want {
			t.Errorf("occurs(%q) = %v", c.text, got)
		}
	}
	// A refused occurrence before an accepted one: the scan goes on.
	if !occurs(`x`+u+`" "`+u+`"`, u) {
		t.Error("the second occurrence missed")
	}
	// Overlapping candidates: periodic text and URL, linear all the same.
	per := "https://a.example/"
	long := strings.Repeat(per, 100)
	text := strings.Repeat(per, 200000)
	late := strings.Repeat("a", 1800) + "b" // every start in a run of a's fails only at its end
	cputest.Within(t, 2*time.Second, func() {
		for _, c := range []struct {
			text, u string
			want    bool
		}{
			{text, long, false}, // no delimiter
			{text + `"` + long + `"`, long, true},
			{strings.Repeat("a", 1<<20) + late, late, false},
		} {
			ok, steps := occursSteps(c.text, c.u)
			if ok != c.want {
				t.Errorf("periodic text: %v, want %v", ok, c.want)
			}
			// Each step takes a byte or gives back a match of one.
			if most := 2 * (len(c.text) + len(c.u)); steps > most {
				t.Errorf("periodic text: %d steps, want at most %d", steps, most)
			}
		}
	})
}

// The Load path's occurrence: as written or with entities decoded once,
// never twice; one that doesn't occur is answered final and not recorded.
func TestLoadOccurrence(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	plain := "https://cdn.example.com/a.png?x=1&y=2"
	content := `<img src="https://cdn.example.com/a.png?x=1&amp;y=2">` +
		`<img src="https://cdn.example.com/b.png?x=1&amp;amp;y=2">` +
		`<style>.x{background:url(https://cdn.example.com/c.png?q=1&amp;r=2)}</style>`
	twice := "https://cdn.example.com/b.png?x=1&y=2"
	asWritten := "https://cdn.example.com/c.png?q=1&amp;r=2"
	absent := "https://cdn.example.com/d.png"
	prefix := "https://cdn.example.com/a.png"
	a := ask(content, plain, twice, asWritten, absent, prefix)
	ans := load(t, s, a)
	if _, ok := ans.Images[plain]; !ok {
		t.Errorf("entity-decoded URL not loaded: %+v", ans)
	}
	if _, ok := ans.Images[asWritten]; !ok {
		t.Errorf("URL as written not loaded: %+v", ans)
	}
	for _, u := range []string{twice, absent, prefix} {
		if ans.Failed[u] != Final || f.count(u) != 0 {
			t.Errorf("%s: %q, fetched %d", u, ans.Failed[u], f.count(u))
		}
	}
	ix := readIndexFile(t, s, a.Gen)
	for _, u := range []string{twice, absent, prefix} {
		if _, ok := ix.urls[u]; ok {
			t.Errorf("%s recorded: the index holds only what the message holds", u)
		}
	}
}

func TestLoadRecordsAndServes(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	u1, u2 := "https://cdn.example.com/1.png", "https://cdn.example.com/2.gif"
	f.result[u2] = imgproxy.Result{Cat: imgproxy.CatOK, Type: "image/gif", Body: []byte("GIF89a....")}
	a := ask(page(u1, u2), u1, u2, u1)
	ans := load(t, s, a)
	if len(ans.Images) != 2 || ans.More || len(ans.Failed) != 0 {
		t.Fatalf("%+v", ans)
	}
	if n := ans.Images[u1]; n != 0 && n != 1 {
		t.Fatalf("%+v", ans)
	}
	for u, n := range ans.Images {
		file, typ, size, ok := s.Open(acct, a.Gen, n)
		if !ok {
			t.Fatalf("%s: not served", u)
		}
		b := make([]byte, size)
		file.Read(b)
		file.Close()
		want := pngOf(u)
		if u == u2 {
			want = []byte("GIF89a....")
		}
		if string(b) != string(want) || (u == u2) != (typ == "image/gif") {
			t.Errorf("%s: %q %s", u, b, typ)
		}
	}
	ix := readIndexFile(t, s, a.Gen)
	if ix.dirty || len(ix.urls) != 2 {
		t.Errorf("index %+v", ix)
	}
	ents, _ := os.ReadDir(s.genDir(acct, a.Gen))
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
		if fi, _ := e.Info(); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", e.Name(), fi.Mode())
		}
	}
	if !slices.Equal(names, []string{"0", "1", "index.json"}) {
		t.Errorf("files %v: entries and the index go to a temp name and are renamed", names)
	}
	if fi, _ := os.Stat(s.genDir(acct, a.Gen)); fi.Mode().Perm() != 0o700 {
		t.Errorf("generation directory %v", fi.Mode())
	}
	if f.total() != 2 {
		t.Errorf("%d fetches", f.total())
	}
	// Asked again: answered from the index, nothing fetched.
	if ans := load(t, s, a); len(ans.Images) != 2 || f.total() != 2 {
		t.Errorf("again: %+v, %d fetches", ans, f.total())
	}
	images, failed := s.Maps(acct, a.Gen)
	if len(images) != 2 || len(failed) != 0 {
		t.Errorf("Maps %v %v", images, failed)
	}
}

// What the store does with an answer it has takes no time: a load whose
// fetches have all returned is answered then, and its generation let go,
// with nothing slept or waited out on the way. The other tests' loads and
// idle have ceilings only against a hang; this is what holds them to it.
func TestNoTimePasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		s := open(t, newDirs(t), f)
		ok, final, retry := "https://cdn.example.com/1.png", "https://cdn.example.com/2.png", "https://cdn.example.com/3.png"
		f.set(final, imgproxy.Result{Cat: imgproxy.CatRefusedAddress})
		f.set(retry, imgproxy.Result{Cat: imgproxy.CatBusy})
		start := time.Now()
		at := func(what string) {
			t.Helper()
			synctest.Wait()
			s.mu.Lock()
			held := len(s.gens)
			s.mu.Unlock()
			if d := time.Since(start); d != 0 || held != 0 {
				t.Errorf("%s: %v passed, %d generations held", what, d, held)
			}
		}
		a := ask(page(ok, final, retry), ok, final, retry)
		if ans := load(t, s, a); ans.More || len(ans.Images) != 1 || ans.Failed[final] != Final || ans.Failed[retry] != Retry {
			t.Errorf("%+v", ans)
		}
		at("a load")
		if ans := load(t, s, Ask{Account: acct, Gen: a.Gen, URLs: []string{ok, final}}); ans.More || len(ans.Images) != 1 {
			t.Errorf("again: %+v", ans)
		}
		at("a load of what is held")
		b := ask(page(ok), ok)
		b.Gen = Gen("other@example.com", "body", []byte(b.Content))
		if err := s.Prefetch(context.Background(), acct, b.Gen, b.Content, b.URLs); err != nil {
			t.Error(err)
		}
		at("a prefetch")
	})
}

// The same URL asked twice while in flight is one fetch; the first answer
// says more, and the index holds the reservation while it runs.
func TestCoalesceAndReserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		s := open(t, newDirs(t), f, func(o *Options) { o.Wait = 100 * time.Millisecond })
		gate := f.hold()
		u1, u2, u3 := "https://cdn.example.com/1.png", "https://cdn.example.com/2.png", "https://cdn.example.com/3.png"
		content := page(u1, u2, u3)
		a := ask(content, u1, u2)
		if ans := load(t, s, a); !ans.More || len(ans.Images) != 0 {
			t.Fatalf("%+v", ans)
		}
		ix := readIndexFile(t, s, a.Gen)
		if !ix.dirty || ix.usedURLs != 2 {
			t.Errorf("the reservation before the batch: dirty %v, used.urls %d", ix.dirty, ix.usedURLs)
		}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if ans, err := s.Load(context.Background(), ask(content, u1, u2, u3)); err != nil || !ans.More {
					t.Errorf("%+v %v", ans, err)
				}
			})
		}
		wg.Wait()
		if f.count(u1) != 1 || f.count(u2) != 1 || f.count(u3) != 1 {
			t.Errorf("fetched %v", f.fetched)
		}
		ix = readIndexFile(t, s, a.Gen)
		if !ix.dirty || ix.usedURLs != 3 {
			t.Errorf("a second batch raises the reservation: %v %d", ix.dirty, ix.usedURLs)
		}
		close(gate)
		var ans Answer
		for range 50 {
			if ans = load(t, s, ask(content, u1, u2, u3)); !ans.More {
				break
			}
		}
		if ans.More || len(ans.Images) != 3 {
			t.Errorf("after: %+v", ans)
		}
		if f.total() != 3 {
			t.Errorf("%d fetches", f.total())
		}
		ix = readIndexFile(t, s, a.Gen)
		if ix.dirty || ix.usedURLs != 0 {
			t.Errorf("the last fetch's commit: dirty %v, used.urls %d (the fake spends nothing)", ix.dirty, ix.usedURLs)
		}
		// Every fetch of the generation shares one budget.
		for _, m := range f.budgets[1:] {
			if m != f.budgets[0] {
				t.Error("two budgets for one generation in flight")
			}
		}
	})
}

func TestFailureKinds(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	final, retry, budget := "https://a.example/final.png", "https://a.example/retry.png", "https://a.example/budget.png"
	listed, notable := "https://listed.example/p.png", "https://a.example/notable.png"
	f.result[final] = imgproxy.Result{Cat: "http-4xx"}
	f.result[retry] = imgproxy.Result{Cat: imgproxy.CatTimeout}
	f.result[budget] = imgproxy.Result{Cat: imgproxy.CatBudget}
	f.check[listed] = imgproxy.CatRefusedListed
	f.check[notable] = imgproxy.CatNoTable
	content := page(final, retry, budget, listed, notable)
	all := []string{final, retry, budget, listed, notable}
	a := ask(content, all...)
	ans := load(t, s, a)
	want := map[string]string{final: Final, retry: Retry, budget: Retry, listed: Final, notable: Retry}
	if fmt.Sprint(ans.Failed) != fmt.Sprint(want) {
		t.Fatalf("%v", ans.Failed)
	}
	ix := readIndexFile(t, s, a.Gen)
	if ix.urls[final].fail != "http-4xx" || ix.urls[retry].fail != imgproxy.CatTimeout || ix.urls[listed].fail != imgproxy.CatRefusedListed {
		t.Errorf("recorded %+v", ix.urls)
	}
	for _, u := range []string{budget, notable} {
		if _, ok := ix.urls[u]; ok {
			t.Errorf("%s recorded: it says nothing of the URL", u)
		}
	}
	if f.count(listed) != 0 || f.count(notable) != 0 {
		t.Error("a URL refused by the contract was fetched")
	}
	// Asked again without retry: the retry failure stands; only the
	// unrecorded one starts again.
	load(t, s, a)
	if f.count(final) != 1 || f.count(retry) != 1 || f.count(budget) != 2 {
		t.Errorf("again: %v", f.fetched)
	}
	// With retry: the retry failure starts again, a final one never does.
	a.Retry = true
	f.set(retry, imgproxy.Result{Cat: imgproxy.CatOK, Type: "image/png", Body: pngOf(retry)})
	ans = load(t, s, a)
	if f.count(final) != 1 || f.count(retry) != 2 {
		t.Errorf("retry: %v", f.fetched)
	}
	if _, ok := ans.Images[retry]; !ok || ans.Failed[final] != Final {
		t.Errorf("retry: %+v", ans)
	}
	// Start false (auto in a state that loads nothing): nothing starts,
	// nothing is written, the maps are answered.
	before, _ := os.ReadFile(filepath.Join(s.genDir(acct, a.Gen), indexName))
	other := "https://a.example/other.png"
	b := ask(content+page(other), final, retry, other)
	b.Gen, b.Start, b.Retry = a.Gen, false, true
	ans = load(t, s, b)
	after, _ := os.ReadFile(filepath.Join(s.genDir(acct, a.Gen), indexName))
	if f.count(other) != 0 || string(before) != string(after) || ans.More {
		t.Errorf("Start false: fetched %v, index changed %v", f.fetched, string(before) != string(after))
	}
	if _, ok := ans.Images[retry]; !ok || ans.Failed[final] != Final {
		t.Errorf("Start false answers the maps: %+v", ans)
	}
}

// The budget is the generation's for as long as its index lives: across
// requests and across a restart of the store.
func TestBudgetCarried(t *testing.T) {
	d := newDirs(t)
	f := newFake()
	s := open(t, d, f)
	u1, u2 := "https://cdn.example.com/1.png", "https://cdn.example.com/2.png"
	content := page(u1, u2)
	a := ask(content, u1)
	// An index from an earlier run, which spent 7 URLs and 5000 bytes.
	dir := s.genDir(acct, a.Gen)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ix := newIndex()
	ix.usedURLs, ix.usedBytes = 7, 5000
	os.WriteFile(filepath.Join(dir, indexName), ix.marshal(), 0o600)
	load(t, s, a)
	if u, b := f.budgets[0].Used(); u != 7 || b != 5000 {
		t.Fatalf("budget started at %d, %d", u, b)
	}
	if ix := readIndexFile(t, s, a.Gen); ix.usedURLs != 7 || ix.usedBytes != 5000 {
		t.Errorf("index used %d %d", ix.usedURLs, ix.usedBytes)
	}
	s.Close()
	s = open(t, d, f)
	a.URLs = []string{u2}
	load(t, s, a)
	if u, b := f.budgets[1].Used(); u != 7 || b != 5000 {
		t.Errorf("after a restart the budget started at %d, %d", u, b)
	}
}

func TestDirtyIndexAtLoad(t *testing.T) {
	d := newDirs(t)
	f := newFake()
	s := open(t, d, f)
	u1 := "https://cdn.example.com/1.png"
	a := ask(page(u1), u1)
	dir := s.genDir(acct, a.Gen)
	os.MkdirAll(dir, 0o700)
	// What a crash left: a dirty index naming image 0, image 1 written but
	// never named, and a temp file.
	ix := newIndex()
	ix.urls["https://cdn.example.com/0.png"] = entry{n: 0, typ: "image/png", size: 4000}
	ix.urls["https://cdn.example.com/x.png"] = entry{fail: imgproxy.CatTimeout}
	ix.usedURLs, ix.usedBytes, ix.dirty = 9, 100, true
	os.WriteFile(filepath.Join(dir, indexName), ix.marshal(), 0o600)
	os.WriteFile(filepath.Join(dir, "0"), make([]byte, 4000), 0o600)
	os.WriteFile(filepath.Join(dir, "1"), []byte("orphan"), 0o600)
	os.WriteFile(filepath.Join(dir, ".tmp-123"), []byte("half"), 0o600)
	a.URLs = nil
	load(t, s, a)
	for _, gone := range []string{"1", ".tmp-123"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s left: %v", gone, err)
		}
	}
	got := readIndexFile(t, s, a.Gen)
	if got.dirty || got.usedURLs != 9 || got.usedBytes != 4000 || len(got.urls) != 2 {
		t.Errorf("written back clean, URLs reserved, bytes the larger: %+v", got)
	}
	// The next image takes number 1 again (never named), 2 never.
	a.URLs = []string{u1}
	ans := load(t, s, a)
	if ans.Images[u1] != 1 {
		t.Errorf("%+v", ans)
	}
	if u, _ := f.budgets[0].Used(); u != 9 {
		t.Errorf("budget started at %d URLs", u)
	}
	// An index that can't be read: scanned with nothing mapped, and the
	// next write replaces it.
	b := ask(page(u1)+" ", u1)
	bdir := s.genDir(acct, b.Gen)
	os.MkdirAll(bdir, 0o700)
	os.WriteFile(filepath.Join(bdir, indexName), []byte(`{"v":1,"urls":{},"used":{"urls":0,"bytes":0},"extra":1}`), 0o600)
	if images, failed := s.Maps(acct, b.Gen); len(images)+len(failed) != 0 {
		t.Error("an unreadable index mapped something")
	}
	if ans := load(t, s, b); ans.Images[u1] != 0 {
		t.Errorf("%+v", ans)
	}
	if ix := readIndexFile(t, s, b.Gen); len(ix.urls) != 1 {
		t.Errorf("%+v", ix)
	}
}

func TestFailureCap(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	var urls []string
	for i := range 200 {
		u := fmt.Sprintf("https://cdn.example.com/f%d.png", i)
		urls = append(urls, u)
		f.result[u] = imgproxy.Result{Cat: "http-4xx"}
	}
	ok := "https://cdn.example.com/ok.png"
	content := page(append(urls, ok)...)
	a := ask(content, urls[:100]...)
	load(t, s, a)
	a.URLs = urls[100:]
	ans := load(t, s, a)
	ix := readIndexFile(t, s, a.Gen)
	if ix.failures() != MaxFailures {
		t.Errorf("%d failures recorded", ix.failures())
	}
	for _, u := range urls[100:] {
		if ans.Failed[u] != Final {
			t.Errorf("%s answered %q", u, ans.Failed[u])
		}
	}
	a.URLs = []string{ok}
	if ans := load(t, s, a); ans.Images[ok] != 0 {
		t.Errorf("a success past the cap: %+v", ans)
	}
	if ix := readIndexFile(t, s, a.Gen); ix.urls[ok].fail != "" || ix.failures() != MaxFailures {
		t.Errorf("success not recorded past the cap")
	}
}

func TestQueueBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		s := open(t, newDirs(t), f, func(o *Options) { o.Wait = 10 * time.Millisecond })
		gate := f.hold()
		defer close(gate)
		var urls []string
		for i := range 260 {
			urls = append(urls, fmt.Sprintf("https://cdn.example.com/q%d.png", i))
		}
		content := page(urls...)
		var last Answer
		for _, batch := range [][]string{urls[:100], urls[100:200], urls[200:]} {
			last = load(t, s, ask(content, batch...))
		}
		for _, u := range urls[256:] {
			if last.Failed[u] != Retry {
				t.Errorf("%s past the queue: %q", u, last.Failed[u])
			}
		}
		synctest.Wait() // whatever was going to start has
		if n := f.total(); n != MaxQueued {
			t.Errorf("%d fetches started", n)
		}
		ix := readIndexFile(t, s, ask(content).Gen)
		for _, u := range urls[256:] {
			if _, ok := ix.urls[u]; ok {
				t.Errorf("%s recorded", u)
			}
		}
	})
}

// A fetch gives its place in the queue back before it is answered: a
// request that has the answer and asks again never finds the queue
// fuller than it is. The window was a worker's few instructions, so the
// test asks many times.
func TestAnswerFreesQueue(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	var urls []string
	for i := range 200 {
		urls = append(urls, fmt.Sprintf("https://cdn.example.com/a%d.png", i))
	}
	content := page(urls...)
	for _, u := range urls {
		if ans := load(t, s, ask(content, u)); ans.More {
			t.Fatalf("%s: still in flight after the wait", u)
		}
		s.mu.Lock()
		queued := s.queued
		s.mu.Unlock()
		if queued != 0 {
			t.Fatalf("%s: answered with %d still queued", u, queued)
		}
	}
}

// GET reads the index and the file through one directory handle: an
// eviction and a reload under the same name between the two can't serve
// the new file under the old entry.
func TestOpenThroughHandle(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	u := "https://cdn.example.com/1.png"
	a := ask(page(u), u)
	load(t, s, a)
	dir := s.genDir(acct, a.Gen)
	for _, remove := range []bool{false, true} {
		s.afterIndex = func() {
			aside := dir + ".aside"
			if err := os.Rename(dir, aside); err != nil {
				t.Fatal(err)
			}
			if remove {
				os.RemoveAll(aside)
			}
			os.MkdirAll(dir, 0o700)
			ix := newIndex()
			ix.urls[u] = entry{n: 0, typ: "image/png", size: 9}
			os.WriteFile(filepath.Join(dir, indexName), ix.marshal(), 0o600)
			os.WriteFile(filepath.Join(dir, "0"), []byte("new bytes"), 0o600)
		}
		file, _, size, ok := s.Open(acct, a.Gen, 0)
		s.afterIndex = nil
		if ok {
			b := make([]byte, size)
			file.Read(b)
			file.Close()
			if string(b) != string(pngOf(u)) {
				t.Errorf("served %q", b)
			}
		} else if !remove {
			t.Error("the old directory's file not served")
		}
		os.RemoveAll(dir)
		os.RemoveAll(dir + ".aside")
		load(t, s, Ask{Account: acct, Gen: a.Gen, Content: a.Content, URLs: a.URLs, Start: true})
	}
}

func TestOpenRefuses(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	u1, u2 := "https://cdn.example.com/1.png", "https://cdn.example.com/2.png"
	a := ask(page(u1, u2), u1, u2)
	load(t, s, a)
	dir := s.genDir(acct, a.Gen)
	if _, _, _, ok := s.Open(acct, a.Gen, 0); !ok {
		t.Fatal("not served")
	}
	os.WriteFile(filepath.Join(dir, "5"), pngOf("x"), 0o600)      // a file the index doesn't name
	os.WriteFile(filepath.Join(dir, ".tmp-9"), pngOf("x"), 0o600) // a temp file
	os.WriteFile(filepath.Join(dir, "1"), []byte("short"), 0o600) // another size
	for _, c := range []struct {
		account, gen string
		n            int
	}{
		{acct, a.Gen, 5}, {acct, a.Gen, 1}, {acct, a.Gen, 2}, {acct, a.Gen, -1}, {acct, a.Gen, 60},
		{"..", a.Gen, 0}, {"a/b", a.Gen, 0}, {acct, "..", 0}, {acct, strings.ToUpper(a.Gen), 0}, {"personal", a.Gen, 0},
	} {
		if file, _, _, ok := s.Open(c.account, c.gen, c.n); ok {
			file.Close()
			t.Errorf("%+v served", c)
		}
	}
	os.Remove(filepath.Join(dir, "0"))
	if _, _, _, ok := s.Open(acct, a.Gen, 0); ok {
		t.Error("an entry whose file is missing served")
	}
}

func TestParseIndexStrict(t *testing.T) {
	good := `{"v":1,"urls":{"https://a.example/x.png":{"n":0,"type":"image/png","size":12},"https://a.example/y.png":{"fail":"http-4xx"}},"used":{"urls":2,"bytes":12}}`
	if _, err := parseIndex([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		``, `[]`, `{}`, good + ` {}`,
		strings.Replace(good, `"v":1`, `"v":2`, 1),
		strings.Replace(good, `"v":1,`, `"v":1,"v":1,`, 1),
		good[:len(good)-1] + `,"x":1}`,
		strings.Replace(good, `"n":0`, `"n":60`, 1),
		strings.Replace(good, `"n":0`, `"n":-1`, 1),
		strings.Replace(good, `"n":0`, `"n":00`, 1),
		strings.Replace(good, `"image/png"`, `"image/svg+xml"`, 1),
		strings.Replace(good, `"size":12`, `"size":0`, 1),
		strings.Replace(good, `"http-4xx"`, `"budget"`, 1),
		strings.Replace(good, `"http-4xx"`, `"Bad Cat"`, 1),
		strings.Replace(good, `{"fail":"http-4xx"}`, `{"fail":"http-4xx","n":1}`, 1),
		strings.Replace(good, `{"fail":"http-4xx"}`, `{"n":0,"type":"image/png","size":3}`, 1),
		strings.Replace(good, `,"bytes":12`, ``, 1),
		strings.Replace(good, `"urls":2`, `"urls":61`, 1),
	} {
		if _, err := parseIndex([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// Round trip.
	ix, _ := parseIndex([]byte(good))
	ix.dirty = true
	back, err := parseIndex(ix.marshal())
	if err != nil || !back.dirty || len(back.urls) != 2 || back.urls["https://a.example/x.png"].size != 12 {
		t.Errorf("%+v %v", back, err)
	}
	var raw map[string]any
	json.Unmarshal(ix.marshal(), &raw)
	if raw["v"] != 1.0 {
		t.Errorf("%v", raw)
	}
}

func TestEviction(t *testing.T) {
	d := newDirs(t)
	f := newFake()
	s := open(t, d, f)
	big := func(u string) {
		f.set(u, imgproxy.Result{Cat: imgproxy.CatOK, Type: "image/png", Body: append(pngOf(u), make([]byte, 1000)...)})
	}
	var gens []string
	for i := range 4 {
		u := fmt.Sprintf("https://cdn.example.com/%d.png", i)
		big(u)
		a := ask(page(u), u)
		load(t, s, a)
		gens = append(gens, a.Gen)
		// Oldest index first: gens[0] is the oldest.
		at := time.Now().Add(time.Duration(i-10) * time.Hour)
		os.Chtimes(filepath.Join(s.genDir(acct, a.Gen), indexName), at, at)
	}
	s.Close()
	// What an earlier eviction left renamed aside goes at startup.
	aside := filepath.Join(d.cache, acct, evictPrefix+gens[0]+"-00")
	os.MkdirAll(aside, 0o700)
	// Room for two generations and a bit.
	sz, _ := measure(filepath.Join(d.cache, acct, gens[0]))
	s = open(t, d, f, func(o *Options) { o.CacheBytes = 2*sz.bytes + 100 })
	for i, g := range gens {
		_, err := os.Stat(s.genDir(acct, g))
		if gone := os.IsNotExist(err); gone != (i < 2) {
			t.Errorf("gen %d gone %v", i, gone)
		}
	}
	if _, err := os.Stat(aside); !os.IsNotExist(err) {
		t.Error("an eviction's leftover stayed")
	}
	// A generation in flight survives an eviction, even as the oldest; the
	// one after it goes instead.
	u := "https://cdn.example.com/inflight.png"
	gate := f.hold(u)
	big(u)
	held := ask(page(u), u)
	func() {
		s.wait = 10 * time.Millisecond
		defer func() { s.wait = 2 * time.Second }()
		load(t, s, held)
	}()
	at := time.Now().Add(-100 * time.Hour)
	os.Chtimes(filepath.Join(s.genDir(acct, held.Gen), indexName), at, at)
	s.resize(acct, held.Gen)
	u5 := "https://cdn.example.com/5.png"
	big(u5)
	load(t, s, ask(page(u5), u5)) // over the budget: an eviction runs
	if _, err := os.Stat(s.genDir(acct, held.Gen)); err != nil {
		t.Errorf("the generation in flight was evicted: %v", err)
	}
	if _, err := os.Stat(s.genDir(acct, gens[2])); !os.IsNotExist(err) {
		t.Error("the oldest generation not in flight stayed")
	}
	close(gate)
}

func TestLedger(t *testing.T) {
	d := newDirs(t)
	s := open(t, d, newFake())
	g1, g2 := Gen("a@x", "body", nil), Gen("b@x", "body", nil)
	start := time.Unix(1_800_000_000, 0)
	if err := s.SetStart(acct, start); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStart(acct, start); err == nil {
		t.Error("a second start")
	}
	if err := s.Record(acct, g1); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d.state, acct)
	fi, _ := os.Stat(path)
	di, _ := os.Stat(d.state)
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Errorf("modes %v %v", fi.Mode(), di.Mode())
	}
	// A torn last line: ignored when read, cut before the next append.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(g2[:20])
	f.Close()
	l := readLedger(path)
	if l.start != start.Unix() || !l.gens[g1] || l.gens[g2] || l.bad {
		t.Fatalf("%+v", l)
	}
	s2 := open(t, d, newFake())
	if err := s2.Record(acct, g2); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if want := fmt.Sprintf("start %d\n%s\n%s\n", start.Unix(), g1, g2); string(b) != want {
		t.Errorf("ledger %q", b)
	}
	if err := s2.Record("..", g2); err == nil {
		t.Error("recorded under ..")
	}
	for _, c := range []struct {
		text string
		bad  bool
	}{
		{"start 0\n", true},
		{"start 01\n", true},
		{"start x\n", true},
		{"start\n", true},
		{"start 5\nstart 6\n", true},
		{"start 5\n" + g1 + "\n", false},
		{g1 + "\nnot a line\n", false},
		{"start 5", false}, // torn: no start yet
	} {
		os.WriteFile(path, []byte(c.text), 0o600)
		if l := readLedger(path); l.bad != c.bad {
			t.Errorf("%q: bad %v", c.text, l.bad)
		}
	}
}

func TestState(t *testing.T) {
	d := newDirs(t)
	f := newFake()
	s := open(t, d, f)
	start := time.Unix(1_800_000_000, 0)
	u := "https://cdn.example.com/1.png"
	a := ask(page(u), u)
	g := a.Gen
	at := func(t time.Time) func() (time.Time, bool) { return func() (time.Time, bool) { return t, true } }
	unread := func() (time.Time, bool) { return time.Time{}, false }
	before, atStart, after := start.Add(-time.Nanosecond), start.Add(999*time.Millisecond), start.Add(time.Hour)
	check := func(why string, held bool, newest func() (time.Time, bool), want State) {
		t.Helper()
		if got := s.State(acct, g, held, newest); got != want {
			t.Errorf("%s: %s, want %s", why, got, want)
		}
	}
	check("no start", false, at(after), Legacy)
	check("held, whatever else", true, at(after), Held)
	check("no start, file time unreadable", false, unread, Legacy)
	s.SetStart(acct, start)
	check("held with a start", true, at(before), Held)
	check("every file older than the start", false, at(before), Legacy)
	check("a file at the start's own second", false, at(atStart), Pending)
	check("file time unreadable", false, unread, Pending)
	check("after the start, not in the ledger", false, at(after), Pending)
	s.Record(acct, g)
	check("in the ledger, no directory", false, at(after), Evicted)
	load(t, s, a)
	check("in the ledger, its directory there", false, at(after), Scanned)
	os.WriteFile(filepath.Join(s.genDir(acct, g), indexName), []byte("{"), 0o600)
	check("in the ledger, an index that can't be read", false, at(after), Scanned)
	os.Remove(filepath.Join(s.genDir(acct, g), indexName))
	check("in the ledger, a directory with no index", false, at(after), Scanned)
	// A start that is there and can't be read is not no start.
	s.Close()
	os.WriteFile(filepath.Join(d.state, acct), []byte("start soon\n"), 0o600)
	s = open(t, d, f)
	check("an unreadable start", false, at(before), Pending)
	check("held beats an unreadable start", true, at(before), Held)
	os.Chmod(filepath.Join(d.state, acct), 0)
	s = open(t, d, f)
	if os.Geteuid() != 0 {
		check("a ledger that can't be read", false, at(before), Pending)
	}
}

// Newest is the newest of a message's files, through the maildir: a file
// it can't read, or too many, is no time.
func TestNewest(t *testing.T) {
	md := t.TempDir()
	cur := filepath.Join(md, "cur")
	os.MkdirAll(cur, 0o700)
	old, young := filepath.Join(cur, "a:2,S"), filepath.Join(cur, "b:2,S")
	os.WriteFile(old, []byte("x"), 0o600)
	os.WriteFile(young, []byte("x"), 0o600)
	t1, t2 := time.Unix(1_700_000_000, 0), time.Unix(1_800_000_000, 0)
	os.Chtimes(old, t1, t1)
	os.Chtimes(young, t2, t2)
	if got, ok := Newest(md, []string{old, young}); !ok || !got.Equal(t2) {
		t.Errorf("%v %v", got, ok)
	}
	if got, ok := Newest(md, []string{young, old}); !ok || !got.Equal(t2) {
		t.Errorf("%v %v", got, ok)
	}
	for _, files := range [][]string{nil, {old, filepath.Join(cur, "gone")}, {"/etc/hostname"}, slices.Repeat([]string{old}, 9)} {
		if _, ok := Newest(md, files); ok {
			t.Errorf("%v: a time", files)
		}
	}
}

// A generation is measured and its size published under its lock: a fetch
// that measured before another's write can't publish after it, so the
// cache's total is never left short of what is on disk.
func TestMeasureOrdered(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	small, big := "https://cdn.example.com/small.png", "https://cdn.example.com/big.png"
	f.set(big, imgproxy.Result{Cat: imgproxy.CatOK, Type: "image/png", Body: make([]byte, 1<<20)})
	gate := f.hold(big)
	a := ask(page(small, big), small, big)
	dir := s.genDir(acct, a.Gen)
	var first atomic.Bool
	s.measured = func(k string) {
		// Only the first: the big image's own measurement goes on.
		if _, err := os.Stat(filepath.Join(dir, "0")); err != nil || !first.CompareAndSwap(false, true) {
			return
		}
		// Measured, not yet published: let the big image land, and its own
		// measurement publish first if it can. It can't: it waits for the
		// generation's lock.
		close(gate)
		poll(t, "the big image landed", func() bool {
			s.mu.Lock()
			grown := s.sizes[k].bytes >= 1<<20
			s.mu.Unlock()
			return grown || waitsForLock("run")
		})
	}
	// Answered by the fetches, not by the wait for them running out.
	if ans := load(t, s, a); ans.More {
		t.Errorf("the fetches never finished: %+v", ans)
	}
	if ans := load(t, s, Ask{Account: acct, Gen: a.Gen, URLs: a.URLs}); ans.More {
		t.Errorf("a finished generation says more: %+v", ans)
	}
	want, _ := measure(dir)
	s.mu.Lock()
	got := s.total
	s.mu.Unlock()
	if want.bytes < 1<<20 || got != want.bytes {
		t.Errorf("the cache's total %d, on disk %d", got, want.bytes)
	}
}

// What the index may hold, it can write and read back: the most entries
// the limits allow, each keyed by a URL of the longest a key may be whose
// every byte JSON escapes, fit maxIndexBytes; an & is written as itself;
// an index over the bound isn't committed; and a URL no index could hold
// is answered final, unrecorded.
func TestIndexWorstCase(t *testing.T) {
	ix := newIndex()
	key := func(i int) string {
		p := fmt.Sprintf("https://cdn.example.com/%d?", i)
		return p + strings.Repeat("\x01", maxURLBytes-len(p))
	}
	for i := range imgproxy.MaxURLs {
		ix.urls[key(i)] = entry{n: i, typ: "image/jpeg", size: imgproxy.MaxImageBytes}
	}
	for i := range MaxFailures {
		ix.urls[key(imgproxy.MaxURLs+i)] = entry{fail: imgproxy.CatRefusedAddress}
	}
	ix.usedURLs, ix.usedBytes, ix.dirty = imgproxy.MaxURLs, imgproxy.MaxMessageBytes, true
	b := ix.marshal()
	if len(b) > maxIndexBytes {
		t.Fatalf("%d bytes, the bound %d", len(b), maxIndexBytes)
	}
	got, err := parseIndex(b)
	if err != nil || len(got.urls) != len(ix.urls) {
		t.Fatalf("read back: %v", err)
	}
	amp := newIndex()
	amp.urls["https://cdn.example.com/a?x=1&y=2&z=<3>"] = entry{fail: imgproxy.CatTimeout}
	if b := string(amp.marshal()); !strings.Contains(b, "x=1&y=2&z=<3>") {
		t.Errorf("escaped for HTML: %s", b)
	}

	// Ninety URLs of ampersands across batches: written and read back.
	f := newFake()
	s := open(t, newDirs(t), f)
	var urls []string
	for i := range 90 {
		p := fmt.Sprintf("https://cdn.example.com/%d?", i)
		urls = append(urls, p+strings.Repeat("&", maxURLBytes-len(p)))
		f.set(urls[i], imgproxy.Result{Cat: "http-4xx"})
	}
	content := page(urls...)
	for i := 0; i < 90; i += 30 {
		load(t, s, ask(content, urls[i:i+30]...))
	}
	if got := readIndexFile(t, s, ask(content).Gen); len(got.urls) != 90 {
		t.Errorf("%d entries", len(got.urls))
	}

	// Past the bound: refused, nothing written.
	over := newIndex()
	for i := range 250 {
		over.urls[key(i)] = entry{fail: imgproxy.CatTimeout}
	}
	g := &gen{account: acct, name: Gen("m@example.com", "body", []byte("over")), idx: over, budget: imgproxy.NewMessageBudget(0, 0), calls: map[string]*call{}}
	if err := s.commit(g); err == nil {
		t.Error("an index over the bound was committed")
	}
	if _, err := os.Stat(filepath.Join(s.genDir(acct, g.name), indexName)); !os.IsNotExist(err) {
		t.Errorf("written: %v", err)
	}

	// A URL longer than a key may be, or not UTF-8, is final and
	// unrecorded, even where the fetcher would record it.
	long := "https://cdn.example.com/" + strings.Repeat("a", maxURLBytes)
	bad := "https://cdn.example.com/\xff.png"
	f.check[long], f.check[bad] = imgproxy.CatRefusedAddress, imgproxy.CatRefusedAddress
	a := ask(page(long, bad), long, bad)
	if ans := load(t, s, a); ans.Failed[long] != Final || ans.Failed[bad] != Final {
		t.Errorf("%+v", ans)
	}
	if _, err := os.Stat(filepath.Join(s.genDir(acct, a.Gen), indexName)); !os.IsNotExist(err) {
		t.Errorf("recorded: %v", err)
	}
}

// An outcome whose index wasn't committed is answered retry, never from
// memory: the map names only what a committed index names.
func TestUncommittedNotAnswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		s := open(t, newDirs(t), f)
		u := "https://cdn.example.com/1.png"
		gate := f.hold()
		a := ask(page(u), u)
		dir := s.genDir(acct, a.Gen)
		go func() {
			// Once the reservation is on disk, make the next index write fail
			// (a directory where the index goes), then let the fetch return.
			synctest.Wait()
			os.Remove(filepath.Join(dir, indexName))
			os.Mkdir(filepath.Join(dir, indexName), 0o700)
			close(gate)
		}()
		ans := load(t, s, a)
		if len(ans.Images) != 0 || ans.Failed[u] != Retry || ans.More {
			t.Errorf("an uncommitted image answered: %+v", ans)
		}
		// With the index writable again, the next ask fetches it again.
		os.Remove(filepath.Join(dir, indexName))
		if ans := load(t, s, a); len(ans.Images) != 1 || f.count(u) != 2 {
			t.Errorf("asked again: %+v, %d fetches", ans, f.count(u))
		}
	})
}

// An index that couldn't be read (an I/O error, not absence) is replaced
// as a unit: a GET that opened the directory before reads only the old
// files, never a number given again under the index it read.
func TestUnreadableIndexReplaced(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a file of mode 0")
	}
	f := newFake()
	s := open(t, newDirs(t), f)
	// u1 and u3 the same length: their images are the same size.
	u1, u2, u3 := "https://cdn.example.com/1.png", "https://cdn.example.com/2.png", "https://cdn.example.com/3.png"
	f.check[u2] = imgproxy.CatRefusedAddress
	content := page(u1, u2, u3)
	a := ask(content, u1)
	if ans := load(t, s, a); ans.Images[u1] != 0 {
		t.Fatalf("%+v", ans)
	}
	idle(t, s)
	dir := s.genDir(acct, a.Gen)
	ixPath := filepath.Join(dir, indexName)
	t.Cleanup(func() { os.Chmod(ixPath, 0o600) })
	s.afterIndex = func() {
		// Open has read the index naming image 0. The index fails a read;
		// the load that meets it records only a failure, and the next
		// fetches u3, which takes the first number its index leaves.
		os.Chmod(ixPath, 0)
		if ans := load(t, s, ask(content, u2)); len(ans.Images) != 0 || ans.Failed[u2] != Final {
			t.Errorf("over an unreadable index: %+v", ans)
		}
		if ans := load(t, s, ask(content, u3)); len(ans.Images) != 1 {
			t.Errorf("%+v", ans)
		}
		idle(t, s)
	}
	file, _, size, ok := s.Open(acct, a.Gen, 0)
	s.afterIndex = nil
	if ok {
		b := make([]byte, size)
		file.Read(b)
		file.Close()
		if string(b) != string(pngOf(u1)) {
			t.Errorf("the old index's image 0 served as %q", b)
		}
	}
	// The replacement's own maps, and nothing left aside.
	if images, failed := s.Maps(acct, a.Gen); len(images) != 1 || failed[u2] != Final {
		t.Errorf("after the replacement: %v %v", images, failed)
	}
	ents, _ := os.ReadDir(filepath.Join(s.cache, acct))
	if len(ents) != 1 || ents[0].Name() != a.Gen {
		t.Errorf("in the account's directory: %v", ents)
	}
	// A load that meets an unreadable index and starts nothing still
	// replaces it, and leaves the directory there: scanned, nothing mapped.
	os.Chmod(filepath.Join(dir, indexName), 0)
	if ans := load(t, s, Ask{Account: acct, Gen: a.Gen, Content: content, URLs: []string{u1}}); len(ans.Images)+len(ans.Failed) != 0 {
		t.Errorf("an unreadable index mapped: %+v", ans)
	}
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 0 {
		t.Errorf("not replaced by an empty directory: %v %v", ents, err)
	}
}

// The dirty index reserves a batch's fetches not yet admitted, never an
// admitted one twice: with four admitted and one returned, three in
// flight are already among the four spent.
func TestReservationCountsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		s := open(t, newDirs(t), f, func(o *Options) { o.Wait = 20 * time.Millisecond })
		gate := f.hold()
		defer close(gate)
		us := []string{"https://cdn.example.com/1.png", "https://cdn.example.com/2.png", "https://cdn.example.com/3.png",
			"https://cdn.example.com/4.png", "https://cdn.example.com/5.png"}
		content := page(us...)
		a := ask(content, us[:4]...)
		load(t, s, a)
		if ix := readIndexFile(t, s, a.Gen); !ix.dirty || ix.usedURLs != 4 {
			t.Fatalf("before the batch: %+v", ix)
		}
		// Every fetch has its budget (read before Fetch, which the fake's
		// lock orders before this).
		synctest.Wait()
		if n := f.total(); n != 4 {
			t.Fatalf("%d fetches entered, want 4", n)
		}
		s.mu.Lock()
		g := s.gens[acct+"/"+a.Gen]
		s.mu.Unlock()
		// All four admitted (the fake spends nothing: stand the budget in),
		// and the first returned.
		g.mu.Lock()
		g.budget = imgproxy.NewMessageBudget(4, 0)
		c := g.calls[us[0]]
		delete(g.calls, us[0])
		err := s.commit(g)
		g.calls[us[0]] = c
		g.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if ix := readIndexFile(t, s, a.Gen); ix.usedURLs != 4 {
			t.Errorf("after one returned: used.urls %d, want 4", ix.usedURLs)
		}
		// A second batch while they run reserves its own one more.
		load(t, s, ask(content, us[4]))
		if ix := readIndexFile(t, s, a.Gen); ix.usedURLs != 5 {
			t.Errorf("a second batch: used.urls %d, want 5", ix.usedURLs)
		}
	})
}

// The server's context ends the store's fetches when shutdown begins, not
// at Close; nothing starts after it.
func TestContextEndsFetches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		ctx, stop := context.WithCancel(context.Background())
		s := open(t, newDirs(t), f, func(o *Options) { o.Context = ctx; o.Wait = 20 * time.Millisecond })
		f.hold()
		u1, u2 := "https://cdn.example.com/1.png", "https://cdn.example.com/2.png"
		a := ask(page(u1, u2), u1)
		if ans := load(t, s, a); !ans.More {
			t.Fatalf("%+v", ans)
		}
		stop()
		synctest.Wait()
		s.mu.Lock()
		queued := s.queued
		s.mu.Unlock()
		if queued != 0 {
			t.Error("a fetch outlived the server's context")
		}
		if ans := load(t, s, ask(page(u1, u2), u2)); ans.Failed[u2] != Retry || f.count(u2) != 0 {
			t.Errorf("started after shutdown began: %+v, %d", ans, f.count(u2))
		}
		if ix := readIndexFile(t, s, a.Gen); len(ix.urls) != 0 {
			t.Errorf("a cancelled fetch recorded: %+v", ix.urls)
		}
	})
}

// State reads the ledger under its lock while Record and SetStart write
// it (go test -race).
func TestLedgerConcurrent(t *testing.T) {
	s := open(t, newDirs(t), newFake())
	newest := func() (time.Time, bool) { return time.Unix(2000, 0), true }
	var wg sync.WaitGroup
	wg.Go(func() {
		s.SetStart(acct, time.Unix(1000, 0))
		for i := range 50 {
			s.Record(acct, Gen("m@example.com", "body", []byte{byte(i)}))
		}
	})
	wg.Go(func() {
		for i := range 50 {
			s.State(acct, Gen("m@example.com", "body", []byte{byte(i)}), false, newest)
		}
	})
	wg.Wait()
	if st := s.State(acct, Gen("m@example.com", "body", []byte{0}), false, newest); st != Evicted {
		t.Errorf("%s", st)
	}
}

// A dirty index counts each fetch in flight at the most it may read, so
// what a crash (or a failed commit) leaves can't let the generation spend
// past its bytes across loads: two in flight hold 16 MiB and two bytes,
// three the whole budget.
func TestDirtyBytesReserved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDirs(t)
		f := newFake()
		s := open(t, d, f, func(o *Options) { o.Wait = 20 * time.Millisecond })
		gate := f.hold()
		defer close(gate)
		us := []string{"https://cdn.example.com/1.png", "https://cdn.example.com/2.png", "https://cdn.example.com/3.png"}
		content := page(us...)
		a := ask(content, us[:2]...)
		load(t, s, a)
		if ix := readIndexFile(t, s, a.Gen); !ix.dirty || ix.usedBytes != 2*(imgproxy.MaxImageBytes+1) {
			t.Errorf("two in flight: %+v", ix)
		}
		load(t, s, ask(content, us[2]))
		if ix := readIndexFile(t, s, a.Gen); ix.usedBytes != imgproxy.MaxMessageBytes {
			t.Errorf("three in flight: %+v", ix)
		}
		// The process ends with them in flight: another store over the same
		// directories reads what it left, and the generation's bytes are spent.
		s2 := open(t, d, newFake())
		load(t, s2, Ask{Account: acct, Gen: a.Gen, Content: content})
		if ix := readIndexFile(t, s2, a.Gen); ix.dirty || ix.usedBytes != imgproxy.MaxMessageBytes || ix.usedURLs != 3 {
			t.Errorf("after the crash: %+v", ix)
		}
	})
}

// A worker whose store's context ended after the reservation committed
// never calls Fetch, and its URL is answered retry, unrecorded.
func TestCancelledBeforeFetch(t *testing.T) {
	f := newFake()
	ctx, stop := context.WithCancel(context.Background())
	s := open(t, newDirs(t), f, func(o *Options) { o.Context = ctx })
	s.fetching = func(string) { stop() }
	u := "https://cdn.example.com/1.png"
	a := ask(page(u), u)
	if ans := load(t, s, a); ans.Failed[u] != Retry || len(ans.Images) != 0 || ans.More {
		t.Errorf("%+v", ans)
	}
	if n := f.count(u); n != 0 {
		t.Errorf("fetched %d times after the context ended", n)
	}
	s.mu.Lock()
	queued := s.queued
	s.mu.Unlock()
	if queued != 0 {
		t.Errorf("%d still queued", queued)
	}
	if ix := readIndexFile(t, s, a.Gen); len(ix.urls) != 0 || ix.dirty {
		t.Errorf("recorded: %+v", ix)
	}
}

// A load that sweeps, and starts nothing, measures the generation again.
func TestLoadSweepMeasures(t *testing.T) {
	d := newDirs(t)
	u := "https://cdn.example.com/1.png"
	a := ask(page(u), u)
	dir := filepath.Join(d.cache, acct, a.Gen)
	os.MkdirAll(dir, 0o700)
	ix := newIndex()
	ix.urls[u] = entry{n: 0, typ: "image/png", size: 10}
	os.WriteFile(filepath.Join(dir, indexName), ix.marshal(), 0o600)
	os.WriteFile(filepath.Join(dir, "0"), make([]byte, 10), 0o600)
	os.WriteFile(filepath.Join(dir, "5"), make([]byte, 5000), 0o600)
	s := open(t, d, newFake())
	load(t, s, Ask{Account: acct, Gen: a.Gen, Content: a.Content})
	if _, err := os.Stat(filepath.Join(dir, "5")); !os.IsNotExist(err) {
		t.Fatalf("not swept: %v", err)
	}
	want, _ := measure(dir)
	s.mu.Lock()
	got := s.total
	s.mu.Unlock()
	if got != want.bytes {
		t.Errorf("the cache's total %d, on disk %d", got, want.bytes)
	}
}
