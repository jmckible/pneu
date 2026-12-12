package web

import (
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/jmckible/pneu/internal/control"
)

// Policy is a response's security class: the complete set of security
// headers it carries. Handlers choose a class; nothing else sets those
// headers. The response names its class in Pneu-Policy, which the client
// proxy (docs/client.md, "Proxy rules") checks against the route table and
// then re-applies with the same Apply, so the two modes can't drift.
type Policy string

const (
	// PolicyApp is an app page, or any HTML the app answers with (a GET
	// redirect's body): AppCSP on top of the base set.
	PolicyApp Policy = "app"
	// PolicyCompose is PolicyApp with Referrer-Policy same-origin: under
	// no-referrer Chromium sends "Origin: null" on the form's POST, which
	// Auth refuses. Only /compose, /reply and /send's re-render are forms.
	PolicyCompose Policy = "compose"
	// PolicyData is everything that isn't a document: JSON, SSE, CSS,
	// scripts, plain-text errors. No CSP: none applies to a subresource,
	// and Check refuses these types as HTML.
	PolicyData Policy = "data"
	// PolicyPart is a message part: a sandbox CSP, so if one is ever
	// navigated to and rendered it runs nothing.
	PolicyPart Policy = "part-sandbox"
	// PolicyPDF is a PDF part, the one frameable response: Chromium's viewer
	// refuses a sandbox CSP, so it gets frame-ancestors 'self' and
	// SAMEORIGIN in place of the sandbox and DENY.
	PolicyPDF Policy = "part-pdf"
	// PolicyStaticSVG is an SVG under /static/ (the favicon): an image to
	// <img> and <link rel=icon>, but a scriptable document if navigated
	// to, so a sandbox with nothing to load. Not PolicyPart: that one is
	// the part route's, with img-src 'self' the favicon doesn't need.
	PolicyStaticSVG Policy = "static-svg"
	// PolicyPhonePair is the phone listener's own pages (docs/phone.md,
	// "Requests"): the pairing form, the number and the one-tap page. No
	// script, nothing to load but its
	// own stylesheet, forms that post only to itself, and Referrer-Policy
	// same-origin as compose's, so the form's POST carries its Origin.
	PolicyPhonePair Policy = "phone-pair"
	// PolicyPhoneApp and PolicyPhoneCompose are PolicyApp and
	// PolicyCompose on the phone listener (docs/phone.md, "Requests"):
	// its writer maps a route's class to its twin at the header write. The
	// design gives the twins worker-src naming the one worker script; until
	// that script exists, with its own policy and the refusal of every
	// other Service-Worker request, they keep AppCSP's 'none', so nothing
	// on the phone's origin can become a worker before then.
	PolicyPhoneApp     Policy = "phone-app"
	PolicyPhoneCompose Policy = "phone-compose"
)

// phonePairCSP is PolicyPhonePair's policy.
const phonePairCSP = "default-src 'none'; style-src 'self'; img-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// phoneAppCSP is the phone twins' policy (AppCSP until the worker step).
const phoneAppCSP = AppCSP

// phoneTwin is the class p answers as on the phone listener: an app page
// as phone-app, a form as phone-compose, anything else as itself.
func phoneTwin(p Policy) Policy {
	switch p {
	case PolicyApp:
		return PolicyPhoneApp
	case PolicyCompose:
		return PolicyPhoneCompose
	}
	return p
}

// phoneClass reports whether p may answer on the phone listener: its own
// pages, the twins, data, a part under its sandbox and the static SVG's.
// Never the desk's page classes (they answer as their twins) and never
// part-pdf, the one frameable answer: a phone's PDF is a sandboxed
// attachment (docs/phone.md, "Mail on an HTTPS origin").
func phoneClass(p Policy) bool {
	switch p {
	case PolicyPhonePair, PolicyPhoneApp, PolicyPhoneCompose, PolicyData, PolicyPart, PolicyStaticSVG:
		return true
	}
	return false
}

// PolicyHeader names a response's class.
const PolicyHeader = "Pneu-Policy"

// staticSVGCSP is PolicyStaticSVG's policy.
const staticSVGCSP = "sandbox; default-src 'none'; style-src 'unsafe-inline'"

// partCSP is PolicyPart's policy.
const partCSP = "sandbox; default-src 'none'; img-src 'self'; style-src 'unsafe-inline'"

// securityHeaders are the headers Apply owns: whatever a handler (or
// net/http, or an upstream) put in them is replaced.
var securityHeaders = []string{
	"X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options",
	"Cross-Origin-Resource-Policy", "Cross-Origin-Opener-Policy",
	"Content-Security-Policy", "Content-Security-Policy-Report-Only", PolicyHeader,
	"Clear-Site-Data", InstanceHeader,
}

// InstanceHeader carries this process's random instance id
// (control.Instance) on every answer, so pneu update can tell that the
// HTTP listener it reached is the process the control socket names, not
// an old one still holding the port. It only tells process starts apart;
// pages can read it, which tells them nothing (no CORS is ever granted).
const InstanceHeader = "Pneu-Instance"

// ClearSiteData is what a navigation gets once Reset window data is armed
// (Auth.ArmClearSite): the origin's cache and storage, a service worker's
// registration with them. Not cookies: the session stays.
const ClearSiteData = `"cache", "storage"`

var errPolicy = errors.New("unknown policy class")

// Apply replaces h's security headers with p's complete set.
func (p Policy) Apply(h http.Header) error {
	if !p.valid() {
		return errPolicy
	}
	for _, k := range securityHeaders {
		h.Del(k)
	}
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	// Other ports of pneu.localhost are same-site: without these a page
	// there could embed our responses (CORP) or keep a handle on our window
	// (COOP).
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	switch p {
	case PolicyApp:
		h.Set("Content-Security-Policy", AppCSP)
	case PolicyCompose:
		h.Set("Content-Security-Policy", AppCSP)
		h.Set("Referrer-Policy", "same-origin")
	case PolicyPart:
		h.Set("Content-Security-Policy", partCSP)
	case PolicyPDF:
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Content-Security-Policy", "frame-ancestors 'self'")
	case PolicyStaticSVG:
		h.Set("Content-Security-Policy", staticSVGCSP)
	case PolicyPhonePair:
		h.Set("Content-Security-Policy", phonePairCSP)
		h.Set("Referrer-Policy", "same-origin")
	case PolicyPhoneApp:
		h.Set("Content-Security-Policy", phoneAppCSP)
	case PolicyPhoneCompose:
		h.Set("Content-Security-Policy", phoneAppCSP)
		h.Set("Referrer-Policy", "same-origin")
	}
	h.Set(PolicyHeader, string(p))
	h.Set(InstanceHeader, control.Instance())
	return nil
}

func (p Policy) valid() bool {
	switch p {
	case PolicyApp, PolicyCompose, PolicyData, PolicyPart, PolicyPDF, PolicyStaticSVG, PolicyPhonePair, PolicyPhoneApp, PolicyPhoneCompose:
		return true
	}
	return false
}

// policyWriter applies the response's class and its route's cache rule at
// the one header write. A handler that named no class gets PolicyApp for
// HTML and PolicyData for anything else, decided from the Content-Type as
// written. Unwrap keeps http.ResponseController (SSE flushing) working.
type policyWriter struct {
	http.ResponseWriter
	r      *http.Request
	route  *Route // nil until the table's handler runs (middleware refusals, mux 404s)
	policy Policy // "" until usePolicy
	wrote  bool
	// untyped: the header went without a Content-Type (Untyped), so no
	// body may follow: net/http would sniff one.
	untyped bool
	// clearSite: this response carries ClearSiteData (Auth.ArmClearSite).
	clearSite bool
	// check sees every response once its headers are final, and whether
	// the phone's writer answered it; tests only.
	check func(rt *Route, status int, h http.Header, r *http.Request, phone bool)
	// phone: the phone listener's writer, where a class answers as its
	// phoneTwin and only phoneClass answers; refused, a response the
	// handler built under another class (its body is dropped for a fixed
	// 500).
	phone, refused bool
}

func (w *policyWriter) WriteHeader(code int) {
	if code < 200 {
		// An informational response would go out with whatever the map
		// holds, unpoliced, and then read as the one header write. Swallowed:
		// the class applies at the final status (docs/client.md, N5).
		return
	}
	if w.wrote {
		w.ResponseWriter.WriteHeader(code) // net/http's superfluous-call warning
		return
	}
	w.wrote = true
	h := w.Header()
	p := w.policy
	switch {
	case p == "":
		p = PolicyData
		if isHTML(h.Get("Content-Type")) {
			p = PolicyApp
		}
	case code >= 400 && (p == PolicyPart || p == PolicyPDF || p == PolicyStaticSVG):
		// ServeContent's own errors (416, 412) are text/plain messages,
		// not the file: plain data, without the file's disposition.
		p = PolicyData
		h.Del("Content-Disposition")
		h.Set("Content-Type", "text/plain; charset=utf-8") // a 412 has no body, and kept the file's type
	}
	if w.phone && w.route != nil && onPhone(w.route) {
		// Only a phone route's answer is the phone's page: anything else
		// built as app (the mux's canonicalizing redirect) stays app and
		// is refused below (review U4).
		p = phoneTwin(p)
	}
	if w.phone && !phoneClass(p) {
		// The route's identifier from the table, never the request's own
		// path or method: a path the mux canonicalizes (and redirects)
		// is the phone's text (review U4).
		route := "no route"
		if w.route != nil {
			route = w.route.Method + " " + w.route.Pattern
		}
		log.Printf("phone: refused a %s answer (%s)", p, route)
		for _, k := range []string{"Content-Disposition", "Content-Length", "Content-Range", "Location", "ETag", "Last-Modified", "Set-Cookie"} {
			h.Del(k)
		}
		h.Set("Content-Type", "text/plain; charset=utf-8")
		code, p, w.route, w.refused = http.StatusInternalServerError, PolicyData, nil, true
	}
	if h.Get("Content-Type") == "" {
		if Untyped(code) {
			w.untyped = true
		} else {
			// Never left to net/http's sniffing, which ignores nosniff.
			h.Set("Content-Type", "text/plain; charset=utf-8")
		}
	}
	if code == http.StatusNotModified || code == http.StatusNoContent {
		// No representation, so nothing to dispose of (ServeContent's 304
		// drops the part's type and keeps its disposition).
		h.Del("Content-Disposition")
	}
	p.Apply(h)
	if w.clearSite {
		h.Set("Clear-Site-Data", ClearSiteData)
	}
	cache := CacheNoStore
	if w.route != nil {
		cache = w.route.Cache
	}
	h.Set("Cache-Control", string(cache))
	if w.check != nil {
		w.check(w.route, code, h, w.r, w.phone)
	}
	w.ResponseWriter.WriteHeader(code)
	if w.refused {
		io.WriteString(w.ResponseWriter, "no phone class for this answer\n")
	}
}

func (w *policyWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		if w.Header().Get("Content-Type") == "" {
			// What net/http would sniff anyway; decided here so it is seen.
			w.Header().Set("Content-Type", http.DetectContentType(b))
		}
		w.WriteHeader(http.StatusOK)
	}
	if w.refused {
		return 0, errPhoneClass
	}
	if w.untyped && len(b) > 0 {
		return 0, ErrUntypedBody
	}
	return w.ResponseWriter.Write(b)
}

// ErrUntypedBody: a body after a header write without a Content-Type
// (Untyped). It's refused rather than left to net/http to sniff.
var ErrUntypedBody = errors.New("web: a body on an untyped response")

var errPhoneClass = errors.New("web: no phone class for this answer")

func (w *policyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// FlushError is what http.ResponseController finds before unwrapping: a
// flush ahead of the header write would otherwise send the headers
// without the class.
func (w *policyWriter) FlushError() error {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// finish writes the headers of a response the handler never wrote to.
func (w *policyWriter) finish() {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
}

// findPolicyWriter unwraps w to the middleware's writer, if any.
func findPolicyWriter(w http.ResponseWriter) *policyWriter {
	for {
		switch v := w.(type) {
		case *policyWriter:
			return v
		case interface{ Unwrap() http.ResponseWriter }:
			w = v.Unwrap()
		default:
			return nil
		}
	}
}

// usePolicy chooses the response's class; call it before the header write.
// Outside the middleware (a handler under test on its own) it applies the
// class at once.
func usePolicy(w http.ResponseWriter, p Policy) {
	if pw := findPolicyWriter(w); pw != nil {
		pw.policy = p
		return
	}
	p.Apply(w.Header())
}
