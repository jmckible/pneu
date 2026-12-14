package imgstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"regexp"

	"github.com/jmckible/pneu/internal/imgproxy"
	"github.com/jmckible/pneu/internal/strictjson"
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
	ix := newIndex()
	var v uint64
	var haveV, haveURLs, haveUsed bool
	err := strictjson.Whole(b, func(dec *json.Decoder, key string) error {
		var err error
		switch key {
		case "v":
			haveV = true
			v, err = strictjson.Uint(dec, 1000)
		case "urls":
			haveURLs = true
			err = strictjson.Object(dec, func(u string) error {
				if u == "" || len(u) > maxURLBytes {
					return errBadIndex
				}
				e, err := parseEntry(dec)
				ix.urls[u] = e
				return err
			})
		case "used":
			haveUsed = true
			var hu, hb bool
			err = strictjson.Object(dec, func(k string) error {
				switch k {
				case "urls":
					hu = true
					n, err := strictjson.Uint(dec, imgproxy.MaxURLs)
					ix.usedURLs = int(n)
					return err
				case "bytes":
					hb = true
					n, err := strictjson.Uint(dec, imgproxy.MaxMessageBytes)
					ix.usedBytes = int64(n)
					return err
				}
				return strictjson.ErrUnknown
			})
			if err == nil && (!hu || !hb) {
				err = errBadIndex
			}
		case "dirty":
			ix.dirty, err = strictjson.Bool(dec)
		default:
			return strictjson.ErrUnknown
		}
		return err
	})
	if err != nil || !haveV || v != 1 || !haveURLs || !haveUsed {
		return nil, errBadIndex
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

func parseEntry(dec *json.Decoder) (entry, error) {
	var e entry
	var hn, ht, hs, hf bool
	err := strictjson.Object(dec, func(k string) error {
		var err error
		switch k {
		case "n":
			hn = true
			var n uint64
			n, err = strictjson.Uint(dec, imgproxy.MaxURLs-1)
			e.n = int(n)
		case "type":
			ht = true
			e.typ, err = strictjson.String(dec, 16)
		case "size":
			hs = true
			var n uint64
			n, err = strictjson.Uint(dec, imgproxy.MaxImageBytes)
			e.size = int64(n)
		case "fail":
			hf = true
			e.fail, err = strictjson.String(dec, 32)
		default:
			return strictjson.ErrUnknown
		}
		return err
	})
	switch {
	case err != nil:
		return e, err
	case hf && !hn && !ht && !hs:
		if !categoryRE.MatchString(e.fail) || Kind(e.fail) == "" {
			return e, errBadIndex
		}
	case !hf && hn && ht && hs:
		if !rasterType(e.typ) || e.size < 1 {
			return e, errBadIndex
		}
	default:
		return e, errBadIndex
	}
	return e, nil
}
