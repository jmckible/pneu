package web

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"

	assets "github.com/jmckible/pneu/web"
)

// The local inbox's shell on the phone (docs/phone-local.md, "As built:
// 1a", "As built: 1b" and "As built: 2b"): a mail-free page at
// PhoneShellPath, its files (shellFiles: those the online pages
// share, and its own) named by hash, the web app manifest, and a
// second worker script, which answers the shell's launch and files from
// the phone. Every route is PhoneOnly.
const (
	// PhoneShellPath is the shell's page, the manifest's start_url.
	PhoneShellPath = "/phone/app/"
	// PhoneShellWorkerPath is the second script that can become a service
	// worker on the phone's origin (WorkerGate names both).
	PhoneShellWorkerPath = "/phone/app/worker.js"
	// PhoneManifestPath is the web app manifest: a Pairing route, since
	// Safari reads it before the phone is paired.
	PhoneManifestPath = "/phone/app/app.webmanifest"
	// phoneShellPattern is the shell page's route: that path alone.
	phoneShellPattern = PhoneShellPath + "{$}"
)

// shellFiles are web/static's files that are the shell's, each served at
// /phone/app/<name>?v=<its hash>. Only one marked static is also under
// /static/ (buildStatic leaves the others out).
var shellFiles = map[string]shellKind{
	"attn.js":          {ctype: "text/javascript; charset=utf-8", static: true},
	"dialog.js":        {ctype: "text/javascript; charset=utf-8", static: true},
	"phone-sheets.css": {ctype: "text/css; charset=utf-8", static: true},
	"phone-tokens.css": {ctype: "text/css; charset=utf-8", static: true},
	"resume.js":        {ctype: "text/javascript; charset=utf-8", static: true},
	"shell-act.js":     {ctype: "text/javascript; charset=utf-8"},
	"shell-list.js":    {ctype: "text/javascript; charset=utf-8"},
	"shell.css":        {ctype: "text/css; charset=utf-8"},
	"shell.js":         {ctype: "text/javascript; charset=utf-8"},
	"toast.js":         {ctype: "text/javascript; charset=utf-8", static: true},
	"touch.js":         {ctype: "text/javascript; charset=utf-8", static: true},
	"triage.js":        {ctype: "text/javascript; charset=utf-8", static: true},
}

// shellKind is what a shell file is: its type, and whether the online
// pages link it from /static/ too. The shared ones are: the phone's pages
// and the shell take their type and colours, the sheets, the toast and
// the chooser from the same files, and the shell, whose policy is
// default-src 'none' and whose files are named by hash, can't link
// /static/.
type shellKind struct {
	ctype  string
	static bool
}

// phoneManifest is the manifest, public and the same for everyone. scope
// is the origin, or a thread would open under Safari's bar.
const phoneManifest = `{"name":"pneu","short_name":"pneu","start_url":"/phone/app/","scope":"/","display":"standalone"}`

//go:embed templates/shell-worker.js
var shellWorkerJS []byte

// shellFile is one of the shell's files: its bytes, type and the
// lowercase hex SHA-256 of the bytes, which its URL names.
type shellFile struct {
	raw        []byte
	ctype, sum string
}

// shellSet is one build of the shell: its files and the document that
// links them by hash. The server holds one (Server.shell), set in New
// from the embedded files (embeddedShell); nothing a request reaches
// changes it. A test builds another (buildShell) to stand in for a
// later build.
type shellSet struct {
	files map[string]*shellFile
	page  []byte
}

// embeddedShell is the shell as this binary embeds it, built once.
var embeddedShell = sync.OnceValues(func() (*shellSet, error) {
	raw := map[string][]byte{}
	for name := range shellFiles {
		b, err := fs.ReadFile(assets.Static, "static/"+name)
		if err != nil {
			return nil, err
		}
		raw[name] = b
	}
	return buildShell(raw)
})

// buildShell is the shell made of raw, one entry for each of shellFiles:
// the files hashed and the document rendered, once. The document is the
// same bytes for every request and every phone (the worker holds its
// hash), so it carries no origin, generation, account or session.
func buildShell(raw map[string][]byte) (*shellSet, error) {
	// Page is what the shell's two sheets say of the views: the Inbox the
	// current one, and Later and Noise listed, which shell.css shows while
	// the list is sorted.
	files, data := map[string]*shellFile{}, map[string]any{"Page": Page{View: "inbox", Attention: true}}
	for name, k := range shellFiles {
		b, ok := raw[name]
		if !ok {
			return nil, fmt.Errorf("shell: no %s", name)
		}
		sum := sha256.Sum256(b)
		files[name] = &shellFile{raw: b, ctype: k.ctype, sum: hex.EncodeToString(sum[:])}
		data[name] = shellAssetURL(files[name], name)
	}
	t, err := parseTemplate("base.html", "shell.html")
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := t.ExecuteTemplate(&b, "shell", data); err != nil {
		return nil, err
	}
	return &shellSet{files: files, page: b.Bytes()}, nil
}

// shellAssetURL is a shell file's one URL.
func shellAssetURL(f *shellFile, name string) string {
	return PhoneShellPath + name + "?v=" + f.sum
}

// currentShell is the shell this server serves: the embedded one (New), or
// for a Server built without New, the embedded one all the same.
func (s *Server) currentShell() *shellSet {
	if sh := s.shell.Load(); sh != nil {
		return sh
	}
	sh, _ := embeddedShell()
	return sh
}

// shellManifest is what the shell's worker is told (shell-worker.js,
// SHELL): every URL it may answer, with the SHA-256 and type of the only
// bytes it may answer with, the headers it sends with the document, and a
// version that changes with any of it or with the script itself.
type shellManifest struct {
	Version  string       `json:"version"`
	Document shellEntry   `json:"document"`
	Files    []shellEntry `json:"files"`
}

// shellEntry is one URL the worker answers: a path, with the query that
// names a file's hash.
type shellEntry struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Type   string `json:"type"`
	// Headers, the document's alone: every header it goes out with but
	// its type, as [name, value] pairs sorted by name.
	Headers [][2]string `json:"headers,omitempty"`
}

// shellDocType is the shell document's Content-Type, from the server and
// from the worker.
const shellDocType = "text/html; charset=utf-8"

// shellDocHeaders are the headers the shell document goes out with on the
// listener at origin, but its type and length: phone-shell's, applied as
// the policy writer applies them, less Pneu-Instance (a process's, where
// the worker's copy lasts a build), and no-store. The policy has one
// source; the worker sends what it says.
func shellDocHeaders(origin string) ([][2]string, error) {
	return classHeaders(PolicyPhoneShell, origin)
}

// classHeaders is p's header set on the listener at origin as the policy
// writer applies it, less Pneu-Instance, with no-store, as [name, value]
// pairs sorted by name.
func classHeaders(p Policy, origin string) ([][2]string, error) {
	h := http.Header{}
	if err := p.apply(h, origin); err != nil {
		return nil, err
	}
	h.Del(InstanceHeader)
	h.Set("Cache-Control", string(CacheNoStore))
	var out [][2]string
	for _, k := range slices.Sorted(maps.Keys(h)) {
		for _, v := range h[k] {
			out = append(out, [2]string{k, v})
		}
	}
	return out, nil
}

// manifest is the shell's manifest on the listener at origin. Its version
// is the SHA-256 of the worker's own template, everything else the
// manifest says and the worker script's own headers (phone-shell-worker),
// so a changed byte of any shell file, the document, its headers, the
// script or its policy is a new version, and new script bytes the
// browser installs.
func (sh *shellSet) manifest(origin string) (shellManifest, error) {
	own, err := classHeaders(PolicyPhoneShellWorker, origin)
	if err != nil {
		return shellManifest{}, err
	}
	return sh.manifestWith(origin, own)
}

// manifestWith is manifest with the worker script's own headers given:
// the seam a test needs to stand in for a repaired policy.
func (sh *shellSet) manifestWith(origin string, own [][2]string) (shellManifest, error) {
	headers, err := shellDocHeaders(origin)
	if err != nil {
		return shellManifest{}, err
	}
	sum := sha256.Sum256(sh.page)
	m := shellManifest{Document: shellEntry{URL: PhoneShellPath, SHA256: hex.EncodeToString(sum[:]), Type: shellDocType, Headers: headers}}
	for _, name := range slices.Sorted(maps.Keys(sh.files)) {
		f := sh.files[name]
		m.Files = append(m.Files, shellEntry{URL: shellAssetURL(f, name), SHA256: f.sum, Type: f.ctype})
	}
	body, err := json.Marshal(m)
	if err != nil {
		return shellManifest{}, err
	}
	ownJSON, err := json.Marshal(own)
	if err != nil {
		return shellManifest{}, err
	}
	v := sha256.New()
	v.Write(shellWorkerJS)
	v.Write([]byte{0})
	v.Write(body)
	v.Write([]byte{0})
	v.Write(ownJSON)
	m.Version = hex.EncodeToString(v.Sum(nil))
	return m, nil
}

// shellWorkerMark is where the manifest goes in shell-worker.js: the one
// place it appears.
const shellWorkerMark = "/*SHELL*/null"

// workerScript is the shell's worker script on the listener at origin:
// shell-worker.js with the manifest in place of shellWorkerMark. The
// same bytes for every request on one listener in one build.
func (sh *shellSet) workerScript(origin string) ([]byte, error) {
	m, err := sh.manifest(origin)
	if err != nil {
		return nil, err
	}
	j, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if bytes.Count(shellWorkerJS, []byte(shellWorkerMark)) != 1 {
		return nil, errors.New("shell worker: no single place for the manifest")
	}
	return bytes.Replace(shellWorkerJS, []byte(shellWorkerMark), j, 1), nil
}

// phoneShell is the shell to a phone holding its session; without one
// the gate answers (phoneGate). Only at its path as spelled, with no
// query: the shell is one URL, the one its worker will answer, and any
// other spelling is a 404.
func (s *Server) phoneShell(w http.ResponseWriter, r *http.Request) {
	if r.URL.EscapedPath() != PhoneShellPath || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	sh := s.currentShell()
	if sh == nil {
		http.Error(w, "no shell", http.StatusInternalServerError)
		return
	}
	b := sh.page
	usePolicy(w, PolicyPhoneShell)
	w.Header().Set("Content-Type", shellDocType)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	if r.Method != http.MethodHead {
		w.Write(b)
	}
}

// shellAsset serves one of the shell's files, only at its path as
// spelled with a query that is exactly v=<its SHA-256>, and that answer
// pinned (Route.Versioned). The hash is of the bytes alone, where
// /static/'s covers the pinned headers too (staticVersion), because the
// worker checks bytes against it: a repaired header on one of these
// files reaches a phone's cache only with a changed byte.
// Anything else is a 404 under the route's no-store. A Range is ignored:
// the answer is the whole file, never a 206, which a pinned cache would
// keep a piece of.
func shellAsset(name string) func(*Server) http.Handler {
	return handler(func(s *Server, w http.ResponseWriter, r *http.Request) {
		var f *shellFile
		if sh := s.currentShell(); sh != nil {
			f = sh.files[name]
		}
		if f == nil || r.URL.EscapedPath() != PhoneShellPath+name || r.URL.RawQuery != "v="+f.sum {
			http.NotFound(w, r)
			return
		}
		pinResponse(w)
		w.Header().Set("Content-Type", f.ctype)
		w.Header().Set("Content-Length", strconv.Itoa(len(f.raw)))
		if r.Method != http.MethodHead {
			w.Write(f.raw)
		}
	})
}

// phoneManifestFile is the manifest, to a phone with or without a session.
func (s *Server) phoneManifestFile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Content-Length", strconv.Itoa(len(phoneManifest)))
	w.Write([]byte(phoneManifest))
}

// phoneShellWorker is the shell's worker script for this listener's
// origin, under its own class. routed has let only a request carrying
// Service-Worker: script reach it.
func (s *Server) phoneShellWorker(w http.ResponseWriter, r *http.Request) {
	p, ok := phoneOf(r)
	sh := s.currentShell()
	if !ok || p.origin == "" || sh == nil {
		http.NotFound(w, r)
		return
	}
	b, err := sh.workerScript(p.origin)
	if err != nil {
		http.Error(w, "no worker", http.StatusInternalServerError)
		return
	}
	usePolicy(w, PolicyPhoneShellWorker)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}
