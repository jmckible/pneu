package google

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/jmckible/pneu/internal/jsonopt"
)

// The People lists' bounds (docs/contacts.md C3).
const (
	// MaxPeople bounds a pass: both lists, every page of each, people
	// with no address included. Past it a list fails with CodeTooMany.
	MaxPeople = 20000
	// MaxAddresses is how many of a person's addresses are kept, in
	// Google's order; the rest are dropped.
	MaxAddresses = 10
	// MaxPage caps one list page's body, in place of MaxBody.
	MaxPage = 4 << 20
	// PageSize is the people asked for a page (both lists' maximum).
	PageSize = 1000
	// MaxPages bounds one list's pages: MaxPeople in full pages, and a
	// little slack for short ones. A list that runs past it is out of
	// shape.
	MaxPages = MaxPeople/PageSize + 5
)

// Bounds on what a list keeps of a person: names and photos past
// maxKept are dropped, as are a name, address or URL over its length.
const (
	maxKept     = 10
	maxName     = 512
	maxAddress  = 320
	maxPhotoURL = 2048
	maxToken    = 4096 // a page token
)

// personFields is what both lists ask for (personFields and readMask).
const personFields = "names,emailAddresses,photos,metadata"

// readSources are both lists' sources: a saved contact's own fields, and
// the profile's, which is where most people's photo is.
var readSources = []string{"READ_SOURCE_TYPE_CONTACT", "READ_SOURCE_TYPE_PROFILE"}

// Source is where a field of a person came from (metadata.source.type),
// as one of a closed set; a type pneu doesn't know is SourceUnknown.
type Source string

const (
	SourceUnknown       Source = ""
	SourceAccount       Source = "ACCOUNT"
	SourceProfile       Source = "PROFILE"
	SourceDomainProfile Source = "DOMAIN_PROFILE"
	SourceContact       Source = "CONTACT"
	SourceOtherContact  Source = "OTHER_CONTACT"
	SourceDomainContact Source = "DOMAIN_CONTACT"
)

// Sources are every known Source.
var Sources = []Source{SourceAccount, SourceProfile, SourceDomainProfile, SourceContact, SourceOtherContact, SourceDomainContact}

func sourceOf(s string) Source {
	for _, k := range Sources {
		if string(k) == s {
			return k
		}
	}
	return SourceUnknown
}

// Meta is a field's metadata: whether Google marks it the person's
// primary one, and where it came from.
type Meta struct {
	Primary bool
	Source  Source
}

// Name is one of a person's names: its displayName.
type Name struct {
	Display string
	Meta
}

// Email is one of a person's addresses, as Google holds it: not yet
// parsed or lowercased (the index does both).
type Email struct {
	Value string
	Meta
}

// Photo is one of a person's photos. Default is Google's lettered
// placeholder, never a face.
type Photo struct {
	URL     string
	Default bool
	Meta
}

// Person is one entry of a People list, with what the contacts index
// reads (C3): its resource name, names, addresses and photos.
type Person struct {
	Resource string // people/… or otherContacts/…
	Names    []Name
	Emails   []Email
	Photos   []Photo
}

// The lists' resource names.
var (
	connectionRE   = regexp.MustCompile(`^people/[A-Za-z0-9_-]{1,255}$`)
	otherContactRE = regexp.MustCompile(`^otherContacts/[A-Za-z0-9_-]{1,255}$`)
)

// list is one of the two People lists.
type list struct {
	op       Op
	path     string
	mask     string // the query parameter naming the fields
	items    string // the answer's key holding the people
	resource *regexp.Regexp
}

var (
	connectionsList   = list{OpConnections, "/v1/people/me/connections", "personFields", "connections", connectionRE}
	otherContactsList = list{OpOtherContacts, "/v1/otherContacts", "readMask", "otherContacts", otherContactRE}
)

// Budget is what's left of a pass's MaxPeople, shared by its two lists:
// every person either list reads spends one, with an address or not, and
// a list that would spend past it fails with CodeTooMany. A pass lists in
// turn, so a Budget isn't for concurrent use.
type Budget struct{ left int }

// NewBudget is a pass's whole budget, MaxPeople.
func NewBudget() *Budget { return &Budget{left: MaxPeople} }

// Left is how many more people the pass may read.
func (b *Budget) Left() int { return b.left }

// Connections lists the account's contacts (people.connections.list),
// every page, with a contacts token, spending b. People with no address
// spend it but aren't returned.
func (a *API) Connections(ctx context.Context, access string, b *Budget) ([]Person, error) {
	return a.people(ctx, access, connectionsList, b)
}

// OtherContacts lists the account's other contacts (otherContacts.list),
// the ones Google makes from interactions, as Connections does.
func (a *API) OtherContacts(ctx context.Context, access string, b *Budget) ([]Person, error) {
	return a.people(ctx, access, otherContactsList, b)
}

// errTooMany: the list ran past its budget.
var errTooMany = errors.New("google: too many people")

func (a *API) people(ctx context.Context, access string, l list, budget *Budget) ([]Person, error) {
	if !printable(access, MaxAccess) || budget == nil {
		return nil, fail(l.op, CodeUnknown)
	}
	var out []Person
	token := ""
	tokens := map[string]bool{} // every token this list has followed
	for range MaxPages {
		q := url.Values{
			l.mask:     {personFields},
			"sources":  readSources,
			"pageSize": {strconv.Itoa(PageSize)},
		}
		if token != "" {
			q.Set("pageToken", token)
		}
		b, err := a.call(ctx, request{op: l.op, host: PeopleHost, method: http.MethodGet,
			path: l.path, query: q, bearer: access, max: MaxPage})
		if err != nil {
			return nil, err
		}
		page, next, n, err := parsePage(b, l, budget.left)
		switch {
		case errors.Is(err, errTooMany):
			budget.left = 0
			return nil, fail(l.op, CodeTooMany)
		case err != nil:
			return nil, fail(l.op, CodeUnknown)
		}
		budget.left -= n
		out = append(out, page...)
		if next == "" {
			return out, nil
		}
		if tokens[next] {
			return nil, fail(l.op, CodeUnknown) // a page already read: it would never end
		}
		tokens[next] = true
		token = next
	}
	return nil, fail(l.op, CodeUnknown)
}

// The wire shapes of a list page, by the fields asked for; every other
// field (etag, verified, sourcePrimary, nextSyncToken, totalPeople,
// totalItems, totalSize and the rest) is skipped.
type (
	wireMeta struct {
		Primary bool `json:"primary"`
		Source  struct {
			Type string `json:"type"` // id, etag, updateTime, profileMetadata: skipped
		} `json:"source"`
	}
	wirePerson struct {
		Resource string `json:"resourceName"`
		Names    []struct {
			Display string   `json:"displayName"`
			Meta    wireMeta `json:"metadata"`
		} `json:"names"`
		Emails []struct {
			Value string   `json:"value"`
			Meta  wireMeta `json:"metadata"`
		} `json:"emailAddresses"`
		Photos []struct {
			URL     string   `json:"url"`
			Default bool     `json:"default"`
			Meta    wireMeta `json:"metadata"`
		} `json:"photos"`
	}
	wirePage struct {
		Connections   jsontext.Value `json:"connections"`
		OtherContacts jsontext.Value `json:"otherContacts"`
		Next          string         `json:"nextPageToken"`
	}
)

// parsePage reads one list page: the people with an address, the next
// page's token ("" for the last), and how many people it held, at most
// room.
func parsePage(b []byte, l list, room int) (people []Person, next string, n int, err error) {
	var page wirePage
	if err := json.Unmarshal(b, &page, jsonopt.NoNull); err != nil {
		return nil, "", 0, err
	}
	if page.Next != "" && !printable(page.Next, maxToken) {
		return nil, "", 0, errShape
	}
	items := page.Connections
	if l.items == "otherContacts" {
		items = page.OtherContacts
	}
	var wire []wirePerson
	if items != nil {
		wire, err = jsonopt.Array[wirePerson](items, room, jsonopt.NoNull)
		if errors.Is(err, jsonopt.ErrOver) {
			return nil, "", 0, errTooMany
		}
		if err != nil {
			return nil, "", 0, err
		}
	}
	for _, w := range wire {
		p, err := person(w, l.resource)
		if err != nil {
			return nil, "", 0, err
		}
		if len(p.Emails) > 0 {
			people = append(people, p)
		}
	}
	return people, page.Next, len(wire), nil
}

// person keeps what a list reads of w.
func person(w wirePerson, resource *regexp.Regexp) (Person, error) {
	if !resource.MatchString(w.Resource) {
		return Person{}, errShape
	}
	p := Person{Resource: w.Resource}
	for _, n := range w.Names {
		meta, err := keepMeta(n.Meta)
		if err != nil {
			return Person{}, err
		}
		if keep(n.Display, maxName) && len(p.Names) < maxKept {
			p.Names = append(p.Names, Name{n.Display, meta})
		}
	}
	for _, e := range w.Emails {
		meta, err := keepMeta(e.Meta)
		if err != nil {
			return Person{}, err
		}
		if keep(e.Value, maxAddress) && len(p.Emails) < MaxAddresses {
			p.Emails = append(p.Emails, Email{e.Value, meta})
		}
	}
	for _, ph := range w.Photos {
		meta, err := keepMeta(ph.Meta)
		if err != nil {
			return Person{}, err
		}
		if printable(ph.URL, maxPhotoURL) && len(p.Photos) < maxKept {
			p.Photos = append(p.Photos, Photo{ph.URL, ph.Default, meta})
		}
	}
	return p, nil
}

// keepMeta keeps a field's metadata: primary and source.type.
func keepMeta(m wireMeta) (Meta, error) {
	if len(m.Source.Type) > 64 {
		return Meta{}, errShape
	}
	return Meta{m.Primary, sourceOf(m.Source.Type)}, nil
}

// keep: s is 1..max bytes with no control character.
func keep(s string, max int) bool {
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
