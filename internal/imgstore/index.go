package imgstore

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"regexp"

	"github.com/jmckible/pneu/internal/imgproxy"
	"github.com/jmckible/pneu/internal/jsonopt"
)

// indexName is a generation's index in its directory.
const indexName = "index.json"

// maxURLBytes is the longest URL an index keeps (imgproxy's contract).
const maxURLBytes = 2048

// maxIndexBytes bounds what is read of an index, and what commit writes:
// the most the entry limits allow, MaxURLs successes and MaxFailures
// failures, each keyed by a URL of maxURLBytes whose every byte JSON
// writes as six (a control character's \u00XX; marshal escapes nothing
// for HTML), an entry's value at most 64 bytes, and the rest at most 256.
const maxIndexBytes = (imgproxy.MaxURLs+MaxFailures)*(6*maxURLBytes+len(`"":,`)+64) + 256

// index is a generation's index.json:
//
//	{"v":1, "urls": {"<url>": {"n":0,"type":"image/png","size":1234} | {"fail":"<category>"}},
//	 "used": {"urls":3,"bytes":4096}, "dirty": true}
//
// used is what imgproxy.NewMessageBudget starts from. dirty: fetches were
// in flight when it was written, and used counts them as spent (bytes at
// the most each may read: commit).
type index struct {
	urls      map[string]entry
	usedURLs  int
	usedBytes int64
	dirty     bool
}

// entry is a success (n, typ, size) or a failure (fail, a category).
type entry struct {
	n    int
	typ  string
	size int64
	fail string
}

func (e entry) ok() bool { return e.fail == "" }

func newIndex() *index { return &index{urls: map[string]entry{}} }

func (ix *index) failures() int {
	n := 0
	for _, e := range ix.urls {
		if !e.ok() {
			n++
		}
	}
	return n
}

// answer is the index's maps.
func (ix *index) answer() Answer {
	a := Answer{Images: map[string]int{}, Failed: map[string]string{}}
	for u, e := range ix.urls {
		if e.ok() {
			a.Images[u] = e.n
		} else {
			a.Failed[u] = Kind(e.fail)
		}
	}
	return a
}

func rasterType(t string) bool {
	switch t {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

type entryJSON struct {
	N    *int   `json:"n,omitempty"`
	Type string `json:"type,omitempty"`
	Size int64  `json:"size,omitempty"`
	Fail string `json:"fail,omitempty"`
}

func (ix *index) marshal() []byte {
	type used struct {
		URLs  int   `json:"urls"`
		Bytes int64 `json:"bytes"`
	}
	out := struct {
		V     int                  `json:"v"`
		URLs  map[string]entryJSON `json:"urls"`
		Used  used                 `json:"used"`
		Dirty bool                 `json:"dirty,omitempty"`
	}{V: 1, URLs: map[string]entryJSON{}, Used: used{ix.usedURLs, ix.usedBytes}, Dirty: ix.dirty}
	for u, e := range ix.urls {
		if e.ok() {
			n := e.n
			out.URLs[u] = entryJSON{N: &n, Type: e.typ, Size: e.size}
		} else {
			out.URLs[u] = entryJSON{Fail: e.fail}
		}
	}
	// No HTML escaping: an & as \u0026 would be six bytes of a key.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(out) // nothing in it can fail to encode
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
}

// readIndex reads the index from a generation's directory, at most
// maxIndexBytes.
func readIndex(dir fs.FS) ([]byte, error) {
	f, err := dir.Open(indexName)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(maxIndexBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxIndexBytes {
		return nil, errBadIndex
	}
	return b, nil
}

var (
	errBadIndex = errors.New("imgstore: not an index")
	categoryRE  = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
)

// parseIndex reads index.json strictly: one object, each key once, no
// unknown key; every entry exactly a success or a failure; a success's
// number below imgproxy.MaxURLs and given once, our type, a size an image
// can have; a failure a category that is recorded; at most MaxURLs
// successes and MaxFailures failures.
func parseIndex(b []byte) (*index, error) {
	var w struct {
		V    *uint64 `json:"v"`
		URLs map[string]struct {
			N    *uint64 `json:"n"`
			Type *string `json:"type"`
			Size *uint64 `json:"size"`
			Fail *string `json:"fail"`
		} `json:"urls"`
		Used *struct {
			URLs  *uint64 `json:"urls"`
			Bytes *uint64 `json:"bytes"`
		} `json:"used"`
		Dirty bool `json:"dirty"`
	}
	if jsonv2.Unmarshal(b, &w, jsonopt.Strict) != nil || w.V == nil || *w.V != 1 || w.URLs == nil ||
		w.Used == nil || w.Used.URLs == nil || w.Used.Bytes == nil ||
		*w.Used.URLs > imgproxy.MaxURLs || *w.Used.Bytes > imgproxy.MaxMessageBytes {
		return nil, errBadIndex
	}
	ix := &index{urls: map[string]entry{}, usedURLs: int(*w.Used.URLs), usedBytes: int64(*w.Used.Bytes), dirty: w.Dirty}
	for u, x := range w.URLs {
		if u == "" || len(u) > maxURLBytes {
			return nil, errBadIndex
		}
		var e entry
		switch {
		case x.Fail != nil && x.N == nil && x.Type == nil && x.Size == nil:
			e.fail = *x.Fail
			if !categoryRE.MatchString(e.fail) || Kind(e.fail) == "" {
				return nil, errBadIndex
			}
		case x.Fail == nil && x.N != nil && x.Type != nil && x.Size != nil:
			if *x.N > imgproxy.MaxURLs-1 || *x.Size > imgproxy.MaxImageBytes {
				return nil, errBadIndex
			}
			e.n, e.typ, e.size = int(*x.N), *x.Type, int64(*x.Size)
			if !rasterType(e.typ) || e.size < 1 {
				return nil, errBadIndex
			}
		default:
			return nil, errBadIndex
		}
		ix.urls[u] = e
	}
	ns := map[int]bool{}
	for _, e := range ix.urls {
		if e.ok() {
			if ns[e.n] {
				return nil, errBadIndex
			}
			ns[e.n] = true
		}
	}
	if len(ns) > imgproxy.MaxURLs || ix.failures() > MaxFailures {
		return nil, errBadIndex
	}
	return ix, nil
}
