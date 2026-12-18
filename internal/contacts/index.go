package contacts

// The index (docs/contacts.md C3): every address a pass's two lists name,
// mapped to a name, whether it is saved, and a photo URL; and for each
// URL, the file its photo is in and when it was fetched.

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/strictjson"
)

// Entry is what the index knows of one address.
type Entry struct {
	Name  string // "" when no person naming it has one
	Saved bool   // a connection names it from a CONTACT source
	Photo string // the photo's URL; "" for none
}

// photoRec is what a URL's last fetch left: the file its photo is in and
// when it was fetched; or no file, with Fetched set, for a URL that
// answered 404 or 410 then (not asked again until it's due); or no file
// and no Fetched for one whose last fetch failed otherwise (due at the
// next pass). Tried is when it was last asked for, whatever came of it:
// due photos go least recently tried first.
type photoRec struct {
	File    string
	Fetched time.Time
	Tried   time.Time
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

// maxAddress bounds an index's address, as the People lists bound theirs.
const maxAddress = 320

// normalAddress is the address v names, lowercased, if net/mail parses v
// as exactly one mailbox (a display name and quoting allowed: the
// address is the parsed one).
func normalAddress(v string) (string, bool) {
	a, err := mail.ParseAddress(v)
	if err != nil || a.Address == "" {
		return "", false
	}
	s := strings.ToLower(a.Address)
	if len(s) > maxAddress {
		return "", false
	}
	return s, true
}

// validKey reports whether k is an address normalAddress gives: the one
// it names when written as a bare mailbox.
func validKey(k string) bool {
	if k == "" {
		return false
	}
	a, ok := normalAddress((&mail.Address{Address: k}).String())
	return ok && a == k
}

// The kinds of candidate, best first: a saved contact (a connection
// naming the address from a CONTACT source), and anything else (an other
// contact, or a connection naming it only from a profile).
const (
	rankSaved = iota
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

// personPhoto is a person's best photo that isn't Google's placeholder,
// by C3's order within one person: a primary one over not, then a
// CONTACT source's over a profile's, then the first. URL "" for none.
func personPhoto(ps []google.Photo) google.Photo {
	var p google.Photo
	for _, ph := range ps {
		if ph.Default || ph.URL == "" {
			continue
		}
		if p.URL == "" || betterPhoto(ph, p) {
			p = ph
		}
	}
	return p
}

// betterPhoto: a is a better photo than b, both real: primary first, then
// a CONTACT source's.
func betterPhoto(a, b google.Photo) bool {
	if a.Primary != b.Primary {
		return a.Primary
	}
	return photoRank(a) < photoRank(b)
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
				cands[addr] = append(cands[addr], candidate{rank: rankOther, name: name, photo: photo, resource: p.Resource})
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
	Fetched string `json:"fetched"` // "" for none
	Tried   string `json:"tried"`
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// encode is index.json's bytes: entries and photos sorted, so a pass
// that changed nothing writes the same file.
func (idx *Index) encode() ([]byte, error) { return idx.encodeMax(MaxIndex) }

// encodeMax is encode with its cap, max bytes, newline included: what
// the reader at start takes.
func (idx *Index) encodeMax(max int) ([]byte, error) {
	w := indexWire{Version: indexVersion, Address: idx.Address, Sub: idx.Sub, Entries: []entryWire{}, Photos: []photoWire{}}
	for _, a := range slices.Sorted(maps.Keys(idx.Entries)) {
		e := idx.Entries[a]
		w.Entries = append(w.Entries, entryWire{a, e.Name, e.Saved, e.Photo})
	}
	for _, u := range slices.Sorted(maps.Keys(idx.Photos)) {
		r := idx.Photos[u]
		w.Photos = append(w.Photos, photoWire{u, r.File, formatTime(r.Fetched), formatTime(r.Tried)})
	}
	b, err := json.Marshal(w)
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if len(b) > max {
		return nil, errIndexBig
	}
	return b, nil
}

// errIndexBig: the index would be over MaxIndex.
var errIndexBig = errors.New("contacts: index: over its cap")

// The bounds index.json's fields are held to, the People lists' own.
const (
	maxName     = 512
	maxPhotoURL = 2048
	maxSub      = 255
)

// errIndex is every refusal of parseIndex: its reader's own errors may
// quote the file, and nothing of the file reaches an error.
var errIndex = errors.New("contacts: index.json isn't one this pneu writes")

// parseIndex reads index.json by token: exactly its keys, each once at
// every depth, nothing after, and every field held to what a pass would
// have written.
func parseIndex(b []byte) (*Index, error) {
	idx, err := readIndex(b)
	if err != nil {
		return nil, errIndex
	}
	return idx, nil
}

func readIndex(b []byte) (*Index, error) {
	idx := &Index{Entries: map[string]Entry{}, Photos: map[string]photoRec{}}
	var version uint64
	seen := map[string]bool{}
	err := strictjson.Whole(b, func(dec *json.Decoder, key string) error {
		seen[key] = true
		var err error
		switch key {
		case "version":
			version, err = strictjson.Uint(dec, 1000)
		case "address":
			idx.Address, err = strictjson.String(dec, maxAddress)
		case "sub":
			idx.Sub, err = strictjson.String(dec, maxSub)
		case "entries":
			err = strictjson.Array(dec, -1, func(int) error { return readEntry(dec, idx) })
		case "photos":
			err = strictjson.Array(dec, -1, func(int) error { return readPhoto(dec, idx) })
		default:
			return strictjson.ErrUnknown
		}
		return err
	})
	switch {
	case err != nil:
		return nil, err
	case len(seen) != 5:
		return nil, errors.New("a key missing")
	case version != indexVersion || !google.ValidAddress(idx.Address) || !google.ValidSub(idx.Sub):
		return nil, errors.New("bad header")
	}
	return idx.withPhotos(idx.Photos), nil
}

func readEntry(dec *json.Decoder, idx *Index) error {
	var (
		w    entryWire
		seen int
	)
	err := strictjson.Object(dec, func(k string) error {
		seen++
		var err error
		switch k {
		case "address":
			w.Address, err = strictjson.String(dec, maxAddress)
		case "name":
			w.Name, err = strictjson.String(dec, maxName)
		case "saved":
			w.Saved, err = strictjson.Bool(dec)
		case "photo":
			w.Photo, err = strictjson.String(dec, maxPhotoURL)
		default:
			return strictjson.ErrUnknown
		}
		return err
	})
	switch {
	case err != nil:
		return err
	case seen != 4:
		return errors.New("a key missing")
	case !validKey(w.Address):
		return errors.New("bad address")
	case w.Name != "" && !plainText(w.Name, maxName):
		return errors.New("bad name")
	case w.Photo != "" && !printable(w.Photo, maxPhotoURL):
		return errors.New("bad photo URL")
	}
	if _, dup := idx.Entries[w.Address]; dup {
		return errors.New("an address twice")
	}
	idx.Entries[w.Address] = Entry{Name: w.Name, Saved: w.Saved, Photo: w.Photo}
	return nil
}

func readPhoto(dec *json.Decoder, idx *Index) error {
	var (
		w     photoWire
		seen  int
		tried bool
	)
	err := strictjson.Object(dec, func(k string) error {
		seen++
		var err error
		switch k {
		case "url":
			w.URL, err = strictjson.String(dec, maxPhotoURL)
		case "file":
			w.File, err = strictjson.String(dec, 68)
		case "fetched":
			w.Fetched, err = strictjson.String(dec, 64)
		case "tried":
			tried = true
			w.Tried, err = strictjson.String(dec, 64)
		default:
			return strictjson.ErrUnknown
		}
		return err
	})
	if err != nil {
		return err
	}
	var r photoRec
	var fetchedOK, triedOK bool
	r.Fetched, fetchedOK = parseTime(w.Fetched)
	r.Tried, triedOK = parseTime(w.Tried)
	switch {
	case seen != 4 && (tried || seen != 3): // an index before tried has none: never tried
		return errors.New("a key missing")
	case !printable(w.URL, maxPhotoURL):
		return errors.New("bad photo URL")
	case w.File != "" && (!ValidHash(w.File) || r.Fetched.IsZero()):
		return errors.New("bad photo file")
	case !fetchedOK || !triedOK:
		return errors.New("bad time")
	}
	r.File = w.File
	if _, dup := idx.Photos[w.URL]; dup {
		return errors.New("a URL twice")
	}
	idx.Photos[w.URL] = r
	return nil
}

// parseTime reads formatTime's form: "" is the zero time.
func parseTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || formatTime(t) != s {
		return time.Time{}, false
	}
	return t, true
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
