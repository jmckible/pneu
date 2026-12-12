package phone

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"time"
)

// The certificate's refresh (docs/phone.md, "The certificate"): asked for
// again daily and whenever the leaf has under RefreshBelow left, each ask
// bounded by tailscale.CertTimeout; after a failure, again after a backoff
// from BackoffMin doubling to BackoffMax.
const (
	RefreshEvery = 24 * time.Hour
	RefreshBelow = 14 * 24 * time.Hour
	BackoffMin   = time.Minute
	BackoffMax   = 24 * time.Hour
	// MinValidity is what the ask names: tailscaled renews a pair with less
	// left than this before answering.
	MinValidity = RefreshBelow
)

// errCertInvalid is a pair that fails ParsePair.
var errCertInvalid = errors.New("phone: certificate invalid")

// Pair is a validated certificate for the listener.
type Pair struct {
	Cert     tls.Certificate
	Domain   string
	NotAfter time.Time
}

// ParsePair validates a type=pair answer for domain at now: PEM blocks
// only, exactly one private key, which matches the leaf; the leaf's only
// DNS name is domain, and it names no IP, email or URI; the chain parses
// (the leaf first); now is inside the leaf's validity. The blocks may come
// in either order (recalled: key first). Anything else is errCertInvalid.
func ParsePair(b []byte, domain string, now time.Time) (Pair, error) {
	bad := func(why string) (Pair, error) { return Pair{}, fmt.Errorf("%w: %s", errCertInvalid, why) }
	var keyDER []byte
	var chain [][]byte
	rest := b
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		if len(blk.Headers) != 0 {
			return bad("a PEM block with headers")
		}
		switch blk.Type {
		case "CERTIFICATE":
			chain = append(chain, blk.Bytes)
		case "PRIVATE KEY", "EC PRIVATE KEY", "RSA PRIVATE KEY":
			if keyDER != nil {
				return bad("two private keys")
			}
			keyDER = blk.Bytes
		default:
			return bad("a PEM block of another type")
		}
	}
	if len(bytesTrim(rest)) != 0 {
		return bad("bytes outside PEM blocks")
	}
	if keyDER == nil || len(chain) == 0 {
		return bad("no key or no certificate")
	}
	var certs []*x509.Certificate
	for _, der := range chain {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return bad("a certificate doesn't parse")
		}
		certs = append(certs, c)
	}
	leaf := certs[0]
	if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != domain || len(leaf.IPAddresses) != 0 ||
		len(leaf.EmailAddresses) != 0 || len(leaf.URIs) != 0 {
		return bad("the leaf isn't for exactly the name")
	}
	if leaf.IsCA {
		return bad("the leaf is a CA")
	}
	for i := 1; i < len(certs); i++ {
		if err := certs[i-1].CheckSignatureFrom(certs[i]); err != nil {
			return bad("the chain doesn't chain")
		}
	}
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return bad("outside its validity")
	}
	key, err := parseKey(keyDER)
	if err != nil {
		return bad("the key doesn't parse")
	}
	pub, ok := key.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(leaf.PublicKey) {
		return bad("the key isn't the leaf's")
	}
	return Pair{
		Cert:     tls.Certificate{Certificate: chain, PrivateKey: key, Leaf: leaf},
		Domain:   domain,
		NotAfter: leaf.NotAfter,
	}, nil
}

func bytesTrim(b []byte) []byte {
	for len(b) > 0 && (b[0] == '\n' || b[0] == '\r' || b[0] == ' ' || b[0] == '\t') {
		b = b[1:]
	}
	return b
}

// parseKey reads a PKCS#8, SEC 1 or PKCS#1 private key.
func parseKey(der []byte) (crypto.Signer, error) {
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		switch k := k.(type) {
		case *ecdsa.PrivateKey:
			return k, nil
		case *rsa.PrivateKey:
			return k, nil
		case ed25519.PrivateKey:
			return k, nil
		}
		return nil, errors.New("unknown key type")
	}
	if k, err := x509.ParseECPrivateKey(der); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return k, nil
	}
	return nil, errors.New("no key")
}
