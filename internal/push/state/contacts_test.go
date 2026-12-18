package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testClient = "123456789-abc.apps.googleusercontent.com"

func commitContacts(t *testing.T, s Store, client string, modify func(*Contacts) error) ContactsSnapshot {
	t.Helper()
	l, err := s.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Unlock()
	snap, err := l.UpdateContacts(client, modify)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func personal(c *Contacts) error {
	c.Accounts["personal"] = Contact{State: On, Address: "j@example.com", Sub: "1234567890", Refresh: "1//p", Granted: granted}
	return nil
}

// A missing file is no accounts; the write is state.json's: generation+1,
// the hash over the bytes, 0600 in the 0700 directory, nothing secret
// printed, a refused modify or result writing nothing.
func TestContactsRoundTrip(t *testing.T) {
	s := store(t)
	none, err := s.LoadContacts()
	if err != nil || none.Generation != 0 || len(none.Accounts) != 0 {
		t.Fatalf("no dir: %+v %v", none, err)
	}
	commit(t, s, initFile)
	if none, err := s.LoadContacts(); err != nil || none.Generation != 0 || none.Accounts == nil {
		t.Fatalf("no file: %+v %v", none, err)
	}
	first := commitContacts(t, s, testClient, personal)
	got, err := s.LoadContacts()
	if err != nil || got.Generation != 1 || got.Hash != first.Hash || got.Client != testClient {
		t.Fatalf("%+v %v", got, err)
	}
	if a := got.Accounts["personal"]; a.State != On || a.Sub != "1234567890" || a.Refresh != "1//p" || !a.Granted.Equal(granted) {
		t.Fatalf("%+v", a)
	}
	b, _ := os.ReadFile(filepath.Join(s.Dir, ContactsFile))
	if Hash(b) != got.Hash {
		t.Fatal("hash isn't over the file's bytes")
	}
	if fi, _ := os.Stat(filepath.Join(s.Dir, ContactsFile)); fi.Mode().Perm() != 0o600 {
		t.Fatal("mode", fi.Mode())
	}
	second := commitContacts(t, s, testClient, func(c *Contacts) error { delete(c.Accounts, "personal"); return nil })
	if second.Generation != 2 || len(second.Accounts) != 0 {
		t.Fatalf("%+v", second)
	}
	// The state file is untouched by contacts' writes.
	if st, _ := s.Load(); st.Generation != 1 {
		t.Fatalf("state.json moved to %d", st.Generation)
	}

	l, _ := s.Lock(context.Background())
	if _, err := l.UpdateContacts(testClient, func(c *Contacts) error { personal(c); return errors.New("no") }); err == nil {
		t.Fatal("modify error ignored")
	}
	for name, bad := range map[string]Contact{
		"off-pending": {State: OffPending, Address: "j@example.com", Sub: "1", Refresh: "1//p", Granted: granted},
		"no sub":      {State: On, Address: "j@example.com", Refresh: "1//p", Granted: granted},
		"bad address": {State: On, Address: "j", Sub: "1", Refresh: "1//p", Granted: granted},
		"no granted":  {State: On, Address: "j@example.com", Sub: "1", Refresh: "1//p"},
	} {
		if _, err := l.UpdateContacts(testClient, func(c *Contacts) error { c.Accounts["x"] = bad; return nil }); err == nil {
			t.Errorf("%s written", name)
		}
	}
	if _, err := l.UpdateContacts("not a client", func(*Contacts) error { return nil }); err == nil {
		t.Error("a bad client written")
	}
	l.Unlock()
	if again, _ := s.LoadContacts(); again.Hash != second.Hash {
		t.Fatal("a refused update changed the file")
	}
	full := commitContacts(t, s, testClient, personal)
	if s := fmt.Sprintf("%v %+v %#v", full, full.Contacts, full.Accounts); strings.Contains(s, "1//") {
		t.Fatalf("refresh token printed: %s", s)
	}
}

// Its client must be state.json's: CheckContacts refuses another's whole;
// a write refuses a file holding another client's grants, and only
// rewrites one holding none.
func TestContactsClient(t *testing.T) {
	s := store(t)
	snap := commit(t, s, initFile)
	if err := CheckContacts(Contacts{}, snap.File); err != nil {
		t.Fatal("no file refused:", err)
	}
	c := commitContacts(t, s, testClient, personal)
	if err := CheckContacts(c.Contacts, snap.File); err != nil {
		t.Fatal(err)
	}
	other := "999-other.apps.googleusercontent.com"
	snap.Client = other
	if err := CheckContacts(c.Contacts, snap.File); err == nil {
		t.Fatal("another client's contacts accepted")
	}
	l, _ := s.Lock(context.Background())
	if _, err := l.UpdateContacts(other, func(*Contacts) error { return nil }); err == nil || !strings.Contains(err.Error(), "another push client") {
		t.Fatalf("another client's grants rewritten: %v", err)
	}
	l.Unlock()
	commitContacts(t, s, testClient, func(c *Contacts) error { delete(c.Accounts, "personal"); return nil })
	if got := commitContacts(t, s, other, personal); got.Client != other || got.Generation != 3 {
		t.Fatalf("%+v", got)
	}
}

const goodContacts = `{"version":1,"generation":3,"client":"123456789-abc.apps.googleusercontent.com",
 "accounts":{"personal":{"state":"on","address":"j@example.com","sub":"1234567890","refresh":"1//p","granted":"2026-10-03T12:00:00Z"}}}`

func TestParseContacts(t *testing.T) {
	c, err := ParseContacts([]byte(goodContacts))
	if err != nil || c.Generation != 3 || c.Accounts["personal"].Sub != "1234567890" {
		t.Fatal(c, err)
	}
	if c, err := ParseContacts([]byte(`{"version":1,"generation":1,"client":"` + testClient + `","accounts":{}}`)); err != nil || len(c.Accounts) != 0 {
		t.Fatal("no accounts:", c, err)
	}
	replace := func(old, new string) string {
		if !strings.Contains(goodContacts, old) {
			t.Fatalf("fixture lacks %s", old)
		}
		return strings.Replace(goodContacts, old, new, 1)
	}
	for name, bad := range map[string]string{
		"duplicate top key":     replace(`"version":1,`, `"version":1,"version":1,`),
		"duplicate account":     replace(`"accounts":{`, `"accounts":{"personal":{"state":"on","address":"x@example.com","sub":"1","refresh":"1//x","granted":"2026-10-03T12:00:00Z"},`),
		"duplicate account key": replace(`"sub":"1234567890",`, `"sub":"1234567890","sub":"1",`),
		"unknown top key":       replace(`"version":1,`, `"version":1,"owner":{},`),
		"unknown account key":   replace(`"sub":"1234567890",`, `"sub":"1234567890","name":"x",`),
		"case-folded key":       replace(`"client"`, `"Client"`),
		"missing key":           replace(`"client":"123456789-abc.apps.googleusercontent.com",`, ``),
		"missing sub":           replace(`"sub":"1234567890",`, ``),
		"null":                  replace(`"sub":"1234567890"`, `"sub":null`),
		"trailing data":         goodContacts + `{}`,
		"version 2":             replace(`"version":1`, `"version":2`),
		"generation 0":          replace(`"generation":3`, `"generation":0`),
		"generation huge":       replace(`"generation":3`, `"generation":18446744073709551615`),
		"bad client":            replace(`123456789-abc.apps`, `evil.example/abc.apps`),
		"bad sub":               replace(`"sub":"1234567890"`, `"sub":"1 2"`),
		"bad address":           replace(`"j@example.com"`, `"j"`),
		"refresh with newline":  replace(`"1//p"`, `"1//p\n"`),
		"non-UTC time":          replace(`"2026-10-03T12:00:00Z"`, `"2026-10-03T14:00:00+02:00"`),
		"bad account name":      replace(`"personal":`, `"../x":`),
		"off-pending":           replace(`"state":"on"`, `"state":"off-pending"`),
		"off":                   replace(`"state":"on"`, `"state":"off"`),
		"not an object":         `[]`,
	} {
		if _, err := ParseContacts([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	var b strings.Builder
	b.WriteString(`{"version":1,"generation":1,"client":"` + testClient + `","accounts":{`)
	for i := range MaxAccounts + 1 {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"a%d":{"state":"on","address":"j%d@example.com","sub":"1","refresh":"1//x","granted":"2026-10-03T12:00:00Z"}`, i, i)
	}
	b.WriteString("}}")
	if _, err := ParseContacts([]byte(b.String())); err == nil {
		t.Error("too many accounts accepted")
	}
}

// The file is checked on every open, as state.json is.
func TestContactsFileChecks(t *testing.T) {
	s := store(t)
	commit(t, s, initFile)
	commitContacts(t, s, testClient, personal)
	path := filepath.Join(s.Dir, ContactsFile)
	orig, _ := os.ReadFile(path)
	restore := func() {
		os.Remove(path)
		os.WriteFile(path, orig, 0o600)
		os.Chmod(path, 0o600)
		os.Chmod(s.Dir, 0o700)
	}
	for name, mess := range map[string]func(){
		"file mode 0644": func() { os.Chmod(path, 0o644) },
		"dir mode 0755":  func() { os.Chmod(s.Dir, 0o755) },
		"symlinked file": func() {
			other := filepath.Join(t.TempDir(), "elsewhere.json")
			os.WriteFile(other, orig, 0o600)
			os.Remove(path)
			os.Symlink(other, path)
		},
		"fifo at the file": func() { os.Remove(path); syscall.Mkfifo(path, 0o600) },
		"oversized": func() {
			os.WriteFile(path, append(orig[:len(orig)-2], []byte(strings.Repeat(" ", MaxContactsFile)+"}\n")...), 0o600)
		},
		"damaged": func() { os.WriteFile(path, orig[:len(orig)/2], 0o600) },
	} {
		mess()
		done := make(chan error, 1)
		go func() { _, err := s.LoadContacts(); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: loaded", name)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: LoadContacts hung", name)
		}
		// A write refuses to build on what it can't read.
		l, err := s.Lock(context.Background())
		if err == nil {
			if _, err := l.UpdateContacts(testClient, func(*Contacts) error { return nil }); err == nil {
				t.Errorf("%s: written over", name)
			}
			l.Unlock()
		}
		restore()
	}
	if _, err := s.LoadContacts(); err != nil {
		t.Fatal("restore:", err)
	}
}

// A file that doesn't parse is told in fixed words, a reason from a
// closed set, never the parser's own: a refresh token damaged into a key
// would otherwise be named. state.json alike.
func TestDamagedFixedWords(t *testing.T) {
	s := store(t)
	commit(t, s, initFile)
	commitContacts(t, s, testClient, func(c *Contacts) error {
		c.Accounts["personal"] = Contact{State: On, Address: "j@example.com", Sub: "1", Refresh: "1//contacts-refresh", Granted: granted}
		return nil
	})
	for _, tc := range []struct {
		file, from, to, reason string
		load                   func() error
	}{
		{ContactsFile, `"refresh": "1//contacts-refresh"`, `"1//contacts-refresh"`, "not JSON as pneu writes it",
			func() error { _, err := s.LoadContacts(); return err }},
		{ContactsFile, `"version": 1`, `"version": 7`, "another version",
			func() error { _, err := s.LoadContacts(); return err }},
		{ContactsFile, `"sub": "1"`, `"sub": "1 2"`, "a field is outside its rule",
			func() error { _, err := s.LoadContacts(); return err }},
		{StateFile, `"refresh": "1//owner-refresh"`, `"1//owner-refresh"`, "not JSON as pneu writes it",
			func() error { _, err := s.Load(); return err }},
	} {
		path := filepath.Join(s.Dir, tc.file)
		good, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		bad := strings.Replace(string(good), tc.from, tc.to, 1)
		if bad == string(good) {
			t.Fatalf("%s: fixture lacks %s", tc.file, tc.from)
		}
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		err = tc.load()
		var d *DamagedError
		if !errors.As(err, &d) || d.Reason != tc.reason || err.Error() != "push: "+path+" is damaged: "+tc.reason {
			t.Errorf("%s %s: %v", tc.file, tc.to, err)
		}
		for _, secret := range []string{"1//", "refresh", "1 2"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error quotes the file (%q): %v", tc.file, secret, err)
			}
		}
		os.WriteFile(path, good, 0o600)
	}
}
