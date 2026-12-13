// Package contact is the VAPID contact's one rule (RFC 8292's sub), apart
// from webpush so config can hold a config.json to it without importing
// webpush (which imports peer, whose tests import web, which imports
// config).
package contact

import (
	"net/mail"
	"net/url"
)

// Max bounds a contact.
const Max = 256

// Default is the contact when config.json names none: the project's
// public URL, as the README gives it (docs/phone.md, a decision: never
// the user's mail address by default).
const Default = "https://pneu.mckible.com/"

// Valid: a mailto: or https: URI. Only printable ASCII, exactly as
// net/url writes it back; an https URL with a non-empty host name, no
// port, no userinfo, no fragment; or mailto: with one plain address
// (net/mail reads it as itself), judged as its escapes decode, every
// escape well formed, no control, space or non-ASCII byte once decoded,
// and no query.
func Valid(s string) bool {
	if s == "" || len(s) > Max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] >= 0x7f {
			return false
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.String() != s || u.User != nil || u.Fragment != "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return u.Hostname() != "" && u.Port() == "" && u.Opaque == ""
	case "mailto":
		// net/url leaves an opaque part's escapes unchecked, and the
		// mailbox is what they decode to: that is what is judged.
		box, err := url.PathUnescape(u.Opaque)
		if err != nil {
			return false
		}
		for i := 0; i < len(box); i++ {
			if box[i] <= ' ' || box[i] >= 0x7f {
				return false
			}
		}
		a, err := mail.ParseAddress(box)
		return err == nil && a.Name == "" && a.Address == box && u.RawQuery == "" && !u.ForceQuery
	}
	return false
}
