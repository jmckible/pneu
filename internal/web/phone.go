package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
	"net/url"
	"strconv"
)

// PhoneCookie carries a paired phone's session (docs/phone.md, "Identity"):
// a 256-bit token made at pairing, of which the server keeps only the
// SHA-256. __Host-: Secure, Path=/, no Domain, so no sibling host sets it.
const PhoneCookie = "__Host-pneu-phone"

// PhoneCookieAge is the session cookie's Max-Age: 400 days, the most a
// browser keeps.
const PhoneCookieAge = 400 * 24 * 60 * 60

// PhoneID is the phone a request's connection was admitted for, as the
// live generation of phones.json has it.
type PhoneID struct {
	Name, Node string
	// Paired: the record is paired, with Session the SHA-256 (hex) of its
	// token. Otherwise it is being paired, and Pairing (its code's hash)
	// names this pairing.
	Paired           bool
	Session, Pairing string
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
	// Continue is the number page's button: the session token once the
	// number was confirmed at the terminal and that generation is live.
	Continue(id PhoneID, attempt string) PairContinue
	// TakeClearSite reports, once, that `pneu phone reset` armed
	// Clear-Site-Data for this phone.
	TakeClearSite(id PhoneID) bool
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
	// ContinueSet: Token goes in the cookie.
	ContinueSet ContinueOutcome = iota + 1
	// ContinueWaiting: the terminal hasn't confirmed the number (Number,
	// again) or its generation isn't live yet.
	ContinueWaiting
	// ContinueGone: no attempt this browser holds.
	ContinueGone
)

// PairContinue is Continue's answer.
type PairContinue struct {
	Outcome       ContinueOutcome
	Token, Number string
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
// Sec-Fetch-Site same-origin, or none for a navigation the user started;
// Origin exactly the listener's on anything but GET and HEAD; the
// connection a live phone's (Identify); then the session cookie, which
// every route but the pairing ones needs. A navigation without a session
// gets the gate's page in place: the pairing form for a phone being
// paired, the one-tap page for a paired one. Only Phone and PhoneOnly
// routes exist here, and only phoneClass answers.
func (s *Server) PhoneHandler(g PhoneGuard) http.Handler { return s.phoneHandler(g, Routes) }

// phoneHandler is PhoneHandler over a route table: Routes, or a test's
// copy of it that puts mail routes on the phone ahead of the step that
// does (docs/phone.md, "Build order").
func (s *Server) phoneHandler(g PhoneGuard, routes []Route) http.Handler {
	mux := routeMux(routes, onPhone, func(rt *Route) http.Handler { return routed(rt, rt.Handler(s)) })
	table := map[string]*Route{}
	for i := range routes {
		if rt := &routes[i]; onPhone(rt) {
			table[rt.Method+" "+rt.Pattern] = rt
		}
	}
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w := &policyWriter{ResponseWriter: rw, r: r, check: s.Auth.check, phone: true}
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
		if site := r.Header.Get("Sec-Fetch-Site"); site != "same-origin" && site != "none" {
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
		_, pat := mux.Handler(r)
		switch rt := table[pat]; {
		case rt != nil && rt.Pairing:
		case phoneSession(r, id):
			if Navigation(r) && g.TakeClearSite(id) {
				w.clearSite = true
			}
		case (r.Method == http.MethodGet || r.Method == http.MethodHead) && Navigation(r):
			s.phoneGate(w, r, id, origin)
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

// PhoneError refuses a request on the phone listener before PhoneHandler
// sees it (the listener's own connection checks), through the phone's
// policy writer like every other answer there.
func (s *Server) PhoneError(rw http.ResponseWriter, r *http.Request, msg string, code int) {
	w := &policyWriter{ResponseWriter: rw, r: r, check: s.Auth.check, phone: true}
	http.Error(w, msg, code)
}

// phonePage is phone.html's data.
type phonePage struct {
	Kind    string // pair | number | tap | home | message
	Message string
	Number  string
	Attempt string
	Href    string
	Name    string
}

func (s *Server) renderPhone(w http.ResponseWriter, status int, p phonePage) {
	usePolicy(w, PolicyPhonePair)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.pages["phone"].ExecuteTemplate(w, "phone", p); err != nil {
		log.Printf("render phone: %v", err)
	}
}

// phoneGate answers a navigation without a session: a phone being paired
// gets the pairing form, a paired one the one-tap page, a link to the
// path it asked for. A strict cookie isn't sent on a navigation another
// app started; the tap makes it a same-site one. Never an automatic
// redirect: the tap is what keeps Strict meaning something.
func (s *Server) phoneGate(w *policyWriter, r *http.Request, id PhoneID, origin string) {
	w.route = &phoneGate
	if !id.Paired {
		s.renderPhone(w, http.StatusOK, phonePage{Kind: "pair"})
		return
	}
	href := "/"
	if base, err := url.Parse(origin + "/"); err == nil {
		if u, err := localLocation(r.URL.RequestURI(), base); err == nil {
			if lu, err := url.Parse(u); err == nil {
				href = lu.RequestURI()
			}
		}
	}
	s.renderPhone(w, http.StatusOK, phonePage{Kind: "tap", Href: href})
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
		s.renderPhone(w, http.StatusBadRequest, phonePage{Kind: "pair", Message: "Type the code pneu phone add printed."})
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
	default:
		msg, ok := pairWords[e.Outcome]
		if !ok {
			msg = pairWords[PairFailed]
		}
		s.renderPhone(w, http.StatusConflict, phonePage{Kind: "message", Message: msg})
	}
}

// phoneContinue is POST /phone/pair/continue: the session cookie, once the
// terminal has confirmed the number, for the browser that holds the
// attempt.
func (s *Server) phoneContinue(w http.ResponseWriter, r *http.Request) {
	p, _ := phoneOf(r)
	attempt, ok := pairForm(w, r, "attempt")
	if !ok {
		s.renderPhone(w, http.StatusBadRequest, phonePage{Kind: "message", Message: "Start again from the code."})
		return
	}
	c := p.g.Continue(p.id, attempt)
	switch c.Outcome {
	case ContinueSet:
		http.SetCookie(w, &http.Cookie{
			Name: PhoneCookie, Value: c.Token, Path: "/", MaxAge: PhoneCookieAge,
			Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	case ContinueWaiting:
		s.renderPhone(w, http.StatusConflict, phonePage{Kind: "number", Number: c.Number, Attempt: attempt,
			Message: "Type the number at the terminal first, then press Continue."})
	default:
		s.renderPhone(w, http.StatusGone, phonePage{Kind: "message", Message: "This pairing isn't this browser's, or has ended. Run pneu phone add again at the server."})
	}
}

// phoneHome is the phone's one page while it has no mail: it is paired.
func (s *Server) phoneHome(w http.ResponseWriter, r *http.Request) {
	p, _ := phoneOf(r)
	s.renderPhone(w, http.StatusOK, phonePage{Kind: "home", Name: p.id.Name})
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
