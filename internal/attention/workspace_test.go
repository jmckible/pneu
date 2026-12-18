package attention

import (
	"context"
	"crypto/ed25519"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jmckible/pneu/internal/unsub"
	"github.com/jmckible/pneu/internal/unsub/unsubtest"
)

// Google Workspace's default signature (d=<From's domain, dots as
// dashes>.<8 digits>.gappssmtp.com) verifies a sender for contacts'
// photos and never for attention, and only for a From domain with no
// '-': with one, the dashed name is no longer one domain's alone. Its key
// is looked up only under gappssmtp.com, and a d= that isn't exactly the
// From domain's form is never looked up at all.
func TestVerifiedPhotoSender(t *testing.T) {
	f := newFixture(t)
	record := unsubtest.KeyRecord(f.key.Public().(ed25519.PublicKey))
	var mu sync.Mutex
	var looked []string
	// Every gappssmtp.com selector publishes the key, so a refusal below
	// is eligibility's, never a missing key's.
	v := &unsub.Verifier{LookupTXT: func(_ context.Context, name string) ([]string, error) {
		mu.Lock()
		looked = append(looked, name)
		mu.Unlock()
		if strings.HasPrefix(name, "k1._domainkey.") && strings.HasSuffix(name, ".gappssmtp.com.") {
			return []string{record}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}}
	lookups := func() []string {
		mu.Lock()
		defer mu.Unlock()
		l := looked
		looked = nil
		return l
	}
	cases := []struct {
		name, from, signer string
		photo              bool
	}{
		{"the From domain's default signature", "ann@quill.example", "quill-example.20260707.gappssmtp.com", true},
		{"a deeper From domain", "ann@mail.quill.example", "mail-quill-example.20150623.gappssmtp.com", true},
		{"a From domain with a dash", "ann@quill-ink.example", "quill-ink-example.20260707.gappssmtp.com", false},
		{"another domain's", "ann@quill.example", "other-example.20260707.gappssmtp.com", false},
		{"a parent's form", "ann@mail.quill.example", "quill-example.20260707.gappssmtp.com", false},
		{"seven digits", "ann@quill.example", "quill-example.2026070.gappssmtp.com", false},
		{"nine digits", "ann@quill.example", "quill-example.202607070.gappssmtp.com", false},
		{"a letter in the date", "ann@quill.example", "quill-example.2026070a.gappssmtp.com", false},
		{"no date", "ann@quill.example", "quill-example.gappssmtp.com", false},
		{"under another label", "ann@quill.example", "x.quill-example.20260707.gappssmtp.com", false},
		{"not Google's", "ann@quill.example", "quill-example.20260707.gappssmtp.com.evil.example", false},
	}
	for i, c := range cases {
		id := "ws" + string(rune('a'+i)) + "@x"
		f.deliver("ws-"+string(rune('a'+i)), id, f.sign(f.msg(id, "From: Ann <"+c.from+">"), c.signer))
		files := f.files(id)

		lookups()
		got, err := VerifiedPhotoSender(context.Background(), v, f.nm.Maildir, files, c.from)
		if err != nil || got != c.photo {
			t.Errorf("%s: photo %v %v, want %v", c.name, got, err, c.photo)
		}
		want := []string(nil)
		if c.photo {
			want = []string{"k1._domainkey." + c.signer + "."}
		}
		if l := lookups(); !slices.Equal(l, want) {
			t.Errorf("%s: looked up %v, want %v", c.name, l, want)
		}

		// Attention's meaning is unchanged: no Workspace signature counts,
		// and none is looked up.
		got, err = VerifiedSender(context.Background(), v, f.nm.Maildir, files, c.from)
		if err != nil || got {
			t.Errorf("%s: attention verified it: %v %v", c.name, got, err)
		}
		if l := lookups(); len(l) != 0 {
			t.Errorf("%s: attention looked up %v", c.name, l)
		}
	}

	// The From domain's own signature still verifies for a photo.
	f.deliver("ws-own", "ws-own@x", f.sign(f.msg("ws-own@x", "From: Friend <friend@friend.example>"), "friend.example"))
	if got, err := VerifiedPhotoSender(context.Background(), f.v, f.nm.Maildir, f.files("ws-own@x"), "friend@friend.example"); err != nil || !got {
		t.Errorf("own domain: %v %v", got, err)
	}
}

func TestWorkspaceSigner(t *testing.T) {
	for _, c := range []struct {
		dom, d string
		want   bool
	}{
		{"hollisfield.org", "hollisfield-org.20260707.gappssmtp.com", true},
		{"a1.b2.example", "a1-b2-example.00000000.gappssmtp.com", true},
		{"hollisfield.org", "hollisfield-org.20260707.gappssmtp.co", false},
		{"hollisfield.org", "hollisfieldorg.20260707.gappssmtp.com", false},
		{"hollisfield.org", "hollisfield.org.20260707.gappssmtp.com", false},
		{"can-tara.org", "can-tara-org.20260707.gappssmtp.com", false},
		{"hollisfield..org", "hollisfield--org.20260707.gappssmtp.com", false},
		{"hollisfield_x.org", "hollisfield_x-org.20260707.gappssmtp.com", false},
		{"localhost", "localhost.20260707.gappssmtp.com", false},
		{"hollisfield.org", "hollisfield-org.20260707.gappssmtp.com.", false},
	} {
		if got := workspaceSigner(c.dom, c.d); got != c.want {
			t.Errorf("%s by %s: %v, want %v", c.dom, c.d, got, c.want)
		}
	}
}
