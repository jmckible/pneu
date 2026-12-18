package web

// Senders' photos on the phone (docs/contacts.md C5–C7): GET /avatar
// serves a photo the named account's contacts index names, and the
// phone's thread card shows one only for a message whose sender verifies
// as attention's does (attention.VerifiedSender).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/contacts"
	"github.com/jmckible/pneu/internal/notmuch"
)

const (
	// avatarRenderWait bounds how long a thread render waits for the checks it
	// started; one not done by then finishes in the background, and the
	// next render shows its photo.
	avatarRenderWait = 300 * time.Millisecond
	// avatarCheckTime bounds one check, DNS and the body read included.
	avatarCheckTime = 20 * time.Second
	// avatarChecks run at once; avatarPending is how many may wait for
	// one, past which a sender gets no check this render.
	avatarChecks  = 4
	avatarPending = 64
	// avatarMemo bounds the verdicts kept; the oldest goes first.
	avatarMemo = 4096
)

// avatar handles GET /avatar/{account}/{hash}: the photo, if the
// account's current index names it. Every other answer to an image load
// is the same 404, so a page learns nothing of the cache by asking.
func (s *Server) avatar(w http.ResponseWriter, r *http.Request) {
	if !ImageDest(r) {
		http.Error(w, "an image route answers only an image", http.StatusForbidden)
		return
	}
	acct, ok := s.account(r)
	hash := r.PathValue("hash")
	if !ok || !contacts.ValidHash(hash) || r.URL.EscapedPath() != avatarPath(acct.Name, hash) {
		http.NotFound(w, r)
		return
	}
	f, err := s.Contacts.OpenPhoto(acct.Name, hash)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	if typ, err := rasterOf(f); err != nil || typ != "image/jpeg" {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	usePolicy(w, PolicyPart)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		io.CopyN(w, f, fi.Size())
	}
}

func avatarPath(account, hash string) string {
	return "/avatar/" + url.PathEscape(account) + "/" + hash
}

// photoOf is the /avatar path of addr's photo: from account's own index
// first, then each other account's in config order; "" when none has one.
func (s *Server) photoOf(account, addr string) string {
	if p, ok := s.Contacts.Lookup(account, addr); ok && p.Photo != "" {
		return avatarPath(account, p.Photo)
	}
	for _, a := range s.Accounts {
		if a.Name == account {
			continue
		}
		if p, ok := s.Contacts.Lookup(a.Name, addr); ok && p.Photo != "" {
			return avatarPath(a.Name, p.Photo)
		}
	}
	return ""
}

// own reports whether addr is one of the configured accounts' addresses:
// the user's own mail keeps its monogram (C6).
func (s *Server) own(addr string) bool {
	for _, a := range s.Accounts {
		if a.Email != "" && strings.EqualFold(a.Email, addr) {
			return true
		}
	}
	return false
}

// avatars gives each card on the phone whose sender has a photo and
// verifies its Avatar. msgs[i] is views[i]'s message. Checks it starts
// run in the background; it waits for them at most s.avatarWait.
func (s *Server) avatars(acct notmuch.Account, msgs []*notmuch.Message, views []messageView) {
	if s.Contacts == nil {
		return
	}
	type pending struct {
		i    int
		src  string
		key  string
		done <-chan struct{}
	}
	var wait []pending
	for i := range views {
		v := &views[i]
		if v.FromMe || v.FromAddr == "" || s.own(v.FromAddr) {
			continue
		}
		src := s.photoOf(acct.Name, v.FromAddr)
		if src == "" {
			continue
		}
		m, addr := msgs[i], v.FromAddr
		key := senderKey(acct.Name, m.ID, m.Filename, addr)
		verified, known, done := s.senders.check(key, func(ctx context.Context) (bool, error) {
			return attention.VerifiedSender(ctx, s.unsubDKIM, acct.Maildir, m.Filename, addr)
		})
		switch {
		case known && verified:
			v.Avatar = src
		case !known && done != nil:
			wait = append(wait, pending{i, src, key, done})
		}
	}
	if len(wait) == 0 {
		return
	}
	timer := time.NewTimer(s.avatarWait)
	defer timer.Stop()
waiting:
	for _, p := range wait {
		select {
		case <-p.done:
		case <-timer.C:
			break waiting
		}
	}
	for _, p := range wait {
		if verified, known := s.senders.get(p.key); known && verified {
			views[p.i].Avatar = p.src
		}
	}
}

// senderKey names a verdict: the account, the message and the files it
// was read from (another copy arriving is another check), and the
// address the card shows, hashed so the memo holds no address.
func senderKey(account, id string, files []string, addr string) string {
	sum := sha256.Sum256([]byte(account + "\x00" + id + "\x00" + attention.FileKey(files) + "\x00" + strings.ToLower(addr)))
	return hex.EncodeToString(sum[:])
}

// senderMemo is C7's memo: verdicts by senderKey, in memory, at most
// avatarMemo of them, and the checks running.
type senderMemo struct {
	mu       sync.Mutex
	verdicts map[string]bool
	order    []string // verdicts' keys, oldest first
	running  map[string]chan struct{}
	slots    chan struct{}
}

// check is key's verdict when there is one; else it starts verify in
// the background, or joins the check already running, and returns the
// channel closed when that ends. A nil channel: no room to start one now.
// A verify error records nothing, so a later render tries again.
func (m *senderMemo) check(key string, verify func(context.Context) (bool, error)) (verified, known bool, done <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.verdicts[key]; ok {
		return v, true, nil
	}
	if ch, ok := m.running[key]; ok {
		return false, false, ch
	}
	if m.running == nil {
		m.running = map[string]chan struct{}{}
		m.verdicts = map[string]bool{}
		m.slots = make(chan struct{}, avatarChecks)
	}
	if len(m.running) >= avatarPending {
		return false, false, nil
	}
	ch := make(chan struct{})
	m.running[key] = ch
	go func() {
		m.slots <- struct{}{}
		ctx, cancel := context.WithTimeout(context.Background(), avatarCheckTime)
		v, err := verify(ctx)
		cancel()
		<-m.slots
		m.mu.Lock()
		delete(m.running, key)
		if err == nil {
			m.putLocked(key, v)
		}
		m.mu.Unlock()
		close(ch)
	}()
	return false, false, ch
}

// get is key's verdict, if there is one.
func (m *senderMemo) get(key string) (verified, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.verdicts[key]
	return v, ok
}

func (m *senderMemo) putLocked(key string, v bool) {
	if _, ok := m.verdicts[key]; !ok {
		m.order = append(m.order, key)
	}
	m.verdicts[key] = v
	for len(m.order) > avatarMemo {
		delete(m.verdicts, m.order[0])
		m.order = m.order[1:]
	}
}
