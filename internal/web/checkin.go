package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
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

// snapshotWait bounds building the snapshot for the check-in and for
// PhoneSnapshotPath: a third of the phone listener's write deadline
// (PhoneWriteWait), so either answers in time whatever mail does, and a
// shell learns a reset or a retire while a scan is slow. A variable for
// tests.
var snapshotWait = PhoneWriteWait / 3

// phoneCheckin answers whether the request carries this phone's session
// and, if it does, the pairing's reset mark, the oldest shell and the
// SHA-256 of the snapshot PhoneSnapshotPath would answer now, built by the
// same function, so a copy that hashes to it is the server's and current.
// A snapshot that can't be built (over its bound, or not within
// snapshotWait) is "": the shell still acts on the mark and the oldest
// shell, and proves nothing. It reads nothing else of the request, and
// without the session nothing of mail or accounts. Only at its path as spelled with no query: anything else
// is a 404. A session whose mark isn't known (resets.json didn't read) is
// a 503, which the shell acts on as an outage: it removes nothing, and no
// mail is read for it.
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
		ctx, cancel := context.WithTimeout(r.Context(), snapshotWait)
		defer cancel()
		sum := ""
		if snap, err := s.snapshotBytes(ctx); err != nil && ctx.Err() != nil {
			log.Print("check-in: the snapshot wasn't built in time")
		} else if err != nil {
			log.Printf("check-in: snapshot: %s", snapshotFailure(err))
		} else {
			h := sha256.Sum256(snap)
			sum = hex.EncodeToString(h[:])
		}
		b = []byte(`{"version":1,"session":true,"reset":"` + p.id.Reset + `","oldest":` + strconv.Itoa(oldestShell) + `,"snapshot":"` + sum + `"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}

// validMark reports whether m is a reset mark as the shell reads one:
// 16 lowercase hex digits, one dot, at most 7 digits (shell.js MARK), so
// it goes into the answer's JSON string as it is, with nothing to escape.
func validMark(m string) bool {
	name, count, ok := strings.Cut(m, ".")
	if !ok || len(name) != 16 || count == "" || len(count) > 7 {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !('0' <= name[i] && name[i] <= '9' || 'a' <= name[i] && name[i] <= 'f') {
			return false
		}
	}
	for i := 0; i < len(count); i++ {
		if count[i] < '0' || count[i] > '9' {
			return false
		}
	}
	return true
}
