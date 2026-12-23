package model

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Timeout is one call's bound, start to reaped.
const Timeout = 60 * time.Second

// grace is how long, once the group has been killed, the output pipes get
// to close and the group to disappear.
const grace = 2 * time.Second

// proc is one child run: path and args fixed by the adapter, env from
// Env, the message on stdin. prompt, if set, is written to a 0600 file in
// the run's own 0700 directory, beside (never in) the child's working
// directory, and args is given its path: what the prompt holds (the
// owner's notes) stays out of the argv, which /proc shows every user.
type proc struct {
	path    string
	args    func(promptFile string) []string
	prompt  []byte
	env     []string
	stdin   []byte
	timeout time.Duration
	grace   time.Duration
	maxOut  int
	maxErr  int
}

// promptName is the prompt file's name in the run's directory.
const promptName = "system-prompt"

type readResult struct {
	b    []byte
	over bool
}

// run starts the child as the leader of its own process group, in a new
// empty directory, writes stdin and closes it, and reads stdout and
// stderr up to their bounds. However it ends (exit, timeout, a bound
// passed, ctx), the whole group is SIGKILLed and waited for before run
// returns. It returns what stdout gave (at most its bound) whatever
// happened, with an error unless the exit was a clean 0 with every pipe
// closed within its bound: what a failed run printed first can still
// prove it wasn't isolated. stderr is read only to be bounded, then
// dropped.
func (p proc) run(ctx context.Context) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, fail(CodeCanceled)
	}
	if len(p.env) == 0 { // exec would hand the child the daemon's own
		return nil, fail(CodeStart)
	}
	root, err := os.MkdirTemp("", "pneu-run-")
	if err != nil {
		return nil, fail(CodeStart)
	}
	defer os.RemoveAll(root)
	dir, err := os.MkdirTemp(root, "pneu-model-")
	if err != nil {
		return nil, fail(CodeStart)
	}
	var args []string
	if p.args != nil {
		promptFile := ""
		if p.prompt != nil {
			promptFile = filepath.Join(root, promptName)
			if writeNew(promptFile, p.prompt) != nil {
				return nil, fail(CodeStart)
			}
		}
		args = p.args(promptFile)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, fail(CodeStart)
	}
	defer outR.Close()
	errR, errW, err := os.Pipe()
	if err != nil {
		outW.Close()
		return nil, fail(CodeStart)
	}
	defer errR.Close()

	cmd := exec.Command(p.path, args...)
	cmd.Dir = dir
	cmd.Env = p.env
	cmd.Stdin = bytes.NewReader(p.stdin)
	cmd.Stdout, cmd.Stderr = outW, errW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Wait also waits for exec's stdin copy, which a descendant holding the
	// pipe unread could block.
	cmd.WaitDelay = p.grace
	err = cmd.Start()
	outW.Close()
	errW.Close()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			return nil, fail(CodeNoBinary)
		}
		return nil, fail(CodeStart)
	}
	pgid := cmd.Process.Pid
	defer reap(pgid, p.grace)

	over := make(chan struct{}, 2)
	outDone := make(chan readResult, 1)
	errDone := make(chan readResult, 1)
	go readBounded(outR, p.maxOut, over, outDone)
	go readBounded(errR, p.maxErr, over, errDone)
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	timer := time.NewTimer(p.timeout)
	defer timer.Stop()
	var code Code
	var werr error
	select {
	case werr = <-exited:
	case <-timer.C:
		code = CodeTimeout
	case <-ctx.Done():
		code = CodeCanceled
	case <-over:
		code = CodeOutput
	}
	// Whatever is left of the group goes now: a descendant holding stdout
	// open is killed with it, and the pipes close.
	syscall.Kill(-pgid, syscall.SIGKILL)
	if code != "" {
		werr = <-exited
	}
	out, outOK := waitRead(outDone, outR, p.grace)
	errOut, errOK := waitRead(errDone, errR, p.grace)
	switch {
	case code != "":
		return out.b, fail(code)
	case !outOK || !errOK || out.over || errOut.over:
		return out.b, fail(CodeOutput)
	case werr != nil || cmd.ProcessState == nil || !cmd.ProcessState.Success():
		return out.b, fail(CodeExit)
	}
	return out.b, nil
}

// writeNew writes b to a new file at p, 0600, refusing one already there
// or a symlink.
func writeNew(p string, b []byte) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// readBounded reads r to EOF, at most max bytes; one byte more and it
// stops, says so on over, and reports over with the first max bytes.
func readBounded(r io.Reader, max int, over chan<- struct{}, done chan<- readResult) {
	var b bytes.Buffer
	io.Copy(&b, io.LimitReader(r, int64(max)+1))
	if b.Len() > max {
		b.Truncate(max)
		over <- struct{}{}
		done <- readResult{b: b.Bytes(), over: true}
		return
	}
	done <- readResult{b: b.Bytes()}
}

// waitRead waits grace for a reader to finish; a pipe still open then is
// held by something outside the killed group, and is closed under it.
func waitRead(done <-chan readResult, f *os.File, grace time.Duration) (readResult, bool) {
	select {
	case r := <-done:
		return r, true
	case <-time.After(grace):
		f.Close()
		return <-done, false
	}
}

// reap SIGKILLs the group and waits, at most grace, for it to be gone. Its
// members are reparented once the leader is reaped, and their new parent
// reaps them; a pgid with no members can't be signalled.
func reap(pgid int, grace time.Duration) {
	syscall.Kill(-pgid, syscall.SIGKILL)
	deadline := time.Now().Add(grace)
	for !errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}
