package attention

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/jmckible/pneu/internal/unsub"
	"github.com/jmckible/pneu/internal/unsub/unsubtest"
)

func TestAligned(t *testing.T) {
	for _, c := range []struct {
		dom, d string
		want   bool
	}{
		{"friend.example", "friend.example", true},
		{"mail.friend.example", "friend.example", true},
		{"a.b.friend.example", "b.friend.example", true},
		{"a.b.friend.example", "friend.example", true},
		{"company.co.uk", "company.co.uk", true},
		{"mail.company.co.uk", "company.co.uk", true},
		// A public suffix is never a parent that counts, ICANN's or the
		// list's private section.
		{"company.co.uk", "co.uk", false},
		{"mail.company.co.uk", "co.uk", false},
		{"company.co.uk", "uk", false},
		{"alice.github.io", "github.io", false},
		{"www.alice.github.io", "github.io", false},
		{"www.alice.github.io", "alice.github.io", true},
		{"friend.example", "example", false},
		// The suffix's own mail, signed by itself, is exact.
		{"github.io", "github.io", true},
		// Unrelated, a child, a look-alike.
		{"friend.example", "other.example", false},
		{"friend.example", "mail.friend.example", false},
		{"evilfriend.example", "friend.example", false},
		{"friend.example.evil", "friend.example", false},
		// Case and the root's dot.
		{"Mail.Friend.Example", "FRIEND.example", true},
		{"mail.friend.example.", "friend.example", true},
		{"mail.friend.example", "friend.example.", true},
		{"mail.friend.example..", "friend.example", false},
		{"mail..friend.example", "friend.example", false},
		{".friend.example", "friend.example", false},
		// A-labels compare as the headers give them; a U-label never does.
		{"mail.xn--bcher-kva.example", "xn--bcher-kva.example", true},
		{"shop.xn--55qx5d.cn", "xn--55qx5d.cn", false},
		{"mail.bücher.example", "xn--bcher-kva.example", false},
		{"bücher.example", "bücher.example", false},
		// Not names at all.
		{"", "", false},
		{"friend.example", "", false},
		{"[192.0.2.1]", "192.0.2.1", false},
		{"friend example", "example", false},
	} {
		if got := aligned(c.dom, c.d); got != c.want {
			t.Errorf("aligned(%q, %q) = %v, want %v", c.dom, c.d, got, c.want)
		}
	}
	// No letter strings.ToLower maps into ASCII (U+0130 to i, U+212A
	// KELVIN SIGN to k, and any other) passes for its ASCII twin, in From
	// or in d=.
	for _, r := range foldsToASCII(t) {
		w, a := string(r), string(unicode.ToLower(r))
		for _, c := range [][2]string{
			{"mail." + w + ".example", a + ".example"},
			{w + ".example", a + ".example"},
			{"mail." + a + ".example", w + ".example"},
			{w + ".example", w + ".example"},
		} {
			if aligned(c[0], c[1]) {
				t.Errorf("%U: aligned(%q, %q)", r, c[0], c[1])
			}
		}
		if got := lowerASCII("ANN@" + w + ".EXAMPLE"); got != "ann@"+w+".example" {
			t.Errorf("%U: lowerASCII %q", r, got)
		}
	}
}

// foldsToASCII are the non-ASCII runes unicode.ToLower maps into ASCII.
func foldsToASCII(t *testing.T) []rune {
	var out []rune
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		if unicode.ToLower(r) < 0x80 {
			out = append(out, r)
		}
	}
	if !slices.Contains(out, 0x130) || !slices.Contains(out, 0x212a) {
		t.Fatalf("folds %U", out)
	}
	return out
}

// A From address holding such a letter is no From at all: it never reads
// as the ASCII address, for verification, rules or known correspondents.
func TestFromNotFolded(t *testing.T) {
	for _, r := range foldsToASCII(t) {
		w := string(r)
		for _, from := range []string{"ann@mail." + w + ".example", "ann" + w + "@friend.example"} {
			h, err := unsub.ReadHeader(bufio.NewReader(strings.NewReader("From: Ann <" + from + ">\r\n\r\n")))
			if err != nil {
				t.Fatal(err)
			}
			if got := readHeaders(h).From; got != "" {
				t.Errorf("%U: From %q", r, got)
			}
		}
		h, _ := unsub.ReadHeader(bufio.NewReader(strings.NewReader("Cc: <mention@noreply.g" + w + "thub.com>\r\nList-Id: <x." + w + ".example>\r\n\r\n")))
		if got := readHeaders(h); got.GitHubCc != "" || got.List != "" {
			t.Errorf("%U: %+v", r, got)
		}
	}
	h, _ := unsub.ReadHeader(bufio.NewReader(strings.NewReader("From: Ann <ANN@Friend.Example>\r\n\r\n")))
	if got := readHeaders(h).From; got != "ann@friend.example" {
		t.Errorf("ASCII From %q", got)
	}
}

// A signature whose d= isn't aligned with From's domain is never looked
// up: eligibility is decided before any DNS. Every key is published, so
// a refusal is eligibility's, never a missing key's.
func TestAlignedLookups(t *testing.T) {
	f := newFixture(t)
	record := unsubtest.KeyRecord(f.key.Public().(ed25519.PublicKey))
	var mu sync.Mutex
	var looked []string
	v := &unsub.Verifier{LookupTXT: func(_ context.Context, name string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		looked = append(looked, name)
		return []string{record}, nil
	}}
	lookups := func() []string {
		mu.Lock()
		defer mu.Unlock()
		l := looked
		looked = nil
		return l
	}
	for i, c := range []struct {
		name, from, signer string
		want               bool
	}{
		{"exact", "ann@quill.example", "quill.example", true},
		{"a parent", "ann@mail.quill.example", "quill.example", true},
		{"mixed case", "ann@Mail.Quill.EXAMPLE", "QUILL.example", true},
		{"a public suffix", "ann@company.co.uk", "co.uk", false},
		{"a private suffix", "ann@alice.github.io", "github.io", false},
		{"unrelated", "ann@quill.example", "other.example", false},
		{"a child", "ann@quill.example", "mail.quill.example", false},
		{"a dotted capital I", "ann@mail.\u0130.example", "i.example", false},
		{"a Kelvin sign", "ann@mail.\u212a.example", "k.example", false},
		// unsub's parser refuses a d= with an empty label before it is
		// offered to eligibility at all.
		{"a trailing dot", "ann@mail.quill.example", "quill.example.", false},
	} {
		id := "al" + string(rune('a'+i)) + "@x"
		f.deliver("al-"+string(rune('a'+i)), id, f.sign(f.msg(id, "From: Ann <"+c.from+">"), c.signer))
		lookups()
		got, err := VerifiedSender(context.Background(), v, f.nm.Maildir, f.files(id), c.from)
		if err != nil || got != c.want {
			t.Errorf("%s: verified %v %v, want %v", c.name, got, err, c.want)
		}
		want := []string(nil)
		if c.want {
			want = []string{"k1._domainkey." + strings.ToLower(c.signer) + "."}
		}
		if l := lookups(); !slices.Equal(l, want) {
			t.Errorf("%s: looked up %v, want %v", c.name, l, want)
		}
		// Photos take the same alignment.
		if got, err := VerifiedPhotoSender(context.Background(), v, f.nm.Maildir, f.files(id), c.from); err != nil || got != c.want {
			t.Errorf("%s: photo %v %v, want %v", c.name, got, err, c.want)
		}
		if l := lookups(); !slices.Equal(l, want) {
			t.Errorf("%s: photo looked up %v, want %v", c.name, l, want)
		}
	}
}
