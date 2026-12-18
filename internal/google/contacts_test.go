package google_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/google/googletest"
	"github.com/jmckible/pneu/internal/remote"
)

// contactsExchange runs a contacts consent expecting want, approved as
// email, and returns the exchange's answer.
func contactsExchange(t *testing.T, f *googletest.Fake, api *google.API, want, email string) (google.Token, error) {
	t.Helper()
	c, err := google.NewConsent(f.Credentials(), google.Contacts, want)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := f.Approve(c.URL(), email)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := remote.ParseCallback(raw)
	cd, err := c.Callback(q)
	if err != nil {
		t.Fatal(err)
	}
	return api.Exchange(context.Background(), c, cd)
}

// contactsSetup is a contacts token for c@example.com on the fake.
func contactsSetup(t *testing.T) (*googletest.Fake, *google.API, googletest.User, google.Token) {
	t.Helper()
	f := googletest.New(t)
	u := f.AddUser("c@example.com")
	api := f.API()
	tok, err := contactsExchange(t, f, api, u.Email, u.Email)
	if err != nil {
		t.Fatal(err)
	}
	return f, api, u, tok
}

func TestContactsConsent(t *testing.T) {
	f := googletest.New(t)
	u := f.AddUser("c@example.com")
	f.AddUser("other@example.com")
	api := f.API()

	c, err := google.NewConsent(f.Credentials(), google.Contacts, u.Email)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.Parse(c.URL())
	if !gmi.ValidConsentURL(c.URL()) || q.Query().Get("nonce") == "" || q.Query().Get("login_hint") != u.Email ||
		q.Query().Get("scope") != "openid email https://www.googleapis.com/auth/contacts.readonly https://www.googleapis.com/auth/contacts.other.readonly" {
		t.Fatalf("consent URL %s", c.URL())
	}
	if _, err := google.NewConsent(f.Credentials(), google.Contacts, ""); err == nil {
		t.Fatal("a contacts consent with no expected address")
	}

	tok, err := contactsExchange(t, f, api, u.Email, u.Email)
	if err != nil {
		t.Fatal(err)
	}
	if tok.Identity == nil || tok.Identity.Sub != u.Sub || tok.Identity.Email != u.Email || tok.Refresh == "" {
		t.Fatalf("%+v %+v", tok, tok.Identity)
	}
	// The address is compared as Gmail does, ignoring case.
	if _, err := contactsExchange(t, f, api, "C@Example.com", u.Email); err != nil {
		t.Fatal("case:", err)
	}

	// Another account chosen at Google's screen, or an unverified email:
	// the grant isn't the account's.
	_, err = contactsExchange(t, f, api, u.Email, "other@example.com")
	code(t, err, google.CodeIdentity)
	f.MutateNextClaims(func(c map[string]any) { c["email_verified"] = false })
	_, err = contactsExchange(t, f, api, u.Email, u.Email)
	code(t, err, google.CodeIdentity)
	f.MutateNextClaims(func(c map[string]any) { c["email_verified"] = "false" })
	_, err = contactsExchange(t, f, api, u.Email, u.Email)
	code(t, err, google.CodeIdentity)
	f.MutateNextClaims(func(c map[string]any) { delete(c, "email") })
	_, err = contactsExchange(t, f, api, u.Email, u.Email)
	code(t, err, google.CodeIdentity)
	f.FailCode(google.OpExchange, google.CodeIdentity, 1)
	_, err = contactsExchange(t, f, api, u.Email, u.Email)
	code(t, err, google.CodeIdentity)

	// The owner's checks hold too, as out of shape, not identity.
	for name, mut := range map[string]func(map[string]any){
		"aud":   func(c map[string]any) { c["aud"] = "other.apps.googleusercontent.com" },
		"nonce": func(c map[string]any) { c["nonce"] = "replayed" },
		"iss":   func(c map[string]any) { c["iss"] = "https://evil.example.com" },
		"exp":   func(c map[string]any) { c["exp"] = f.Clock.Now().Unix() - 1 },
	} {
		f.MutateNextClaims(mut)
		_, err := contactsExchange(t, f, api, u.Email, u.Email)
		if google.CodeOf(err) != google.CodeUnknown {
			t.Errorf("claims %s: %v", name, err)
		}
	}
	f.MutateNextToken(func(a map[string]any) { delete(a, "id_token") })
	_, err = contactsExchange(t, f, api, u.Email, u.Email)
	code(t, err, google.CodeUnknown)

	// The scope set is exact, on exchange and refresh: none missing, none
	// added, and none swapped for another of the same count.
	for _, scope := range []string{
		"openid email https://www.googleapis.com/auth/contacts.readonly",
		"openid email https://www.googleapis.com/auth/contacts.readonly https://www.googleapis.com/auth/contacts",
		"openid email https://www.googleapis.com/auth/contacts.readonly " + google.ScopeMetadata,
		"openid " + google.ScopePubSub + " https://www.googleapis.com/auth/contacts.readonly https://www.googleapis.com/auth/contacts.other.readonly",
		"email https://www.googleapis.com/auth/contacts https://www.googleapis.com/auth/contacts.readonly https://www.googleapis.com/auth/contacts.other.readonly",
		"openid email https://www.googleapis.com/auth/contacts.readonly https://www.googleapis.com/auth/contacts.other.readonly https://www.googleapis.com/auth/contacts",
		"openid email https://www.googleapis.com/auth/contacts.readonly https://www.googleapis.com/auth/contacts.other.readonly " + google.ScopeMetadata,
	} {
		f.MutateNextToken(func(a map[string]any) { a["scope"] = scope })
		_, err := contactsExchange(t, f, api, u.Email, u.Email)
		code(t, err, google.CodeScope)
		f.MutateNextToken(func(a map[string]any) { a["scope"] = scope })
		_, err = api.Refresh(context.Background(), f.Credentials(), google.Contacts, tok.Refresh, u.Sub)
		code(t, err, google.CodeScope)
	}
}

func TestContactsRefresh(t *testing.T) {
	f, api, u, tok := contactsSetup(t)
	ctx := context.Background()
	r, err := api.Refresh(ctx, f.Credentials(), google.Contacts, tok.Refresh, u.Sub)
	if err != nil || r.Refresh != "" || r.Identity == nil || r.Identity.Sub != u.Sub {
		t.Fatal(r, err)
	}
	// Another sub, none, or an id_token that's there but empty: identity.
	for name, mut := range map[string]func(){
		"another sub": func() { f.MutateNextClaims(func(c map[string]any) { c["sub"] = "999" }) },
		"no sub":      func() { f.MutateNextClaims(func(c map[string]any) { delete(c, "sub") }) },
		"empty token": func() { f.MutateNextToken(func(a map[string]any) { a["id_token"] = "" }) },
		"canned":      func() { f.FailCode(google.OpRefresh, google.CodeIdentity, 1) },
	} {
		mut()
		_, err = api.Refresh(ctx, f.Credentials(), google.Contacts, tok.Refresh, u.Sub)
		if google.CodeOf(err) != google.CodeIdentity {
			t.Errorf("%s: %v", name, err)
		}
	}
	// No ID token: accepted, with no identity to report.
	f.MutateNextToken(func(a map[string]any) { delete(a, "id_token") })
	r, err = api.Refresh(ctx, f.Credentials(), google.Contacts, tok.Refresh, u.Sub)
	if err != nil || r.Identity != nil || r.Access == "" {
		t.Fatal(r, err)
	}
	// The stored sub with no email, or an unverified one: the sub decides,
	// and no email is reported.
	f.MutateNextClaims(func(c map[string]any) { delete(c, "email"); delete(c, "email_verified") })
	r, err = api.Refresh(ctx, f.Credentials(), google.Contacts, tok.Refresh, u.Sub)
	if err != nil || r.Identity == nil || r.Identity.Sub != u.Sub || r.Identity.Email != "" {
		t.Fatal(r, err)
	}
	f.MutateNextClaims(func(c map[string]any) { c["email_verified"] = false })
	if r, err = api.Refresh(ctx, f.Credentials(), google.Contacts, tok.Refresh, u.Sub); err != nil || r.Identity.Email != "" {
		t.Fatal(r, err)
	}
	// A refresh needs the stored sub to hold the answer to; nothing is sent
	// without one.
	n := len(f.Requests())
	for _, sub := range []string{"", "12 3"} {
		_, err = api.Refresh(ctx, f.Credentials(), google.Contacts, tok.Refresh, sub)
		code(t, err, google.CodeUnknown)
	}
	if len(f.Requests()) != n {
		t.Fatal("a refresh without a sub was sent")
	}
	f.Revoke(u.Email)
	_, err = api.Refresh(ctx, f.Credentials(), google.Contacts, tok.Refresh, u.Sub)
	code(t, err, google.CodeInvalidGrant)
}

// Each grant reaches only its own API.
func TestContactsTokenReachesOnlyPeople(t *testing.T) {
	f, api, _, tok := contactsSetup(t)
	ctx := context.Background()
	f.AddUser("j@example.com")
	_, mbox := consent(t, f, api, google.Mailbox, "j@example.com")
	_, err := api.Profile(ctx, tok.Access)
	code(t, err, google.CodeScope)
	_, err = api.Connections(ctx, mbox.Access, google.NewBudget())
	code(t, err, google.CodeScope)
	_, err = api.OtherContacts(ctx, mbox.Access, google.NewBudget())
	code(t, err, google.CodeScope)
	if _, err := api.Connections(ctx, tok.Access, google.NewBudget()); err != nil {
		t.Fatal(err)
	}
}

func TestConnections(t *testing.T) {
	f, api, u, tok := contactsSetup(t)
	ctx := context.Background()
	face := "https://lh3.googleusercontent.com/a/face1"
	saved := googletest.Contact("Ada Example", "Ada@Example.com")
	saved.Names = append(saved.Names, google.Name{Display: "Ada Profile", Meta: google.Meta{Source: google.SourceProfile}})
	saved.Emails = append(saved.Emails, google.Email{Value: "ada@work.example.com", Meta: google.Meta{Source: google.SourceProfile}})
	saved.Photos = []google.Photo{googletest.Placeholder(), {URL: face, Meta: google.Meta{Source: google.SourceProfile}}}
	noAddress := google.Person{Names: []google.Name{{Display: "Nobody"}}}
	many := googletest.Contact("Many Addresses", "m0@example.com")
	for i := 1; i < 15; i++ {
		many.Emails = append(many.Emails, google.Email{Value: fmt.Sprintf("m%d@example.com", i), Meta: google.Meta{Source: google.SourceContact}})
	}
	odd := googletest.Contact("Bad\nName", "odd@example.com")
	odd.Emails = append(odd.Emails, google.Email{Value: strings.Repeat("x", 400) + "@example.com"})
	f.SetConnections(u.Email, saved, noAddress, many, odd, googletest.Contact("Bea Example", "bea@example.com"))
	f.PeoplePage = 2

	budget := google.NewBudget()
	got, err := api.Connections(ctx, tok.Access, budget)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("%d people: %+v", len(got), got)
	}
	// Every person spends the budget, the one with no address too.
	if budget.Left() != google.MaxPeople-5 {
		t.Fatalf("budget left %d", budget.Left())
	}
	a := got[0]
	if !strings.HasPrefix(a.Resource, "people/c") || len(a.Names) != 2 || a.Names[0].Display != "Ada Example" ||
		!a.Names[0].Primary || a.Names[0].Source != google.SourceContact || a.Names[1].Source != google.SourceProfile || a.Names[1].Primary {
		t.Fatalf("names %+v", a)
	}
	if len(a.Emails) != 2 || a.Emails[0].Value != "Ada@Example.com" || a.Emails[1].Source != google.SourceProfile {
		t.Fatalf("emails %+v", a.Emails)
	}
	if len(a.Photos) != 2 || !a.Photos[0].Default || a.Photos[1].Default || a.Photos[1].URL != face || a.Photos[1].Source != google.SourceProfile {
		t.Fatalf("photos %+v", a.Photos)
	}
	if len(got[1].Emails) != google.MaxAddresses || got[1].Emails[9].Value != "m9@example.com" {
		t.Fatalf("addresses kept: %+v", got[1].Emails)
	}
	if len(got[2].Names) != 0 || len(got[2].Emails) != 1 {
		t.Fatalf("a control character or an overlong address kept: %+v", got[2])
	}
	// Three pages, each asking for both sources and exactly C3's fields.
	pages := 0
	for _, r := range f.Requests() {
		if r.Op != google.OpConnections {
			continue
		}
		pages++
		q, _ := url.ParseQuery(r.Query)
		if r.Host != google.PeopleHost || q.Get("personFields") != "names,emailAddresses,photos,metadata" ||
			strings.Join(q["sources"], " ") != "READ_SOURCE_TYPE_CONTACT READ_SOURCE_TYPE_PROFILE" || q.Get("pageSize") != "1000" ||
			(pages > 1) != (q.Get("pageToken") != "") || r.Header.Get("Authorization") != "Bearer "+tok.Access {
			t.Errorf("page %d: %s %s", pages, r.Host, r.Query)
		}
	}
	if pages != 3 {
		t.Fatalf("%d pages", pages)
	}

	// A failure on any page fails the whole list, with its code.
	f.FailCode(google.OpConnections, google.CodeAPIDisabled, 1)
	_, err = api.Connections(ctx, tok.Access, google.NewBudget())
	code(t, err, google.CodeAPIDisabled)
	f.Fail(google.OpConnections, googletest.Failure{Status: 200, Body: `{"connections":[],"nextPageToken":"page-2"}`})
	f.FailCode(google.OpConnections, google.CodeUnavailable, 1)
	_, err = api.Connections(ctx, tok.Access, google.NewBudget())
	code(t, err, google.CodeUnavailable)
	f.FailCode(google.OpConnections, google.CodeTooMany, 1)
	_, err = api.Connections(ctx, tok.Access, google.NewBudget())
	code(t, err, google.CodeTooMany)
	// A page token is the fake's own, as Google's are: one it never
	// issued is refused.
	f.Fail(google.OpConnections, googletest.Failure{Status: 200, Body: `{"connections":[],"nextPageToken":"page-2"}`})
	_, err = api.Connections(ctx, tok.Access, google.NewBudget())
	code(t, err, google.CodeUnknown)
}

func TestOtherContacts(t *testing.T) {
	f, api, u, tok := contactsSetup(t)
	ctx := context.Background()
	var others []google.Person
	for _, n := range []string{"cy", "di", "ed"} {
		p := googletest.Contact(n, n+"@example.com")
		p.Names[0].Source, p.Emails[0].Source = google.SourceOtherContact, google.SourceOtherContact
		others = append(others, p)
	}
	f.SetOtherContacts(u.Email, others...)
	f.SetConnections(u.Email, googletest.Contact("Ada Example", "ada@example.com"))
	f.PeoplePage = 1
	got, err := api.OtherContacts(ctx, tok.Access, google.NewBudget())
	if err != nil || len(got) != 3 || !strings.HasPrefix(got[0].Resource, "otherContacts/") ||
		got[0].Emails[0].Source != google.SourceOtherContact || got[2].Emails[0].Value != "ed@example.com" {
		t.Fatal(got, err)
	}
	// Three pages, each the same request but its token.
	pages := 0
	for _, r := range f.Requests() {
		if r.Op != google.OpOtherContacts {
			continue
		}
		pages++
		q, _ := url.ParseQuery(r.Query)
		if q.Get("readMask") != "names,emailAddresses,photos,metadata" || q.Get("personFields") != "" ||
			strings.Join(q["sources"], " ") != "READ_SOURCE_TYPE_CONTACT READ_SOURCE_TYPE_PROFILE" ||
			q.Get("pageSize") != "1000" || (pages > 1) != (q.Get("pageToken") != "") {
			t.Errorf("page %d: %s", pages, r.Query)
		}
	}
	if pages != 3 {
		t.Fatalf("%d pages", pages)
	}
	// A connection's resource name isn't an other contact's.
	f.Fail(google.OpOtherContacts, googletest.Failure{Status: 200, Body: `{"otherContacts":[{"resourceName":"people/c1"}]}`})
	_, err = api.OtherContacts(ctx, tok.Access, google.NewBudget())
	code(t, err, google.CodeUnknown)
	f.FailCode(google.OpOtherContacts, google.CodeTooMany, 1)
	_, err = api.OtherContacts(ctx, tok.Access, google.NewBudget())
	code(t, err, google.CodeTooMany)
}

// MaxPeople bounds a pass, both lists together, people with no address
// included: past it the list that crosses it fails, as too-many, whatever
// page it's on.
func TestPeopleTooMany(t *testing.T) {
	f, api, u, tok := contactsSetup(t)
	ctx := context.Background()
	people := make([]google.Person, google.MaxPeople+1)
	for i := range people {
		people[i] = googletest.Contact("P", fmt.Sprintf("p%d@example.com", i))
	}
	people[7].Emails = nil
	f.SetConnections(u.Email, people...)
	_, err := api.Connections(ctx, tok.Access, google.NewBudget())
	code(t, err, google.CodeTooMany)
	f.SetConnections(u.Email, people[:google.MaxPeople]...)
	got, err := api.Connections(ctx, tok.Access, google.NewBudget())
	if err != nil || len(got) != google.MaxPeople-1 {
		t.Fatal(len(got), err)
	}

	// Split across the two lists: one past the pass's bound fails the
	// second list; exactly the bound passes.
	f.SetConnections(u.Email, people[:google.MaxPeople-1]...)
	f.SetOtherContacts(u.Email, googletest.Contact("O", "o1@example.com"), googletest.Contact("O", "o2@example.com"))
	b := google.NewBudget()
	if _, err := api.Connections(ctx, tok.Access, b); err != nil || b.Left() != 1 {
		t.Fatal(b.Left(), err)
	}
	_, err = api.OtherContacts(ctx, tok.Access, b)
	code(t, err, google.CodeTooMany)
	f.SetOtherContacts(u.Email, googletest.Contact("O", "o1@example.com"))
	b = google.NewBudget()
	if _, err := api.Connections(ctx, tok.Access, b); err != nil {
		t.Fatal(err)
	}
	if got, err := api.OtherContacts(ctx, tok.Access, b); err != nil || len(got) != 1 || b.Left() != 0 {
		t.Fatal(got, b.Left(), err)
	}
	// No budget: nothing is sent.
	n := len(f.Requests())
	_, err = api.Connections(ctx, tok.Access, nil)
	code(t, err, google.CodeUnknown)
	if len(f.Requests()) != n {
		t.Fatal("a list without a budget was sent")
	}
}

// A list's pages are bounded by what MaxPeople takes in full pages, with
// a little slack: one that runs longer is out of shape.
func TestPeopleMaxPages(t *testing.T) {
	f, api, u, tok := contactsSetup(t)
	people := make([]google.Person, google.MaxPages+1)
	for i := range people {
		people[i] = googletest.Contact("P", fmt.Sprintf("p%d@example.com", i))
	}
	f.PeoplePage = 1
	f.SetConnections(u.Email, people[:google.MaxPages]...)
	if got, err := api.Connections(context.Background(), tok.Access, google.NewBudget()); err != nil || len(got) != google.MaxPages {
		t.Fatal(len(got), err)
	}
	f.SetConnections(u.Email, people...)
	_, err := api.Connections(context.Background(), tok.Access, google.NewBudget())
	code(t, err, google.CodeUnknown)
	if google.MaxPages >= 100 {
		t.Fatalf("MaxPages %d isn't MaxPeople's pages and a little slack", google.MaxPages)
	}
}

func TestPeoplePageShape(t *testing.T) {
	f, api, u, tok := contactsSetup(t)
	ctx := context.Background()
	f.SetConnections(u.Email, googletest.Contact("Ada Example", "ada@example.com"))
	// A page over MaxBody but under MaxPage is read; an unknown source is
	// SourceUnknown, never Google's word.
	big := `{"connections":[{"resourceName":"people/c1","emailAddresses":[{"value":"a@example.com","metadata":{"source":{"type":"SOMETHING_NEW"}}}],` +
		`"pad":"` + strings.Repeat("x", google.MaxBody) + `"}]}`
	f.Fail(google.OpConnections, googletest.Failure{Status: 200, Body: big})
	got, err := api.Connections(ctx, tok.Access, google.NewBudget())
	if err != nil || len(got) != 1 || got[0].Emails[0].Source != google.SourceUnknown {
		t.Fatal(got, err)
	}
	for name, body := range map[string]string{
		"over MaxPage":     `{"connections":[],"pad":"` + strings.Repeat("x", google.MaxPage) + `"}`,
		"duplicate key":    `{"connections":[{"resourceName":"people/c1","resourceName":"people/c2"}]}`,
		"no resource":      `{"connections":[{"emailAddresses":[{"value":"a@example.com"}]}]}`,
		"bad resource":     `{"connections":[{"resourceName":"people/../x"}]}`,
		"primary string":   `{"connections":[{"resourceName":"people/c1","names":[{"displayName":"A","metadata":{"primary":"true"}}]}]}`,
		"default string":   `{"connections":[{"resourceName":"people/c1","photos":[{"url":"https://lh3.googleusercontent.com/a","default":"false"}]}]}`,
		"not an array":     `{"connections":{}}`,
		"trailing data":    `{"connections":[]}{}`,
		"token not text":   `{"connections":[],"nextPageToken":5}`,
		"token with space": `{"connections":[],"nextPageToken":"a b"}`,
	} {
		f.ClearFailures()
		f.Fail(google.OpConnections, googletest.Failure{Status: 200, Body: body})
		n := len(f.Requests())
		_, err := api.Connections(ctx, tok.Access, google.NewBudget())
		if google.CodeOf(err) != google.CodeUnknown {
			t.Errorf("%s: %v", name, err)
		}
		// Refused as read, before any next page is asked for.
		if got := len(f.Requests()) - n; got != 1 {
			t.Errorf("%s: %d requests", name, got)
		}
	}
	// A token already followed, straight away or after another, would
	// never end: the list stops at it.
	for name, tokens := range map[string][]string{"same token": {"t-a", "t-a"}, "a cycle": {"t-a", "t-b", "t-a"}} {
		f.ClearFailures()
		for _, tk := range tokens {
			f.Fail(google.OpConnections, googletest.Failure{Status: 200, Body: `{"connections":[],"nextPageToken":"` + tk + `"}`})
		}
		f.Fail(google.OpConnections, googletest.Failure{Status: 200, Body: `{"connections":[]}`})
		n := len(f.Requests())
		_, err := api.Connections(ctx, tok.Access, google.NewBudget())
		if google.CodeOf(err) != google.CodeUnknown || len(f.Requests())-n != len(tokens) {
			t.Errorf("%s: %v after %d requests", name, err, len(f.Requests())-n)
		}
	}
	f.ClearFailures()
}

func TestPhoto(t *testing.T) {
	f := googletest.New(t)
	api := f.API()
	ctx := context.Background()
	host := google.PhotoHosts()[0]

	check := func(raw string, w, h int, clear bool) {
		t.Helper()
		b, err := api.Photo(ctx, raw)
		if err != nil {
			t.Fatal(err)
		}
		img, err := jpeg.Decode(bytes.NewReader(b))
		if err != nil || img.Bounds().Dx() != w || img.Bounds().Dy() != h {
			t.Fatalf("not the re-encoded %dx%d JPEG: %v", w, h, err)
		}
		// PNG transparency is drawn over white, not JPEG's black.
		if r, g, bl, _ := img.At(w-1, h-1).RGBA(); clear && (r < 0xf000 || g < 0xf000 || bl < 0xf000) {
			t.Fatalf("transparent corner is %x %x %x", r, g, bl)
		}
	}
	check(f.SetPhoto(host, "/a/jpeg", googletest.JPEGPhoto(128, 96)), 128, 96, false)
	check(f.SetPhoto(host, "/a/png", googletest.PNGPhoto(64, 64)), 64, 64, true)
	check(f.SetPhoto(host, "/a/edge", googletest.JPEGPhoto(google.MaxPhotoSide, google.MaxPhotoSide)), google.MaxPhotoSide, google.MaxPhotoSide, false)
	// sz is set, replacing any the URL had; the path is kept; no token rides.
	check(f.SetPhoto(host, "/a/sized=s96-c", googletest.PNGPhoto(32, 32))+"?sz=50", 32, 32, true)
	for _, r := range f.Requests() {
		q, _ := url.ParseQuery(r.Query)
		if r.Op != google.OpPhoto || q.Get("sz") != "128" || len(q["sz"]) != 1 || r.Header.Get("Authorization") != "" ||
			r.Header.Get("Cookie") != "" {
			t.Errorf("%s %s %s %v", r.Op, r.Path, r.Query, r.Header)
		}
	}
	if r := f.Requests()[3]; r.Path != "/a/sized=s96-c" || r.Host != host {
		t.Fatalf("path %s on %s", r.Path, r.Host)
	}

	// What the file carried besides pixels doesn't survive the re-encode.
	const secret = "pneu-test-metadata-not-pixels"
	tagged := googletest.JPEGPhoto(32, 32)
	seg := func(marker byte, data string) []byte {
		n := len(data) + 2
		return append([]byte{0xff, marker, byte(n >> 8), byte(n)}, data...)
	}
	body := append([]byte{0xff, 0xd8}, seg(0xe1, "Exif\x00\x00"+secret)...)
	body = append(body, seg(0xfe, secret)...)
	tagged.Body = append(body, tagged.Body[2:]...)
	b, err := api.Photo(ctx, f.SetPhoto(host, "/a/tagged", tagged))
	if err != nil || bytes.Contains(b, []byte(secret)) || bytes.Contains(b, []byte("Exif")) {
		t.Fatalf("metadata kept: %v", err)
	}
	if !bytes.Contains(tagged.Body, []byte(secret)) {
		t.Fatal("the fixture carries no metadata")
	}

	// A photo is read up to MaxPhoto, past the 64 KiB other answers get.
	noisy := noise(320, 320)
	if len(noisy.Body) <= google.MaxBody || len(noisy.Body) > google.MaxPhoto {
		t.Fatalf("fixture is %d bytes", len(noisy.Body))
	}
	check(f.SetPhoto(host, "/a/noisy", noisy), 320, 320, false)

	jpg := googletest.JPEGPhoto(16, 16)
	pngA := googletest.PNGPhoto(16, 16)
	for name, c := range map[string]struct {
		a    googletest.PhotoAnswer
		want google.Code
	}{
		"oversize":    {googletest.PhotoAnswer{Type: "image/jpeg", Body: append(jpg.Body, make([]byte, google.MaxPhoto)...)}, google.CodeUnknown},
		"wide":        {googletest.JPEGPhoto(google.MaxPhotoSide+1, 8), google.CodeUnknown},
		"tall":        {googletest.PNGPhoto(8, google.MaxPhotoSide+1), google.CodeUnknown},
		"gif":         {googletest.PhotoAnswer{Type: "image/gif", Body: []byte("GIF89a")}, google.CodeUnknown},
		"html":        {googletest.PhotoAnswer{Type: "text/html", Body: jpg.Body}, google.CodeUnknown},
		"no type":     {googletest.PhotoAnswer{Body: jpg.Body}, google.CodeUnknown},
		"svg":         {googletest.PhotoAnswer{Type: "image/svg+xml", Body: []byte("<svg/>")}, google.CodeUnknown},
		"png as jpeg": {googletest.PhotoAnswer{Type: "image/jpeg", Body: pngA.Body}, google.CodeUnknown},
		"undecodable": {googletest.PhotoAnswer{Type: "image/png", Body: []byte("\x89PNG\r\n\x1a\nnot really")}, google.CodeUnknown},
		"truncated":   {googletest.PhotoAnswer{Type: "image/jpeg", Body: jpg.Body[:len(jpg.Body)/2]}, google.CodeUnknown},
		// To a photo the fake serves, so following it would show.
		"redirect":  {googletest.PhotoAnswer{Status: http.StatusFound, Location: "/" + host + "/a/jpeg"}, google.CodeUnknown},
		"not found": {googletest.PhotoAnswer{Status: http.StatusNotFound}, google.CodeGone},
		"gone":      {googletest.PhotoAnswer{Status: http.StatusGone}, google.CodeGone},
		// Gone whatever the body does: no failed answer's body is read.
		"not found, oversize": {googletest.PhotoAnswer{Status: http.StatusNotFound, Body: make([]byte, google.MaxPhoto+1)}, google.CodeGone},
		"gone, cut":           {googletest.PhotoAnswer{Status: http.StatusGone, Body: []byte("Google's words"), Cut: true}, google.CodeGone},
		"forbidden, cut":      {googletest.PhotoAnswer{Status: http.StatusForbidden, Body: []byte("Google's words"), Cut: true}, google.CodePermission},
		"server failure":      {googletest.PhotoAnswer{Status: http.StatusServiceUnavailable, Body: []byte("Google's words")}, google.CodeUnavailable},
		"forbidden":           {googletest.PhotoAnswer{Status: http.StatusForbidden, Body: []byte("Google's words")}, google.CodePermission},
	} {
		raw := f.SetPhoto(host, "/case/"+strings.ReplaceAll(name, " ", "-"), c.a)
		n := len(f.Requests())
		_, err := api.Photo(ctx, raw)
		if google.CodeOf(err) != c.want || (err != nil && strings.Contains(err.Error(), "Google")) {
			t.Errorf("%s: %v", name, err)
		}
		if len(f.Requests()) != n+1 {
			t.Errorf("%s: %d requests, want 1 (a redirect is never followed)", name, len(f.Requests())-n)
		}
	}
	// Transport failures, as any call's. (Every try is dropped: Go's
	// transport retries a GET once on a reused connection.)
	f.Fail(google.OpPhoto, googletest.Failure{Drop: true, Times: -1})
	_, err = api.Photo(ctx, "https://"+host+"/a/jpeg")
	code(t, err, google.CodeNetwork)
	f.ClearFailures()
	// The canned answer for gone is one.
	f.FailCode(google.OpPhoto, google.CodeGone, 1)
	_, err = api.Photo(ctx, "https://"+host+"/a/jpeg")
	code(t, err, google.CodeGone)
	// A 200 whose body is cut short is no photo.
	cut := googletest.JPEGPhoto(16, 16)
	cut.Cut = true
	_, err = api.Photo(ctx, f.SetPhoto(host, "/a/cut", cut))
	code(t, err, google.CodeNetwork)
}

// noise is a w×h JPEG of random pixels: as large as a JPEG of that size
// gets.
func noise(w, h int) googletest.PhotoAnswer {
	r := rand.New(rand.NewPCG(1, 2))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = uint8(r.Uint32())
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 0xff
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, &jpeg.Options{Quality: 90})
	return googletest.PhotoAnswer{Type: "image/jpeg", Body: b.Bytes()}
}

// A URL off the list is never fetched, and PhotoLabel names a host only
// from a closed set.
func TestPhotoHosts(t *testing.T) {
	f := googletest.New(t)
	api := f.API()
	if hosts := google.PhotoHosts(); len(hosts) != 1 || hosts[0] != "lh3.googleusercontent.com" {
		t.Fatal(hosts)
	}
	for _, raw := range []string{
		"https://lh4.googleusercontent.com/a/x",
		"https://lh5.googleusercontent.com/a/x",
		"https://lh6.googleusercontent.com/a/x",
		"https://lh7.googleusercontent.com/a/x",
		"https://evil.example.com/a/x",
		"https://lh3.googleusercontent.com.evil.example.com/a/x",
		"http://lh3.googleusercontent.com/a/x",
		"https://lh3.googleusercontent.com:8443/a/x",
		"https://user@lh3.googleusercontent.com/a/x",
		"//lh3.googleusercontent.com/a/x",
		"https://lh3.googleusercontent.com/a x",
		"https:lh3.googleusercontent.com",
		"",
	} {
		_, err := api.Photo(context.Background(), raw)
		code(t, err, google.CodeHost)
	}
	if len(f.Requests()) != 0 {
		t.Fatal("a URL off the list was fetched")
	}
	for raw, want := range map[string]string{
		"https://lh3.googleusercontent.com/a/x?sz=1":             "lh3.googleusercontent.com",
		"https://LH3.GoogleUserContent.com/a/x":                  "lh3.googleusercontent.com",
		"https://lh5.googleusercontent.com/a/x":                  "lh5.googleusercontent.com",
		"https://LH42.googleusercontent.com/a/x":                 "lh42.googleusercontent.com",
		"https://lh07.googleusercontent.com/a/x":                 "lh07.googleusercontent.com",
		"https://lh123.googleusercontent.com/a/x":                google.PhotoOther,
		"https://lh.googleusercontent.com/a/x":                   google.PhotoOther,
		"https://lh5.googleusercontent.com.evil.example.com/a/x": google.PhotoOther,
		"https://xlh5.googleusercontent.com/a/x":                 google.PhotoOther,
		"https://lh5.googleusercontent.com:8443/a/x":             google.PhotoOther,
		"http://lh3.googleusercontent.com/a/x":                   google.PhotoOther,
		"https://evil.example.com/lh3.googleusercontent.com":     google.PhotoOther,
		"https://lh٣.googleusercontent.com/a/x":                  google.PhotoOther,
		"":                                                       google.PhotoOther,
	} {
		if got := google.PhotoLabel(raw); got != want {
			t.Errorf("PhotoLabel(%q) = %q, want %q", raw, got, want)
		}
	}
}
