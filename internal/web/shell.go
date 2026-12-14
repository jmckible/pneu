package web

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strconv"
	"sync"

	assets "github.com/jmckible/pneu/web"
)

// The local inbox's shell on the phone (docs/phone-local.md, "As built:
// 1a"): a mail-free page at PhoneShellPath, its stylesheet and script
// named by hash, the web app manifest, and a second worker script, inert
// until 1b. Every route is PhoneOnly.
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

// shellFiles are web/static's files that are the shell's, with their
// types: served only at /phone/app/<name>, never under /static/
// (buildStatic leaves them out).
var shellFiles = map[string]string{"shell.css": "text/css; charset=utf-8", "shell.js": "text/javascript; charset=utf-8"}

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

// shellAssets is shellFiles as embedded, built once.
var shellAssets = sync.OnceValues(func() (map[string]*shellFile, error) {
	out := map[string]*shellFile{}
	for name, ctype := range shellFiles {
		b, err := fs.ReadFile(assets.Static, "static/"+name)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		out[name] = &shellFile{raw: b, ctype: ctype, sum: hex.EncodeToString(sum[:])}
	}
	return out, nil
})

// shellAssetURL is a shell file's one URL.
func shellAssetURL(f *shellFile, name string) string {
	return PhoneShellPath + name + "?v=" + f.sum
}

// shellPage is the shell document, rendered once: the same bytes for
// every request and every phone in one build (1b's worker hashes it), so
// it carries no origin, generation, account or session.
var shellPage = sync.OnceValues(func() ([]byte, error) {
	files, err := shellAssets()
	if err != nil {
		return nil, err
	}
	t, err := parseTemplate("base.html", "shell.html")
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	err = t.ExecuteTemplate(&b, "shell", struct{ CSS, JS string }{
		shellAssetURL(files["shell.css"], "shell.css"), shellAssetURL(files["shell.js"], "shell.js"),
	})
	return b.Bytes(), err
})

// phoneShell is the shell to a phone holding its session; without one
// the gate answers (phoneGate). Only at its path as spelled, with no
// query: the shell is one URL, the one its worker will answer, and any
// other spelling is a 404.
func (s *Server) phoneShell(w http.ResponseWriter, r *http.Request) {
	if r.URL.EscapedPath() != PhoneShellPath || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	b, err := shellPage()
	if err != nil {
		http.Error(w, "no shell", http.StatusInternalServerError)
		return
	}
	usePolicy(w, PolicyPhoneShell)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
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
	return handler(func(_ *Server, w http.ResponseWriter, r *http.Request) {
		files, err := shellAssets()
		f := files[name]
		if err != nil || f == nil || r.URL.EscapedPath() != PhoneShellPath+name || r.URL.RawQuery != "v="+f.sum {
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

// phoneShellWorker is the shell's worker script, under its own class.
// routed has let only a request carrying Service-Worker: script reach it.
func (s *Server) phoneShellWorker(w http.ResponseWriter, r *http.Request) {
	usePolicy(w, PolicyPhoneShellWorker)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Write(shellWorkerJS)
}
