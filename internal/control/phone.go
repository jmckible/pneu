package control

// The phone's commands (docs/phone.md, "Pairing" and "Revocation"). The
// CLI writes phones.json and hands each generation over with
// phones-reload; pairing ends with phone-confirm, the number the phone
// shows typed at the server's terminal; phone-state says whether the
// listener is up and why not; phone-reset arms Clear-Site-Data for one
// phone. Their arguments are validated to exactly their shapes before any
// handler runs; a client's daemon refuses them all.

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// PhonesReload, as "phones-reload <generation> <hash>", asks the daemon
	// to make that generation of phones.json live (ReloadPhones).
	PhonesReload Command = "phones-reload"
	// PhoneConfirm, as "phone-confirm <name> <number>", is the number the
	// phone being paired shows (ConfirmPhone).
	PhoneConfirm Command = "phone-confirm"
	// PhoneStateCmd answers the phone listener's state (AskPhoneState).
	PhoneStateCmd Command = "phone-state"
	// PhoneReset, as "phone-reset <name>", arms Clear-Site-Data for that
	// phone's next navigation (ResetPhone).
	PhoneReset Command = "phone-reset"
	// PhoneNotifyPending, as "phone-notify-pending <name>", says what a
	// number would confirm (PendingNotify; docs/phone.md, "Accepting a
	// subscription").
	PhoneNotifyPending Command = "phone-notify-pending"
	// PhoneNotifyConfirm, as "phone-notify-confirm <name> <version>
	// <number>", is the number a pending subscription's notification
	// showed, for the version phone-notify-pending described
	// (ConfirmNotify; docs/phone.md, "As built: step 5a").
	PhoneNotifyConfirm Command = "phone-notify-confirm"
	// PhoneNotifyTest, as "phone-notify-test <name>", sends the phone's
	// active subscription one fixed-text notification (TestNotify).
	PhoneNotifyTest Command = "phone-notify-test"
)

// NotifyTimeout bounds phone-notify-test at both ends: one push and its
// retry with a fresh token, each within webpush's own timeout.
const NotifyTimeout = 15 * time.Second

// The phone listener's states: listening, or the closed reason it isn't
// (docs/phone.md, "The certificate").
const (
	PhoneListening     = "listening"
	PhoneStarting      = "starting"       // the certificate is being asked for
	PhoneTailscaleDown = "tailscale-down" // tailscaled isn't Running, or didn't answer
	PhoneNoCertName    = "no-cert-name"
	PhoneNoConsent     = "no-consent"
	PhoneCertDenied    = "cert-denied"
	PhoneCertFailed    = "cert-failed"
	PhoneCertInvalid   = "cert-invalid"
	PhoneCertExpired   = "cert-expired"
	PhoneBindFailed    = "bind-failed" // ready, but no address could be bound
)

// PhoneStates are every state, the only words phone-state answers.
var PhoneStates = []string{PhoneListening, PhoneStarting, PhoneTailscaleDown, PhoneNoCertName, PhoneNoConsent,
	PhoneCertDenied, PhoneCertFailed, PhoneCertInvalid, PhoneCertExpired, PhoneBindFailed}

// PhoneTries is how many wrong numbers end a pairing.
const PhoneTries = 3

// phoneNameRE is a phone's name: a lowercase DNS label of at most 32, as
// a peer's. It appears in logs, the list and this socket's lines.
var phoneNameRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$`)

// ValidPhoneName is the one rule for a phone's name.
func ValidPhoneName(name string) bool { return phoneNameRE.MatchString(name) }

// ValidPhoneNumber reports whether n is a pairing number: six ASCII digits.
func ValidPhoneNumber(n string) bool {
	if len(n) != 6 {
		return false
	}
	for i := 0; i < len(n); i++ {
		if n[i] < '0' || n[i] > '9' {
			return false
		}
	}
	return true
}

// Confirmed is the daemon's answer to a phone-confirm: the SHA-256 (hex)
// of the session token the phone will hold, or, for a wrong number, how
// many tries are left (0: the pairing has ended).
// NotifyPending is phone-notify-pending's answer: the pending
// subscription's version (0: no number is waiting), when a number was
// last confirmed in the phone's pairing (zero: never), and whether that
// subscription is still the active one.
type NotifyPending struct {
	Version   uint64
	Confirmed time.Time
	Active    bool
}

// maxNotifyVersion bounds a version on the socket (the daemon's are far
// below it).
const maxNotifyVersion = 1 << 53

// parseNotifyVersion reads a version as written: decimal, 1 up to
// maxNotifyVersion, no leading zero.
func parseNotifyVersion(s string) (uint64, bool) {
	v, err := strconv.ParseUint(s, 10, 64)
	return v, err == nil && v >= 1 && v <= maxNotifyVersion && strconv.FormatUint(v, 10) == s
}

// encodePending is p as the daemon writes it: "none", or "pending
// <version> <confirmed unix seconds, 0 for never> <active 0|1>".
func encodePending(p NotifyPending) (string, bool) {
	if p.Version == 0 {
		return "none", true
	}
	at := int64(0)
	if !p.Confirmed.IsZero() {
		at = p.Confirmed.Unix()
	}
	active := "0"
	if p.Active {
		active = "1"
	}
	line := fmt.Sprintf("pending %d %d %s", p.Version, at, active)
	_, err := parsePending(line)
	return line, err == nil
}

// parsePending reads encodePending's line strictly: a confirmation time
// from 2020 to 5000, active only with one.
func parsePending(line string) (NotifyPending, error) {
	if line == "none" {
		return NotifyPending{}, nil
	}
	f := strings.Split(line, " ")
	if len(f) != 4 || f[0] != "pending" {
		return NotifyPending{}, ErrProtocol
	}
	v, ok := parseNotifyVersion(f[1])
	at, err := strconv.ParseInt(f[2], 10, 64)
	switch {
	case !ok || err != nil || strconv.FormatInt(at, 10) != f[2] || (f[3] != "0" && f[3] != "1"):
		return NotifyPending{}, ErrProtocol
	case at != 0 && (at < 1577836800 || at > 95617584000):
		return NotifyPending{}, ErrProtocol
	case at == 0 && f[3] == "1":
		return NotifyPending{}, ErrProtocol
	}
	p := NotifyPending{Version: v, Active: f[3] == "1"}
	if at != 0 {
		p.Confirmed = time.Unix(at, 0)
	}
	return p, nil
}

type Confirmed struct {
	Session string
	Left    int
	// Instance is the confirming daemon's (Info.Instance): the process
	// that holds the session's token, which pneu phone add's last step
	// must find still answering (review U5).
	Instance string
}

// ErrWrongNumber: the number isn't the one the phone shows.
var ErrWrongNumber = errors.New("control: that isn't the number the phone shows")

// ErrOutcomeUnknown: the number was sent and no answer says what became
// of it: the daemon began to stop first (on the socket, "unknown"), or
// the reply was lost or late (a slow fsync can promote after the
// deadline). The number may or may not have been taken.
var ErrOutcomeUnknown = errors.New("control: pneu stopped before it answered")

// The replies' fixed text.
const (
	phonesOff      = "phones off"
	phoneClientMsg = "client mode: phones are paired on the server"
)

// InterruptedError: phones-reload made the generation live, but the
// pairings named can't finish: the daemon no longer holds the token their
// Continue hands over (a wake ended them; docs/phone.md, V2).
type InterruptedError struct{ Names []string }

func (e *InterruptedError) Error() string {
	return "control: the pairing of " + strings.Join(e.Names, ", ") + " was interrupted"
}

// maxInterrupted bounds the names an interrupted reply carries.
const maxInterrupted = 64

// ErrProtocol: the daemon answered a success this binary doesn't read, as
// a daemon of another build would; its words are never shown (V6).
var ErrProtocol = errors.New("control: the running pneu answers in another protocol")

// ErrPhonesOff: the daemon runs no phone listener.
var ErrPhonesOff = errors.New("control: the running pneu has no phone listener")

// phonesOff: the handler says its phone listener failed to start (V5).
func (s *Server) phonesOff() bool { return s.h.PhonesOff != nil && s.h.PhonesOff() }

// validNames: one to maxInterrupted phone names.
func validNames(names []string) bool {
	if len(names) == 0 || len(names) > maxInterrupted {
		return false
	}
	for _, n := range names {
		if !ValidPhoneName(n) {
			return false
		}
	}
	return true
}

// answerPhone answers the phone commands; handled false for any other.
func (s *Server) answerPhone(cmd Command) (reply string, handled bool) {
	line := string(cmd)
	off := func() (string, bool) {
		if s.h.Client {
			return "error " + phoneClientMsg, true
		}
		return "error " + phonesOff, true
	}
	if args, ok := strings.CutPrefix(line, string(PhonesReload)+" "); ok {
		gen, hash, ok := parseReload(args)
		switch {
		case !ok:
			return "error bad phones-reload", true
		case s.h.Client || s.h.PhonesReload == nil || s.phonesOff():
			return off()
		}
		if err := s.h.PhonesReload(gen, hash); err != nil {
			var ie *InterruptedError
			if errors.As(err, &ie) && validNames(ie.Names) {
				return "interrupted " + strings.Join(ie.Names, " "), true
			}
			return "error " + oneLine(err.Error()), true
		}
		return reloadAck(gen, hash), true
	}
	if args, ok := strings.CutPrefix(line, string(PhoneConfirm)+" "); ok {
		name, number, ok := strings.Cut(args, " ")
		switch {
		case !ok || !ValidPhoneName(name) || !ValidPhoneNumber(number):
			return "error bad phone-confirm", true
		case s.h.Client || s.h.PhoneConfirm == nil || s.phonesOff():
			return off()
		}
		c, err := s.h.PhoneConfirm(name, number)
		switch {
		case errors.Is(err, ErrWrongNumber):
			return "wrong " + strconv.Itoa(max(0, min(c.Left, PhoneTries))), true
		case err != nil:
			return "error " + oneLine(err.Error()), true
		case !ValidHash(c.Session):
			return "error phone-confirm: no session", true
		}
		return "ok " + c.Session + " " + instance, true
	}
	if line == string(PhoneStateCmd) {
		if s.h.Client || s.h.PhoneState == nil || s.phonesOff() {
			return off()
		}
		st, domain := s.h.PhoneState()
		switch {
		case !slices.Contains(PhoneStates, st):
			return "error phone-state: no state", true
		case st == PhoneListening && !validDomain(domain):
			return "error phone-state: no name", true
		case st == PhoneListening:
			return "ok " + st + " " + domain, true
		}
		return "ok " + st, true
	}
	if name, ok := strings.CutPrefix(line, string(PhoneNotifyPending)+" "); ok {
		switch {
		case !ValidPhoneName(name):
			return "error bad phone-notify-pending", true
		case s.h.Client || s.h.NotifyPending == nil || s.phonesOff():
			return off()
		}
		p, err := s.h.NotifyPending(name)
		if err != nil {
			return "error " + oneLine(err.Error()), true
		}
		reply, ok := encodePending(p)
		if !ok {
			return "error phone-notify-pending: no description", true
		}
		return reply, true
	}
	if args, ok := strings.CutPrefix(line, string(PhoneNotifyConfirm)+" "); ok {
		f := strings.Split(args, " ")
		var version uint64
		ok := len(f) == 3
		if ok {
			version, ok = parseNotifyVersion(f[1])
		}
		switch {
		case !ok || !ValidPhoneName(f[0]) || !ValidPhoneNumber(f[2]):
			return "error bad phone-notify-confirm", true
		case s.h.Client || s.h.NotifyConfirm == nil || s.phonesOff():
			return off()
		}
		left, err := s.h.NotifyConfirm(f[0], version, f[2])
		switch {
		case errors.Is(err, ErrWrongNumber):
			return "wrong " + strconv.Itoa(max(0, min(left, PhoneTries))), true
		case errors.Is(err, ErrOutcomeUnknown):
			return "unknown", true
		case err != nil:
			return "error " + oneLine(err.Error()), true
		}
		return "ok", true
	}
	if name, ok := strings.CutPrefix(line, string(PhoneNotifyTest)+" "); ok {
		switch {
		case !ValidPhoneName(name):
			return "error bad phone-notify-test", true
		case s.h.Client || s.h.NotifyTest == nil || s.phonesOff():
			return off()
		}
		if err := s.h.NotifyTest(name); err != nil {
			return "error " + oneLine(err.Error()), true
		}
		return "ok", true
	}
	if name, ok := strings.CutPrefix(line, string(PhoneReset)+" "); ok {
		switch {
		case !ValidPhoneName(name):
			return "error bad phone-reset", true
		case s.h.Client || s.h.PhoneReset == nil || s.phonesOff():
			return off()
		}
		err := s.h.PhoneReset(name)
		switch {
		case errors.Is(err, ErrOutcomeUnknown):
			return "unknown", true
		case err != nil:
			return "error " + oneLine(err.Error()), true
		}
		return "ok", true
	}
	return "", false
}

// phoneError turns a reply into the CLI's error: ErrPhonesOff for a daemon
// without a phone listener, the daemon's words otherwise.
func phoneError(cmd Command, reply string) error {
	if reply == "error "+phonesOff {
		return ErrPhonesOff
	}
	if msg, ok := strings.CutPrefix(reply, "error "); ok {
		return fmt.Errorf("control: %s: %s", cmd, msg)
	}
	return fmt.Errorf("control: %s: unrecognized answer %q", cmd, oneLine(reply))
}

// ReloadPhones asks the daemon at path to make generation gen (hash hash)
// of phones.json live, and waits up to ReloadTimeout for the ack naming
// both. ErrNotRunning when nothing answers; ErrPhonesOff when the daemon
// runs no phone listener; any other error leaves the outcome unknown:
// pending, never done.
func ReloadPhones(path string, gen uint64, hash string) error {
	return reloadPhones(path, gen, hash, uidSelf())
}

func reloadPhones(path string, gen uint64, hash string, uid int) error {
	if gen == 0 || !ValidHash(hash) {
		return errors.New("control: bad generation or hash")
	}
	reply, err := exchange(path, fmt.Sprintf("%s %d %s", PhonesReload, gen, hash), ReloadTimeout, uid)
	if err != nil {
		return err
	}
	if reply != reloadAck(gen, hash) {
		if rest, ok := strings.CutPrefix(reply, "interrupted "); ok {
			if names := strings.Split(rest, " "); validNames(names) {
				return &InterruptedError{Names: names}
			}
		}
		if strings.HasPrefix(reply, "error ") {
			return phoneError(PhonesReload, reply)
		}
		return fmt.Errorf("control: phones-reload: acknowledgment %q names another generation", oneLine(reply))
	}
	return nil
}

// ConfirmPhone sends the number the phone shows for name. It returns the
// session's hash on the right number, ErrWrongNumber (with the tries left)
// on a wrong one.
func ConfirmPhone(path, name, number string) (Confirmed, error) {
	return confirmPhone(path, name, number, uidSelf())
}

func confirmPhone(path, name, number string, uid int) (Confirmed, error) {
	if !ValidPhoneName(name) || !ValidPhoneNumber(number) {
		return Confirmed{}, errors.New("control: bad phone name or number")
	}
	reply, err := exchange(path, string(PhoneConfirm)+" "+name+" "+number, Timeout, uid)
	if err != nil {
		return Confirmed{}, err
	}
	if rest, ok := strings.CutPrefix(reply, "ok "); ok {
		h, inst, ok := strings.Cut(rest, " ")
		if ok && ValidHash(h) && instanceHex.MatchString(inst) {
			return Confirmed{Session: h, Instance: inst}, nil
		}
	}
	if n, ok := strings.CutPrefix(reply, "wrong "); ok {
		left, err := strconv.Atoi(n)
		if err == nil && left >= 0 && left <= PhoneTries && strconv.Itoa(left) == n {
			return Confirmed{Left: left}, ErrWrongNumber
		}
	}
	if !strings.HasPrefix(reply, "error ") {
		return Confirmed{}, ErrProtocol // never its words (V6)
	}
	return Confirmed{}, phoneError(PhoneConfirm, reply)
}

// AskPhoneState asks the daemon at path for the phone listener's state,
// one of PhoneStates, and with PhoneListening the name it serves (a
// listener is installed for it; review Q10).
func AskPhoneState(path string) (state, domain string, err error) {
	return askPhoneState(path, uidSelf())
}

func askPhoneState(path string, uid int) (string, string, error) {
	reply, err := exchange(path, string(PhoneStateCmd), Timeout, uid)
	if err != nil {
		return "", "", err
	}
	return parsePhoneState(reply)
}

// parsePhoneState reads a phone-state reply as strictly as the server
// writes it: a state from the set, with a ts.net name exactly when it is
// listening.
func parsePhoneState(reply string) (string, string, error) {
	if rest, ok := strings.CutPrefix(reply, "ok "); ok {
		st, domain, named := strings.Cut(rest, " ")
		switch {
		case st == PhoneListening && named && validDomain(domain):
			return st, domain, nil
		case st != PhoneListening && !named && slices.Contains(PhoneStates, st):
			return st, "", nil
		}
	}
	return "", "", phoneError(PhoneStateCmd, reply)
}

// phoneDomainRE is a ts.net certificate name (tailscale.ValidCertDomain,
// which control can't import).
var phoneDomainRE = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.){2,}ts\.net$`)

func validDomain(d string) bool { return len(d) <= 253 && phoneDomainRE.MatchString(d) }

// ResetPhone advances name's reset count and arms Clear-Site-Data for its
// next navigation. Once the request is sent, a lost or late reply, the
// daemon stopping first, its write of the count reading back after it
// reported an error, or a whole reply that is neither ok nor an error
// line, is ErrOutcomeUnknown: the count may have been written. Only an
// error line is a refusal.
func ResetPhone(path, name string) error {
	return resetPhone(path, name, uidSelf())
}

func resetPhone(path, name string, uid int) error {
	if !ValidPhoneName(name) {
		return errors.New("control: bad phone name")
	}
	reply, err := exchange(path, string(PhoneReset)+" "+name, Timeout, uid)
	if errors.Is(err, errReplyLost) {
		return fmt.Errorf("%w (%v)", ErrOutcomeUnknown, err)
	}
	if err != nil {
		return err
	}
	switch {
	case reply == "ok":
		return nil
	case reply == "unknown":
		return ErrOutcomeUnknown
	case !strings.HasPrefix(reply, "error "):
		return fmt.Errorf("%w (an answer this command doesn't read: %q)", ErrOutcomeUnknown, oneLine(reply))
	}
	return phoneError(PhoneReset, reply)
}

// PendingNotify asks what a number would confirm for name.
func PendingNotify(path, name string) (NotifyPending, error) {
	return pendingNotify(path, name, uidSelf())
}

func pendingNotify(path, name string, uid int) (NotifyPending, error) {
	if !ValidPhoneName(name) {
		return NotifyPending{}, errors.New("control: bad phone name")
	}
	reply, err := exchange(path, string(PhoneNotifyPending)+" "+name, Timeout, uid)
	if err != nil {
		return NotifyPending{}, err
	}
	if strings.HasPrefix(reply, "error ") {
		return NotifyPending{}, phoneError(PhoneNotifyPending, reply)
	}
	return parsePending(reply)
}

// ConfirmNotify sends the number a pending subscription's notification
// showed on name, for the pending version PendingNotify described.
// ErrWrongNumber carries the tries left (0: the pending subscription is
// discarded).
func ConfirmNotify(path, name string, version uint64, number string) (left int, err error) {
	return confirmNotify(path, name, version, number, uidSelf())
}

func confirmNotify(path, name string, version uint64, number string, uid int) (int, error) {
	if !ValidPhoneName(name) || !ValidPhoneNumber(number) || version == 0 || version > maxNotifyVersion {
		return 0, errors.New("control: bad phone name, version or number")
	}
	reply, err := exchange(path, string(PhoneNotifyConfirm)+" "+name+" "+strconv.FormatUint(version, 10)+" "+number, Timeout, uid)
	if errors.Is(err, errReplyLost) {
		return 0, fmt.Errorf("%w (%v)", ErrOutcomeUnknown, err)
	}
	if err != nil {
		return 0, err
	}
	switch reply {
	case "ok":
		return 0, nil
	case "unknown":
		return 0, ErrOutcomeUnknown
	}
	if n, ok := strings.CutPrefix(reply, "wrong "); ok {
		left, err := strconv.Atoi(n)
		if err == nil && left >= 0 && left <= PhoneTries && strconv.Itoa(left) == n {
			return left, ErrWrongNumber
		}
	}
	if !strings.HasPrefix(reply, "error ") {
		return 0, ErrProtocol
	}
	return 0, phoneError(PhoneNotifyConfirm, reply)
}

// SendTestNotification asks the daemon to send name's active subscription one
// fixed-text notification, and waits up to NotifyTimeout for the outcome.
func SendTestNotification(path, name string) error {
	return sendTestNotification(path, name, uidSelf())
}

func sendTestNotification(path, name string, uid int) error {
	if !ValidPhoneName(name) {
		return errors.New("control: bad phone name")
	}
	reply, err := exchange(path, string(PhoneNotifyTest)+" "+name, NotifyTimeout, uid)
	if err != nil {
		return err
	}
	if reply == "ok" {
		return nil
	}
	if !strings.HasPrefix(reply, "error ") {
		return ErrProtocol
	}
	return phoneError(PhoneNotifyTest, reply)
}
