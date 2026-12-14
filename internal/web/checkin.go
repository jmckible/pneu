package web

import (
	"net/http"
	"strconv"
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
// and, if it does, the record's reset number and the oldest shell. It
// reads nothing else of the request and nothing of mail or accounts. Only
// at its path as spelled with no query: anything else is a 404.
func (s *Server) phoneCheckin(w http.ResponseWriter, r *http.Request) {
	p, ok := phoneOf(r)
	if !ok || r.URL.EscapedPath() != PhoneCheckinPath || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	b := []byte(`{"version":1,"session":false}`)
	if phoneSession(r, p.id) {
		b = []byte(`{"version":1,"session":true,"reset":` + strconv.FormatUint(p.id.Reset, 10) + `,"oldest":` + strconv.Itoa(oldestShell) + `}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}
