// Package contacts is the daemon's side of contacts (docs/contacts.md):
// for now the holder of contacts.json's applied generation, which the
// CLI hands over with contacts-reload. The per-account worker, the index
// and the photo cache (C3, C4) consume what it applies, through
// Options.Apply.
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
	Apply func(state.ContactsSnapshot) error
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

// Start reads contacts.json and applies it. The caller holds daemon.lock
// (push.Options.Locked). A file that can't be used is logged and nothing
// runs; contacts-reload answers from here on either way.
func (h *Holder) Start() {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	snap, err := h.load()
	if err == nil && snap.Generation != 0 {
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
	h.applied = snap
	h.mu.Unlock()
	return nil
}

// Reload is contacts-reload: read contacts.json; if it is generation gen
// with hash hash, apply it. A generation older than the one applied is
// stale; a file that isn't that generation with that hash is a mismatch.
// No network call.
func (h *Holder) Reload(gen uint64, hash string) (control.Reload, error) {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	h.mu.Lock()
	ready, applied := h.ready, h.applied
	h.mu.Unlock()
	switch {
	case !ready:
		return 0, errors.New("contacts: starting (waiting for " + state.DaemonLockFile + ")")
	case gen < applied.Generation:
		return control.ReloadStale, nil
	}
	snap, err := h.load()
	if err != nil {
		return 0, err
	}
	if snap.Generation != gen || snap.Hash != hash {
		return control.ReloadMismatch, nil
	}
	if gen == applied.Generation && hash == applied.Hash {
		return control.ReloadApplied, nil // a retry after a lost ack
	}
	if err := h.apply(snap); err != nil {
		return 0, err
	}
	return control.ReloadApplied, nil
}

// State is contacts-state: the applied generation and the account's
// health. Until the worker exists, an account the applied generation has
// on is starting, any other off.
func (h *Holder) State(account string) control.ContactsState {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := control.ContactsOff
	if _, ok := h.applied.Accounts[account]; ok {
		st = control.ContactsStarting
	}
	return control.ContactsState{Generation: h.applied.Generation, State: st}
}

// Accounts is the applied generation's accounts, a copy.
func (h *Holder) Accounts() map[string]state.Contact {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.applied.Accounts)
}
