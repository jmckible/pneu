package contacts

// The cache's files (docs/contacts.md C4): $XDG_CACHE_HOME/pneu/contacts/
// <account>/index.json and photos/<sha256>.jpg. Every directory is
// exactly 0700 and ours, every file 0600 and ours, a symlink anywhere is
// refused (Lstat on directories, O_NOFOLLOW on opens), and every write is
// temp + fsync + rename + fsync of the directory.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

const (
	indexFile = "index.json"
	photosDir = "photos"
)

// photoName is a photo file's name: the JPEG's sha256, in hex.
var photoName = regexp.MustCompile(`^[0-9a-f]{64}\.jpg$`)

// ValidHash: exactly 64 lowercase hex digits, a photo's name without
// its extension.
func ValidHash(h string) bool { return photoName.MatchString(h + ".jpg") }

// CacheRoot is where the daemon keeps contacts' cache:
// $XDG_CACHE_HOME/pneu/contacts, or ~/.cache/pneu/contacts without it
// (os.UserCacheDir).
func CacheRoot() (string, error) {
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "pneu", "contacts"), nil
}

// checkDir insists, via Lstat so a symlink is seen as one: a directory,
// ours, mode exactly 0700.
func checkDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("contacts: %s is not a directory (%v)", dir, fi.Mode().Type())
	}
	if uid, ok := ownerOf(fi); !ok || uid != os.Getuid() {
		return fmt.Errorf("contacts: %s is owned by uid %d, not us", dir, uid)
	}
	if m := fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky); m != 0o700 {
		return fmt.Errorf("contacts: %s has mode %v, want exactly 0700", dir, m)
	}
	return nil
}

// makeDir makes dir 0700 if it's missing, then checks it.
func makeDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err == nil {
		if err := os.Chmod(dir, 0o700); err != nil { // whatever the umask did
			return err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	return checkDir(dir)
}

// accountDir makes and checks root and root/account, and returns the
// latter: all the index needs. root's parents are made 0700 if missing
// but not held to it: $XDG_CACHE_HOME/pneu is shared.
func accountDir(root, account string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		return "", err
	}
	dir := filepath.Join(root, account)
	for _, d := range []string{root, dir} {
		if err := makeDir(d); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// photosDirOf makes and checks root, root/account and its photos
// directory, each before anything beneath it, and returns the last.
func photosDirOf(root, account string) (string, error) {
	dir, err := accountDir(root, account)
	if err != nil {
		return "", err
	}
	photos := filepath.Join(dir, photosDir)
	if err := makeDir(photos); err != nil {
		return "", err
	}
	return photos, nil
}

// checkDirs checks each directory from root down to root/<sub...>, via
// Lstat, before anything beneath it is opened: none may be a symlink.
func checkDirs(root string, sub ...string) error {
	d := root
	if err := checkDir(d); err != nil {
		return err
	}
	for _, s := range sub {
		d = filepath.Join(d, s)
		if err := checkDir(d); err != nil {
			return err
		}
	}
	return nil
}

func ownerOf(fi fs.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, false
	}
	return int(st.Uid), true
}

// checkPrivate insists on a regular file of ours, mode exactly 0600.
func checkPrivate(fi fs.FileInfo) error {
	switch {
	case !fi.Mode().IsRegular():
		return errors.New("contacts: not a regular file")
	case fi.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0o600:
		return fmt.Errorf("contacts: mode %v, want 0600", fi.Mode().Perm())
	}
	if uid, ok := ownerOf(fi); !ok || uid != os.Getuid() {
		return fmt.Errorf("contacts: owned by uid %d, not us", uid)
	}
	return nil
}

// openPrivate opens path read-only (O_NOFOLLOW, and O_NONBLOCK so a FIFO
// can't hang the open) and holds it to checkPrivate.
func openPrivate(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("contacts: %s is a symlink", path)
		}
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil {
		err = checkPrivate(fi)
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

// readPrivate reads path through openPrivate, at most max bytes.
func readPrivate(path string, max int64) ([]byte, error) {
	f, err := openPrivate(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("contacts: %s is over %d bytes", path, max)
	}
	return b, nil
}

// dirSyncError: the file was renamed into place, but the directory's
// fsync failed. The file is there: the disk is the truth, and the caller
// takes it as written.
type dirSyncError struct{ err error }

func (e *dirSyncError) Error() string { return "fsync of its directory: " + errCode(e.err) }
func (e *dirSyncError) Unwrap() error { return e.err }

// errCode is err's errno when it has one, for a log line: never a path.
func errCode(err error) string {
	var no syscall.Errno
	if errors.As(err, &no) {
		return no.Error()
	}
	return "failed"
}

// syncDir fsyncs a directory; a var so tests can fail it.
var syncDir = func(d *os.File) error { return d.Sync() }

// writeAtomic replaces dir/name with b, 0600: temp file, fsync, rename,
// fsync the directory. dir is checked first. Once the rename is done, a
// failure is a *dirSyncError: the new file is in place.
func writeAtomic(dir, name string, b []byte) error {
	if err := checkDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return &dirSyncError{err}
	}
	defer d.Close()
	if err := syncDir(d); err != nil {
		return &dirSyncError{err}
	}
	return nil
}

// renamed reports whether writeAtomic's err still left the file in place.
func renamed(err error) bool {
	var e *dirSyncError
	return err == nil || errors.As(err, &e)
}

// sweepTemps deletes the temp files a crashed index write left in dir.
func sweepTemps(dir string) error {
	des, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, de := range des {
		if strings.HasPrefix(de.Name(), "."+indexFile+"-") {
			if err := os.RemoveAll(filepath.Join(dir, de.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// photoFiles is the photos directory's photo files and their sizes, by
// hash: each one OpenPhoto would open; other is everything else in it (a
// temp file a crash left, a file of the wrong mode or owner, anything not
// ours to keep).
func photoFiles(dir string) (files map[string]int64, other []string, err error) {
	if err := checkDir(dir); err != nil {
		return nil, nil, err
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	files = map[string]int64{}
	for _, de := range des {
		name := de.Name()
		if !photoName.MatchString(name) || !de.Type().IsRegular() {
			other = append(other, name)
			continue
		}
		fi, err := de.Info()
		if err != nil {
			continue // gone meanwhile
		}
		if checkPrivate(fi) != nil {
			other = append(other, name) // OpenPhoto would refuse it: deleted, fetched again
			continue
		}
		files[name[:64]] = fi.Size()
	}
	return files, other, nil
}

// photoPath is account's photo hash's path under root, once every
// directory down to photos/ has passed checkDir; else "".
func photoPath(root, account, hash string) string {
	if root == "" || checkDirs(root, account, photosDir) != nil {
		return ""
	}
	return filepath.Join(root, account, photosDir, hash+".jpg")
}

// isPhoto reports whether account's photo hash is one OpenPhoto would
// open: every directory down to it checked, and the file (Lstat: a
// symlink isn't one) a regular file of ours, 0600.
func isPhoto(root, account, hash string) bool {
	p := photoPath(root, account, hash)
	if p == "" {
		return false
	}
	fi, err := os.Lstat(p)
	return err == nil && checkPrivate(fi) == nil
}

// sweepRoot deletes every entry of root but keep's: the cache of each
// account that isn't on. root missing is nothing to do; root not a
// directory of ours, 0700, is an error and nothing is deleted.
// RemoveAll never follows a symlink, so a planted one goes, not what it
// names.
func sweepRoot(root string, keep map[string]bool) error {
	if err := checkDir(root); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	des, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var first error
	for _, de := range des {
		if keep[de.Name()] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, de.Name())); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// removeAccount deletes account's cache directory, whatever it holds.
func removeAccount(root, account string) error {
	if err := checkDir(root); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return os.RemoveAll(filepath.Join(root, account))
}
