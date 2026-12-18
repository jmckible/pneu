package main

// pneu account contacts <name> [--reconsent | --off] (docs/contacts.md C1,
// C2): the CLI half of contacts. It runs the account's contacts consent
// with the push project's client, writes contacts.json under push.lock,
// and hands each generation over with contacts-reload, as `pneu account
// push` does state.json (push.go, whose env, consent and hand-over it
// shares). From a client it runs on the server over SSH (remote verbs
// contacts and contacts-off), the consent through the same relay.

import (
	"errors"
	"flag"
	"fmt"
	"time"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/push/state"
	"github.com/jmckible/pneu/internal/remote"
)

// accountContacts is `pneu account contacts <name> [--reconsent | --off]`:
// here, or on a client, on its server.
func accountContacts(args []string) error {
	fs := flag.NewFlagSet("pneu account contacts", flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file (default ~/.config/pneu/config.json)")
	off := fs.Bool("off", false, "turn contacts off for the account")
	reconsent := fs.Bool("reconsent", false, "ask the account's consent again even if the stored grant works")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || (*off && *reconsent) {
		return usageError{accountUsage}
	}
	name := pos[0]
	if !config.ValidName(name) {
		return usageError{fmt.Sprintf("bad account name %q: %s", name, config.NameRule)}
	}
	cfgPath, err := configPath(*cfgFlag)
	if err != nil {
		return err
	}
	if target, ok, err := clientOf(cfgPath); err != nil || ok {
		if err != nil {
			return err
		}
		if *off {
			return newRemoteEnv(target).run(remote.ContactsOff, remote.PushOffRequest{Name: name})
		}
		return newRemoteEnv(target).run(remote.Contacts, remote.PushRequest{Name: name, Reconsent: *reconsent})
	}
	e, err := newPushEnv(cfgPath, newTermPush())
	if err != nil {
		return err
	}
	if *off {
		return e.contactsOff(name)
	}
	return e.contactsOn(name, *reconsent)
}

// handOverContacts sends contacts.json's generation gen (hash) to the
// daemon with contacts-reload, the caller holding l.
func (e *pushEnv) handOverContacts(l *state.Locked, gen uint64, hash string) (handover, *state.DaemonLock, string) {
	return e.handOverFile(reloadOf{send: control.ReloadContacts, off: control.ErrContactsOff, name: state.ContactsFile,
		reread: func() (uint64, string, error) {
			cur, err := l.CurrentContacts()
			return cur.Generation, cur.Hash, err
		}}, gen, hash)
}

// contactsSetup is push's setup as contacts needs it (Ruled 3: contacts
// needs pneu push init), and contacts.json as read, held to it.
func (e *pushEnv) contactsSetup() (state.Snapshot, state.Client, state.ContactsSnapshot, error) {
	snap, c, err := e.loadSetup()
	if err != nil {
		if errors.Is(err, errNoPush) {
			err = errors.New("contacts uses push's Google project and client, and push isn't set up here: run pneu push init --project <id> --client-secret <file> first (INSTALL.md, Instant mail)")
		}
		return state.Snapshot{}, state.Client{}, state.ContactsSnapshot{}, err
	}
	cur, err := e.store.LoadContacts()
	if err != nil {
		return state.Snapshot{}, state.Client{}, state.ContactsSnapshot{}, err
	}
	if err := state.CheckContacts(cur.Contacts, snap.File); err != nil && len(cur.Accounts) > 0 {
		return state.Snapshot{}, state.Client{}, state.ContactsSnapshot{}, err
	}
	return snap, c, cur, nil
}

// contactsOn turns contacts on for an account: the stored grant when it's
// this address's and a refresh proves it still works, else a consent as
// the account's configured address; then the commit and the hand-over.
func (e *pushEnv) contactsOn(name string, reconsent bool) error {
	o := e.out
	a, err := loadAccount(e.cfgPath, name)
	if err != nil {
		return err
	}
	address := a.Email
	if !google.ValidAddress(address) {
		return fmt.Errorf("%s's address isn't one contacts can hold (a plain ASCII address)", name)
	}
	snap, c, cur, err := e.contactsSetup()
	if err != nil {
		return err
	}
	px := pushCtx{project: snap.Project, name: name, address: address, owner: snap.Owner.Email}
	o.say("Contacts for %s (%s), push project %s", name, address, snap.Project)

	g := &grant{creds: c.Credentials(), kind: google.Contacts}
	var granted time.Time
	if prev, had := cur.Accounts[name]; had && google.SameAddress(prev.Address, address) && !reconsent {
		g.refresh, g.sub = prev.Refresh, prev.Sub
		err := e.fresh(g)
		switch code := google.CodeOf(err); {
		case err == nil:
			granted = prev.Granted
			o.say("  the stored contacts grant works; --reconsent asks again")
		case code == google.CodeInvalidGrant || code == google.CodeScope || code == google.CodeIdentity:
			g.refresh, g.sub = "", ""
			o.say("  the stored contacts grant no longer works; asking again")
		default:
			return px.explain(err, google.Contacts)
		}
	}
	if g.access == "" {
		o.say("  Sign in as %s and allow pneu to read its contacts (names, addresses and photos; it never changes them).", address)
		tok, err := e.consent(c.Credentials(), google.Contacts, address, px)
		if err != nil {
			return err
		}
		if tok.Identity == nil {
			return errors.New("Google's answer named no identity; nothing changed")
		}
		g.refresh, g.sub, granted = tok.Refresh, tok.Identity.Sub, e.now()
	}

	// The commit, re-read under the lock: push's setup and this account's
	// entry must be as read.
	l, err := e.lock()
	if err != nil {
		return err
	}
	defer l.Unlock()
	now, err := l.Current()
	if errors.Is(err, state.ErrNoState) {
		return errSetupChanged
	}
	if err != nil {
		return err
	}
	if err := sameSetup(now.File, snap.File); err != nil {
		return err
	}
	next, err := l.UpdateContacts(now.Client, func(f *state.Contacts) error {
		if f.Accounts[name] != cur.Accounts[name] {
			return fmt.Errorf("%s's contacts changed while this ran; nothing was committed: run this again", name)
		}
		f.Accounts[name] = state.Contact{State: state.On, Address: address, Sub: g.sub, Refresh: g.refresh, Granted: granted}
		return nil
	})
	if err != nil {
		return err
	}
	o.say("  committed: %s's contacts are on (generation %d)", name, next.Generation)
	revokeWords(o, address, now.Owner.Email)
	h, dl, why := e.handOverContacts(l, next.Generation, next.Hash)
	if dl != nil {
		dl.Unlock()
	}
	switch h {
	case handNoDaemon:
		o.say("pneu isn't running; it reads %s's contacts when it starts.", name)
	case handNoPush:
		o.say("The running pneu runs no contacts; restart it to start them: systemctl --user restart pneu")
	case handOld:
		return fmt.Errorf("%s's contacts are on in %s, but %v (pneu update); it reads them when it next starts", name, state.ContactsFile, control.ErrContactsUnknown)
	case handPending:
		return fmt.Errorf("%s's contacts are on in %s, but the running pneu hasn't confirmed it (%s): pending. Running pneu account contacts %s again is safe", name, state.ContactsFile, why, name)
	default:
		o.say("Contacts are on for %s; the running pneu has them.", name)
	}
	return nil
}

// contactsOff turns contacts off for an account: under push.lock
// throughout, the entry removed, the next generation written, then the
// hand-over. The daemon owns the cache and deletes it (C4), so nothing
// here deletes anything, and nothing is left to retry but the hand-over,
// which running --off again repeats.
func (e *pushEnv) contactsOff(name string) error {
	o := e.out
	l, err := e.lock()
	if err != nil {
		return err
	}
	defer l.Unlock()
	cur, err := l.CurrentContacts()
	if err != nil {
		return err
	}
	acct, on := cur.Accounts[name]
	if !on && cur.Generation == 0 {
		o.say("Contacts are already off for %s.", name)
		return nil
	}
	gen, hash := cur.Generation, cur.Hash
	if on {
		snap, err := l.Current()
		client, owner := snap.Client, snap.Owner.Email
		switch {
		case errors.Is(err, state.ErrNoState):
			client = cur.Client // push's setup gone: the file's own client
		case err != nil:
			return err
		}
		next, err := l.UpdateContacts(client, func(f *state.Contacts) error {
			delete(f.Accounts, name)
			return nil
		})
		if err != nil {
			return err
		}
		o.say("  committed: %s's contacts are off (generation %d)", name, next.Generation)
		revokeWords(o, acct.Address, owner)
		gen, hash = next.Generation, next.Hash
	} else {
		o.say("Contacts are already off for %s in %s; telling the running pneu again.", name, state.ContactsFile)
	}
	h, dl, why := e.handOverContacts(l, gen, hash)
	if dl != nil {
		defer dl.Unlock()
	}
	switch h {
	case handNoDaemon:
		o.say("pneu isn't running; it applies this when it starts.")
	case handNoPush:
		o.say("The running pneu runs no contacts.")
	case handOld:
		o.say("%v (pneu update). It runs no contacts meanwhile.", control.ErrContactsUnknown)
	case handPending:
		return fmt.Errorf("%s's contacts are off in %s, but the running pneu hasn't confirmed it (%s): pending: the daemon applies it when it next answers or starts. Running pneu account contacts %s --off again is safe", name, state.ContactsFile, why, name)
	default:
		o.say("Contacts are off for %s; the running pneu has dropped them.", name)
	}
	return nil
}
