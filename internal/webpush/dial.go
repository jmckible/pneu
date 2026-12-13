package webpush

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"syscall"
	"time"
)

// errAddress: the push host resolved to an address that isn't public, or
// a dial reached for one. errHost: a dial for anything but a push host on
// 443, which nothing in this package asks for.
var (
	errAddress = errors.New("webpush: not a public address")
	errHost    = errors.New("webpush: not a push host")
)

// notPublic are the special-purpose ranges inside what netip calls
// global unicast (IANA's special-purpose registries): the tailnet's
// CGNAT range, the documentation, benchmarking and reserved blocks, and
// in IPv6 the prefixes that embed or translate to an IPv4 address
// (6to4, Teredo inside 2001::/23, NAT64), which could reach a private
// one.
var notPublic = func() []netip.Prefix {
	var ps []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8",       // "this network"
		"100.64.0.0/10",   // shared address space: the tailnet's addresses
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // documentation
		"192.88.99.0/24",  // 6to4 relay anycast
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"240.0.0.0/4",     // reserved, and the broadcast address
		"2001::/23",       // IETF protocol assignments: Teredo, ORCHID, ...
		"2001:db8::/32",   // documentation
		"2002::/16",       // 6to4
		"3fff::/20",       // documentation
	} {
		ps = append(ps, netip.MustParsePrefix(s))
	}
	return ps
}()

// globalV6 is IPv6's global unicast allocation; nothing outside it
// (unique local, link-local, NAT64's 64:ff9b::/96, discard, multicast,
// the IPv4-compatible and -mapped forms) is public.
var globalV6 = netip.MustParsePrefix("2000::/3")

// publicAddr reports whether a is an address the sender may connect to:
// public unicast, never loopback, private, link-local, multicast,
// unspecified, the tailnet's range, or a special-purpose block. An
// IPv4-mapped IPv6 address is judged as the IPv4 address it is; a zone
// is refused.
func publicAddr(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" {
		return false
	}
	a = a.Unmap()
	if a.Is6() && !globalV6.Contains(a) {
		return false
	}
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() ||
		a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// pushPort is the only port pneu connects to.
const pushPort = 443

// dialer resolves a push host, refuses the whole dial if any address it
// was given isn't public, and connects to the checked addresses only
// (pinned: nothing resolves again between the check and the connect).
// The connect's Control checks the socket's address once more.
type dialer struct {
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	connect func(ctx context.Context, network, addr string) (net.Conn, error)
}

func newDialer() *dialer {
	nd := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: controlPublic}
	return &dialer{
		resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		connect: nd.DialContext,
	}
}

// controlPublic runs on the socket before it connects: the address the
// kernel is about to be handed must be public, port 443.
func controlPublic(network, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || ap.Port() != pushPort || !publicAddr(ap.Addr()) {
		return errAddress
	}
	return nil
}

// DialContext is the transport's: addr is host:port as the transport
// asks for it, built from a validated endpoint.
func (d *dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port != "443" || !allowedHost(host) {
		return nil, errHost
	}
	addrs, err := d.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, errors.New("webpush: no address")
	}
	for _, a := range addrs {
		if !publicAddr(a) {
			return nil, errAddress // one wrong answer and the resolver isn't trusted at all
		}
	}
	var last error
	for _, a := range addrs {
		c, err := d.connect(ctx, network, netip.AddrPortFrom(a.Unmap(), pushPort).String())
		if err == nil {
			return c, nil
		}
		if errors.Is(err, errAddress) {
			return nil, err
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}
