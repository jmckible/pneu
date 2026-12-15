package web

import (
	"net/http"
	"strconv"
	"strings"
)

// The shell's check-in (docs/phone-local.md, "The check-in" and "As
// built: 1c"): one GET the shell makes after it has painted and on every
// return, answered with a versioned JSON object the shell acts on only
// when it is well formed. A Pairing route, so a phone without a session
// is told so in words: the shell retires on that, where a refusal would
// look like an outage.
const PhoneCheckinPath = "/phone/checkin"

// oldestShell is the oldest shell (shell.js SHELL_NUMBER) this build
// supports: a shell under it retires at its next check-in. Raise it only
// to retire the shells under it, never past the shell this build serves
// (TestShellNumber).
const oldestShell = 1

// phoneCheckin answers whether the request carries this phone's session
// and, if it does, the pairing's reset mark and the oldest shell. It
// reads nothing else of the request and nothing of mail or accounts. Only
// at its path as spelled with no query: anything else is a 404. A session
// whose mark isn't known (resets.json didn't read) is a 503, which the
// shell acts on as an outage: it removes nothing.
func (s *Server) phoneCheckin(w http.ResponseWriter, r *http.Request) {
	p, ok := phoneOf(r)
	if !ok || r.URL.EscapedPath() != PhoneCheckinPath || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	b := []byte(`{"version":1,"session":false}`)
	if phoneSession(r, p.id) {
		if !validMark(p.id.Reset) {
			http.Error(w, "the reset mark isn't known", http.StatusServiceUnavailable)
			return
		}
		b = []byte(`{"version":1,"session":true,"reset":"` + p.id.Reset + `","oldest":` + strconv.Itoa(oldestShell) + `}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}

// validMark reports whether m is a reset mark as the shell reads one:
// digits, one dot, digits (shell.js MARK), so it goes into the answer's
// JSON string as it is, with nothing to escape.
func validMark(m string) bool {
	whole, frac, ok := strings.Cut(m, ".")
	return ok && digits(whole, 20) && digits(frac, 7)
}

func digits(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
