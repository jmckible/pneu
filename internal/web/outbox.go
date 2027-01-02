package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html"
	"image"
	_ "image/gif" // DecodeConfig reads their sizes
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jmckible/pneu/internal/jsonopt"
)

// The composer's files (docs/compose-files.md). A file uploads when it is
// picked and waits in the outbox until its draft is sent or discarded; the
// draft names it in its manifest, the form's files field. Nothing here logs
// a file's name or a path.

const (
	// maxFilesBytes bounds one upload, and compose.js a draft's files
	// together: about what fits a message of maxMessageBytes as base64.
	maxFilesBytes = 18_000_000
	// maxMessageBytes is Gmail's limit on a message as MIME. Past it lieer
	// fails after its "sending message" line, which is unknown, so it is
	// checked before gmi starts.
	maxMessageBytes = 25_000_000
	maxFiles        = 100 // a draft's files; compose.js has the same
	maxFileName     = 255
	// tempKeep is long past any stall an upload outlives: its temp file must
	// not go from under it.
	tempKeep = 24 * time.Hour
)

var (
	draftDirRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
	fileIDRE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	fileTypeRE = regexp.MustCompile(`^[a-z0-9][a-z0-9!#$&^_.+-]{0,126}/[a-z0-9][a-z0-9!#$&^_.+-]{0,126}$`)
)

// ---- the store --------------------------------------------------------------

// Outbox holds each draft's files at <dir>/<draft>/<sha256>: draft its
// box, the 32 hex digits of the draft's first message_id, fixed for its
// whole life (the form's outbox; absent, the message_id's own),
// directories 0700, files 0600, each written whole. A draft's directory goes on drop and in the sweep, by its
// mtime, which every use sets.
type Outbox struct {
	dir string
	now func() time.Time

	// mu orders an upload's rename, a check's touch, a send's read, a drop
	// and the sweep. An upload streams to its temp file outside it.
	mu        sync.Mutex
	lastSweep time.Time
}

// OutboxPath is $XDG_STATE_HOME/pneu/outbox, default ~/.local/state/pneu/outbox.
func OutboxPath() (string, error) {
	dir, err := stateDir()
	return filepath.Join(dir, "outbox"), err
}

// OpenOutbox opens (creating) the outbox at dir and sweeps it.
func OpenOutbox(dir string) (*Outbox, error) {
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	o := &Outbox{dir: dir, now: time.Now}
	o.sweep()
	return o, nil
}

// draftOf is a message id's draft: the id is one generatedIDRE took.
func draftOf(messageID string) string { return messageID[1:33] }

// put stores what r holds for draft and returns its sha256 and size, and
// its type when the bytes are a raster image's.
func (o *Outbox) put(draft string, r io.Reader) (id, raster string, size int64, err error) {
	o.mu.Lock()
	sweep := o.now().Sub(o.lastSweep) > sendPruneEvery
	o.mu.Unlock()
	if sweep {
		o.sweep()
	}
	f, err := os.CreateTemp(o.dir, ".tmp-*") // 0600
	if err != nil {
		return "", "", 0, err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	defer f.Close()
	h := sha256.New()
	if size, err = io.Copy(io.MultiWriter(f, h), r); err != nil {
		return "", "", 0, err
	}
	if err := f.Sync(); err != nil {
		return "", "", 0, err
	}
	raster, err = rasterOf(f)
	if err != nil {
		return "", "", 0, err
	}
	id = hex.EncodeToString(h.Sum(nil))

	o.mu.Lock()
	defer o.mu.Unlock()
	dir := filepath.Join(o.dir, draft)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", 0, err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, id)); err != nil {
		return "", "", 0, err
	}
	if err := errors.Join(syncDir(dir), syncDir(o.dir)); err != nil {
		return "", "", 0, err
	}
	o.touch(draft)
	return id, raster, size, nil
}

// touch marks draft's directory used now; mu is held.
func (o *Outbox) touch(draft string) {
	now := o.now()
	os.Chtimes(filepath.Join(o.dir, draft), now, now) // not there: nothing to keep
}

// held is the ids the outbox has for draft. Asking is a use.
func (o *Outbox) held(draft string) ([]string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	entries, err := os.ReadDir(filepath.Join(o.dir, draft))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ids := []string{}
	for _, e := range entries {
		if e.Type().IsRegular() && fileIDRE.MatchString(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	o.touch(draft)
	return ids, nil
}

// open is one file, as it stands: a drop meanwhile takes only its name.
func (o *Outbox) open(draft, id string) (*os.File, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return os.Open(filepath.Join(o.dir, draft, id))
}

// errFileGone: a file a send names is missing, or isn't its sha256 any more,
// or is to show in the text and isn't the image the manifest says.
var errFileGone = errors.New("outbox: a file is missing or damaged")

// errFilesBig: the files alone are past maxMessageBytes.
var errFilesBig = errors.New("outbox: the files are past a message's limit")

// load fills each file's data for a send, checked against its id. The
// error is errFilesBig, errFileGone with the file it is about, or the
// read's. A send is a use.
func (o *Outbox) load(draft string, files []outFile) (bad outFile, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.touch(draft)
	path := func(f outFile) string { return filepath.Join(o.dir, draft, f.id) }
	total := int64(0)
	for _, f := range files {
		fi, err := os.Lstat(path(f))
		if errors.Is(err, fs.ErrNotExist) || err == nil && !fi.Mode().IsRegular() {
			return f, errFileGone
		}
		if err != nil {
			return f, err
		}
		if total += fi.Size(); total > maxMessageBytes {
			return outFile{}, errFilesBig
		}
	}
	for i, f := range files {
		b, err := os.ReadFile(path(f))
		if err != nil {
			return f, err
		}
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != f.id || f.inline && http.DetectContentType(b) != f.typ {
			return f, errFileGone
		}
		files[i].data = b
	}
	return outFile{}, nil
}

// drop removes draft's directory: it was discarded, or Gmail has it.
func (o *Outbox) drop(draft string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(o.dir, draft)); err != nil {
		log.Printf("outbox: drop: %s", causeOf(err))
	}
}

// sweep removes the drafts last used more than SendKeep ago, and temp
// files not written to for tempKeep.
func (o *Outbox) sweep() {
	now := o.now()
	o.mu.Lock()
	o.lastSweep = now
	o.mu.Unlock()
	entries, err := os.ReadDir(o.dir)
	if err != nil {
		log.Printf("outbox: sweep: %s", causeOf(err))
		return
	}
	for _, e := range entries {
		o.sweepOne(e.Name(), now)
	}
}

func (o *Outbox) sweepOne(name string, now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	p := filepath.Join(o.dir, name)
	fi, err := os.Lstat(p)
	if err != nil {
		return
	}
	age := now.Sub(fi.ModTime())
	switch {
	case fi.Mode().IsRegular() && strings.HasPrefix(name, ".tmp-") && age >= tempKeep:
	case fi.IsDir() && draftDirRE.MatchString(name) && age > SendKeep:
	default:
		return
	}
	if err := os.RemoveAll(p); err != nil {
		log.Printf("outbox: sweep: %s", causeOf(err))
	}
}

// causeOf is err without the path an os error carries.
func causeOf(err error) string {
	var no syscall.Errno
	if errors.As(err, &no) {
		return no.Error()
	}
	return "failed"
}

// rasterOf is f's type when its bytes are one of rasterTypes, else "". It
// leaves f at its start.
func rasterOf(f *os.File) (string, error) {
	head := make([]byte, 512)
	n, err := f.ReadAt(head, 0)
	if err != nil && err != io.EOF {
		return "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if t := http.DetectContentType(head[:n]); slices.Contains(rasterTypes, t) {
		return t, nil
	}
	return "", nil
}

// ---- the manifest -----------------------------------------------------------

// outFile is one entry of a draft's manifest, and its bytes once loaded.
type outFile struct {
	id, name, typ string
	inline        bool
	data          []byte
}

// fileEntry is an entry as JSON: the upload's answer, and what the page
// keeps in its draft and posts back.
type fileEntry struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Size   int64  `json:"size"`
	Inline bool   `json:"inline"`
}

var errManifest = errors.New("Bad attachment list.")

// parseManifest reads the form's files field strictly: a JSON array of at
// most maxFiles entries, every key there once, the name and type as an
// upload's answer gives them. "" is no files. An inline file is a raster
// image, and the only one of its name: its marker names it.
func parseManifest(s string) ([]outFile, error) {
	if s == "" {
		return nil, nil
	}
	type fileIn struct {
		ID     *string `json:"id"`
		Name   *string `json:"name"`
		Type   *string `json:"type"`
		Size   *uint64 `json:"size"`
		Inline *bool   `json:"inline"`
	}
	w, err := jsonopt.Array[fileIn]([]byte(s), maxFiles, jsonopt.Strict)
	if err != nil {
		return nil, errManifest
	}
	var out []outFile
	inline := map[string]bool{}
	for _, x := range w {
		if x.ID == nil || x.Name == nil || x.Type == nil || x.Size == nil || x.Inline == nil ||
			len(*x.ID) > 64 || len(*x.Name) > maxFileName || len(*x.Type) > 255 || *x.Size > maxFilesBytes {
			return nil, errManifest
		}
		f := outFile{id: *x.ID, name: *x.Name, typ: *x.Type, inline: *x.Inline}
		if !fileIDRE.MatchString(f.id) || f.name != fileName(f.name) || f.typ != fileType(f.typ) {
			return nil, errManifest
		}
		if f.inline {
			if !slices.Contains(rasterTypes, f.typ) || inline[f.name] {
				return nil, errManifest
			}
			inline[f.name] = true
		}
		out = append(out, f)
	}
	return out, nil
}

// fileName is a picked file's name as it goes out: its base name, valid
// UTF-8, no control or format characters, at most maxFileName bytes. Its
// own answer is unchanged by it, which parseManifest holds a name to.
func fileName(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = s[strings.LastIndexAny(s, `/\`)+1:]
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(proxiedFilename(s))
}

const octetStream = "application/octet-stream"

// fileType is the type a file goes out as, from the one the browser gave
// it. multipart/* and message/* may not be base64 (RFC 2045, 6.4), so an
// .eml goes as plain bytes under its name.
func fileType(declared string) string {
	mt, _, err := mime.ParseMediaType(declared)
	if err != nil || !fileTypeRE.MatchString(mt) || strings.HasPrefix(mt, "multipart/") || strings.HasPrefix(mt, "message/") {
		return octetStream
	}
	return mt
}

// ---- images in the text -----------------------------------------------------

// markerName is the inline file l names as its marker, "[image: <name>]"
// alone on an unquoted line, or "". compose.js has the same rule;
// testdata/compose/inline.json holds the two to each other.
func markerName(l textLine) string {
	if l.depth > 0 {
		return ""
	}
	name, ok := strings.CutPrefix(strings.Trim(l.text, " \t"), "[image: ")
	if !ok {
		return ""
	}
	if name, ok = strings.CutSuffix(name, "]"); !ok {
		return ""
	}
	return name
}

// placedFiles is files less the inline ones body has no marker for: those
// were taken out of the text, and are neither sent nor hashed.
func placedFiles(body string, files []outFile) []outFile {
	if !slices.ContainsFunc(files, func(f outFile) bool { return f.inline }) {
		return files
	}
	named := map[string]bool{}
	for _, l := range plainLines(body) {
		named[markerName(l)] = true
	}
	return slices.DeleteFunc(files, func(f outFile) bool { return f.inline && !named[f.name] })
}

// maxImgWidth caps the width an inline image asks for: Outlook ignores
// max-width, and a screenshot from a scaled display would fill its window.
const maxImgWidth = 640

// imgTag is the HTML that shows f, the part cid names. It has no width when
// the image's can't be read, as a WebP's can't.
func (f *outFile) imgTag(cid string) string {
	width := ""
	if c, _, err := image.DecodeConfig(bytes.NewReader(f.data)); err == nil && c.Width > 0 {
		width = ` width="` + strconv.Itoa(min(c.Width, maxImgWidth)) + `"`
	}
	return `<img src="cid:` + html.EscapeString(cid) + `" alt="` + html.EscapeString(f.name) + `"` + width + ` style="max-width:100%;height:auto">`
}

// ---- MIME -------------------------------------------------------------------

// writePart writes f, its headers through its last line's CRLF: as an
// attachment, or with a cid as the image the HTML names by it.
func (f *outFile) writePart(b *bytes.Buffer, cid string) {
	typ := f.typ
	if strings.HasPrefix(typ, "text/") && utf8.Valid(f.data) {
		typ += "; charset=utf-8" // without one a reader may take it as ASCII
	}
	name, filename := nameParams(f.name)
	b.WriteString("Content-Type: " + typ + name + "\r\n")
	if cid == "" {
		b.WriteString("Content-Disposition: attachment" + filename + "\r\n")
	} else {
		b.WriteString("Content-Disposition: inline" + filename + "\r\n")
		b.WriteString("Content-ID: <" + cid + ">\r\n")
	}
	b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	const raw = 57 // 76 characters
	line := make([]byte, 0, 78)
	for d := f.data; len(d) > 0; {
		n := min(raw, len(d))
		line = base64.StdEncoding.AppendEncode(line[:0], d[:n])
		b.Write(append(line, "\r\n"...))
		d = d[n:]
	}
}

// nameParams is a file name as Content-Type's name and Content-Disposition's
// filename, each on a line of its own. A name that isn't ASCII is RFC 2231's
// filename* alone: beside a plain filename, GMime (notmuch's reader) and
// Python's email take the plain one. The fallback, "_" for the rest, is
// name's, which a reader uses only without a filename.
func nameParams(name string) (ctype, disposition string) {
	ascii := strings.Map(func(r rune) rune {
		if r >= utf8.RuneSelf {
			return '_'
		}
		return r
	}, name)
	quoted := `="` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(ascii) + `"`
	ctype, disposition = ";\r\n name"+quoted, ";\r\n filename"+quoted
	if ascii != name {
		disposition = ";\r\n filename*=UTF-8''" + rfc5987(name)
	}
	return ctype, disposition
}

// ---- routes -----------------------------------------------------------------

// draftPath is the request's draft, exactly 32 lowercase hex digits. It
// answers 404 itself.
func (s *Server) draftPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	draft := r.PathValue("draft")
	if s.Outbox == nil || !draftDirRE.MatchString(draft) {
		http.NotFound(w, r)
		return "", false
	}
	return draft, true
}

// outboxPut handles POST /outbox/{draft}?name=: the raw body is the file,
// its Content-Type what the browser takes it for. The answer is its
// manifest entry.
func (s *Server) outboxPut(w http.ResponseWriter, r *http.Request) {
	draft, ok := s.draftPath(w, r)
	if !ok {
		return
	}
	if r.ContentLength > maxFilesBytes {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	id, typ, size, err := s.Outbox.put(draft, http.MaxBytesReader(w, r.Body, maxFilesBytes))
	switch {
	case errors.As(err, new(*http.MaxBytesError)):
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	case errors.As(err, new(syscall.Errno)):
		log.Printf("outbox: upload: %s", causeOf(err))
		http.Error(w, "pneu couldn't store the file", http.StatusInternalServerError)
		return
	case err != nil: // the body was cut short
		http.Error(w, "unreadable", http.StatusBadRequest)
		return
	}
	if typ == "" {
		if typ = fileType(r.Header.Get("Content-Type")); slices.Contains(rasterTypes, typ) {
			typ = octetStream // the bytes say otherwise
		}
	}
	tagJSON(w, http.StatusOK, fileEntry{ID: id, Name: fileName(r.URL.Query().Get("name")), Type: typ, Size: size})
}

// outboxCopy handles POST /outbox/{draft}/part/{account}/{msgid}/{n}: a
// forwarded message's file, copied from the mail as if it had been
// uploaded, so the browser never fetches it to send it back. The answer is
// outboxPut's.
func (s *Server) outboxCopy(w http.ResponseWriter, r *http.Request) {
	draft, ok := s.draftPath(w, r)
	if !ok {
		return
	}
	_, _, p, body, ct, ok := s.loadPart(w, r)
	if !ok {
		return
	}
	if len(body) > maxFilesBytes {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	id, typ, size, err := s.Outbox.put(draft, bytes.NewReader(body))
	if err != nil {
		log.Printf("outbox: copy: %s", causeOf(err))
		http.Error(w, "pneu couldn't store the file", http.StatusInternalServerError)
		return
	}
	if typ == "" {
		if typ = fileType(ct); slices.Contains(rasterTypes, typ) {
			typ = octetStream // the bytes say otherwise
		}
	}
	name := partName(p)
	if lowerType(p) == "message/rfc822" {
		name = emlName(p)
	}
	tagJSON(w, http.StatusOK, fileEntry{ID: id, Name: fileName(name), Type: typ, Size: size})
}

// outboxHeld handles GET /outbox/{draft}: the ids held.
func (s *Server) outboxHeld(w http.ResponseWriter, r *http.Request) {
	draft, ok := s.draftPath(w, r)
	if !ok {
		return
	}
	ids, err := s.Outbox.held(draft)
	if err != nil {
		log.Printf("outbox: check: %s", causeOf(err))
		http.Error(w, "the outbox failed", http.StatusInternalServerError)
		return
	}
	tagJSON(w, http.StatusOK, struct {
		IDs []string `json:"ids"`
	}{ids})
}

// outboxDiscard handles POST /outbox/{draft}/discard.
func (s *Server) outboxDiscard(w http.ResponseWriter, r *http.Request) {
	draft, ok := s.draftPath(w, r)
	if !ok {
		return
	}
	s.Outbox.drop(draft)
	tagJSON(w, http.StatusOK, struct {
		OK bool `json:"ok"`
	}{true})
}

// outboxFile handles GET /outbox/{draft}/{id}, a chip's thumbnail: a file
// whose bytes are a raster image's, as /img serves one.
func (s *Server) outboxFile(w http.ResponseWriter, r *http.Request) {
	draft, ok := s.draftPath(w, r)
	if !ok {
		return
	}
	if !ImageDest(r) {
		http.Error(w, "an image route answers only an image", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if !fileIDRE.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	f, err := s.Outbox.open(draft, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	typ, err := rasterOf(f)
	if err != nil || typ == "" {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", typ)
	h.Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	usePolicy(w, PolicyPart)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		io.CopyN(w, f, fi.Size())
	}
}
