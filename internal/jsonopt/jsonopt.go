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
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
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

// ErrOver is Array's and Object's refusal of an element past their max.
var ErrOver = errors.New("more elements than allowed")

// Array decodes raw, one JSON array, an element at a time with opts, and
// stops at the first element past max or the first it refuses, so a cap
// on the count holds before the work of decoding the rest. A decode into
// a slice field allocates every element first. Never nil on success.
func Array[T any](raw []byte, max int, opts json.Options) ([]T, error) {
	out := []T{}
	err := each(raw, '[', ']', max, opts, func(dec *jsontext.Decoder) error {
		var v T
		if err := json.UnmarshalDecode(dec, &v, opts); err != nil {
			return err
		}
		out = append(out, v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Object is Array for a JSON object, by member name: a name twice is
// refused, as by any decode under these options.
func Object[T any](raw []byte, max int, opts json.Options) (map[string]T, error) {
	out := map[string]T{}
	err := each(raw, '{', '}', max, opts, func(dec *jsontext.Decoder) error {
		t, err := dec.ReadToken()
		if err != nil {
			return err
		}
		k := t.String()
		var v T
		if err := json.UnmarshalDecode(dec, &v, opts); err != nil {
			return err
		}
		out[k] = v
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// each reads raw as one array or object, from its open to its close,
// calling elem for each element or member until max have been read.
func each(raw []byte, open, close jsontext.Kind, max int, opts json.Options, elem func(*jsontext.Decoder) error) error {
	dec := jsontext.NewDecoder(bytes.NewReader(raw), opts)
	if t, err := dec.ReadToken(); err != nil || t.Kind() != open {
		return fmt.Errorf("not a JSON %v", open)
	}
	for n := 0; dec.PeekKind() != close; n++ {
		if n == max {
			return ErrOver
		}
		if err := elem(dec); err != nil {
			return err
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return errors.New("data after the value")
	}
	return nil
}
