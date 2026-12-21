package attention

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/jsonopt"
)

// The call ledger, attention/<account>.calls (A8), under the verdict
// file's rules (store.go): 0600, O_NOFOLLOW, size-capped, parsed by token,
// temp + fsync + rename + fsync dir, written only by the daemon under the
// account's mutex. A call is reserved here, durably, before the model is
// started, keyed by message id and prompt (Classifier.Prompt): a message
// goes to a model at most once per prompt, whatever became of the answer,
// across restarts and crashes. The daily cap counts reservations. The
// answer, kind and attention alone, is kept with its reservation once it
// came, so a message eligible again under a prompt it was already
// answered under (notes A, then B, then A) takes that answer without a
// call. A reservation with no answer still blocks.
//
//	{"version": 1, "calls": {"<message-id>": {"claude/1": "2026-12-11T18:00:00Z",
//	  "claude/2": {"at": "2026-12-11T19:00:00Z", "kind": "bulk", "attention": "later"}}}}

// Bounds of the ledger.
const (
	MaxCallsFile = 16 << 20
	maxCalls     = 200_000 // reservations in the file
	maxPrompt    = 32
	// DailyCap is the reservations per UTC day an account makes unless
	// Options.DailyCap says otherwise.
	DailyCap = 500
	// callsKeep is how long a reservation outlives its message's verdict:
	// long enough to count in its day's cap.
	callsKeep = 48 * time.Hour
)

// calls are an account's reservations: message id → prompt → the call. A
// calls map is never written once it is the account's; every change
// clones what it touches.
type calls map[string]map[string]call

// call is one reservation: when it was made and, once the model answered,
// the answer (Attention "" until then).
type call struct {
	At        time.Time
	Kind      Kind
	Attention Level
}

func (c call) answered() bool { return c.Attention != "" }

func (c calls) get(id, prompt string) (call, bool) {
	r, ok := c[id][prompt]
	return r, ok
}

// answered is c with the answer recorded on the reservation for id under
// prompt; c itself when there is none.
func (c calls) answered(id, prompt string, kind Kind, level Level) calls {
	r, ok := c.get(id, prompt)
	if !ok {
		return c
	}
	next := maps.Clone(c)
	ps := maps.Clone(c[id])
	r.Kind, r.Attention = kind, level
	ps[prompt] = r
	next[id] = ps
	return next
}

// count is how many reservations fall on or after since and before until.
func (c calls) count(since, until time.Time) int {
	n := 0
	for _, ps := range c {
		for _, r := range ps {
			if !r.At.Before(since) && r.At.Before(until) {
				n++
			}
		}
	}
	return n
}

func (c calls) size() int {
	n := 0
	for _, ps := range c {
		n += len(ps)
	}
	return n
}

// reserved is c with the reservation added, dropping reservations older
// than callsKeep whose message has no verdict: its verdict went with
// KeepOut or eviction, and nothing would stop it being judged afresh.
func (c calls) reserved(id, prompt string, at time.Time, verdicts map[string]Verdict) calls {
	next := make(calls, len(c)+1)
	for mid, ps := range c {
		if _, ok := verdicts[mid]; ok || mid == id {
			next[mid] = ps
			continue
		}
		var keep map[string]call
		for p, r := range ps {
			if at.Sub(r.At) < callsKeep {
				if keep == nil {
					keep = map[string]call{}
				}
				keep[p] = r
			}
		}
		if keep != nil {
			next[mid] = keep
		}
	}
	ps := maps.Clone(next[id])
	if ps == nil {
		ps = map[string]call{}
	}
	ps[prompt] = call{At: at}
	next[id] = ps
	return next
}

// validPrompt: a backend's name, a slash, a version, and with the owner's
// notes a dash and 8 hex digits of their hash: "claude/2",
// "claude/2-0a1b2c3d".
func validPrompt(s string) bool {
	name, ver, ok := strings.Cut(s, "/")
	if !ok || name == "" || ver == "" || len(s) > maxPrompt {
		return false
	}
	if v, hash, ok := strings.Cut(ver, "-"); ok {
		if len(hash) != 8 || !validHex(hash) {
			return false
		}
		ver = v
	}
	if ver == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c < 'a' || c > 'z' {
			return false
		}
	}
	for i := 0; i < len(ver); i++ {
		if c := ver[i]; c < '0' || c > '9' {
			return false
		}
	}
	return ver[0] != '0'
}

func validHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// parseCall reads one reservation: a time (no answer yet), or an object
// of exactly at, kind and attention, the answer one a model may give.
func parseCall(raw jsontext.Value) (call, error) {
	switch raw.Kind() {
	case '"':
		var s string
		if err := jsonv2.Unmarshal(raw, &s); err != nil || len(s) > 32 {
			return call{}, errors.New("bad time")
		}
		at, err := parseTime(s)
		return call{At: at}, err
	case '{':
	default:
		return call{}, errors.New("a call is a time or an answer")
	}
	var w struct {
		At        *string `json:"at"`
		Kind      *string `json:"kind"`
		Attention *string `json:"attention"`
	}
	if jsonv2.Unmarshal(raw, &w, jsonopt.Strict) != nil {
		return call{}, errNotOurs
	}
	if !short(w.At, 32) || !short(w.Kind, 32) || !short(w.Attention, 32) {
		return call{}, errors.New("an answer needs at, kind and attention")
	}
	r := call{Kind: Kind(*w.Kind), Attention: Level(*w.Attention)}
	var err error
	if r.At, err = parseTime(*w.At); err != nil {
		return call{}, err
	}
	return r, validAnswer(r.Kind, r.Attention)
}

// validAnswer: a kind, and an attention below Now, as checkAnswer holds a
// model's answer.
func validAnswer(k Kind, l Level) error {
	if pk, err := ParseKind(string(k)); err != nil || pk == KindNone {
		return errors.New("bad kind")
	}
	if pl, err := ParseLevel(string(l)); err != nil || pl == Now {
		return errors.New("bad attention")
	}
	return nil
}

func callsPath(dir, account string) string { return filepath.Join(dir, account+".calls") }

// loadCalls reads an account's ledger: missing is empty, anything
// unreadable, over size or malformed an error, never empty.
func loadCalls(dir, account string) (calls, error) {
	if !config.ValidName(account) {
		return nil, errors.New("attention: bad account name")
	}
	if err := checkDir(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return calls{}, nil
		}
		return nil, err
	}
	p := callsPath(dir, account)
	b, err := readPrivate(p, MaxCallsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return calls{}, nil
	}
	if err != nil {
		return nil, err
	}
	c, err := parseCalls(b)
	if err != nil {
		return nil, fmt.Errorf("attention: %s: %w", p, err)
	}
	return c, nil
}

// saveCalls writes c as the account's ledger. A *renamedError is a write.
func saveCalls(dir, account string, c calls) error {
	if !config.ValidName(account) {
		return errors.New("attention: bad account name")
	}
	if c.size() > maxCalls {
		return fmt.Errorf("attention: %s's ledger over %d calls", account, maxCalls)
	}
	type answered struct {
		At        string `json:"at"`
		Kind      string `json:"kind"`
		Attention string `json:"attention"`
	}
	w := struct {
		Version int                       `json:"version"`
		Calls   map[string]map[string]any `json:"calls"`
	}{Version: Version, Calls: map[string]map[string]any{}}
	for id, ps := range c {
		if !validID(id) {
			return errors.New("attention: ledger: bad message-id")
		}
		m := map[string]any{}
		for p, r := range ps {
			if !validPrompt(p) || !validTime(r.At) || r.answered() && validAnswer(r.Kind, r.Attention) != nil {
				return errors.New("attention: ledger: bad call")
			}
			if r.answered() {
				m[p] = answered{formatTime(r.At), string(r.Kind), string(r.Attention)}
			} else {
				m[p] = formatTime(r.At)
			}
		}
		w.Calls[id] = m
	}
	b, err := json.Marshal(w)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if len(b) > MaxCallsFile {
		return fmt.Errorf("attention: %s's ledger over %d bytes", account, MaxCallsFile)
	}
	if err := prepareDir(dir); err != nil {
		return err
	}
	if err := writeAtomic(callsPath(dir, account), b); err != nil {
		var renamed *renamedError
		if errors.As(err, &renamed) {
			return err
		}
		return fmt.Errorf("attention: %w", err)
	}
	return nil
}

// parseCalls reads a ledger: exactly version and calls, each once, every
// id, prompt and time valid, nothing after, at most maxCalls calls (read
// no further than that). Its errors are fixed words: nothing read from
// the file is in them.
func parseCalls(b []byte) (calls, error) {
	var w struct {
		Version *uint64                   `json:"version"`
		Calls   map[string]jsontext.Value `json:"calls"`
	}
	if jsonv2.Unmarshal(b, &w, jsonopt.Strict) != nil {
		return nil, errNotOurs
	}
	if w.Version == nil || w.Calls == nil {
		return nil, errors.New("version or calls missing")
	}
	if *w.Version != Version {
		return nil, errors.New("another version")
	}
	c := calls{}
	n := 0
	for id, raw := range w.Calls {
		if !validID(id) {
			return nil, errors.New("bad message-id")
		}
		ps, err := jsonopt.Object[jsontext.Value](raw, maxCalls-n, jsonopt.Strict)
		if errors.Is(err, jsonopt.ErrOver) {
			return nil, fmt.Errorf("more than %d calls", maxCalls)
		}
		if err != nil {
			return nil, errNotOurs
		}
		n += len(ps)
		if len(ps) == 0 {
			continue
		}
		c[id] = map[string]call{}
		for p, raw := range ps {
			if !validPrompt(p) {
				return nil, errors.New("bad prompt")
			}
			r, err := parseCall(raw)
			if err != nil {
				return nil, err
			}
			c[id][p] = r
		}
	}
	return c, nil
}
