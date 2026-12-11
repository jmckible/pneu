package attention

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/strictjson"
)

// The call ledger, attention/<account>.calls (A8), under the verdict
// file's rules (store.go): 0600, O_NOFOLLOW, size-capped, parsed by token,
// temp + fsync + rename + fsync dir, written only by the daemon under the
// account's mutex. A call is reserved here, durably, before the model is
// started, keyed by message id and prompt (Classifier.Prompt): a message
// goes to a model at most once per prompt, whatever became of the answer,
// across restarts and crashes. The daily cap counts reservations.
//
//	{"version": 1, "calls": {"<message-id>": {"claude/1": "2026-12-11T18:00:00Z"}}}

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

// calls are an account's reservations: message id → prompt → when. A
// calls map is never written once it is the account's; every change
// clones what it touches.
type calls map[string]map[string]time.Time

func (c calls) has(id, prompt string) bool {
	_, ok := c[id][prompt]
	return ok
}

// count is how many reservations fall on or after since and before until.
func (c calls) count(since, until time.Time) int {
	n := 0
	for _, ps := range c {
		for _, at := range ps {
			if !at.Before(since) && at.Before(until) {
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
		var keep map[string]time.Time
		for p, t := range ps {
			if at.Sub(t) < callsKeep {
				if keep == nil {
					keep = map[string]time.Time{}
				}
				keep[p] = t
			}
		}
		if keep != nil {
			next[mid] = keep
		}
	}
	ps := maps.Clone(next[id])
	if ps == nil {
		ps = map[string]time.Time{}
	}
	ps[prompt] = at
	next[id] = ps
	return next
}

// validPrompt: a backend's name, a slash, a version: "claude/1".
func validPrompt(s string) bool {
	name, ver, ok := strings.Cut(s, "/")
	if !ok || name == "" || ver == "" || len(s) > maxPrompt {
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
	w := struct {
		Version int                          `json:"version"`
		Calls   map[string]map[string]string `json:"calls"`
	}{Version: Version, Calls: map[string]map[string]string{}}
	for id, ps := range c {
		if !validID(id) {
			return errors.New("attention: ledger: bad message-id")
		}
		m := map[string]string{}
		for p, at := range ps {
			if !validPrompt(p) || !validTime(at) {
				return errors.New("attention: ledger: bad call")
			}
			m[p] = formatTime(at)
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

// parseCalls reads a ledger by token: exactly version and calls, each
// once, every id, prompt and time valid, nothing after.
func parseCalls(b []byte) (calls, error) {
	c := calls{}
	var version uint64
	seen := map[string]bool{}
	n := 0
	err := strictjson.Whole(b, func(dec *json.Decoder, key string) error {
		seen[key] = true
		var err error
		switch key {
		case "version":
			version, err = strictjson.Uint(dec, 1000)
		case "calls":
			err = strictjson.Object(dec, func(id string) error {
				if !validID(id) {
					return errors.New("bad message-id")
				}
				ps := map[string]time.Time{}
				c[id] = ps
				return strictjson.Object(dec, func(p string) error {
					if !validPrompt(p) {
						return errors.New("bad prompt")
					}
					if n++; n > maxCalls {
						return fmt.Errorf("more than %d calls", maxCalls)
					}
					s, err := strictjson.String(dec, 32)
					if err != nil {
						return err
					}
					ps[p], err = parseTime(s)
					return err
				})
			})
		default:
			return strictjson.ErrUnknown
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if !seen["version"] || !seen["calls"] {
		return nil, errors.New("version or calls missing")
	}
	if version != Version {
		return nil, fmt.Errorf("version %d, want %d", version, Version)
	}
	for id, ps := range c {
		if len(ps) == 0 {
			delete(c, id)
		}
	}
	return c, nil
}
