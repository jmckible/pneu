package imgstore

import (
	"context"
	"errors"

	"github.com/jmckible/pneu/internal/config"
)

var (
	// ErrStopped: shutdown began, or the caller's context ended, before
	// Prefetch finished. No ledger line.
	ErrStopped = errors.New("imgstore: stopped")
	// ErrStorage: a call Prefetch waited for couldn't write a file or an
	// index. No ledger line.
	ErrStorage = errors.New("imgstore: a write failed")
)

// Prefetch is a pass's load of a frame at arrival (docs/trackers.md,
// "Settled for 4d"): Load's start, without retry, for urls (the same
// occurrence test against content, the same coalescing with a POST's
// work, the same budgets and MaxQueued), and then a wait, holding no
// lock, for every call it started or joined to return, a start that
// failed included (its error is answered once they have). Then, under
// the generation's lock and without letting it go, it commits the index,
// always (an empty one when nothing was admitted), synced with its
// directory, and writes the generation's ledger line: eviction renames a
// directory only under that lock, so it can't come between the two, and
// one that came before leaves the generation empty in memory, which the
// commit writes. The cache is measured under that lock too, so no older
// measurement is published after a newer one; eviction runs once it is
// let go.
//
// No line, and an error, if shutdown began or ctx ended before the calls
// it waited for returned, if the commit failed, or if a call it waited
// for ended in a storage failure. A shutdown that begins after that last
// look, during the commit or the append, may find the line written, and
// it is a true one: the index it follows is committed. A ledger write
// that fails answers an error, and the line stands if the file then holds
// it (D7). What budget, busy or a full queue left unfetched waits for a
// click; the line is written. A click's call that starts while Prefetch
// waits is its own, and doesn't hold the line up.
func (s *Store) Prefetch(ctx context.Context, account, name, content string, urls []string) error {
	if !config.ValidName(account) || !ValidGen(name) {
		return errName
	}
	var distinct []string
	dup := map[string]bool{}
	for _, u := range urls {
		if !dup[u] {
			dup[u] = true
			distinct = append(distinct, u)
		}
	}
	g := s.acquire(account, name)
	defer s.release(g)
	watch := map[string]*call{}
	g.mu.Lock()
	wrote, err := s.load(g)
	if err == nil {
		var started bool
		a := Ask{Account: account, Gen: name, Content: content, URLs: distinct, Start: true}
		started, err = s.start(g, a, distinct, watch, map[string]string{})
		wrote = wrote || started
	}
	if wrote {
		s.resize(account, name)
	}
	g.mu.Unlock()
	if wrote {
		s.evict()
	}
	// A start whose commit failed has taken back what it would have
	// started, and left in watch the calls it joined: those are waited
	// for too.
	storage := false
	for _, c := range watch {
		select {
		case <-c.done:
		case <-ctx.Done():
			return ErrStopped
		}
		storage = storage || c.storage
	}
	if err != nil {
		return err
	}
	if s.prefetched != nil {
		s.prefetched()
	}
	switch {
	case storage:
		return ErrStorage
	case ctx.Err() != nil || s.stopped():
		return ErrStopped
	}
	g.mu.Lock()
	_, err = s.load(g)
	if err == nil {
		err = s.commitIndex(g, true)
	}
	if err == nil {
		err = s.Record(account, name)
	}
	s.resize(account, name)
	g.mu.Unlock()
	s.evict()
	return err
}

// stopped says shutdown began: nothing starts after it, and a call that
// ran into it said nothing of its URL.
func (s *Store) stopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed || s.ctx.Err() != nil
}
