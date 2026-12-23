package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	"image/png"
	"io"
	"log"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/testmail"
)

const draftHex = "0123456789abcdef0123456789abcdef"

var pngFile = append([]byte("\x89PNG\r\n\x1a\n"), "pixels"...)

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// upload posts b as the page's XHR does: the raw file, its type, the name
// in the query.
func upload(s http.Handler, draft, name, ctype string, b []byte, mods ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/outbox/"+draft+"?name="+url.QueryEscape(name), bytes.NewReader(b))
	r.Host = host
	r.Header.Set("Origin", "http://"+host)
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	withCookie(r)
	for _, m := range mods {
		m(r)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func uploaded(t *testing.T, s http.Handler, draft, name, ctype string, b []byte) fileEntry {
	t.Helper()
	w := upload(s, draft, name, ctype, b)
	var e fileEntry
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &e) != nil {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if e.ID != shaHex(b) || e.Size != int64(len(b)) || e.Inline {
		t.Fatalf("entry %+v", e)
	}
	return e
}

func manifest(t *testing.T, files ...fileEntry) string {
	t.Helper()
	b, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func heldIDs(t *testing.T, s http.Handler, draft string) []string {
	t.Helper()
	w := do(s, "GET", "/outbox/"+draft, withCookie)
	var v struct{ IDs []string }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.IDs == nil {
		t.Fatalf("held: %d %s", w.Code, w.Body)
	}
	return v.IDs
}

func postOutbox(s http.Handler, path string) *httptest.ResponseRecorder {
	return post(s, nil, func(r *http.Request) { r.URL.Path = path; r.RequestURI = path })
}

// filesForm is a compose form with files uploaded to its draft.
func filesForm(t *testing.T, fx tagFixture, files map[string][]byte) (url.Values, string) {
	t.Helper()
	_, page := get(t, fx.s, "/compose?account=personal")
	v := parseForm(t, page).values
	v.Set("to", "sam@ortega.example")
	v.Set("subject", "Files")
	v.Set("body", "See attached.")
	draft := draftOf(v.Get("message_id"))
	var entries []fileEntry
	for _, name := range sortedKeys(files) {
		entries = append(entries, uploaded(t, fx.s, draft, name, "", files[name]))
	}
	v.Set("files", manifest(t, entries...))
	return v, draft
}

func sortedKeys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func draftDir(s *Server, draft string) string { return filepath.Join(s.Outbox.dir, draft) }

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func tempFiles(t *testing.T, o *Outbox) []string {
	t.Helper()
	got, err := filepath.Glob(filepath.Join(o.dir, ".tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// An upload lands whole under its draft and its sha256, private, and the
// routes answer for it.
func TestOutboxRoutes(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	e := uploaded(t, s, draftHex, `C:\tmp\../café "1".pdf`, "application/pdf", []byte("%PDF-1"))
	if e.Name != `café "1".pdf` || e.Type != "application/pdf" {
		t.Errorf("entry %+v", e)
	}
	path := filepath.Join(draftDir(s, draftHex), e.ID)
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "%PDF-1" {
		t.Fatalf("stored %q %v", b, err)
	}
	for p, want := range map[string]os.FileMode{s.Outbox.dir: 0o700, draftDir(s, draftHex): 0o700, path: 0o600} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v", p, fi.Mode(), err)
		}
	}
	if tmp := tempFiles(t, s.Outbox); len(tmp) != 0 {
		t.Errorf("temp files left: %v", tmp)
	}
	img := uploaded(t, s, draftHex, "shot.txt", "text/plain", pngFile)
	if img.Type != "image/png" {
		t.Errorf("a PNG's bytes are its type: %q", img.Type)
	}
	if e := uploaded(t, s, draftHex, "empty", "", nil); e.Type != octetStream {
		t.Errorf("untyped: %q", e.Type)
	}
	want := []string{e.ID, img.ID, shaHex(nil)}
	slices.Sort(want)
	if got := heldIDs(t, s, draftHex); !slices.Equal(got, want) {
		t.Errorf("held %v, want %v", got, want)
	}
	if got := heldIDs(t, s, strings.Repeat("0", 32)); len(got) != 0 {
		t.Errorf("another draft holds %v", got)
	}
	if exists(draftDir(s, strings.Repeat("0", 32))) {
		t.Error("a check made a directory")
	}

	// The thumbnail: raster bytes, to an image, under part-sandbox.
	thumb := "/outbox/" + draftHex + "/" + img.ID
	w := do(s, "GET", thumb, imageReq)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Header().Get(PolicyHeader) != string(PolicyPart) || !bytes.Equal(w.Body.Bytes(), pngFile) {
		t.Errorf("thumbnail: %d %v", w.Code, w.Header())
	}
	if w := do(s, "HEAD", thumb, imageReq); w.Code != 200 || w.Body.Len() != 0 {
		t.Errorf("HEAD: %d, %d bytes", w.Code, w.Body.Len())
	}
	if w := do(s, "GET", thumb, withCookie); w.Code != http.StatusForbidden {
		t.Errorf("thumbnail to no image: %d", w.Code)
	}
	svg := uploaded(t, s, draftHex, "a.svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="x()"/>`))
	for _, id := range []string{svg.ID, e.ID, strings.Repeat("0", 64)} {
		if w := do(s, "GET", "/outbox/"+draftHex+"/"+id, imageReq); w.Code != http.StatusNotFound {
			t.Errorf("thumbnail of %s: %d", id, w.Code)
		}
	}

	// Discard takes the draft's directory, and is harmless twice.
	for range 2 {
		if w := postOutbox(s, "/outbox/"+draftHex+"/discard"); w.Code != http.StatusOK {
			t.Errorf("discard: %d", w.Code)
		}
	}
	if exists(draftDir(s, draftHex)) {
		t.Error("discard left the directory")
	}
}

// A draft is exactly 32 lowercase hex digits and an id 64: nothing else
// reaches the filesystem.
func TestOutboxPaths(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	e := uploaded(t, s, draftHex, "a.png", "", pngFile)
	outside := filepath.Join(filepath.Dir(s.Outbox.dir), "keep")
	if err := os.WriteFile(outside, pngFile, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"x", draftHex[:31], draftHex + "0", strings.ToUpper(draftHex), "%2e%2e", "..%2fkeep", ".tmp-1", draftHex + "%0a", draftHex + "%2f"} {
		if w := upload(s, "x", "n", "", nil, func(r *http.Request) {
			u, err := url.Parse("/outbox/" + d + "?name=n")
			if err != nil {
				t.Fatal(err)
			}
			r.URL = u
		}); w.Code != http.StatusNotFound {
			t.Errorf("upload to %q: %d", d, w.Code)
		}
		if w := do(s, "GET", "/outbox/"+d, withCookie); w.Code != http.StatusNotFound {
			t.Errorf("held %q: %d", d, w.Code)
		}
		if w := do(s, "GET", "/outbox/"+d+"/"+e.ID, imageReq); w.Code != http.StatusNotFound {
			t.Errorf("thumbnail in %q: %d", d, w.Code)
		}
		if w := postOutbox(s, "/outbox/"+strings.ReplaceAll(d, "%", "")+"/discard"); w.Code != http.StatusNotFound {
			t.Errorf("discard %q: %d", d, w.Code)
		}
	}
	for _, id := range []string{"x", e.ID[:63], strings.ToUpper(e.ID), "..%2f..%2fkeep", "..%2f" + draftHex + "%2f" + e.ID} {
		if w := do(s, "GET", "/outbox/"+draftHex+"/"+id, imageReq); w.Code != http.StatusNotFound {
			t.Errorf("thumbnail %q: %d", id, w.Code)
		}
	}
	entries, err := os.ReadDir(s.Outbox.dir)
	if err != nil || len(entries) != 1 || !exists(outside) {
		t.Errorf("the outbox holds %v (%v)", entries, err)
	}
}

// A body past the limit, said or found out, and one cut short store
// nothing; neither does a server without an outbox.
func TestOutboxRefusesUpload(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	big := make([]byte, maxFilesBytes+1)
	for name, mod := range map[string]func(*http.Request){
		"said":        func(*http.Request) {},
		"found out":   func(r *http.Request) { r.ContentLength = -1 },
		"understated": func(r *http.Request) { r.ContentLength = 5 },
	} {
		if w := upload(s, draftHex, "big", "", big, mod); w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := upload(s, draftHex, "cut", "", nil, func(r *http.Request) {
		r.Body = io.NopCloser(io.MultiReader(strings.NewReader("half"), errReader{io.ErrUnexpectedEOF}))
	}); w.Code != http.StatusBadRequest {
		t.Errorf("cut short: %d", w.Code)
	}
	if exists(draftDir(s, draftHex)) || len(tempFiles(t, s.Outbox)) != 0 {
		t.Error("a refused upload left something")
	}
	if w := upload(s, draftHex, "most", "", big[:maxFilesBytes]); w.Code != http.StatusOK {
		t.Errorf("exactly the limit: %d", w.Code)
	}
	s.Outbox = nil
	for _, w := range []*httptest.ResponseRecorder{
		upload(s, draftHex, "n", "", nil), do(s, "GET", "/outbox/"+draftHex, withCookie), postOutbox(s, "/outbox/"+draftHex+"/discard"),
		do(s, "GET", "/outbox/"+draftHex+"/"+shaHex(nil), imageReq),
	} {
		if w.Code != http.StatusNotFound {
			t.Errorf("no outbox: %d", w.Code)
		}
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// Names and paths never reach a log, whatever fails.
func TestOutboxLogsNoName(t *testing.T) {
	// Serial: reads back the process's log.
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	fx := newTagFixture(t)
	v, draft := filesForm(t, fx, map[string][]byte{"secret-plan.pdf": []byte("x")})
	id := shaHex([]byte("x"))
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	file := filepath.Join(draftDir(fx.s, draft), id)
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	if w := postSend(fx.s, v); w.Code != http.StatusInternalServerError || !strings.Contains(parseForm(t, w.Body.String()).err, "couldn't read “secret-plan.pdf”") {
		t.Errorf("unreadable: %d", w.Code)
	}
	if err := os.Chmod(fx.s.Outbox.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(fx.s.Outbox.dir, 0o700) })
	if w := upload(fx.s, draft, "secret-plan.pdf", "", []byte("y")); w.Code != http.StatusInternalServerError {
		t.Errorf("unwritable: %d", w.Code)
	}
	fx.s.Outbox.drop(draft)
	if !strings.Contains(b.String(), "permission denied") || strings.Contains(b.String(), "secret") || strings.Contains(b.String(), id) || strings.Contains(b.String(), fx.s.Outbox.dir) {
		t.Errorf("logged:\n%s", b.String())
	}
}

// An upload that lands after its draft was discarded makes the directory
// again; until then it is only a temp file.
func TestOutboxUploadAfterDiscard(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	uploaded(t, s, draftHex, "first", "", []byte("first"))
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { _, _, _, err := s.Outbox.put(draftHex, pr); done <- err }()
	pw.Write([]byte("sec"))
	s.Outbox.drop(draftHex) // not held up by the upload under way
	if exists(draftDir(s, draftHex)) || len(tempFiles(t, s.Outbox)) != 1 {
		t.Error("mid-upload: want the temp file alone")
	}
	pw.Write([]byte("ond"))
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := heldIDs(t, s, draftHex); !slices.Equal(got, []string{shaHex([]byte("second"))}) {
		t.Errorf("held %v", got)
	}
}

// The sweep takes a draft SendKeep after its last use: an upload, a check
// or a send.
func TestOutboxSweep(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	o := s.Outbox
	now := time.Now()
	o.now = func() time.Time { return now }
	names := map[string]string{"untouched": strings.Repeat("a", 32), "uploaded": strings.Repeat("b", 32), "checked": strings.Repeat("c", 32), "sent": strings.Repeat("d", 32)}
	for _, d := range names {
		uploaded(t, s, d, "f", "", []byte("one"))
	}
	stray := filepath.Join(o.dir, "stray")
	oldTemp, newTemp := filepath.Join(o.dir, ".tmp-old"), filepath.Join(o.dir, ".tmp-new")
	// By the first sweep the one has been idle a day, the other not quite.
	first, day := SendKeep-time.Hour, 24*time.Hour
	for p, age := range map[string]time.Duration{stray: 90 * day, oldTemp: day - first, newTemp: day - first - time.Minute} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(p, now.Add(-age), now.Add(-age))
	}

	now = now.Add(first)
	o.sweep()
	if !exists(stray) || exists(oldTemp) || !exists(newTemp) {
		t.Errorf("stray %v, old temp %v, new temp %v", exists(stray), exists(oldTemp), exists(newTemp))
	}
	for what, d := range names {
		if !exists(draftDir(s, d)) {
			t.Errorf("%s: swept before its time", what)
		}
	}
	uploaded(t, s, names["uploaded"], "g", "", []byte("two"))
	heldIDs(t, s, names["checked"])
	if _, err := o.load(names["sent"], []outFile{{id: shaHex([]byte("one"))}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	// The daily sweep, on an upload's way past.
	o.lastSweep = now.Add(-sendPruneEvery - time.Second)
	uploaded(t, s, draftHex, "f", "", nil)
	for what, d := range names {
		if exists(draftDir(s, d)) != (what != "untouched") {
			t.Errorf("%s: there %v", what, what == "untouched")
		}
	}
	// Opening sweeps too.
	old := now.Add(-3 * SendKeep)
	os.Chtimes(draftDir(s, names["sent"]), old, old)
	if _, err := OpenOutbox(o.dir); err != nil || exists(draftDir(s, names["sent"])) {
		t.Errorf("opening didn't sweep (%v)", err)
	}
}

func TestParseManifest(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("ab", 32)
	entry := func(id, name, typ, size, inline string) string {
		return fmt.Sprintf(`{"id":%s,"name":%s,"type":%s,"size":%s,"inline":%s}`, id, name, typ, size, inline)
	}
	q := strconv.Quote
	good := entry(q(id), q("a b.pdf"), q("application/pdf"), "12", "false")
	shot := entry(q(id), q("a.png"), q("image/png"), "12", "true")
	for s, n := range map[string]int{"": 0, "[]": 0, " [ ] ": 0, "[" + good + "]": 1, "[" + good + "," + good + "]": 2,
		"[" + shot + "," + strings.Replace(shot, "true", "false", 1) + "]":      2, // one shown, one attached
		"[" + strings.TrimSuffix(strings.Repeat(good+",", maxFiles), ",") + "]": maxFiles} {
		if got, err := parseManifest(s); err != nil || len(got) != n {
			t.Errorf("%.80s: %d files, %v", s, len(got), err)
		}
	}
	for name, s := range map[string]string{
		"not an array":      good,
		"null":              "null",
		"trailing data":     "[" + good + "] []",
		"cut":               "[" + good,
		"too many":          "[" + strings.TrimSuffix(strings.Repeat(good+",", maxFiles+1), ",") + "]",
		"null entry":        "[null]",
		"no id":             `[{"name":"a","type":"a/b","size":1,"inline":false}]`,
		"unknown key":       "[" + strings.Replace(good, `"id"`, `"x":1,"id"`, 1) + "]",
		"key twice":         "[" + strings.Replace(good, `"id"`, `"size":12,"id"`, 1) + "]",
		"short id":          "[" + entry(q(id[:62]), q("a"), q("a/b"), "1", "false") + "]",
		"upper id":          "[" + entry(q(strings.ToUpper(id)), q("a"), q("a/b"), "1", "false") + "]",
		"path id":           "[" + entry(q("../"+id[:61]), q("a"), q("a/b"), "1", "false") + "]",
		"path name":         "[" + entry(q(id), q("../a"), q("a/b"), "1", "false") + "]",
		"line break":        "[" + entry(q(id), `"a\r\nBcc: x"`, q("a/b"), "1", "false") + "]",
		"empty name":        "[" + entry(q(id), `""`, q("a/b"), "1", "false") + "]",
		"long name":         "[" + entry(q(id), q(strings.Repeat("a", maxFileName+1)), q("a/b"), "1", "false") + "]",
		"type parameters":   "[" + entry(q(id), q("a"), q("text/plain; x=y"), "1", "false") + "]",
		"type with a break": "[" + entry(q(id), q("a"), `"a/b\r\nX: y"`, "1", "false") + "]",
		"composite type":    "[" + entry(q(id), q("a"), q("message/rfc822"), "1", "false") + "]",
		"no type":           "[" + entry(q(id), q("a"), `""`, "1", "false") + "]",
		"negative size":     "[" + entry(q(id), q("a"), q("a/b"), "-1", "false") + "]",
		"huge size":         "[" + entry(q(id), q("a"), q("a/b"), "18000001", "false") + "]",
		"string inline":     "[" + entry(q(id), q("a"), q("a/b"), "1", `"false"`) + "]",
		"inline, no image":  "[" + entry(q(id), q("a"), q("application/pdf"), "1", "true") + "]",
		"inline, an SVG":    "[" + entry(q(id), q("a"), q("image/svg+xml"), "1", "true") + "]",
		"one name inline":   "[" + shot + "," + strings.Replace(shot, id, strings.Repeat("cd", 32), 1) + "]",
	} {
		if got, err := parseManifest(s); err == nil {
			t.Errorf("%s: accepted %+v", name, got)
		}
	}
}

func TestFileNameAndType(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"a.pdf": "a.pdf", "/etc/passwd": "passwd", `C:\x\y.txt`: "y.txt", "a\r\nb\x00\u0085.txt": "ab.txt", "": "file", "..\u202egnp.exe": "..gnp.exe",
		"dir/": "file", " a ": "a", "a\xffb": "ab", "naïve.txt": "naïve.txt", "a\u2028b": "ab",
		strings.Repeat("é", 200): strings.Repeat("é", 127), strings.Repeat("a", 254) + " b": strings.Repeat("a", 254),
	} {
		got := fileName(in)
		if got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
		// parseManifest holds a name to being its own answer.
		if again := fileName(got); again != got {
			t.Errorf("%q: %q, then %q", in, got, again)
		}
	}
	for in, want := range map[string]string{
		"application/pdf": "application/pdf", "Text/Plain; charset=x": "text/plain", "": octetStream, "pdf": octetStream,
		"message/rfc822": octetStream, "multipart/mixed; boundary=x": octetStream, "a/b c": octetStream, "é/b": octetStream,
	} {
		if got := fileType(in); got != want || fileType(got) != got {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// compose.js refuses a pick by the same two limits.
func TestOutboxPageLimits(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../web/static/compose.js")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"MAX_FILES_BYTES": maxFilesBytes, "MAX_FILES": maxFiles} {
		m := regexp.MustCompile(`var ` + name + ` = (\d+);`).FindSubmatch(src)
		if m == nil || string(m[1]) != strconv.Itoa(want) {
			t.Errorf("compose.js %s: %q, want %d", name, m, want)
		}
	}
}

// ---- sending ----------------------------------------------------------------

// A message with files is multipart/mixed: what it was without them, then
// each file, whole.
func TestSendFiles(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	v := replyForm(t, fx.s, "personal", cabin3, false).values
	draft := draftOf(v.Get("message_id"))
	zeros := bytes.Repeat([]byte{0, 1, 2, 255}, 1000)
	notes := []byte("café\n")
	files := []fileEntry{
		uploaded(t, fx.s, draft, `the "plan".pdf`, "application/pdf", zeros),
		uploaded(t, fx.s, draft, "Überblick €.txt", "text/plain", notes),
		uploaded(t, fx.s, draft, "old mail.eml", "message/rfc822", []byte("Subject: x\n\nhi\n")),
		uploaded(t, fx.s, draft, "empty.bin", "", nil),
		uploaded(t, fx.s, draft, "plan copy.pdf", "application/pdf", zeros), // the same bytes under two names
	}
	v.Set("files", manifest(t, files...))
	if w := postSend(fx.s, v); w.Code != http.StatusSeeOther {
		t.Fatalf("send: %d\n%s", w.Code, w.Body)
	}
	m := lastSent(t, fx.sync, "personal") // and no bare CR or LF, no long line
	mt, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/mixed" {
		t.Fatalf("Content-Type %q: %v", m.Header.Get("Content-Type"), err)
	}
	mr := multipart.NewReader(m.Body, params["boundary"])
	p, err := mr.NextRawPart()
	if err != nil {
		t.Fatal(err)
	}
	// The text and its HTML twin, as without files.
	if mt, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type")); mt != "multipart/alternative" || len(p.Header) != 1 {
		t.Errorf("first part %v", p.Header)
	}
	want := []struct {
		name, ctype string
		fallback    string // Content-Type's name
		data        []byte
	}{
		{`the "plan".pdf`, "application/pdf", `the "plan".pdf`, zeros},
		{"Überblick €.txt", "text/plain", "_berblick _.txt", notes},
		{"old mail.eml", octetStream, "old mail.eml", []byte("Subject: x\n\nhi\n")},
		{"empty.bin", octetStream, "empty.bin", nil},
		{"plan copy.pdf", "application/pdf", "plan copy.pdf", zeros},
	}
	for i, c := range want {
		p, err := mr.NextRawPart()
		if err != nil {
			t.Fatalf("part %d: %v", i, err)
		}
		if p.Header.Get("Content-Transfer-Encoding") != "base64" {
			t.Errorf("%s: %v", c.name, p.Header)
		}
		for h, key := range map[string]string{"Content-Type": "name", "Content-Disposition": "filename"} {
			raw := p.Header.Get(h)
			val, params, err := mime.ParseMediaType(raw)
			if wantName := map[string]string{"name": c.fallback, "filename": c.name}[key]; err != nil || params[key] != wantName {
				t.Errorf("%s: %q: %v", c.name, raw, err)
			}
			if wantVal := map[string]string{"name": c.ctype, "filename": "attachment"}[key]; val != wantVal {
				t.Errorf("%s: %s %q, want %q", c.name, h, val, wantVal)
			}
			if key == "name" && c.ctype == "text/plain" && params["charset"] != "utf-8" {
				t.Errorf("%s: %q without its charset", c.name, raw)
			}
			for i := range len(raw) {
				if raw[i] >= 0x80 {
					t.Errorf("%s: a raw byte in %q", c.name, raw)
				}
			}
		}
		b64, _ := io.ReadAll(p)
		lines := strings.Split(strings.TrimSuffix(string(b64), "\r\n"), "\r\n")
		for j, l := range lines {
			if len(l) > 76 || j < len(lines)-1 && len(l) != 76 {
				t.Errorf("%s: line %d of %d", c.name, j, len(l))
			}
		}
		if got := decode64(t, b64); !bytes.Equal(got, c.data) {
			t.Errorf("%s: %d bytes, want %d", c.name, len(got), len(c.data))
		}
	}
	if _, err := mr.NextRawPart(); err != io.EOF {
		t.Errorf("after the files: %v", err)
	}

	// notmuch, pneu's own reader (GMime), has every name whole.
	a := fx.env.Account(t, "personal")
	if err := os.WriteFile(filepath.Join(a.Root, "gmail", "mail", "cur", "sent-files:2,S"), fx.sync.sent[0].raw, 0o600); err != nil {
		t.Fatal(err)
	}
	a.Notmuch(t, "new")
	var names []string
	for _, m := range regexp.MustCompile(`"filename": ("(?:[^"\\]|\\.)*")`).FindAllSubmatch(
		a.Notmuch(t, "show", "--format=json", "--entire-thread=false", testmail.QuoteID(strings.Trim(v.Get("message_id"), "<>"))), -1) {
		var name string
		if err := json.Unmarshal(m[1], &name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	for _, c := range want {
		if !slices.Contains(names, c.name) {
			t.Errorf("notmuch has no %q: %q", c.name, names)
		}
	}
}

func decode64(t *testing.T, b []byte) []byte {
	t.Helper()
	out, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(string(b), "\r\n", ""))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The hash of a message without files is what it was before there were
// any: the literal was computed by the build before this one.
func TestHashWithoutFiles(t *testing.T) {
	t.Parallel()
	page := composePage{To: "Sam Ortega <sam@ortega.example>", Cc: "priya.n@fastmail.example", Bcc: "robin@northwind.example",
		Subject: "Café", Body: "Hello\r\n\r\n> quoted\r\n", InReplyTo: "<a@b.example>", References: "<z@b.example> <a@b.example>",
		MessageID: "<0123456789abcdef0123456789abcdef@pneu.host>"}
	hash := func(files string) string {
		t.Helper()
		page.Files = files
		o, err := prepareMessage(page)
		if err != nil {
			t.Fatal(err)
		}
		return o.hash("personal")
	}
	const before = "3530f5af018bfa23dd31a51625f4aaa7f422d7995631758ef239502891e2d4d4"
	if got := hash(""); got != before {
		t.Errorf("no files: %s", got)
	}
	if got := hash("[]"); got != before {
		t.Errorf("an empty manifest: %s", got)
	}
	a := fileEntry{ID: strings.Repeat("ab", 32), Name: "a", Type: "text/plain", Size: 1}
	b, c, d := a, a, a
	b.ID, c.Name, d.Type = strings.Repeat("cd", 32), "b", "text/html"
	seen := map[string]string{before: "none"}
	for name, files := range map[string][]fileEntry{"a": {a}, "id": {b}, "name": {c}, "type": {d}, "a twice": {a, a}, "a then name": {a, c}, "name then a": {c, a}} {
		h := hash(manifest(t, files...))
		if was, ok := seen[h]; ok {
			t.Errorf("%s hashes as %s", name, was)
		}
		seen[h] = name
	}
	// Where it is placed, too, for when it can be inline.
	o := outgoing{files: []outFile{{id: a.ID, name: a.Name, typ: a.Type}}}
	at := o.hash("personal")
	o.files[0].inline = true
	if o.hash("personal") == at {
		t.Error("inline hashes as attached")
	}
}

// A message with only attached files is what the build before inline images
// sent, and its record still matches: both literals are that build's. One
// of them has the name a marker in the text gives.
func TestAttachedAsBefore(t *testing.T) {
	t.Parallel()
	o, err := prepareMessage(composePage{To: "Sam Ortega <sam@ortega.example>", Subject: "Plans",
		Body:      "Here.\r\n[image: shot.png]\r\n\r\nOn Monday Sam wrote:\r\n> [image: shot.png]\r\n",
		InReplyTo: "<a@b.example>", References: "<a@b.example>", MessageID: "<" + draftHex + "@pneu.host>",
		Files: manifest(t, fileEntry{ID: strings.Repeat("ab", 32), Name: "shot.png", Type: "image/png", Size: 14},
			fileEntry{ID: strings.Repeat("cd", 32), Name: "café.txt", Type: "text/plain", Size: 5})})
	if err != nil {
		t.Fatal(err)
	}
	if got := o.hash("personal"); got != "ad92dcc1c616bda363a90ad9d6624dfbf6b55a2b6d48fcc7ed19ee632bc29e6a" {
		t.Errorf("hash %s", got)
	}
	o.files[0].data, o.files[1].data = pngFile, []byte("notes")
	const want = `From: Robin <robin@northwind.example>
To: Sam Ortega <sam@ortega.example>
Subject: Plans
Date: Mon, 15 Dec 2025 12:00:00 +0000
Message-ID: <0123456789abcdef0123456789abcdef@pneu.host>
In-Reply-To: <a@b.example>
References: <a@b.example>
MIME-Version: 1.0
Content-Type: multipart/mixed;
 boundary="B1"

--B1
Content-Type: multipart/alternative;
 boundary="B2"

--B2
Content-Type: text/plain; charset=utf-8
Content-Transfer-Encoding: 7bit

Here.
[image: shot.png]

On Monday Sam wrote:
> [image: shot.png]

--B2
Content-Type: text/html; charset=utf-8
Content-Transfer-Encoding: 7bit

Here.<br>
[image: shot.png]<br>
<br>
<div class="gmail_quote"><div dir="ltr" class="gmail_attr">On Monday Sam wrote:<br></div><blockquote class="gmail_quote" style="margin:0 0 0 .8ex;border-left:1px solid #ccc;padding-left:1ex">[image: shot.png]<br>
</blockquote></div>

--B2--

--B1
Content-Type: image/png;
 name="shot.png"
Content-Disposition: attachment;
 filename="shot.png"
Content-Transfer-Encoding: base64

iVBORw0KGgpwaXhlbHM=

--B1
Content-Type: text/plain; charset=utf-8;
 name="caf_.txt"
Content-Disposition: attachment;
 filename*=UTF-8''caf%C3%A9.txt
Content-Transfer-Encoding: base64

bm90ZXM=

--B1--
`
	got := string(o.render(mail.Address{Name: "Robin", Address: "robin@northwind.example"}, time.Date(2025, 12, 15, 12, 0, 0, 0, time.UTC)))
	for i, b := range slices.Compact(regexp.MustCompile(`boundary="([^"]+)"`).FindAllString(got, -1)) {
		b = strings.Trim(strings.TrimPrefix(b, "boundary="), `"`)
		got = strings.ReplaceAll(got, b, "B"+strconv.Itoa(i+1))
	}
	if want := strings.ReplaceAll(want, "\n", "\r\n"); got != want {
		t.Errorf("got\n%s", got)
	}
}

// compose.js's half of these cases is in web/compose.test.js.
func TestInlineCases(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../testdata/compose/inline.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Placed []struct {
			Name, Body string
			Files      []fileEntry
			Live       []int
		}
		Names []struct{ Name, Want string }
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases.Placed) < 20 || len(cases.Names) < 10 {
		t.Fatalf("%d cases and %d names", len(cases.Placed), len(cases.Names))
	}
	for _, c := range cases.Placed {
		var live []string
		for i := range c.Files {
			c.Files[i].ID, c.Files[i].Type = fmt.Sprintf("%064x", i), "image/png"
			if slices.Contains(c.Live, i) {
				live = append(live, c.Files[i].ID)
			}
		}
		page := composePage{To: "sam@ortega.example", Body: c.Body, MessageID: "<" + draftHex + "@pneu.host>", Files: manifest(t, c.Files...)}
		o, err := prepareMessage(page)
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		var got []string
		images := 0
		for _, f := range o.files {
			got = append(got, f.id)
			if f.inline {
				images++
			}
		}
		if !slices.Equal(got, live) {
			t.Errorf("%s: %v, want %v", c.Name, got, live)
		}
		// What is placed is what the HTML shows.
		msg := string(o.render(mail.Address{Address: "robin@northwind.example"}, time.Now()))
		shown := map[string]bool{}
		for _, m := range regexp.MustCompile(`<img src="cid:([^"]+)"`).FindAllStringSubmatch(msg, -1) {
			shown[m[1]] = true
		}
		if len(shown) != images || strings.Count(msg, "Content-ID: ") != images {
			t.Errorf("%s: shows %v of %d", c.Name, shown, images)
		}
	}
	for _, c := range cases.Names {
		if got := fileName(c.Want); got != c.Want {
			t.Errorf("%q: the server makes it %q", c.Want, got)
		}
	}
}

// An inline image the text doesn't place is no part of the message.
func TestHashWithoutUnplaced(t *testing.T) {
	t.Parallel()
	a := fileEntry{ID: strings.Repeat("ab", 32), Name: "a.png", Type: "image/png", Size: 1, Inline: true}
	b := fileEntry{ID: strings.Repeat("cd", 32), Name: "b.png", Type: "image/png", Size: 1, Inline: true}
	hash := func(body string, files ...fileEntry) string {
		t.Helper()
		page := composePage{To: "sam@ortega.example", Body: body, MessageID: "<" + draftHex + "@pneu.host>"}
		if len(files) > 0 {
			page.Files = manifest(t, files...)
		}
		o, err := prepareMessage(page)
		if err != nil {
			t.Fatal(err)
		}
		return o.hash("personal")
	}
	if hash("[image: b.png]", a, b) != hash("[image: b.png]", b) || hash("hi", a, b) != hash("hi") {
		t.Error("an unplaced image is in the hash")
	}
	if hash("[image: b.png]", b) == hash("[image: b.png]") {
		t.Error("a placed one isn't")
	}
}

func pngOf(t *testing.T, width int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, width, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// sendInline sends v with files, and gives the message as notmuch has it,
// with the HTML it shows.
func sendInline(t *testing.T, fx tagFixture, v url.Values, files ...fileEntry) (notmuch.Message, string) {
	t.Helper()
	v.Set("files", manifest(t, files...))
	if w := postSend(fx.s, v); w.Code != http.StatusSeeOther {
		t.Fatalf("send: %d\n%s", w.Code, w.Body)
	}
	lastSent(t, fx.sync, "personal")
	a := fx.env.Account(t, "personal")
	if err := os.WriteFile(filepath.Join(a.Root, "gmail", "mail", "cur", "sent-inline:2,S"), fx.sync.sent[0].raw, 0o600); err != nil {
		t.Fatal(err)
	}
	a.Notmuch(t, "new")
	msg, err := fx.s.byName["personal"].Message(t.Context(), strings.Trim(v.Get("message_id"), "<>"))
	if err != nil {
		t.Fatal(err)
	}
	htm := ""
	notmuch.Walk(msg.Body, func(p *notmuch.Part) bool {
		if lowerType(p) == "text/html" {
			htm = p.Content
		}
		return true
	})
	return msg, htm
}

// shape is a message's parts as a line: each type, its disposition and
// name, its children in brackets.
func shape(parts []notmuch.Part) string {
	var out []string
	for _, p := range parts {
		s := strings.TrimPrefix(lowerType(&p), "multipart/")
		if p.ContentDisposition != "" {
			s += " " + strings.ToLower(p.ContentDisposition) + " " + p.Filename
		}
		if len(p.Children) > 0 {
			s += "[" + shape(p.Children) + "]"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

// The message with images in its text, as Go and notmuch both read it: the
// layers, each image once and under the Content-ID the HTML names, at its
// width up to the cap, and nothing of an image taken out.
func TestSendInline(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	v := replyForm(t, fx.s, "personal", cabin3, false).values
	draft := draftOf(v.Get("message_id"))
	up := func(name string, b []byte) fileEntry {
		e := uploaded(t, fx.s, draft, name, "", b)
		e.Inline = true
		return e
	}
	wide, small := pngOf(t, 1600), pngOf(t, 200)
	webp := []byte("RIFF\x10\x00\x00\x00WEBPVP8 pixels")
	first, twice, uni, gone := up(`the "plan" & <b>.png`, wide), up("small.png", small), up("Überblick €.webp", webp), up("gone.png", pngOf(t, 3))
	same := up("same bytes.png", small)
	notes := uploaded(t, fx.s, draft, "notes.txt", "text/plain", []byte("notes"))
	att := uploaded(t, fx.s, draft, "small.png", "image/png", small) // attached, beside the one shown
	v.Set("body", "Look:\r\n[image: "+first.Name+"]\r\n [image: small.png]\r\n[image: small.png]\r\n[image: "+uni.Name+"]\r\n[image: same bytes.png]\r\n"+
		strings.ReplaceAll(v.Get("body"), "\n", "\r\n")+"> [image: gone.png]\r\n")
	msg, htm := sendInline(t, fx, v, first, notes, twice, uni, att, gone, same)

	if got, want := shape(msg.Body), `mixed[related[alternative[text/plain, text/html], image/png inline the "plan" & <b>.png, image/png inline small.png, image/webp inline Überblick €.webp, image/png inline same bytes.png], text/plain attachment notes.txt, image/png attachment small.png]`; got != want {
		t.Fatalf("parts\n%s\nwant\n%s", got, want)
	}
	// The parts' bytes by Content-ID, from Go's parser.
	m := lastSent(t, fx.sync, "personal")
	_, params, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
	p, err := multipart.NewReader(m.Body, params["boundary"]).NextRawPart()
	if err != nil {
		t.Fatal(err)
	}
	mt, params, err := mime.ParseMediaType(p.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/related" || params["type"] != "multipart/alternative" {
		t.Fatalf("%q: %v", p.Header.Get("Content-Type"), err)
	}
	byCID := map[string][]byte{}
	rel := multipart.NewReader(p, params["boundary"])
	for i := 0; ; i++ {
		p, err := rel.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		if i > 0 {
			byCID[strings.Trim(p.Header.Get("Content-Id"), "<>")] = decode64(t, b)
		}
	}
	// What notmuch gives each id, the HTML's tags name in order.
	var cids []string
	notmuch.Walk(msg.Body, func(p *notmuch.Part) bool {
		if strings.EqualFold(p.ContentDisposition, "inline") {
			cids = append(cids, p.ContentID)
		}
		return true
	})
	if len(cids) != 4 || len(byCID) != 4 {
		t.Fatalf("Content-IDs %q, %d by Go", cids, len(byCID))
	}
	tags := regexp.MustCompile(`<img src="cid:([^"]+)" alt="([^"]*)"( width="\d+")? style="max-width:100%;height:auto"><br>\n`).FindAllStringSubmatch(htm, -1)
	want := []struct {
		cid, name, width string
		data             []byte
	}{
		{cids[0], first.Name, ` width="640"`, wide}, {cids[1], "small.png", ` width="200"`, small}, {cids[1], "small.png", ` width="200"`, small},
		{cids[2], uni.Name, "", webp}, {cids[3], "same bytes.png", ` width="200"`, small},
	}
	if len(tags) != len(want) || strings.Count(htm, "<img") != len(want) {
		t.Fatalf("HTML:\n%s", htm)
	}
	for i, w := range want {
		if g := tags[i]; g[1] != w.cid || html.UnescapeString(g[2]) != w.name || strings.Contains(g[2], "<") || g[3] != w.width || !bytes.Equal(byCID[w.cid], w.data) {
			t.Errorf("image %d: %q, want %s %s%s", i, g[0], w.cid, w.name, w.width)
		}
	}
	if !strings.Contains(htm, "[image: gone.png]<br>") || !strings.Contains(htm, `<blockquote class="gmail_quote"`) {
		t.Errorf("the quote:\n%s", htm)
	}
}

// Images alone need no mixed, and a twin though nothing is quoted; taken out
// of the text, not even that.
func TestSendInlineAlone(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		"[image: a.png]": "related[alternative[text/plain, text/html], image/png inline a.png]",
		"no image":       "text/plain",
	} {
		fx := newTagFixture(t)
		v, draft := filesForm(t, fx, nil)
		e := uploaded(t, fx.s, draft, "a.png", "", pngFile) // no size to read
		e.Inline = true
		v.Set("body", body)
		msg, htm := sendInline(t, fx, v, e)
		if got := shape(msg.Body); got != want {
			t.Errorf("%s: %s", body, got)
		}
		if strings.Contains(htm, "width=") {
			t.Errorf("%s: %s", body, htm)
		}
	}
}

// The bytes are still the type the manifest says when they go.
func TestSendInlineNoImage(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	v, draft := filesForm(t, fx, nil)
	e := uploaded(t, fx.s, draft, "a.png", "", []byte("GIF89a"))
	if e.Type != "image/gif" {
		t.Fatalf("%+v", e)
	}
	e.Type, e.Inline = "image/png", true
	v.Set("body", "[image: a.png]")
	v.Set("files", manifest(t, e))
	w := postSend(fx.s, v)
	if f := parseForm(t, w.Body.String()); w.Code != http.StatusConflict || !strings.Contains(f.err, "“a.png”") || fx.sync.sends() != 0 {
		t.Errorf("%d %q, %d sends", w.Code, f.err, fx.sync.sends())
	} else if f.values.Get("files") != v.Get("files") || f.values.Get("body") != v.Get("body") {
		t.Errorf("re-rendered with %q and files %q", f.values.Get("body"), f.values.Get("files"))
	}
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != sendRejected {
		t.Errorf("recorded %q", rec.Result)
	}
}

// Nothing is said of the files before the reservation; a fresh one that
// fails on them is rejected with gmi never started, and the form comes
// back with its manifest.
func TestSendFileProblems(t *testing.T) {
	t.Parallel()
	id := shaHex([]byte("x"))
	cases := map[string]struct {
		spoil  func(t *testing.T, s *Server, draft string)
		status int
		msg    string
	}{
		"missing":      {func(t *testing.T, s *Server, draft string) { os.Remove(filepath.Join(draftDir(s, draft), id)) }, http.StatusConflict, "no longer has “a.txt”"},
		"no directory": {func(t *testing.T, s *Server, draft string) { s.Outbox.drop(draft) }, http.StatusConflict, "no longer has “a.txt”"},
		"damaged": {func(t *testing.T, s *Server, draft string) {
			os.WriteFile(filepath.Join(draftDir(s, draft), id), []byte("y"), 0o600)
		}, http.StatusConflict, "no longer has “a.txt”"},
		"a link": {func(t *testing.T, s *Server, draft string) {
			p := filepath.Join(draftDir(s, draft), id)
			os.Rename(p, filepath.Join(s.Outbox.dir, "away"))
			os.Symlink(filepath.Join(s.Outbox.dir, "away"), p)
		}, http.StatusConflict, "no longer has “a.txt”"},
		"no outbox": {func(t *testing.T, s *Server, draft string) { s.Outbox = nil }, http.StatusServiceUnavailable, "no outbox"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newTagFixture(t)
			v, draft := filesForm(t, fx, map[string][]byte{"a.txt": []byte("x"), "b.txt": []byte("z")})
			outbox := fx.s.Outbox
			c.spoil(t, fx.s, draft)
			w := postSend(fx.s, v)
			f := parseForm(t, w.Body.String())
			if w.Code != c.status || !strings.Contains(f.err, c.msg) || fx.sync.sends() != 0 {
				t.Fatalf("%d %q, %d sends", w.Code, f.err, fx.sync.sends())
			}
			if rec, found := sendRecordOf(t, fx.s, v); !found || rec.Result != sendRejected {
				t.Errorf("recorded %+v", rec)
			}
			if f.values.Get("files") != v.Get("files") || f.values.Get("message_id") != v.Get("message_id") {
				t.Errorf("re-rendered with files %q", f.values.Get("files"))
			}
			if name != "no directory" && !exists(filepath.Join(outbox.dir, draft, shaHex([]byte("z")))) {
				t.Error("a rejected send took the outbox")
			}
			// Attached again, the same draft goes.
			fx.s.Outbox = outbox
			os.Remove(filepath.Join(outbox.dir, draft, id))
			uploaded(t, fx.s, draft, "a.txt", "", []byte("x"))
			uploaded(t, fx.s, draft, "b.txt", "", []byte("z"))
			if w := postSend(fx.s, v); w.Code != http.StatusSeeOther || fx.sync.sends() != 1 {
				t.Errorf("retry: %d, %d sends", w.Code, fx.sync.sends())
			}
		})
	}
}

// A manifest that isn't one is the form's fault, before any reservation.
func TestSendBadManifest(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	v, _ := filesForm(t, fx, map[string][]byte{"a.txt": []byte("x")})
	v.Set("files", strings.Replace(v.Get("files"), `"inline":false`, `"inline":true`, 1))
	w := postSend(fx.s, v)
	if f := parseForm(t, w.Body.String()); w.Code != http.StatusBadRequest || f.err != errManifest.Error() || f.values.Get("files") != v.Get("files") {
		t.Errorf("%d %q", w.Code, f.err)
	}
	if _, found := sendRecordOf(t, fx.s, v); found || fx.sync.sends() != 0 {
		t.Error("reserved or sent")
	}
}

// The rendered message's own length is the rule, before gmi starts.
func TestSendTooBig(t *testing.T) {
	t.Parallel()
	fx := newTagFixture(t)
	big := bytes.Repeat([]byte("0123456789abcdef"), maxFilesBytes/16)
	// Each fits an upload; as base64 the pair is past the limit, the one isn't.
	v, draft := filesForm(t, fx, map[string][]byte{"big": big, "more": big[:1_000_000]})
	w := postSend(fx.s, v)
	if w.Code != http.StatusRequestEntityTooLarge || parseForm(t, w.Body.String()).err != msgTooBig || fx.sync.sends() != 0 {
		t.Fatalf("%d, %d sends", w.Code, fx.sync.sends())
	}
	if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != sendRejected {
		t.Errorf("recorded %q", rec.Result)
	}
	all := v.Get("files")
	// Past it before base64, the files aren't even read.
	var entries []fileEntry
	if err := json.Unmarshal([]byte(all), &entries); err != nil {
		t.Fatal(err)
	}
	v.Set("files", manifest(t, entries[0], entries[0]))
	if w := postSend(fx.s, v); w.Code != http.StatusRequestEntityTooLarge || fx.sync.sends() != 0 {
		t.Errorf("twice: %d, %d sends", w.Code, fx.sync.sends())
	}
	if _, err := fx.s.Outbox.load(draft, []outFile{{id: entries[0].ID}, {id: entries[0].ID}}); !errors.Is(err, errFilesBig) {
		t.Errorf("load: %v", err)
	}
	v.Set("files", manifest(t, entries[0]))
	if w := postSend(fx.s, v); w.Code != http.StatusSeeOther || fx.sync.sends() != 1 {
		t.Fatalf("the limit's worth: %d, %d sends", w.Code, fx.sync.sends())
	}
	if n := len(fx.sync.sent[0].raw); n > maxMessageBytes || n < maxFilesBytes*4/3 {
		t.Errorf("a message of %d bytes", n)
	}
}

// What each outcome does to the outbox: gone once Gmail has the message,
// kept for any other. A repeat is answered from the record with the
// directory gone.
func TestSendOutcomesAndOutbox(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, out string
		err       error
		status    int
		msg       string // "" for the sent redirect
		kept      bool
	}{
		{"accepted", "", nil, http.StatusSeeOther, "", false},
		{"accepted, no local copy", "sending message, from: x..\nreceiving content (1) ...\nXapianError", errors.New("exit 1"), http.StatusBadGateway, msgSentNoCopy, false},
		{"unknown", "sending message, from: x..\nTimeoutError", errors.New("exit 1"), http.StatusBadGateway, msgMaybeSent, true},
		{"busy", "", gmi.ErrBusy, http.StatusServiceUnavailable, msgBusy, true},
		{"rejected", "Traceback", errors.New("exit 1"), http.StatusBadGateway, "Not sent: exit 1", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newTagFixture(t)
			v, draft := filesForm(t, fx, map[string][]byte{"a.txt": []byte("x")})
			shot := uploaded(t, fx.s, draft, "shot.gif", "", []byte("GIF89a"))
			shot.Inline = true
			v.Set("files", manifest(t, uploaded(t, fx.s, draft, "a.txt", "", []byte("x")), shot))
			v.Set("body", "Look:\n[image: shot.gif]")
			setSend(fx, c.out, c.err)
			answer := func(w *httptest.ResponseRecorder) string {
				if w.Code == http.StatusSeeOther {
					return ""
				}
				return parseForm(t, w.Body.String()).err
			}
			if w := postSend(fx.s, v); w.Code != c.status || answer(w) != c.msg {
				t.Fatalf("%d", w.Code)
			}
			if got := exists(draftDir(fx.s, draft)); got != c.kept {
				t.Fatalf("outbox there %v, want %v", got, c.kept)
			}
			rec, _ := sendRecordOf(t, fx.s, v)
			if rec.Result == sendRejected {
				return // a retry is a fresh send: TestSendFileProblems
			}
			fx.s.Outbox.drop(draft)
			w := postSend(fx.s, v)
			if answer(w) != c.msg || c.msg != "" && w.Code != http.StatusConflict || fx.sync.sends() != 1 {
				t.Errorf("repeat: %d %q, %d sends", w.Code, answer(w), fx.sync.sends())
			}
			// The same draft with its image out of the text, or its files
			// removed, is another message.
			without := maps.Clone(v)
			without.Set("body", "Look:")
			if w := postSend(fx.s, without); answer(w) != msgChanged || fx.sync.sends() != 1 {
				t.Errorf("without the image: %d, %d sends", w.Code, fx.sync.sends())
			}
			v.Set("files", "")
			if w := postSend(fx.s, v); answer(w) != msgChanged || fx.sync.sends() != 1 {
				t.Errorf("without the files: %d, %d sends", w.Code, fx.sync.sends())
			}
		})
	}
}

// A draft's box (docs/compose-files.md, "Where the bytes live"): the form's
// outbox names where its files are, whatever id it is sent under (a
// settle's new one), on the desk and the phone alike; the files load from
// it and it goes once Gmail has them, and only then; a repeat is answered
// from the record whatever box it names, for the hash doesn't carry it;
// and an outbox that isn't exactly 32 lowercase hex is refused before
// anything is reserved. Without the field the box is the id's own: the
// desk's form, TestSendOutcomesAndOutbox.
func TestSendBox(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, out string
		err       error
		kept      bool
	}{
		{"accepted", "", nil, false},
		{"accepted, no local copy", "sending message, from: x..\nreceiving content (1) ...\nXapianError", errors.New("exit 1"), false},
		{"unknown", "sending message, from: x..\nTimeoutError", errors.New("exit 1"), true},
		{"busy", "", gmi.ErrBusy, true},
	} {
		for _, phone := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, phone %v", c.name, phone), func(t *testing.T) {
				fx := newTagFixture(t)
				v, box := filesForm(t, fx, map[string][]byte{"a.txt": []byte("the box's own\n")})
				// The id the draft goes on with is another; its own
				// directory, were it read, has nothing.
				v.Set("message_id", newMessageID())
				v.Set("outbox", box)
				setSend(fx, c.out, c.err)
				var w *httptest.ResponseRecorder
				if phone {
					w = phoneSend(fx.s.PhoneHandler(pairedPhone()), "/send", v)
				} else {
					w = postSend(fx.s, v)
				}
				if fx.sync.sends() != 1 {
					t.Fatalf("%d sends: %d %s", fx.sync.sends(), w.Code, w.Body)
				}
				if c.err == nil {
					raw, _ := io.ReadAll(lastSent(t, fx.sync, "personal").Body)
					if !bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString([]byte("the box's own\n")))) {
						t.Error("the box's file wasn't sent")
					}
				}
				if got := exists(draftDir(fx.s, box)); got != c.kept {
					t.Errorf("box there %v, want %v", got, c.kept)
				}
				rec, _ := sendRecordOf(t, fx.s, v)
				if rec.Result == sendRejected {
					return
				}
				// A repeat names another box: answered from the record.
				v.Set("outbox", strings.Repeat("0", 32))
				before := w.Code
				if phone {
					w = phoneSend(fx.s.PhoneHandler(pairedPhone()), "/send", v)
				} else {
					w = postSend(fx.s, v)
				}
				if fx.sync.sends() != 1 || c.err == nil && w.Code != before || c.err != nil && w.Code != http.StatusConflict {
					t.Errorf("repeat with another box: %d, %d sends", w.Code, fx.sync.sends())
				}
				if phone && c.err == nil && answerOf(t, w)["state"] != "sent" {
					t.Errorf("repeat with another box: %s", w.Body)
				}
			})
		}
	}

	fx := newTagFixture(t)
	h := fx.s.PhoneHandler(pairedPhone())
	v, box := filesForm(t, fx, map[string][]byte{"a.txt": []byte("x")})
	v.Set("files", "")
	for _, bad := range [][]string{{""}, {strings.ToUpper(box)}, {box[:31]}, {box + "0"}, {"../" + box[3:]}, {box, box}} {
		u := maps.Clone(v)
		u["outbox"] = bad
		u.Set("message_id", newMessageID())
		expect(t, fmt.Sprint(bad), phoneSend(h, "/send", u), 400, map[string]any{"state": "refused", "error": "Bad outbox."})
		if w := postSend(fx.s, u); w.Code != http.StatusBadRequest || parseForm(t, w.Body.String()).err != "Bad outbox." {
			t.Errorf("%q on the desk: %d", bad, w.Code)
		}
		if _, found := sendRecordOf(t, fx.s, u); found {
			t.Errorf("%q: reserved", bad)
		}
	}
	if fx.sync.sends() != 0 {
		t.Errorf("%d sends", fx.sync.sends())
	}
}
