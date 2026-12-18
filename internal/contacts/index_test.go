package contacts

import (
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/google"
)

func meta(src google.Source, primary bool) google.Meta {
	return google.Meta{Primary: primary, Source: src}
}

func photo(url string, src google.Source) google.Photo {
	return google.Photo{URL: url, Meta: meta(src, true)}
}

// C3's step 2: addresses lowercased and held to one mailbox, saved only
// from a connection's CONTACT source, Google's placeholder never taken,
// and the fixed order among candidates.
func TestBuildEntries(t *testing.T) {
	contact, profile := google.SourceContact, google.SourceProfile
	conns := []google.Person{
		{Resource: "people/c2", Names: []google.Name{{Display: "Ada Profile", Meta: meta(profile, false)}, {Display: "Ada Saved", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "Ada@Example.com", Meta: meta(contact, true)}, {Value: "Ada <ada@example.com>"}, {Value: "not an address"}, {Value: "ada.work@example.com", Meta: meta(profile, false)}},
			Photos: []google.Photo{{URL: "https://lh3.googleusercontent.com/placeholder", Default: true, Meta: meta(profile, true)}}},
		// A profile-only address on a connection isn't saved.
		{Resource: "people/c3", Names: []google.Name{{Display: "Ben", Meta: meta(profile, true)}},
			Emails: []google.Email{{Value: "ben@example.com", Meta: meta(profile, true)}},
			Photos: []google.Photo{photo("https://lh3.googleusercontent.com/ben", profile)}},
		// Two saved contacts on one address: the primary field wins.
		{Resource: "people/c4", Names: []google.Name{{Display: "Cy Secondary", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "cy@example.com", Meta: meta(contact, false)}}},
		{Resource: "people/c5", Names: []google.Name{{Display: "Cy Primary", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "cy@example.com", Meta: meta(contact, true)}}},
		// Two saved, both primary: a CONTACT photo over a PROFILE one.
		{Resource: "people/c6", Names: []google.Name{{Display: "Di Profile", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "di@example.com", Meta: meta(contact, true)}},
			Photos: []google.Photo{photo("https://lh3.googleusercontent.com/di-profile", profile)}},
		{Resource: "people/c7", Names: []google.Name{{Display: "Di Contact", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "di@example.com", Meta: meta(contact, true)}},
			Photos: []google.Photo{photo("https://lh3.googleusercontent.com/di-profile2", profile), photo("https://lh3.googleusercontent.com/di-contact", contact)}},
		// All else equal: the smaller resource name.
		{Resource: "people/c9", Names: []google.Name{{Display: "Ed Nine", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "ed@example.com", Meta: meta(contact, true)}}},
		{Resource: "people/c8", Names: []google.Name{{Display: "Ed Eight", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "ed@example.com", Meta: meta(contact, true)}}},
		// A saved contact with no photo: the name is its, the photo the
		// best candidate's that has one.
		{Resource: "people/c10", Names: []google.Name{{Display: "Flo Saved", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "flo@example.com", Meta: meta(contact, true)}}},
	}
	others := []google.Person{
		{Resource: "otherContacts/c1", Names: []google.Name{{Display: "Ada Other", Meta: meta(google.SourceOtherContact, true)}},
			Emails: []google.Email{{Value: "ada@example.com", Meta: meta(google.SourceOtherContact, true)}},
			Photos: []google.Photo{photo("https://lh3.googleusercontent.com/ada-other", profile)}},
		{Resource: "otherContacts/c2", Names: []google.Name{{Display: "Flo Other", Meta: meta(google.SourceOtherContact, true)}},
			Emails: []google.Email{{Value: "FLO@example.com", Meta: meta(google.SourceOtherContact, true)}},
			Photos: []google.Photo{photo("https://lh3.googleusercontent.com/flo", profile)}},
		{Resource: "otherContacts/c3", Emails: []google.Email{{Value: "gil@example.com"}}},
	}
	got := buildEntries(conns, others)
	want := map[string]Entry{
		"ada@example.com":      {Name: "Ada Saved", Saved: true, Photo: "https://lh3.googleusercontent.com/ada-other"},
		"ada.work@example.com": {Name: "Ada Saved"},
		"ben@example.com":      {Name: "Ben", Photo: "https://lh3.googleusercontent.com/ben"},
		"cy@example.com":       {Name: "Cy Primary", Saved: true},
		"di@example.com":       {Name: "Di Contact", Saved: true, Photo: "https://lh3.googleusercontent.com/di-contact"},
		"ed@example.com":       {Name: "Ed Eight", Saved: true},
		"flo@example.com":      {Name: "Flo Saved", Saved: true, Photo: "https://lh3.googleusercontent.com/flo"},
		"gil@example.com":      {},
	}
	if len(got) != len(want) {
		t.Errorf("got %d entries, want %d: %v", len(got), len(want), got)
	}
	for a, w := range want {
		if got[a] != w {
			t.Errorf("%s: got %+v, want %+v", a, got[a], w)
		}
	}
}

// index.json round-trips, and anything a pass wouldn't write is refused.
func TestIndexFile(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	h := strings.Repeat("ab", 32)
	idx := newIndex("me@example.com", "1000000000000000000001", map[string]Entry{
		"a@example.com": {Name: "A", Saved: true, Photo: "https://lh3.googleusercontent.com/a"},
		"b@example.com": {Photo: "https://lh3.googleusercontent.com/b"},
	}, map[string]photoRec{
		"https://lh3.googleusercontent.com/a":     {File: h, Fetched: at},
		"https://lh3.googleusercontent.com/b":     {Fetched: at},
		"https://lh3.googleusercontent.com/stale": {File: h, Fetched: at}, // named by no entry: dropped
	})
	b, err := idx.encode()
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseIndex(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Photos) != 2 || back.Photos["https://lh3.googleusercontent.com/a"].File != h || !back.files[h] ||
		back.Entries["a@example.com"] != idx.Entries["a@example.com"] || back.Sub != idx.Sub {
		t.Fatalf("%+v", back)
	}
	again, _ := back.encode()
	if string(again) != string(b) {
		t.Fatal("not stable")
	}
	for _, bad := range []string{
		strings.Replace(string(b), `"a@example.com"`, `"A@example.com"`, 1),
		strings.Replace(string(b), `"version":1`, `"version":2`, 1),
		strings.Replace(string(b), `"sub":`, `"extra":1,"sub":`, 1),
		strings.Replace(string(b), h, "../../etc", 1),
		strings.Replace(string(b), `"name":"A"`, `"name":"A\u0007"`, 1),
		string(b) + "{}",
	} {
		if _, err := parseIndex([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// An address is any value net/mail parses as exactly one mailbox, keyed
// by its parsed address lowercased: a display name and quoting are
// fine, a list isn't; and such a key round-trips through index.json.
func TestAddresses(t *testing.T) {
	contact := google.SourceContact
	conns := []google.Person{
		{Resource: "people/c1", Names: []google.Name{{Display: "Hal", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "Hal Example <HAL@Example.com>", Meta: meta(contact, true)}}},
		{Resource: "people/c2", Names: []google.Name{{Display: "Ivy", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: `"ivy two"@example.com`, Meta: meta(contact, true)}}},
		{Resource: "people/c3", Names: []google.Name{{Display: "Jo", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "jo@example.com, kim@example.com", Meta: meta(contact, true)}, {Value: "not an address"}}},
	}
	got := buildEntries(conns, nil)
	want := map[string]Entry{
		"hal@example.com":     {Name: "Hal", Saved: true},
		"ivy two@example.com": {Name: "Ivy", Saved: true},
	}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for a, w := range want {
		if got[a] != w {
			t.Errorf("%s: got %+v, want %+v", a, got[a], w)
		}
	}
	b, err := newIndex("me@example.com", "1000000000000000000001", got, nil).encode()
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseIndex(b)
	if err != nil || back.Entries["ivy two@example.com"] != want["ivy two@example.com"] {
		t.Fatalf("%v %+v", err, back)
	}
	for _, bad := range []string{"Hal <hal@example.com>", "", "HAL@example.com"} {
		if validKey(bad) {
			t.Errorf("key %q accepted", bad)
		}
	}
}

// C3's order, literally: a saved contact over everything else (a
// connection naming the address only from a profile is no better than an
// other contact), then a primary field, then a CONTACT source's photo,
// then the smaller resource name. Within one person, a primary photo over
// a CONTACT source's.
func TestPrecedence(t *testing.T) {
	contact, profile, other := google.SourceContact, google.SourceProfile, google.SourceOtherContact
	conns := []google.Person{
		// Profile-only on a connection, not primary: loses to a primary
		// other contact.
		{Resource: "people/c1", Names: []google.Name{{Display: "Kay Profile", Meta: meta(profile, true)}},
			Emails: []google.Email{{Value: "kay@example.com", Meta: meta(profile, false)}},
			Photos: []google.Photo{photo("https://lh3.googleusercontent.com/kay-profile", profile)}},
		// One person, a secondary CONTACT photo and a primary PROFILE one.
		{Resource: "people/c2", Names: []google.Name{{Display: "Lu", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "lu@example.com", Meta: meta(contact, true)}},
			Photos: []google.Photo{
				{URL: "https://lh3.googleusercontent.com/lu-contact", Meta: meta(contact, false)},
				{URL: "https://lh3.googleusercontent.com/lu-profile", Meta: meta(profile, true)}}},
		// Two saved: the primary field's PROFILE photo over a secondary
		// field's CONTACT photo.
		{Resource: "people/c3", Names: []google.Name{{Display: "Mo Secondary", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "mo@example.com", Meta: meta(contact, false)}},
			Photos: []google.Photo{photo("https://lh3.googleusercontent.com/mo-contact", contact)}},
		{Resource: "people/c4", Names: []google.Name{{Display: "Mo Primary", Meta: meta(contact, true)}},
			Emails: []google.Email{{Value: "mo@example.com", Meta: meta(contact, true)}},
			Photos: []google.Photo{photo("https://lh3.googleusercontent.com/mo-profile", profile)}},
	}
	others := []google.Person{
		{Resource: "otherContacts/c9", Names: []google.Name{{Display: "Kay Other", Meta: meta(other, true)}},
			Emails: []google.Email{{Value: "kay@example.com", Meta: meta(other, true)}},
			Photos: []google.Photo{photo("https://lh3.googleusercontent.com/kay-other", profile)}},
	}
	got := buildEntries(conns, others)
	want := map[string]Entry{
		"kay@example.com": {Name: "Kay Other", Photo: "https://lh3.googleusercontent.com/kay-other"},
		"lu@example.com":  {Name: "Lu", Saved: true, Photo: "https://lh3.googleusercontent.com/lu-profile"},
		"mo@example.com":  {Name: "Mo Primary", Saved: true, Photo: "https://lh3.googleusercontent.com/mo-profile"},
	}
	for a, w := range want {
		if got[a] != w {
			t.Errorf("%s: got %+v, want %+v", a, got[a], w)
		}
	}
}

// The encoder's cap counts the newline the reader counts; the reader
// refuses a key twice at any depth, and anything after the object.
func TestIndexStrict(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	idx := newIndex("me@example.com", "1000000000000000000001", map[string]Entry{
		"a@example.com": {Name: "A", Saved: true, Photo: "https://lh3.googleusercontent.com/a"},
	}, map[string]photoRec{"https://lh3.googleusercontent.com/a": {File: strings.Repeat("ab", 32), Fetched: at, Tried: at}})
	b, err := idx.encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := idx.encodeMax(len(b)); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.encodeMax(len(b) - 1); err == nil {
		t.Fatal("an index one byte over the cap, its newline the byte, encoded")
	}
	for _, bad := range []string{
		strings.Replace(string(b), `"sub":`, `"sub":"1000000000000000000002","sub":`, 1),
		strings.Replace(string(b), `"name":"A"`, `"name":"B","name":"A"`, 1),
		strings.Replace(string(b), `"url":`, `"url":"https://lh3.googleusercontent.com/z","url":`, 1),
		strings.TrimSpace(string(b)) + "}",
		strings.TrimSpace(string(b)) + "]",
		strings.TrimSpace(string(b)) + " 1",
	} {
		if _, err := parseIndex([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// A photo record from before tried was written loads, never tried; any
// other key missing is still refused.
func TestIndexWithoutTried(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	h := strings.Repeat("ab", 32)
	idx := newIndex("me@example.com", "1000000000000000000001", map[string]Entry{
		"a@example.com": {Name: "A", Saved: true, Photo: "https://lh3.googleusercontent.com/a"},
	}, map[string]photoRec{"https://lh3.googleusercontent.com/a": {File: h, Fetched: at, Tried: at}})
	b, err := idx.encode()
	if err != nil {
		t.Fatal(err)
	}
	tried := `,"tried":"` + formatTime(at) + `"`
	if !strings.Contains(string(b), tried) {
		t.Fatalf("%s", b)
	}
	old := strings.Replace(string(b), tried, "", 1)
	back, err := parseIndex([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	if r := back.Photos["https://lh3.googleusercontent.com/a"]; r.File != h || !r.Fetched.Equal(at) || !r.Tried.IsZero() {
		t.Fatalf("%+v", r)
	}
	noFile := strings.Replace(string(b), `"file":"`+h+`",`, "", 1)
	if noFile == string(b) {
		t.Fatal("no file to remove")
	}
	if _, err := parseIndex([]byte(noFile)); err == nil {
		t.Fatal("a record with no file key accepted")
	}
}
