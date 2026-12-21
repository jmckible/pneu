// Package jsonopt holds the encoding/json/v2 options pneu reads JSON
// with wherever it bounds every field: files it wrote, Google's answers,
// the control socket's and the link's replies. v2 already refuses a
// duplicate name at any depth (skipped members included), compares names
// exactly, refuses invalid UTF-8, a number with a fraction or exponent
// for an integer, and anything after the one value. What it leaves to the
// caller is a null, which it stores as the zero value, so a null would
// pass for an absent or empty field; these refuse it.
package jsonopt

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

// NoNull refuses a null for any value it decodes into but a
// jsontext.Value, which the caller reads itself. Members the destination
// doesn't name are skipped.
var NoNull = json.WithUnmarshalers(json.UnmarshalFromFunc(refuseNull))

// Strict is NoNull, and refuses a member the destination doesn't name.
var Strict = json.JoinOptions(NoNull, json.RejectUnknownMembers(true))

var errNull = errors.New("null")

func refuseNull(dec *jsontext.Decoder, v any) error {
	if _, raw := v.(*jsontext.Value); !raw && dec.PeekKind() == 'n' {
		return errNull
	}
	return errors.ErrUnsupported
}
