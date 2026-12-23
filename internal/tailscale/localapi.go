// Package tailscale is the little of tailscaled's LocalAPI pneu uses: who
// this node is, who is behind a tailnet address (docs/client.md,
// "Tailscale as the second check"), and this node's HTTPS certificate
// (docs/phone.md, "The certificate"). Stdlib HTTP over tailscaled's unix
// socket, at its fixed path only.
package tailscale

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// SocketPath is tailscaled's LocalAPI socket. Fixed, never from the
// environment: whatever answers here vouches for peers, so it must be
// root's (checked before each call).
const SocketPath = "/var/run/tailscale/tailscaled.sock"

// CallTimeout bounds each LocalAPI call.
const CallTimeout = 2 * time.Second

// maxBody bounds a LocalAPI answer. status?peers=false is a few KiB;
// maxPeersBody, status with every peer (about 1.5 KiB each).
const (
	maxBody      = 1 << 20
	maxPeersBody = 8 << 20
)

// Running is the BackendState of a connected node.
const Running = "Running"

// Status is what pneu reads of /localapi/v0/status.
type Status struct {
	BackendState string
	Self         Self
	// Peer is every other node, keyed by node key; only from StatusPeers.
	Peer map[string]PeerStatus
	// CertDomains are the names this node may hold a certificate for
	// (its ts.net name). Empty says nothing about why: HTTPS certificates
	// off for the tailnet, MagicDNS off, or tailscaled not yet up.
	CertDomains []string
}

// PeerStatus is another node as this one sees it (ipnstate.PeerStatus):
// which node, whether it's connected to the control plane, its own
// addresses, and what `pneu phone add` shows of it. Its owner, tags and
// sharer as status reports them are only a filter; whois is the check.
type PeerStatus struct {
	StableID     string       `json:"ID"`
	Online       bool         // false: control says it's offline
	TailscaleIPs []netip.Addr // its own addresses, v4 and v6
	LastSeen     time.Time    // zero when online or never seen
	HostName     string       // what the device calls itself: every iOS device says "localhost"
	DNSName      string       // its MagicDNS name, "<machine>.<tailnet>.ts.net.": the name the tailnet shows
	OS           string
	UserID       int64
	Tags         []string
	KeyExpiry    *time.Time // nil: the node key doesn't expire
	Expired      bool       // control says the node key has expired
}

// Self is this node.
type Self struct {
	StableID     string       `json:"ID"` // status names the stable ID "ID"; the numeric one is NodeID
	UserID       int64        // the node's owner
	TailscaleIPs []netip.Addr // this node's own addresses, v4 and v6
	KeyExpiry    *time.Time   // nil: the node key doesn't expire
	Expired      bool
}

// WhoIs is /localapi/v0/whois: the node behind an address and its owner.
type WhoIs struct {
	Node        Node
	UserProfile UserProfile
}

// Node is the part of tailcfg.Node the whois predicate reads. Tags and
// Sharer are omitempty on the wire: absent is empty.
type Node struct {
	StableID  string
	Addresses []netip.Prefix // the node's own addresses, as /32 and /128
	Tags      []string
	Sharer    int64 // non-zero: shared in from another tailnet
	User      int64
}

// UserProfile is the node's user; a tagged node's is "tagged-devices".
type UserProfile struct {
	ID        int64
	LoginName string
}

// API is the LocalAPI as pneu uses it; tests use a fake.
type API interface {
	Status(ctx context.Context) (Status, error)
	WhoIs(ctx context.Context, addr netip.AddrPort) (WhoIs, error)
}

// ErrNoSocket: tailscaled isn't there (or isn't root's).
var ErrNoSocket = errors.New("tailscale: no tailscaled socket")

// ErrNoMatch: whois knows no node at the address.
var ErrNoMatch = errors.New("tailscale: no node at that address")

// CertAPI is API with the certificate call: the phone listener's.
type CertAPI interface {
	API
	Cert(ctx context.Context, domain string, minValidity time.Duration) ([]byte, error)
}

// CertTimeout bounds a certificate call: issuing one takes an ACME round
// trip, so it never runs where CallTimeout applies.
const CertTimeout = 2 * time.Minute

// maxCertBody bounds a certificate answer: a key and a chain of a few
// certificates.
const maxCertBody = 64 << 10

// ErrCertDenied: tailscaled refused to hand this user a certificate
// (403, "cert access denied"): only root, the operator, or the user
// TS_PERMIT_CERT_UID names may fetch one.
var ErrCertDenied = errors.New("tailscale: certificate access denied")

// certDomainRE is a lowercase DNS name under ts.net, the only kind of name
// tailscaled issues for: at least a machine and a tailnet label.
var certDomainRE = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.){2,}ts\.net$`)

// ValidCertDomain reports whether d can be asked for: a lowercase
// <machine>.<tailnet>.ts.net name of at most 253 bytes. It goes into the
// request's path, so nothing else is ever sent.
func ValidCertDomain(d string) bool {
	return len(d) <= 253 && certDomainRE.MatchString(d)
}

// Local talks to tailscaled on SocketPath.
type Local struct {
	path  string // SocketPath outside tests
	owner int    // uid the socket must belong to: root outside tests
	hc    *http.Client
	// within bounds a call: context.WithTimeout outside tests.
	within func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// NewLocal is the LocalAPI client on the fixed socket.
func NewLocal() *Local { return newLocal(SocketPath, 0) }

func newLocal(path string, owner int) *Local {
	l := &Local{path: path, owner: owner, within: context.WithTimeout}
	l.hc = &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				if err := l.checkSocket(); err != nil {
					return nil, err
				}
				var d net.Dialer
				return d.DialContext(ctx, "unix", l.path)
			},
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return l
}

// checkSocket insists the path is a socket owned by the expected uid, via
// Lstat so a symlink is seen as one.
func (l *Local) checkSocket() error {
	fi, err := os.Lstat(l.path)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNoSocket, err)
	}
	if fi.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%w: %s is %v, not a socket", ErrNoSocket, l.path, fi.Mode().Type())
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != l.owner {
		return fmt.Errorf("%w: %s isn't owned by uid %d", ErrNoSocket, l.path, l.owner)
	}
	return nil
}

// Status is this node's backend state and identity (no peers).
func (l *Local) Status(ctx context.Context) (Status, error) {
	var st Status
	err := l.get(ctx, "/localapi/v0/status?peers=false", &st)
	return st, err
}

// StatusPeers is Status with every peer (the client resolves its server's
// current address from it, by StableID: never MagicDNS).
func (l *Local) StatusPeers(ctx context.Context) (Status, error) {
	var st Status
	err := l.getMax(ctx, "/localapi/v0/status?peers=true", &st, maxPeersBody)
	return st, err
}

// WhoIs asks who is behind addr.
func (l *Local) WhoIs(ctx context.Context, addr netip.AddrPort) (WhoIs, error) {
	var w WhoIs
	err := l.get(ctx, "/localapi/v0/whois?addr="+url.QueryEscape(addr.String()), &w)
	return w, err
}

// Cert asks tailscaled for this node's certificate and key for domain,
// valid for at least minValidity, as the PEM blocks it answers: the key
// and the chain, unchecked here (the caller validates them). It can take an ACME
// round trip, so it has CertTimeout, not CallTimeout. ErrCertDenied when
// tailscaled refuses this user.
func (l *Local) Cert(ctx context.Context, domain string, minValidity time.Duration) ([]byte, error) {
	if !ValidCertDomain(domain) {
		return nil, fmt.Errorf("tailscale: %q isn't a ts.net name", domain)
	}
	if minValidity < 0 || minValidity > 90*24*time.Hour {
		return nil, errors.New("tailscale: min validity out of bounds")
	}
	path := "/localapi/v0/cert/" + domain + "?type=pair&min_validity=" + url.QueryEscape(minValidity.String())
	return l.call(ctx, CertTimeout, path, maxCertBody)
}

func (l *Local) get(ctx context.Context, path string, v any) error {
	return l.getMax(ctx, path, v, maxBody)
}

func (l *Local) getMax(ctx context.Context, path string, v any, maxBody int) error {
	b, err := l.call(ctx, CallTimeout, path, maxBody)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("tailscale: %s: %w", path, err)
	}
	return nil
}

// call GETs path within timeout and returns the body of a 200, at most
// maxBody bytes.
func (l *Local) call(ctx context.Context, timeout time.Duration, path string, maxBody int) ([]byte, error) {
	ctx, cancel := l.within(ctx, timeout)
	defer cancel()
	// tailscaled refuses any other Host (DNS rebinding of its HTTP side).
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://local-tailscaled.sock"+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Sec-Tailscale", "localapi")
	resp, err := l.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tailscale: %w", err)
	}
	defer resp.Body.Close()
	body := io.LimitReader(resp.Body, int64(maxBody)+1)
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrNoMatch
	case resp.StatusCode == http.StatusForbidden && strings.HasPrefix(path, "/localapi/v0/cert/"):
		return nil, ErrCertDenied
	case resp.StatusCode != http.StatusOK:
		// The path only: a certificate path names the domain, never more.
		return nil, fmt.Errorf("tailscale: %s: HTTP %d", strings.SplitN(path, "?", 2)[0], resp.StatusCode)
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return nil, fmt.Errorf("tailscale: %w", err)
	}
	if len(b) > maxBody {
		return nil, fmt.Errorf("tailscale: %s: answer over %d bytes", strings.SplitN(path, "?", 2)[0], maxBody)
	}
	return b, nil
}
