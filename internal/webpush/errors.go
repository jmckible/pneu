package webpush

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// Code is the closed local vocabulary every failure is classified into
// (docs/phone.md "Sending"). Only the status of a push service's answer
// is read: nothing it wrote, body or header, survives into a Code.
type Code string

const (
	// Refused before anything left the machine.
	CodeSubscription Code = "subscription" // not a subscription ParseSubscription returned
	CodeMessage      Code = "message"      // payload over MaxPayload, a TTL, urgency or topic out of bounds
	CodeAddress      Code = "address"      // the push host resolved to an address that isn't public
	// No answer, and not a byte of the request was written to the
	// connection (resolve, dial, TLS, or a failure before the transport's
	// first write): it provably never left, so trying again can't send
	// it twice. Anything after the first write is CodeNetwork.
	CodeNotSent Code = "not-sent"

	// The push service's answer.
	CodeGone         Code = "gone"         // 404 or 410: the subscription is dead; delete that version
	CodeTooLarge     Code = "too-large"    // 413: a bug, the message is dropped
	CodeRateLimited  Code = "rate-limited" // 429: retry after Error.After, within the TTL
	CodeUnavailable  Code = "unavailable"  // 5xx: retry after Error.After, within the TTL
	CodeUnauthorized Code = "unauthorized" // 401 or 403: our VAPID key or token was refused
	CodeBadRequest   Code = "bad-request"  // 400: the request was refused as malformed
	CodeRedirect     Code = "redirect"     // a 3xx, never followed
	CodeNetwork      Code = "network"      // no answer after the request began to go out: it may have arrived
	CodeUnknown      Code = "unknown"      // anything else, a 2xx other than 201 included
)

// Codes are every Code.
var Codes = []Code{CodeSubscription, CodeMessage, CodeAddress, CodeNotSent, CodeGone, CodeTooLarge,
	CodeRateLimited, CodeUnavailable, CodeUnauthorized, CodeBadRequest, CodeRedirect,
	CodeNetwork, CodeUnknown}

// Op names the step that failed.
type Op string

const (
	OpSubscription Op = "subscription" // ParseSubscription
	OpEncrypt      Op = "encrypt"      // the payload and message checks, the encryption
	OpSign         Op = "sign"         // the VAPID token
	OpSend         Op = "send"         // the POST and its answer
)

// Ops are every Op.
var Ops = []Op{OpSubscription, OpEncrypt, OpSign, OpSend}

// Error is a failed step. It carries the operation, the local code, and
// for CodeRateLimited and CodeUnavailable a bounded wait parsed from
// Retry-After (zero when there was none or it didn't parse): a number,
// never the push service's text. It can be logged, printed or shown.
type Error struct {
	Op    Op
	Code  Code
	After time.Duration // 0..MaxRetryAfter
}

func (e *Error) Error() string { return "webpush: " + string(e.Op) + ": " + string(e.Code) }

// CodeOf is err's Code: an *Error's, CodeNetwork for a context's end,
// CodeUnknown for anything else (nil: "").
func CodeOf(err error) Code {
	var we *Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &we):
		return we.Code
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return CodeNetwork
	}
	return CodeUnknown
}

func fail(op Op, code Code) error { return &Error{Op: op, Code: code} }

// MaxRetryAfter bounds a Retry-After: a message is never held past its
// TTL, so a longer wait says no more than this one.
const MaxRetryAfter = MaxTTL

// classify maps a push service's status to a Code (nil for 201). Only
// 201 is accepted: RFC 8030's answer to a push, which proves acceptance
// and nothing about delivery.
func classify(status int) Code {
	switch {
	case status == http.StatusCreated:
		return ""
	case status == http.StatusBadRequest:
		return CodeBadRequest
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return CodeUnauthorized
	case status == http.StatusNotFound || status == http.StatusGone:
		return CodeGone
	case status == http.StatusRequestEntityTooLarge:
		return CodeTooLarge
	case status == http.StatusTooManyRequests:
		return CodeRateLimited
	case status >= 500 && status <= 599:
		return CodeUnavailable
	case status >= 300 && status <= 399:
		return CodeRedirect
	}
	return CodeUnknown
}

// retryAfter reads a Retry-After value (RFC 9110: delay-seconds or an
// HTTP-date, the date against now, the clock at the answer) as a wait,
// clamped to [0, MaxRetryAfter]; anything that doesn't parse is 0. The
// digits saturate rather than overflow, and leading zeros are zeros;
// every digit is read, however many (the header's own bound is the
// transport's MaxResponseHeaderBytes).
func retryAfter(v string, now time.Time) time.Duration {
	if v == "" {
		return 0
	}
	if v[0] >= '0' && v[0] <= '9' {
		limit := int64(MaxRetryAfter / time.Second)
		var n int64
		for i := 0; i < len(v); i++ {
			if v[i] < '0' || v[i] > '9' {
				return 0
			}
			if n = n*10 + int64(v[i]-'0'); n > limit {
				n = limit + 1 // saturated: stays above the cap, never overflows
			}
		}
		return min(time.Duration(n)*time.Second, MaxRetryAfter)
	}
	t, err := http.ParseTime(v)
	if err != nil {
		return 0
	}
	return min(max(t.Sub(now), 0), MaxRetryAfter)
}
