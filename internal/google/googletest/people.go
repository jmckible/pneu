package googletest

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jmckible/pneu/internal/google"
)

// opKind is the grant kind whose scopes op needs.
func opKind(op google.Op) google.Kind {
	switch op {
	case google.OpProfile, google.OpWatch, google.OpStop:
		return google.Mailbox
	case google.OpConnections, google.OpOtherContacts:
		return google.Contacts
	}
	return google.Owner
}

// --- People ------------------------------------------------------------

// book is one user's two People lists, as Google holds them.
type book struct {
	connections, other []google.Person
}

// SetConnections replaces email's contacts (people.connections.list) with
// people. A person's Resource is "people/c<n>" when empty; a field's
// Source says which source it came from, so a list read without
// READ_SOURCE_TYPE_PROFILE loses the PROFILE ones, as Google's does.
func (f *Fake) SetConnections(email string, people ...google.Person) {
	f.setPeople(email, "people/c", people, func(b *book, p []google.Person) { b.connections = p })
}

// SetOtherContacts replaces email's other contacts (otherContacts.list),
// as SetConnections; an empty Resource is "otherContacts/c<n>".
func (f *Fake) SetOtherContacts(email string, people ...google.Person) {
	f.setPeople(email, "otherContacts/c", people, func(b *book, p []google.Person) { b.other = p })
}

func (f *Fake) setPeople(email, prefix string, people []google.Person, set func(*book, []google.Person)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.people[strings.ToLower(email)]
	if b == nil {
		b = &book{}
		f.people[strings.ToLower(email)] = b
	}
	people = slices.Clone(people)
	for i := range people {
		if people[i].Resource == "" {
			f.nextID++
			people[i].Resource = prefix + strconv.Itoa(f.nextID)
		}
	}
	set(b, people)
}

// Contact is a saved contact's person: one name and one address from a
// CONTACT source, both primary.
func Contact(name, email string) google.Person {
	m := google.Meta{Primary: true, Source: google.SourceContact}
	return google.Person{Names: []google.Name{{Display: name, Meta: m}}, Emails: []google.Email{{Value: email, Meta: m}}}
}

// Placeholder is Google's lettered placeholder photo: Default, from the
// profile, at a URL on the first photo host.
func Placeholder() google.Photo {
	return google.Photo{URL: "https://" + google.PhotoHosts()[0] + "/a/default-placeholder", Default: true,
		Meta: google.Meta{Primary: true, Source: google.SourceProfile}}
}

// pageState is what a page token the fake issued stands for: whose list
// it pages, the request every later page must repeat, and where it
// starts.
type pageState struct {
	op    google.Op
	email string
	query string // the request's query but pageToken, encoded
	start int
}

// listParams are the query parameters each list takes; anything else is
// refused, as Google refuses an unknown name.
var listParams = map[google.Op][]string{
	google.OpConnections:   {"personFields", "sources", "pageSize", "pageToken", "requestSyncToken", "sortOrder"},
	google.OpOtherContacts: {"readMask", "sources", "pageSize", "pageToken", "requestSyncToken"},
}

// listSources are the read source types each list accepts; another, or
// a value that isn't one at all, is refused.
var listSources = map[google.Op][]string{
	google.OpConnections:   {"READ_SOURCE_TYPE_CONTACT", "READ_SOURCE_TYPE_PROFILE", "READ_SOURCE_TYPE_DOMAIN_CONTACT"},
	google.OpOtherContacts: {"READ_SOURCE_TYPE_CONTACT", "READ_SOURCE_TYPE_PROFILE"},
}

// servePeople answers a People list page as Google does: a page token
// is one the fake issued for this list and user, and every parameter but
// pageToken must be the first page's; a sync token only when asked for,
// on the last page.
func (f *Fake) servePeople(w http.ResponseWriter, op google.Op, at *accessTok, q url.Values) {
	refuse := func() { jsonAnswer(w, 400, apiError(400, "INVALID_ARGUMENT", "")) }
	mask, items := "personFields", "connections"
	if op == google.OpOtherContacts {
		mask, items = "readMask", "otherContacts"
	}
	for k := range q {
		if !slices.Contains(listParams[op], k) || (k != "sources" && len(q[k]) != 1) {
			refuse()
			return
		}
	}
	fields := strings.Split(q.Get(mask), ",")
	slices.Sort(fields)
	sources := q["sources"]
	size, err := strconv.Atoi(q.Get("pageSize"))
	sync := q.Get("requestSyncToken")
	switch {
	case !slices.Equal(fields, []string{"emailAddresses", "metadata", "names", "photos"}),
		slices.ContainsFunc(sources, func(s string) bool { return !slices.Contains(listSources[op], s) }),
		len(slices.Compact(slices.Sorted(slices.Values(sources)))) != len(sources),
		!slices.Contains(sources, "READ_SOURCE_TYPE_CONTACT"), // Google needs it whenever sources are given
		err != nil || size < 1 || size > 1000,
		sync != "" && sync != "true" && sync != "false":
		refuse()
		return
	}
	profile := slices.Contains(sources, "READ_SOURCE_TYPE_PROFILE")
	if f.PeoplePage > 0 {
		size = min(size, f.PeoplePage)
	}
	rest := url.Values{}
	for k, v := range q {
		if k != "pageToken" {
			rest[k] = v
		}
	}
	email := strings.ToLower(at.g.user.Email)
	f.mu.Lock()
	defer f.mu.Unlock()
	start := 0
	if _, ok := q["pageToken"]; ok {
		st, ok := f.pages[q.Get("pageToken")]
		if !ok || st.op != op || st.email != email || st.query != rest.Encode() {
			refuse()
			return
		}
		start = st.start
	}
	var list []google.Person
	if b := f.people[email]; b != nil {
		list = b.connections
		if op == google.OpOtherContacts {
			list = b.other
		}
	}
	start = min(start, len(list))
	end := min(start+size, len(list))
	page := []any{}
	for _, p := range list[start:end] {
		page = append(page, encodePerson(p, profile))
	}
	answer := map[string]any{items: page}
	if op == google.OpConnections {
		answer["totalPeople"], answer["totalItems"] = len(list), len(list)
	} else {
		answer["totalSize"] = len(list)
	}
	switch {
	case end < len(list):
		token := "pt" + randomID()
		f.pages[token] = pageState{op: op, email: email, query: rest.Encode(), start: end}
		answer["nextPageToken"] = token
	case sync == "true":
		answer["nextSyncToken"] = "sync" + randomID()
	}
	jsonAnswer(w, 200, answer)
}

// encodePerson is p as Google answers it, with the fields pneu doesn't
// read beside the ones it does.
func encodePerson(p google.Person, profile bool) map[string]any {
	meta := func(m google.Meta) map[string]any {
		out := map[string]any{"source": map[string]any{"type": string(m.Source), "id": "src1", "etag": "e"}}
		if m.Primary {
			out["primary"] = true
			out["sourcePrimary"] = true
		}
		return out
	}
	// READ_SOURCE_TYPE_PROFILE reads all three profile sources.
	shown := func(m google.Meta) bool {
		return profile || !slices.Contains([]google.Source{google.SourceProfile, google.SourceAccount, google.SourceDomainProfile}, m.Source)
	}
	var names, emails, photos []any
	for _, n := range p.Names {
		if shown(n.Meta) {
			names = append(names, map[string]any{"metadata": meta(n.Meta), "displayName": n.Display,
				"givenName": n.Display, "displayNameLastFirst": n.Display})
		}
	}
	for _, e := range p.Emails {
		if shown(e.Meta) {
			emails = append(emails, map[string]any{"metadata": meta(e.Meta), "value": e.Value,
				"type": "home", "formattedType": "Home"})
		}
	}
	for _, ph := range p.Photos {
		if shown(ph.Meta) {
			o := map[string]any{"metadata": meta(ph.Meta), "url": ph.URL}
			if ph.Default {
				o["default"] = true
			}
			photos = append(photos, o)
		}
	}
	out := map[string]any{"resourceName": p.Resource, "etag": "%Eg0BAgMJLjc9Pj9AGgECIgw=",
		"metadata": map[string]any{"objectType": "PERSON", "sources": []any{map[string]any{"type": "CONTACT", "id": "x"}}}}
	if names != nil {
		out["names"] = names
	}
	if emails != nil {
		out["emailAddresses"] = emails
	}
	if photos != nil {
		out["photos"] = photos
	}
	return out
}

// --- photos ------------------------------------------------------------

// PhotoAnswer is what a photo host answers for one path.
type PhotoAnswer struct {
	Status   int    // 0: 200
	Type     string // Content-Type
	Body     []byte
	Location string // a redirect's
	Cut      bool   // the connection closes before the body's end
}

// SetPhoto makes host answer path (which starts with /) with a, and
// returns the photo's URL as the People API would name it. host must be
// one of google.PhotoHosts to be reachable through the API; any other
// host's URL is for testing that it's refused.
func (f *Fake) SetPhoto(host, path string, a PhotoAnswer) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.photos[host+path] = a
	return "https://" + host + path
}

// JPEGPhoto and PNGPhoto are a 200 answer with a w×h image of that type.
func JPEGPhoto(w, h int) PhotoAnswer {
	var b bytes.Buffer
	jpeg.Encode(&b, picture(w, h), &jpeg.Options{Quality: 90})
	return PhotoAnswer{Type: "image/jpeg", Body: b.Bytes()}
}

func PNGPhoto(w, h int) PhotoAnswer {
	var b bytes.Buffer
	png.Encode(&b, picture(w, h))
	return PhotoAnswer{Type: "image/png", Body: b.Bytes()}
}

// picture is a w×h gradient, half transparent on the right.
func picture(w, h int) image.Image {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			a := uint8(255)
			if x >= w/2 {
				a = 0
			}
			img.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), 128, a})
		}
	}
	return img
}

func (f *Fake) servePhoto(w http.ResponseWriter, r *http.Request, host, path string) {
	if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
		w.WriteHeader(http.StatusBadRequest) // a photo URL is public; nothing rides along
		return
	}
	if q := r.URL.Query(); q.Get("sz") != strconv.Itoa(google.PhotoSize) || len(q["sz"]) != 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	a, ok := f.photos[host+path]
	f.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if a.Type != "" {
		w.Header().Set("Content-Type", a.Type)
	} else {
		w.Header()["Content-Type"] = nil // no type at all: net/http would sniff one
	}
	if a.Location != "" {
		w.Header().Set("Location", a.Location)
	}
	st := a.Status
	if st == 0 {
		st = http.StatusOK
	}
	if a.Cut {
		w.Header().Set("Content-Length", strconv.Itoa(len(a.Body)+1024)) // net/http closes a short body's connection
	}
	w.WriteHeader(st)
	w.Write(a.Body)
}
