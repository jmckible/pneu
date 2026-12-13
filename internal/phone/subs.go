package phone

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/strictjson"
	"github.com/jmckible/pneu/internal/webpush"
)

// subs.json (docs/phone.md, "Web Push: State"; "As built: step 5a"): per
// phone, its active subscription and at most one pending one, each with
// its version and the fingerprint of the VAPID key it was made under.
// The daemon's own file, written only by it under nmu, with phones.json's
// rules (0600 in the 0700 phone directory, O_NOFOLLOW, parsed by token,
// temp + fsync + rename + fsync dir). The pending one's number is kept
// only as a salted SHA-256; the number itself lives in the send that
// carries it, in memory.

// SubsFile is the subscriptions' file in the phone directory, and
// MaxSubsFile its cap: more than MaxPhones records each holding an active
// and a pending subscription at every field's bound encode to
// (TestSubsFileCap), and a write that would pass it is refused before
// the file is touched.
const (
	SubsFile    = "subs.json"
	MaxSubsFile = 256 << 10
	// subsVersion names the file's format: a change to it is a new
	// version, so no build reads one format as another (version 1 was a
	// development format that never ran against a phone).
	subsVersion = 2
)

// The pending subscription's confirmation send: sending (or retrying),
// sent (the push service accepted it), failed (it never will).
const (
	SentSending = "sending"
	SentSent    = "sent"
	SentFailed  = "failed"
)

// sub is one subscription version.
type sub struct {
	Version   uint64
	Endpoint  string
	P256DH    string
	Auth      string
	Key       string // the VAPID key's fingerprint it was made under
	Made      time.Time
	Broken    bool // an active one the push service refused (400, or 401/403 twice)
	parsed    webpush.Subscription
	parsedErr error
}

// pending is a subscription waiting for its number at the terminal.
type pending struct {
	sub
	Salt    string // 32 hex
	Number  string // SHA-256 hex of salt and the number
	Tries   int
	Expires time.Time
	Sent    string
}

// phoneSubs is one pairing's subscriptions. Session is the record's
// session hash when they were taken: a record paired again (another
// session) has none of the old one's. It lives as long as the pairing,
// with no subscription too (turned off, refused, gone), so its versions
// never repeat and its cooldown and day's count hold.
type phoneSubs struct {
	Name    string
	Session string
	Next    uint64    // the next version to give
	Last    time.Time // when the last pending one was made (PendingGap)
	Day     string    // the UTC day Sends counts (time.DateOnly)
	Sends   int       // pending ones made that day (NotifyDailyCap)
	// Confirmed is when a number was last confirmed in this pairing,
	// zero for never; turning notifications off keeps it.
	Confirmed time.Time
	Active    *sub
	Pending   *pending
}

func (p *phoneSubs) clone() *phoneSubs {
	c := *p
	if p.Active != nil {
		a := *p.Active
		c.Active = &a
	}
	if p.Pending != nil {
		q := *p.Pending
		c.Pending = &q
	}
	return &c
}

// subsMap is every phone's subscriptions, by name.
type subsMap map[string]*phoneSubs

func (m subsMap) clone() subsMap {
	c := subsMap{}
	for k, v := range m {
		c[k] = v.clone()
	}
	return c
}

// same reports whether s is ws.
func (s *sub) same(ws webpush.Subscription) bool {
	p, err := s.subscription()
	return err == nil && p.Equal(ws)
}

// subscription is s as webpush takes it, parsed once.
func (s *sub) subscription() (webpush.Subscription, error) {
	if s.parsed.IsZero() && s.parsedErr == nil {
		s.parsed, s.parsedErr = webpush.ParseSubscription(s.Endpoint, s.P256DH, s.Auth)
	}
	return s.parsed, s.parsedErr
}

type wireSub struct {
	Version  uint64 `json:"version"`
	Endpoint string `json:"endpoint"`
	P256DH   string `json:"p256dh"`
	Auth     string `json:"auth"`
	Key      string `json:"key"`
	Made     string `json:"made"`
	Broken   bool   `json:"broken"`
}

type wirePending struct {
	wireSub
	Salt    string `json:"salt"`
	Number  string `json:"number"`
	Tries   int    `json:"tries"`
	Expires string `json:"expires"`
	Sent    string `json:"sent"`
}

type wirePhoneSubs struct {
	Name      string       `json:"name"`
	Session   string       `json:"session"`
	Next      uint64       `json:"next"`
	Last      string       `json:"last"`
	Day       string       `json:"day"`
	Sends     int          `json:"sends"`
	Confirmed string       `json:"confirmed"`
	Active    *wireSub     `json:"active,omitempty"`
	Pending   *wirePending `json:"pending,omitempty"`
}

type wireSubs struct {
	Version int             `json:"version"`
	Phones  []wirePhoneSubs `json:"phones"`
}

func toWire(s sub) wireSub {
	return wireSub{Version: s.Version, Endpoint: s.Endpoint, P256DH: s.P256DH, Auth: s.Auth, Key: s.Key, Made: formatTime(s.Made), Broken: s.Broken}
}

// encodeSubs is m's bytes, deterministic: phones by name. Bytes past
// MaxSubsFile, which the daemon wouldn't read back, are an error.
func encodeSubs(m subsMap) ([]byte, error) {
	w := wireSubs{Version: subsVersion, Phones: []wirePhoneSubs{}}
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		p := m[n]
		wp := wirePhoneSubs{Name: p.Name, Session: p.Session, Next: p.Next, Last: formatTime(p.Last), Day: p.Day, Sends: p.Sends}
		if !p.Confirmed.IsZero() {
			wp.Confirmed = formatTime(p.Confirmed)
		}
		if p.Active != nil {
			a := toWire(*p.Active)
			wp.Active = &a
		}
		if q := p.Pending; q != nil {
			wp.Pending = &wirePending{wireSub: toWire(q.sub), Salt: q.Salt, Number: q.Number, Tries: q.Tries, Expires: formatTime(q.Expires), Sent: q.Sent}
		}
		w.Phones = append(w.Phones, wp)
	}
	b, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(b)+1 > MaxSubsFile {
		return nil, fmt.Errorf("%d bytes, past the %d the daemon reads", len(b)+1, MaxSubsFile)
	}
	return append(b, '\n'), nil
}

// parseSubs reads subs.json's bytes by token: exactly the known keys,
// each once, no null, nothing after, every field bounded, every
// subscription one webpush.ParseSubscription takes. A file that breaks
// any of it is refused whole, never cleaned.
func parseSubs(b []byte) (subsMap, error) {
	m := subsMap{}
	var version uint64
	seen := map[string]bool{}
	err := strictjson.Whole(b, func(dec *json.Decoder, key string) error {
		seen[key] = true
		switch key {
		case "version":
			var err error
			version, err = strictjson.Uint(dec, 1000)
			return err
		case "phones":
			return strictjson.Array(dec, MaxPhones, func(int) error {
				p, err := parsePhoneSubs(dec)
				if err != nil {
					return err
				}
				if m[p.Name] != nil {
					return fmt.Errorf("phone %s twice", p.Name)
				}
				m[p.Name] = p
				return nil
			})
		}
		return strictjson.ErrUnknown
	})
	if err != nil {
		return nil, err
	}
	if !seen["version"] || !seen["phones"] {
		return nil, errors.New("fields missing")
	}
	if version != subsVersion {
		return nil, fmt.Errorf("version %d, want %d", version, subsVersion)
	}
	return m, nil
}

func parsePhoneSubs(dec *json.Decoder) (*phoneSubs, error) {
	p := &phoneSubs{}
	var last, confirmed string
	var sends uint64
	seen := map[string]bool{}
	err := strictjson.Object(dec, func(key string) error {
		seen[key] = true
		var err error
		switch key {
		case "name":
			p.Name, err = strictjson.String(dec, 64)
		case "session":
			p.Session, err = strictjson.String(dec, 64)
		case "next":
			p.Next, err = strictjson.Uint(dec, maxGen)
		case "last":
			last, err = strictjson.String(dec, 64)
		case "day":
			p.Day, err = strictjson.String(dec, 10)
		case "sends":
			sends, err = strictjson.Uint(dec, NotifyDailyCap)
			p.Sends = int(sends)
		case "confirmed":
			confirmed, err = strictjson.String(dec, 64)
		case "active":
			var s sub
			s, _, err = parseSub(dec, false)
			p.Active = &s
		case "pending":
			var q pending
			q.sub, q.Salt, err = parseSubPending(dec, &q)
			p.Pending = &q
		default:
			return strictjson.ErrUnknown
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"name", "session", "next", "last", "day", "sends", "confirmed"} {
		if !seen[k] {
			return nil, fmt.Errorf("field %q missing", k)
		}
	}
	if !control.ValidPhoneName(p.Name) || !ValidHash(p.Session) {
		return nil, errors.New("bad name or session")
	}
	if p.Last, err = parseTime(last); err != nil {
		return nil, err
	}
	if d, err := time.Parse(time.DateOnly, p.Day); err != nil || d.Format(time.DateOnly) != p.Day || p.Sends == 0 {
		return nil, fmt.Errorf("phone %s: bad day or count", p.Name)
	}
	if p.Next < 2 {
		return nil, fmt.Errorf("phone %s: no version given", p.Name)
	}
	if confirmed != "" {
		if p.Confirmed, err = parseTime(confirmed); err != nil {
			return nil, err
		}
	}
	if p.Active != nil && p.Confirmed.IsZero() {
		return nil, fmt.Errorf("phone %s: an active subscription never confirmed", p.Name)
	}
	for _, v := range []uint64{versionOf(p.Active), versionOfPending(p.Pending)} {
		if v >= p.Next {
			return nil, fmt.Errorf("phone %s: version %d at or past next %d", p.Name, v, p.Next)
		}
	}
	if p.Active != nil && p.Pending != nil && p.Active.Version == p.Pending.Version {
		return nil, fmt.Errorf("phone %s: one version twice", p.Name)
	}
	return p, nil
}

func versionOf(s *sub) uint64 {
	if s == nil {
		return 0
	}
	return s.Version
}

func versionOfPending(q *pending) uint64 {
	if q == nil {
		return 0
	}
	return q.Version
}

// parseSub reads a subscription object; withPending also takes the
// pending one's keys, handed to extra.
func parseSub(dec *json.Decoder, withPending bool, extra ...func(key string) (bool, error)) (sub, bool, error) {
	var s sub
	var made string
	seen := map[string]bool{}
	err := strictjson.Object(dec, func(key string) error {
		seen[key] = true
		var err error
		switch key {
		case "version":
			s.Version, err = strictjson.Uint(dec, maxGen)
		case "endpoint":
			s.Endpoint, err = strictjson.String(dec, 2048)
		case "p256dh":
			s.P256DH, err = strictjson.String(dec, 128)
		case "auth":
			s.Auth, err = strictjson.String(dec, 64)
		case "key":
			s.Key, err = strictjson.String(dec, 64)
		case "made":
			made, err = strictjson.String(dec, 64)
		case "broken":
			s.Broken, err = strictjson.Bool(dec)
		default:
			if withPending && len(extra) == 1 {
				if ok, err := extra[0](key); ok || err != nil {
					return err
				}
			}
			return strictjson.ErrUnknown
		}
		return err
	})
	if err != nil {
		return sub{}, false, err
	}
	for _, k := range []string{"version", "endpoint", "p256dh", "auth", "key", "made", "broken"} {
		if !seen[k] {
			return sub{}, false, fmt.Errorf("field %q missing", k)
		}
	}
	if s.Version == 0 || !ValidHash(s.Key) {
		return sub{}, false, errors.New("bad version or key")
	}
	if s.Made, err = parseTime(made); err != nil {
		return sub{}, false, err
	}
	if _, err := s.subscription(); err != nil {
		return sub{}, false, errors.New("not a subscription webpush takes")
	}
	return s, true, nil
}

// parseSubPending reads a pending subscription into q's extra fields and
// returns its sub.
func parseSubPending(dec *json.Decoder, q *pending) (sub, string, error) {
	var expires string
	seen := map[string]bool{}
	s, _, err := parseSub(dec, true, func(key string) (bool, error) {
		var err error
		switch key {
		case "salt":
			q.Salt, err = strictjson.String(dec, 64)
		case "number":
			q.Number, err = strictjson.String(dec, 64)
		case "tries":
			var n uint64
			n, err = strictjson.Uint(dec, 1000)
			q.Tries = int(n)
		case "expires":
			expires, err = strictjson.String(dec, 64)
		case "sent":
			q.Sent, err = strictjson.String(dec, 16)
		default:
			return false, nil
		}
		seen[key] = true
		return true, err
	})
	if err != nil {
		return sub{}, "", err
	}
	for _, k := range []string{"salt", "number", "tries", "expires", "sent"} {
		if !seen[k] {
			return sub{}, "", fmt.Errorf("field %q missing", k)
		}
	}
	if len(q.Salt) != 32 || !isHex(q.Salt) || !ValidHash(q.Number) || s.Broken || !slices.Contains([]string{SentSending, SentSent, SentFailed}, q.Sent) {
		return sub{}, "", errors.New("bad pending subscription")
	}
	if q.Expires, err = parseTime(expires); err != nil {
		return sub{}, "", err
	}
	return s, q.Salt, nil
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Notification is a phone's notifications as `pneu phone list` shows
// them, read from subs.json without the daemon.
type Notification struct {
	State   string // off | waiting | on | broken (web.Notify*)
	Active  uint64 // the active subscription's version, 0 for none
	Waiting bool   // a pending subscription waits for its number
	Pending uint64 // its version
	Until   time.Time
	// Accepted is when the push service last accepted a mail or account
	// notification for this pairing (the ledgers'); Unread: a ledger
	// didn't read, so that isn't known.
	Accepted time.Time
	Unread   bool
}

// Words is n for the list's column, with the versions pneu phone confirm
// names.
func (n Notification) Words() string {
	if n.State == "" {
		return "off"
	}
	w := n.State
	if n.Active != 0 {
		w += " (version " + strconv.FormatUint(n.Active, 10) + ")"
	}
	if n.Waiting {
		w += ", a number for version " + strconv.FormatUint(n.Pending, 10) + " waiting until " + n.Until.Local().Format("15:04")
	}
	switch {
	case n.Unread:
		w += ", its ledgers don't read"
	case !n.Accepted.IsZero():
		w += ", last accepted " + n.Accepted.Local().Format("Jan 2 15:04")
	}
	return w
}

// Notifications reads subs.json, read-only, for f's paired phones as of
// now: only subscriptions taken under the record's own session count.
// No file is none.
func (s Store) Notifications(f File, now time.Time) (map[string]Notification, error) {
	out := map[string]Notification{}
	b, err := readPrivate(s.path(SubsFile), MaxSubsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	m, err := parseSubs(b)
	if err != nil {
		return out, fmt.Errorf("%s isn't one pneu wrote: %w", SubsFile, err)
	}
	accepted, lerr := s.LastAccepted()
	for _, r := range f.Phones {
		p := m[r.Name]
		if r.State != Paired || p == nil || !equalHex(p.Session, r.Session) {
			continue
		}
		n := Notification{Accepted: accepted[r.Name+"\x00"+p.Session], Unread: lerr != nil}
		switch {
		case p.Active != nil && p.Active.Broken:
			n.State = "broken"
		case p.Active != nil:
			n.State = "on"
		default:
			n.State = "off"
		}
		if p.Active != nil {
			n.Active = p.Active.Version
		}
		if q := p.Pending; q != nil && now.Before(q.Expires) && q.Tries < control.PhoneTries {
			n.Waiting, n.Pending, n.Until = true, q.Version, q.Expires
			if q.Sent == SentFailed {
				n.State = "broken"
			} else if p.Active == nil {
				n.State = "waiting"
			}
		}
		out[r.Name] = n
	}
	return out, nil
}
