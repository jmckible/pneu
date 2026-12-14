// Package phonelab is the launch experiment of docs/phone-local.md, step 0:
// one small list of invented rows, opened three ways from an iPhone's Home
// Screen, each page timing itself and reporting the numbers here.
//
//	/online/  the app's shape today: a no-store page the server renders
//	/local/   a shell a service worker serves from Cache Storage, its
//	          rows from IndexedDB, refreshed from /data/rows.json
//	/swr/     the online page, kept by the HTTP cache under
//	          stale-while-revalidate: the baseline with no worker
//
// It shares nothing with the app: no mail, no pairing, no cookie, none of
// internal/web. It listens on loopback only; `tailscale serve` in front of
// it gives a phone a trusted HTTPS origin (cmd/phonelab says how). That
// origin is this machine's name on another port, and a cookie ignores the
// port, so the app's session cookie reaches these handlers from a browser
// that holds one: no header's value is ever written to a log or a result
// beyond the three Sec-Fetch words the trace names (meta), and the one
// cookie the lab sets is its own, a constant with the session cookie's
// attributes, there only so the trace can say which requests carry it.
package phonelab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed static
var files embed.FS

// pageCSP is every page's policy, and the one the worker gives the shell
// it serves (worker.js is handed the same string).
const pageCSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; worker-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// localManifest is the local variant's web app manifest. With none, iOS
// takes the directory the icon was added from as the app, and a page
// outside it opens under Safari's bar (first sitting, run 7). This one
// starts the app in the worker's directory and names the whole origin as
// the app. iOS reads it when the icon is added.
const localManifest = `{"name":"lab local","short_name":"lab local","start_url":"/local/","scope":"/","display":"standalone"}
`

// workerCSP is the worker script's own: it may fetch its origin, to
// install the shell, and nothing else.
const workerCSP = "default-src 'none'; connect-src 'self'"

const pinned = "public, max-age=31536000, immutable"

// asset is one file under static/ a page names by its hash.
type asset struct {
	typ  string
	body []byte
	v    string
}

func (a asset) url(name string) string { return "/static/" + name + "?v=" + a.v }

// Lab is the server's state: how it answers, and which rows and shell are
// current. Commands change it (Command).
type Lab struct {
	out io.Writer // one JSON line per result
	log io.Writer // one readable line per result
	// Trace, when set, gets a line for each request as it arrives: the
	// time, the route's pattern (never the path as sent) and what the
	// request carried (meta). It shows what nothing on the phone can: when
	// iOS asks for the worker script or the manifest, and as what.
	Trace     io.Writer
	assets    map[string]asset
	page      *template.Template
	worker    string
	index     []byte
	thread    []byte
	swrThread []byte
	now       func() time.Time

	mu    sync.Mutex
	delay time.Duration
	hang  bool
	wake  chan struct{} // closed when the mode changes
	gen   int
	shell int
	bad   bool // the current shell's local.js is served a byte off its hash
}

// New is a lab writing results to out as JSON lines and to log as text.
func New(out, log io.Writer) (*Lab, error) {
	l := &Lab{out: out, log: log, assets: map[string]asset{}, now: time.Now, wake: make(chan struct{}), gen: 1, shell: 1}
	for name, typ := range map[string]string{
		"lab.css":  "text/css; charset=utf-8",
		"lab.js":   "text/javascript; charset=utf-8",
		"local.js": "text/javascript; charset=utf-8",
	} {
		b, err := files.ReadFile("static/" + name)
		if err != nil {
			return nil, err
		}
		l.assets[name] = asset{typ, b, sum(b)[:16]}
	}
	var err error
	if l.page, err = template.ParseFS(files, "static/page.html"); err != nil {
		return nil, err
	}
	w, err := files.ReadFile("static/worker.js")
	if err != nil {
		return nil, err
	}
	l.worker = string(w)
	if l.index, err = files.ReadFile("static/index.html"); err != nil {
		return nil, err
	}
	if l.thread, err = files.ReadFile("static/thread.html"); err != nil {
		return nil, err
	}
	if l.swrThread, err = files.ReadFile("static/swrthread.html"); err != nil {
		return nil, err
	}
	return l, nil
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Handler is the lab's routes. Every GET waits out the current mode
// (slow, hang); the results route never does.
func (l *Lab) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", l.wait(func(w http.ResponseWriter, r *http.Request) {
		l.html(w, "no-store", l.index)
	}))
	mux.HandleFunc("GET /online/{$}", l.wait(l.rendered("online", "no-store")))
	mux.HandleFunc("GET /swr/{$}", l.wait(l.rendered("swr", "private, max-age=0, stale-while-revalidate=604800")))
	mux.HandleFunc("GET /local/{$}", l.wait(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		shell := l.shell
		l.mu.Unlock()
		l.html(w, "no-store", l.shellDoc(shell))
	}))
	mux.HandleFunc("GET /local/worker.js", l.wait(l.workerScript))
	mux.HandleFunc("GET /local/app.webmanifest", l.wait(func(w http.ResponseWriter, r *http.Request) {
		l.headers(w, "application/manifest+json", "no-store", pageCSP)
		io.WriteString(w, localManifest)
	}))
	mux.HandleFunc("GET /static/{name}", l.wait(l.static))
	mux.HandleFunc("GET /data/rows.json", l.wait(l.rowsJSON))
	mux.HandleFunc("GET /thread/{$}", l.wait(func(w http.ResponseWriter, r *http.Request) {
		l.html(w, "no-store", l.thread)
	}))
	mux.HandleFunc("GET /swr/thread/{$}", l.wait(func(w http.ResponseWriter, r *http.Request) {
		l.html(w, "no-store", l.swrThread)
	}))
	mux.HandleFunc("POST /lab/t", l.results)
	return mux
}

func (l *Lab) wait(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if l.Trace != nil {
			fmt.Fprintf(l.Trace, "%s  %s  %s\n", l.now().Format("15:04:05.000"), r.Pattern, meta(r))
		}
		if !l.waitMode(r.Context()) {
			return
		}
		h(w, r)
	}
}

// waitMode holds a request for the current mode: the delay, or for as
// long as the lab hangs. False: the request ended first.
func (l *Lab) waitMode(ctx context.Context) bool {
	l.mu.Lock()
	delay, hang, wake := l.delay, l.hang, l.wake
	l.mu.Unlock()
	for hang {
		select {
		case <-wake:
		case <-ctx.Done():
			return false
		}
		l.mu.Lock()
		delay, hang, wake = l.delay, l.hang, l.wake
		l.mu.Unlock()
	}
	if delay <= 0 {
		return true
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// labCookie is the lab's own cookie, with the attributes of the app's
// session cookie: which of iOS's own requests (the manifest's above all)
// carry a Strict cookie decides how the real routes can admit them.
const labCookie = "__Host-lab"

var fetchWord = regexp.MustCompile(`^[a-z-]{1,20}$`)

// meta is what a request carried, for the trace: its three Sec-Fetch
// fields and Service-Worker (which a browser sends when it fetches a
// worker script, and the phone listener's gate reads), each as sent only
// if it is a short lowercase word, and whether the lab's own cookie came
// with it. No other header, and no value of any cookie, is read.
func meta(r *http.Request) string {
	word := func(name string) string {
		vs := r.Header.Values(name)
		switch {
		case len(vs) == 0:
			return "-"
		case len(vs) > 1 || !fetchWord.MatchString(vs[0]):
			return "other"
		}
		return vs[0]
	}
	cookie := "no-cookie"
	if _, err := r.Cookie(labCookie); err == nil {
		cookie = "cookie"
	}
	return fmt.Sprintf("site=%s mode=%s dest=%s sw=%s %s", word("Sec-Fetch-Site"), word("Sec-Fetch-Mode"), word("Sec-Fetch-Dest"), word("Service-Worker"), cookie)
}

func (l *Lab) headers(w http.ResponseWriter, typ, cache, csp string) {
	h := w.Header()
	h.Set("Set-Cookie", labCookie+"=1; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=2592000")
	h.Set("Content-Type", typ)
	h.Set("Cache-Control", cache)
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
}

func (l *Lab) html(w http.ResponseWriter, cache string, body []byte) {
	l.headers(w, "text/html; charset=utf-8", cache, pageCSP)
	w.Write(body)
}

type pageData struct {
	Variant  string
	Local    bool
	Shell    int
	Gen      int
	Rendered int64  // Unix ms
	By       string // what asked for this copy (askedBy)
	SWR      bool
	CSS, JS  string
	LocalJS  string
	Rows     []Row
}

func (l *Lab) render(d pageData) []byte {
	d.CSS, d.JS, d.LocalJS = l.assets["lab.css"].url("lab.css"), l.assets["lab.js"].url("lab.js"), l.assets["local.js"].url("local.js")
	var b bytes.Buffer
	if err := l.page.Execute(&b, d); err != nil {
		panic(err) // the template is ours and its data is fixed
	}
	return b.Bytes()
}

// rendered is a page the server draws with its rows in it, as the app's
// pages are today.
func (l *Lab) rendered(variant, cache string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		gen, shell := l.gen, l.shell
		l.mu.Unlock()
		l.html(w, cache, l.render(pageData{Variant: variant, SWR: variant == "swr", Shell: shell, Gen: gen, Rendered: l.now().UnixMilli(), By: askedBy(r), Rows: Rows(gen)}))
	}
}

// askedBy says what asked for a rendered page, so a copy the browser kept
// can say who fetched it: a navigation (a launch, a link, the browser's
// own revalidation of one), or the page's script refreshing the kept copy
// on its timer or as it was hidden. Only these four words leave here,
// whatever the headers held.
func askedBy(r *http.Request) string {
	if r.Header.Get("Sec-Fetch-Mode") == "navigate" {
		return "launch"
	}
	switch r.Header.Get("X-Lab-Why") {
	case "timer":
		return "timer"
	case "hide":
		return "hide"
	}
	return "other"
}

// shellDoc is the local variant's document: no rows, and the same bytes
// for one shell version, since the worker holds its hash.
func (l *Lab) shellDoc(shell int) []byte {
	return l.render(pageData{Variant: "local", Local: true, Shell: shell})
}

// Manifest is what worker.js is given: the shell's version and, for each
// URL it may answer, the SHA-256 and type of the only bytes it may answer
// with.
type Manifest struct {
	Version int                  `json:"version"`
	CSP     string               `json:"csp"`
	Files   map[string]ShellFile `json:"files"`
}

// ShellFile is one file of the shell.
type ShellFile struct {
	SHA256 string `json:"sha256"`
	Type   string `json:"type"`
}

func (l *Lab) manifest(shell int) Manifest {
	m := Manifest{Version: shell, CSP: pageCSP, Files: map[string]ShellFile{
		"/local/": {sum(l.shellDoc(shell)), "text/html; charset=utf-8"},
	}}
	for name, a := range l.assets {
		m.Files[a.url(name)] = ShellFile{sum(a.body), a.typ}
	}
	return m
}

func (l *Lab) workerScript(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	shell := l.shell
	l.mu.Unlock()
	m, err := json.Marshal(l.manifest(shell))
	if err != nil {
		http.Error(w, "manifest", http.StatusInternalServerError)
		return
	}
	l.headers(w, "text/javascript; charset=utf-8", "no-store", workerCSP)
	io.WriteString(w, strings.Replace(l.worker, "/*SHELL*/null", string(m), 1))
}

func (l *Lab) static(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	a, ok := l.assets[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	l.mu.Lock()
	bad := l.bad && name == "local.js"
	l.mu.Unlock()
	cache := "no-cache"
	if q := r.URL.Query(); len(q) == 1 && len(q["v"]) == 1 && q.Get("v") == a.v && !bad {
		cache = pinned
	}
	l.headers(w, a.typ, cache, pageCSP)
	w.Write(a.body)
	if bad {
		// A download that isn't the file the worker was told to expect:
		// its install must refuse the whole version.
		io.WriteString(w, "\n// not the bytes the worker's manifest names\n")
	}
}

func (l *Lab) rowsJSON(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	gen := l.gen
	l.mu.Unlock()
	l.headers(w, "application/json", "no-store", pageCSP)
	json.NewEncoder(w).Encode(struct {
		Gen  int   `json:"gen"`
		Rows []Row `json:"rows"`
	}{gen, Rows(gen)})
}

// Row is one invented thread.
type Row struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	Subject string `json:"subject"`
	Snippet string `json:"snippet"`
	Date    string `json:"date"`
	Unread  bool   `json:"unread"`
}

// RowCount is one page of the list.
const RowCount = 50

var (
	senders  = []string{"Ada Okafor", "Bram Sile", "Corin Vale", "Dessa Hume", "Edda Lorn", "Fenn Arbor", "Gita Maru", "Holt Reve", "Inez Tarn", "Joss Wick"}
	subjects = []string{"The draft, with the second section cut", "Thursday, if the room is free", "Numbers for the quarter", "Re: the valve", "A question about the lease", "Photos from the ridge", "Your order has shipped", "Notes after the call", "Re: Re: the schedule", "Invoice 2041"}
	snippets = []string{"I took out the part we argued about and it reads better for it.", "Would two o'clock suit, or is the morning easier for you?", "Attached, with last year's beside them for the comparison.", "It held overnight, so I think the seal was the whole of it.", "The clause on renewal is the one I can't make sense of.", "The light went just as we reached the top, but two came out."}
)

// Rows is the list at a generation. `bump` moves the generation, and the
// first row with it, the way a change made at the desk would.
func Rows(gen int) []Row {
	rows := make([]Row, RowCount)
	for i := range rows {
		rows[i] = Row{
			ID:      "t" + strconv.Itoa(i),
			From:    senders[i%len(senders)],
			Subject: subjects[(i*7)%len(subjects)],
			Snippet: snippets[(i*5)%len(snippets)],
			Date:    fmt.Sprintf("Dec %d", 14-i/4),
			Unread:  i%6 == 1,
		}
	}
	rows[0].Subject = fmt.Sprintf("Change %d, made at the desk", gen)
	rows[0].Unread = gen%2 == 1
	return rows
}

// Result is one page load as the page measured it. Times are milliseconds
// from the navigation's start, -1 where there is none.
type Result struct {
	ID            string `json:"id"`
	Variant       string `json:"variant"`
	At            int64  `json:"at"` // the navigation's start, Unix ms on the phone's clock
	Type          string `json:"type"`
	Standalone    bool   `json:"standalone"`
	Controlled    bool   `json:"controlled"` // a service worker controlled the page at its start
	Online        bool   `json:"online"`
	Hidden        bool   `json:"hidden"`
	Shell         int    `json:"shell"`
	Gen           int    `json:"gen"`
	Source        string `json:"source"` // where the first rows came from
	Age           int64  `json:"age"`    // how old they were, seconds
	ConnectStart  int    `json:"connect_start"`
	SecureStart   int    `json:"secure_start"`
	ConnectEnd    int    `json:"connect_end"`
	RequestStart  int    `json:"request_start"`
	ResponseStart int    `json:"response_start"`
	ResponseEnd   int    `json:"response_end"`
	WorkerStart   int    `json:"worker_start"`
	Interactive   int    `json:"interactive"`
	DCL           int    `json:"dcl"`
	FCP           int    `json:"fcp"`
	Rows          int    `json:"rows"`
	Painted       int    `json:"painted"`
	Transfer      int    `json:"transfer"`
	Fresh         int    `json:"fresh"`
	FreshResult   string `json:"fresh_result"`
	By            string `json:"by"` // what fetched the copy shown (askedBy), on the rendered pages
	Update        string `json:"update"`
	Final         bool   `json:"final"`
}

const (
	maxResults = 50
	maxBody    = 64 << 10
	maxMillis  = 24 * 60 * 60 * 1000
)

var (
	resultID = regexp.MustCompile(`^[a-z0-9]{1,24}$`)
	enums    = map[string][]string{
		"variant":      {"online", "swr", "local"},
		"type":         {"", "navigate", "reload", "back_forward", "prerender"},
		"source":       {"html", "idb", "network", "none"},
		"fresh_result": {"", "ok", "same", "timeout", "error"},
		"by":           {"", "launch", "timer", "hide", "other"},
		"update":       {"", "none", "found", "installed", "redundant", "timeout", "error", "unsupported"},
	}
)

func oneOf(field, v string) bool {
	for _, e := range enums[field] {
		if e == v {
			return true
		}
	}
	return false
}

// valid holds a result to its bounds: nothing a phone sends is written
// down unless it is one of these numbers or one of these words.
func (r Result) valid() bool {
	for _, n := range []int{r.ConnectStart, r.SecureStart, r.ConnectEnd, r.RequestStart, r.ResponseStart, r.ResponseEnd,
		r.WorkerStart, r.Interactive, r.DCL, r.FCP, r.Rows, r.Painted, r.Fresh} {
		if n < -1 || n > maxMillis {
			return false
		}
	}
	return resultID.MatchString(r.ID) && oneOf("variant", r.Variant) && oneOf("type", r.Type) && oneOf("source", r.Source) &&
		oneOf("fresh_result", r.FreshResult) && oneOf("update", r.Update) && oneOf("by", r.By) &&
		r.At > 0 && r.At < 1<<45 && r.Shell >= 0 && r.Shell < 1<<20 && r.Gen >= -1 && r.Gen < 1<<20 &&
		r.Age >= -1 && r.Age < 1<<31 && r.Transfer >= -1 && r.Transfer < 1<<30
}

// logged is a result as results.jsonl keeps it: with when it arrived and
// how the lab was answering then (a result sent late arrives under a
// later mode than it was measured in; At says when it was measured).
type logged struct {
	Received string `json:"received"`
	Mode     string `json:"mode"`
	Result
}

func (l *Lab) results(w http.ResponseWriter, r *http.Request) {
	// Only this origin's own pages report: another site's page has
	// nothing to say here.
	if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
		http.Error(w, "not from the lab's pages", http.StatusForbidden)
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	var rs []Result
	if err := dec.Decode(&rs); err != nil || dec.More() || len(rs) == 0 || len(rs) > maxResults {
		http.Error(w, "not results", http.StatusBadRequest)
		return
	}
	for _, x := range rs {
		if !x.valid() {
			http.Error(w, "not results", http.StatusBadRequest)
			return
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for _, x := range rs {
		b, _ := json.Marshal(logged{now.Format(time.RFC3339), l.modeLocked(), x})
		fmt.Fprintf(l.out, "%s\n", b)
		fmt.Fprintln(l.log, x.line())
	}
	w.WriteHeader(http.StatusNoContent)
}

func ms(n int) string {
	if n < 0 {
		return "-"
	}
	return strconv.Itoa(n)
}

func yes(b bool, word string) string {
	if b {
		return word
	}
	return "no-" + word
}

// line is a result for the terminal.
func (r Result) line() string {
	s := fmt.Sprintf("%s %-6s rows %s painted %s fcp %s | from %s, %ds old | connect %s tls %s first byte %s dcl %s | %s %s %s shell %d",
		time.UnixMilli(r.At).Format("15:04:05"), r.Variant, ms(r.Rows), ms(r.Painted), ms(r.FCP),
		r.Source, r.Age, span(r.ConnectStart, r.ConnectEnd), span(r.SecureStart, r.ConnectEnd), ms(r.ResponseStart), ms(r.DCL),
		yes(r.Standalone, "standalone"), yes(r.Controlled, "worker"), yes(r.Online, "online"), r.Shell)
	if r.FreshResult != "" {
		s += fmt.Sprintf(" | refresh %s at %s", r.FreshResult, ms(r.Fresh))
	}
	if r.Update != "" {
		s += " | update " + r.Update
	}
	if r.By != "" {
		s += " | fetched by " + r.By
	}
	if !r.Final {
		s += " | unfinished"
	}
	return s
}

// span is how long a phase took; a connection reused or never made has
// none, and neither does a start the browser reports as 0.
func span(from, to int) string {
	if from <= 0 || to < from {
		return "-"
	}
	return strconv.Itoa(to - from)
}

func (l *Lab) modeLocked() string {
	switch {
	case l.hang:
		return "hang"
	case l.delay > 0:
		return "slow " + l.delay.String()
	}
	return "ok"
}

func (l *Lab) statusLocked() string {
	s := fmt.Sprintf("answering: %s; rows at change %d; shell %d", l.modeLocked(), l.gen, l.shell)
	if l.bad {
		s += " (one file a byte off: its install must fail)"
	}
	return s
}

var noteText = regexp.MustCompile(`^[A-Za-z0-9 .,:_/+-]{1,80}$`)

// Help lists the commands.
const Help = `  ok           answer at once
  slow 10s     hold every answer that long
  hang         hold every answer until the next ok or slow
  bump         change the first row, as a change at the desk would
  shell        publish a new shell version
  shell bad    publish one with a file that isn't what its hash says
  note TEXT    mark the results file (letters, digits, spaces)
  status       say how the lab is answering`

// Command runs one line typed at the lab's terminal and returns what to
// say back.
func (l *Lab) Command(line string) string {
	f := strings.Fields(line)
	if len(f) == 0 {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	mode := func(delay time.Duration, hang bool) {
		l.delay, l.hang = delay, hang
		close(l.wake)
		l.wake = make(chan struct{})
	}
	switch {
	case len(f) == 1 && f[0] == "ok":
		mode(0, false)
	case len(f) == 2 && f[0] == "slow":
		d, err := time.ParseDuration(f[1])
		if err != nil || d <= 0 || d > 10*time.Minute {
			return "slow takes a duration up to 10m, as in: slow 10s"
		}
		mode(d, false)
	case len(f) == 1 && f[0] == "hang":
		mode(0, true)
	case len(f) == 1 && f[0] == "bump":
		l.gen++
	case len(f) == 1 && f[0] == "shell":
		l.shell++
		l.bad = false
	case len(f) == 2 && f[0] == "shell" && f[1] == "bad":
		l.shell++
		l.bad = true
	case f[0] == "note":
		text := strings.Join(f[1:], " ")
		if !noteText.MatchString(text) {
			return "a note is up to 80 letters, digits, spaces and . , : _ / + -"
		}
		b, _ := json.Marshal(struct {
			Received string `json:"received"`
			Mode     string `json:"mode"`
			Note     string `json:"note"`
		}{l.now().Format(time.RFC3339), l.modeLocked(), text})
		fmt.Fprintf(l.out, "%s\n", b)
		return "noted"
	case len(f) == 1 && f[0] == "status":
	default:
		return "commands:\n" + Help
	}
	return l.statusLocked()
}
