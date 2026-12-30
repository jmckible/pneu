package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/peer"
	"github.com/jmckible/pneu/internal/phone"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/web"
)

const phoneUsage = "usage: pneu phone init [<certificate name>] | add <name> | list | remove <name> | reset <name> | confirm <name> | test <name>"

// phoneAPI is the tailscaled the phone commands ask: status with peers,
// to list a pairing's candidates, and whois, to check each.
type phoneAPI interface {
	tailscale.API
	StatusPeers(ctx context.Context) (tailscale.Status, error)
}

// phoneEnv is what the phone commands touch, swapped out by tests.
type phoneEnv struct {
	cfg     config.Config
	store   phone.Store
	api     phoneAPI
	socket  string // the control socket; "" when there is none (sockErr)
	sockErr error
	now     func() time.Time
	lines   <-chan string // stdin, a line at a time; closed at its end
	stdout  io.Writer
	stderr  io.Writer
	// poll and certWait pace init's wait for the listener, and add's
	// retries of its last acknowledgment.
	poll, certWait time.Duration
	// after is init's wait between two looks, on now's clock.
	after func(time.Duration) <-chan time.Time
	// daemonID names the running daemon (its control status's instance),
	// so add can tell whether the process holding the pairing is still
	// the one that answers.
	daemonID func() (string, error)
}

// phoneCmd is `pneu phone …`, run on the server (docs/phone.md, "Pairing").
func phoneCmd(args []string) error {
	if len(args) == 0 {
		return usageError{phoneUsage}
	}
	verb, args := args[0], args[1:]
	fs := flag.NewFlagSet("pneu phone "+verb, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	cfg, err := loadConfig(fs, args)
	if err != nil {
		return err
	}
	if cfg.Server != nil {
		return phoneOnClient(cfg.Server.SSH, verb)
	}
	state, err := web.StateDir()
	if err != nil {
		return err
	}
	env := &phoneEnv{
		cfg: cfg, store: phone.Store{Dir: phone.Dir(state)}, api: tailscale.NewLocal(), now: time.Now,
		lines: readLines(os.Stdin), stdout: os.Stdout, stderr: os.Stderr,
		poll: time.Second, certWait: 3 * time.Minute, after: time.After,
	}
	env.socket, env.sockErr = control.SocketPath()
	env.daemonID = func() (string, error) {
		in, err := control.AskStatus(env.socket)
		return in.Instance, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	n := fs.NArg()
	switch {
	case verb == "init" && n <= 1:
		return env.init(ctx, fs.Arg(0))
	case verb == "add" && n == 1:
		return env.add(ctx, fs.Arg(0))
	case verb == "list" && n == 0:
		return env.list()
	case verb == "remove" && n == 1:
		return env.remove(fs.Arg(0))
	case verb == "reset" && n == 1:
		return env.reset(fs.Arg(0))
	case verb == "confirm" && n == 1:
		return env.confirmNotify(ctx, fs.Arg(0))
	case verb == "test" && n == 1:
		return env.testNotify(fs.Arg(0))
	}
	return usageError{phoneUsage}
}

// phoneOnClient is every phone verb on a client: phones pair with the
// server, whose listener they reach; run it there.
func phoneOnClient(target, verb string) error {
	if !slices.Contains([]string{"init", "add", "list", "remove", "reset", "confirm", "test"}, verb) {
		return usageError{phoneUsage}
	}
	return fmt.Errorf("this machine is a client of %s: a phone pairs with the server. Run it there: %s '~/.local/bin/pneu phone %s ...'",
		target, config.SSHHint(target, true), verb)
}

// readLines feeds r's lines to a channel, closed at the end, so a prompt
// can also wait on a context.
func readLines(r io.Reader) <-chan string {
	ch := make(chan string)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			ch <- sc.Text()
		}
	}()
	return ch
}

var errNoAnswer = errors.New("no answer")

// ask prints prompt and reads one line.
func (e *phoneEnv) ask(ctx context.Context, prompt string) (string, error) {
	fmt.Fprint(e.stdout, prompt)
	select {
	case l, ok := <-e.lines:
		if !ok {
			fmt.Fprintln(e.stdout)
			return "", errNoAnswer
		}
		return strings.TrimSpace(l), nil
	case <-ctx.Done():
		fmt.Fprintln(e.stdout)
		return "", ctx.Err()
	}
}

func (e *phoneEnv) needBlock() error {
	if e.cfg.Phone == nil {
		return fmt.Errorf(`no "phone" block in config.json: add "phone": {"port": %d} and restart pneu (INSTALL.md, "A phone")`, config.DefaultPhonePort)
	}
	return nil
}

// origin is the phone listener's origin for name, as a browser writes it.
func (e *phoneEnv) origin(name string) string {
	if e.cfg.Phone.Port == 443 {
		return "https://" + name
	}
	return "https://" + net.JoinHostPort(name, strconv.Itoa(e.cfg.Phone.Port))
}

// The warning init prints once, before it asks (docs/phone.md, "The
// certificate" and "What shares the name").
const phoneConsentText = `pneu serves a phone over HTTPS with this machine's Tailscale certificate,
for the name

    %s

Every certificate Let's Encrypt issues is published in Certificate
Transparency logs, which anyone can read and nobody can edit. Asking for
this one publishes this machine's name and your tailnet's name, for good.
The address behind the name stays reachable only from your tailnet.

Anything else serving HTTPS on this name (a tailscale serve, say) receives
the phone's session cookie whenever the phone visits it. Serve nothing
there that you don't trust.

`

// init records the consent to a certificate for this node's name, has
// the running pneu take it, and waits for the listener (docs/phone.md,
// "The certificate").
func (e *phoneEnv) init(ctx context.Context, want string) error {
	if err := e.needBlock(); err != nil {
		return err
	}
	tctx, cancel := context.WithTimeout(ctx, tailscale.CallTimeout)
	st, err := e.api.Status(tctx)
	cancel()
	if err != nil {
		return fmt.Errorf("asking tailscale about this machine: %w", err)
	}
	if st.BackendState != tailscale.Running {
		return fmt.Errorf("tailscale is %s here; the phone needs it running", st.BackendState)
	}
	var names []string
	for _, d := range st.CertDomains {
		if tailscale.ValidCertDomain(d) {
			names = append(names, d)
		}
	}
	var name string
	switch {
	case len(names) == 0:
		return errors.New("tailscale offers this machine no certificate name. Turn on MagicDNS and HTTPS Certificates in the tailnet's DNS settings (admin console), then run this again")
	case want != "":
		if !slices.Contains(names, want) {
			return fmt.Errorf("%q isn't a certificate name tailscale offers this machine (it offers %s)", want, strings.Join(names, ", "))
		}
		name = want
	case len(names) > 1:
		return fmt.Errorf("tailscale offers this machine several certificate names (%s): run pneu phone init <name> with the one to use", strings.Join(names, ", "))
	default:
		name = names[0]
	}

	lock, err := e.store.Lock(ctx)
	if err != nil {
		return err
	}
	cur, err := lock.Current()
	if err != nil {
		lock.Unlock()
		return err
	}
	if c := cur.Consent; c != nil && c.Domain == name {
		fmt.Fprintf(e.stdout, "Already set up for %s (since %s).\n", name, c.At.Local().Format("2006-01-02"))
		applied := e.apply(cur.Generation, cur.Hash)
		lock.Unlock()
		return e.awaitListening(ctx, name, applied)
	}
	// No lock held while a person decides.
	lock.Unlock()
	fmt.Fprintf(e.stdout, phoneConsentText, name)
	ans, err := e.ask(ctx, "Type yes to publish the name and get the certificate: ")
	if err != nil {
		return err
	}
	if ans != "yes" {
		return errors.New("not set up: nothing was asked for or written")
	}
	if lock, err = e.store.Lock(ctx); err != nil {
		return err
	}
	snap, err := lock.Update(func(f *phone.File) error {
		f.Consent = &phone.Consent{Domain: name, At: e.now().UTC().Truncate(time.Second)}
		return nil
	})
	if err != nil {
		lock.Unlock()
		return err
	}
	applied := e.apply(snap.Generation, snap.Hash)
	lock.Unlock()
	return e.awaitListening(ctx, name, applied)
}

// awaitListening waits for the listener after init, and says what came
// of it in words; the reason codes are the daemon's.
func (e *phoneEnv) awaitListening(ctx context.Context, name, applied string) error {
	switch applied {
	case "next-start":
		fmt.Fprintln(e.stdout, "pneu asks for the certificate when it next starts with the phone block (systemctl --user restart pneu).")
		return nil
	case "pending":
		return errPending
	}
	fmt.Fprintln(e.stdout, "Asking tailscale for the certificate…")
	deadline := e.now().Add(e.certWait)
	var st string
	for {
		st0, served, err := control.AskPhoneState(e.socket)
		if err != nil {
			return err
		}
		st = st0
		switch {
		case st == control.PhoneListening && served == name:
			fmt.Fprintf(e.stdout, "Listening on %s/ for paired phones. Next: pneu phone add <name>.\n", e.origin(name))
			return nil
		case st == control.PhoneBindFailed:
			return fmt.Errorf("pneu has the certificate but couldn't listen on this machine's tailnet addresses, port %d (%s): is something else on that port? (ss -ltn). pneu keeps trying; see journalctl --user -u pneu", e.cfg.Phone.Port, st)
		}
		switch st {
		case control.PhoneCertDenied:
			return fmt.Errorf("tailscaled won't give this user the certificate (%s). Let it: add TS_PERMIT_CERT_UID=%d to tailscaled's environment (INSTALL.md, \"A phone\"), restart tailscaled, and run this again", st, os.Getuid())
		case control.PhoneCertInvalid:
			return fmt.Errorf("tailscaled's certificate failed pneu's checks (%s); see journalctl --user -u pneu", st)
		case control.PhoneNoCertName, control.PhoneNoConsent, control.PhoneTailscaleDown:
			return fmt.Errorf("the listener says %s; see journalctl --user -u pneu", st)
		}
		if !e.now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-e.after(e.poll):
		}
	}
	if st == control.PhoneCertFailed {
		return fmt.Errorf("tailscale couldn't get the certificate yet (%s); pneu keeps asking, backing off. See journalctl --user -u pneu", st)
	}
	return fmt.Errorf("the listener still says %s; see journalctl --user -u pneu", st)
}

// candidate is a node pneu phone add offers.
type candidate struct {
	p    tailscale.PeerStatus
	addr string
}

// candidates are this user's untagged, unshared nodes but this one and the
// phones already recorded, each checked by whois as the listener will.
func (e *phoneEnv) candidates(ctx context.Context, f phone.File) ([]candidate, error) {
	tctx, cancel := context.WithTimeout(ctx, tailscale.CallTimeout)
	st, err := e.api.StatusPeers(tctx)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("asking tailscale for this tailnet's nodes: %w", err)
	}
	if st.BackendState != tailscale.Running || st.Self.UserID == 0 {
		return nil, fmt.Errorf("tailscale is %s here; pairing needs it running", st.BackendState)
	}
	var out []candidate
	for _, p := range st.Peer {
		if p.StableID == "" || p.StableID == st.Self.StableID || len(p.Tags) != 0 || p.UserID != st.Self.UserID ||
			len(p.TailscaleIPs) == 0 || !peer.ValidNode(p.StableID) || f.ByNode(p.StableID) != nil {
			continue
		}
		a := p.TailscaleIPs[0].Unmap()
		wctx, cancel := context.WithTimeout(ctx, tailscale.CallTimeout)
		w, err := e.api.WhoIs(wctx, netip.AddrPortFrom(a, 0))
		cancel()
		if err != nil || peer.CheckWhoIs(w, a, p.StableID, st.Self.UserID) != nil {
			continue
		}
		out = append(out, candidate{p: p, addr: a.String()})
	}
	slices.SortFunc(out, func(a, b candidate) int {
		return strings.Compare(nodeLabel(a.p)+a.p.StableID, nodeLabel(b.p)+b.p.StableID)
	})
	return out, nil
}

// add pairs a phone (docs/phone.md, "Pairing", steps 2 to 7).
func (e *phoneEnv) add(ctx context.Context, name string) error {
	if err := e.needBlock(); err != nil {
		return err
	}
	if !control.ValidPhoneName(name) {
		return fmt.Errorf("%q isn't a phone name: lowercase letters, digits and hyphens, at most 32", name)
	}
	if e.sockErr != nil {
		return fmt.Errorf("pairing needs the running pneu, through its control socket: %w", e.sockErr)
	}
	st, served, err := control.AskPhoneState(e.socket)
	switch {
	case errors.Is(err, control.ErrNotRunning):
		return errors.New("pneu isn't running: pairing needs it (systemctl --user start pneu)")
	case errors.Is(err, control.ErrPhonesOff):
		return errors.New("the running pneu has no phone listener (its log says why, if the config has the phone block): restart it (systemctl --user restart pneu)")
	case err != nil:
		return err
	case st == control.PhoneNoConsent:
		return errors.New("not set up: run pneu phone init first")
	case st != control.PhoneListening:
		return fmt.Errorf("the phone listener isn't up (%s): pneu phone init says why", st)
	}
	cur, err := e.store.Load()
	if err != nil {
		return err
	}
	if cur.Consent == nil {
		return errors.New("not set up: run pneu phone init first")
	}
	if served != cur.Consent.Domain {
		return errors.New("the phone listener isn't up for the name agreed to yet: pneu phone init says why")
	}
	// The pairing lives in this daemon's memory: it must still be the one
	// answering when the pairing is written as done.
	if cur.Lookup(name) != nil {
		return fmt.Errorf("a phone named %s is recorded already: pneu phone remove %s first", name, name)
	}
	cands, err := e.candidates(ctx, cur.File)
	if err != nil {
		return err
	}
	if len(cands) == 0 {
		return errors.New("no node to pair: the phone must be in this tailnet, signed in as you, untagged, and not paired already (pneu phone list)")
	}
	tw := tabwriter.NewWriter(e.stdout, 0, 4, 2, ' ', 0)
	for i, c := range cands {
		on := "offline"
		if c.p.Online {
			on = "online"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", i+1, nodeLabel(c.p), cleanLabel(c.p.OS), c.addr, on, c.p.StableID)
	}
	tw.Flush()
	ans, err := e.ask(ctx, fmt.Sprintf("Which is the phone? [1-%d]: ", len(cands)))
	if err != nil {
		return err
	}
	i, err := strconv.Atoi(ans)
	if err != nil || i < 1 || i > len(cands) {
		return errors.New("not paired: no such choice")
	}
	node := cands[i-1].p.StableID

	code, shown := phone.NewCode()
	expires := e.now().UTC().Truncate(time.Second).Add(phone.CodeTTL)
	rec := phone.Record{Name: name, Node: node, State: phone.Pairing, Code: phone.CodeHash(name, node, code), Expires: expires,
		Added: e.now().UTC().Truncate(time.Second)}
	lock, err := e.store.Lock(ctx)
	if err != nil {
		return err
	}
	snap, err := lock.Update(func(f *phone.File) error {
		if f.Consent == nil || f.Consent.Domain != cur.Consent.Domain {
			return errors.New("phone: the setup changed meanwhile; run this again")
		}
		f.Phones = append(f.Phones, rec)
		return nil
	})
	if err != nil {
		lock.Unlock()
		return err
	}
	if applied := e.apply(snap.Generation, snap.Hash); applied != "live" {
		lock.Unlock()
		e.unpairing(rec)
		return errors.New("not paired: the running pneu didn't take the pairing")
	}
	lock.Unlock()

	e.pairingWords(cur.Consent.Domain, shown)
	// The daemon that confirms the number holds the token: its instance,
	// not one sampled earlier, is the one the last step must find (U5).
	confirmed, err := e.confirm(ctx, name, expires)
	if err != nil {
		e.unpairing(rec)
		return err
	}

	lock, err = e.store.Lock(ctx)
	if err != nil {
		e.unpairing(rec)
		return err
	}
	defer lock.Unlock()
	snap, err = lock.Update(func(f *phone.File) error {
		r := f.Lookup(name)
		if r == nil || r.State != phone.Pairing || r.Node != rec.Node || r.Code != rec.Code {
			return errors.New("phone: the record changed meanwhile; not paired")
		}
		r.State, r.Code, r.Expires, r.Session = phone.Paired, "", time.Time{}, confirmed.Session
		return nil
	})
	if err != nil {
		return err
	}
	return e.finish(name, confirmed.Instance, snap)
}

// pairingWords is what add prints once the daemon holds the pairing
// (docs/phone.md, "As built: pairing by QR"): the URL with the code in its
// fragment, which never reaches the server, its QR code, and the two
// steps; the code as text too, for a phone that can't scan. A QR code
// that can't be drawn leaves out its heading too: the link stands alone.
// No line is wider than 100 columns but a URL, which stays whole.
func (e *phoneEnv) pairingWords(domain, shown string) {
	base := e.origin(domain) + "/"
	link := base + "#" + shown
	if q, err := qrText(link, "    "); err == nil {
		fmt.Fprintf(e.stdout, "\nScan this with the phone's camera and open the link:\n\n%s", q)
	} else {
		fmt.Fprintf(e.stdout, "\nOpen this link on the phone:\n")
	}
	fmt.Fprintf(e.stdout, "\n    %s\n\n", link)
	fmt.Fprintf(e.stdout, "Then type the number the phone shows here.\n\n")
	fmt.Fprintf(e.stdout, "No camera? Open this in the phone's browser and type the code %s there:\n\n    %s\n\n", shown, base)
	fmt.Fprintf(e.stdout, "The code works once, for ten minutes. pneu holds the pairing in memory until the\nphone opens pneu from its new Home Screen icon: if pneu restarts before then, run\npneu phone remove, then pneu phone add, again.\n\n")
}

// finish has the daemon that confirmed the number take the paired record,
// retrying its acknowledgment while that same daemon answers. The token
// the phone's Continue receives lives only in that daemon's memory: once
// it's gone (restarted, replaced), no Continue can finish this pairing.
// Only reading a different valid instance says so (review T7); a lookup
// that fails or times out is asked again within the same five rounds, and
// one that stays unanswered gets words of its own.
func (e *phoneEnv) finish(name, daemon string, snap phone.Snapshot) error {
	restarted := func() error {
		fmt.Fprintf(e.stdout, "pneu restarted during the pairing, so the phone's Continue can't finish it. Run pneu phone remove %s, then pneu phone add %s again.\n", name, name)
		return errors.New("not paired")
	}
	paired := func() error {
		fmt.Fprintf(e.stdout, "Paired %s. On the phone, tap Continue, then do what it says: tap Share, then\nAdd to Home Screen, and open pneu from the new icon within ten minutes.\n", name)
		return nil
	}
	interrupted := func() error {
		fmt.Fprintf(e.stdout, "The pairing was interrupted (pneu's machine slept), so the phone's Continue can't finish it. Run pneu phone remove %s, then pneu phone add %s again.\n", name, name)
		return errors.New("not paired")
	}
	// same reads the running instance: yes, no, or nothing conclusive.
	same := func() (ok, known bool) {
		id, err := e.daemonID()
		if err != nil || !instanceRE.MatchString(id) {
			return false, false
		}
		return id == daemon, true
	}
	acked, answered := false, false
	for try := range 5 {
		if try > 0 {
			time.Sleep(e.poll)
		}
		ok, known := same()
		switch {
		case !known:
			continue
		case !ok:
			return restarted()
		}
		answered = true
		if acked {
			return paired() // the daemon that acknowledged is still the one
		}
		switch e.applyFor(snap.Generation, snap.Hash, name) {
		case "interrupted":
			return interrupted()
		case "live":
		default:
			continue
		}
		acked = true
		// Acknowledged by the daemon answering now: the same one, unless
		// it was replaced in between.
		switch ok, known := same(); {
		case known && ok:
			return paired()
		case known:
			return restarted()
		}
	}
	if acked || !answered {
		fmt.Fprintf(e.stdout, "Couldn't confirm with the running pneu that it holds the pairing (phones.json has %s paired, generation %d). Press Continue on the phone; if it says the pairing is gone, run pneu phone remove %s, then pneu phone add %s again.\n", name, snap.Generation, name, name)
		return errPending
	}
	fmt.Fprintf(e.stdout, "pneu hasn't taken the pairing (generation %d), so the phone's Continue can't finish it yet. Run pneu phone remove %s, then pneu phone add %s again.\n", snap.Generation, name, name)
	return errPending
}

// instanceRE is a daemon's instance as control's status gives it.
var instanceRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

// confirm asks for the number the phone shows until the daemon takes one,
// the tries run out, or the time does.
func (e *phoneEnv) confirm(ctx context.Context, name string, expires time.Time) (control.Confirmed, error) {
	end := expires.Add(phone.AttemptTTL)
	for {
		if !e.now().Before(end) {
			return control.Confirmed{}, errors.New("not paired: the time ran out")
		}
		ans, err := e.ask(ctx, "Number on the phone: ")
		if err != nil {
			return control.Confirmed{}, fmt.Errorf("not paired: %w", err)
		}
		ans = strings.ReplaceAll(ans, " ", "")
		if !control.ValidPhoneNumber(ans) {
			fmt.Fprintln(e.stdout, "Six digits, as the phone shows them.")
			continue
		}
		c, err := control.ConfirmPhone(e.socket, name, ans)
		switch {
		case err == nil:
			return c, nil
		case errors.Is(err, control.ErrWrongNumber) && c.Left == 0:
			return control.Confirmed{}, errors.New("not paired: three wrong numbers end a pairing")
		case errors.Is(err, control.ErrWrongNumber):
			fmt.Fprintf(e.stdout, "That isn't the number the phone shows; %d more %s.\n", c.Left, map[bool]string{true: "try", false: "tries"}[c.Left == 1])
		case errors.Is(err, control.ErrNotRunning), errors.Is(err, control.ErrPhonesOff):
			return control.Confirmed{}, fmt.Errorf("not paired: %w", err)
		case errors.Is(err, control.ErrProtocol):
			return control.Confirmed{}, errors.New("not paired: the running pneu is another version than this command; update pneu, or restart it (systemctl --user restart pneu), then pneu phone add again")
		default:
			fmt.Fprintf(e.stdout, "%v\n", strings.TrimPrefix(err.Error(), "control: phone-confirm: "))
			if strings.Contains(err.Error(), "has ended") {
				return control.Confirmed{}, errors.New("not paired")
			}
		}
	}
}

// unpairing takes a pairing record that didn't finish back out, if it is
// still the one written; reported, not returned.
func (e *phoneEnv) unpairing(rec phone.Record) {
	ctx, cancel := context.WithTimeout(context.Background(), phone.LockWait)
	defer cancel()
	lock, err := e.store.Lock(ctx)
	if err != nil {
		fmt.Fprintf(e.stderr, "pneu phone: %v; remove %s with pneu phone remove %s\n", err, rec.Name, rec.Name)
		return
	}
	defer lock.Unlock()
	snap, err := lock.Update(func(f *phone.File) error {
		r := f.Lookup(rec.Name)
		if r == nil || r.State != phone.Pairing || r.Code != rec.Code {
			return errors.New("changed")
		}
		f.Phones = slices.DeleteFunc(f.Phones, func(r phone.Record) bool { return r.Name == rec.Name })
		return nil
	})
	if err != nil {
		return
	}
	e.apply(snap.Generation, snap.Hash)
}

// remove takes a phone out: the next generation without it, and, from a
// running server, the acknowledgment that it's live and every connection
// from the phone is closed.
func (e *phoneEnv) remove(name string) error {
	if !control.ValidPhoneName(name) {
		return fmt.Errorf("%q isn't a phone name", name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), phone.LockWait)
	defer cancel()
	lock, err := e.store.Lock(ctx)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	var rec phone.Record
	snap, err := lock.Update(func(f *phone.File) error {
		r := f.Lookup(name)
		if r == nil {
			return fmt.Errorf("no phone named %s", name)
		}
		rec = *r
		f.Phones = slices.DeleteFunc(f.Phones, func(r phone.Record) bool { return r.Name == name })
		return nil
	})
	if err != nil {
		return err
	}
	switch e.apply(snap.Generation, snap.Hash) {
	case "live":
		fmt.Fprintf(e.stdout, "removed %s (node %s): generation %d is live, its connections are closed and its notification subscriptions deleted\n", rec.Name, rec.Node, snap.Generation)
	case "next-start":
		fmt.Fprintf(e.stdout, "removed %s (node %s): generation %d applies when pneu next starts\n", rec.Name, rec.Node, snap.Generation)
	default:
		fmt.Fprintf(e.stdout, "removed %s from phones.json (generation %d), but the running pneu hasn't confirmed it: restart it (systemctl --user restart pneu) to be sure\n", rec.Name, snap.Generation)
		return errPending
	}
	return nil
}

// apply asks the running server to load a generation, the caller holding
// phones.lock throughout, and says what came of it: "live", "next-start"
// or "pending", never claiming more than the acknowledgment says. "No
// daemon" is decided only by taking the listener's daemon.lock (review
// Q1): a stopping pneu closes its control socket before its phone
// connections, and holds the lock until they're closed.
func (e *phoneEnv) apply(gen uint64, hash string) string {
	return e.applyFor(gen, hash, "")
}

// applyFor is apply for the generation completing pairing's pairing:
// "interrupted" when the daemon took it but no longer holds that
// pairing's token (docs/phone.md, V2). Any other pairing it names as
// interrupted is that pairing's to report; the generation is live.
func (e *phoneEnv) applyFor(gen uint64, hash, pairing string) string {
	err := e.sockErr
	if err == nil {
		err = control.ReloadPhones(e.socket, gen, hash)
	}
	var ie *control.InterruptedError
	if errors.As(err, &ie) {
		if pairing != "" && slices.Contains(ie.Names, pairing) {
			return "interrupted"
		}
		err = nil
	}
	switch {
	case err == nil:
		fmt.Fprintf(e.stderr, "pneu phone: generation %d is live\n", gen)
		return "live"
	case e.sockErr == nil && !errors.Is(err, control.ErrNotRunning) && !errors.Is(err, control.ErrPhonesOff):
		fmt.Fprintf(e.stderr, "pneu phone: %v; generation %d is pending, not confirmed\n", err, gen)
		return "pending"
	}
	running, lerr := e.store.DaemonRunning()
	switch {
	case lerr != nil:
		fmt.Fprintf(e.stderr, "pneu phone: %v; generation %d is pending, not confirmed\n", lerr, gen)
		return "pending"
	case running:
		fmt.Fprintf(e.stderr, "pneu phone: a phone listener is running (or still closing) but didn't answer; generation %d is pending, not confirmed\n", gen)
		return "pending"
	case errors.Is(err, control.ErrPhonesOff):
		fmt.Fprintf(e.stderr, "pneu phone: the running pneu has no phone listener; generation %d applies when it restarts with the phone block\n", gen)
	default:
		fmt.Fprintf(e.stderr, "pneu phone: no phone listener is running; generation %d applies at next start\n", gen)
	}
	return "next-start"
}

func (e *phoneEnv) list() error {
	f, err := e.store.Load()
	if errors.Is(err, phone.ErrNoPhones) {
		fmt.Fprintln(e.stdout, "not set up (pneu phone init)")
		return nil
	}
	if err != nil {
		return err
	}
	if f.Consent != nil {
		fmt.Fprintf(e.stdout, "certificate name %s (agreed %s)\n", f.Consent.Domain, f.Consent.At.Local().Format("2006-01-02"))
	}
	if e.sockErr == nil {
		if st, served, err := control.AskPhoneState(e.socket); err == nil {
			if served != "" {
				st += " (" + served + ")"
			}
			fmt.Fprintf(e.stdout, "listener: %s\n", st)
		}
	}
	if len(f.Phones) == 0 {
		fmt.Fprintf(e.stdout, "no phones (generation %d)\n", f.Generation)
		return nil
	}
	notes, nerr := e.store.Notifications(f.File, e.now())
	tw := tabwriter.NewWriter(e.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tNODE\tSTATE\tADDED\tNOTIFICATIONS")
	for _, r := range f.Phones {
		state := string(r.State)
		if r.State == phone.Pairing {
			state += " until " + r.Expires.Local().Format("15:04")
		}
		note := "-"
		if r.State == phone.Paired {
			note = notes[r.Name].Words()
			if nerr != nil {
				note = "unknown"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Name, r.Node, state, r.Added.Local().Format("2006-01-02 15:04"), note)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "generation %d, %d phone(s)\n", f.Generation, len(f.Phones))
	if nerr != nil {
		fmt.Fprintf(e.stderr, "pneu phone: notifications: %v\n", nerr)
	}
	for _, r := range f.Phones {
		if n := notes[r.Name]; r.State == phone.Paired && n.Waiting {
			fmt.Fprintf(e.stdout, "%s: a notification number is waiting: pneu phone confirm %s\n", r.Name, r.Name)
		}
	}
	return nil
}

// confirmNotify asks for the number a pending subscription's
// notification showed on the phone, until the daemon takes one or the
// tries run out (docs/phone.md, "Accepting a subscription").
func (e *phoneEnv) confirmNotify(ctx context.Context, name string) error {
	if !control.ValidPhoneName(name) {
		return fmt.Errorf("%q isn't a phone name", name)
	}
	if e.sockErr != nil {
		return fmt.Errorf("confirm needs the running pneu, through its control socket: %w", e.sockErr)
	}
	pend, err := e.sayWhatIsConfirmed(ctx, name)
	if err != nil {
		return err
	}
	for {
		ans, err := e.ask(ctx, "Number in the notification on "+name+": ")
		if err != nil {
			return fmt.Errorf("not confirmed: %w", err)
		}
		ans = strings.ReplaceAll(ans, " ", "")
		if !control.ValidPhoneNumber(ans) {
			fmt.Fprintln(e.stdout, "Six digits, as the notification shows them.")
			continue
		}
		left, err := control.ConfirmNotify(e.socket, name, pend.Version, ans)
		switch {
		case err == nil:
			fmt.Fprintf(e.stdout, "confirmed: notifications for %s go to this subscription. pneu phone test %s sends one now.\n", name, name)
			return nil
		case errors.Is(err, control.ErrWrongNumber) && left == 0:
			return errors.New("not confirmed: three wrong numbers discard the subscription; turn notifications off and on again in the app")
		case errors.Is(err, control.ErrWrongNumber):
			fmt.Fprintf(e.stdout, "That isn't the number; %d more %s.\n", left, map[bool]string{true: "try", false: "tries"}[left == 1])
		case errors.Is(err, control.ErrOutcomeUnknown):
			return fmt.Errorf("no answer from pneu (it may have stopped, or been slow): the number for version %d may or may not have been taken; once pneu answers, pneu phone list shows %s on version %d if it was", pend.Version, name, pend.Version)
		default:
			return notifyCmdError(err, "phone-notify-confirm")
		}
	}
}

// notifyCmdError is a notification command's failure in words.
func notifyCmdError(err error, cmd string) error {
	switch {
	case errors.Is(err, control.ErrProtocol):
		return errors.New("not confirmed: the running pneu is another version than this command; update pneu, or restart it (systemctl --user restart pneu)")
	case errors.Is(err, control.ErrNotRunning):
		return errors.New("not confirmed: pneu isn't running")
	case errors.Is(err, control.ErrPhonesOff):
		return errors.New("not confirmed: the running pneu has no phone listener")
	}
	return fmt.Errorf("not confirmed: %s", strings.TrimPrefix(err.Error(), "control: "+cmd+": "))
}

// sayWhatIsConfirmed asks the daemon what a number would confirm and
// says so before the number is asked for: the phone's first
// subscription, or one after a subscription confirmed earlier in this
// pairing (replacing it, or after it was turned off or dropped), which
// takes a yes. The number proves the notification reached the phone's
// screen, not who asked for it (docs/phone.md, "Accepting a
// subscription"). A daemon that isn't running is found here, before
// anything is asked.
func (e *phoneEnv) sayWhatIsConfirmed(ctx context.Context, name string) (control.NotifyPending, error) {
	p, err := control.PendingNotify(e.socket, name)
	switch {
	case err != nil:
		return p, notifyCmdError(err, "phone-notify-pending")
	case p.Version == 0:
		return p, fmt.Errorf("no notification number is waiting for %s: turn notifications on in the app first", name)
	case p.Confirmed.IsZero():
		fmt.Fprintf(e.stdout, "This confirms %s's first subscription for notifications.\n", name)
		return p, nil
	case p.Active:
		fmt.Fprintf(e.stdout, "This confirms a new subscription for %s, replacing the one confirmed on %s.\n", name, p.Confirmed.Local().Format("2006-01-02"))
	default:
		fmt.Fprintf(e.stdout, "This confirms a new subscription for %s. One was confirmed for this pairing on %s and later turned off or dropped.\n", name, p.Confirmed.Local().Format("2006-01-02"))
	}
	fmt.Fprintf(e.stdout, "Reinstalling or resetting pneu on the phone, or turning its notifications off and on, makes one; if you did none of these, answer no and run pneu phone remove %s.\n", name)
	ans, err := e.ask(ctx, "Confirm it? [y/N]: ")
	if err != nil {
		return p, fmt.Errorf("not confirmed: %w", err)
	}
	if a := strings.ToLower(strings.TrimSpace(ans)); a != "y" && a != "yes" {
		return p, fmt.Errorf("not confirmed. If you didn't make the new subscription, pneu phone remove %s signs the phone out", name)
	}
	return p, nil
}

// testNotify sends the phone's active subscription one fixed-text
// notification, so the path can be checked without waiting for mail.
func (e *phoneEnv) testNotify(name string) error {
	if !control.ValidPhoneName(name) {
		return fmt.Errorf("%q isn't a phone name", name)
	}
	if e.sockErr != nil {
		return fmt.Errorf("test needs the running pneu, through its control socket: %w", e.sockErr)
	}
	err := control.SendTestNotification(e.socket, name)
	switch {
	case err == nil:
		fmt.Fprintf(e.stdout, "sent: the push service accepted it. %s should show \"Test notification (3:04:05 PM): pneu reaches this phone.\", the time it was sent (accepted is all the protocol says: Focus or a dead phone can still keep it from showing)\n", name)
		return nil
	case errors.Is(err, control.ErrNotRunning):
		return errors.New("pneu isn't running")
	case errors.Is(err, control.ErrProtocol):
		return errors.New("the running pneu is another version than this command; update pneu, or restart it (systemctl --user restart pneu)")
	}
	return fmt.Errorf("not sent: %s", strings.TrimPrefix(err.Error(), "control: phone-notify-test: "))
}

// reset asks the running pneu to reset the phone: it advances the
// pairing's reset count in resets.json, which the shell's check-in
// answers, and arms Clear-Site-Data ("cache", "storage") for its next
// visit. The daemon writes the count, so it needs the daemon. It signs
// nothing out: remove is what revokes the cookie.
func (e *phoneEnv) reset(name string) error {
	if !control.ValidPhoneName(name) {
		return fmt.Errorf("%q isn't a phone name", name)
	}
	if e.sockErr != nil {
		return fmt.Errorf("reset needs the running pneu, through its control socket, which couldn't be found (%w): this command reset nothing", e.sockErr)
	}
	err := control.ResetPhone(e.socket, name)
	switch {
	case errors.Is(err, control.ErrNotRunning):
		return errors.New("pneu couldn't be reached through its control socket: this command reset nothing (the running pneu is what records a reset)")
	case errors.Is(err, control.ErrOutcomeUnknown):
		return fmt.Errorf("pneu didn't confirm the reset (it may have stopped or been slow, couldn't tell whether its write reached the disk, or answered in words this command doesn't read): it isn't known whether %s was reset. Running pneu phone reset %s again is safe", name, name)
	case err != nil:
		return err
	}
	fmt.Fprintf(e.stdout, "reset: the next time %s opens pneu online, its cached pages and stored data are cleared, and its local inbox (the saved copy and the installed shell) is removed the next time the shell checks in (a shell that has recorded nothing yet just notes the reset). It stays signed in (pneu phone remove %s signs it out). If pneu restarts first, it forgets the clearing and keeps the reset.\n", name, name)
	return nil
}

// nodeLabel is the name a candidate is listed under: the machine name the
// tailnet gives it (the first label of its MagicDNS name, what the admin
// console and `tailscale status` show), and the device's own hostname only
// without one. The hostname alone won't do: every iOS device reports
// "localhost".
func nodeLabel(p tailscale.PeerStatus) string {
	if name, _, _ := strings.Cut(p.DNSName, "."); name != "" {
		return cleanLabel(name)
	}
	return cleanLabel(p.HostName)
}

// cleanLabel is a host name or OS from tailscale as shown in the list:
// printable ASCII, at most 40.
func cleanLabel(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r < 0x7f && b.Len() < 40 {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "-"
	}
	return b.String()
}
