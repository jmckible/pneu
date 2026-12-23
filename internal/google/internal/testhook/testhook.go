// Package testhook is how googletest points a google.API at a fake. Go's
// internal rule lets only internal/google and packages under it import
// this, so nothing else in pneu (no config, no environment) can move the
// Google hosts, API or photo, anywhere.
package testhook

import "net/http"

// WithBase, set by package google, serves api's hosts at base + "/" +
// host (the fake tells them apart by that prefix). api is a *google.API.
var WithBase func(api any, base string)

// WithTransport, set by package google, wraps the transport api makes its
// calls through (all but the token endpoint's). api is a *google.API.
var WithTransport func(api any, wrap func(http.RoundTripper) http.RoundTripper)
