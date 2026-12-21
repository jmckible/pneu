package control

// Push sync's two commands (docs/push.md D4). The CLI writes state.json
// and hands each generation over with push-reload; it watches a pushed
// account come up with push-state. Both have fixed shapes, their
// arguments validated before any handler runs; the handlers are the
// daemon's push manager's.

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/jsonopt"
)

const (
	// PushReload, as "push-reload <generation> <hash>", asks the daemon to
	// apply that generation of push's state.json (ReloadPush).
	PushReload Command = "push-reload"
	// PushStateCmd, as "push-state <account>", asks for the push health of
	// one account (AskPushState).
	PushStateCmd Command = "push-state"
)

// Reload is how the daemon answered a push-reload.
type Reload int

const (
	// ReloadApplied: the daemon read state.json, found that generation
	// with that hash, and applied it: workers that had to go are
	// cancelled and joined, new ones started. Reply "ok <gen>".
	ReloadApplied Reload = iota + 1
	// ReloadStale: the daemon has applied a newer generation. Reply
	// "stale".
	ReloadStale
	// ReloadMismatch: state.json isn't that generation with that hash (a
	// later commit, or damage); the CLI re-reads and retries. Reply
	// "mismatch".
	ReloadMismatch
)

func (r Reload) String() string {
	switch r {
	case ReloadApplied:
		return "applied"
	case ReloadStale:
		return "stale"
	case ReloadMismatch:
		return "mismatch"
	}
	return "unknown"
}

// The push health states (D5), and "off" for an account the daemon runs
// no worker for.
const (
	PushOff        = "off"
	PushStarting   = "starting"
	PushDelivering = "delivering"
	PushListening  = "listening"
	PushQuiet      = "quiet"
	PushFailing    = "failing"
	PushReauth     = "reauth"
)

// PushStates are every state, the only values PushState.State may take.
var PushStates = []string{PushOff, PushStarting, PushDelivering, PushListening, PushQuiet, PushFailing, PushReauth}

// The closed reasons (D5): the reauth ones only with PushReauth, the
// rest only with PushFailing.
const (
	ReasonOwnerReauth   = "owner-reauth"
	ReasonMailboxReauth = "mailbox-reauth"
	ReasonAPIDisabled   = "api-disabled"
	ReasonPermission    = "permission"
	ReasonOrgPolicy     = "org-policy"
	ReasonNetwork       = "network"
	ReasonWatchExpired  = "watch-expired"
	ReasonUnknown       = "unknown"
)

// ReauthReasons and FailingReasons are the reasons each state takes.
var (
	ReauthReasons  = []string{ReasonOwnerReauth, ReasonMailboxReauth}
	FailingReasons = []string{ReasonAPIDisabled, ReasonPermission, ReasonOrgPolicy, ReasonNetwork, ReasonWatchExpired, ReasonUnknown}
)

// PushState is the push-state reply: which daemon process answered, the
// state.json generation it has applied (0: none yet), and the account's
// health.
type PushState struct {
	Instance     string // the daemon's Instance(): a restart changes it
	Generation   uint64
	State        string    // one of PushStates
	Reason       string    // with PushReauth or PushFailing only
	LastDelivery time.Time // the last message on the account's subscription; zero: none
}

// Validate checks every field against its shape.
func (p PushState) Validate() error {
	switch {
	case !instanceHex.MatchString(p.Instance):
		return errors.New("instance isn't 16 hex digits")
	case p.Generation > maxPushGen:
		return errors.New("generation out of bounds")
	case !slices.Contains(PushStates, p.State):
		return fmt.Errorf("unknown push state %q", p.State)
	case p.State == PushReauth && !slices.Contains(ReauthReasons, p.Reason),
		p.State == PushFailing && !slices.Contains(FailingReasons, p.Reason):
		return fmt.Errorf("state %s with reason %q", p.State, p.Reason)
	case p.State != PushReauth && p.State != PushFailing && p.Reason != "":
		return fmt.Errorf("state %s takes no reason", p.State)
	case !p.LastDelivery.IsZero() && !validDelivery(p.LastDelivery):
		return errors.New("lastDelivery out of bounds")
	}
	return nil
}

// maxPushGen bounds a generation on this wire: state.json's own bound.
const maxPushGen = 1 << 53

const deliveryLayout = time.RFC3339

func validDelivery(t time.Time) bool {
	t = t.UTC()
	return t.Year() >= 2020 && t.Year() <= 9999
}

// pushStateWire is the reply's encoding.
type pushStateWire struct {
	Instance     string `json:"instance"`
	Generation   uint64 `json:"generation"`
	State        string `json:"state"`
	Reason       string `json:"reason,omitempty"`
	LastDelivery string `json:"lastDelivery,omitempty"`
}

func pushStateReply(p PushState) string {
	if p.Instance == "" {
		p.Instance = instance
	}
	if err := p.Validate(); err != nil {
		return "error push-state: " + oneLine(err.Error())
	}
	w := pushStateWire{Instance: p.Instance, Generation: p.Generation, State: p.State, Reason: p.Reason}
	if !p.LastDelivery.IsZero() {
		w.LastDelivery = p.LastDelivery.UTC().Truncate(time.Second).Format(deliveryLayout)
	}
	b, err := json.Marshal(w)
	if err != nil {
		return "error " + oneLine(err.Error())
	}
	return string(b)
}

// errReply is a state reply that doesn't decode, in fixed words: the
// decoder's own quote what it read.
var errReply = errors.New("not a reply as pneu writes it")

// ParsePushState reads a push-state reply: the known keys once each,
// instance, generation and state required, nothing after, every field
// within its shape.
func ParsePushState(b []byte) (PushState, error) {
	var w struct {
		Instance     *string `json:"instance"`
		Generation   *uint64 `json:"generation"`
		State        *string `json:"state"`
		Reason       *string `json:"reason"`
		LastDelivery *string `json:"lastDelivery"`
	}
	if jsonv2.Unmarshal(b, &w, jsonopt.Strict) != nil {
		return PushState{}, errReply
	}
	if w.Instance == nil || w.Generation == nil || w.State == nil {
		return PushState{}, errors.New("missing fields")
	}
	if len(*w.Instance) > 16 || len(*w.State) > 16 {
		return PushState{}, errors.New("a field over its bound")
	}
	p := PushState{Instance: *w.Instance, Generation: *w.Generation, State: *w.State}
	if r := w.Reason; r != nil {
		if *r == "" || len(*r) > 32 {
			return PushState{}, errors.New("reason empty or over its bound")
		}
		p.Reason = *r
	}
	if s := w.LastDelivery; s != nil {
		t, err := time.Parse(deliveryLayout, *s)
		if err != nil || len(*s) > 32 || t.UTC().Format(deliveryLayout) != *s || !validDelivery(t) {
			return PushState{}, errors.New("lastDelivery: not a UTC RFC 3339 time in bounds")
		}
		p.LastDelivery = t
	}
	if err := p.Validate(); err != nil {
		return PushState{}, err
	}
	return p, nil
}

// The replies' fixed text.
const (
	pushOff   = "push off"
	stale     = "stale"
	mismatch  = "mismatch"
	badPushRL = "error bad push-reload"
	badPushSt = "error bad push-state"
)

// ErrPushOff: the daemon runs no push manager (a client's daemon, or one
// started without push state).
var ErrPushOff = errors.New("control: the running pneu runs no push sync")

// answerPush answers push-reload and push-state; handled false for any
// other command.
func (s *Server) answerPush(cmd Command) (reply string, handled bool) {
	if args, ok := strings.CutPrefix(string(cmd), string(PushReload)+" "); ok {
		gen, hash, ok := parseReload(args)
		return s.answerReload(PushReload, gen, hash, ok, badPushRL, pushOff, s.h.PushReload), true
	}
	if account, ok := strings.CutPrefix(string(cmd), string(PushStateCmd)+" "); ok {
		switch {
		case !config.ValidName(account):
			return badPushSt, true
		case s.h.Client || s.h.PushState == nil:
			return "error " + pushOff, true
		}
		return pushStateReply(s.h.PushState(account)), true
	}
	return "", false
}

// answerReload is a generation reload's answer, push's or contacts': the
// arguments, as parsed, held to shape before the handler (bad
// otherwise), refused as off by a client's daemon or one without the
// handler.
func (s *Server) answerReload(cmd Command, gen uint64, hash string, ok bool, bad, off string, h func(gen uint64, hash string) (Reload, error)) string {
	switch {
	case !ok || gen > maxPushGen:
		return bad
	case s.h.Client || h == nil:
		return "error " + off
	}
	r, err := h(gen, hash)
	if err != nil {
		return "error " + oneLine(err.Error())
	}
	switch r {
	case ReloadApplied:
		return "ok " + strconv.FormatUint(gen, 10)
	case ReloadStale:
		return stale
	case ReloadMismatch:
		return mismatch
	}
	return "error " + string(cmd) + ": no outcome"
}

// ReloadPush asks the daemon at path to apply generation gen (hash hash)
// of push's state.json and waits up to ReloadTimeout for its answer:
// ReloadApplied only on "ok <gen>" naming this generation. ErrNotRunning
// when nothing answers on the socket, which is not proof there's no
// daemon: the CLI decides that only by taking daemon.lock. ErrPushOff when
// the daemon runs no push. Any other error leaves the outcome unknown:
// pending, never done.
func ReloadPush(path string, gen uint64, hash string) (Reload, error) {
	return reloadPush(path, gen, hash, uidSelf())
}

func reloadPush(path string, gen uint64, hash string, uid int) (Reload, error) {
	return reloadGen(path, PushReload, gen, hash, uid, pushOff, ErrPushOff, nil)
}

// reloadGen sends "<cmd> <gen> <hash>" and reads the ack, push-reload's
// or contacts-reload's: ReloadApplied only on "ok <gen>" naming this
// generation; offErr for the daemon's "error <off>"; unknown, when not
// nil, for a daemon that doesn't know cmd (older than it). Generation 0
// is contacts-reload's alone (a missing contacts.json).
func reloadGen(path string, cmd Command, gen uint64, hash string, uid int, off string, offErr, unknown error) (Reload, error) {
	if (gen == 0 && cmd != ContactsReload) || gen > maxPushGen || !ValidHash(hash) {
		return 0, errors.New("control: bad generation or hash")
	}
	reply, err := exchange(path, fmt.Sprintf("%s %d %s", cmd, gen, hash), ReloadTimeout, uid)
	if err != nil {
		return 0, err
	}
	switch reply {
	case "ok " + strconv.FormatUint(gen, 10):
		return ReloadApplied, nil
	case stale:
		return ReloadStale, nil
	case mismatch:
		return ReloadMismatch, nil
	case "error " + off:
		return 0, offErr
	}
	if reply == unknownCommand && unknown != nil {
		return 0, unknown
	}
	if msg, ok := strings.CutPrefix(reply, "error "); ok {
		return 0, fmt.Errorf("control: %s: %s", cmd, msg)
	}
	return 0, fmt.Errorf("control: %s: unrecognized acknowledgment %q", cmd, oneLine(reply))
}

// AskPushState asks the daemon at path for account's push health, parsed
// strictly (ParsePushState). ErrNotRunning when nothing answers;
// ErrPushOff when the daemon runs no push.
func AskPushState(path, account string) (PushState, error) {
	return askPushState(path, account, uidSelf())
}

func askPushState(path, account string, uid int) (PushState, error) {
	if !config.ValidName(account) {
		return PushState{}, errors.New("control: bad account name")
	}
	reply, err := exchange(path, string(PushStateCmd)+" "+account, Timeout, uid)
	if err != nil {
		return PushState{}, err
	}
	if reply == "error "+pushOff {
		return PushState{}, ErrPushOff
	}
	if msg, ok := strings.CutPrefix(reply, "error "); ok {
		return PushState{}, fmt.Errorf("control: push-state: %s", msg)
	}
	p, err := ParsePushState([]byte(reply))
	if err != nil {
		return PushState{}, fmt.Errorf("control: push-state: %w", err)
	}
	return p, nil
}

// exchange sends one line and returns the reply line as sent (an "error
// …" reply included), within timeout, refusing a socket another uid
// answers. A missing or refusing socket is ErrNotRunning.
func exchange(path, line string, timeout time.Duration, uid int) (string, error) {
	reply, err := sendLine(path, line, timeout, uid)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return "", fmt.Errorf("%w (%v)", ErrNotRunning, err)
	}
	return reply, err
}
