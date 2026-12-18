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
	"log"
	"maps"
	"sync"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/push/state"
)

// Options configure a Holder.
type Options struct {
	Store state.Store
	// Apply is given each generation the holder takes, at start and on
	// contacts-reload, before the reload is acknowledged: the seam the
	// workers hang on. It runs with the holder's reload lock held and must
	// return well inside control.ReloadTimeout, its cancelled workers
	// joined; an error leaves the generation unapplied (and the reload
	// answered with it). nil applies nothing beyond the holder's record.
	//
	// Every account not in the snapshot is off: its workers cancelled
	// and joined, its cache deleted, whether or not this process ran it.
	// Start always calls it, a missing file included, and a file the
	// holder refuses is given as no accounts at all (generation 0): it
	// fails closed.
	Apply func(state.ContactsSnapshot) error
	// Health is an account's health (Book.Health), asked for an account
	// the applied generation has on. nil: starting.
	Health func(account string) string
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
	snap, err := h.load()
	if err != nil {
		err = h.refuse(err)
	} else {
		err = h.apply(snap)
	}
	if err != nil {
		h.logf("contacts: not running contacts: %v", err)
	}
	h.mu.Lock()
	h.ready = true
	h.mu.Unlock()
}

// load reads contacts.json and holds it to state.json's client: a file
// naming another client, or grants with no push setup at all, is refused
// whole.
func (h *Holder) load() (state.ContactsSnapshot, error) {
	snap, err := h.o.Store.LoadContacts()
	if err != nil {
		return state.ContactsSnapshot{}, err
	}
	if snap.Generation == 0 {
		return snap, nil
	}
	f, err := h.o.Store.Load()
	switch {
	case errors.Is(err, state.ErrNoState):
		return state.ContactsSnapshot{}, errors.New("contacts: contacts.json has no push setup beside it (pneu push init)")
	case err != nil:
		return state.ContactsSnapshot{}, err
	}
	if err := state.CheckContacts(snap.Contacts, f.File); err != nil {
		return state.ContactsSnapshot{}, err
	}
	return snap, nil
}

// apply hands snap to Apply and records it. reloadMu held.
func (h *Holder) apply(snap state.ContactsSnapshot) error {
	if h.o.Apply != nil {
		if err := h.o.Apply(snap); err != nil {
			return err
		}
	}
	h.mu.Lock()
	h.applied, h.refused = snap, false
	h.mu.Unlock()
	return nil
}

// refuse fails closed on a contacts.json the holder can't use (another
// client's, no push setup, damaged, unreadable): no contacts at all, as
// if every account were turned off, and every account failing until a
// usable generation is applied. why is in fixed words (state's
// DamagedError for a parse). reloadMu held.
func (h *Holder) refuse(why error) error {
	h.logf("contacts: refused %s, running no contacts: %v", state.ContactsFile, why)
	err := h.apply(state.ContactsSnapshot{Contacts: state.Contacts{Accounts: map[string]state.Contact{}}})
	h.mu.Lock()
	h.refused = true
	h.mu.Unlock()
	return err
}

// Reload is contacts-reload: read contacts.json; if it is generation gen
// with hash hash, apply it. A file the holder refuses is a mismatch, and
// no contacts (refuse). A generation older than the one applied is
// stale, but for generation 0, a missing file, which is always applied;
// a file that isn't that generation with that hash is a mismatch. No
// network call.
func (h *Holder) Reload(gen uint64, hash string) (control.Reload, error) {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	h.mu.Lock()
	ready := h.ready
	h.mu.Unlock()
	if !ready {
		return 0, errors.New("contacts: starting (waiting for " + state.DaemonLockFile + ")")
	}
	snap, err := h.load()
	if err != nil {
		if err := h.refuse(err); err != nil {
			return 0, err
		}
		return control.ReloadMismatch, nil
	}
	h.mu.Lock()
	applied, refused := h.applied, h.refused
	h.mu.Unlock()
	switch {
	case gen != 0 && gen < applied.Generation:
		return control.ReloadStale, nil
	case snap.Generation != gen || snap.Hash != hash:
		return control.ReloadMismatch, nil
	case !refused && gen == applied.Generation && hash == applied.Hash:
		return control.ReloadApplied, nil // a retry after a lost ack
	}
	if err := h.apply(snap); err != nil {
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
