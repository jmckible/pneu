// Package testhook is how webpushtest points a webpush.Client at its
// fake push service. Go's internal rule lets only internal/webpush and
// packages under it import this, so nothing else in pneu (no config, no
// environment) can move where a push goes. The host allowlist and the
// address check are not hooks: the fake answers as an allowed host, at
// an address the real check passes.
package testhook

import (
	"context"
	"crypto/x509"
	"net"
	"net/netip"
	"time"
)

// Hooks replace a client's resolver, the connect after the address
// check, the TLS roots, and the clock a send's elapsed time is read on
// (time.Now's monotonic reading unless replaced).
type Hooks struct {
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Connect func(ctx context.Context, network, addr string) (net.Conn, error)
	Roots   *x509.CertPool
	Mono    func() time.Time
}

// Install, set by package webpush, installs h on client (a
// *webpush.Client) before its first send.
var Install func(client any, h Hooks)
