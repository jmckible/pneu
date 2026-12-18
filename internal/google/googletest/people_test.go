package googletest

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/google"
)

// The fake pages as strictly as Google: its own tokens, for the list and
// user they were issued for, with every other parameter the first page's;
// only the sources the list knows; a sync token only when asked for.
func TestPeoplePagingContract(t *testing.T) {
	f := New(t)
	u := f.AddUser("c@example.com")
	f.AddUser("d@example.com")
	f.mu.Lock()
	for tok, email := range map[string]string{"tok-c": "c@example.com", "tok-d": "d@example.com"} {
		f.access[tok] = &accessTok{g: &grant{user: f.users[email], kind: google.Contacts}, expiry: f.Clock.Now().Add(time.Hour)}
	}
	f.mu.Unlock()
	f.SetConnections(u.Email, Contact("A", "a@example.com"), Contact("B", "b@example.com"), Contact("C", "c2@example.com"))
	f.SetOtherContacts(u.Email, Contact("O", "o@example.com"), Contact("P", "p@example.com"))
	f.PeoplePage = 1

	get := func(path, tok string, q url.Values) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, f.srv.URL+"/"+google.PeopleHost+path+"?"+q.Encode(), nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	first := func() url.Values {
		return url.Values{"personFields": {"names,emailAddresses,photos,metadata"},
			"sources": {"READ_SOURCE_TYPE_CONTACT", "READ_SOURCE_TYPE_PROFILE"}, "pageSize": {"1000"}}
	}
	const conns, others = "/v1/people/me/connections", "/v1/otherContacts"

	st, m := get(conns, "tok-c", first())
	next, _ := m["nextPageToken"].(string)
	if st != 200 || next == "" || m["nextSyncToken"] != nil {
		t.Fatal(st, m)
	}
	with := func(k string, v ...string) url.Values {
		q := first()
		q.Set("pageToken", next)
		if v == nil {
			q.Del(k)
		} else {
			q[k] = v
		}
		return q
	}
	if st, _ := get(conns, "tok-c", with("pageToken", next)); st != 200 {
		t.Fatal("the issued token refused:", st)
	}
	for name, c := range map[string]struct {
		path, tok string
		q         url.Values
	}{
		"invented token": {conns, "tok-c", with("pageToken", "page-1")},
		"another user":   {conns, "tok-d", with("pageToken", next)},
		"another list": {others, "tok-c", func() url.Values {
			q := with("readMask", "names,emailAddresses,photos,metadata")
			q.Del("personFields")
			return q
		}()},
		"pageSize changed": {conns, "tok-c", with("pageSize", "500")},
		"sources changed":  {conns, "tok-c", with("sources", "READ_SOURCE_TYPE_CONTACT")},
		"fields changed":   {conns, "tok-c", with("personFields", "names,emailAddresses,photos,metadata,phoneNumbers")},
		"sync asked later": {conns, "tok-c", with("requestSyncToken", "true")},
		"unknown source": {conns, "tok-c", func() url.Values {
			q := first()
			q["sources"] = []string{"READ_SOURCE_TYPE_CONTACT", "READ_SOURCE_TYPE_EVERYTHING"}
			return q
		}()},
		"source twice": {conns, "tok-c", func() url.Values {
			q := first()
			q["sources"] = []string{"READ_SOURCE_TYPE_CONTACT", "READ_SOURCE_TYPE_CONTACT"}
			return q
		}()},
		"other's sources":   {others, "tok-c", url.Values{"readMask": {"names,emailAddresses,photos,metadata"}, "sources": {"READ_SOURCE_TYPE_CONTACT", "READ_SOURCE_TYPE_DOMAIN_CONTACT"}, "pageSize": {"1000"}}},
		"unknown parameter": {conns, "tok-c", func() url.Values { q := first(); q.Set("pageSizeX", "1"); return q }()},
	} {
		if st, _ := get(c.path, c.tok, c.q); st != 400 {
			t.Errorf("%s: %d", name, st)
		}
	}

	// A sync token only when asked for, and only on the last page.
	q := url.Values{"readMask": {"names,emailAddresses,photos,metadata"}, "sources": {"READ_SOURCE_TYPE_CONTACT"},
		"pageSize": {"1000"}, "requestSyncToken": {"true"}}
	st, m = get(others, "tok-c", q)
	if st != 200 || m["nextSyncToken"] != nil || m["nextPageToken"] == nil {
		t.Fatal(st, m)
	}
	q.Set("pageToken", m["nextPageToken"].(string))
	if st, m = get(others, "tok-c", q); st != 200 || m["nextSyncToken"] == nil || m["nextPageToken"] != nil {
		t.Fatal(st, m)
	}
}

// READ_SOURCE_TYPE_PROFILE reads every profile source: without it, a
// field from ACCOUNT or DOMAIN_PROFILE is gone as PROFILE's is.
func TestProfileSources(t *testing.T) {
	p := google.Person{Resource: "people/c1"}
	for _, s := range []google.Source{google.SourceProfile, google.SourceAccount, google.SourceDomainProfile, google.SourceContact} {
		p.Emails = append(p.Emails, google.Email{Value: string(s) + "@example.com", Meta: google.Meta{Source: s}})
	}
	if got := encodePerson(p, true)["emailAddresses"].([]any); len(got) != 4 {
		t.Fatal(got)
	}
	got := encodePerson(p, false)["emailAddresses"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["value"] != "CONTACT@example.com" {
		t.Fatal(got)
	}
}
