// Package model is attention's model boundary (docs/attention.md "The
// model"): one message goes to a classifier, a child process, and one
// verdict comes back. It is the only code that starts one. The child runs
// from an absolute path found once at startup, in an empty temp directory,
// with an environment built from scratch, in a process group of its own
// that is killed and reaped on every exit; its output is bounded and
// checked, and never logged or kept: a failure is an *Error, a Code from a
// closed vocabulary and nothing the child wrote.
package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/jmckible/pneu/internal/strictjson"
)

// Code is the closed vocabulary every failed call is classified into.
type Code string

const (
	// CodeNoBinary: the program isn't there, or isn't one pneu will run.
	CodeNoBinary Code = "no-binary"
	CodeStart    Code = "start"   // it didn't start
	CodeTimeout  Code = "timeout" // it ran past its time and was killed
	CodeExit     Code = "exit"    // it exited non-zero, or was killed by a signal
	// CodeOutput: stdout or stderr over its bound, a line over its bound,
	// or output held open after the group was killed.
	CodeOutput Code = "output"
	// CodeMalformed: the output's shape: not JSON lines, the init event
	// not first or not once, the result event not last or not once.
	CodeMalformed Code = "malformed"
	CodeFailed    Code = "failed" // the run's result says it failed (a rate limit, an API error)
	CodeAnswer    Code = "answer" // the answer isn't the contract's
	// The isolation checks (A3): a run that fails one turns the backend
	// off for the account until the daemon restarts.
	CodeTools  Code = "tools"   // tools other than the structured output tool
	CodeMCP    Code = "mcp"     // an MCP server
	CodeAPIKey Code = "api-key" // an API key in use, not the user's login
	CodeTokens Code = "tokens"  // more input than the bytes sent account for
	// CodeCanceled: the daemon is stopping.
	CodeCanceled Code = "canceled"
	// CodeLedger: the call ledger doesn't read or write durably, so no
	// call is made (the engine's, never a run's).
	CodeLedger Code = "ledger"
	// CodeUntrusted: the program's file or directory isn't one pneu runs
	// (trust.go), at startup or after it changed on disk.
	CodeUntrusted Code = "untrusted"
	// CodeEnv: the child's environment couldn't be made: the user
	// database didn't answer for this uid, or core dumps couldn't be
	// turned off.
	CodeEnv Code = "env"
	// CodeMail: a message's mail didn't read from the database (the
	// engine's, never a run's): that message waits and is tried again,
	// and the rest go on.
	CodeMail Code = "mail"
)

// Codes are every Code, for checks on the other side of a wire.
var Codes = []Code{CodeNoBinary, CodeStart, CodeTimeout, CodeExit, CodeOutput, CodeMalformed, CodeFailed,
	CodeAnswer, CodeTools, CodeMCP, CodeAPIKey, CodeTokens, CodeCanceled, CodeLedger, CodeUntrusted, CodeEnv, CodeMail}

// Isolation reports a code that proves a run wasn't isolated.
func (c Code) Isolation() bool {
	switch c {
	case CodeTools, CodeMCP, CodeAPIKey, CodeTokens:
		return true
	}
	return false
}

// Disables reports a code that turns the backend off until the daemon
// restarts: an isolation failure, or a program that changed into one pneu
// won't run.
func (c Code) Disables() bool { return c.Isolation() || c == CodeUntrusted }

// Error is a failed call: its Code only.
type Error struct{ Code Code }

func (e *Error) Error() string { return "model: " + string(e.Code) }

func fail(c Code) *Error { return &Error{c} }

// SetupError is a backend that couldn't be made at startup: its Code and,
// for the daemon's log alone, what pneu itself found (a path, an owner, a
// mode), never anything a run printed.
type SetupError struct {
	Code   Code
	Detail string
}

func (e *SetupError) Error() string { return "model: " + e.Detail }

func setupFail(c Code, format string, a ...any) *SetupError {
	return &SetupError{c, fmt.Sprintf(format, a...)}
}

// CodeOf is err's Code: an *Error's or a *SetupError's, CodeExit for
// anything else (nil: "").
func CodeOf(err error) Code {
	var me *Error
	var se *SetupError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &me):
		return me.Code
	case errors.As(err, &se):
		return se.Code
	}
	return CodeExit
}

// Input is one message as the model sees it (A8): a few headers, whether
// it carries bulk headers, the start of its plain text, and the date and
// subject of the sender's earlier mail. Notes are the owner's, set by the
// exec backend alone (claude's are in its prompt). Encode bounds and
// cleans every field.
type Input struct {
	From, To, Cc, Subject, Date, ListID string
	Bulk                                bool
	Body                                string
	Earlier                             []Earlier
	Notes                               string
}

// Earlier is one other message from the same address, before this one.
type Earlier struct{ Date, Subject string }

// Bounds of the input, in runes, and of Earlier's messages.
const (
	MaxBody        = 2000
	maxHeader      = 500
	maxAddress     = 1000 // To and Cc
	maxDate        = 100
	MaxEarlierSubj = 200
	MaxEarlier     = 5
)

// Encode is the message as the model reads it: one JSON object, every
// value a JSON string, a boolean, or an array of objects of strings, so
// nothing the sender wrote can close the object or stand outside it (a
// quote is \", a newline \n). The system prompt says the object is data.
// earlier is always there, empty when there is none; notes only with
// notes.
func (in Input) Encode() []byte {
	type earlier struct {
		Date    string `json:"date"`
		Subject string `json:"subject"`
	}
	w := struct {
		From    string    `json:"from"`
		To      string    `json:"to"`
		Cc      string    `json:"cc"`
		Subject string    `json:"subject"`
		Date    string    `json:"date"`
		ListID  string    `json:"list_id"`
		Bulk    bool      `json:"bulk_headers"`
		Body    string    `json:"body"`
		Earlier []earlier `json:"earlier"`
		Notes   string    `json:"notes,omitempty"`
	}{clean(in.From, maxHeader, false), clean(in.To, maxAddress, false), clean(in.Cc, maxAddress, false),
		clean(in.Subject, maxHeader, false), clean(in.Date, maxHeader, false), clean(in.ListID, maxHeader, false),
		in.Bulk, clean(in.Body, MaxBody, true), []earlier{}, clean(in.Notes, MaxNotes, true)}
	for _, e := range in.Earlier[:min(len(in.Earlier), MaxEarlier)] {
		w.Earlier = append(w.Earlier, earlier{clean(e.Date, maxDate, false), clean(e.Subject, MaxEarlierSubj, false)})
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(w) // strings and a bool: no error
	return b.Bytes()
}

// clean is s as valid UTF-8 with no control, format (bidi, zero-width) or
// line-separator characters, at most n runes; lines keeps newlines and
// tabs, a CRLF read as LF. Header values are folded onto one line.
func clean(s string, n int, lines bool) string {
	if len(s) > 16*n {
		s = s[:16*n] // a cut rune is replaced below
	}
	s = strings.ToValidUTF8(s, "�")
	if lines {
		s = strings.ReplaceAll(s, "\r\n", "\n")
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		switch {
		case lines && (r == '\n' || r == '\t'):
		case !lines && (r == '\n' || r == '\r' || r == '\t'):
			r = ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == ' ' || r == ' ':
			continue
		}
		if count == n {
			break
		}
		b.WriteRune(r)
		count++
	}
	if lines {
		return b.String()
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// Answer is a classifier's verdict, held to the contract: Kind one of the
// five, Attention today, later or never (never now: the model can't make
// anything buzz).
type Answer struct{ Kind, Attention string }

var (
	kinds  = []string{"person", "transactional", "notification", "bulk", "noise"}
	levels = []string{"today", "later", "never"}
)

// ParseAnswer reads the contract's object by token: exactly kind and
// attention, each once, strings from their sets, nothing after it but
// whitespace.
func ParseAnswer(b []byte) (Answer, error) {
	var a Answer
	err := strictjson.Whole(b, func(dec *json.Decoder, key string) error {
		var err error
		switch key {
		case "kind":
			a.Kind, err = strictjson.String(dec, 32)
		case "attention":
			a.Attention, err = strictjson.String(dec, 32)
		default:
			return strictjson.ErrUnknown
		}
		return err
	})
	if err != nil || !oneOf(kinds, a.Kind) || !oneOf(levels, a.Attention) {
		return Answer{}, fail(CodeAnswer)
	}
	return a, nil
}

func oneOf(set []string, s string) bool {
	for _, x := range set {
		if x == s {
			return true
		}
	}
	return false
}

// childPath is every child's PATH: system directories only, never the
// daemon's, so no dispatcher or shim in ~/.local/bin is found by a child.
const childPath = "/usr/local/bin:/usr/bin"

// lookupUser is the user database's answer for this process's uid; tests
// replace it.
var lookupUser = user.Current

// Env is every child's environment, built from scratch: HOME (the CLI
// finds the user's login there), PATH, USER and LANG, nothing inherited,
// so no ANTHROPIC_*, CLAUDE_CONFIG_DIR, provider switch or proxy can
// redirect where mail goes. HOME and USER come only from the user
// database for this uid: the inherited HOME could name another login.
func Env() ([]string, error) {
	u, err := lookupUser()
	if err != nil {
		return nil, setupFail(CodeEnv, "the user database has no entry for this uid: %v", err)
	}
	home, name := u.HomeDir, u.Username
	if !filepath.IsAbs(home) || filepath.Clean(home) != home || !plainValue(home) {
		return nil, setupFail(CodeEnv, "the user database's home directory %q isn't a clean absolute path", home)
	}
	if name == "" || !plainValue(name) {
		return nil, setupFail(CodeEnv, "the user database's user name isn't usable")
	}
	return []string{"HOME=" + home, "PATH=" + childPath, "USER=" + name, "LANG=C.UTF-8"}, nil
}

// NoCoreDumps sets this process's RLIMIT_CORE to zero, soft and hard. A
// classifier's memory holds the message, and a core dump would keep it
// on disk; children (classifiers, and gmi and notmuch with them) inherit
// the limit, and none can raise it again. Go's SysProcAttr has no rlimit,
// and a prlimit after the start comes too late for a launcher that has
// already forked, so the daemon calls this once at startup when any
// account has a model.
func NoCoreDumps() error {
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{}); err != nil {
		return setupFail(CodeEnv, "RLIMIT_CORE: %v", err)
	}
	return nil
}

func plainValue(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}
