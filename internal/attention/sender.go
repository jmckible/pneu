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

	"golang.org/x/net/publicsuffix"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/unsub"
)

// headers is what deciding reads off one message file's header block. It
// is comparable: a message's copies must give equal headers.
type headers struct {
	parsed bool
	// From is the one From mailbox, lowercased; "" unless the message has
	// exactly one From header holding exactly one mailbox.
	From string
	// Bot: From is at github.com and its display name, decoded and
	// trimmed, ends in [bot], as every GitHub App's does and no person's
	// (docs/inbox.md, 1). No other part of the name is kept, so copies
	// that differ only in it still agree.
	Bot bool
	// List is the one List-Id's id, lowercased; "" unless exactly one
	// List-Id that parses. HasList is any List-Id at all.
	List    string
	HasList bool
	// ListName is that List-Id's phrase, the words before its id, trimmed
	// and lowercased; "" with none.
	ListName string
	Unsub    bool // any List-Unsubscribe
	// Precedence: a Precedence of bulk, list or junk.
	Precedence bool
	// Auto: an Auto-Submitted other than "no".
	Auto bool
	// GitHub is the one X-GitHub-Reason; "" unless exactly one, plain.
	GitHub string
	// GitHubCc is the reason GitHub puts in the Cc as a mailbox
	// (<mention@noreply.github.com>): the local part of the one
	// @noreply.github.com mailbox in the one Cc header, plain; "" when
	// there are none or several.
	GitHubCc string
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

// addressParser leaves an unknown charset's bytes as they are: a display
// name pneu can't decode mustn't make a sender unparseable, and the name
// is read only for its [bot] suffix.
var addressParser = &mail.AddressParser{WordDecoder: &mime.WordDecoder{
	CharsetReader: func(_ string, r io.Reader) (io.Reader, error) { return r, nil },
}}

func readHeaders(h *unsub.Header) headers {
	out := headers{parsed: true}
	if from := h.Values("From"); len(from) == 1 && oneMailbox(from[0]) {
		if a, err := addressParser.Parse(from[0]); err == nil {
			if addr := lowerASCII(a.Address); validAddress(addr) {
				out.From = addr
				out.Bot = out.domain() == "github.com" && strings.HasSuffix(strings.TrimSpace(a.Name), "[bot]")
			}
		}
	}
	ids := h.Values("List-Id")
	out.HasList = len(ids) > 0
	if len(ids) == 1 {
		out.List = listID(ids[0])
		out.ListName = listPhrase(ids[0])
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
	if cc := h.Values("Cc"); len(cc) == 1 {
		out.GitHubCc = githubCcReason(cc[0])
	}
	return out
}

// githubCcReason is the local part of the one @noreply.github.com mailbox
// in a Cc value, if it is a plain reason word; "" when the value doesn't
// parse or holds none or more than one.
func githubCcReason(v string) string {
	list, err := addressParser.ParseList(v)
	if err != nil {
		return ""
	}
	reason, n := "", 0
	for _, a := range list {
		addr := lowerASCII(a.Address)
		if local, ok := strings.CutSuffix(addr, "@noreply.github.com"); ok {
			reason, n = local, n+1
		}
	}
	if n != 1 {
		return ""
	}
	return githubReason(reason)
}

// githubOwner is the repository owner a GitHub List-Id names, read from
// both its halves, which must agree: the id <repo.owner.github.com> (the
// label before .github.com is the owner, 1 to 39 of GitHub's name
// characters; before it the repository, of GitHub's repository
// characters, dots included) and the phrase owner/repo. "" for anything
// else, either half missing included.
func githubOwner(list, phrase string) string {
	rest, ok := strings.CutSuffix(list, ".github.com")
	if !ok {
		return ""
	}
	i := strings.LastIndexByte(rest, '.')
	if i <= 0 {
		return ""
	}
	repo, owner := rest[:i], rest[i+1:]
	if !config.ValidGitHubOwner(owner) || len(repo) > 100 || phrase != owner+"/"+repo {
		return ""
	}
	for j := 0; j < len(repo); j++ {
		if c := repo[j]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return ""
		}
	}
	return owner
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
	v = lowerASCII(strings.TrimSpace(v))
	if !validList(v) {
		return ""
	}
	return v
}

// listPhrase is the phrase of a List-Id value, the text before its id in
// angle brackets, trimmed and lowercased; "" when there is none.
func listPhrase(v string) string {
	i := strings.LastIndexByte(v, '<')
	if i < 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(v[:i]))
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
// covered List-Id; GitHub, that one covered List-Id and Cc both, the
// headers GitHub's reason and repository are read from.
type sigs struct{ From, List, GitHub bool }

// message is one message's files, open: their headers, whether every copy
// agreed on them, and (once verify ran) on their signatures. Each copy is
// read once, headers then body, from one descriptor, so what was
// classified is what is verified. A message whose copies disagree is
// never verified. close it.
type message struct {
	h      headers
	key    string // fileKey of the files it was read from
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
	m := &message{agree: len(files) <= maxFiles, key: fileKey(files)}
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
// d= is aligned with the From address's domain (aligned) and which covers
// From is eligible, so no other domain is ever looked up. Every copy must
// give the same answer, or the message is unverified. The error is ctx's,
// or unsub.ErrTemporary when a key lookup failed for now and nothing
// verified. It costs DNS and a read of each body, so deciding calls it
// only where the answer can raise attention.
func (m *message) verify(ctx context.Context, v *unsub.Verifier) (sigs, error) {
	return m.verifyAs(ctx, v, false)
}

// verifyAs is verify, and with workspace, Google Workspace's default
// signature for From's domain (workspaceSigner) is eligible for From
// too. Only contacts' photos pass it (VerifiedPhotoSender); List and
// GitHub stay the own domain's alone.
func (m *message) verifyAs(ctx context.Context, v *unsub.Verifier, workspace bool) (sigs, error) {
	if m.checked {
		return m.sig, m.sigErr
	}
	m.checked = true
	if !m.agree || m.h.From == "" {
		return sigs{}, nil
	}
	dom := m.h.domain()
	eligible := func(s unsub.Signature) bool { return aligned(dom, s.Domain) }
	if workspace {
		eligible = func(s unsub.Signature) bool { return aligned(dom, s.Domain) || workspaceSigner(dom, s.Domain) }
	}
	temporary := false
	var first sigs
	for i, c := range m.copies {
		var got sigs
		if c.hdr != nil {
			found, err := v.VerifyEach(ctx, c.hdr, c.br, eligible)
			if err := ctx.Err(); err != nil {
				m.sigErr = err
				return sigs{}, err
			}
			temporary = temporary || errors.Is(err, unsub.ErrTemporary)
			for _, s := range found {
				got.From = true
				if !aligned(dom, s.Domain) {
					continue
				}
				got.List = got.List || (m.h.List != "" && s.Covers(c.hdr, "List-Id"))
				got.GitHub = got.GitHub || (m.h.List != "" && s.Covers(c.hdr, "List-Id", "Cc"))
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

// FileKey identifies a message's set of files as a verdict's Files does:
// another set of files is another message to judge.
func FileKey(files []string) string { return fileKey(files) }

// VerifiedSender reports whether a message's sender is from, verified as
// deciding verifies one (docs/attention.md "Who sent it"): its files read
// here, every copy agreeing on its headers and on its signatures, From
// exactly one mailbox equal to from (compared lowercased), and a
// signature aligned with From's domain (aligned) that covers From
// verifying.
// false with a nil error is a verdict; an error (a file gone, ctx's,
// unsub.ErrTemporary) is none yet.
func VerifiedSender(ctx context.Context, v *unsub.Verifier, maildir string, files []string, from string) (bool, error) {
	return verifiedSender(ctx, v, maildir, files, from, false)
}

// VerifiedPhotoSender is VerifiedSender for contacts' photos
// (docs/contacts.md C7), which also take Google Workspace's default
// signature for From's domain (workspaceSigner). Attention never does.
func VerifiedPhotoSender(ctx context.Context, v *unsub.Verifier, maildir string, files []string, from string) (bool, error) {
	return verifiedSender(ctx, v, maildir, files, from, true)
}

func verifiedSender(ctx context.Context, v *unsub.Verifier, maildir string, files []string, from string, workspace bool) (bool, error) {
	m, err := readMessage(maildir, files)
	if err != nil {
		return false, err
	}
	defer m.close()
	if !m.agree || m.h.From == "" || m.h.From != lowerASCII(from) {
		return false, nil
	}
	s, err := m.verifyAs(ctx, v, workspace)
	if err != nil {
		return false, err
	}
	return s.From, nil
}

// aligned reports whether a signature by d speaks for mail From dom
// (docs/attention.md "Who sent it"), as DMARC's relaxed alignment does:
// d is dom, or a parent of dom at or below dom's registrable domain, the
// public suffix list's eTLD+1, its private section included (d=github.io
// never speaks for alice.github.io). So a public suffix is never a
// parent that counts. Both are read as the headers give them, ASCII
// only, lowercased, one trailing root dot dropped: d= is ASCII (unsub's
// parser), and the list is in A-labels, so a From domain in UTF-8 is
// never compared with it. Anything else aligns with nothing. Deciding
// calls it before any lookup, so an unaligned d= costs no DNS.
func aligned(dom, d string) bool {
	dom, d = asciiName(dom), asciiName(d)
	if dom == "" || d == "" {
		return false
	}
	if d == dom {
		return true
	}
	if !strings.HasSuffix(dom, "."+d) {
		return false
	}
	reg, err := publicsuffix.EffectiveTLDPlusOne(dom)
	return err == nil && (d == reg || strings.HasSuffix(d, "."+reg))
}

// asciiName is s with one trailing dot dropped, if it is then a DNS name
// of ASCII letters, digits, '-' and '_' in non-empty labels of at most 63
// bytes, 253 in all, lowercased; "" otherwise. ASCII is checked before
// lowercasing, and only A-Z are lowered (lowerASCII).
func asciiName(s string) string {
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > 253 {
		return ""
	}
	for l := range strings.SplitSeq(s, ".") {
		if l == "" || len(l) > 63 {
			return ""
		}
		for i := 0; i < len(l); i++ {
			if c := l[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return ""
			}
		}
	}
	return lowerASCII(s)
}

// lowerASCII lowercases A-Z alone. strings.ToLower maps some non-ASCII
// letters into ASCII (U+0130 to i, U+212A KELVIN SIGN to k), which would
// let an address or domain in another script pass for an ASCII one. A
// From that still has an upper-case letter after it fails validAddress.
func lowerASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if c := b[j]; c >= 'A' && c <= 'Z' {
					b[j] = c + 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// workspaceSigner reports whether d is the d= Google Workspace signs a
// domain's mail with when the domain has no key of its own:
// <dom, each '.' a '-'>.<8 digits>.gappssmtp.com, so its key is looked up
// under Google's gappssmtp.com and nowhere else. Only for a dom of
// letters, digits and dots with no empty label: with no '-' in dom the
// mapping is one-to-one, and no other domain names the same signer
// (docs/contacts.md C7). Both are lowercase, as From and d= are read.
func workspaceSigner(dom, d string) bool {
	if !strings.Contains(dom, ".") {
		return false
	}
	for l := range strings.SplitSeq(dom, ".") {
		if l == "" {
			return false
		}
		for i := 0; i < len(l); i++ {
			if c := l[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
				return false
			}
		}
	}
	rest, ok := strings.CutPrefix(d, strings.ReplaceAll(dom, ".", "-")+".")
	if !ok {
		return false
	}
	date, ok := strings.CutSuffix(rest, ".gappssmtp.com")
	if !ok || len(date) != 8 {
		return false
	}
	for i := 0; i < len(date); i++ {
		if date[i] < '0' || date[i] > '9' {
			return false
		}
	}
	return true
}
