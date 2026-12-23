package phone

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/peer"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/web"
	"github.com/jmckible/pneu/internal/webpush"
)

// The listener's timing: the peer link's leases and reconcile (docs/phone.md,
// "The listener"), and a browser's HTTP timeouts.
const (
	Lease      = peer.Lease
	RenewBelow = peer.RenewBelow
	Sweep      = peer.Sweep
	Reconcile  = peer.Reconcile
	CloseWait  = peer.CloseWait
	// WriteTimeout bounds every response's writing: a lease bounds who,
	// not how long a write to a suspended phone may stall (P8). /events
	// renews it before each of its writes (web.Hub.Serve).
	WriteTimeout = web.PhoneWriteWait
	IdleTimeout  = 60 * time.Second
	// JoinWait bounds how long Close waits for admissions, handlers and
	// pairing writes to finish before it gives up on releasing
	// daemon.lock (the kernel releases it when the process exits).
	JoinWait = 5 * time.Second
)

// The listener's bounds (review Q4, T5): connections at once in all, and
// from one source address or one node, counted from accept (before
// whois) to the end; and lease renewals asked of tailscaled at once.
const (
	MaxConns    = 32
	MaxPerNode  = 8
	MaxRenewals = 4
	// maxStreams bounds a connection's concurrent HTTP/2 streams.
	maxStreams = 32
	// daemonLockWait bounds how long Start waits for daemon.lock, which a
	// command holds only for a moment.
	daemonLockWait = 5 * time.Second
)

var errPhone = errors.New("phone: not a paired phone")

// Config is what New needs.
type Config struct {
	API   tailscale.CertAPI
	Port  int // the phone port; every tailnet address is bound on it
	Store Store
	// Handler builds what serves admitted requests: web's PhoneHandler,
	// given this Server to ask on every request.
	Handler func(*Server) http.Handler
	// Refuse answers a request refused before Handler (its connection is
	// finished): web's PhoneError, so it too goes through the phone's
	// policy writer.
	Refuse func(w http.ResponseWriter, r *http.Request, msg string, code int)
	// Contact is the VAPID contact every push carries (config's
	// phone.contact, or its default). NewSender, if set, makes the push
	// sender in its place (tests: webpushtest's client).
	Contact   string
	NewSender func(key *webpush.Key) (Sender, error)
	// Mail is what a mail notification says, read at each transmission:
	// web.ErrNoBuzz when the message no longer buzzes (web's Server.Buzz).
	// nil: no mail notifications.
	Mail func(ctx context.Context, account, id string) (web.Buzz, error)
	// Accounts are the configured accounts: sick.json drops any other at
	// Start. nil: none dropped.
	Accounts []string
}

// Server is the phone listener: one TLS listener per tailnet address of
// this node while it has a certificate the user consented to, the
// registry of phone connections, and pairing's state.
//
// Every lock in this package is released by a defer, in a function of its
// own where a section is short (review T4): a panic anywhere leaves no
// lock held, so Close can always run.
type Server struct {
	api   tailscale.CertAPI
	port  int
	store Store
	hs    *http.Server

	// Timing and bounds, the package constants outside tests.
	lease, renewBelow, sweep, reconcile, closeWait time.Duration
	refreshEvery, refreshBelow, backoffMin         time.Duration
	backoffMax, certTimeout, lockWait, joinWait    time.Duration
	maxConns, maxPerNode, maxRenewals              int

	// now is the clock, the wall clock without Go's monotonic reading
	// (review U1): the monotonic clock stops in suspend, so a deadline
	// stored or compared with it would outlive a sleep. A pairing's ten
	// minutes are made from now and compared with now. A lease runs on
	// clock, the wall and awake monotonic clocks both (peer.Clock; review
	// W1), so a wall clock stepped back doesn't stretch one either.
	// listen binds an address (net.Listen outside tests); writeFile
	// writes the pairing file (writeAtomic outside tests).
	now       func() time.Time
	clock     peer.Clock
	listen    func(network, addr string) (net.Listener, error)
	writeFile func(path string, b []byte) error
	// Test hooks: afterLock runs once Start holds daemon.lock, afterWhois
	// between whois and the handshake, beforeRegister between the
	// handshake and registration, afterFetch after each certificate ask,
	// afterClose before Close releases daemon.lock; inject at the named
	// points (inside locked sections, but for "close"), where a test panics
	// or stalls.
	afterLock, afterWhois, beforeRegister, afterFetch, afterClose func()
	inject                                                        func(where string)
	// tickets turns session tickets on: tests only, to show the ticket
	// test can see them.
	tickets bool

	// pmu orders pairing's counts and attempts (pairing.go); taken before
	// mu, never while holding it. ledger: the pairing file has been read;
	// ledgerOff: Close has fenced it, and nothing in this process writes it
	// again.
	// unwritten: counts that ended in memory (a wake) whose write failed,
	// retried on the sweep (review V3). lost: each confirmed pairing whose
	// token a wake dropped, by phone name (V2), for AttemptTTL from the
	// wake. Attempts and lost pairings past their time are forgotten
	// (forgetLocked), at the latest by the sweep.
	pmu       sync.Mutex
	tries     map[string]*tries
	attempts  map[string]*attempt
	lost      map[string]lostPairing
	ledger    bool
	ledgerOff bool
	unwritten bool

	// rmu orders resets.json's writes (resets.go); taken before mu, never
	// while holding mu or pmu. writeResets writes the file; roff: Close
	// has fenced it, and nothing in this process writes it again.
	rmu         sync.Mutex
	writeResets func(path string, b []byte) error
	roff        bool

	// mu orders the live generation, the connections (being admitted and
	// registered), the listeners, the node's identity and the certificate.
	// A connection is verified and registered under it only if its record
	// is in the live generation as admitted, and a reload swaps the
	// generation and collects a changed record's connections, admitted or
	// not yet, under it.
	mu       sync.Mutex
	file     File
	hash     string
	self     *selfInfo
	domains  []string // CertDomains as last read
	pair     *Pair    // the certificate served; nil: none
	certErr  string   // the last ask's failure, a control.Phone* code; "" none
	ready    bool     // tailscaled, the name and the certificate all hold
	state    string   // a control.Phone* state
	lns      map[netip.Addr]*boundListener
	pending  map[*conn]struct{} // reserved at accept, until registered or abandoned
	conns    map[*conn]struct{} // registered, until finished
	bySource map[netip.Addr]int // pending and registered, by source address
	// clear is each phone's armed Clear-Site-Data (phone-reset or
	// pairing's handoff exchange), by name, holding the session hash it
	// was armed for, until the phone's next navigation with that session.
	clear map[string]string
	// continued is each pairing ArmClearSite has armed, by name, holding
	// its session hash, until a generation drops or replaces its record:
	// a second exchange that arrives after the first's GET of the shell
	// took the arm must not clear what the new pairing has made since.
	continued map[string]string
	// resets is resets.json (resets.go), read at Start; rbroken: it
	// didn't read, and is never written. Both change under rmu and mu.
	resets  resetsMap
	rbroken bool
	started bool // the ledger and the first generation are in (T1)
	closed  bool
	lock    *DaemonLock // held from Start to the end of a joined Close

	rkick, ckick chan struct{} // wake the reconcile and certificate loops
	stop         chan struct{}
	// ctx is the listener's own I/O (tailscaled's calls, the certificate
	// request); Close cancels it first (review U3).
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup // the loops, accept loops and Serve calls
	adm    sync.WaitGroup // admissions
	ctl    sync.WaitGroup // control-socket calls, guarded (Added under cmu while !closing)
	// cmu orders closing and ctl.Add, and nothing else: Close sets
	// closing first, never waiting on mu, so a control call refused from
	// then on is refused at once (review V4).
	cmu     sync.Mutex
	closing bool
	// failed: Start failed and nothing will start this listener; the
	// control commands answer as a daemon without one does (review V5).
	failed    atomic.Bool
	closeOnce sync.Once
	closeDone chan struct{}
	closeErr  error
	// closeWork is closed when closeAll has returned: past Close's bound,
	// later than closeDone. Only the tests wait on it, before they remove
	// the state directory.
	closeWork chan struct{}

	// Notifications (notify.go): nmu orders subs.json (nsubs, read at
	// Start: nread; unreadable: nbroken, and then never written), the
	// VAPID key and its sender (made at first need), and the sends in
	// flight, each until it has finished (nsends, joined through nwg);
	// nclosed: Close has begun, and none starts.
	nmu       sync.Mutex
	nsubs     subsMap
	nread     bool
	nbroken   bool
	nkey      *webpush.Key
	nsender   Sender
	nsends    map[*sendJob]struct{}
	nclosed   bool
	nwg       sync.WaitGroup
	newSender func(*webpush.Key) (Sender, error)
	writeSubs func(path string, b []byte) error
	// nbackoff and nbackoffMax space a send's retries; ntestWait
	// bounds pneu phone test's send; nwindow is NotifyWindow.
	nbackoff, nbackoffMax, ntestWait, nwindow time.Duration

	// The ledgers (ledger.go), under nmu: buzzed.json (bled) and sick.json
	// (sled), each read at Start (bread, sread) and, unread, never
	// written; writeLedger writes either (writeAtomic outside tests).
	bled        []buzzEntry
	bread       bool
	sled        sickLedger
	sread       bool
	writeLedger func(path string, b []byte) error
	// What buzzes (buzz.go): mail reads a notification's message;
	// accounts, if set, are the configured accounts sick.json is held to.
	// bmu orders the queue Arrived and AccountStatus fill and the
	// dispatcher empties (bq, the arrivals; bstates, each account's
	// observations in order; bdrop, arrivals past MaxBuzzQueue; bbusy,
	// while a dispatch runs), and each account's last observed state
	// (blast), its generation (sgen) and the start of its failure run
	// (bfail); it is never held with another lock. wakeGen moves on under
	// nmu at each wake; queued work carries the one it was queued in.
	mail     func(ctx context.Context, account, id string) (web.Buzz, error)
	accounts []string
	bmu      sync.Mutex
	bq       []arrival
	bstates  map[string][]sickObs
	blast    map[string]Sickness
	sgen     map[string]*atomic.Uint64
	bfail    map[string]time.Time
	wakeGen  atomic.Uint64
	bdrop    int
	bbusy    bool
	bkick    chan struct{}
}

type selfInfo struct {
	node string
	user int64
}

// New is a stopped Server with no phones; Start loads and serves.
func New(cfg Config) *Server {
	s := &Server{
		api: cfg.API, port: cfg.Port, store: cfg.Store,
		lease: Lease, renewBelow: RenewBelow, sweep: Sweep, reconcile: Reconcile, closeWait: CloseWait,
		refreshEvery: RefreshEvery, refreshBelow: RefreshBelow, backoffMin: BackoffMin, backoffMax: BackoffMax,
		certTimeout: tailscale.CertTimeout, lockWait: daemonLockWait, joinWait: JoinWait,
		maxConns: MaxConns, maxPerNode: MaxPerNode, maxRenewals: MaxRenewals,
		now:         func() time.Time { return time.Now().Round(0) },
		clock:       peer.SystemClock(),
		listen:      net.Listen,
		writeFile:   writeAtomic,
		file:        File{Phones: []Record{}},
		state:       control.PhoneStarting,
		tries:       map[string]*tries{},
		attempts:    map[string]*attempt{},
		lost:        map[string]lostPairing{},
		lns:         map[netip.Addr]*boundListener{},
		pending:     map[*conn]struct{}{},
		conns:       map[*conn]struct{}{},
		bySource:    map[netip.Addr]int{},
		clear:       map[string]string{},
		continued:   map[string]string{},
		writeResets: writeAtomic,
		rkick:       make(chan struct{}, 1),
		ckick:       make(chan struct{}, 1),
		stop:        make(chan struct{}),
		closeDone:   make(chan struct{}),
		closeWork:   make(chan struct{}),
		nsubs:       subsMap{},
		nsends:      map[*sendJob]struct{}{},
		writeSubs:   writeAtomic,
		nbackoff:    sendBackoffMin, nbackoffMax: sendBackoffMax, ntestWait: control.NotifyTimeout - 3*time.Second, nwindow: NotifyWindow,
		writeLedger: writeAtomic,
		mail:        cfg.Mail,
		accounts:    cfg.Accounts,
		bstates:     map[string][]sickObs{},
		blast:       map[string]Sickness{},
		sgen:        map[string]*atomic.Uint64{},
		bfail:       map[string]time.Time{},
		bkick:       make(chan struct{}, 1),
	}
	s.newSender = cfg.NewSender
	if s.newSender == nil {
		contact := cfg.Contact
		s.newSender = func(k *webpush.Key) (Sender, error) {
			return webpush.New(webpush.Options{Key: k, Contact: contact, Now: s.now})
		}
	}
	protos := new(http.Protocols)
	protos.SetHTTP1(true)
	protos.SetHTTP2(true) // a browser chooses
	s.hs = &http.Server{
		Handler:   s.track(cfg.Handler(s), cfg.Refuse),
		Protocols: protos,
		// OPTIONS * goes to the handler, which refuses it through the
		// phone's policy writer, instead of net/http answering it (Q8).
		DisableGeneralOptionsHandler: true,
		HTTP2:                        &http.HTTP2Config{MaxConcurrentStreams: maxStreams},
		ReadHeaderTimeout:            10 * time.Second,
		ReadTimeout:                  30 * time.Second,
		WriteTimeout:                 WriteTimeout,
		IdleTimeout:                  IdleTimeout,
		MaxHeaderBytes:               32 << 10,
		ConnContext: func(ctx context.Context, nc net.Conn) context.Context {
			if c := asConn(nc); c != nil {
				return context.WithValue(ctx, connKey{}, c)
			}
			return ctx
		},
		ConnState: func(nc net.Conn, st http.ConnState) {
			if st == http.StateClosed || st == http.StateHijacked {
				if c := asConn(nc); c != nil {
					c.markServed()
				}
			}
		},
		ErrorLog: log.New(logWriter{}, "", 0),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

// logWriter takes net/http's own messages. Some carry the peer's bytes (a
// bad HTTP/2 preface is quoted in its error), so only a fixed category is
// logged, never the message (review T6). The connection isn't named:
// net/http's line is the only place it appears, beside those bytes.
type logWriter struct{}

func (logWriter) Write(b []byte) (int, error) {
	cat := "an HTTP error on a phone connection"
	switch {
	case bytes.Contains(b, []byte("panic")):
		cat = "a request handler panicked (net/http recovered it)"
	case bytes.HasPrefix(b, []byte("http2:")):
		cat = "an HTTP/2 protocol error on a phone connection"
	case bytes.Contains(b, []byte("TLS")):
		cat = "a TLS error on a phone connection"
	}
	log.Printf("phone: %s (net/http's details withheld)", cat)
	return len(b), nil
}

// handshakeCategory is a failed handshake in fixed words: crypto/tls's
// errors can quote the ClientHello (an ALPN list, say), so they are never
// logged (review T6).
func handshakeCategory(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, errSNI):
		return "a handshake for another name"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "the handshake timed out"
	case errors.Is(err, io.EOF), errors.Is(err, net.ErrClosed), errors.Is(err, io.ErrUnexpectedEOF):
		return "closed during the handshake"
	}
	return "the handshake failed"
}

// ---- panics ---------------------------------------------------------------

// contain stops a panic in the phone listener from reaching the daemon:
// it is logged, and the listener closes (fail closed: no phone served
// until a restart), while mail goes on. Deferred at the top of every
// goroutine this package starts and of every method the control socket
// calls; net/http recovers its own handler goroutines. No lock is held
// past a panic (every one is released by a defer), so Close can run.
func (s *Server) contain(where string) {
	if r := recover(); r != nil {
		log.Printf("phone: panic in %s: %v\n%s; the phone listener stops", where, r, debug.Stack())
		go s.Close()
	}
}

// errInternal answers a call that panicked.
var errInternal = errors.New("phone: internal error; the phone listener has stopped")

// containErr is contain for a method that returns an error: the panic
// becomes one, so the control socket answers it.
func (s *Server) containErr(where string, err *error) {
	if r := recover(); r != nil {
		log.Printf("phone: panic in %s: %v\n%s; the phone listener stops", where, r, debug.Stack())
		*err = errInternal
		go s.Close()
	}
}

// at is a test's injection point.
func (s *Server) at(where string) {
	if s.inject != nil {
		s.inject(where)
	}
}

// goLocked starts one of the server's goroutines, contained; under mu,
// with closed checked by the caller, so none starts once Close has begun
// waiting for them.
func (s *Server) goLocked(where string, fn func()) {
	s.wg.Go(func() {
		defer s.contain(where)
		fn()
	})
}

// ---- life -------------------------------------------------------------------

// Start takes daemon.lock (the commands' only proof there's no daemon;
// held until Close has joined everything), reads the pairing counts and
// the current generation, and only then serves reloads and starts
// following tailscaled and the certificate (the initialization barrier,
// review T1: a reload before it is refused, so it can't meet an empty
// ledger). Without the lock nothing runs.
func (s *Server) Start() (err error) {
	defer func() {
		if err != nil {
			s.failed.Store(true)
		}
	}()
	defer s.containErr("start", &err)
	ctx, cancel := context.WithTimeout(context.Background(), s.lockWait)
	lock, err := s.store.LockDaemon(ctx)
	cancel()
	if err != nil {
		return err
	}
	if !s.holdLock(lock) {
		lock.Unlock()
		return errors.New("phone: closed")
	}
	if s.afterLock != nil {
		s.afterLock()
	}
	s.loadTries()
	s.loadSubs()
	s.loadLedgers()
	s.loadResets()
	f, err := s.store.Load()
	switch {
	case errors.Is(err, ErrNoPhones):
	case err != nil:
		// Not started, and daemon.lock let go (review U2): a later reload
		// would take the generation it couldn't read as new, and count an
		// exhausted code's tries from zero. A restart, once phones.json
		// reads, reads it as the first generation, where a pairing the
		// ledger doesn't hold is over.
		s.releaseAfterFailedStart()
		return fmt.Errorf("phone: %w; no phone listener until pneu restarts with it readable", err)
	default:
		if _, err := s.apply(f, true); err != nil {
			log.Printf("phone: %v", err)
		}
	}
	if !s.markStarted() {
		return errors.New("phone: closed")
	}
	if err := s.pruneSubs(s.closeWait); err != nil {
		log.Printf("phone: notifications: %v", err)
	}
	if err := s.pruneResets(); err != nil {
		log.Printf("phone: resets: %v", err)
	}
	s.recoverSubs()
	return nil
}

func (s *Server) holdLock(lock *DaemonLock) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.lock = lock
	return true
}

// Off reports that Start failed: this daemon runs no phone listener, and
// the control commands answer phones off (review V5).
func (s *Server) Off() bool { return s.failed.Load() }

// releaseAfterFailedStart lets daemon.lock go after a start that read
// nothing; the Server stays unstarted, so it serves nothing.
func (s *Server) releaseAfterFailedStart() {
	if lock := s.dropLock(); lock != nil {
		lock.Unlock()
	}
}

// markStarted opens the barrier and starts the loops, under mu, so Close
// either sees them started or stops them from starting.
func (s *Server) markStarted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.started = true
	s.goLocked("reconcile", s.reconcileLoop)
	s.goLocked("certificate", s.certLoop)
	s.goLocked("sweep", s.sweepLoop)
	s.goLocked("notifications", s.buzzLoop)
	return true
}

// errClosing: the listener is shutting down.
var errClosing = errors.New("phone: the listener is shutting down")

// guard runs a control-socket call so that shutdown can drain it within
// its bound (review U3): the call returns at once once Close has begun,
// whatever fn is waiting on (a stalled pairing write, say), so the
// control socket's own Close, and the mail shutdown behind it, never wait
// on the phone; and Close's join waits for fn itself, within its bound.
func (s *Server) guard(fn func() error) error {
	_, err := guarded(s, func() (struct{}, error) { return struct{}{}, fn() })
	return err
}

// guarded is guard for a call with a value: the value and the error come
// back together, through the channel, so a caller that has gone on at
// Close never reads what the call still writes.
func guarded[T any](s *Server, fn func() (T, error)) (T, error) {
	var zero T
	if !s.enterControl() {
		return zero, errClosing
	}
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer s.ctl.Done()
		var res result
		panicked := false
		// A panic's answer is in done before its Close starts, so the
		// caller hears "internal error", not the shutdown it caused.
		defer func() {
			done <- res
			if panicked {
				go s.Close()
			}
		}()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("phone: panic in control call: %v\n%s; the phone listener stops", r, debug.Stack())
				res = result{zero, errInternal}
				panicked = true
			}
		}()
		res.v, res.err = fn()
	}()
	select {
	case res := <-done:
		return res.v, res.err
	case <-s.ctx.Done():
		select {
		case res := <-done:
			return res.v, res.err
		default:
			return zero, errClosing
		}
	}
}

func (s *Server) enterControl() bool {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if s.closing {
		return false
	}
	s.ctl.Add(1)
	return true
}

// running: past the barrier and not closing.
func (s *Server) running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started && !s.closed
}

// Close stops listening, cancels the listener's own I/O, closes every
// phone connection, joins every admission, admitted handler and control
// call and fences the pairing file and resets.json, all within joinWait
// of entering it (review T3, U3), and only then releases daemon.lock.
// Past the bound it keeps the lock and returns ErrCloseTimeout: the
// process is exiting, and the kernel releases the flock only once no
// thread of it is left to write. Every caller waits for the same
// completion. pneu's shutdown runs it beside the mail's, so neither waits
// on the other.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		defer close(s.closeDone)
		defer func() {
			if r := recover(); r != nil {
				log.Printf("phone: panic while closing: %v\n%s; daemon.lock stays held until pneu exits", r, debug.Stack())
				s.closeErr = errors.New("phone: internal error while closing")
			}
		}()
		s.closeErr = s.shutdown()
	})
	<-s.closeDone
	return s.closeErr
}

// ErrCloseTimeout: Close's bound ran out before everything finished;
// daemon.lock stays held until the process exits.
var ErrCloseTimeout = errors.New("phone: shutdown ran past its bound; daemon.lock is held until pneu exits")

func (s *Server) shutdown() error {
	deadline := time.Now().Add(s.joinWait)
	// Signalled before any lock that a stalled call could hold (V4): the
	// control entry and every guarded call see it at once.
	s.cmu.Lock()
	s.closing = true
	s.cmu.Unlock()
	s.cancel()
	joined := make(chan bool, 1)
	go func() {
		defer close(s.closeWork)
		defer s.contain("close")
		joined <- s.closeAll(deadline)
	}()
	ok := false
	select {
	case ok = <-joined:
	case <-time.After(time.Until(deadline)):
	}
	if s.afterClose != nil {
		s.afterClose()
	}
	if !ok {
		log.Printf("phone: not everything finished within %v; daemon.lock stays held until pneu exits", s.joinWait)
		return ErrCloseTimeout
	}
	if lock := s.dropLock(); lock != nil {
		lock.Unlock()
	}
	return nil
}

// closeAll is shutdown's work after the signal, which may block on a
// stalled holder of mu or pmu: shutdown bounds it, and only its true
// lets daemon.lock go.
func (s *Server) closeAll(deadline time.Time) bool {
	s.at("close")
	drop := s.beginClose()
	close(s.stop)
	for _, c := range drop {
		c.Close()
	}
	if !s.fence(deadline) {
		s.hs.Close()
		// Shutdown has given up (lock kept); fenced once the writer lets go.
		s.pmu.Lock()
		s.ledgerOff = true
		s.pmu.Unlock()
		s.rmu.Lock()
		s.roff = true
		s.rmu.Unlock()
		return false
	}
	select {
	case <-waitChan(&s.wg):
	case <-time.After(time.Until(deadline)):
		s.hs.Close()
		return false
	}
	s.hs.Close()
	if !s.closeSends(deadline) {
		return false
	}
	return s.join(deadline)
}

// waitChan is wg.Wait as a channel.
func waitChan(wg *sync.WaitGroup) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	return done
}

func (s *Server) beginClose() []*conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed, s.ready, s.pair = true, false, nil
	for a, bl := range s.lns {
		bl.Close()
		delete(s.lns, a)
	}
	return s.revokeLocked(func(*conn) bool { return true })
}

func (s *Server) dropLock() *DaemonLock {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock := s.lock
	s.lock = nil
	return lock
}

// join waits, until deadline, for every admission and guarded control
// call to end and every connection to finish (its handlers returned). It
// reports whether all of it happened.
func (s *Server) join(deadline time.Time) bool {
	ok := true
	for _, wg := range []*sync.WaitGroup{&s.adm, &s.ctl} {
		select {
		case <-waitChan(wg):
		case <-time.After(time.Until(deadline)):
			ok = false
		}
	}
	for ok && !s.registryEmpty() {
		if time.Now().After(deadline) {
			ok = false
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return ok
}

// fence closes the pairing file and resets.json to this process, before
// anything is waited on: nothing here writes either again, whatever still
// runs. False if a stalled writer holds pmu or rmu past the deadline.
func (s *Server) fence(deadline time.Time) bool {
	for _, f := range []struct {
		mu  *sync.Mutex
		off *bool
	}{{&s.pmu, &s.ledgerOff}, {&s.rmu, &s.roff}} {
		for !f.mu.TryLock() {
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(5 * time.Millisecond)
		}
		*f.off = true
		f.mu.Unlock()
	}
	return true
}

func (s *Server) registryEmpty() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending) == 0 && len(s.conns) == 0
}

// Reload is the control socket's phones-reload: load phones.json, require
// it to be exactly generation gen with hash hash, make it live, and return
// once every connection it revoked, and every connection revoked before
// it that hasn't finished yet (review T2), is finished: closed, and every
// handler admitted on it returned, connections still in their handshake
// included. The caller (pneu phone) holds phones.lock, so the file can't
// move under it.
func (s *Server) Reload(gen uint64, hash string) error {
	return s.guard(func() error { return s.reload(gen, hash) })
}

func (s *Server) reload(gen uint64, hash string) error {
	if !s.running() {
		return errors.New("phone: the listener isn't running, or is still starting")
	}
	f, err := s.store.Load()
	if err != nil {
		return err
	}
	if f.Generation != gen || f.Hash != hash {
		return fmt.Errorf("phones.json is at generation %d, not %d", f.Generation, gen)
	}
	wait, err := s.apply(f, false)
	if werr := s.awaitFinished(wait); werr != nil {
		return werr
	}
	// A removed or re-paired phone's subscriptions are deleted, and its
	// send cancelled and joined, before the ack (docs/phone.md,
	// "Revocation", 3 and 4).
	if perr := s.pruneSubs(s.closeWait); perr != nil {
		return perr
	}
	if perr := s.pruneResets(); perr != nil {
		return perr
	}
	return err
}

// apply makes f live, never going back a generation. It revokes and
// closes the connections, registered or still being admitted, of every
// record it removed or changed (but for a pairing that completed), and of
// every record if the name to serve is no longer the certificate's; and
// returns every revoked connection not yet finished, for the caller to
// wait on. A pairing record new to the daemon gets its counts written
// before this returns (pairing.go); at start, one with none is over.
func (s *Server) apply(f Snapshot, starting bool) ([]*conn, error) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	drop, wait, err := s.swapGeneration(f)
	if err != nil {
		return nil, err
	}
	for _, c := range drop {
		log.Printf("phone %s: removed, changed or renamed; closing its connection from %s", c.name, c.remote.Addr())
		c.Close()
	}
	err = s.noteCodesLocked(starting)
	s.kickReconcile()
	s.kickCert()
	if err == nil {
		s.mu.Lock()
		names := s.interruptedLocked()
		s.mu.Unlock()
		if len(names) > 0 {
			// The generation is live; these pairings can't finish.
			err = &control.InterruptedError{Names: names}
		}
	}
	return wait, err
}

func (s *Server) swapGeneration(f Snapshot) (drop, wait []*conn, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.at("apply")
	if f.Generation < s.file.Generation || f.Generation == s.file.Generation && f.Hash != s.hash {
		return nil, nil, fmt.Errorf("phones.json generation %d is behind the live %d", f.Generation, s.file.Generation)
	}
	s.file, s.hash = f.File.clone(), f.Hash
	s.dropAttemptsLocked()
	for _, m := range []map[string]string{s.clear, s.continued} {
		for name, session := range m {
			if r := s.file.Lookup(name); r == nil || r.State != Paired || !equalHex(r.Session, session) {
				delete(m, name)
			}
		}
	}
	for c := range s.allLocked() {
		if r := s.file.Lookup(c.name); c.verified && r != nil && !c.revoked && completes(c.rec, *r) {
			c.rec = *r
		}
	}
	// A new name, or no consent: the old name is served no more, from
	// now (Q6). Host, GetCertificate and Identify all read the pair.
	renamed := s.pair != nil && (s.file.Consent == nil || s.file.Consent.Domain != s.pair.Domain)
	if renamed {
		log.Printf("phone: the consented name changed; no longer serving %s", s.pair.Domain)
		s.pair, s.certErr, s.ready = nil, "", false
		s.state = control.PhoneStarting
		if s.file.Consent == nil {
			s.state = control.PhoneNoConsent
		}
		for a, bl := range s.lns {
			bl.Close()
			delete(s.lns, a)
		}
	}
	if s.file.Consent != nil && s.state == control.PhoneNoConsent {
		s.state = control.PhoneStarting // until reconcile says otherwise
	}
	drop = s.revokeLocked(func(c *conn) bool {
		if renamed || !c.verified {
			return renamed
		}
		r := s.file.Lookup(c.name)
		return r == nil || !sameRecord(*r, c.rec)
	})
	for c := range s.allLocked() {
		if c.revoked {
			wait = append(wait, c)
		}
	}
	return drop, wait, nil
}

// allLocked is every connection, being admitted or registered.
func (s *Server) allLocked() func(yield func(*conn) bool) {
	return func(yield func(*conn) bool) {
		for _, set := range []map[*conn]struct{}{s.pending, s.conns} {
			for c := range set {
				if !yield(c) {
					return
				}
			}
		}
	}
}

// completes reports whether next is prev's pairing completed: the same
// phone, node and added time, now paired. Its connections carry on as the
// paired record (the cookie, which they don't hold yet, is still needed
// for anything but Continue), so the phone's Continue doesn't meet a
// connection closed under it. Any other change closes them.
func completes(prev, next Record) bool {
	return prev.State == Pairing && next.State == Paired && prev.Name == next.Name && prev.Node == next.Node && prev.Added.Equal(next.Added)
}

// revokeLocked marks every connection, registered or being admitted,
// matching drop as revoked (no request passes Identify from here on, no
// handshake gets the certificate) and returns them to close outside the
// lock.
func (s *Server) revokeLocked(drop func(*conn) bool) []*conn {
	var out []*conn
	for c := range s.allLocked() {
		if !c.revoked && drop(c) {
			c.revoked = true
			out = append(out, c)
		}
	}
	return out
}

// awaitFinished waits until each connection is finished, bounded by
// closeWait. A timeout is an error, never an acknowledgment; the
// connections stay tracked (and revoked), so the next reload waits for
// them again.
func (s *Server) awaitFinished(cs []*conn) error {
	deadline := time.After(s.closeWait)
	for _, c := range cs {
		select {
		case <-c.finished:
		case <-deadline:
			return fmt.Errorf("phone %s: a connection or request still running after %v", c.name, s.closeWait)
		}
	}
	return nil
}

// liveLocked: a record admits its node while paired, or while its code or
// an attempt made with it may still be used.
func (s *Server) liveLocked(r Record) bool {
	return r.State == Paired || s.now().Before(r.Expires.Add(AttemptTTL))
}

// domainLocked is the name to serve: the consented one, while tailscaled
// still lists it; "" otherwise.
func (s *Server) domainLocked() string {
	if c := s.file.Consent; c != nil && slices.Contains(s.domains, c.Domain) {
		return c.Domain
	}
	return ""
}

// State is phone-state: listening (with the name served, only once a
// listener is installed for it), or the closed reason it isn't.
func (s *Server) State() (state, domain string) {
	defer s.contain("state")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == control.PhoneListening && s.pair != nil {
		return s.state, s.pair.Domain
	}
	if s.state == control.PhoneListening {
		return control.PhoneStarting, ""
	}
	return s.state, ""
}

// Reset is phone-reset: the pairing's reset count advanced and written
// to resets.json, which the shell's check-in answers from then on, and
// only once that is written, Clear-Site-Data ("cache", "storage") armed
// for the phone's next navigation with its session, held in memory until
// then or a restart. A write that fails changes nothing and arms nothing,
// unless the file reads back with the new count: then the count is live
// and the clear armed, and the outcome is unknown, since the write's
// durability is. It signs nothing out and closes no connection: the
// cookie is kept; pneu phone remove revokes it.
func (s *Server) Reset(name string) error {
	var writing atomic.Bool
	err := s.guard(func() error { return s.reset(name, &writing) })
	switch {
	case errors.Is(err, errClosing), errors.Is(err, errInternal) && writing.Load():
		// The write may still have been made.
		return fmt.Errorf("%w (%w)", control.ErrOutcomeUnknown, err)
	}
	return err
}

// reset sets writing as it begins the write: a panic from then on may
// follow a count on disk.
func (s *Server) reset(name string, writing *atomic.Bool) error {
	if !s.running() {
		return errors.New("phone: the listener isn't running, or is still starting")
	}
	s.rmu.Lock()
	defer s.rmu.Unlock()
	s.at("reset")
	next, want, err := s.nextReset(name)
	if err != nil {
		return err
	}
	unknown := false
	writing.Store(true)
	if err := s.writeResetsRLocked(next); err != nil {
		if errors.Is(err, errResetsOff) {
			return err
		}
		back, ok := s.readBackResets()
		if !ok || back[name] != want {
			return errResetsWrite
		}
		next, unknown = back, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resets = next
	if r := s.file.Lookup(name); r == nil || r.State != Paired || !equalHex(r.Session, want.Session) {
		return fmt.Errorf("%s was removed or paired again meanwhile; nothing was reset", name)
	}
	s.armLocked(name, want.Session)
	if unknown {
		log.Printf("phone %s: reset; %s holds the new count, but its write reported an error, so whether it is on disk to stay isn't known", name, ResetsFile)
		return fmt.Errorf("%w (%s holds the reset, but its write reported an error; running the reset again is safe)", control.ErrOutcomeUnknown, ResetsFile)
	}
	log.Printf("phone %s: reset; its cache and storage clear at its next visit", name)
	return nil
}

// nextReset is the live set with name's count advanced, and that entry,
// taken under mu; the caller holds rmu.
func (s *Server) nextReset(name string) (resetsMap, resetEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.file.Lookup(name)
	if r == nil || r.State != Paired {
		return nil, resetEntry{}, fmt.Errorf("no paired phone named %s", name)
	}
	if s.rbroken || s.roff {
		return nil, resetEntry{}, errResetsOff
	}
	next := s.liveResetsLocked()
	e := next[name]
	if e.Count >= MaxResets-1 {
		return nil, resetEntry{}, fmt.Errorf("%s has been reset as often as pneu counts; pneu phone remove %s, then add it again", name, name)
	}
	want := resetEntry{Session: r.Session, Count: e.Count + 1}
	next[name] = want
	return next, want, nil
}

// ArmClearSite arms Clear-Site-Data for id's next navigation with its
// session, as Reset does: pairing's handoff exchange, the first time it
// hands this pairing's session to a browser that doesn't carry it yet. It
// arms a pairing at most once while its record is live; an arm not yet
// taken stays armed, so an exchange whose 303 was lost is still cleared
// by the next.
func (s *Server) ArmClearSite(id web.PhoneID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.file.Lookup(id.Name)
	if !id.Paired || r == nil || r.State != Paired || !equalHex(r.Session, id.Session) {
		return
	}
	if done, ok := s.continued[id.Name]; ok && equalHex(done, r.Session) {
		return
	}
	s.continued[id.Name] = r.Session
	s.armLocked(id.Name, r.Session)
}

// armLocked is the one in-memory flag TakeClearSite takes, for the
// pairing with session alone; under mu.
func (s *Server) armLocked(name, session string) { s.clear[name] = session }

// Woke is the wake callback's (internal/wake; review U1): the machine
// slept, so every lease and pairing timer stood still while the wall
// clock ran. Every connection admitted before the wake is revoked and
// closed (a phone reconnects through whois), and every pairing in
// progress ends (pneu phone add again): its ten minutes were counted on
// the stopped clock.
func (s *Server) Woke(asleep time.Duration) {
	defer s.contain("wake")
	if !s.running() {
		return
	}
	drop := s.revokeAll()
	for _, c := range drop {
		c.Close()
	}
	ended := s.endPairings()
	pending := s.wakeSends()
	s.dropQueued()
	log.Printf("phone: woke after %v asleep; closed %d connection(s), ended %d pairing(s), discarded %d pending notification subscription(s)", asleep.Round(time.Second), len(drop), ended, pending)
	s.kickReconcile()
	s.kickCert()
}

func (s *Server) revokeAll() []*conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revokeLocked(func(*conn) bool { return true })
}

// TakeClearSite reports, once, that a reset or pairing's handoff exchange
// armed id's phone for id's session.
func (s *Server) TakeClearSite(id web.PhoneID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.clear[id.Name]
	if !id.Paired || !ok || !equalHex(session, id.Session) {
		return false
	}
	delete(s.clear, id.Name)
	return true
}

// Host is the exact Host the listener answers to: the certificate's name,
// with the port unless it is 443; "" while it serves nothing.
func (s *Server) Host() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != control.PhoneListening || s.pair == nil {
		return ""
	}
	if s.port == 443 {
		return s.pair.Domain
	}
	return net.JoinHostPort(s.pair.Domain, strconv.Itoa(s.port))
}

// ---- tailscaled and the certificate ----------------------------------------

func (s *Server) kickReconcile() {
	select {
	case s.rkick <- struct{}{}:
	default:
	}
}

func (s *Server) kickCert() {
	select {
	case s.ckick <- struct{}{}:
	default:
	}
}

func (s *Server) reconcileLoop() {
	t := time.NewTicker(s.reconcile)
	defer t.Stop()
	var last string
	for {
		if msg := s.reconcileOnce(); msg != last {
			if msg != "" {
				log.Print(msg)
			}
			last = msg
		}
		select {
		case <-s.stop:
			return
		case <-t.C:
		case <-s.rkick:
		}
	}
}

// reconcileOnce reads tailscaled's status and decides whether the listener
// is ready to serve; binds this node's tailnet addresses while it is, and
// closes everything (listeners and connections) when it isn't, or on
// addresses it no longer has. It says listening only once a listener is
// installed (else bind-failed). It returns a problem worth logging once,
// "" when all is well.
func (s *Server) reconcileOnce() string {
	ctx, cancel := context.WithTimeout(s.ctx, tailscale.CallTimeout)
	st, err := s.api.Status(ctx)
	cancel()

	drop, bind, domain, ok := s.reconcileState(st, err)
	if !ok {
		return ""
	}
	for _, c := range drop {
		log.Printf("phone %s: closing its connection from %s", c.name, c.remote.Addr())
		c.Close()
	}
	if domain != "" {
		s.kickCert()
	}
	var bindErr error
	for _, a := range bind {
		ln, err := s.listen("tcp", net.JoinHostPort(a.String(), strconv.Itoa(s.port)))
		if err != nil {
			bindErr = err // a fresh address may not be assigned yet; the next pass retries
			continue
		}
		bl := &boundListener{Listener: ln, s: s, addr: a, host: ln.Addr().String(), ready: make(chan net.Conn), done: make(chan struct{})}
		if !s.install(bl) {
			ln.Close()
			continue
		}
		log.Printf("phone: listening on %s", bl.host)
	}
	switch state := s.settle(bindErr); state {
	case control.PhoneListening:
		if bindErr != nil {
			return fmt.Sprintf("phone: %v; retrying", bindErr)
		}
		return ""
	case control.PhoneTailscaleDown:
		if err != nil {
			return fmt.Sprintf("phone: tailscale unavailable (%v); not listening", err)
		}
		return "phone: tailscale isn't running; not listening"
	case control.PhoneBindFailed:
		return fmt.Sprintf("phone: not listening: %v; retrying", bindErr)
	default:
		return "phone: not listening: " + state
	}
}

// reconcileState is reconcileOnce's decision, under mu: the state, the
// listeners to close, the connections to close, the addresses to bind.
func (s *Server) reconcileState(st tailscale.Status, err error) (drop []*conn, bind []netip.Addr, domain string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.at("reconcile")
	if s.closed {
		return nil, nil, "", false
	}
	want := map[netip.Addr]bool{}
	up := err == nil && st.BackendState == tailscale.Running && st.Self.StableID != "" && st.Self.UserID != 0
	if up {
		s.self = &selfInfo{node: st.Self.StableID, user: st.Self.UserID}
		s.domains = slices.Clone(st.CertDomains)
	} else {
		s.self, s.domains = nil, nil
	}
	domain = s.domainLocked()
	if s.pair != nil && (s.pair.Domain != domain || !s.now().Before(s.pair.NotAfter)) {
		if !s.now().Before(s.pair.NotAfter) {
			s.certErr = control.PhoneCertExpired
			log.Printf("phone: the certificate for %s expired; not listening", s.pair.Domain)
		}
		s.pair = nil
	}
	s.ready = false
	switch {
	case !up:
		s.state = control.PhoneTailscaleDown
	case len(s.domains) == 0:
		s.state = control.PhoneNoCertName
	case domain == "":
		s.state = control.PhoneNoConsent
	case s.pair == nil && s.certErr != "":
		s.state = s.certErr
	case s.pair == nil:
		s.state = control.PhoneStarting
	default:
		s.ready = true
		for _, a := range st.Self.TailscaleIPs {
			a = a.Unmap()
			// Never a wildcard: only this node's own addresses.
			if a.IsValid() && !a.IsUnspecified() && !a.IsMulticast() {
				want[a] = true
			}
		}
	}
	for a, bl := range s.lns {
		if !want[a] {
			bl.Close()
			delete(s.lns, a)
			log.Printf("phone: stopped listening on %s", bl.host)
		}
	}
	if s.ready {
		// Listening only once a listener is installed for this name.
		s.state = control.PhoneStarting
		if len(s.lns) > 0 {
			s.state = control.PhoneListening
		}
	}
	drop = s.revokeLocked(func(c *conn) bool {
		if !want[c.local] || s.pair == nil || c.domain != "" && c.domain != s.pair.Domain {
			return true
		}
		if !c.verified {
			return false
		}
		r := s.file.Lookup(c.name)
		return r == nil || !s.liveLocked(*r)
	})
	for a := range want {
		if s.lns[a] == nil {
			bind = append(bind, a)
		}
	}
	return drop, bind, domain, true
}

// install makes bl live and starts its goroutines, under mu, unless the
// listener closed or stopped being ready meanwhile.
func (s *Server) install(bl *boundListener) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.ready {
		return false
	}
	s.lns[bl.addr] = bl
	s.state = control.PhoneListening
	s.goLocked("accept", bl.run)
	s.wg.Go(func() { s.hs.Serve(bl) })
	return true
}

// settle is the state after a reconcile's binds: bind-failed when ready
// but nothing is bound.
func (s *Server) settle(bindErr error) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready && len(s.lns) == 0 && bindErr != nil {
		s.state = control.PhoneBindFailed
	}
	return s.state
}

// certLoop keeps a certificate for the consented name: asked for when
// there is none for it, daily, and when the one held has under
// refreshBelow left; after a failure not again for a backoff from
// backoffMin doubling to backoffMax. A failed refresh keeps a still-valid
// pair. Never in a handshake. It schedules from the expiry fetch
// validated, never from s.pair, which reconcile may clear meanwhile (Q3).
func (s *Server) certLoop() {
	var backoff time.Duration
	var nextTry, lastOK time.Time
	var lastDomain string
	for {
		select {
		case <-s.stop:
			return
		default:
		}
		domain, need := s.certNeed()
		if domain != lastDomain {
			// Retry state is the name's: a new name starts fresh (U6).
			backoff, nextTry, lastOK, lastDomain = 0, time.Time{}, time.Time{}, domain
		}
		now := s.now()
		need = need || domain != "" && now.Sub(lastOK) >= s.refreshEvery
		if need && !now.Before(nextTry) {
			res, notAfter := s.fetch(domain)
			if s.afterFetch != nil {
				s.afterFetch()
			}
			now = s.now()
			switch {
			case res == fetchStale:
				// The name changed while asking: ask again for the new one.
			case res == fetchOK && notAfter.Sub(now) >= s.refreshBelow:
				backoff, nextTry, lastOK = 0, time.Time{}, now
			default:
				// A failure, or a pair already short (tailscaled couldn't
				// renew it): kept if valid, asked for again later, never in
				// a loop.
				if res == fetchOK {
					lastOK = now
				}
				backoff = min(max(backoff*2, s.backoffMin), s.backoffMax)
				nextTry = now.Add(backoff)
			}
			s.kickReconcile()
			continue
		}
		wait := s.reconcile
		if need {
			wait = min(wait, nextTry.Sub(now))
		}
		t := time.NewTimer(wait)
		select {
		case <-s.stop:
			t.Stop()
			return
		case <-t.C:
		case <-s.ckick:
			t.Stop()
		}
	}
}

func (s *Server) certNeed() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	domain := s.domainLocked()
	return domain, domain != "" && (s.pair == nil || s.pair.Domain != domain || s.pair.NotAfter.Sub(s.now()) < s.refreshBelow)
}

type fetchResult int

const (
	fetchOK     fetchResult = iota
	fetchFailed             // its reason code recorded
	fetchStale              // the name changed meanwhile
)

// fetch asks tailscaled for domain's pair and makes it the one served if
// it passes ParsePair and the name is still the one to serve. It returns
// the validated leaf's expiry with fetchOK.
func (s *Server) fetch(domain string) (fetchResult, time.Time) {
	ctx, cancel := context.WithTimeout(s.ctx, s.certTimeout)
	b, err := s.api.Cert(ctx, domain, MinValidity)
	cancel()
	var p Pair
	if err == nil {
		p, err = ParsePair(b, domain, s.now())
	}
	clear(b)
	code := ""
	switch {
	case err == nil:
	case errors.Is(err, tailscale.ErrCertDenied):
		code = control.PhoneCertDenied
	case errors.Is(err, errCertInvalid):
		code = control.PhoneCertInvalid
	default:
		code = control.PhoneCertFailed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.domainLocked() != domain || s.closed {
		// Asked for a name no longer served: neither outcome is the
		// current name's (U6).
		return fetchStale, time.Time{}
	}
	if code != "" {
		if s.certErr != code {
			log.Printf("phone: certificate for %s: %s (%v)", domain, code, err)
		}
		s.certErr = code
		return fetchFailed, time.Time{}
	}
	if s.pair == nil || !s.pair.NotAfter.Equal(p.NotAfter) {
		log.Printf("phone: certificate for %s, valid until %s", domain, p.NotAfter.UTC().Format(time.RFC3339))
	}
	s.pair, s.certErr = &p, ""
	return fetchOK, p.NotAfter
}

// ---- accepting ---------------------------------------------------------------

// boundListener is one address's listener. Its Accept yields only
// connections that passed whois, finished the handshake and are
// registered.
type boundListener struct {
	net.Listener
	s        *Server
	addr     netip.Addr
	host     string
	ready    chan net.Conn
	done     chan struct{}
	closeOne sync.Once
}

// handshakeTimeout bounds each handshake.
const handshakeTimeout = 10 * time.Second

// run accepts connections. Each takes a place in the bounds (in all and
// for its source address) before anything is asked about it (review T5);
// one over them is closed at once, so a source at its own bound can't
// hold up anyone else's admission. Each admitted one runs on its own, so a
// slow or silent client never holds up the next.
func (bl *boundListener) run() {
	s := bl.s
	for {
		nc, err := bl.Listener.Accept()
		if err != nil {
			select {
			case <-bl.done:
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			log.Printf("phone: accept on %s: %v", bl.host, err)
			time.Sleep(100 * time.Millisecond) // EMFILE and the like
			continue
		}
		c := &conn{Conn: nc, s: s, local: bl.addr, finished: make(chan struct{})}
		if ap, err := netip.ParseAddrPort(nc.RemoteAddr().String()); err == nil {
			c.remote = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
		}
		if !s.reserve(c) {
			nc.Close()
			continue
		}
		s.adm.Add(1)
		go func() {
			defer s.adm.Done()
			defer s.contain("admission")
			bl.admit(c)
		}()
	}
}

// reserve takes c's place in the bounds, as pending, before whois.
func (s *Server) reserve(c *conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	src := c.remote.Addr()
	if s.closed || !c.remote.IsValid() || s.state != control.PhoneListening ||
		len(s.pending)+len(s.conns) >= s.maxConns || s.bySource[src] >= s.maxPerNode {
		return false
	}
	s.pending[c] = struct{}{}
	s.bySource[src]++
	c.held = true
	return true
}

// releaseLocked gives c's place back, once.
func (s *Server) releaseLocked(c *conn) {
	if !c.held {
		return
	}
	c.held = false
	delete(s.pending, c)
	delete(s.conns, c)
	src := c.remote.Addr()
	if s.bySource[src]--; s.bySource[src] <= 0 {
		delete(s.bySource, src)
	}
}

// admit is one reserved connection's way in: whois on the TCP remote
// address before a byte of TLS is read or written, the per-node bound,
// the handshake, registration. Until registration hands the connection to
// the registry, a deferred cleanup owns it: any exit, a panic included,
// closes the socket and gives its place back (review T4).
func (bl *boundListener) admit(c *conn) {
	s := bl.s
	handed := false
	defer func() {
		if !handed {
			c.Close()
			s.abandon(c)
		}
	}()
	s.at("admit")
	if err := s.whoisAtAccept(c); err != nil {
		return
	}
	if s.afterWhois != nil {
		s.afterWhois()
	}
	tc := tls.Server(c, s.tlsConfig(c))
	ctx, cancel := context.WithTimeout(s.ctx, handshakeTimeout)
	err := tc.HandshakeContext(ctx)
	cancel()
	if err == nil {
		err = s.register(c)
	}
	if err != nil {
		if !errors.Is(err, errPhone) {
			log.Printf("phone %s: from %s: %s", c.name, c.remote.Addr(), handshakeCategory(err))
		}
		return
	}
	handed = true // registered: the registry and net/http own it now
	select {
	case bl.ready <- tc:
	case <-bl.done:
		tc.Close()
		c.markServed() // net/http never saw it; nothing else will
	}
}

// abandon ends an admission that never registered: its place given back,
// and finished for any reload or Close waiting on it.
func (s *Server) abandon(c *conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.registered || c.retired {
		return
	}
	c.retired, c.revoked = true, true
	s.releaseLocked(c)
	close(c.finished)
}

// Accept hands net/http connections that are registered.
func (bl *boundListener) Accept() (net.Conn, error) {
	select {
	case c := <-bl.ready:
		return c, nil
	case <-bl.done:
		return nil, net.ErrClosed
	}
}

// Close stops the listener; admissions in flight end unregistered.
func (bl *boundListener) Close() error {
	var err error
	bl.closeOne.Do(func() {
		close(bl.done)
		err = bl.Listener.Close()
	})
	return err
}

func (s *Server) selfSnapshot() *selfInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.self
}

func (s *Server) recordForNode(node string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.file.ByNode(node)
	if r == nil || !s.liveLocked(*r) {
		return Record{}, false
	}
	return *r, true
}

// whoisAtAccept asks tailscaled who is at the remote address and verifies
// the reserved connection only for a live record of that node passing the
// predicate (peer.CheckWhoIs, unchanged) and within the node's bound.
func (s *Server) whoisAtAccept(c *conn) error {
	self := s.selfSnapshot()
	if self == nil {
		return errPhone
	}
	// The lease runs from before the whois that grants it (W2): a
	// suspend while it's asked comes out of the lease.
	asked := s.clock.Now()
	ctx, cancel := context.WithTimeout(s.ctx, tailscale.CallTimeout)
	w, err := s.api.WhoIs(ctx, c.remote)
	cancel()
	if err != nil {
		if !errors.Is(err, tailscale.ErrNoMatch) {
			log.Printf("phone: refused %s: whois: %v", c.remote.Addr(), err)
		}
		return errPhone
	}
	rec, live := s.recordForNode(w.Node.StableID)
	if !live {
		return errPhone // not a phone: nothing logged for every node that knocks
	}
	if err := peer.CheckWhoIs(w, c.remote.Addr(), rec.Node, self.user); err != nil {
		log.Printf("phone %s: refused %s: %v", rec.Name, c.remote.Addr(), err)
		return errPhone
	}
	return s.verify(c, rec, self.user, asked)
}

// verify moves c's reservation to the node, under mu: the record still the
// one whois matched, and the node under its own bound.
func (s *Server) verify(c *conn, rec Record, user int64, asked peer.Instant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.file.Lookup(rec.Name)
	switch {
	case s.closed, c.revoked, cur == nil, !sameRecord(*cur, rec), s.state != control.PhoneListening:
		return errPhone
	case s.countLocked(rec.Node) >= s.maxPerNode:
		log.Printf("phone %s: refused %s: %d connections from it already", rec.Name, c.remote.Addr(), s.maxPerNode)
		return errPhone
	case asked.Add(s.lease).Lapsed(s.clock.Now()):
		// A suspend while whois was asked: no TLS on a stale answer (X2).
		log.Printf("phone %s: refused %s: its whois lease ran out before the handshake", rec.Name, c.remote.Addr())
		return errPhone
	}
	// The lease runs from the whois, not from registration. name and
	// node never change after this; rec does only under mu.
	c.name, c.node, c.rec, c.user, c.lease, c.verified = rec.Name, rec.Node, rec, user, asked.Add(s.lease), true
	return nil
}

// countLocked is how many verified connections node has.
func (s *Server) countLocked(node string) int {
	n := 0
	for c := range s.allLocked() {
		if c.verified && c.node == node {
			n++
		}
	}
	return n
}

// errSNI is a handshake for another name.
var errSNI = errors.New("phone: no certificate for that name")

// tlsConfig is one connection's: TLS 1.3, no client certificate, no
// session tickets (every connection a full handshake, so GetCertificate
// and its SNI check run on each), HTTP/2 or HTTP/1.1.
func (s *Server) tlsConfig(c *conn) *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		SessionTicketsDisabled: !s.tickets,
		NextProtos:             []string{"h2", "http/1.1"},
		GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			p := s.pair
			if c.revoked || !c.verified || p == nil || h.ServerName != p.Domain || !s.now().Before(p.NotAfter) {
				return nil, errSNI
			}
			c.domain = p.Domain
			return &p.Cert, nil
		},
		VerifyConnection: func(cs tls.ConnectionState) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if c.revoked || c.domain == "" || cs.ServerName != c.domain {
				return errSNI
			}
			return nil
		},
	}
}

// register makes a handshaken connection live, with its record checked
// again under mu, which a reload also holds while it collects a changed
// record's connections: a removal that landed since whois wins.
func (s *Server) register(c *conn) error {
	if s.beforeRegister != nil {
		s.beforeRegister()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.at("register")
	r := s.file.Lookup(c.name)
	switch {
	case c.revoked, s.closed, !c.verified, r == nil, !sameRecord(*r, c.rec), !s.liveLocked(*r), s.self == nil, s.self.user != c.user,
		s.lns[c.local] == nil, s.pair == nil, s.pair.Domain != c.domain:
		log.Printf("phone %s: refused %s: removed, changed or unlistened during its handshake", c.name, c.remote.Addr())
		return errPhone
	}
	left := c.lease.Left(s.clock.Now())
	if left <= 0 {
		log.Printf("phone %s: refused %s: its whois lease ran out during the handshake", c.name, c.remote.Addr())
		return errPhone
	}
	c.timer = time.AfterFunc(left, func() {
		defer s.contain("lease")
		s.expire(c)
	})
	c.registered = true
	delete(s.pending, c)
	s.conns[c] = struct{}{}
	log.Printf("phone %s: connected from %s", c.name, c.remote.Addr())
	return nil
}

// ---- leases -----------------------------------------------------------------

// expire closes c when its lease has run out without a renewal.
func (s *Server) expire(c *conn) {
	if s.lapsed(c) {
		log.Printf("phone %s: lease expired; closing its connection from %s", c.name, c.remote.Addr())
		c.Close()
	}
}

func (s *Server) lapsed(c *conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !c.registered || c.revoked {
		return false
	}
	if left := c.lease.Left(s.clock.Now()); left > 0 {
		c.timer.Reset(left) // renewed meanwhile
		return false
	}
	c.revoked = true
	return true
}

func (s *Server) sweepLoop() {
	t := time.NewTicker(s.sweep)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.sweepOnce()
		}
	}
}

// sweepOnce renews every connection with less than renewBelow left,
// whatever it carries, at most maxRenewals asks at once. A definitive
// negative (whois answers and the predicate refuses, or whois knows no
// node there) closes at once; a whois that doesn't answer leaves the
// lease to run out. A pairing record past its time closes its
// connections.
func (s *Server) sweepOnce() {
	s.retryLedger()
	s.forgetPairings()
	stale, lapsed, due, self := s.sweepCollect()
	for _, c := range stale {
		log.Printf("phone %s: its pairing's time is up; closing its connection from %s", c.name, c.remote.Addr())
		c.Close()
	}
	for _, c := range lapsed {
		log.Printf("phone %s: lease expired; closing its connection from %s", c.name, c.remote.Addr())
		c.Close()
	}
	if self == nil {
		return // leases run out; reconcile closes the rest
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(1, s.maxRenewals))
	for _, c := range due {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			defer s.contain("renewal")
			s.renew(c, self.user)
		})
	}
	wg.Wait()
}

// sweepCollect revokes, under mu, the connections whose pairing's time is
// up and those whose lease has lapsed (W3: closed without asking whois
// anything), and lists the rest due for renewal.
func (s *Server) sweepCollect() (stale, lapsed, due []*conn, self *selfInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.at("sweep")
	stale = s.revokeLocked(func(c *conn) bool {
		if !c.verified {
			return false
		}
		r := s.file.Lookup(c.name)
		return r == nil || !s.liveLocked(*r)
	})
	now := s.clock.Now()
	for c := range s.conns {
		if c.revoked {
			continue
		}
		switch left := c.lease.Left(now); {
		case left <= 0:
			c.revoked = true
			lapsed = append(lapsed, c)
		case left < s.renewBelow:
			due = append(due, c)
		}
	}
	return stale, lapsed, due, s.self
}

// renew asks whois about c's remote address again; c.node and c.remote
// never change, so nothing here reads what a reload writes.
func (s *Server) renew(c *conn, user int64) {
	asked, ok := s.renewable(c) // a renewed lease runs from here (W2)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, tailscale.CallTimeout)
	w, err := s.api.WhoIs(ctx, c.remote)
	cancel()
	definitive := err == nil || errors.Is(err, tailscale.ErrNoMatch)
	if err == nil {
		err = peer.CheckWhoIs(w, c.remote.Addr(), c.node, user)
	} else {
		err = fmt.Errorf("whois: %w", err)
	}
	switch s.renewed(c, user, err, definitive, asked) {
	case renewLapsed:
		log.Printf("phone %s: lease ran out before its renewal; closing its connection from %s", c.name, c.remote.Addr())
		c.Close()
	case renewRefused:
		log.Printf("phone %s: %v; closing its connection from %s", c.name, err, c.remote.Addr())
		c.Close()
	case renewKept:
		log.Printf("phone %s: lease not renewed: %v", c.name, err)
	}
}

// renewable takes a renewal's reading under mu, before its whois: a
// connection revoked while the renewal waited its turn isn't asked
// about, and one whose lease lapsed meanwhile is closed without asking
// (X3).
func (s *Server) renewable(c *conn) (peer.Instant, bool) {
	s.mu.Lock()
	asked := s.clock.Now()
	lapsed := !c.revoked && c.lease.Lapsed(asked)
	if lapsed {
		c.revoked = true
	}
	revoked := c.revoked
	s.mu.Unlock()
	if lapsed {
		log.Printf("phone %s: lease expired; closing its connection from %s", c.name, c.remote.Addr())
		c.Close()
	}
	return asked, !revoked
}

type renewOutcome int

const (
	renewDone    renewOutcome = iota // renewed, or nothing to do
	renewRefused                     // close now
	renewKept                        // not renewed; the lease runs on
	renewLapsed                      // the lease ran out first: close now
)

func (s *Server) renewed(c *conn, user int64, err error, definitive bool, asked peer.Instant) renewOutcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.at("renew")
	now, next := s.clock.Now(), asked.Add(s.lease) // one reading for both checks (W2)
	switch {
	case !c.revoked && c.lease.Lapsed(now):
		// The lease ran out while whois was asked (a sleep in between,
		// say): a lapsed lease is never extended (review V1).
		c.revoked = true
		return renewLapsed
	case err == nil && !c.revoked && s.self != nil && s.self.user == user:
		c.lease = next
		c.timer.Reset(next.Left(now))
		return renewDone
	case err != nil && definitive && !c.revoked:
		c.revoked = true
		return renewRefused
	case err != nil:
		return renewKept
	}
	return renewDone
}

// ---- per-request ---------------------------------------------------------------

// Identify is the per-request check: the request's connection must be
// registered and unrevoked, within its lease, its record the same one in
// the live generation and still live, and its handshake for the name
// served.
func (s *Server) Identify(r *http.Request) (web.PhoneID, bool) {
	c, _ := r.Context().Value(connKey{}).(*conn)
	if c == nil || r.TLS == nil {
		return web.PhoneID{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !c.registered || c.revoked || c.lease.Lapsed(s.clock.Now()) || s.pair == nil || r.TLS.ServerName != s.pair.Domain || c.domain != s.pair.Domain {
		return web.PhoneID{}, false
	}
	rec := s.file.Lookup(c.name)
	if rec == nil || !sameRecord(*rec, c.rec) || !s.liveLocked(*rec) {
		return web.PhoneID{}, false
	}
	id := web.PhoneID{Name: rec.Name, Node: rec.Node, Paired: rec.State == Paired, Session: rec.Session, Pairing: rec.Code}
	if id.Paired {
		id.Reset = s.markLocked(*rec)
	}
	return id, true
}

// track admits each request against its connection, so a reload or Close
// can wait for the last one to return.
func (s *Server) track(next http.Handler, refuse func(http.ResponseWriter, *http.Request, string, int)) http.Handler {
	if refuse == nil {
		// No policy writer to answer through: close without an answer.
		refuse = func(http.ResponseWriter, *http.Request, string, int) { panic(http.ErrAbortHandler) }
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := r.Context().Value(connKey{}).(*conn)
		if c == nil || !c.enter() {
			refuse(w, r, "connection closed", http.StatusForbidden)
			return
		}
		defer c.exit()
		next.ServeHTTP(w, r)
	})
}

// ---- connections ------------------------------------------------------------------

type connKey struct{}

// conn is one accepted TCP connection under its TLS.
type conn struct {
	net.Conn
	s      *Server
	local  netip.Addr     // the listener's address
	remote netip.AddrPort // the phone's, unmapped; set before it is shared

	// Under s.mu. name and node are set once, at verify, and never change.
	name, node string
	verified   bool
	held       bool // its place in the bounds
	domain     string
	registered bool
	revoked    bool
	rec        Record
	user       int64
	lease      peer.Deadline // from before the whois that granted it
	timer      *time.Timer

	// A registered connection stays in s.conns until finished: net/http is
	// done with it (served) and no admitted handler is running (active).
	// One that never registers is finished when its admission ends.
	servedDone bool
	active     int
	retired    bool
	finished   chan struct{} // closed at retirement

	closeOne sync.Once
}

func asConn(nc net.Conn) *conn {
	tc, ok := nc.(*tls.Conn)
	if !ok {
		return nil
	}
	c, _ := tc.NetConn().(*conn)
	return c
}

// Write is the socket's. A write that times out closes the socket at
// once: crypto/tls's Close would otherwise give its close_notify a fresh
// five-second deadline on a socket a stalled phone has filled, and
// net/http closes from inside the handler's Write.
func (c *conn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		c.Conn.Close()
	}
	return n, err
}

// Close closes the socket, which ends every stream on it (or the
// handshake in progress), and revokes the connection. It stays tracked
// until finished.
func (c *conn) Close() error {
	var err error
	c.closeOne.Do(func() {
		err = c.Conn.Close()
		c.revokeSelf()
	})
	return err
}

func (c *conn) revokeSelf() {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.revoked = true
	if c.timer != nil {
		c.timer.Stop()
	}
}

// markServed: net/http is done with the connection.
func (c *conn) markServed() {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.servedDone = true
	c.s.retireLocked(c)
}

// enter admits a handler, unless the connection is finished.
func (c *conn) enter() bool {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.retired || c.servedDone {
		return false
	}
	c.active++
	return true
}

func (c *conn) exit() {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.active--
	c.s.retireLocked(c)
}

// retireLocked drops a finished connection from the registry.
func (s *Server) retireLocked(c *conn) {
	if c.retired || !c.servedDone || c.active > 0 {
		return
	}
	c.retired = true
	c.revoked = true
	s.releaseLocked(c)
	close(c.finished)
}
