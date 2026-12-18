package contacts

// The index (docs/contacts.md C3): every address a pass's two lists name,
// mapped to a name, whether it is saved, and a photo URL; and for each
// URL, the file its photo is in and when it was fetched.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/jmckible/pneu/internal/google"
)

// Entry is what the index knows of one address.
type Entry struct {
	Name  string // "" when no person naming it has one
	Saved bool   // a connection names it from a CONTACT source
	Photo string // the photo's URL; "" for none
}

// photoRec is a URL's photo: its file's hash and when it was fetched. A
// File of "" is a URL that answered 404 or 410 at Fetched: no photo, and
// not asked again until it's due.
type photoRec struct {
	File    string
	Fetched time.Time
}

// Index is one account's index. Once published it is never changed, so
// readers hold it without a lock.
type Index struct {
	Address, Sub string // the grant's, as contacts.json had them
	Entries      map[string]Entry
	Photos       map[string]photoRec // by URL; only URLs an entry names
	files        map[string]bool     // the hashes Photos names
}

// newIndex is an index of entries, keeping the records of old (nil for
// none) for the URLs entries still name.
func newIndex(address, sub string, entries map[string]Entry, old map[string]photoRec) *Index {
	idx := &Index{Address: address, Sub: sub, Entries: entries, Photos: map[string]photoRec{}}
	for _, e := range entries {
		if r, ok := old[e.Photo]; ok && e.Photo != "" {
			idx.Photos[e.Photo] = r
		}
	}
	idx.index()
	return idx
}

// withPhotos is a copy of idx with photos as its records, kept only for
// URLs an entry names.
func (idx *Index) withPhotos(photos map[string]photoRec) *Index {
	return newIndex(idx.Address, idx.Sub, idx.Entries, photos)
}

func (idx *Index) index() {
	idx.files = map[string]bool{}
	for _, r := range idx.Photos {
		if r.File != "" {
			idx.files[r.File] = true
		}
	}
}

// urls are the photo URLs the entries name, sorted.
func (idx *Index) urls() []string {
	set := map[string]bool{}
	for _, e := range idx.Entries {
		if e.Photo != "" {
			set[e.Photo] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// --- building ----------------------------------------------------------

// normalAddress is v lowercased, if that parses with net/mail as exactly
// one mailbox that is the whole of it (no display name, no quoting that
// parsing would undo).
func normalAddress(v string) (string, bool) {
	s := strings.ToLower(v)
	a, err := mail.ParseAddress(s)
	if err != nil || a.Name != "" || a.Address != s {
		return "", false
	}
	return s, true
}

// The ranks of a candidate's kind, best first: a saved contact, a
// connection naming the address only from a profile, an other contact.
const (
	rankSaved = iota
	rankConnection
	rankOther
)

// candidate is one person naming an address.
type candidate struct {
	rank     int
	primary  bool // the address's field is the person's primary one
	name     string
	photo    google.Photo // URL "" for none
	resource string
}

// photoRank: a CONTACT source's photo (the owner chose it) over a
// profile's, over none.
func photoRank(p google.Photo) int {
	switch {
	case p.URL == "":
		return 2
	case p.Source == google.SourceContact:
		return 0
	}
	return 1
}

// better orders candidates, best first, by C3's fixed order: kind, then
// a primary field, then the photo's source, then the smaller resource
// name.
func better(a, b candidate) int {
	if c := cmp.Compare(a.rank, b.rank); c != 0 {
		return c
	}
	if a.primary != b.primary {
		if a.primary {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(photoRank(a.photo), photoRank(b.photo)); c != 0 {
		return c
	}
	return strings.Compare(a.resource, b.resource)
}

// personName is a person's primary name, else a CONTACT source's, else
// the first.
func personName(p google.Person) string {
	if len(p.Names) == 0 {
		return ""
	}
	best := slices.MinFunc(p.Names, func(a, b google.Name) int {
		if a.Primary != b.Primary {
			if a.Primary {
				return -1
			}
			return 1
		}
		ac, bc := a.Source == google.SourceContact, b.Source == google.SourceContact
		if ac != bc {
			if ac {
				return -1
			}
			return 1
		}
		return 0
	})
	return best.Display
}

// personPhoto is a person's best photo that isn't Google's placeholder:
// a CONTACT source's over a profile's, then a primary one, then the
// first. URL "" for none.
func personPhoto(ps []google.Photo) google.Photo {
	var p google.Photo
	for _, ph := range ps {
		if ph.Default || ph.URL == "" {
			continue
		}
		if p.URL == "" || photoRank(ph) < photoRank(p) || (photoRank(ph) == photoRank(p) && ph.Primary && !p.Primary) {
			p = ph
		}
	}
	return p
}

// buildEntries is C3's step 2: every address either list names, mapped
// to its entry. A name comes from the best candidate that has one, a
// photo from the best that has one, and an address is saved if any
// candidate saves it.
func buildEntries(connections, others []google.Person) map[string]Entry {
	cands := map[string][]candidate{}
	add := func(p google.Person, other bool) {
		name := personName(p)
		photo := personPhoto(p.Photos)
		seen := map[string]int{} // address -> its candidate's place in cands[address]
		for _, e := range p.Emails {
			addr, ok := normalAddress(e.Value)
			if !ok {
				continue
			}
			i, ok := seen[addr]
			if !ok {
				rank := rankConnection
				if other {
					rank = rankOther
				}
				cands[addr] = append(cands[addr], candidate{rank: rank, name: name, photo: photo, resource: p.Resource})
				i = len(cands[addr]) - 1
				seen[addr] = i
			}
			c := &cands[addr][i]
			if !other && e.Source == google.SourceContact {
				c.rank = rankSaved
			}
			c.primary = c.primary || e.Primary
		}
	}
	for _, p := range connections {
		add(p, false)
	}
	for _, p := range others {
		add(p, true)
	}
	entries := make(map[string]Entry, len(cands))
	for addr, cs := range cands {
		slices.SortFunc(cs, better)
		var e Entry
		for _, c := range cs {
			e.Saved = e.Saved || c.rank == rankSaved
			if e.Name == "" {
				e.Name = c.name
			}
			if e.Photo == "" {
				e.Photo = c.photo.URL
			}
		}
		entries[addr] = e
	}
	return entries
}

// --- index.json ----------------------------------------------------------

// MaxIndex caps index.json.
const MaxIndex = 64 << 20

const indexVersion = 1

type indexWire struct {
	Version int         `json:"version"`
	Address string      `json:"address"`
	Sub     string      `json:"sub"`
	Entries []entryWire `json:"entries"`
	Photos  []photoWire `json:"photos"`
}

type entryWire struct {
	Address string `json:"address"`
	Name    string `json:"name"`
	Saved   bool   `json:"saved"`
	Photo   string `json:"photo"`
}

type photoWire struct {
	URL     string `json:"url"`
	File    string `json:"file"`
	Fetched string `json:"fetched"`
}

// encode is index.json's bytes: entries and photos sorted, so a pass
// that changed nothing writes the same file.
func (idx *Index) encode() ([]byte, error) {
	w := indexWire{Version: indexVersion, Address: idx.Address, Sub: idx.Sub, Entries: []entryWire{}, Photos: []photoWire{}}
	for _, a := range slices.Sorted(maps.Keys(idx.Entries)) {
		e := idx.Entries[a]
		w.Entries = append(w.Entries, entryWire{a, e.Name, e.Saved, e.Photo})
	}
	for _, u := range slices.Sorted(maps.Keys(idx.Photos)) {
		r := idx.Photos[u]
		w.Photos = append(w.Photos, photoWire{u, r.File, r.Fetched.UTC().Format(time.RFC3339)})
	}
	b, err := json.Marshal(w)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxIndex {
		return nil, fmt.Errorf("contacts: index over %d bytes", MaxIndex)
	}
	return append(b, '\n'), nil
}

// The bounds index.json's fields are held to, the People lists' own.
const (
	maxName     = 512
	maxPhotoURL = 2048
)

// parseIndex reads index.json: exactly its keys, nothing after, and
// every field held to what a pass would have written.
func parseIndex(b []byte) (*Index, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var w indexWire
	if err := dec.Decode(&w); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("contacts: index: data after the object")
	}
	if w.Version != indexVersion || !google.ValidAddress(w.Address) || !google.ValidSub(w.Sub) {
		return nil, errors.New("contacts: index: bad header")
	}
	idx := &Index{Address: w.Address, Sub: w.Sub, Entries: map[string]Entry{}, Photos: map[string]photoRec{}}
	for _, e := range w.Entries {
		a, ok := normalAddress(e.Address)
		switch {
		case !ok || a != e.Address:
			return nil, errors.New("contacts: index: bad address")
		case e.Name != "" && !plainText(e.Name, maxName):
			return nil, errors.New("contacts: index: bad name")
		case e.Photo != "" && !printable(e.Photo, maxPhotoURL):
			return nil, errors.New("contacts: index: bad photo URL")
		}
		if _, dup := idx.Entries[a]; dup {
			return nil, errors.New("contacts: index: an address twice")
		}
		idx.Entries[a] = Entry{Name: e.Name, Saved: e.Saved, Photo: e.Photo}
	}
	for _, p := range w.Photos {
		t, err := time.Parse(time.RFC3339, p.Fetched)
		switch {
		case !printable(p.URL, maxPhotoURL):
			return nil, errors.New("contacts: index: bad photo URL")
		case p.File != "" && !ValidHash(p.File):
			return nil, errors.New("contacts: index: bad photo file")
		case err != nil:
			return nil, errors.New("contacts: index: bad fetch time")
		}
		if _, dup := idx.Photos[p.URL]; dup {
			return nil, errors.New("contacts: index: a URL twice")
		}
		idx.Photos[p.URL] = photoRec{File: p.File, Fetched: t}
	}
	return idx.withPhotos(idx.Photos), nil
}

// printable: 1..max bytes of visible ASCII, as a URL the People lists
// keep is.
func printable(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f {
			return false
		}
	}
	return true
}

// plainText: 1..max bytes with no control character, as a name the
// People lists keep is.
func plainText(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}
