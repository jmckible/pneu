package webpush

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"testing"
)

// rfc8291 is RFC 8291's example (section 5 and appendix A), every value
// as the RFC prints it, base64url without padding.
var rfc8291 = struct {
	plaintext, asPublic, asPrivate, uaPublic, uaPrivate, salt, auth       string
	ecdhSecret, prkKey, keyInfo, ikm, prk, cekInfo, cek, nonceInfo, nonce string
	header, padded, ciphertext, message                                   string
}{
	plaintext:  "V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0byBiZSBhIHdhdGVybWVsb24",
	asPublic:   "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8",
	asPrivate:  "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw",
	uaPublic:   "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4",
	uaPrivate:  "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94",
	salt:       "DGv6ra1nlYgDCS1FRnbzlw",
	auth:       "BTBZMqHH6r4Tts7J_aSIgg",
	ecdhSecret: "kyrL1jIIOHEzg3sM2ZWRHDRB62YACZhhSlknJ672kSs",
	prkKey:     "Snr3JMxaHVDXHWJn5wdC52WjpCtd2EIEGBykDcZW32k",
	keyInfo:    "V2ViUHVzaDogaW5mbwAEJXGyvs3942BVGq8e0PTNNmwRzr5VX4m8t7GGpTM5FzFo7OLr4BhZe9MEebhuPI-OztV3ylkYfpJGmQ22ggCLDgT-M_SrDepxkU21WCP3O1SUj0EwbZIHMtu5pZpTKGSCIA5Zent7wmC6HCJ5mFgJkuk5cwAvMBKiiujwa7t45ewP",
	ikm:        "S4lYMb_L0FxCeq0WhDx813KgSYqU26kOyzWUdsXYyrg",
	prk:        "09_eUZGrsvxChDCGRCdkLiDXrReGOEVeSCdCcPBSJSc",
	cekInfo:    "Q29udGVudC1FbmNvZGluZzogYWVzMTI4Z2NtAA",
	cek:        "oIhVW04MRdy2XN9CiKLxTg",
	nonceInfo:  "Q29udGVudC1FbmNvZGluZzogbm9uY2UA",
	nonce:      "4h_95klXJ5E_qnoN",
	header:     "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8",
	padded:     "V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0byBiZSBhIHdhdGVybWVsb24C",
	ciphertext: "8pfeW0KbunFT06SuDKoJH9Ql87S1QUrdirN6GcG7sFz1y1sqLgVi1VhjVkHsUoEsbI_0LpXMuGvnzQ",
	message:    "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN",
}

func unb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		t.Fatalf("bad base64url in the vector: %v", err)
	}
	return b
}

// TestRFC8291Example reproduces RFC 8291's example byte for byte: the
// sender key and salt injected, no padding (as the example has none),
// every intermediate the appendix names, and the whole message.
func TestRFC8291Example(t *testing.T) {
	v := rfc8291
	as, err := ecdh.P256().NewPrivateKey(unb64(t, v.asPrivate))
	if err != nil {
		t.Fatal(err)
	}
	ua, err := ecdh.P256().NewPrivateKey(unb64(t, v.uaPrivate))
	if err != nil {
		t.Fatal(err)
	}
	// The keys the RFC prints are the ones its private keys make.
	if b64(as.PublicKey().Bytes()) != v.asPublic || b64(ua.PublicKey().Bytes()) != v.uaPublic {
		t.Fatal("the vector's public keys don't follow from its private keys")
	}
	// The subscription as a browser would hand it over parses.
	s, err := ParseSubscription("https://web.push.apple.com/example", v.uaPublic, v.auth)
	if err != nil {
		t.Fatal(err)
	}
	plaintext := unb64(t, v.plaintext)
	if string(plaintext) != "When I grow up, I want to be a watermelon" {
		t.Fatal("plaintext")
	}

	k, err := derive(s.part().key, s.part().secret[:], as, unb64(t, v.salt))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name      string
		got, want []byte
	}{
		{"ecdh_secret", k.secret, unb64(t, v.ecdhSecret)},
		{"PRK_key", k.prkKey, unb64(t, v.prkKey)},
		{"key_info", k.keyInfo, unb64(t, v.keyInfo)},
		{"IKM", k.ikm, unb64(t, v.ikm)},
		{"PRK", k.prk, unb64(t, v.prk)},
		{"cek_info", []byte(cekInfo), unb64(t, v.cekInfo)},
		{"CEK", k.cek, unb64(t, v.cek)},
		{"nonce_info", []byte(nonceInfo), unb64(t, v.nonceInfo)},
		{"NONCE", k.nonce, unb64(t, v.nonce)},
	} {
		if !bytes.Equal(c.got, c.want) {
			t.Errorf("%s differs from RFC 8291's", c.name)
		}
	}

	body, err := encrypt(plaintext, s.part().key, s.part().secret[:], as, unb64(t, v.salt), len(plaintext)+1)
	if err != nil {
		t.Fatal(err)
	}
	if got := b64(body[:headerLen]); got != v.header {
		t.Errorf("header differs from RFC 8291's")
	}
	if got := b64(body[headerLen:]); got != v.ciphertext {
		t.Errorf("ciphertext differs from RFC 8291's")
	}
	if got := b64(body); got != v.message {
		t.Errorf("message differs from RFC 8291's")
	}

	// And it opens, from the user agent's side, to the padded plaintext.
	blk, _ := aes.NewCipher(unb64(t, v.cek))
	gcm, _ := cipher.NewGCM(blk)
	pt, err := gcm.Open(nil, unb64(t, v.nonce), body[headerLen:], nil)
	if err != nil || b64(pt) != v.padded {
		t.Fatal("the record doesn't open to the RFC's padded plaintext")
	}
}

// open is a receiver for the padding tests: one record, its delimiter,
// its zeros.
func open(t *testing.T, body []byte, ua *ecdh.PrivateKey, auth []byte) (payload []byte, zeros int) {
	t.Helper()
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), body[20]
	if rs != recordSize || idlen != 65 {
		t.Fatalf("rs %d idlen %d", rs, idlen)
	}
	as, err := ecdh.P256().NewPublicKey(body[21:86])
	if err != nil {
		t.Fatal(err)
	}
	secret, err := ua.ECDH(as)
	if err != nil {
		t.Fatal(err)
	}
	// The receiving side's derivation, written apart from derive.
	info := append([]byte("WebPush: info\x00"), ua.PublicKey().Bytes()...)
	info = append(info, as.Bytes()...)
	ikm, _ := hkdf.Key(sha256.New, secret, auth, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	blk, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(blk)
	pt, err := gcm.Open(nil, nonce, body[86:], nil)
	if err != nil {
		t.Fatal("record doesn't open")
	}
	end := len(pt) - 1
	for end >= 0 && pt[end] == 0 {
		end--
	}
	if end < 0 || pt[end] != delimiter {
		t.Fatal("no delimiter")
	}
	return pt[:end], len(pt) - end - 1
}

func TestPadding(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	s, err := ParseSubscription("https://web.push.apple.com/x", b64(ua.PublicKey().Bytes()), b64(auth))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 1, 100, MaxPayload} {
		payload := bytes.Repeat([]byte{'a'}, n)
		body, err := seal(payload, s)
		if err != nil {
			t.Fatal(err)
		}
		if len(body) != BodySize {
			t.Fatalf("payload %d: body %d bytes, want every body %d", n, len(body), BodySize)
		}
		got, zeros := open(t, body, ua, auth)
		if !bytes.Equal(got, payload) || zeros != Padded-n-1 {
			t.Fatalf("payload %d: got %d bytes and %d zeros", n, len(got), zeros)
		}
	}
	if _, err := seal(make([]byte, MaxPayload+1), s); err == nil {
		t.Fatal("a payload over MaxPayload was sealed")
	}
	// Fresh sender key and salt every time.
	a, _ := seal([]byte("x"), s)
	b, _ := seal([]byte("x"), s)
	if bytes.Equal(a[:16], b[:16]) || bytes.Equal(a[21:86], b[21:86]) {
		t.Fatal("salt or sender key reused")
	}
	if BodySize > 4096 {
		t.Fatal("bodies over RFC 8030's 4096")
	}
}
