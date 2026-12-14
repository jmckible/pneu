package phone

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/tailscale/tailscaletest"
)

func goodRecord() Record {
	return Record{Name: "iphone", Node: phoneNode, State: Paired, Session: SHA(token), Added: added()}
}

// phones.json's discipline: 0700 directory, 0600 file by temp + rename,
// a generation per write, the hash of the bytes, the flock.
func TestStoreDiscipline(t *testing.T) {
	st := Store{Dir: Dir(t.TempDir())}
	if _, err := st.Load(); !errors.Is(err, ErrNoPhones) {
		t.Fatalf("empty: %v", err)
	}
	l, err := st.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := l.Update(func(f *File) error {
		f.Consent = &Consent{Domain: domain, At: added()}
		f.Phones = append(f.Phones, goodRecord())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Another writer waits for the lock.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	if _, err := st.Lock(ctx); err == nil {
		t.Fatal("two holders of phones.lock")
	}
	cancel()
	snap2, err := l.Update(func(f *File) error { return nil })
	if err != nil || snap2.Generation != snap.Generation+1 || snap.Generation != 1 {
		t.Fatalf("generations %d %d %v", snap.Generation, snap2.Generation, err)
	}
	// modify's error writes nothing.
	if _, err := l.Update(func(f *File) error { return errors.New("no") }); err == nil {
		t.Fatal("error ignored")
	}
	// Nor does an invalid result.
	if _, err := l.Update(func(f *File) error { f.Phones = append(f.Phones, goodRecord()); return nil }); err == nil {
		t.Fatal("two records of one name written")
	}
	l.Unlock()

	b, _ := os.ReadFile(st.path(PhonesFile))
	got, err := st.Load()
	if err != nil || got.Generation != 2 || got.Hash != Hash(b) || got.Hash != snap2.Hash || len(got.Phones) != 1 || got.Consent.Domain != domain {
		t.Fatalf("load %+v %v", got, err)
	}
	for path, want := range map[string]os.FileMode{st.Dir: 0o700, st.path(PhonesFile): 0o600, st.path(LockFile): 0o600} {
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v", path, fi.Mode(), err)
		}
	}
	ents, _ := os.ReadDir(st.Dir)
	if len(ents) != 2 {
		t.Fatalf("left behind: %v", ents)
	}

	// The lock was released.
	l2, err := st.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	l2.Unlock()

	// A file that isn't ours to trust is refused.
	os.Chmod(st.path(PhonesFile), 0o644)
	if _, err := st.Load(); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("0644: %v", err)
	}
	os.Chmod(st.path(PhonesFile), 0o600)
	os.Chmod(st.Dir, 0o755)
	if _, err := st.Load(); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("dir 0755: %v", err)
	}
	if _, err := st.Lock(context.Background()); err == nil {
		t.Fatal("locked in a 0755 dir")
	}
	os.Chmod(st.Dir, 0o700)
	elsewhere := filepath.Join(t.TempDir(), "x.json")
	os.WriteFile(elsewhere, b, 0o600)
	os.Remove(st.path(PhonesFile))
	os.Symlink(elsewhere, st.path(PhonesFile))
	if _, err := st.Load(); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink: %v", err)
	}
	os.Remove(st.path(PhonesFile))
	syscall.Mkfifo(st.path(PhonesFile), 0o600)
	if _, err := st.Load(); err == nil {
		t.Fatal("a FIFO read")
	}
	os.Remove(st.path(PhonesFile))
	os.WriteFile(st.path(PhonesFile), append(b, make([]byte, MaxFile)...), 0o600)
	if _, err := st.Load(); err == nil || !strings.Contains(err.Error(), "over") {
		t.Fatalf("oversize: %v", err)
	}
	// A symlinked directory.
	real := t.TempDir()
	os.Chmod(real, 0o700)
	link := filepath.Join(t.TempDir(), "phone")
	os.Symlink(real, link)
	if _, err := (Store{Dir: link}).Load(); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("symlinked dir: %v", err)
	}
}

// Parse takes exactly the shape encode writes, and refuses anything else.
func TestParseRefusesMalformed(t *testing.T) {
	rec := `{"name":"iphone","node":"nPHONE1CNTRL","state":"paired","code":"","expires":"","session":"` + SHA(token) + `","added":"2026-12-01T10:00:00Z"}`
	pairing := `{"name":"ipad","node":"nIPAD1CNTRL","state":"pairing","code":"` + SHA("c") + `","expires":"2026-12-01T10:10:00Z","session":"","added":"2026-12-01T10:00:00Z"}`
	consent := `"consent":{"domain":"host.tailnet-example.ts.net","at":"2026-12-01T09:00:00Z"},`
	good := `{"version":1,"generation":3,` + consent + `"phones":[` + rec + `,` + pairing + `]}`
	f, err := Parse([]byte(good))
	if err != nil || f.Generation != 3 || len(f.Phones) != 2 || f.Phones[1].State != Pairing || f.Consent == nil {
		t.Fatalf("good: %+v %v", f, err)
	}
	if _, err := Parse([]byte(`{"version":1,"generation":1,"phones":[]}`)); err != nil {
		t.Fatalf("no consent: %v", err)
	}
	// encode's output parses back to the same file.
	b, _ := encode(f)
	if g, err := Parse(b); err != nil || len(g.Phones) != 2 || !sameRecord(g.Phones[0], f.Phones[0]) || !sameRecord(g.Phones[1], f.Phones[1]) {
		t.Fatalf("round trip: %v", err)
	}
	r := func(old, new string) string { return strings.Replace(good, old, new, 1) }
	many := `{"version":1,"generation":1,"phones":[`
	for i := range MaxPhones + 1 {
		if i > 0 {
			many += ","
		}
		many += fmt.Sprintf(`{"name":"p%d","node":"nNODE%dCNTRL","state":"paired","code":"","expires":"","session":"%s","added":"2026-12-01T10:00:00Z"}`, i, i, SHA(token))
	}
	many += "]}"
	for name, s := range map[string]string{
		"empty":               ``,
		"null":                `null`,
		"trailing":            good + `{}`,
		"unknown key":         r(`"version":1,`, `"version":1,"extra":1,`),
		"duplicate key":       r(`"version":1,`, `"version":1,"version":1,`),
		"version 2, no reset": r(`"version":1`, `"version":2`),
		"generation 0":        r(`"generation":3`, `"generation":0`),
		"generation str":      r(`"generation":3`, `"generation":"3"`),
		"no phones":           `{"version":1,"generation":1}`,
		"phones null":         `{"version":1,"generation":1,"phones":null}`,
		"bad name":            r(`"name":"iphone"`, `"name":"iPhone"`),
		"bad node":            r(`"node":"nPHONE1CNTRL"`, `"node":"n/../x"`),
		"bad state":           r(`"state":"paired"`, `"state":"revoked"`),
		"paired with code":    r(`"state":"paired","code":""`, `"state":"paired","code":"`+SHA("x")+`"`),
		"paired, no hash":     r(`"session":"`+SHA(token)+`"`, `"session":""`),
		"upper hash":          r(SHA(token), strings.ToUpper(SHA(token))),
		"pairing session":     r(`"expires":"2026-12-01T10:10:00Z","session":""`, `"expires":"2026-12-01T10:10:00Z","session":"`+SHA("y")+`"`),
		"pairing no exp":      r(`"expires":"2026-12-01T10:10:00Z"`, `"expires":""`),
		"time spelling":       r(`"added":"2026-12-01T10:00:00Z"`, `"added":"2026-12-01T10:00:00.5Z"`),
		"time zone":           r(`"added":"2026-12-01T10:00:00Z"`, `"added":"2026-12-01T11:00:00+01:00"`),
		"missing field":       r(`"code":"",`, ``),
		"field twice":         r(`"code":"",`, `"code":"","code":"",`),
		"null field":          r(`"code":""`, `"code":null`),
		"two names":           r(`"name":"ipad"`, `"name":"iphone"`),
		"two nodes":           r(`"node":"nIPAD1CNTRL"`, `"node":"nPHONE1CNTRL"`),
		"bad consent":         r(`"domain":"host.tailnet-example.ts.net"`, `"domain":"example.com"`),
		"consent extra":       r(`"at":"2026-12-01T09:00:00Z"`, `"at":"2026-12-01T09:00:00Z","by":"x"`),
		"too many":            many,
	} {
		if _, err := Parse([]byte(s)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// The reset number: version 1 has none and reads as 0, version 2 has it
// in every record, and nothing else is read. encode writes version 2.
func TestParseReset(t *testing.T) {
	rec := func(name, node, extra string) string {
		return `{"name":"` + name + `","node":"` + node + `","state":"paired","code":"","expires":"","session":"` + SHA(token) + `","added":"2026-12-01T10:00:00Z"` + extra + `}`
	}
	v1 := `{"version":1,"generation":3,"phones":[` + rec("iphone", "nPHONE1CNTRL", "") + `,` + rec("ipad", "nIPAD1CNTRL", "") + `]}`
	f, err := Parse([]byte(v1))
	if err != nil || len(f.Phones) != 2 || f.Phones[0].Reset != 0 || f.Phones[1].Reset != 0 {
		t.Fatalf("version 1: %+v %v", f, err)
	}
	// What the owner's file becomes at its next write: version 2, each
	// record's number written.
	b, err := encode(f)
	if err != nil || !strings.Contains(string(b), `"version": 2`) || strings.Count(string(b), `"reset": 0`) != 2 {
		t.Fatalf("encode of version 1:\n%s %v", b, err)
	}
	if g, err := Parse(b); err != nil || !sameRecord(g.Phones[0], f.Phones[0]) || !sameRecord(g.Phones[1], f.Phones[1]) {
		t.Fatalf("round trip of version 1: %v", err)
	}
	v2 := `{"version":2,"generation":3,"phones":[` + rec("iphone", "nPHONE1CNTRL", `,"reset":7`) + `,` + rec("ipad", "nIPAD1CNTRL", `,"reset":0`) + `]}`
	f, err = Parse([]byte(v2))
	if err != nil || f.Phones[0].Reset != 7 || f.Phones[1].Reset != 0 {
		t.Fatalf("version 2: %+v %v", f, err)
	}
	b, _ = encode(f)
	if g, err := Parse(b); err != nil || g.Phones[0].Reset != 7 || !sameRecord(g.Phones[0], f.Phones[0]) {
		t.Fatalf("round trip: %v", err)
	}
	// version may come after phones: the rule is judged on the whole.
	last := func(s string) string {
		v := s[:len(`{"version":1,`)]
		return "{" + s[len(v):len(s)-1] + "," + v[1:len(v)-1] + "}"
	}
	for name, s := range map[string]string{"version 1 last": last(v1), "version 2 last": last(v2), "no phones": `{"version":2,"generation":1,"phones":[]}`,
		"the bound": strings.Replace(v2, `"reset":7`, `"reset":9007199254740992`, 1)} {
		if _, err := Parse([]byte(s)); err != nil {
			t.Errorf("%s: %v\n%s", name, err, s)
		}
	}
	r1 := func(old, new string) string { return strings.Replace(v1, old, new, 1) }
	r2 := func(old, new string) string { return strings.Replace(v2, old, new, 1) }
	for name, s := range map[string]string{
		"version 1 with the key":     r1(`"added":"2026-12-01T10:00:00Z"}`, `"added":"2026-12-01T10:00:00Z","reset":0}`),
		"version 1 last, with it":    last(r1(`"added":"2026-12-01T10:00:00Z"}`, `"added":"2026-12-01T10:00:00Z","reset":0}`)),
		"version 2 without it":       r2(`,"reset":0`, ``),
		"version 2 last, without it": last(r2(`,"reset":0`, ``)),
		"version 2, none":            strings.ReplaceAll(strings.ReplaceAll(v2, `,"reset":7`, ``), `,"reset":0`, ``),
		"the key twice":              r2(`"reset":7`, `"reset":7,"reset":7`),
		"negative":                   r2(`"reset":7`, `"reset":-1`),
		"fractional":                 r2(`"reset":7`, `"reset":7.5`),
		"exponent":                   r2(`"reset":7`, `"reset":7e0`),
		"leading zero":               r2(`"reset":7`, `"reset":07`),
		"over the bound":             r2(`"reset":7`, `"reset":9007199254740993`),
		"a string":                   r2(`"reset":7`, `"reset":"7"`),
		"null":                       r2(`"reset":7`, `"reset":null`),
		"version 3":                  r2(`"version":2`, `"version":3`),
		"version 0":                  r2(`"version":2`, `"version":0`),
	} {
		if _, err := Parse([]byte(s)); err == nil {
			t.Errorf("%s: parsed\n%s", name, s)
		}
	}
	// A record past the bound is never written.
	if err := (File{Generation: 1, Phones: []Record{{Name: "iphone", Node: phoneNode, State: Paired, Session: SHA(token), Added: added(), Reset: MaxReset + 1}}}).Validate(); err == nil {
		t.Fatal("a number past the bound validated")
	}
}

func TestCodes(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		code, shown := NewCode()
		if len(code) != CodeLen || shown != code[:4]+"-"+code[4:] || strings.ContainsAny(code, "01IO") {
			t.Fatalf("%q %q", code, shown)
		}
		if n, ok := NormalizeCode(" " + strings.ToLower(shown) + " "); !ok || n != code {
			t.Fatalf("normalize %q: %q", shown, n)
		}
		seen[code] = true
	}
	if len(seen) < 199 {
		t.Fatal("codes repeat")
	}
	for _, bad := range []string{"", "ABCD-EFG", "ABCD-EFGHJ", "ABCD-EFG0", "ABCD_EFGH", "ＡBCD-EFGH", strings.Repeat("A", 100)} {
		if _, ok := NormalizeCode(bad); ok {
			t.Errorf("%q normalized", bad)
		}
	}
	if CodeHash("a", "n", "X") == CodeHash("b", "n", "X") || CodeHash("a", "n", "X") == CodeHash("a", "m", "X") {
		t.Fatal("a code's hash isn't bound to its phone")
	}
}

// ParsePair: exactly one key, the leaf's, for exactly the name, a chain
// that chains, inside its validity.
func TestParsePair(t *testing.T) {
	ca := tailscaletest.NewCA()
	now := time.Now()
	ok := ca.Pair([]string{domain}, now.Add(-time.Hour), now.Add(time.Hour))
	p, err := ParsePair(ok, domain, now)
	if err != nil || p.Domain != domain || p.Cert.Leaf == nil {
		t.Fatalf("good: %v", err)
	}
	// Certificates first, key last: also fine.
	blocks := splitPEM(ok)
	if _, err := ParsePair(append(append(blocks[1], blocks[2]...), blocks[0]...), domain, now); err != nil {
		t.Fatalf("key last: %v", err)
	}
	otherKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	kb, _ := x509.MarshalECPrivateKey(otherKey)
	otherPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	otherCA := tailscaletest.NewCA()
	foreign := splitPEM(otherCA.Pair([]string{domain}, now.Add(-time.Hour), now.Add(time.Hour)))
	for name, b := range map[string][]byte{
		"another name":    ca.Pair([]string{"other.tailnet-example.ts.net"}, now.Add(-time.Hour), now.Add(time.Hour)),
		"two names":       ca.Pair([]string{domain, "other.tailnet-example.ts.net"}, now.Add(-time.Hour), now.Add(time.Hour)),
		"expired":         ca.Pair([]string{domain}, now.Add(-2*time.Hour), now.Add(-time.Hour)),
		"not yet":         ca.Pair([]string{domain}, now.Add(time.Hour), now.Add(2*time.Hour)),
		"another key":     append(otherPEM, append(blocks[1], blocks[2]...)...),
		"two keys":        append(otherPEM, ok...),
		"no key":          append(blocks[1], blocks[2]...),
		"no certificate":  blocks[0],
		"garbage after":   append(append([]byte{}, ok...), []byte("hello")...),
		"other block":     append(append([]byte{}, ok...), pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: []byte{1}})...),
		"broken chain":    append(append(append([]byte{}, blocks[0]...), blocks[1]...), foreign[2]...),
		"bad certificate": append(append([]byte{}, blocks[0]...), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1, 2}})...),
		"empty":           nil,
	} {
		if _, err := ParsePair(b, domain, now); !errors.Is(err, errCertInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func splitPEM(b []byte) [][]byte {
	var out [][]byte
	for {
		blk, rest := pem.Decode(b)
		if blk == nil {
			return out
		}
		out = append(out, pem.EncodeToMemory(blk))
		b = rest
	}
}
