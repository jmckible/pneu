package model

import (
	"context"
	"path/filepath"
	"time"
)

// maxExecOut bounds an exec backend's stdout: one small JSON object.
const maxExecOut = 64 << 10

// Exec is the exec backend: the user's own program, trusted as theirs
// (this is how a local model plugs in). It gets the message on stdin
// (Input.Encode, the same object the claude backend's model reads) and
// must print exactly the contract's object; it still runs under the same
// bounds, timeout and environment as the CLI. The owner's notes go in
// the object's notes field.
type Exec struct {
	bin     *binary
	env     []string
	notes   string
	timeout time.Duration
	grace   time.Duration
}

// NewExec takes the configured path, resolves it through symlinks once
// at startup, and checks the file as trust.go says (owner and modes; a
// script of the user's own is fine). notes are LoadNotes' ("" for none).
// A *SetupError says why not.
func NewExec(path string, env []string, notes string) (*Exec, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, setupFail(CodeUntrusted, "%q isn't a clean absolute path", path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, setupFail(CodeNoBinary, "%v", err)
	}
	b, err := newBinary(real, false)
	if err != nil {
		return nil, err
	}
	return &Exec{bin: b, env: env, notes: notes, timeout: Timeout, grace: grace}, nil
}

// Prompt names what the ledger keys a call by: the input's effective
// version, as pneu has no say in the program's prompt.
func (x *Exec) Prompt() string { return "exec/" + version(x.notes) }

// Classify runs the program on one message.
func (x *Exec) Classify(ctx context.Context, in Input) (Answer, error) {
	if err := x.bin.verify(); err != nil {
		return Answer{}, err
	}
	in.Notes = x.notes
	out, err := proc{path: x.bin.path, env: x.env, stdin: in.Encode(), timeout: x.timeout, grace: x.grace,
		maxOut: maxExecOut, maxErr: maxErr}.run(ctx)
	if err != nil {
		return Answer{}, err
	}
	return ParseAnswer(out)
}
