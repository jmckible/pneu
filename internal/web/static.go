package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	assets "github.com/jmckible/pneu/web"
)

// staticFile is one embedded asset as /static/ serves it.
type staticFile struct {
	name, ctype string
	raw         []byte
	// gz is the gzip form, nil where it wouldn't be smaller (or the file
	// isn't .js, .css or .svg).
	gz []byte
	// tag is the identity ETag (its content hash), gzTag the gzip form's,
	// from the compressed bytes' own hash.
	tag, gzTag string
	// v pins the file's URL (staticVersion); "" for an SVG, never pinned.
	v string
}

// staticTable is every file under web/static but the shell's own (those
// shellFiles doesn't mark static), built once: the handler and the
// templates' static func read the same table.
var staticTable = sync.OnceValues(func() (map[string]*staticFile, error) {
	sub, err := fs.Sub(assets.Static, "static")
	if err != nil {
		return nil, err
	}
	return buildStatic(sub)
})

func buildStatic(static fs.FS) (map[string]*staticFile, error) {
	files := map[string]*staticFile{}
	err := fs.WalkDir(static, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if k, shell := shellFiles[p]; shell && !k.static {
			return nil
		}
		b, err := fs.ReadFile(static, p)
		if err != nil {
			return err
		}
		f := &staticFile{name: p, raw: b, tag: contentTag(b, "")}
		ext := path.Ext(p)
		if f.ctype = mime.TypeByExtension(ext); f.ctype == "" {
			f.ctype = http.DetectContentType(b)
		}
		if ext != ".svg" {
			f.v = staticVersion(b, f.ctype)
		}
		if ext == ".js" || ext == ".css" || ext == ".svg" {
			var gz bytes.Buffer
			zw, err := gzip.NewWriterLevel(&gz, gzip.BestCompression)
			if err != nil {
				return err
			}
			if _, err := zw.Write(b); err != nil {
				return err
			}
			if err := zw.Close(); err != nil {
				return err
			}
			if gz.Len() < len(b) {
				f.gz, f.gzTag = gz.Bytes(), contentTag(gz.Bytes(), "-gz")
			}
		}
		files[p] = f
		return nil
	})
	return files, err
}

// contentTag is a strong ETag: 32 hex of b's SHA-256, then suffix.
func contentTag(b []byte, suffix string) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:16]) + suffix + `"`
}

// staticVersion is a file's v: 16 hex of a SHA-256 over the header lines
// a pinned answer carries (data's class, CachePinned, its Content-Type)
// and its bytes. A browser keeps a pinned answer's headers as long as its
// body, so a repaired header must be a changed URL too. Pneu-Instance is
// left out: it is random per process, and would change every URL at every
// start.
func staticVersion(b []byte, ctype string) string {
	h := http.Header{}
	PolicyData.apply(h, "")
	h.Del(InstanceHeader)
	h.Set("Cache-Control", string(CachePinned))
	h.Set("Content-Type", ctype)
	var lines []string
	for k, vs := range h {
		for _, v := range vs {
			lines = append(lines, k+": "+v+"\n")
		}
	}
	slices.Sort(lines)
	sum := sha256.New()
	for _, l := range lines {
		sum.Write([]byte(l))
	}
	sum.Write([]byte("\n"))
	sum.Write(b)
	return hex.EncodeToString(sum.Sum(nil))[:16]
}

// staticURL is base.html's static func: the file's pinned URL. An SVG or
// a name not in the table is a template error.
func staticURL(name string) (string, error) {
	files, err := staticTable()
	if err != nil {
		return "", err
	}
	f, ok := files[name]
	if !ok || f.v == "" {
		return "", fmt.Errorf("static: no pinned file %q", name)
	}
	return "/static/" + name + "?v=" + f.v, nil
}

// templateFuncs are registered before every parse of base.html and
// phone.html.
var templateFuncs = map[string]any{"static": staticURL, "launchLinks": launchLinks}

// staticHandler serves the table with a strong ETag each (their content
// hash): embedded files have no modtime, so without one a revalidation
// would refetch every file. A GET or HEAD naming the file's current v is
// pinned (pinResponse); a .js, .css or .svg goes as gzip to a request that
// takes it and asks for no range. No directory listings.
func staticHandler(files map[string]*staticFile) http.Handler {
	return http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		get := r.Method == http.MethodGet || r.Method == http.MethodHead
		if f.v == "" {
			usePolicy(w, PolicyStaticSVG)
		} else if get && pinnedQuery(r.URL.RawQuery, f.v) {
			pinResponse(w)
		}
		h := w.Header()
		body, tag := f.raw, f.tag
		if f.gz != nil {
			h.Set("Vary", "Accept-Encoding")
			if get && r.Header.Get("Range") == "" && acceptsGzip(r.Header.Values("Accept-Encoding")) {
				body, tag = f.gz, f.gzTag
				h.Set("Content-Encoding", "gzip")
			}
		}
		h.Set("Content-Type", f.ctype)
		h.Set("ETag", tag)
		singleRange(r)
		http.ServeContent(w, r, f.name, time.Time{}, bytes.NewReader(body))
	}))
}

// pinnedQuery: the query names exactly one v, and it is v.
func pinnedQuery(raw, v string) bool {
	q, err := url.ParseQuery(raw)
	return err == nil && len(q["v"]) == 1 && q.Get("v") == v
}

// acceptsGzip reports whether Accept-Encoding lists gzip with a non-zero
// q.
func acceptsGzip(values []string) bool {
	for _, v := range values {
		for coding := range strings.SplitSeq(v, ",") {
			name, params, _ := strings.Cut(coding, ";")
			if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
				continue
			}
			q := 1.0
			for p := range strings.SplitSeq(params, ";") {
				k, val, _ := strings.Cut(p, "=")
				if strings.EqualFold(strings.TrimSpace(k), "q") {
					var err error
					if q, err = strconv.ParseFloat(strings.TrimSpace(val), 64); err != nil {
						q = 0
					}
				}
			}
			if q > 0 {
				return true
			}
		}
	}
	return false
}
