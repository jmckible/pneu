package model

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// A program pneu runs (trust.go): the path the backend resolved once at
// startup, never a symlink, a regular file with an execute bit, owned by
// root or the daemon's uid and not group- or world-writable, in a
// directory owned by root or the daemon's uid and not group- or
// world-writable. For the claude backend a script ("#!") is accepted only
// in a root-owned directory: the distro package's launcher is one, a
// wrapper someone put in ~/.local/bin isn't (it would run the CLI with
// whatever login or provider it chose and still give a passing
// envelope), and a native binary installed under the home directory is.
//
// This is a guard against an accident, a wrapper or shim that happens to
// be called claude, not against an attacker running as the user: one can
// already read the maildir, and can replace an owned file between the
// check and the exec.

// fileID is what the file was when it was checked; a change of any field
// sends it through the checks again.
type fileID struct {
	dev, ino uint64
	size     int64
	mtime    syscall.Timespec
}

// binary is a checked program; verify is called before every run.
type binary struct {
	path        string
	rootScripts bool // a script only in a root-owned directory (claude)

	mu sync.Mutex
	id fileID
}

func newBinary(path string, rootScripts bool) (*binary, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, setupFail(CodeUntrusted, "%q isn't a clean absolute path", path)
	}
	b := &binary{path: path, rootScripts: rootScripts}
	id, err := b.check()
	if err != nil {
		return nil, err
	}
	b.id = id
	return b, nil
}

// verify stats the file again; if it changed (a package upgrade, say),
// the checks run again and a file that passes them is taken. An *Error:
// CodeNoBinary when it is gone (an upgrade can be mid-way), CodeUntrusted
// when it is no longer one pneu runs.
func (b *binary) verify() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	fi, err := os.Lstat(b.path)
	if err != nil {
		return fail(CodeNoBinary)
	}
	if id, ok := idOf(fi); ok && id == b.id {
		return nil
	}
	id, err := b.check()
	if err != nil {
		return fail(CodeOf(err))
	}
	b.id = id
	return nil
}

// check is the checks above, as a *SetupError.
func (b *binary) check() (fileID, error) {
	fi, err := os.Lstat(b.path)
	if err != nil {
		return fileID{}, setupFail(CodeNoBinary, "%v", err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return fileID{}, setupFail(CodeUntrusted, "%s isn't an executable regular file", b.path)
	}
	if err := ownedSafely(b.path, fi); err != nil {
		return fileID{}, err
	}
	dir := filepath.Dir(b.path)
	di, err := os.Lstat(dir)
	if err != nil || !di.IsDir() {
		return fileID{}, setupFail(CodeUntrusted, "%s's directory isn't a directory", b.path)
	}
	if err := ownedSafely(dir, di); err != nil {
		return fileID{}, err
	}
	if b.rootScripts && script(b.path) {
		if uid, _ := owner(di); uid != 0 {
			return fileID{}, setupFail(CodeUntrusted, "%s is a script outside a root-owned directory: a wrapper, not the CLI", b.path)
		}
	}
	id, ok := idOf(fi)
	if !ok {
		return fileID{}, setupFail(CodeUntrusted, "%s: no file identity", b.path)
	}
	return id, nil
}

// ownedSafely: owned by root or the daemon's uid, not group- or
// world-writable.
func ownedSafely(p string, fi fs.FileInfo) error {
	uid, ok := owner(fi)
	switch {
	case !ok || (uid != 0 && uid != os.Getuid()):
		return setupFail(CodeUntrusted, "%s is owned by uid %d, neither root nor pneu's", p, uid)
	case fi.Mode().Perm()&0o022 != 0:
		return setupFail(CodeUntrusted, "%s is writable by its group or by anyone (mode %v)", p, fi.Mode().Perm())
	}
	return nil
}

func owner(fi fs.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, false
	}
	return int(st.Uid), true
}

func idOf(fi fs.FileInfo) (fileID, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fileID{}, false
	}
	return fileID{dev: st.Dev, ino: st.Ino, size: st.Size, mtime: st.Mtim}, true
}

// script reports a file that starts "#!".
func script(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return true // unreadable: treat it as the stricter case
	}
	defer f.Close()
	head := make([]byte, 2)
	n, _ := f.Read(head)
	return bytes.Equal(head[:n], []byte("#!"))
}
