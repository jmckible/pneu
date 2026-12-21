package state

// contacts.json (docs/contacts.md C2): each account's contacts grant, in
// push's directory and held to state.json's rules exactly, but a file of
// its own: state.json's parser refuses a key it doesn't know, so a
// contacts key there would stop an older pneu from loading push at all.

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"time"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/jsonopt"
)

// ContactsFile is contacts.json's name in the push directory.
const ContactsFile = "contacts.json"

// MaxContactsFile caps contacts.json, as MaxState caps state.json.
const MaxContactsFile = 64 << 10

// Contact is one account's contacts grant: its state (only On exists:
// turning contacts off removes the entry), the configured address its
// consent named, the ID token's sub its refreshes are held to, the
// refresh token, and when it was granted.
type Contact struct {
	State   AccountState
	Address string
	Sub     string
	Refresh string
	Granted time.Time
}

func (c Contact) String() string   { return "state.Contact{" + string(c.State) + " " + c.Address + "}" }
func (c Contact) GoString() string { return c.String() }

// Contacts is contacts.json's content. Client is the push client the
// grants were made with: state.json's, or the file is refused whole.
type Contacts struct {
	Generation uint64 // 0: no file, so no accounts
	Client     string
	Accounts   map[string]Contact
}

// ContactsSnapshot is one generation of contacts.json as read, and the
// hash of its bytes (contacts-reload names it).
type ContactsSnapshot struct {
	Contacts
	Hash string
}

// Validate checks every field against its rule.
func (c Contacts) Validate() error {
	switch {
	case !google.ValidClientID(c.Client):
		return errors.New("bad client id")
	case len(c.Accounts) > MaxAccounts:
		return fmt.Errorf("more than %d accounts", MaxAccounts)
	}
	for name, a := range c.Accounts {
		switch {
		case !config.ValidName(name):
			return errors.New("bad account name")
		case a.State != On:
			return fmt.Errorf("account %s: bad state", name)
		case !google.ValidAddress(a.Address):
			return fmt.Errorf("account %s: bad address", name)
		case !google.ValidSub(a.Sub):
			return fmt.Errorf("account %s: bad sub", name)
		case !google.ValidRefresh(a.Refresh):
			return fmt.Errorf("account %s: bad refresh token", name)
		case !validTime(a.Granted):
			return fmt.Errorf("account %s: bad granted time", name)
		}
	}
	return nil
}

// CheckContacts is the rule between the two files: contacts.json's
// grants are the push client's, the one state.json records. A file
// naming another client is refused whole. No file (generation 0) passes.
func CheckContacts(c Contacts, f File) error {
	if c.Generation != 0 && c.Client != f.Client {
		return errors.New("push: contacts.json names another push client than state.json's; its grants can't be used")
	}
	return nil
}

// ParseContacts reads contacts.json's bytes: exactly the known keys, each
// once, no null, nothing after, every field bounded and valid. Its error
// may quote the file, so it is never shown (Parse's rule).
func ParseContacts(b []byte) (Contacts, error) {
	var w struct {
		Version    *uint64        `json:"version"`
		Generation *uint64        `json:"generation"`
		Client     *string        `json:"client"`
		Accounts   jsontext.Value `json:"accounts"`
	}
	type contactIn struct {
		State   *string `json:"state"`
		Address *string `json:"address"`
		Sub     *string `json:"sub"`
		Refresh *string `json:"refresh"`
		Granted *string `json:"granted"`
	}
	if err := jsonv2.Unmarshal(b, &w, jsonopt.Strict); err != nil {
		return Contacts{}, err
	}
	if over(w.Version, 1000) || over(w.Generation, maxGen) || long(w.Client, 256) {
		return Contacts{}, errors.New("a field over its bound")
	}
	var accounts map[string]contactIn
	if w.Accounts != nil {
		var err error
		if accounts, err = capped[contactIn](w.Accounts); err != nil {
			return Contacts{}, err
		}
	}
	c := Contacts{Accounts: map[string]Contact{}}
	for name, a := range accounts {
		if !config.ValidName(name) {
			return Contacts{}, errors.New("bad account name")
		}
		if err := fields(google.MaxRefresh, a.State, a.Address, a.Sub, a.Refresh, a.Granted); err != nil {
			return Contacts{}, err
		}
		granted, err := parseTime(*a.Granted)
		if err != nil {
			return Contacts{}, err
		}
		c.Accounts[name] = Contact{AccountState(*a.State), *a.Address, *a.Sub, *a.Refresh, granted}
	}
	for _, k := range []struct {
		name string
		ok   bool
	}{
		{"version", w.Version != nil}, {"generation", w.Generation != nil},
		{"client", w.Client != nil}, {"accounts", w.Accounts != nil},
	} {
		if !k.ok {
			return Contacts{}, fmt.Errorf("%w: %q", errMissing, k.name)
		}
	}
	if *w.Version != Version {
		return Contacts{}, fmt.Errorf("%w: %d, want %d", errVersion, *w.Version, Version)
	}
	c.Generation, c.Client = *w.Generation, *w.Client
	if c.Generation == 0 {
		return Contacts{}, fmt.Errorf("%w: generation 0", errInvalid)
	}
	if err := c.Validate(); err != nil {
		return Contacts{}, fmt.Errorf("%w: %w", errInvalid, err)
	}
	return c, nil
}

// contactsWire is contacts.json's encoding: fixed key order, times as
// formatTime.
type contactsWire struct {
	Version    int                    `json:"version"`
	Generation uint64                 `json:"generation"`
	Client     string                 `json:"client"`
	Accounts   map[string]contactWire `json:"accounts"`
}

type contactWire struct {
	State   string `json:"state"`
	Address string `json:"address"`
	Sub     string `json:"sub"`
	Refresh string `json:"refresh"`
	Granted string `json:"granted"`
}

func encodeContacts(c Contacts) ([]byte, error) {
	w := contactsWire{Version: Version, Generation: c.Generation, Client: c.Client, Accounts: map[string]contactWire{}}
	for n, a := range c.Accounts {
		w.Accounts[n] = contactWire{string(a.State), a.Address, a.Sub, a.Refresh, formatTime(a.Granted)}
	}
	b, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func (c Contacts) clone() Contacts {
	c.Accounts = maps.Clone(c.Accounts)
	if c.Accounts == nil {
		c.Accounts = map[string]Contact{}
	}
	return c
}

// NoContactsHash is a missing contacts.json's hash, the hash of no
// bytes: generation 0 with it is what contacts-reload names to have the
// daemon read a missing file again (C2's --off).
var NoContactsHash = Hash(nil)

// LoadContacts reads contacts.json's current generation without a lock
// (the daemon's read). No file, or no push directory, is generation 0
// with no accounts and NoContactsHash: contacts is off everywhere. It
// doesn't check the client against state.json's; CheckContacts does.
func (s Store) LoadContacts() (ContactsSnapshot, error) {
	none := ContactsSnapshot{Contacts: Contacts{Accounts: map[string]Contact{}}, Hash: NoContactsHash}
	if err := checkDir(s.Dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return none, nil
		}
		return ContactsSnapshot{}, err
	}
	b, err := readPrivate(s.path(ContactsFile), MaxContactsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return none, nil
	}
	if err != nil {
		return ContactsSnapshot{}, err
	}
	c, err := ParseContacts(b)
	if err != nil {
		return ContactsSnapshot{}, damaged(s.path(ContactsFile), err)
	}
	return ContactsSnapshot{Contacts: c, Hash: Hash(b)}, nil
}

// CurrentContacts is contacts.json's generation on disk, read under the
// lock.
func (l *Locked) CurrentContacts() (ContactsSnapshot, error) { return l.s.LoadContacts() }

// UpdateContacts is contacts.json's one write, as Update is state.json's:
// it reads the current generation, lets modify change a copy, checks the
// result, and writes it as the next generation with client as its
// client. A file naming another client with grants still in it is
// refused: they were made with a client push no longer has. One naming
// another client with none is only rewritten (push init --replace ran
// after every account's contacts went off). modify returning an error
// writes nothing.
func (l *Locked) UpdateContacts(client string, modify func(c *Contacts) error) (ContactsSnapshot, error) {
	cur, err := l.s.LoadContacts()
	if err != nil {
		return ContactsSnapshot{}, err
	}
	if cur.Generation != 0 && cur.Client != client && len(cur.Accounts) > 0 {
		return ContactsSnapshot{}, fmt.Errorf("push: %s holds grants made with another push client than state.json's; remove it, run pneu account contacts <name> --off, and turn contacts on again", l.s.path(ContactsFile))
	}
	next := cur.Contacts.clone()
	next.Client = client
	if err := modify(&next); err != nil {
		return ContactsSnapshot{}, err
	}
	next.Client = client
	next.Generation = cur.Generation + 1
	if next.Generation >= maxGen {
		return ContactsSnapshot{}, errors.New("push: contacts generation exhausted")
	}
	if err := next.Validate(); err != nil {
		return ContactsSnapshot{}, fmt.Errorf("push: contacts: %w", err)
	}
	b, err := encodeContacts(next)
	if err != nil {
		return ContactsSnapshot{}, err
	}
	if len(b) > MaxContactsFile {
		return ContactsSnapshot{}, fmt.Errorf("push: contacts over %d bytes", MaxContactsFile)
	}
	if err := writeAtomic(l.s.path(ContactsFile), b); err != nil {
		return ContactsSnapshot{}, fmt.Errorf("push: %w", err)
	}
	return ContactsSnapshot{Contacts: next.clone(), Hash: Hash(b)}, nil
}
