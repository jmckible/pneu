// Command pneu serves the mail UI on 127.0.0.1 for a browser --app window,
// opens that window, and runs lieer by hand for an account.
//
//	pneu [serve] [-config path] [-listen addr]
//	pneu open [-config path]
//	pneu gmi [-config path] <account> <gmi args...>
//	pneu account add|auth|status|push ...
//	pneu push init ...
//	pneu peer add --stdin | list | remove <name>
//	pneu phone init [<certificate name>] | add <name> | list | remove <name> | reset <name>
//	pneu client pair [-name <name>] <ssh-target> | unpair
//	pneu agent [-print]
//	pneu reset-window
//	pneu update [--check] [--yes] | pneu source set [<checkout>] | pneu version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/attention/model"
	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/contacts"
	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/imgproxy"
	"github.com/jmckible/pneu/internal/imgstore"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/peer"
	"github.com/jmckible/pneu/internal/phone"
	"github.com/jmckible/pneu/internal/prefetch"
	"github.com/jmckible/pneu/internal/push"
	"github.com/jmckible/pneu/internal/push/state"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/wake"
	"github.com/jmckible/pneu/internal/web"
	pneuweb "github.com/jmckible/pneu/web"
)

// usageError exits 2 rather than 1.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func main() {
	log.SetFlags(0)
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(args)
	case "open":
		err = openWindow(args)
	case "gmi":
		err = runGmi(args)
	case "account":
		err = account(args)
	case "push":
		err = pushCmd(args)
	case "peer":
		err = peerCmd(args)
	case "phone":
		err = phoneCmd(args)
	case "client":
		err = clientCmd(args)
	case "agent":
		err = agentCmd(args)
	case "reset-window":
		err = resetWindowCmd(args)
	case "update":
		err = updateCmd(args)
	case "source":
		err = sourceCmd(args)
	case "version":
		err = versionCmd(args)
	default:
		err = usageError{fmt.Sprintf("unknown command %q; usage: pneu [serve|open|gmi|account|push|peer|phone|client|agent|reset-window|update|source|version] ...", cmd)}
	}
	if errors.As(err, new(reported)) {
		os.Exit(1) // already said, as an event
	}
	if err != nil {
		log.Print("pneu: ", err)
		if errors.As(err, new(usageError)) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

// loadConfig parses args with fs, which gets -config, and loads the config.
func loadConfig(fs *flag.FlagSet, args []string) (config.Config, error) {
	cfg, _, err := loadConfigAt(fs, args)
	return cfg, err
}

// loadConfigAt is loadConfig, saying where the config was read from.
func loadConfigAt(fs *flag.FlagSet, args []string) (config.Config, string, error) {
	cfgPath := fs.String("config", "", "config file (default ~/.config/pneu/config.json)")
	if err := fs.Parse(args); err != nil {
		return config.Config{}, "", usageError{err.Error()}
	}
	if *cfgPath == "" {
		p, err := config.DefaultPath()
		if err != nil {
			return config.Config{}, "", err
		}
		*cfgPath = p
	}
	cfg, err := config.Load(*cfgPath)
	return cfg, *cfgPath, err
}

func hostFor(cfg config.Config) string { return "pneu.localhost:" + strconv.Itoa(cfg.Port) }

func serve(args []string) error {
	fs := flag.NewFlagSet("pneu serve", flag.ContinueOnError)
	listen := fs.String("listen", "", "single listen address (default: both loopbacks on the config port)")
	cfg, cfgPath, err := loadConfigAt(fs, args)
	if err != nil {
		return err
	}
	if cfg.Server != nil {
		return serveClient(cfg, *listen)
	}

	host := hostFor(cfg)
	launchPath, err := web.LaunchPath()
	if err != nil {
		return err
	}
	statusPath, err := web.StatusPath()
	if err != nil {
		return err
	}
	tokenPath, err := web.TokenPath()
	if err != nil {
		return err
	}
	token, err := web.LoadOrCreateToken(tokenPath)
	if err != nil {
		return err
	}

	accounts := make([]notmuch.Account, len(cfg.Accounts))
	for i, a := range cfg.Accounts {
		accounts[i] = notmuch.Account{Name: a.Name, Email: a.Email, ConfigPath: a.NotmuchConfig, Maildir: filepath.Join(a.GmiDir, "mail")}
	}
	srv, err := web.New(accounts, host, token)
	if err != nil {
		return err
	}
	// Every send is reserved here before gmi gets it; opening takes the
	// directory's lock for the server's life (a second server on the same
	// state is refused here) and prunes records past web.SendKeep.
	sendsPath, err := web.SendsPath()
	if err != nil {
		return err
	}
	if srv.Sends, err = web.OpenSendLog(sendsPath); err != nil {
		return err
	}
	// Every exit path joins the sends running (a phone's runs apart from
	// its request) before the log closes and sends.lock is released, for
	// up to a send's whole life (sendJoin, from the engine's own timeout).
	var sendJoin time.Duration
	defer func() { srv.CloseSends(sendJoin) }()
	outboxPath, err := web.OutboxPath()
	if err != nil {
		return err
	}
	if srv.Outbox, err = web.OpenOutbox(outboxPath); err != nil {
		return err
	}

	lns, err := listenLoopbacks(cfg.Port, *listen)
	if err != nil {
		return err
	}
	hs := loopbackServer(srv)
	hs.RegisterOnShutdown(srv.Hub.Close)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Attention's passes are kicked by every sync that changed something
	// (OnSynced, below); att is set before the engine runs.
	var att *attention.Engine
	// The image proxy's prefetch (docs/trackers.md, 4d) is kicked by a
	// sync, a pull, or a push whose pull brought something (OnSynced);
	// pf is set, with the store, before the engine runs. Nil: no store.
	var pf *prefetch.Prefetcher
	// The phone listener, not yet started (it starts beside the control
	// socket, below), exists before the sync engine and attention: their
	// callbacks queue its notifications (docs/phone.md "What buzzes").
	phs := newPhoneServer(cfg, srv)

	// The server owns every unattended gmi run (PLAN.md item 12). A sync that
	// changed nothing doesn't refresh the view.
	var gmiAccounts []gmi.Account
	for _, a := range cfg.Accounts {
		gmiAccounts = append(gmiAccounts, gmi.Account{Name: a.Name, GmiDir: a.GmiDir, NotmuchConfig: a.NotmuchConfig})
	}
	syncer, err := gmi.New(gmiAccounts, gmi.Options{
		// The header's status line reads each account's queued/running
		// from SSE `account`, sent as a sync starts and ends; `syncing`
		// and `sync` bracket it too. Pushes (a `gmi sync` after our own
		// writes, see gmi.OpPush) broadcast neither unless their pull
		// brought more than the labels they pushed: a keystroke's own push
		// must not reload the list out from under the row it just removed.
		// Every sync's end is broadcast — the line must leave Checking… on
		// a pull that brought nothing, or failed. Only `changed` bumps the
		// view generation (SSE `view`, no threads), which re-renders every
		// page's list and open thread; a tag write bumps it itself, so the
		// other windows see it without its push.
		OnStart: func(account string, op gmi.Op) {
			if op == gmi.OpSync {
				srv.Hub.Broadcast("syncing", web.SyncingEvent{Account: account})
			}
			if op == gmi.OpSync || op == gmi.OpPull {
				srv.AccountChanged(account)
			}
		},
		// The status file takes every end, pushes included: a failed push
		// counts toward the account's failures. A first pull's end is a
		// `sync` to the page too: the list refreshes.
		OnSynced: onSynced(srv, phs, &att, &pf),
		// A first pull's progress: SSE `account` every report, the status
		// file when the bar's figure moves.
		OnProgress: func(account string, _ gmi.Progress) { srv.AccountChanged(account) },
		OnAuth: func(account string, err error) {
			msg := ""
			if err != nil {
				msg = err.Error()
			}
			srv.Hub.Broadcast("auth", web.AuthEvent{Account: account, OK: err == nil, Error: msg})
			srv.AccountChanged(account)
			phoneAccount(phs, srv, account)
		},
	})
	if err != nil {
		return err
	}
	srv.Syncer = syncer
	srv.SyncInterval = syncer.Interval()
	sendJoin = web.SendWait + syncer.PushTimeout() + sendRecordWait
	// Push sync (docs/push.md D5): a nudge per message on each pushed
	// account's subscription; and contacts (docs/contacts.md). Both
	// wired before the engine runs and before attention is built, whose
	// callbacks (its constructor's health reports among them) read them
	// through the account view; started once the control socket is up
	// (until then, and if never, every account is off).
	pm, ch := newPushManager(syncer, srv)
	if pm != nil {
		srv.Push = pm.State
	}
	attDone := make(chan struct{})
	var onBuzz func(string, []string)
	if phs != nil {
		onBuzz = phs.Arrived
	}
	if att = newAttention(cfg, filepath.Dir(cfgPath), accounts, syncer, srv, onBuzz); att != nil {
		defer att.Close()
		srv.Attention = att
		att.KickAll()
		go func() { att.Run(ctx); close(attDone) }()
	} else {
		close(attDone)
	}
	// The image proxy (docs/trackers.md, 4b): one fetcher, the only thing
	// that reaches a host a message names, and one store. Without them
	// both /img routes answer 404 and /body sends no image fields. Its
	// fetches end when shutdown begins (ctx), not when it ends.
	// The prefetch worker runs under the same context and is joined
	// before the store closes (the deferred join runs before its Close).
	pfDone := make(chan struct{})
	if st := newImageStore(ctx, cfg); st != nil {
		defer st.Close()
		srv.Images = st
		names := accountNames(srv.Accounts)
		pf = prefetch.New(srv, st, names)
		for _, a := range names {
			pf.Kick(a)
		}
		pfCtx, stopPrefetch := context.WithCancel(ctx)
		go func() { pf.Run(pfCtx); close(pfDone) }()
		defer func() {
			stopPrefetch()
			<-pfDone
		}()
	} else {
		close(pfDone)
	}
	// Theme switches restyle open pages (SSE `theme`).
	go srv.WatchTheme(ctx, web.ThemePoll)
	// Senders' checks for contacts' photos (docs/contacts.md C7): a
	// backfill now and at each contacts index change, arrivals after each
	// sync (onSynced). Joined at shutdown, after ctx ends.
	sendersDone := make(chan struct{})
	go func() { srv.RunSenders(ctx); close(sendersDone) }()
	// The engine has its own context: at shutdown it stops only after the
	// push manager, which nudges it, has stopped (docs/push.md D5).
	engineCtx, stopEngine := context.WithCancel(context.Background())
	defer stopEngine()
	syncDone := make(chan struct{})
	go func() { syncer.Run(engineCtx); close(syncDone) }()

	// Before Serve: `pneu open` sends `launch` once HTTP answers. The peer
	// server exists before the socket, so a `pneu peer add|remove` that
	// lands while we start is answered, and starts after it: without the
	// socket no removal could be acknowledged, so no peer listener.
	ps := newPeerServer(cfg, srv)
	ctl := listenControl(srv, ps, phs, pm, ch)
	if ctl != nil {
		defer ctl.Close() // an early return; Close again is harmless
	}
	// After the socket, which takes its reloads: without it the CLI
	// couldn't hand a change over, so no push manager and no daemon.lock
	// (the CLI then acts as with no daemon).
	if pm != nil {
		if ctl == nil {
			log.Printf("pneu: no push sync: it needs the control socket, which acknowledges pneu account push")
			pm = nil // never started: State says off
		} else {
			pm.Start()
			// Every exit path, in D5's order: the socket first (its
			// deferred Close above would run after this). Both are
			// harmless again.
			defer func() {
				ctl.Close()
				pm.Stop() // contacts' book stopped within, before daemon.lock goes
			}()
		}
	}
	if ps != nil {
		if ctl == nil {
			log.Printf("pneu: no peer listener: it needs the control socket, which acknowledges pneu peer remove")
		} else {
			ps.Start()
			defer ps.Close()
		}
	}
	if startPhone(phs, ctl) {
		defer phs.Close()
		go watchAccounts(ctx, phs, srv, accounts, time.Minute)
	}
	// Bound, so a launcher that reads the nonce now will find a server.
	if err := srv.Auth.StartLaunch(launchPath); err != nil {
		return err
	}
	statusDone := make(chan struct{})
	go func() { srv.RunStatus(ctx, statusPath); close(statusDone) }()
	// After a sleep (internal/wake): status.json's updated is as old as
	// the sleep, since the heartbeat's timer stopped with it, so it's
	// rewritten now; the mail that came meanwhile is pulled once the
	// network is back, which a resume takes some seconds to bring up (a
	// sync that ran into it would count as a failure).
	go wake.New().Watch(ctx.Done(), wake.Every, func(asleep time.Duration) {
		log.Printf("pneu: woke after %v asleep", asleep.Round(time.Second))
		srv.StatusChanged()
		if pm != nil {
			pm.Woke() // waits wakeSync itself before pulling again
		}
		if ps != nil {
			ps.Woke() // its leases stood still too: clients redial through whois
		}
		if phs != nil {
			phs.Woke(asleep) // every lease and pairing timer stood still
		}
		time.AfterFunc(wakeSync, func() {
			if ctx.Err() == nil {
				srv.Launch()
			}
		})
	})
	errc := make(chan error, len(lns))
	for _, ln := range lns {
		go func() { errc <- hs.Serve(ln) }()
		log.Printf("pneu listening on %s", ln.Addr())
	}
	// Bound and served: the control socket's status says so (pneu update's
	// readiness check; a connection now is queued until Serve takes it).
	control.MarkListening()

	var serveErr error
	select {
	case serveErr = <-errc:
		stop() // the status file still gets its running:false
	case <-ctx.Done():
	}
	// No fresh send from here; those running are joined, beside the rest,
	// by the deferred CloseSends.
	srv.StopSends()
	// The phone listener shuts down beside everything else, within its own
	// bound (phone.JoinWait) from here: first, so its guarded control
	// calls return before the control socket waits on them, and on its
	// own goroutine, so mail's shutdown (an in-flight gmi) is neither
	// shortened nor delayed by it.
	phoneDone := closePhone(phs)
	if ctl != nil {
		ctl.Close() // a stopping server takes no launches, and no push-reload
	}
	if pm != nil {
		pm.Stop() // pulls and renewals cancelled and joined
	}
	stopEngine()
	if ps != nil {
		ps.Close() // peer connections go with the listener
	}
	<-phoneDone
	<-statusDone
	<-attDone
	<-pfDone
	<-sendersDone
	if serveErr != nil {
		return serveErr
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := hs.Shutdown(shutCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	// Wait for the in-flight gmi to finish or be killed so the flock is released.
	// Can take up to the sync timeout; the unit sets TimeoutStopSec to match. A
	// first pull is interrupted instead (SIGINT, then SIGKILL after 30s).
	<-syncDone
	return nil
}

// sendRecordWait bounds a send's work after gmi: its thread's lookup and
// its record.
const sendRecordWait = 30 * time.Second

// listenLoopbacks binds listen, or both loopbacks on port: pneu.localhost
// resolves to both and clients try ::1 first, so an unbound one would let
// another local process receive the traffic.
func listenLoopbacks(port int, listen string) ([]net.Listener, error) {
	addrs := []string{listen}
	if listen == "" {
		p := strconv.Itoa(port)
		addrs = []string{net.JoinHostPort("127.0.0.1", p), net.JoinHostPort("::1", p)}
	}
	var lns []net.Listener
	for _, addr := range addrs {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			for _, l := range lns {
				l.Close()
			}
			return nil, err
		}
		lns = append(lns, ln)
	}
	return lns, nil
}

// newPeerServer is the peer listener when the config has a peer block
// (docs/client.md, "The listener"), not yet started; nil without one, or
// when its key pair can't be had (logged: the loopback server runs on).
func newPeerServer(cfg config.Config, srv *web.Server) *peer.Server {
	if cfg.Peer == nil {
		return nil
	}
	state, err := web.StateDir()
	if err != nil {
		log.Printf("pneu: no peer listener: %v", err)
		return nil
	}
	host, _ := os.Hostname()
	id, err := peer.LoadOrCreateServer(filepath.Join(state, "peer"), host)
	if err != nil {
		log.Printf("pneu: no peer listener: %v", err)
		return nil
	}
	return peer.New(peer.Config{
		API:      tailscale.NewLocal(),
		Port:     cfg.Peer.Port,
		Identity: id,
		Store:    peer.Store{Dir: state},
		Handler:  func(g *peer.Server) http.Handler { return srv.PeerHandler(g) },
	})
}

// newPhoneServer is the phone listener when the config has a phone block
// (docs/phone.md), not yet started; nil without one. Only a server's
// config may have one (config.normalize refuses it beside "server").
func newPhoneServer(cfg config.Config, srv *web.Server) *phone.Server {
	if cfg.Phone == nil || cfg.Server != nil {
		return nil
	}
	state, err := web.StateDir()
	if err != nil {
		log.Printf("pneu: no phone listener: %v", err)
		return nil
	}
	return phone.New(phone.Config{
		API:     tailscale.NewLocal(),
		Port:    cfg.Phone.Port,
		Store:   phone.Store{Dir: phone.Dir(state)},
		Handler: func(g *phone.Server) http.Handler { return srv.PhoneHandler(g) },
		Refuse:  srv.PhoneError,
		Contact: cfg.Phone.VAPIDContact(),
		Mail:    srv.Buzz,
		// srv.Accounts is every configured account (none is nil).
		Accounts: accountNames(srv.Accounts),
	})
}

func accountNames(as []notmuch.Account) []string {
	out := make([]string, 0, len(as))
	for _, a := range as {
		out = append(out, a.Name)
	}
	return out
}

// watchAccounts hands the phone listener every account's status each
// minute, besides each run's end: an account whose credentials vanish
// runs no sync to report it, and a failing one's backoff can outlast
// phone.SickAfter. The phone records only transitions, so the repeats
// cost nothing.
func watchAccounts(ctx context.Context, phs *phone.Server, srv *web.Server, accounts []notmuch.Account, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for _, a := range accounts {
			phoneAccount(phs, srv, a.Name)
		}
	}
}

// phoneAccount hands the phone listener an account's sync status after a
// run or a re-auth, for its account notifications; it only queues.
// onSynced is gmi's OnSynced, every sync's end whatever it did. att and
// pf are read at each call: both are set after the sync engine is made.
func onSynced(srv *web.Server, phs *phone.Server, att **attention.Engine, pf **prefetch.Prefetcher) func(string, gmi.Result) {
	return func(account string, r gmi.Result) {
		// The phone's snapshot reads each snippet again: the sync may have
		// replaced the file under a Message-ID.
		srv.Synced(account)
		if r.Op == gmi.OpSync || r.Op == gmi.OpPull || (r.Op == gmi.OpPush && r.Changed) {
			srv.Hub.Broadcast("sync", web.SyncEvent{Account: account, Op: string(r.Op), Changed: r.Changed, At: r.Started.Add(r.Duration)})
			if r.Changed {
				srv.ViewChanged()
			}
		}
		if r.Changed && *att != nil {
			(*att).Kick(account)
		}
		// Never for a push that only carried our own tag writes: a
		// keystroke starts no pass.
		if r.Op == gmi.OpSync || r.Op == gmi.OpPull || (r.Op == gmi.OpPush && r.Changed) {
			if *pf != nil {
				(*pf).Kick(account)
			}
			// Senders are verified as mail arrives, where the image
			// prefetch is kicked and apart from it (docs/contacts.md C7).
			srv.ArriveSenders(account)
		}
		srv.StatusChanged()
		srv.AccountChanged(account)
		phoneAccount(phs, srv, account)
	}
}

func phoneAccount(phs *phone.Server, srv *web.Server, account string) {
	if phs == nil || srv.Syncer == nil {
		return
	}
	if st, err := srv.Syncer.Status(account); err == nil {
		phs.AccountStatus(account, st)
	}
}

// closePhone starts the phone listener's Close on its own goroutine; the
// channel closes when it returns. A Close that ran past its bound keeps
// daemon.lock until the process exits, and says so in the log.
func closePhone(phs *phone.Server) <-chan struct{} {
	done := make(chan struct{})
	if phs == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		if err := phs.Close(); err != nil {
			log.Printf("pneu: %v", err)
		}
	}()
	return done
}

// startPhone starts the phone listener only beside the control socket:
// without it no removal could be acknowledged and no pairing confirmed.
func startPhone(phs *phone.Server, ctl *control.Server) bool {
	if phs == nil {
		return false
	}
	if ctl == nil {
		log.Printf("pneu: no phone listener: it needs the control socket, which acknowledges pneu phone remove")
		return false
	}
	if err := phs.Start(); err != nil {
		log.Printf("pneu: no phone listener: %v", err)
		return false
	}
	return true
}

// phoneHandlers gives the control socket the phone listener's commands;
// once its start has failed they answer phones off (docs/phone.md, V5).
func phoneHandlers(h *control.Handler, phs *phone.Server) {
	if phs != nil {
		h.PhonesReload, h.PhoneConfirm, h.PhoneState, h.PhoneReset = phs.Reload, phs.Confirm, phs.State, phs.Reset
		h.NotifyPending, h.NotifyConfirm, h.NotifyTest = phs.NotifyPending, phs.NotifyConfirm, phs.NotifyTest
		h.PhonesOff = phs.Off
	}
}

// listenControl starts the control socket (docs/client.md). Without it the
// server still runs; `pneu open` then opens the window without its sync
// and says why.
func listenControl(srv *web.Server, ps *peer.Server, phs *phone.Server, pm *push.Manager, ch *contacts.Holder) *control.Server {
	path, err := control.SocketPath()
	if err != nil {
		log.Printf("pneu: no control socket: %v; pneu open won't sync on launch", err)
		return nil
	}
	h := control.Handler{Launch: srv.Launch, ResetWindow: srv.Auth.ArmClearSite,
		Situation: func() control.Situation {
			return control.Situation{Mode: control.ModeServer, Failing: srv.Failing(), Reauth: srv.Reauthing()}
		}}
	if ps != nil {
		h.PeersReload = ps.Reload
	}
	phoneHandlers(&h, phs)
	if pm != nil {
		h.PushReload, h.PushState = pm.Reload, pm.State
		h.ContactsReload, h.ContactsState = ch.Reload, ch.State
	}
	ctl, err := control.Listen(path, h)
	if err != nil {
		log.Printf("pneu: no control socket: %v; pneu open won't sync on launch", err)
		return nil
	}
	return ctl
}

// newPushManager is the push manager for a server's daemon, not started,
// and contacts' holder (docs/contacts.md C2), which takes its first read
// once the manager holds daemon.lock, with the contacts book the holder
// applies each generation to (C3, C4), both wired to srv
// (Server.WireContacts); both nil when there's no state directory
// (logged: everything else runs, without contacts). The two share one
// google.API.
func newPushManager(syncer *gmi.Engine, srv *web.Server) (*push.Manager, *contacts.Holder) {
	dir, err := web.StateDir()
	if err != nil {
		log.Printf("pneu: no push sync: %v", err)
		return nil, nil
	}
	store := state.Store{Dir: state.Dir(dir)}
	api := google.New(google.Options{Now: push.WallNow})
	root, err := contacts.CacheRoot()
	if err != nil {
		log.Printf("pneu: no contacts: no cache directory: %v", err)
		root = "" // the book refuses any generation with an account on
	}
	book, ch := srv.WireContacts(contacts.BookOptions{API: api, CacheRoot: root}, contacts.Options{Store: store})
	return push.New(push.Options{
		Store:    store,
		API:      api,
		Engine:   syncer,
		Settle:   wakeSync,
		OnChange: srv.AccountChanged,
		Locked:   ch.Start,
		// Contacts' workers stop and are joined before daemon.lock goes:
		// none runs while another process holds it.
		Unlocking: book.Stop,
	}), ch
}

// newAttention builds the attention engine for the accounts that have it
// on (docs/attention.md); nil when none does. The owner's notes are read
// from cfgDir, config.json's directory, once, if any account has a model.
func newAttention(cfg config.Config, cfgDir string, accounts []notmuch.Account, syncer *gmi.Engine, srv *web.Server, onBuzz func(string, []string)) *attention.Engine {
	var on []attention.Account
	var own []string
	models := modelFinder{notesPath: filepath.Join(cfgDir, model.NotesFile)}
	for i, a := range cfg.Accounts {
		own = append(own, a.Email)
		if a.Attention != nil {
			cls, off := models.classifier(a.Name, *a.Attention)
			on = append(on, attention.Account{Name: a.Name, Maildir: accounts[i].Maildir, Mail: accounts[i], Model: a.Attention.Model,
				Classifier: cls, ModelOff: off, GitHub: a.Attention.GitHub})
		}
	}
	if len(on) == 0 {
		return nil
	}
	dir, err := web.StateDir()
	if err != nil {
		log.Printf("pneu: no attention: %v", err)
		return nil
	}
	return attention.New(attention.Options{
		Dir:      attention.Dir(dir),
		Accounts: on,
		Own:      own,
		// The web server's readOnly (internal/web/accounts.go), the same
		// predicate: nothing runs for an account before its first pull.
		ReadOnly: func(name string) bool {
			st, err := syncer.Status(name)
			return err == nil && st.State != "" && (!st.Pulled || st.State == gmi.StatePulling)
		},
		OnChange: srv.AttentionChanged,
		OnBuzz:   onBuzz,
		OnHealth: srv.AttentionHealth,
		OnModel:  srv.AccountChanged,
		Notes:    attention.Notes{Used: models.notes != "", Reason: models.notesCode},
	})
}

// modelFinder makes each account's model backend (docs/attention.md "The
// model"), once at startup: core dumps off for this process and its
// children, the children's environment, the owner's notes read, the
// claude CLI found and checked. A backend it can't make is nil with the
// reason: that account's model is off until the daemon restarts; its
// rules still sort. Notes that don't read are their reason, and the
// models run without them.
type modelFinder struct {
	notesPath           string
	envDone, claudeDone bool
	env                 []string
	envErr              error
	notes               string
	notesCode           model.NotesCode
	claude              *model.Claude
	claudeErr           error
}

func (f *modelFinder) classifier(account string, att config.Attention) (attention.Classifier, model.Code) {
	if att.Model == "" {
		return nil, ""
	}
	if !f.envDone {
		f.envDone = true
		f.envErr = model.NoCoreDumps()
		if f.envErr == nil {
			f.env, f.envErr = model.Env()
		}
		if f.envErr != nil {
			log.Printf("pneu: attention: no model: %v", f.envErr)
		}
		f.notes, f.notesCode = model.LoadNotes(f.notesPath)
		if f.notesCode != "" {
			log.Printf("pneu: attention: notes %s not used: %s", f.notesPath, f.notesCode)
		}
	}
	if f.envErr != nil {
		return nil, model.CodeOf(f.envErr)
	}
	switch att.Model {
	case config.ModelClaude:
		if !f.claudeDone {
			f.claudeDone = true
			p, err := model.FindClaude()
			if err == nil {
				f.claude, err = model.NewClaude(p, f.env, f.notes)
			}
			if err != nil {
				log.Printf("pneu: attention: %v", err)
			}
			f.claudeErr = err
		}
		if f.claudeErr != nil {
			return nil, model.CodeOf(f.claudeErr)
		}
		return f.claude, ""
	case config.ModelExec:
		x, err := model.NewExec(att.Exec, f.env, f.notes)
		if err != nil {
			log.Printf("pneu: attention %s: %v", account, err)
			return nil, model.CodeOf(err)
		}
		return x, ""
	}
	return nil, model.CodeNoBinary
}

// wakeSync is how long after a wake the server syncs every account.
const wakeSync = 15 * time.Second

// launchWait bounds `pneu open`'s launch request. The answer comes once
// every account is queued, which takes no gmi run.
const launchWait = time.Second

// launcher is Omarchy's launch-or-focus for web apps: it focuses a window
// whose class or title matches the pattern, else opens the URL as an --app
// window of the default browser.
const launcher = "omarchy-launch-or-focus-webapp"

// windowPattern matches the --app window's class. Chromium builds it from
// host and path (port and query dropped) behind a browser prefix and before
// the profile: chrome-pneu.localhost__open-Default under helium, and the
// prefix and profile differ elsewhere. The launcher tests it as a regex
// between word boundaries, case-insensitively; the unescaped dot is harmless.
const windowPattern = "pneu.localhost__open"

// openWait is how long `pneu open` waits for the server: right after login
// the unit may still be starting.
const openWait = 10 * time.Second

// openWindow queues a sync, then focuses the pneu window or opens one on a
// fresh launch URL. The URL carries only the single-use nonce, never the
// install token.
func openWindow(args []string) error {
	cfg, err := loadConfig(flag.NewFlagSet("pneu open", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	bin, err := exec.LookPath(launcher)
	if err != nil {
		return fmt.Errorf("%s not found on PATH: pneu open needs Omarchy", launcher)
	}
	launchPath, err := web.LaunchPath()
	if err != nil {
		return err
	}
	host := hostFor(cfg)
	u, err := waitForServer(cfg.Port, host, launchPath, openWait)
	if err != nil {
		if n, lerr := exec.LookPath("notify-send"); lerr == nil {
			exec.Command(n, "-u", "critical", "pneu", "Server not running: systemctl --user status pneu").Run()
		}
		return err
	}
	// The one launch signal: whatever the window does next (a new window, a
	// restored one with its cookie, a focus), mail is on its way. A failure
	// costs only that sync; the window still opens.
	if path, err := control.SocketPath(); err != nil {
		fmt.Fprintf(os.Stderr, "pneu open: no launch sync: %v\n", err)
	} else if _, err := control.Send(path, control.Launch, launchWait); err != nil {
		fmt.Fprintf(os.Stderr, "pneu open: no launch sync: %v\n", err)
	}
	// The launcher evals its command line, where the URL's '?' is a glob;
	// from / nothing can match it.
	if err := os.Chdir("/"); err != nil {
		return err
	}
	return syscall.Exec(bin, []string{launcher, windowPattern, u}, os.Environ())
}

// waitForServer polls until the server answers HTTP and returns the launch
// URL. An answer means Serve is running, which starts only after the server
// wrote this run's nonce, so a launch file left by an earlier run is never
// read in its place.
func waitForServer(port int, host, launchPath string, wait time.Duration) (string, error) {
	client := &http.Client{
		Timeout:       time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	target := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/"
	deadline := time.Now().Add(wait)
	for {
		req, _ := http.NewRequest(http.MethodHead, target, nil)
		req.Host = host
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			// No cookie, so a pneu answers 403; anything else isn't one.
			if resp.StatusCode != http.StatusForbidden {
				return "", fmt.Errorf("something other than pneu answers on port %d (HTTP %d)", port, resp.StatusCode)
			}
			return web.LaunchURL(launchPath, "http://"+host)
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("server not answering on port %d after %v: systemctl --user status pneu", port, wait)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// gmiWait is how long `pneu gmi` waits for a server-run sync to release the
// account's lock; a sync is bounded at 10 minutes.
const gmiWait = 10 * time.Minute

// runGmi runs lieer by hand for one account: its NOTMUCH_CONFIG, its lieer
// dir, and the flock the server's own runs take. It takes the lock and then
// execs gmi with the lock's fd inherited, rather than running gmi as a
// child: gmi then holds the lock for exactly its own life (the kernel drops
// it however gmi exits), signals from the terminal or systemd-run reach gmi
// directly, and the exit status is gmi's own, with no forwarding code.
func runGmi(args []string) error {
	fs := flag.NewFlagSet("pneu gmi", flag.ContinueOnError)
	cfg, err := loadConfig(fs, args)
	if err != nil {
		return err
	}
	if cfg.Server != nil {
		// lieer and the mail are the server's; only account add, auth and
		// status are forwarded (pneu account), not arbitrary gmi arguments.
		return fmt.Errorf("this machine is a client of %s: lieer runs on the server. Run it there: %s '~/.local/bin/pneu gmi <account> ...'", cfg.Server.SSH, config.SSHHint(cfg.Server.SSH, true))
	}
	var names []string
	for _, a := range cfg.Accounts {
		names = append(names, a.Name)
	}
	usage := fmt.Sprintf("usage: pneu gmi <account> <gmi args...>; accounts: %s", strings.Join(names, ", "))
	if fs.NArg() == 0 {
		return usageError{usage}
	}
	a, ok := cfg.Account(fs.Arg(0))
	if !ok {
		return usageError{fmt.Sprintf("unknown account %q; %s", fs.Arg(0), usage)}
	}
	bin, err := exec.LookPath("gmi")
	if err != nil {
		return fmt.Errorf("gmi (lieer) not found on PATH")
	}
	// `gmi init` runs inside the lieer dir, so the first run makes it.
	if err := os.MkdirAll(a.GmiDir, 0o700); err != nil {
		return err
	}
	lockPath := gmi.DefaultLockPath(a.GmiDir)
	if _, err := gmi.LockForExec(lockPath, gmiWait, func() {
		fmt.Fprintf(os.Stderr, "pneu gmi: waiting up to %v for %s (pneu is syncing %s)\n", gmiWait, lockPath, a.Name)
	}); err != nil {
		return err
	}
	if err := os.Chdir(a.GmiDir); err != nil {
		return err
	}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "NOTMUCH_CONFIG=") })
	env = append(env, "NOTMUCH_CONFIG="+a.NotmuchConfig)
	return syscall.Exec(bin, append([]string{"gmi"}, fs.Args()[1:]...), env)
}

// loopbackServer is the http.Server for pneu.localhost, the server's and
// the client daemon's: every request reaches h, OPTIONS * included
// (net/http would answer that one itself, 200, ahead of the gate and
// Auth). No WriteTimeout: /events streams indefinitely.
func loopbackServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, DisableGeneralOptionsHandler: true}
}

// newImageStore builds the server's image fetcher and store from the
// trackers table this binary embeds (the one the page's trackers.js is)
// and the config's images block. A table that doesn't parse leaves a
// fetcher that refuses every URL with no-table; a store that can't open
// leaves the proxy off. Each logs a fixed line, naming no URL or host.
func newImageStore(ctx context.Context, cfg config.Config) *imgstore.Store {
	var table *imgproxy.Table
	src, err := pneuweb.Static.ReadFile("static/trackers.js")
	if err == nil {
		table, err = imgproxy.ParseTable(src)
	}
	if err != nil {
		log.Print("images: the trackers table didn't parse: every image is refused")
		table = nil
	}
	var ic config.Images
	if cfg.Images != nil {
		ic = *cfg.Images
	}
	// 0 is each limit's default (imgproxy.Limits, imgstore.Options).
	f := imgproxy.New(table, imgproxy.Limits{
		AccountRequests: ic.RequestsPerHour,
		AccountBytes:    int64(ic.MBPerHour) << 20,
		Requests:        ic.TotalRequestsPerHour,
		Bytes:           int64(ic.TotalMBPerHour) << 20,
	})
	stateDir, err := web.StateDir()
	if err != nil {
		log.Print("images: off: no state directory")
		return nil
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		log.Print("images: off: no cache directory")
		return nil
	}
	st, err := imgstore.New(imgstore.Options{
		StateDir:   filepath.Join(stateDir, "img"),
		CacheDir:   filepath.Join(cacheDir, "pneu", "img"),
		Fetcher:    f,
		CacheBytes: int64(ic.CacheMB) << 20,
		Context:    ctx,
	})
	if err != nil {
		log.Print("images: off: the image cache couldn't open")
		return nil
	}
	return st
}
