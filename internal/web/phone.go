package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// PhoneCookie carries a paired phone's session (docs/phone.md, "Identity"):
// a 256-bit token made at pairing, of which the server keeps only the
// SHA-256. __Host-: Secure, Path=/, no Domain, so no sibling host sets it.
const PhoneCookie = "__Host-pneu-phone"

// PhoneCookieAge is the session cookie's Max-Age: 400 days, the most a
// browser keeps.
const PhoneCookieAge = 400 * 24 * 60 * 60

// PhoneHandoffCookie carries a pairing's handoff (docs/phone.md, "As built:
// pairing by QR"): Continue sets it in place of the session, and only its
// exchange at PhoneHandoffPath, from the Home Screen app, sets the
// session. A 256-bit token of which the daemon keeps only the SHA-256.
const PhoneHandoffCookie = "__Host-pneu-handoff"

// PhoneHandoffAge is the handoff cookie's Max-Age: its ten minutes
// (phone.HandoffTTL).
const PhoneHandoffAge = 10 * 60

// PhoneHandoffPath is the handoff's exchange.
const PhoneHandoffPath = "/phone/pair/handoff"

// PhoneID is the phone a request's connection was admitted for, as the
// live generation of phones.json has it.
type PhoneID struct {
	Name, Node string
	// Paired: the record is paired, with Session the SHA-256 (hex) of its
	// token. Otherwise it is being paired, and Pairing (its code's hash)
	// names this pairing.
	Paired           bool
	Session, Pairing string
	// Reset is the paired record's reset mark, which the check-in answers
	// a session with (checkin.go): the shell only compares it for
	// equality. "" while it isn't known.
	Reset string
}

// PhoneGuard is the phone listener's view of a request (phone.Server):
// who sent it, judged afresh on every request, the Host it answers to,
// and pairing's steps, whose state is the listener's.
type PhoneGuard interface {
	// Identify returns the phone whose connection carries r, or false when
	// that connection isn't a live, leased connection of a phone in the
	// live generation, as the same record it was admitted under.
	Identify(r *http.Request) (PhoneID, bool)
	// Host is the exact Host the listener answers: the certificate's name,
	// with :port unless the port is 443; "" while it serves nothing.
	Host() string
	// EnterCode is a code typed on the phone being paired.
	EnterCode(id PhoneID, code string) PairEntry
	// Continue is the number page's button: a handoff token once the
	// number was confirmed at the terminal and that generation is live.
	Continue(id PhoneID, attempt string) PairContinue
	// Handoff checks a handoff token for id (exchange false: is it live),
	// or exchanges it for the session token.
	Handoff(id PhoneID, handoff string, exchange bool) PairHandoff
	// SessionSeen says a request carried id's session: the pairing that
	// handed it over is done, and its handoffs spent.
	SessionSeen(id PhoneID)
	// TakeClearSite reports, once, that `pneu phone reset` or
	// ArmClearSite armed Clear-Site-Data for this phone.
	TakeClearSite(id PhoneID) bool
	// ArmClearSite arms it as `pneu phone reset` does: the handoff handing
	// this pairing's session to a browser that doesn't carry it yet. It
	// arms a pairing at most once, so two presses that both leave before
	// either has the cookie arm once.
	ArmClearSite(id PhoneID)
}

// PairOutcome is what came of a code typed on the phone.
type PairOutcome int

const (
	// PairRight: an attempt is made; Number and Attempt are set.
	PairRight PairOutcome = iota + 1
	// PairWrong: not the code; Left more tries.
	PairWrong
	// PairEnded: too many wrong codes or numbers.
	PairEnded
	// PairExpired: the code's ten minutes are up.
	PairExpired
	// PairUsed: the code was already entered once.
	PairUsed
	// PairNotPairing: this phone is paired already.
	PairNotPairing
	// PairFailed: the attempt couldn't be recorded, so none was made.
	PairFailed
)

// PairEntry is EnterCode's answer.
type PairEntry struct {
	Outcome PairOutcome
	// Number is what the terminal asks for; Attempt is the secret the
	// number page's form carries back, so only this browser can continue.
	Number, Attempt string
	Left            int
}

// ContinueOutcome is what came of the Continue button.
type ContinueOutcome int

const (
	// ContinueSet: Handoff goes in the handoff cookie.
	ContinueSet ContinueOutcome = iota + 1
	// ContinueWaiting: the terminal hasn't confirmed the number (Number,
	// again) or its generation isn't live yet.
	ContinueWaiting
	// ContinueGone: no attempt this browser holds.
	ContinueGone
)

// PairContinue is Continue's answer.
type PairContinue struct {
	Outcome         ContinueOutcome
	Handoff, Number string
}

// HandoffOutcome is what came of a handoff token.
type HandoffOutcome int

const (
	// HandoffLive: the token is this pairing's, unspent, in its ten
	// minutes.
	HandoffLive HandoffOutcome = iota + 1
	// HandoffSet: exchanged; Token goes in the session cookie.
	HandoffSet
	// HandoffGone: spent, expired, unknown or another record's.
	HandoffGone
)

// PairHandoff is Handoff's answer.
type PairHandoff struct {
	Outcome HandoffOutcome
	Token   string
}

// phoneReq is an admitted phone request's guard and identity, in its
// context.
type phoneReq struct {
	g      PhoneGuard
	id     PhoneID
	origin string
}

type phoneKey struct{}

// phoneOf is the phone a request came from; false elsewhere.
func phoneOf(r *http.Request) (phoneReq, bool) {
	p, ok := r.Context().Value(phoneKey{}).(phoneReq)
	return p, ok
}

// phoneSession reports whether r carries id's session: any phone cookie
// (another server on this name can plant one) whose SHA-256 is the
// record's, compared in constant time.
func phoneSession(r *http.Request, id PhoneID) bool {
	if !id.Paired || len(id.Session) != 64 {
		return false
	}
	ok := false
	for _, c := range r.Cookies() {
		if c.Name != PhoneCookie || len(c.Value) != 64 {
			continue
		}
		sum := sha256.Sum256([]byte(c.Value))
		if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(id.Session)) == 1 {
			ok = true
		}
	}
	return ok
}

// PhoneHandler is the phone listener's guard and its routes (docs/phone.md,
// "Requests"), in order: Host exactly the certificate's name and port;
// Sec-Fetch-Site same-origin, or none for a GET or HEAD navigation the
// user started (a Home Screen launch), so nothing another site or app
// started, same-site or cross-site, gets past it (a worker script's
// fetch may leave it out, phoneWorkerCheck);
// Origin exactly the listener's on anything but GET and HEAD; the
// connection a live phone's (Identify); HEAD only on a page, a static
// file or a part; then the session cookie, which every route but the
// pairing ones needs, and with it a none navigation reaches only a page
// (phonePageRoute). A navigation without a session
// gets the gate's page in place (phoneGate). Only Phone and PhoneOnly
// routes exist here, and only phoneClass answers.
func (s *Server) PhoneHandler(g PhoneGuard) http.Handler { return s.phoneHandler(g, Routes) }

// phoneHandler is PhoneHandler over a route table: Routes, or a test's
// copy of it with a route added (TestPhoneAffirmative).
func (s *Server) phoneHandler(g PhoneGuard, routes []Route) http.Handler {
	mux := routeMux(routes, onPhone, func(rt *Route) http.Handler { return routed(rt, phoneDeadlines(rt, rt.Handler(s))) })
	table := map[string]*Route{}
	for i := range routes {
		if rt := &routes[i]; onPhone(rt) {
			table[rt.Method+" "+rt.Pattern] = rt
		}
	}
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w := &policyWriter{ResponseWriter: rw, r: r, check: s.Auth.check, phone: true}
		if !WorkerGate(r, true) {
			http.NotFound(w, r)
			return
		}
		if r.RequestURI == "*" {
			// OPTIONS * (net/http's own answer is off on the phone listener).
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		host := g.Host()
		if host == "" || r.Host != host {
			http.Error(w, "misdirected request", http.StatusMisdirectedRequest)
			return
		}
		w.origin = "https://" + host
		_, pat := mux.Handler(r)
		rt := table[pat]
		// The Home Screen's exemption is for the two paths as spelled: the
		// mux names a route's pattern for a path it would only redirect
		// or decode (//phone/icon.png, /phone/%69con.png) too, and a flag
		// set on a third route by mistake exempts nothing.
		home := rt != nil && rt.HomeScreen && r.URL.EscapedPath() == rt.Pattern &&
			(rt.Pattern == PhoneIconPath || rt.Pattern == PhoneLaunchPath)
		// One Sec-Fetch-Site field or none: the checks below read the
		// first, and a second could say what the first denies. What
		// carries Service-Worker here has passed WorkerGate.
		if len(r.Header.Values("Sec-Fetch-Site")) > 1 || !phoneSite(r) && !(home && phoneHomeScreenSite(r)) && !phoneWorkerCheck(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		origin := "https://" + host
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Origin") != origin {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		id, ok := g.Identify(r)
		if !ok {
			http.Error(w, "not a paired phone", http.StatusForbidden)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), phoneKey{}, phoneReq{g: g, id: id, origin: origin}))
		w.r = r // the check sees a phone's answer as one
		if r.Method == http.MethodHead && !phoneHead(rt) {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// A navigation the user started reaches a page and nothing else: a
		// preview's slot and token, a part, a stream are the page's own
		// fetches. Without a session it gets the gate, which does no work.
		launch := r.Header.Get("Sec-Fetch-Site") == "none" && !phonePageRoute(rt) && !home
		session := phoneSession(r, id)
		if session {
			g.SessionSeen(id)
		}
		switch {
		case launch && (session || rt != nil && rt.Pairing):
			http.Error(w, "open pneu from its Home Screen app", http.StatusForbidden)
			return
		case rt != nil && rt.Pairing:
		case session:
			if Navigation(r) && g.TakeClearSite(id) {
				w.clearSite = true
			}
		case (r.Method == http.MethodGet || r.Method == http.MethodHead) && Navigation(r) && !hasWorkerHeader(r):
			s.phoneGate(w, r, id)
			w.finish()
			return
		default:
			http.Error(w, "no session: open pneu from its Home Screen app", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
		w.finish()
	})
}

// phoneLongRoute reports whether rt outlasts the phone listener's own read
// and write deadlines (30 seconds each): a photo going up over cellular,
// and a send that waits for the account lock and then gmi. Named, not
// "any route with a long Wait": /part's zip listing stays at 30 seconds
// (docs/phone-compose.md, section 6).
func phoneLongRoute(rt *Route) bool {
	return rt.Method == http.MethodPost && (rt.Pattern == "/send" || rt.Pattern == "/outbox/{draft}")
}

// phoneDeadlines gives a phoneLongRoute's request read and write deadlines
// of its route's Wait from now, before its handler reads the body. It runs
// inside the mux, so only past the guard's site, Origin and session
// checks; an upload's only once its draft id is valid, so a body the
// handler refuses unread is drained, if at all, under the listener's own
// limit. A Wait no longer than the listener's own changes nothing. A
// connection that can't take them keeps the listener's, and says which in
// a fixed category.
func phoneDeadlines(rt *Route, next http.Handler) http.Handler {
	if !phoneLongRoute(rt) || rt.Wait <= PhoneWriteWait {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rt.Pattern == "/outbox/{draft}" && !draftDirRE.MatchString(r.PathValue("draft")) {
			next.ServeHTTP(w, r)
			return
		}
		rc := http.NewResponseController(w)
		at := time.Now().Add(rt.Wait)
		readErr, writeErr := rc.SetReadDeadline(at), rc.SetWriteDeadline(at)
		kept := ""
		switch {
		case readErr != nil && writeErr != nil:
			kept = "read and write deadlines"
		case readErr != nil:
			kept = "read deadline"
		case writeErr != nil:
			kept = "write deadline"
		}
		if kept != "" {
			log.Printf("phone: %s %s keeps the listener's %s: not extended", rt.Method, rt.Pattern, kept)
		}
		next.ServeHTTP(w, r)
	})
}

// phoneSite reports whether r says it came from the phone's own pages:
// Sec-Fetch-Site same-origin, or none on a GET or HEAD top-level
// navigation, which is what the user starts (the Home Screen launch, a
// URL typed in). A fetch, a form or a subresource is same-origin or it is
// another site's: a page on another port of this name is same-site and
// gets the strict cookie, and nothing from there is the phone's own.
func phoneSite(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin":
		return true
	case "none":
		return (r.Method == http.MethodGet || r.Method == http.MethodHead) && Navigation(r)
	}
	return false
}

// phoneHomeScreenSite reports whether r may be the phone's system reading
// the Home Screen icon or a launch image: iOS fetches them itself when
// the user taps Add to Home Screen, outside the page, so the request may
// say nothing of where it came from, or none. Another site's request
// (same-site, cross-site) says so and is refused as everywhere. They are
// public files, the same for everyone, and the connection is still a
// live phone's (Identify).
func phoneHomeScreenSite(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "none", "same-origin":
		return true
	}
	return false
}

// phoneWorkerCheck reports whether r is iOS's own check for a newer worker
// script, about a second after a launch: the browser makes it outside any
// page, with the session's cookie, Service-Worker: script and no
// Sec-Fetch-Site (measured, docs/phone-local.md "The next morning"). It is
// read only past WorkerGate, which lets Service-Worker through on a GET of
// exactly the two worker paths, and the session is still needed. A field
// that is there, an empty one included, is judged by phoneSite.
func phoneWorkerCheck(r *http.Request) bool {
	_, said := r.Header["Sec-Fetch-Site"]
	return !said && workerScript(r)
}

// phonePageRoute reports whether rt answers an app page, a compose form
// (GET /compose and /reply, docs/phone-compose.md section 7) or the shell: the
// only routes a navigation the user started (Sec-Fetch-Site none) may
// reach. Anything else, a preview that takes a slot and issues a token or
// a stream, is the page's own fetch, same-origin.
func phonePageRoute(rt *Route) bool {
	return rt != nil && rt.Method == http.MethodGet && rt.Location == LocNone &&
		(slices.Contains(rt.Types[PolicyApp], "text/html") || slices.Contains(rt.Types[PolicyCompose], "text/html") ||
			slices.Contains(rt.Types[PolicyPhoneShell], "text/html"))
}

// phoneHead reports whether HEAD may reach rt on the phone. net/http hands
// a HEAD to the GET handler, which does all its work; only a page, a
// static file (/static/ and the shell's, the Versioned routes) or a part,
// which a browser may HEAD, are worth that. A preview, a listing or
// /events never are.
func phoneHead(rt *Route) bool {
	return phonePageRoute(rt) || rt != nil && rt.Method == http.MethodGet && (rt.Versioned || rt.Disposition == DispPart || rt.HomeScreen)
}

// PhoneError refuses a request on the phone listener before PhoneHandler
// sees it (the listener's own connection checks), through the phone's
// policy writer like every other answer there.
func (s *Server) PhoneError(rw http.ResponseWriter, r *http.Request, msg string, code int) {
	w := &policyWriter{ResponseWriter: rw, r: r, check: s.Auth.check, phone: true}
	http.Error(w, msg, code)
}

// phonePage is phone.html's data. Every one of its pages links the web
// app manifest, so an icon added from any of them opens the shell. The
// handoff and signin kinds are two static blocks each: the browser's,
// shown, and the Home Screen app's, `hidden` in the markup, which only
// pair.js shows, and only in the app (docs/phone.md, "As built: pairing
// by QR", review fixes).
type phonePage struct {
	Kind    string // pair | number | handoff | signin | message
	Message string
	Number  string
	Attempt string
}

func (s *Server) renderPhone(w http.ResponseWriter, status int, p phonePage) {
	usePolicy(w, PolicyPhonePair)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.pages["phone"].ExecuteTemplate(w, "phone", p); err != nil {
		log.Printf("render phone: %v", err)
	}
}

// phoneGate answers a navigation without a session, at whatever path it
// asked for: a phone being paired gets the pairing form; a paired one
// with a live handoff the handoff page; any other paired one the signin
// page (phoneSignin). Never a redirect, and no link that goes round:
// since pairing by QR a browser tab never holds a session, so a tab gets
// only words, and the Home Screen app gets the pairing form.
func (s *Server) phoneGate(w *policyWriter, r *http.Request, id PhoneID) {
	w.route = &phoneGate
	if !id.Paired {
		s.renderPhone(w, http.StatusOK, phonePage{Kind: "pair"})
		return
	}
	if g, ok := phoneOf(r); ok {
		for _, t := range handoffTokens(r) {
			if g.g.Handoff(id, t, false).Outcome == HandoffLive {
				s.renderPhone(w, http.StatusOK, phonePage{Kind: "handoff"})
				return
			}
		}
	}
	s.phoneSignin(w, http.StatusOK, id, "")
}

// phoneSignin is the page for a request without a session that has no
// pairing to finish: the pairing form for a phone being paired (with msg),
// and for a paired one the signin page. In a browser tab that page says
// only that the phone pairs through its Home Screen icon (a tab is never
// signed in, so there is nothing to go round to). In the Home Screen app
// (an icon whose handoff expired, a wake, a restart, an icon added before
// Continue, an icon that started without the browser's cookies) it is the
// pairing form, with the way to a new code: pneu phone remove, then add,
// at the server, and the code typed here. That code pairs the app in
// place: its Continue's handoff goes to the app, whose handoff page sends
// it at once.
func (s *Server) phoneSignin(w http.ResponseWriter, status int, id PhoneID, msg string) {
	if !id.Paired {
		s.renderPhone(w, status, phonePage{Kind: "pair", Message: msg})
		return
	}
	s.renderPhone(w, status, phonePage{Kind: "signin", Message: msg})
}

// handoffTokens are the well-formed handoff cookies r carries (another
// server on this name can plant one too), at most four.
func handoffTokens(r *http.Request) []string {
	var out []string
	for _, c := range r.Cookies() {
		if c.Name == PhoneHandoffCookie && hexToken(c.Value) && len(out) < 4 {
			out = append(out, c.Value)
		}
	}
	return out
}

// hexToken: 64 lowercase hex digits, as the daemon mints a token.
func hexToken(v string) bool {
	if len(v) != 64 {
		return false
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// setHandoffCookie sets the handoff cookie to v, or expires it when v is "".
func setHandoffCookie(w http.ResponseWriter, v string) {
	age := PhoneHandoffAge
	if v == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{
		Name: PhoneHandoffCookie, Value: v, Path: "/", MaxAge: age,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

// maxPairForm bounds the pairing forms' bodies.
const maxPairForm = 4 << 10

// pairForm reads the one field a pairing form posts, exactly once.
func pairForm(w http.ResponseWriter, r *http.Request, field string) (string, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxPairForm)
	if err := r.ParseForm(); err != nil {
		return "", false
	}
	vs := r.PostForm[field]
	if len(vs) != 1 || len(vs[0]) > 128 {
		return "", false
	}
	return vs[0], true
}

// The pairing pages' fixed words: nothing typed is ever shown back.
var pairWords = map[PairOutcome]string{
	PairEnded:      "This pairing has ended after too many wrong tries. Run pneu phone remove, then pneu phone add, at the server.",
	PairExpired:    "This code has expired. Run pneu phone remove, then pneu phone add, at the server.",
	PairUsed:       "This code was already entered. Run pneu phone remove, then pneu phone add, at the server.",
	PairNotPairing: "This phone is paired already.",
	PairFailed:     "pneu couldn't record this try, so nothing happened. Try again.",
}

// phonePair is POST /phone/pair: a code typed on the phone being paired.
func (s *Server) phonePair(w http.ResponseWriter, r *http.Request) {
	p, _ := phoneOf(r)
	code, ok := pairForm(w, r, "code")
	if !ok {
		s.renderPhone(w, http.StatusBadRequest, phonePage{Kind: "pair", Message: "Type the code pneu phone add printed, then tap Pair."})
		return
	}
	e := p.g.EnterCode(p.id, code)
	switch e.Outcome {
	case PairRight:
		s.renderPhone(w, http.StatusOK, phonePage{Kind: "number", Number: e.Number, Attempt: e.Attempt})
	case PairWrong:
		msg := "That isn't the code. One more try before this pairing ends."
		if e.Left != 1 {
			msg = "That isn't the code. " + strconv.Itoa(e.Left) + " more tries before this pairing ends."
		}
		s.renderPhone(w, http.StatusBadRequest, phonePage{Kind: "pair", Message: msg})
	case PairNotPairing:
		if !phoneSession(r, p.id) {
			// The signin page's form, before a new code was made: the
			// record is still paired.
			s.phoneSignin(w, http.StatusConflict, p.id, phoneStillPaired)
			return
		}
		s.renderPhone(w, http.StatusConflict, phonePage{Kind: "message", Message: pairWords[PairNotPairing]})
	default:
		msg, ok := pairWords[e.Outcome]
		if !ok {
			msg = pairWords[PairFailed]
		}
		s.renderPhone(w, http.StatusConflict, phonePage{Kind: "message", Message: msg})
	}
}

// phoneStillPaired is the signin page's word for a code typed while the
// record is still paired: no new code exists yet.
const phoneStillPaired = "This phone is still paired at the server, so there is no new code yet."

// phoneContinue is POST /phone/pair/continue: once the terminal has
// confirmed the number, for the browser that holds the attempt, a
// handoff cookie and a 303 to the shell's path, where the gate shows the
// handoff page. Never the session: that comes only from the handoff's
// exchange (phoneHandoff), in the Home Screen app. A browser that already
// carries the session (Back to the number page after the handoff) goes on
// to the shell. A paired phone's Continue that finds no attempt (the app
// is in and the pairing done, its ten minutes up, a wake or a restart)
// gets the signin page, as the gate would: in a tab, words alone.
func (s *Server) phoneContinue(w http.ResponseWriter, r *http.Request) {
	p, _ := phoneOf(r)
	attempt, ok := pairForm(w, r, "attempt")
	if !ok {
		s.renderPhone(w, http.StatusBadRequest, phonePage{Kind: "message", Message: "Start again from the code."})
		return
	}
	if phoneSession(r, p.id) {
		http.Redirect(w, r, PhoneShellPath, http.StatusSeeOther)
		return
	}
	c := p.g.Continue(p.id, attempt)
	switch c.Outcome {
	case ContinueSet:
		setHandoffCookie(w, c.Handoff)
		http.Redirect(w, r, PhoneShellPath, http.StatusSeeOther)
	case ContinueWaiting:
		s.renderPhone(w, http.StatusConflict, phonePage{Kind: "number", Number: c.Number, Attempt: attempt,
			Message: "Type the number at the terminal first, then tap Continue."})
	default:
		if p.id.Paired {
			s.phoneSignin(w, http.StatusGone, p.id, phoneHandoffGone)
			return
		}
		s.renderPhone(w, http.StatusGone, phonePage{Kind: "message", Message: "This pairing isn't this browser's, or has ended. Run pneu phone remove, then pneu phone add, at the server."})
	}
}

// phoneHandoffGone is the handoff's one refusal, on the signin page:
// spent, expired, unknown or another record's, said alike.
const phoneHandoffGone = "pneu couldn't finish pairing here: the pairing was used already, its ten minutes are up, or pneu restarted."

// phoneHandoff is POST /phone/pair/handoff, the handoff page's form,
// which its script sends only in the Home Screen app: the session cookie
// for a live handoff cookie, the handoff cookie expired, and a 303 to the
// shell. The first time it hands the session to a browser that doesn't
// carry it, it arms Clear-Site-Data, which the 303's GET of the shell
// takes, so a new pairing starts with no shell, copy or worker left from
// before it. A browser that carries the session already gets the 303
// alone. Anything else (a form with any field included) is one fixed 410,
// the signin page with phoneHandoffGone, and the handoff cookie expired.
func (s *Server) phoneHandoff(w http.ResponseWriter, r *http.Request) {
	p, _ := phoneOf(r)
	r.Body = http.MaxBytesReader(w, r.Body, maxPairForm)
	if err := r.ParseForm(); err != nil || len(r.PostForm) != 0 {
		setHandoffCookie(w, "")
		s.phoneSignin(w, http.StatusGone, p.id, phoneHandoffGone)
		return
	}
	if phoneSession(r, p.id) {
		setHandoffCookie(w, "")
		http.Redirect(w, r, PhoneShellPath, http.StatusSeeOther)
		return
	}
	for _, t := range handoffTokens(r) {
		h := p.g.Handoff(p.id, t, true)
		if h.Outcome != HandoffSet || !hexToken(h.Token) {
			continue
		}
		http.SetCookie(w, &http.Cookie{
			Name: PhoneCookie, Value: h.Token, Path: "/", MaxAge: PhoneCookieAge,
			Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		setHandoffCookie(w, "")
		p.g.ArmClearSite(p.id)
		http.Redirect(w, r, PhoneShellPath, http.StatusSeeOther)
		return
	}
	setHandoffCookie(w, "")
	s.phoneSignin(w, http.StatusGone, p.id, phoneHandoffGone)
}

// PhoneIconPath is the Home Screen icon's route. The pages link it with a
// ?v= of the file's hash (TestPhoneIcon holds the two together): iOS
// keeps the icon it read when the app was added, and Safari keeps its
// own copy by URL, so a changed icon needs a changed URL to be seen even
// on a fresh add.
const PhoneIconPath = "/phone/icon.png"

// phoneIcon is the Home Screen icon: brand/touch-icon.svg at 180 pixels,
// opaque and square to the edge (iOS cuts the corners itself and paints
// transparency black).
func (s *Server) phoneIcon(w http.ResponseWriter, r *http.Request) {
	b, err := templateFS.ReadFile("templates/phone-icon.png")
	if err != nil {
		http.Error(w, "no icon", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	if r.Method != http.MethodHead {
		w.Write(b)
	}
}

// phoneCSS is the phone pages' stylesheet.
func (s *Server) phoneCSS(w http.ResponseWriter, r *http.Request) {
	b, err := templateFS.ReadFile("templates/phone.css")
	if err != nil {
		http.Error(w, "no stylesheet", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Write(b)
}

// phonePairJS is the pairing pages' script: the code field's dash, a code
// from the address's fragment, and the handoff page's form.
func (s *Server) phonePairJS(w http.ResponseWriter, r *http.Request) {
	b, err := templateFS.ReadFile("templates/pair.js")
	if err != nil {
		http.Error(w, "no script", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Write(b)
}
