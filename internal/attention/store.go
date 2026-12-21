package attention

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/jsonopt"
)

// The verdict file, $XDG_STATE_HOME/pneu/attention/<account>.json (A2,
// A5): the directory exactly 0700 and ours (Lstat, no symlink), the file
// regular, ours, 0600, opened O_NOFOLLOW, size-capped, parsed by token
// (each key once, nothing after, every field bounded), written temp +
// fsync + rename + fsync dir. Only the daemon opens it, under the
// account's mutex. The checks are push state's (internal/push/state).

// Bounds.
const (
	Version    = 1
	MaxFile    = 16 << 20
	MaxRules   = 1_000
	MaxID      = 1024 // a message-id, in bytes
	MaxTries   = 5    // verifications that fail for now, per message
	maxAddress = 254
	maxList    = 255
	maxRev     = 1 << 53
	// LockFile is held by the daemon for its life; never replaced.
	LockFile = "daemon.lock"
)

// maxVerdicts caps a file's verdicts; a variable for tests.
var maxVerdicts = 50_000

// Dir is the attention directory under the state dir ($XDG_STATE_HOME/pneu,
// web.StateDir).
func Dir(stateDir string) string { return filepath.Join(stateDir, "attention") }

// File is one account's verdicts and rules. Revision counts the rules'
// changes, the GitHub owners' and the header rules'; an automatic verdict
// records the one it was decided under. Owners is the fingerprint of the
// account's GitHub owners the verdicts were decided for (ownersPrint; ""
// for none), HeaderRules the version of the rules for GitHub's mail they
// were decided under (0 in a file from before it), and OwnersRev the
// revision at which either last changed: a verdict on GitHub's mail
// decided before it is decided again in full.
type File struct {
	Revision    uint64
	Owners      string
	OwnersRev   uint64
	HeaderRules uint64
	Verdicts    map[string]Verdict // by message-id
	Rules       []Rule
}

func (f File) clone() File {
	f.Verdicts = maps.Clone(f.Verdicts)
	if f.Verdicts == nil {
		f.Verdicts = map[string]Verdict{}
	}
	f.Rules = slices.Clone(f.Rules)
	return f
}

// ownersLen is the length of an owners fingerprint.
const ownersLen = 16

// ownersPrint is the fingerprint of a set of GitHub owners (lowercased):
// the first 8 bytes of the SHA-256 of their sorted names, in hex; "" for
// none, so a file written before owners existed matches no owners.
func ownersPrint(owners map[string]bool) string {
	if len(owners) == 0 {
		return ""
	}
	names := slices.Sorted(maps.Keys(owners))
	sum := sha256.Sum256([]byte(strings.Join(names, ",")))
	return hex.EncodeToString(sum[:ownersLen/2])
}

func filePath(dir, account string) string { return filepath.Join(dir, account+".json") }

// load reads an account's file. A missing directory or file is an empty
// File; anything unreadable, over size or malformed is an error, never
// empty.
func load(dir, account string) (File, error) {
	if !config.ValidName(account) {
		return File{}, errors.New("attention: bad account name")
	}
	// A new store has no verdict to decide again.
	empty := File{HeaderRules: HeaderRules, Verdicts: map[string]Verdict{}}
	if err := checkDir(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return empty, nil
		}
		return File{}, err
	}
	p := filePath(dir, account)
	b, err := readPrivate(p, MaxFile)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return File{}, err
	}
	f, err := parse(b)
	if err != nil {
		return File{}, fmt.Errorf("attention: %s: %w", p, err)
	}
	return f, nil
}

// save writes f as the account's file.
func save(dir, account string, f File) error {
	if !config.ValidName(account) {
		return errors.New("attention: bad account name")
	}
	if err := f.validate(); err != nil {
		return fmt.Errorf("attention: %w", err)
	}
	b, err := encode(f)
	if err != nil {
		return err
	}
	if len(b) > MaxFile {
		return fmt.Errorf("attention: %s's verdicts over %d bytes", account, MaxFile)
	}
	if err := prepareDir(dir); err != nil {
		return err
	}
	if err := writeAtomic(filePath(dir, account), b); err != nil {
		return fmt.Errorf("attention: %w", err)
	}
	return nil
}

// --- the file's shape ------------------------------------------------

const timeLayout = time.RFC3339

func formatTime(t time.Time) string { return t.UTC().Truncate(time.Second).Format(timeLayout) }

// parseTime reads a time written by formatTime, and only that spelling,
// between 2020 and 9999.
func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(timeLayout, s)
	if err != nil || formatTime(t) != s || t.Year() < 2020 {
		return time.Time{}, errors.New("not a UTC RFC 3339 time")
	}
	return t, nil
}

func validTime(t time.Time) bool {
	_, err := parseTime(formatTime(t))
	return err == nil
}

// validID: a message-id as notmuch gives it, bounded, valid UTF-8, no
// control characters.
func validID(s string) bool {
	if s == "" || len(s) > MaxID || !utf8.ValidString(s) {
		return false
	}
	return strings.IndexFunc(s, unicode.IsControl) < 0
}

// validFileKey: 64 lowercase hex digits (fileKey's).
func validFileKey(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// validAddress: one lowercased mailbox address, local@domain, no space or
// control characters.
func validAddress(s string) bool {
	if len(s) < 3 || len(s) > maxAddress || !utf8.ValidString(s) || s != strings.ToLower(s) {
		return false
	}
	at := strings.LastIndexByte(s, '@')
	if at <= 0 || at == len(s)-1 {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) < 0
}

// validList: a lowercased List-Id (RFC 2919 list-id, a dot-atom with at
// least one dot).
func validList(s string) bool {
	if len(s) > maxList || s != strings.ToLower(s) || !strings.Contains(s, ".") {
		return false
	}
	for l := range strings.SplitSeq(s, ".") {
		if l == "" {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-/=?^_`{|}~", c) >= 0) {
				return false
			}
		}
	}
	return true
}

// validDomain: a lowercased DNS name with at least one dot, as a DKIM d=
// must be.
func validDomain(s string) bool {
	if s == "" || len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	for l := range strings.SplitSeq(s, ".") {
		if l == "" || len(l) > 63 {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

func (v Verdict) validate() error {
	if _, err := ParseKind(string(v.Kind)); err != nil {
		return err
	}
	if _, err := ParseLevel(string(v.Attention)); err != nil {
		return err
	}
	if _, err := ParseBy(string(v.By)); err != nil {
		return err
	}
	if v.By == ByUser {
		if v.Files != "" || v.Rev != 0 || v.Ruled || v.Kept || v.Prompt != "" || v.Tries != 0 || !v.Retry.IsZero() {
			return errors.New("a user verdict with a pass's fields")
		}
	} else {
		switch {
		case !validFileKey(v.Files):
			return errors.New("bad files")
		case v.Rev >= maxRev:
			return errors.New("bad rev")
		case v.Ruled && v.By != ByRule:
			return errors.New("ruled, but not by a rule")
		case v.Kept && (v.By != ByRule || !v.Final):
			return errors.New("kept, but not a rule's final verdict")
		case v.Kept && !v.Ruled && v.Attention != Today:
			return errors.New("kept, but not today")
		case v.Prompt != "" && (v.By != ByModel || !validPrompt(v.Prompt)):
			return errors.New("bad prompt")
		case v.Tries < 0 || v.Tries > MaxTries:
			return errors.New("bad tries")
		case !v.Retry.IsZero() && (!validTime(v.Retry) || v.Tries == 0 || v.Tries == MaxTries):
			return errors.New("bad retry")
		}
	}
	switch {
	case !validTime(v.At):
		return errors.New("bad at")
	case !v.Out.IsZero() && !validTime(v.Out):
		return errors.New("bad out")
	case !v.Arrived.IsZero() && !validTime(v.Arrived):
		return errors.New("bad arrived")
	case !v.Arrived.IsZero() && v.Kept:
		return errors.New("kept, but arrived")
	case v.By == ByUser && !v.Final:
		return errors.New("a user verdict not final")
	case v.By == ByModel && v.Attention == Now:
		return errors.New("a model verdict at now")
	case v.By == ByRule && v.Attention == Now && !v.Verified:
		return errors.New("a rule's now on an unverified sender")
	}
	return nil
}

func (r Rule) validate() error {
	if _, err := ParseLevel(string(r.Attention)); err != nil {
		return err
	}
	switch {
	case !validTime(r.At):
		return errors.New("bad at")
	case r.From != "" && (r.List != "" || r.Domain != ""):
		return errors.New("both from and list")
	case r.From != "" && !validAddress(r.From):
		return errors.New("bad from")
	case r.From == "" && !validList(r.List):
		return errors.New("bad list")
	case r.Domain != "" && !validDomain(r.Domain):
		return errors.New("bad domain")
	}
	return nil
}

func (f File) validate() error {
	if len(f.Verdicts) > maxVerdicts {
		return fmt.Errorf("more than %d verdicts", maxVerdicts)
	}
	if f.Revision >= maxRev {
		return errors.New("bad revision")
	}
	if f.OwnersRev > f.Revision || (f.Owners != "" && (len(f.Owners) != ownersLen || !validHex(f.Owners))) {
		return errors.New("bad owners")
	}
	if len(f.Rules) > MaxRules {
		return fmt.Errorf("more than %d rules", MaxRules)
	}
	for id, v := range f.Verdicts {
		if !validID(id) {
			return errors.New("bad message-id")
		}
		if err := v.validate(); err != nil {
			return fmt.Errorf("verdict: %w", err)
		}
		if v.Rev > f.Revision {
			return errors.New("verdict: rev ahead of the rules")
		}
	}
	seen := map[string]bool{}
	for i, r := range f.Rules {
		if err := r.validate(); err != nil {
			return fmt.Errorf("rule %d: %w", i, err)
		}
		if seen[r.key()] {
			return fmt.Errorf("rule %d: a second rule for the same sender", i)
		}
		seen[r.key()] = true
	}
	return nil
}

// The file as read: a required key, or an optional one whose presence
// matters, is a pointer until checked.
type (
	fileIn struct {
		Version     *uint64        `json:"version"`
		Revision    *uint64        `json:"revision"`
		Owners      string         `json:"owners"`
		OwnersRev   uint64         `json:"ownersRev"`
		HeaderRules uint64         `json:"headerRules"`
		Verdicts    jsontext.Value `json:"verdicts"`
		Rules       jsontext.Value `json:"rules"`
	}
	verdictIn struct {
		Kind      *string `json:"kind"`
		Attention *string `json:"attention"`
		By        *string `json:"by"`
		Final     *bool   `json:"final"`
		Verified  *bool   `json:"verified"`
		At        *string `json:"at"`
		Out       *string `json:"out"`
		Arrived   *string `json:"arrived"`
		Files     string  `json:"files"`
		Rev       uint64  `json:"rev"`
		Ruled     bool    `json:"ruled"`
		Kept      bool    `json:"kept"`
		Prompt    string  `json:"prompt"`
		Tries     uint64  `json:"tries"`
		Retry     *string `json:"retry"`
	}
	ruleIn struct {
		From      *string `json:"from"`
		List      *string `json:"list"`
		Domain    *string `json:"domain"`
		Attention *string `json:"attention"`
		At        *string `json:"at"`
	}
)

// errNotOurs is every refusal of a decode, in fixed words: the decoder's
// own quote what it read (a number as written), and the files' errors
// reach the log.
var errNotOurs = errors.New("not JSON as pneu writes it")

// parse reads a file's bytes: exactly the known keys, each once, no null,
// nothing after, every field bounded and valid, the verdicts and rules
// read no further than their caps. Its errors are fixed words: nothing
// read from the file is in them.
func parse(b []byte) (File, error) {
	var w fileIn
	if jsonv2.Unmarshal(b, &w, jsonopt.Strict) != nil {
		return File{}, errNotOurs
	}
	switch {
	case w.Version != nil && *w.Version > 1000, w.Revision != nil && *w.Revision > maxRev-1,
		len(w.Owners) > ownersLen, w.OwnersRev > maxRev-1, w.HeaderRules > 1000:
		return File{}, errors.New("a field over its bound")
	}
	var verdicts map[string]verdictIn
	var rules []ruleIn
	var err error
	if w.Verdicts != nil {
		if verdicts, err = jsonopt.Object[verdictIn](w.Verdicts, maxVerdicts, jsonopt.Strict); errors.Is(err, jsonopt.ErrOver) {
			return File{}, fmt.Errorf("more than %d verdicts", maxVerdicts)
		} else if err != nil {
			return File{}, errNotOurs
		}
	}
	if w.Rules != nil {
		if rules, err = jsonopt.Array[ruleIn](w.Rules, MaxRules, jsonopt.Strict); errors.Is(err, jsonopt.ErrOver) {
			return File{}, fmt.Errorf("more than %d rules", MaxRules)
		} else if err != nil {
			return File{}, errNotOurs
		}
	}
	f := File{Owners: w.Owners, OwnersRev: w.OwnersRev, HeaderRules: w.HeaderRules, Verdicts: map[string]Verdict{}}
	for id, wv := range verdicts {
		if !validID(id) {
			return File{}, errors.New("bad message-id")
		}
		v, err := parseVerdict(wv)
		if err != nil {
			return File{}, err
		}
		f.Verdicts[id] = v
	}
	for _, wr := range rules {
		r, err := parseRule(wr)
		if err != nil {
			return File{}, err
		}
		f.Rules = append(f.Rules, r)
	}
	for _, k := range []struct {
		name string
		ok   bool
	}{{"version", w.Version != nil}, {"revision", w.Revision != nil}, {"verdicts", w.Verdicts != nil}, {"rules", w.Rules != nil}} {
		if !k.ok {
			return File{}, fmt.Errorf("field %q missing", k.name)
		}
	}
	if *w.Version != Version {
		return File{}, errors.New("another version")
	}
	f.Revision = *w.Revision
	if err := f.validate(); err != nil {
		return File{}, err
	}
	return f, nil
}

// short: s is set and at most max bytes.
func short(s *string, max int) bool { return s != nil && len(*s) <= max }

func parseVerdict(w verdictIn) (Verdict, error) {
	for _, k := range []struct {
		name string
		ok   bool
	}{
		{"kind", short(w.Kind, 32)}, {"attention", short(w.Attention, 32)}, {"by", short(w.By, 32)},
		{"final", w.Final != nil}, {"verified", w.Verified != nil}, {"at", short(w.At, 32)},
	} {
		if !k.ok {
			return Verdict{}, fmt.Errorf("field %q missing or over its bound", k.name)
		}
	}
	if (w.Out != nil && len(*w.Out) > 32) || (w.Arrived != nil && len(*w.Arrived) > 32) || (w.Retry != nil && len(*w.Retry) > 32) ||
		len(w.Files) > 64 || w.Rev > maxRev-1 || len(w.Prompt) > maxPrompt || w.Tries > MaxTries {
		return Verdict{}, errors.New("a field over its bound")
	}
	v := Verdict{Kind: Kind(*w.Kind), Attention: Level(*w.Attention), By: By(*w.By), Final: *w.Final, Verified: *w.Verified,
		Files: w.Files, Rev: w.Rev, Ruled: w.Ruled, Kept: w.Kept, Prompt: w.Prompt, Tries: int(w.Tries)}
	var err error
	if v.At, err = parseTime(*w.At); err != nil {
		return Verdict{}, err
	}
	for _, t := range []struct {
		s   *string
		dst *time.Time
	}{{w.Out, &v.Out}, {w.Arrived, &v.Arrived}, {w.Retry, &v.Retry}} {
		if t.s != nil {
			if *t.dst, err = parseTime(*t.s); err != nil {
				return Verdict{}, err
			}
		}
	}
	return v, v.validate()
}

func parseRule(w ruleIn) (Rule, error) {
	if (w.From != nil && len(*w.From) > maxAddress) || (w.List != nil && len(*w.List) > maxList) ||
		(w.Domain != nil && len(*w.Domain) > 253) || !short(w.Attention, 32) || !short(w.At, 32) {
		return Rule{}, errors.New("a rule is from, or list and domain, with attention and at")
	}
	r := Rule{Attention: Level(*w.Attention)}
	switch {
	case w.From != nil && w.List == nil && w.Domain == nil:
		if *w.From == "" {
			return Rule{}, errors.New("empty from")
		}
		r.From = *w.From
	case w.From == nil && w.List != nil && w.Domain != nil:
		r.List, r.Domain = *w.List, *w.Domain
	default:
		return Rule{}, errors.New("a rule is from, or list and domain, with attention and at")
	}
	var err error
	if r.At, err = parseTime(*w.At); err != nil {
		return Rule{}, err
	}
	return r, r.validate()
}

type wireVerdict struct {
	Kind      string `json:"kind"`
	Attention string `json:"attention"`
	By        string `json:"by"`
	Final     bool   `json:"final"`
	Verified  bool   `json:"verified"`
	At        string `json:"at"`
	Out       string `json:"out,omitempty"`
	Arrived   string `json:"arrived,omitempty"`
	Files     string `json:"files,omitempty"`
	Rev       uint64 `json:"rev,omitempty"`
	Ruled     bool   `json:"ruled,omitempty"`
	Kept      bool   `json:"kept,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
	Tries     int    `json:"tries,omitempty"`
	Retry     string `json:"retry,omitempty"`
}

type wireFromRule struct {
	From      string `json:"from"`
	Attention string `json:"attention"`
	At        string `json:"at"`
}

type wireListRule struct {
	List      string `json:"list"`
	Domain    string `json:"domain"`
	Attention string `json:"attention"`
	At        string `json:"at"`
}

// encode is f's bytes: deterministic (encoding/json sorts map keys).
func encode(f File) ([]byte, error) {
	w := struct {
		Version     int                    `json:"version"`
		Revision    uint64                 `json:"revision"`
		Owners      string                 `json:"owners,omitempty"`
		OwnersRev   uint64                 `json:"ownersRev,omitempty"`
		HeaderRules uint64                 `json:"headerRules,omitempty"`
		Verdicts    map[string]wireVerdict `json:"verdicts"`
		Rules       []any                  `json:"rules"`
	}{Version: Version, Revision: f.Revision, Owners: f.Owners, OwnersRev: f.OwnersRev, HeaderRules: f.HeaderRules,
		Verdicts: map[string]wireVerdict{}, Rules: []any{}}
	for id, v := range f.Verdicts {
		wv := wireVerdict{Kind: string(v.Kind), Attention: string(v.Attention), By: string(v.By), Final: v.Final, Verified: v.Verified,
			At: formatTime(v.At), Files: v.Files, Rev: v.Rev, Ruled: v.Ruled, Kept: v.Kept, Prompt: v.Prompt, Tries: v.Tries}
		if !v.Out.IsZero() {
			wv.Out = formatTime(v.Out)
		}
		if !v.Arrived.IsZero() {
			wv.Arrived = formatTime(v.Arrived)
		}
		if !v.Retry.IsZero() {
			wv.Retry = formatTime(v.Retry)
		}
		w.Verdicts[id] = wv
	}
	for _, r := range f.Rules {
		if r.From != "" {
			w.Rules = append(w.Rules, wireFromRule{r.From, string(r.Attention), formatTime(r.At)})
		} else {
			w.Rules = append(w.Rules, wireListRule{r.List, r.Domain, string(r.Attention), formatTime(r.At)})
		}
	}
	b, err := json.Marshal(w)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// --- files -----------------------------------------------------------

// prepareDir makes the attention directory (and its parent) 0700 if
// missing, then checks it.
func prepareDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return fmt.Errorf("attention: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("attention: %w", err)
	}
	return checkDir(dir)
}

// checkDir insists, via Lstat so a symlink is seen as one: a directory,
// ours, mode exactly 0700.
func checkDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("attention: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("attention: %s is not a directory (%v); remove it", dir, fi.Mode().Type())
	}
	if uid, ok := ownerOf(fi); !ok || uid != os.Getuid() {
		return fmt.Errorf("attention: %s is owned by uid %d, not us", dir, uid)
	}
	if m := fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky); m != 0o700 {
		return fmt.Errorf("attention: %s has mode %v, want exactly 0700; chmod 700 it", dir, m)
	}
	return nil
}

func ownerOf(fi fs.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, false
	}
	return int(st.Uid), true
}

// checkPrivate insists an open file is a regular file of ours, mode
// exactly 0600.
func checkPrivate(f *os.File, name string) error {
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("attention: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("attention: %s isn't a regular file", name)
	}
	if uid, ok := ownerOf(fi); !ok || uid != os.Getuid() {
		return fmt.Errorf("attention: %s is owned by uid %d, not us", name, uid)
	}
	if m := fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky); m != 0o600 {
		return fmt.Errorf("attention: %s has mode %v, want 0600", name, m)
	}
	return nil
}

// readPrivate reads path (O_NOFOLLOW, and O_NONBLOCK so a FIFO planted
// there can't hang the open), checked by checkPrivate, at most max bytes.
func readPrivate(path string, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("attention: %s is a symlink", path)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("attention: %w", err)
	}
	defer f.Close()
	if err := checkPrivate(f, path); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, fmt.Errorf("attention: %w", err)
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("attention: %s is over %d bytes", path, max)
	}
	return b, nil
}

// writeAtomic replaces path with b, 0600: temp file, fsync, rename, fsync
// the directory, so a crash leaves the old file or the new one.
func writeAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := checkDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return &renamedError{err}
	}
	defer d.Close()
	if err := syncDir(d); err != nil {
		return &renamedError{err}
	}
	return nil
}

// syncDir is the directory fsync; tests replace it.
var syncDir = func(d *os.File) error { return d.Sync() }

// renamedError: the new file is in place, but the directory's fsync
// failed. What is on disk (and what the next open reads) is the new file,
// so the caller must take it as written.
type renamedError struct{ err error }

func (e *renamedError) Error() string { return "attention: syncing the directory: " + e.err.Error() }
func (e *renamedError) Unwrap() error { return e.err }

// openLock opens (creating 0600) the lock file, checked by checkPrivate.
func openLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("attention: %s is a symlink", path)
		}
		return nil, fmt.Errorf("attention: lock: %w", err)
	}
	if err := checkPrivate(f, path); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// lockDir takes the directory's lock file (exclusive flock, not waiting),
// making the directory 0700 if missing. Two servers sharing a state dir
// (different --listen ports) would overwrite each other's corrections:
// the one without the lock runs no attention.
func lockDir(dir string) (*os.File, error) {
	if err := prepareDir(dir); err != nil {
		return nil, err
	}
	f, err := openLock(filepath.Join(dir, LockFile))
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("attention: %s is held by another pneu", filepath.Join(dir, LockFile))
		}
		return nil, fmt.Errorf("attention: lock: %w", err)
	}
	return f, nil
}
