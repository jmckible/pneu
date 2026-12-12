// Package tailscaletest is a fake tailscaled for tests: status, whois and
// the certificate call in memory, with failure injection, and a CA that
// issues certificate pairs shaped as tailscaled answers them. Tests never
// ask the real tailscaled, least of all for a certificate (that would
// publish a name to Certificate Transparency).
package tailscaletest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jmckible/pneu/internal/tailscale"
)

// Fake is tailscaled. Its zero value is not usable; New is.
type Fake struct {
	mu        sync.Mutex
	state     string
	self      tailscale.Self
	peers     map[string]tailscale.PeerStatus
	domains   []string
	statusErr error
	nodes     map[netip.Addr]tailscale.WhoIs
	whois     func(ctx context.Context, addr netip.AddrPort) (tailscale.WhoIs, error)
	cert      func(ctx context.Context, domain string, minValidity time.Duration) ([]byte, error)

	WhoisCalls atomic.Int32
	CertCalls  atomic.Int32
}

// New is a Running node with self as its identity, no peers, no
// certificate names, and no certificate to give.
func New(self tailscale.Self) *Fake {
	return &Fake{state: tailscale.Running, self: self, peers: map[string]tailscale.PeerStatus{}, nodes: map[netip.Addr]tailscale.WhoIs{}}
}

var _ tailscale.CertAPI = (*Fake)(nil)

func (f *Fake) Status(context.Context) (tailscale.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusErr != nil {
		return tailscale.Status{}, f.statusErr
	}
	return tailscale.Status{BackendState: f.state, Self: f.self, CertDomains: append([]string(nil), f.domains...)}, nil
}

// StatusPeers is Status with the peers.
func (f *Fake) StatusPeers(ctx context.Context) (tailscale.Status, error) {
	st, err := f.Status(ctx)
	if err != nil {
		return st, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	st.Peer = map[string]tailscale.PeerStatus{}
	for k, p := range f.peers {
		st.Peer[k] = p
	}
	return st, nil
}

// WhoIs answers from SetWhois when set, else the node added at the
// address, else ErrNoMatch.
func (f *Fake) WhoIs(ctx context.Context, addr netip.AddrPort) (tailscale.WhoIs, error) {
	f.WhoisCalls.Add(1)
	f.mu.Lock()
	h := f.whois
	w, ok := f.nodes[addr.Addr().Unmap()]
	f.mu.Unlock()
	if h != nil {
		return h(ctx, addr)
	}
	if !ok {
		return tailscale.WhoIs{}, tailscale.ErrNoMatch
	}
	return w, nil
}

// Cert answers from SetCert; without one, tailscaled's refusal.
func (f *Fake) Cert(ctx context.Context, domain string, minValidity time.Duration) ([]byte, error) {
	f.CertCalls.Add(1)
	f.mu.Lock()
	h := f.cert
	f.mu.Unlock()
	if h == nil {
		return nil, tailscale.ErrCertDenied
	}
	return h(ctx, domain, minValidity)
}

// SetState sets BackendState.
func (f *Fake) SetState(state string) {
	f.mu.Lock()
	f.state = state
	f.mu.Unlock()
}

// SetIPs sets this node's own addresses.
func (f *Fake) SetIPs(ips ...netip.Addr) {
	f.mu.Lock()
	f.self.TailscaleIPs = append([]netip.Addr(nil), ips...)
	f.mu.Unlock()
}

// SetDomains sets CertDomains.
func (f *Fake) SetDomains(domains ...string) {
	f.mu.Lock()
	f.domains = append([]string(nil), domains...)
	f.mu.Unlock()
}

// SetStatusErr makes Status fail with err (nil: answer again).
func (f *Fake) SetStatusErr(err error) {
	f.mu.Lock()
	f.statusErr = err
	f.mu.Unlock()
}

// AddNode makes whois answer w for addr, and adds the node to the peers
// status lists under key.
func (f *Fake) AddNode(key string, addr netip.Addr, w tailscale.WhoIs, p tailscale.PeerStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[addr.Unmap()] = w
	if p.StableID == "" {
		p.StableID = w.Node.StableID
	}
	if len(p.TailscaleIPs) == 0 {
		p.TailscaleIPs = []netip.Addr{addr}
	}
	f.peers[key] = p
}

// SetWhois answers every whois with h (nil: back to the nodes added).
func (f *Fake) SetWhois(h func(ctx context.Context, addr netip.AddrPort) (tailscale.WhoIs, error)) {
	f.mu.Lock()
	f.whois = h
	f.mu.Unlock()
}

// SetCert answers every certificate call with h (nil: refused).
func (f *Fake) SetCert(h func(ctx context.Context, domain string, minValidity time.Duration) ([]byte, error)) {
	f.mu.Lock()
	f.cert = h
	f.mu.Unlock()
}

// WhoIsFor is a whois answer for an untagged, unshared node of user at
// addr, as tailscaled gives one.
func WhoIsFor(node string, user int64, addr netip.Addr) tailscale.WhoIs {
	return tailscale.WhoIs{
		Node:        tailscale.Node{StableID: node, Addresses: []netip.Prefix{netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen())}, User: user},
		UserProfile: tailscale.UserProfile{ID: user, LoginName: "someone@example.com"},
	}
}

// CA issues certificate pairs: what a real issuer would, for tests.
type CA struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
	der  []byte
}

// NewCA is a fresh self-signed CA.
func NewCA() *CA {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "pneu test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(1, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &CA{key: key, cert: cert, der: der}
}

// Pool trusts this CA alone.
func (ca *CA) Pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.cert)
	return p
}

// Pair is a key and a leaf for names, valid from notBefore to notAfter,
// with the CA's certificate after it: the PEM blocks tailscaled answers to
// type=pair, the key first.
func (ca *CA) Pair(names []string, notBefore, notAfter time.Time) []byte {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		DNSNames:     names,
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		panic(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		panic(err)
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	return append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.der})...)
}

// For is a certificate function answering pairs for any domain, valid for
// validity from now.
func (ca *CA) For(validity time.Duration) func(context.Context, string, time.Duration) ([]byte, error) {
	return func(_ context.Context, domain string, _ time.Duration) ([]byte, error) {
		now := time.Now()
		return ca.Pair([]string{domain}, now.Add(-time.Minute), now.Add(validity)), nil
	}
}
