package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
)

// The body's shape (RFC 8291 over RFC 8188's aes128gcm, one record).
// Every message is padded to the same length, so the push service learns
// nothing from it: a record of Padded bytes (payload, the 0x02 delimiter,
// zeros), sealed, behind the 86-byte header.
const (
	saltLen    = 16
	headerLen  = saltLen + 4 + 1 + pointLen // salt, rs, idlen, keyid
	tagLen     = 16
	recordSize = 4096 // rs: larger than the one record, so it is the last

	// Padded is the record's plaintext length: payload, delimiter, padding.
	Padded = 3072
	// MaxPayload is the largest payload Send takes.
	MaxPayload = Padded - 1
	// BodySize is every body's length, under RFC 8030's 4,096 a push
	// service must accept.
	BodySize = headerLen + Padded + tagLen
)

const (
	keyInfo   = "WebPush: info\x00"
	cekInfo   = "Content-Encoding: aes128gcm\x00"
	nonceInfo = "Content-Encoding: nonce\x00"
	delimiter = 0x02 // RFC 8188: the last record's
)

// encrypt seals payload for ua (the subscription's p256dh) and its auth
// secret: RFC 8291 section 3.4's key derivation, one aes128gcm record of
// payload || 0x02 || padTo-len(payload)-1 zeros, behind the header salt ||
// rs || idlen || as_public. as and salt are fresh per message (Send); the
// RFC's example injects its own.
func encrypt(payload []byte, ua *ecdh.PublicKey, auth []byte, as *ecdh.PrivateKey, salt []byte, padTo int) ([]byte, error) {
	if len(salt) != saltLen || len(auth) != authLen || len(payload)+1 > padTo || padTo+tagLen > recordSize {
		return nil, errors.New("webpush: encrypt: bad lengths")
	}
	k, err := derive(ua, auth, as, salt)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k.cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	record := make([]byte, padTo) // zeros after the delimiter
	copy(record, payload)
	record[len(payload)] = delimiter

	out := make([]byte, headerLen, headerLen+padTo+tagLen)
	copy(out, salt)
	binary.BigEndian.PutUint32(out[saltLen:], recordSize)
	out[saltLen+4] = pointLen
	copy(out[saltLen+5:], as.PublicKey().Bytes())
	// One record, sequence number 0: the nonce is used as derived.
	return gcm.Seal(out, k.nonce, record, nil), nil
}

// derived are RFC 8291's intermediates, each named as the RFC names it
// (its appendix A lists them all).
type derived struct {
	secret, prkKey, keyInfo, ikm, prk, cek, nonce []byte
}

// derive is RFC 8291 section 3.4 and RFC 8188 section 2.2.
func derive(ua *ecdh.PublicKey, auth []byte, as *ecdh.PrivateKey, salt []byte) (derived, error) {
	var k derived
	var err error
	if k.secret, err = as.ECDH(ua); err != nil {
		return k, err
	}
	if k.prkKey, err = hkdf.Extract(sha256.New, k.secret, auth); err != nil {
		return k, err
	}
	k.keyInfo = make([]byte, 0, len(keyInfo)+2*pointLen)
	k.keyInfo = append(append(append(k.keyInfo, keyInfo...), ua.Bytes()...), as.PublicKey().Bytes()...)
	if k.ikm, err = hkdf.Expand(sha256.New, k.prkKey, string(k.keyInfo), 32); err != nil {
		return k, err
	}
	if k.prk, err = hkdf.Extract(sha256.New, k.ikm, salt); err != nil {
		return k, err
	}
	if k.cek, err = hkdf.Expand(sha256.New, k.prk, cekInfo, 16); err != nil {
		return k, err
	}
	k.nonce, err = hkdf.Expand(sha256.New, k.prk, nonceInfo, 12)
	return k, err
}

// seal is encrypt with a fresh sender key and salt, padded to Padded.
func seal(payload []byte, s Subscription) ([]byte, error) {
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	p := s.part()
	return encrypt(payload, p.key, p.secret[:], as, salt, Padded)
}
