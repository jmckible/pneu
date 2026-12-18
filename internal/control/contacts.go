package control

// Contacts' two commands (docs/contacts.md C2), push's twins: the CLI
// writes contacts.json and hands each generation over with
// contacts-reload; contacts-state reports an account's health (C9).
// Their arguments are validated to shape before any handler runs; a
// client's daemon refuses both.

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/strictjson"
)

const (
	// ContactsReload, as "contacts-reload <generation> <hash>", asks the
	// daemon to apply that generation of contacts.json (ReloadContacts).
	ContactsReload Command = "contacts-reload"
	// ContactsStateCmd, as "contacts-state <account>", asks for one
	// account's contacts health (AskContactsState).
	ContactsStateCmd Command = "contacts-state"
)

// The contacts health states (C9), a closed enum: off for an account
// contacts.json doesn't have on, starting until a pass has finished since
// start or since on.
const (
	ContactsOff         = "off"
	ContactsStarting    = "starting"
	ContactsOK          = "ok"
	ContactsConsent     = "consent"
	ContactsIdentity    = "identity"
	ContactsAPIDisabled = "api-disabled"
	ContactsTooMany     = "too-many"
	ContactsFull        = "full"
	ContactsFailing     = "failing"
)

// ContactsStates are every state, the only values ContactsState.State
// may take.
var ContactsStates = []string{ContactsOff, ContactsStarting, ContactsOK, ContactsConsent, ContactsIdentity,
	ContactsAPIDisabled, ContactsTooMany, ContactsFull, ContactsFailing}

// ContactsState is the contacts-state reply: which daemon process
// answered, the contacts.json generation it has applied (0: none), and
// the account's health.
type ContactsState struct {
	Instance   string // the daemon's Instance(); the server fills it in
	Generation uint64
	State      string // one of ContactsStates
}

// Validate checks every field against its shape.
func (c ContactsState) Validate() error {
	switch {
	case !instanceHex.MatchString(c.Instance):
		return errors.New("instance isn't 16 hex digits")
	case c.Generation > maxPushGen:
		return errors.New("generation out of bounds")
	case !slices.Contains(ContactsStates, c.State):
		return fmt.Errorf("unknown contacts state %q", c.State)
	}
	return nil
}

type contactsStateWire struct {
	Instance   string `json:"instance"`
	Generation uint64 `json:"generation"`
	State      string `json:"state"`
}

func contactsStateReply(c ContactsState) string {
	if c.Instance == "" {
		c.Instance = instance
	}
	if err := c.Validate(); err != nil {
		return "error contacts-state: " + oneLine(err.Error())
	}
	b, err := json.Marshal(contactsStateWire(c))
	if err != nil {
		return "error " + oneLine(err.Error())
	}
	return string(b)
}

// ParseContactsState reads a contacts-state reply by token: exactly its
// three keys, once each, nothing after, every field within its shape.
func ParseContactsState(b []byte) (ContactsState, error) {
	var c ContactsState
	seen := map[string]bool{}
	err := strictjson.Whole(b, func(dec *json.Decoder, key string) error {
		seen[key] = true
		var err error
		switch key {
		case "instance":
			c.Instance, err = strictjson.String(dec, 16)
		case "generation":
			c.Generation, err = strictjson.Uint(dec, maxPushGen)
		case "state":
			c.State, err = strictjson.String(dec, 16)
		default:
			return strictjson.ErrUnknown
		}
		return err
	})
	if err != nil {
		return ContactsState{}, err
	}
	if !seen["instance"] || !seen["generation"] || !seen["state"] {
		return ContactsState{}, errors.New("missing fields")
	}
	if err := c.Validate(); err != nil {
		return ContactsState{}, err
	}
	return c, nil
}

// The replies' fixed text.
const (
	contactsOff   = "contacts off"
	badContactsRL = "error bad contacts-reload"
	badContactsSt = "error bad contacts-state"
)

var (
	// ErrContactsOff: the daemon runs no contacts (a client's daemon, or a
	// server's without push's state directory).
	ErrContactsOff = errors.New("control: the running pneu runs no contacts")
	// ErrContactsUnknown: the daemon refused the command as unknown: it's
	// older than contacts.
	ErrContactsUnknown = errors.New("the running pneu doesn't know contacts; update it")
)

// answerContacts answers contacts-reload and contacts-state; handled
// false for any other command.
func (s *Server) answerContacts(cmd Command) (reply string, handled bool) {
	if args, ok := strings.CutPrefix(string(cmd), string(ContactsReload)+" "); ok {
		gen, hash, ok := parseContactsReload(args)
		return s.answerReload(ContactsReload, gen, hash, ok, badContactsRL, contactsOff, s.h.ContactsReload), true
	}
	if account, ok := strings.CutPrefix(string(cmd), string(ContactsStateCmd)+" "); ok {
		switch {
		case !config.ValidName(account):
			return badContactsSt, true
		case s.h.Client || s.h.ContactsState == nil:
			return "error " + contactsOff, true
		}
		return contactsStateReply(s.h.ContactsState(account)), true
	}
	return "", false
}

// parseContactsReload is parseReload and generation 0, exactly "0": a
// missing contacts.json, which --off still hands over so the daemon reads
// the file again (C2).
func parseContactsReload(args string) (uint64, string, bool) {
	if hash, ok := strings.CutPrefix(args, "0 "); ok {
		return 0, hash, ValidHash(hash)
	}
	return parseReload(args)
}

// ReloadContacts asks the daemon at path to apply generation gen (hash
// hash) of contacts.json, and waits up to ReloadTimeout for its answer,
// as ReloadPush does for state.json. Generation 0 names a missing file
// (its hash the hash of no bytes). ErrContactsOff when the daemon runs
// no contacts; ErrContactsUnknown when it's older than contacts.
func ReloadContacts(path string, gen uint64, hash string) (Reload, error) {
	return reloadGen(path, ContactsReload, gen, hash, uidSelf(), contactsOff, ErrContactsOff, ErrContactsUnknown)
}

// AskContactsState asks the daemon at path for account's contacts
// health, parsed strictly. ErrNotRunning when nothing answers;
// ErrContactsOff when the daemon runs no contacts; ErrContactsUnknown
// when it's older than contacts.
func AskContactsState(path, account string) (ContactsState, error) {
	return askContactsState(path, account, uidSelf())
}

func askContactsState(path, account string, uid int) (ContactsState, error) {
	if !config.ValidName(account) {
		return ContactsState{}, errors.New("control: bad account name")
	}
	reply, err := exchange(path, string(ContactsStateCmd)+" "+account, Timeout, uid)
	if err != nil {
		return ContactsState{}, err
	}
	switch reply {
	case "error " + contactsOff:
		return ContactsState{}, ErrContactsOff
	case unknownCommand:
		return ContactsState{}, ErrContactsUnknown
	}
	if msg, ok := strings.CutPrefix(reply, "error "); ok {
		return ContactsState{}, fmt.Errorf("control: contacts-state: %s", msg)
	}
	c, err := ParseContactsState([]byte(reply))
	if err != nil {
		return ContactsState{}, fmt.Errorf("control: contacts-state: %w", err)
	}
	return c, nil
}
