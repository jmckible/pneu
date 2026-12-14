package imgstore

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jmckible/pneu/internal/config"
)

// evictPrefix names a generation renamed aside for removal, in its
// account's directory.
const evictPrefix = ".evict-"

// genSize is a generation's bytes on disk and its index's time, the
// eviction order.
type genSize struct {
	bytes int64
	mod   time.Time
}

// measure sums a generation directory's files; mod is its index's time,
// or the directory's without one. False: the directory isn't there.
func measure(dir string) (genSize, bool) {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return genSize{}, false
	}
	sz := genSize{mod: fi.ModTime()}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return sz, true
	}
	for _, e := range ents {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		sz.bytes += info.Size()
		if e.Name() == indexName {
			sz.mod = info.ModTime()
		}
	}
	return sz, true
}

// scan sums the cache at startup, and removes what an eviction left
// renamed aside.
func (s *Store) scan() {
	accts, err := os.ReadDir(s.cache)
	if err != nil {
		return
	}
	for _, a := range accts {
		if !a.IsDir() || !config.ValidName(a.Name()) {
			continue
		}
		dir := filepath.Join(s.cache, a.Name())
		gens, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, g := range gens {
			switch {
			case strings.HasPrefix(g.Name(), evictPrefix):
				os.RemoveAll(filepath.Join(dir, g.Name()))
			case g.IsDir() && ValidGen(g.Name()):
				if sz, ok := measure(filepath.Join(dir, g.Name())); ok {
					s.sizes[a.Name()+"/"+g.Name()] = sz
					s.total += sz.bytes
				}
			}
		}
	}
}

// resize measures a generation again after a write or an eviction, under
// the generation's lock, which every write and eviction holds: so no
// measurement is published after a later one.
func (s *Store) resize(account, name string) {
	sz, ok := measure(s.genDir(account, name))
	k := account + "/" + name
	if s.measured != nil {
		s.measured(k)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total -= s.sizes[k].bytes
	delete(s.sizes, k)
	if ok {
		s.sizes[k] = sz
		s.total += sz.bytes
	}
}

// evict removes whole generations, oldest index first, while the cache is
// over its budget, never one with a fetch in flight: renamed aside under
// the generation's lock, then removed. Called holding no generation's
// lock.
func (s *Store) evict() {
	s.evictMu.Lock()
	defer s.evictMu.Unlock()
	skip := map[string]bool{}
	for {
		s.mu.Lock()
		if s.total <= s.limit {
			s.mu.Unlock()
			return
		}
		oldest, at := "", time.Time{}
		for k, sz := range s.sizes {
			if skip[k] {
				continue
			}
			if oldest == "" || sz.mod.Before(at) || sz.mod.Equal(at) && k < oldest {
				oldest, at = k, sz.mod
			}
		}
		s.mu.Unlock()
		if oldest == "" {
			return
		}
		account, name, _ := strings.Cut(oldest, "/")
		g := s.acquire(account, name)
		g.mu.Lock()
		if len(g.calls) > 0 {
			g.mu.Unlock()
			s.release(g)
			skip[oldest] = true
			continue
		}
		aside := filepath.Join(s.cache, account, evictPrefix+name+"-"+randomHex())
		err := os.Rename(s.genDir(account, name), aside)
		g.loaded, g.idx = false, newIndex()
		s.resize(account, name)
		g.mu.Unlock()
		s.release(g)
		if err == nil {
			os.RemoveAll(aside)
		} else if !errors.Is(err, fs.ErrNotExist) {
			skip[oldest] = true
		}
	}
}

func randomHex() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
