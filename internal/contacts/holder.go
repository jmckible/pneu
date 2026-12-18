// Package contacts is the daemon's side of contacts (docs/contacts.md):
// the holder of contacts.json's applied generation, which the CLI hands
// over with contacts-reload, and the Book it applies each generation to
// (Options.Apply): a worker per account that's on, its index and photo
// cache (C3, C4), and its health (C9).
//
// The CLI writes contacts.json; the holder only reads it, at start (once
// push's manager holds daemon.lock) and on contacts-reload. Logs name
// accounts and generations, never a grant.
package contacts

import (
	"errors"
	"io/fs"
	"log"
	"maps"
	"sync"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/push/state"
)

// Options configure a Holder.
type Options struct {
	Store state.Store
	// Apply is given each generation the holder takes, at start and on
	// contacts-reload, before the reload is acknowledged, with the push
	// client's credentials (client.json, zero for a generation with no
	// accounts on): the seam the workers hang on (Book.Apply). It runs
	// with the holder's reload lock held and must return well inside
	// control.ReloadTimeout, its cancelled workers joined. An error means
	// the generation isn't wholly applied: the reload is answered with it
	// (pending, never ok), and the next reload of the same generation, or
	// the next start, applies it again. nil applies nothing beyond the
	// holder's record.
	//
	// Every account not in the snapshot is off: its workers cancelled
	// and joined, its cache deleted, whether or not this process ran it.
	// Start always calls it, a missing file included, and a file the
	// holder refuses is given as no accounts at all (generation 0): it
	// fails closed.
	Apply func(state.ContactsSnapshot, google.Credentials) error
	// Health is an account's health (Book.Health), asked for an account
	// the applied generation has on. nil: starting.
	Health func(account string) string
	// OnChange is called once each generation is taken (applied, partly
	// applied or refused), with no lock but the reload's held: what State
	// says may have changed for any account. nil: nobody.
	OnChange func()
	// Logf defaults to log.Printf.
	Logf func(format string, args ...any)
}

// Holder keeps the contacts.json generation the daemon has applied. Its
// methods are safe for concurrent use.
type Holder struct {
	o    Options
	logf func(string, ...any)

	reloadMu sync.Mutex // one load or reload at a time

	mu      sync.Mutex
	ready   bool                   // the first read is done
	applied state.ContactsSnapshot // Generation 0: none
	refused bool                   // the last read was refused: no contacts, every account failing
	partial bool                   // Apply didn't finish applied: the next reload of it applies it again
}

// New makes a holder; Start takes its first read.
func New(o Options) *Holder {
	h := &Holder{o: o, logf: o.Logf}
	if h.logf == nil {
		h.logf = log.Printf
	}
	h.applied.Accounts = map[string]state.Contact{}
	return h
}

// Start reads contacts.json and applies it, no file as generation 0 with
// no accounts (so Apply deletes every account's cache). The caller holds
// daemon.lock (push.Options.Locked). A file that can't be used is refused
// (refuse); contacts-reload answers from here on either way.
func (h *Holder) Start() {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	snap, creds, err := h.load()
	if err != nil {
		err = h.refuse(err)
	} else {
		err = h.apply(snap, creds, false)
	}
	if err != nil {
		h.logf("%v", err)
	}
	h.mu.Lock()
	h.ready = true
	h.mu.Unlock()
}

// load reads contacts.json and holds it to state.json and, when it has
// accounts on, to client.json, whose credentials it returns: a file
// naming another client, grants with no push setup at all, or a
// client.json that is missing, damaged or another client's, is refused
// whole. Its errors are fixed words and paths, never a file's text.
func (h *Holder) load() (state.ContactsSnapshot, google.Credentials, error) {
	snap, err := h.o.Store.LoadContacts()
	if err != nil {
		return state.ContactsSnapshot{}, google.Credentials{}, err
	}
	if snap.Generation == 0 {
		return snap, google.Credentials{}, nil
	}
	f, err := h.o.Store.Load()
	switch {
	case errors.Is(err, state.ErrNoState):
		return state.ContactsSnapshot{}, google.Credentials{}, errors.New("contacts: contacts.json has no push setup beside it (pneu push init)")
	case err != nil:
		return state.ContactsSnapshot{}, google.Credentials{}, err
	}
	if err := state.CheckContacts(snap.Contacts, f.File); err != nil {
		return state.ContactsSnapshot{}, google.Credentials{}, err
	}
	if len(snap.Accounts) == 0 {
		return snap, google.Credentials{}, nil
	}
	c, err := h.o.Store.LoadClient()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return state.ContactsSnapshot{}, google.Credentials{}, errors.New("contacts: no " + state.ClientFile + " beside " + state.ContactsFile + " (pneu push init)")
	case err != nil:
		return state.ContactsSnapshot{}, google.Credentials{}, err
	}
	if err := state.CheckClient(f.File, c); err != nil {
		return state.ContactsSnapshot{}, google.Credentials{}, err
	}
	return snap, c.Credentials(), nil
}

// apply hands snap to Apply and records it: whole, or partial for
// Apply's error (retried by the next reload of it), and refused or not
// in the same step, so State never shows a refusal's empty generation
// as off. reloadMu held.
func (h *Holder) apply(snap state.ContactsSnapshot, creds google.Credentials, refused bool) error {
	var err error
	if h.o.Apply != nil {
		err = h.o.Apply(snap, creds)
	}
	h.mu.Lock()
	h.applied, h.refused, h.partial = snap, refused, err != nil
	h.mu.Unlock()
	h.changed()
	return err
}

// changed tells OnChange; no lock of h's held.
func (h *Holder) changed() {
	if h.o.OnChange != nil {
		h.o.OnChange()
	}
}

// refuse fails closed on a contacts.json the holder can't use (another
// client's, no push setup, damaged, unreadable, or a client.json that
// is missing, damaged or another's): no contacts at all, as
// if every account were turned off, and every account failing until a
// usable generation is applied. why is in fixed words (state's
// DamagedError for a parse). reloadMu held.
func (h *Holder) refuse(why error) error {
	h.logf("contacts: refused %s, running no contacts: %v", state.ContactsFile, why)
	return h.apply(state.ContactsSnapshot{Contacts: state.Contacts{Accounts: map[string]state.Contact{}}}, google.Credentials{}, true)
}

// Reload is contacts-reload: read contacts.json; if it is generation gen
// with hash hash, apply it. A file the holder refuses is a mismatch, and
// no contacts (refuse). A generation older than the one applied is
// stale, but for generation 0, a missing file, which is always applied;
// a file that isn't that generation with that hash is a mismatch. The
// generation applied already is ok again only if it was wholly applied;
// else it is applied again. Apply's error (ErrPending) is the answer, so
// the CLI reports pending, never done. No network call.
func (h *Holder) Reload(gen uint64, hash string) (control.Reload, error) {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	h.mu.Lock()
	ready := h.ready
	h.mu.Unlock()
	if !ready {
		return 0, errors.New("contacts: starting (waiting for " + state.DaemonLockFile + ")")
	}
	snap, creds, err := h.load()
	if err != nil {
		if err := h.refuse(err); err != nil {
			return 0, err
		}
		return control.ReloadMismatch, nil
	}
	h.mu.Lock()
	applied, refused, partial := h.applied, h.refused, h.partial
	h.mu.Unlock()
	switch {
	case gen != 0 && gen < applied.Generation:
		return control.ReloadStale, nil
	case snap.Generation != gen || snap.Hash != hash:
		return control.ReloadMismatch, nil
	case !refused && !partial && gen == applied.Generation && hash == applied.Hash:
		return control.ReloadApplied, nil // a retry after a lost ack
	}
	if err := h.apply(snap, creds, false); err != nil {
		h.logf("%v", err)
		return 0, err
	}
	return control.ReloadApplied, nil
}

// State is contacts-state: the applied generation and the account's
// health: failing for every account while the file is refused; off for
// an account the applied generation doesn't have on; else
// Options.Health's (starting while it says off: a reload between Apply
// and its record).
func (h *Holder) State(account string) control.ContactsState {
	h.mu.Lock()
	gen, refused := h.applied.Generation, h.refused
	_, on := h.applied.Accounts[account]
	h.mu.Unlock()
	if refused {
		return control.ContactsState{Generation: gen, State: control.ContactsFailing}
	}
	st := control.ContactsOff
	if on {
		st = control.ContactsStarting
		if h.o.Health != nil {
			if got := h.o.Health(account); got != control.ContactsOff {
				st = got
			}
		}
	}
	return control.ContactsState{Generation: gen, State: st}
}

// Accounts is the applied generation's accounts, a copy.
func (h *Holder) Accounts() map[string]state.Contact {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.applied.Accounts)
}
