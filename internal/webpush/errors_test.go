package webpush

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestClassify(t *testing.T) {
	for status, want := range map[int]Code{
		201: "", 200: CodeUnknown, 202: CodeUnknown, 204: CodeUnknown,
		301: CodeRedirect, 302: CodeRedirect, 303: CodeRedirect, 307: CodeRedirect, 308: CodeRedirect,
		400: CodeBadRequest, 401: CodeUnauthorized, 403: CodeUnauthorized,
		404: CodeGone, 410: CodeGone, 413: CodeTooLarge, 429: CodeRateLimited,
		405: CodeUnknown, 409: CodeUnknown, 418: CodeUnknown,
		500: CodeUnavailable, 502: CodeUnavailable, 503: CodeUnavailable, 599: CodeUnavailable,
		100: CodeUnknown, 600: CodeUnknown,
	} {
		if got := classify(status); got != want {
			t.Errorf("classify(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"":                              0,
		"0":                             0,
		"30":                            30 * time.Second,
		"3600":                          time.Hour,
		"3601":                          MaxRetryAfter,
		"99999999999999999999":          MaxRetryAfter,
		"-5":                            0,
		"1.5":                           0,
		" 30":                           0,
		"30 ":                           0,
		"0x10":                          0,
		"0000000001":                    time.Second,
		"00000000000000000000000000030": 30 * time.Second,
		"3600000000000000000000000000":  MaxRetryAfter,
		"18446744073709551617":          MaxRetryAfter,    // 2^64+1: wraps to 1 unsaturated
		strings.Repeat("0", 63) + "30":  30 * time.Second, // 65 digits
		strings.Repeat("0", 4000) + "7": 7 * time.Second,
		strings.Repeat("9", 4000):       MaxRetryAfter,
		strings.Repeat("0", 64) + "x":   0,
		"Sat, 03 Oct 2026 12:05:00 GMT": 5 * time.Minute,
		"Sat, 03 Oct 2026 11:00:00 GMT": 0,
		"Sun, 04 Oct 2026 12:00:00 GMT": MaxRetryAfter,
		"soon":                          0,
	} {
		if got := retryAfter(v, now); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestErrorCarriesNothingElse(t *testing.T) {
	e := &Error{Op: OpSend, Code: CodeGone}
	if e.Error() != "webpush: send: gone" {
		t.Fatal(e.Error())
	}
	typ := reflect.TypeOf(*e)
	if typ.NumField() != 3 || typ.Field(0).Type != reflect.TypeOf(Op("")) ||
		typ.Field(1).Type != reflect.TypeOf(Code("")) || typ.Field(2).Type != reflect.TypeOf(time.Duration(0)) {
		t.Fatal("Error may carry only Op, Code and a duration")
	}
	if CodeOf(e) != CodeGone || CodeOf(nil) != "" || CodeOf(errors.New("x")) != CodeUnknown ||
		CodeOf(context.DeadlineExceeded) != CodeNetwork {
		t.Fatal("CodeOf")
	}
}
