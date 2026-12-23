package contacts

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/push/state"
)

// refreshAhead: an access token is refreshed once less than this
// remains of it, as push's are.
const refreshAhead = 5 * time.Minute

// worker runs one account's passes: at start after a jittered delay,
// then every Every (sooner after a failure that may pass by itself).
type worker struct {
	b     *Book
	name  string
	c     state.Contact
	creds google.Credentials
	key   string

	ctx    context.Context // ends on Apply or Stop
	cancel context.CancelFunc
	done   chan struct{} // closed when run returns

	// The pass's alone, so no lock: the access token in memory, and the
	// last failure logged ("" since a success).
	access  string
	renew   time.Time
	logged  string
	fullLog bool
}

func (b *Book) newWorker(name string, c state.Contact, creds google.Credentials) *worker {
	ctx, cancel := context.WithCancel(b.ctx)
	return &worker{b: b, name: name, c: c, creds: creds, key: workerKey(c, creds),
		ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

func (w *worker) start() { go w.run() }

func (w *worker) run() {
	defer close(w.done)
	next := w.b.clock.Now().Add(w.b.o.Jitter())
	var retry time.Duration
	for w.waitUntil(next) {
		if w.b.beforePass != nil {
			w.b.beforePass(w.name)
		}
		health, transient := w.pass()
		if w.ctx.Err() == nil {
			w.b.setHealth(w, health)
		}
		if w.b.afterPass != nil {
			w.b.afterPass(w.name)
		}
		if transient {
			retry = min(max(2*retry, retryLo), Every)
		} else {
			retry = 0
		}
		next = w.b.clock.Now().Add(cmp.Or(retry, Every))
	}
}

// waitUntil waits for the clock to reach t, rechecking at least every
// recheck; false once the worker is cancelled.
func (w *worker) waitUntil(t time.Time) bool {
	for {
		if w.ctx.Err() != nil {
			return false
		}
		d := t.Sub(w.b.clock.Now())
		if d <= 0 {
			return true
		}
		select {
		case <-w.ctx.Done():
			return false
		case <-w.b.clock.After(min(d, recheck)):
		}
	}
}

// pass is one sync (C3): the temp files a crashed write left deleted,
// both lists with one budget, the index committed, then photos (C4). It
// returns the account's health and whether the failure, if any, may pass
// by itself (retried sooner).
func (w *worker) pass() (health string, transient bool) {
	if err := sweepTemps(w.b.o.CacheRoot, w.name); err != nil {
		w.b.logf("contacts %s: %v", w.name, err)
	}
	access, err := w.token()
	if err != nil {
		return w.failed(google.OpRefresh, err)
	}
	budget := google.NewBudget()
	conns, err := w.b.o.API.Connections(w.ctx, access, budget)
	if err != nil {
		return w.failed(google.OpConnections, err)
	}
	others, err := w.b.o.API.OtherContacts(w.ctx, access, budget)
	if err != nil {
		return w.failed(google.OpOtherContacts, err)
	}
	var old map[string]photoRec
	if prev := w.b.indexOf(w); prev != nil {
		old = prev.Photos
	}
	idx := newIndex(w.c.Address, w.c.Sub, buildEntries(conns, others), old)
	if err := w.commit(idx); err != nil {
		return w.broken("index", err)
	}
	if w.logged != "" {
		w.logged = ""
		w.b.logf("contacts %s: listing again", w.name)
	}
	full, err := w.photos(idx)
	switch {
	case err != nil:
		return w.broken("photos", err)
	case full:
		return control.ContactsFull, false
	}
	return control.ContactsOK, false
}

// failed is a Google call's failure: logged (op and code, once a change),
// and its health.
func (w *worker) failed(op google.Op, err error) (string, bool) {
	if w.ctx.Err() != nil {
		return control.ContactsFailing, false // cancelled: nothing to say
	}
	code := google.CodeOf(err)
	var ge *google.Error
	if errors.As(err, &ge) {
		op = ge.Op
	}
	if code == google.CodeUnauthenticated {
		w.access = "" // refused: the next pass refreshes
	}
	if line := string(op) + ": " + string(code); line != w.logged {
		w.logged = line
		w.b.logf("contacts %s: %s", w.name, line)
	}
	switch code {
	case google.CodeInvalidGrant:
		return control.ContactsConsent, false
	case google.CodeIdentity:
		return control.ContactsIdentity, false
	case google.CodeAPIDisabled:
		return control.ContactsAPIDisabled, false
	case google.CodeTooMany:
		return control.ContactsTooMany, false
	}
	return control.ContactsFailing, true
}

// broken is a local failure (the cache): logged in fixed words once a
// change, failing.
func (w *worker) broken(what string, err error) (string, bool) {
	if w.ctx.Err() != nil {
		return control.ContactsFailing, false
	}
	if !errors.Is(err, errIndexBig) {
		err = fsErr(what, err)
	}
	if line := err.Error(); line != w.logged {
		w.logged = line
		w.b.logf("contacts %s: %s", w.name, line)
	}
	return control.ContactsFailing, true
}

// token is an access token for the account's grant, in memory only,
// refreshed when it's near its end.
func (w *worker) token() (string, error) {
	now := w.b.clock.Now()
	if w.access != "" && now.Before(w.renew) {
		return w.access, nil
	}
	w.access = ""
	tok, err := w.b.o.API.Refresh(w.ctx, w.creds, google.Contacts, w.c.Refresh, w.c.Sub)
	if err != nil {
		return "", err
	}
	w.access = tok.Access
	w.renew = tok.Expiry.Add(-min(refreshAhead, tok.Expiry.Sub(now)/2))
	return w.access, nil
}

// errCancelled: the worker was cancelled.
var errCancelled = errors.New("contacts: cancelled")

// commit writes idx as index.json, then makes it the account's index in
// memory: nothing is half-replaced, and a failed write keeps the old one.
// It needs only the account's directory, never photos/ (C3: photos never
// hold a list back). Once the file is renamed into place it is the
// index, in memory too, whether or not the directory's fsync then worked
// or the worker was cancelled meanwhile: disk and memory never disagree.
func (w *worker) commit(idx *Index) error {
	if _, err := accountDir(w.b.o.CacheRoot, w.name); err != nil {
		return err
	}
	raw, err := idx.encode()
	if err != nil {
		return err
	}
	err = writeAtomic(w.b.o.CacheRoot, []string{w.name}, indexFile, raw)
	if !renamed(err) {
		return err
	}
	if err != nil {
		w.b.logf("contacts %s: index: %v", w.name, err)
	}
	if w.b.renamed != nil {
		w.b.renamed(w)
	}
	w.b.publish(w, idx)
	if w.ctx.Err() != nil {
		return errCancelled
	}
	return nil
}

// due is a photo URL to fetch, and its record if it has one.
type due struct {
	url string
	rec photoRec
}

// fetchPhoto fetches u once one of the book's PhotoFetches places is
// free, every account's downloads counted together.
func (w *worker) fetchPhoto(u string) ([]byte, error) {
	if w.b.placing != nil {
		w.b.placing()
	}
	select {
	case w.b.slots <- struct{}{}:
	case <-w.ctx.Done():
		return nil, w.ctx.Err()
	}
	defer func() { <-w.b.slots }()
	return w.b.fetch(w.ctx, u)
}

// photos fetches the photos idx names that are missing or older than
// PhotoAge, MaxPhotos at most, least recently tried first, PhotoFetches
// at once across the book, then commits the index with their records
// and deletes the files it no longer names. full: the cache had no room
// for a photo, which waits (each one is still considered).
func (w *worker) photos(idx *Index) (full bool, err error) {
	dir, err := photosDirOf(w.b.o.CacheRoot, w.name)
	if err != nil {
		return false, err
	}
	files, err := w.sweep(dir, idx)
	if err != nil {
		return false, err
	}
	var size int64
	for _, n := range files {
		size += n
	}
	refs := map[string]int{} // how many URLs' records name each file
	for _, r := range idx.Photos {
		if r.File != "" {
			refs[r.File]++
		}
	}

	hosts := google.PhotoHosts()
	skipped := map[string]int{}
	now := w.b.clock.Now()
	var dues []due
	for _, u := range idx.urls() {
		if label := google.PhotoLabel(u); !slices.Contains(hosts, label) {
			skipped[label]++
			continue
		}
		r, ok := idx.Photos[u]
		_, there := files[r.File]
		if ok && !r.Fetched.IsZero() && now.Sub(r.Fetched) < PhotoAge && (r.File == "" || there) {
			continue
		}
		dues = append(dues, due{url: u, rec: r})
	}
	if len(skipped) > 0 {
		w.b.logf("contacts %s: photo URLs on hosts not fetched: %s", w.name, counts(skipped))
	}
	// Least recently tried first (never tried: first of all), so photos
	// that keep failing can't hold the rest back.
	slices.SortFunc(dues, func(a, b due) int {
		return cmp.Or(a.rec.Tried.Compare(b.rec.Tried), strings.Compare(a.url, b.url))
	})
	if len(dues) > MaxPhotos {
		dues = dues[:MaxPhotos]
	}

	photos := maps.Clone(idx.Photos)
	failures := map[string]int{}
	var (
		mu       sync.Mutex
		writeErr error
		syncErr  error
	)
	// record makes r u's record, counting which file it names.
	record := func(u string, r photoRec) {
		if old := photos[u].File; old != "" {
			refs[old]--
		}
		if r.File != "" {
			refs[r.File]++
		}
		photos[u] = r
	}
	fetch := func(d due) {
		jpeg, err := w.fetchPhoto(d.url)
		if w.ctx.Err() != nil {
			return
		}
		at := w.b.clock.Now()
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err == nil:
			sum := sha256.Sum256(jpeg)
			h := hex.EncodeToString(sum[:])
			if _, ok := files[h]; !ok {
				// The file this replaces is freed, if nothing else names it.
				var freed int64
				if old := photos[d.url].File; old != "" && old != h && refs[old] == 1 {
					freed = files[old]
				}
				if size-freed+int64(len(jpeg)) > w.b.maxCache {
					full = true // it waits, its old record (and photo) kept
					r := photos[d.url]
					r.Tried = at
					photos[d.url] = r
					return
				}
				err := writeAtomic(w.b.o.CacheRoot, []string{w.name, photosDir}, h+".jpg", jpeg)
				if !renamed(err) {
					writeErr = err
					record(d.url, photoRec{Tried: at})
					return
				}
				if err != nil {
					syncErr = err
				}
				files[h] = int64(len(jpeg))
				size += int64(len(jpeg)) - freed
				if freed > 0 {
					delete(files, photos[d.url].File) // the pass's sweep deletes it
				}
			}
			record(d.url, photoRec{File: h, Fetched: at, Tried: at})
		case google.CodeOf(err) == google.CodeGone:
			record(d.url, photoRec{Fetched: at, Tried: at})
		default:
			failures[string(google.CodeOf(err))]++
			record(d.url, photoRec{Tried: at})
		}
	}
	work := make(chan due)
	var wg sync.WaitGroup
	for range PhotoFetches {
		wg.Go(func() {
			for d := range work {
				fetch(d)
			}
		})
	}
feed:
	for _, d := range dues {
		mu.Lock()
		stop := writeErr != nil
		mu.Unlock()
		if stop {
			break
		}
		select {
		case work <- d:
		case <-w.ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	if w.ctx.Err() != nil {
		return false, errCancelled
	}
	if len(failures) > 0 {
		w.b.logf("contacts %s: %s: %s", w.name, google.OpPhoto, counts(failures))
	}
	if syncErr != nil {
		w.b.logf("contacts %s: photos: %v", w.name, syncErr)
	}
	switch {
	case full && !w.fullLog:
		w.b.logf("contacts %s: the photo cache is full (%d MiB); new photos wait", w.name, w.b.maxCache>>20)
	case !full && w.fullLog:
		w.b.logf("contacts %s: the photo cache has room again", w.name)
	}
	w.fullLog = full

	next := idx.withPhotos(photos)
	if err := w.commit(next); err != nil {
		return false, err
	}
	if _, err := w.sweep(dir, next); err != nil {
		return false, err
	}
	return full, writeErr
}

// sweep deletes every file in the photos directory idx doesn't name, and
// returns the ones left, by hash.
func (w *worker) sweep(dir string, idx *Index) (map[string]int64, error) {
	files, other, err := photoFiles(dir)
	if err != nil {
		return nil, err
	}
	for h := range files {
		if !idx.files[h] {
			other = append(other, h+".jpg")
			delete(files, h)
		}
	}
	for _, name := range other {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return nil, fsErr("delete a photo", err)
		}
	}
	return files, nil
}

// counts is "label=n, …" by label: labels and codes only, never a URL.
func counts(m map[string]int) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}
