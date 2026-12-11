package attention

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jmckible/pneu/internal/unsub"
)

// headers is what deciding reads off one message file's header block. It
// is comparable: a message's copies must give equal headers.
type headers struct {
	parsed bool
	// From is the one From mailbox, lowercased; "" unless the message has
	// exactly one From header holding exactly one mailbox.
	From string
	// List is the one List-Id's id, lowercased; "" unless exactly one
	// List-Id that parses. HasList is any List-Id at all.
	List    string
	HasList bool
	Unsub   bool // any List-Unsubscribe
	// Precedence: a Precedence of bulk, list or junk.
	Precedence bool
	// Auto: an Auto-Submitted other than "no".
	Auto bool
	// GitHub is the one X-GitHub-Reason; "" unless exactly one, plain.
	GitHub string
}

func (h headers) bulk() bool { return h.HasList || h.Unsub || h.Precedence }

// domain is the From address's domain.
func (h headers) domain() string {
	return h.From[strings.LastIndexByte(h.From, '@')+1:]
}

// key is the rule key this message would match: its list when it has a
// List-Id, else its From address; "" when neither is usable.
func (h headers) key() string {
	switch {
	case h.HasList && h.List != "":
		return Rule{List: h.List}.key()
	case !h.HasList && h.From != "":
		return Rule{From: h.From}.key()
	}
	return ""
}

// addressParser leaves an unknown charset's bytes as they are: only the
// address is read, and a display name pneu can't decode mustn't make a
// sender unparseable.
var addressParser = &mail.AddressParser{WordDecoder: &mime.WordDecoder{
	CharsetReader: func(_ string, r io.Reader) (io.Reader, error) { return r, nil },
}}

func readHeaders(h *unsub.Header) headers {
	out := headers{parsed: true}
	if from := h.Values("From"); len(from) == 1 && oneMailbox(from[0]) {
		if a, err := addressParser.Parse(from[0]); err == nil {
			if addr := strings.ToLower(a.Address); validAddress(addr) {
				out.From = addr
			}
		}
	}
	ids := h.Values("List-Id")
	out.HasList = len(ids) > 0
	if len(ids) == 1 {
		out.List = listID(ids[0])
	}
	out.Unsub = h.Count("List-Unsubscribe") > 0
	for _, p := range h.Values("Precedence") {
		switch strings.ToLower(strings.TrimSpace(p)) {
		case "bulk", "list", "junk":
			out.Precedence = true
		}
	}
	for _, a := range h.Values("Auto-Submitted") {
		token, _, _ := strings.Cut(a, ";")
		if strings.ToLower(strings.TrimSpace(token)) != "no" {
			out.Auto = true
		}
	}
	if r := h.Values("X-GitHub-Reason"); len(r) == 1 {
		out.GitHub = githubReason(r[0])
	}
	return out
}

// oneMailbox reports whether a From value is, syntactically, one mailbox:
// no ',', ':' or ';' outside quoted strings, comments, angle brackets and
// domain literals. net/mail flattens group syntax ("Group: a@x;") into its
// members, so a group would otherwise pass as its one mailbox.
func oneMailbox(v string) bool {
	quoted, comment, angle, literal := false, 0, false, false
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case (quoted || comment > 0 || literal) && c == '\\':
			i++
		case quoted:
			quoted = c != '"'
		case comment > 0:
			switch c {
			case '(':
				comment++
			case ')':
				comment--
			}
		case literal:
			literal = c != ']'
		case angle:
			angle = c != '>'
		case c == '"':
			quoted = true
		case c == '(':
			comment = 1
		case c == '[':
			literal = true
		case c == '<':
			angle = true
		case c == ',' || c == ':' || c == ';':
			return false
		}
	}
	return !quoted && comment == 0 && !angle && !literal
}

// listID is the id of a List-Id value (RFC 2919: an optional phrase, then
// the id in angle brackets), lowercased; "" when it doesn't parse.
func listID(v string) string {
	v = strings.TrimSpace(v)
	if i := strings.LastIndexByte(v, '<'); i >= 0 {
		j := strings.IndexByte(v[i:], '>')
		if j < 0 || strings.TrimSpace(v[i+j+1:]) != "" {
			return ""
		}
		v = v[i+1 : i+j]
	}
	v = strings.ToLower(strings.TrimSpace(v))
	if !validList(v) {
		return ""
	}
	return v
}

// githubReason is an X-GitHub-Reason value, trimmed, if it is a plain
// lowercase word of at most 64 bytes; "" otherwise.
func githubReason(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 64 {
		return ""
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; !(c >= 'a' && c <= 'z' || c == '_') {
			return ""
		}
	}
	return v
}

// maxFiles bounds the copies of one message pneu reads, as unsubscribe
// does.
const maxFiles = 8

// errGone: the message has no file to read (a pull moved it); the pass
// skips it and it comes round again.
var errGone = errors.New("attention: message file gone")

// fileKey identifies the set of files a verdict was judged from: their
// names without the maildir info (flags change on read, the message
// doesn't), sorted, hashed.
func fileKey(files []string) string {
	names := make([]string, 0, len(files))
	for _, f := range files {
		name, _, _ := strings.Cut(filepath.Base(f), ":")
		names = append(names, name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	sum := sha256.Sum256([]byte(strings.Join(names, "\n")))
	return hex.EncodeToString(sum[:])
}

// copyFile is one open copy of a message, its reader at the body.
type copyFile struct {
	f   *os.File
	br  *bufio.Reader
	hdr *unsub.Header // nil when the header block doesn't parse
}

// sigs is what verification found: From says a signature by the From
// address's own domain covering From verified; List, that one also
// covered List-Id.
type sigs struct{ From, List bool }

// message is one message's files, open: their headers, whether every copy
// agreed on them, and (once verify ran) on their signatures. Each copy is
// read once, headers then body, from one descriptor, so what was
// classified is what is verified. A message whose copies disagree is
// never verified. close it.
type message struct {
	h      headers
	copies []copyFile
	agree  bool
	// sigsDisagree: the copies verified differently.
	sigsDisagree bool
	checked      bool
	sig          sigs
	sigErr       error
}

func (m *message) close() {
	for _, c := range m.copies {
		c.f.Close()
	}
}

// readMessage opens each of a message's files inside maildir and reads its
// header block, keeping it open at the body. A file that won't open is
// errGone; one whose header doesn't parse reads as no headers at all.
func readMessage(maildir string, files []string) (*message, error) {
	if len(files) == 0 {
		return nil, errGone
	}
	m := &message{agree: len(files) <= maxFiles}
	for i, name := range files[:min(len(files), maxFiles)] {
		f, err := unsub.Open(maildir, name)
		if err != nil {
			m.close()
			return nil, errGone
		}
		c := copyFile{f: f, br: bufio.NewReaderSize(f, 32<<10)}
		var h headers
		if hdr, err := unsub.ReadHeader(c.br); err == nil {
			c.hdr, h = hdr, readHeaders(hdr)
		}
		m.copies = append(m.copies, c)
		if i == 0 {
			m.h = h
		} else if h != m.h {
			m.agree = false
		}
	}
	return m, nil
}

// verify checks each copy's DKIM signatures, once: only a signature whose
// d= is exactly the From address's domain and which covers From is
// eligible (a parent domain could be a public suffix, and stdlib has no
// list of those), so no other domain is ever looked up. Every copy must
// give the same answer, or the message is unverified. The error is ctx's,
// or unsub.ErrTemporary when a key lookup failed for now and nothing
// verified. It costs DNS and a read of each body, so deciding calls it
// only where the answer can raise attention.
func (m *message) verify(ctx context.Context, v *unsub.Verifier) (sigs, error) {
	if m.checked {
		return m.sig, m.sigErr
	}
	m.checked = true
	if !m.agree || m.h.From == "" {
		return sigs{}, nil
	}
	dom := m.h.domain()
	temporary := false
	var first sigs
	for i, c := range m.copies {
		var got sigs
		if c.hdr != nil {
			found, err := v.VerifyEach(ctx, c.hdr, c.br, func(s unsub.Signature) bool { return s.Domain == dom })
			if err := ctx.Err(); err != nil {
				m.sigErr = err
				return sigs{}, err
			}
			temporary = temporary || errors.Is(err, unsub.ErrTemporary)
			for _, s := range found {
				got.From = true
				got.List = got.List || (m.h.List != "" && s.Covers(c.hdr, "List-Id"))
			}
		}
		if i == 0 {
			first = got
		} else if got != first {
			m.sigsDisagree = true
		}
	}
	switch {
	case temporary:
		m.sigErr = unsub.ErrTemporary
	case !m.sigsDisagree:
		m.sig = first
	}
	return m.sig, m.sigErr
}
