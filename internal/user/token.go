package user

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
)

// TokenSealer encrypts the refresh tokens of the identity provider for the
// store, so that the database and its backups hold nothing the provider
// would take: AES-256-GCM under a key derived from a secret that is kept
// outside both, and from what the tokens are for, so that one sealed for
// another provider or client does not open. A nil TokenSealer seals nothing
// and opens nothing.
type TokenSealer struct {
	aead cipher.AEAD
}

// tokenKeyInfo binds the derived key to its use.
const tokenKeyInfo = "kazari identity refresh token v1"

// NewTokenSealer returns the sealer for key, or nil for an empty key. A
// token it seals opens only under the same key and the same bound values,
// in order: the issuer and the client id the token was issued for.
func NewTokenSealer(key string, bound ...string) *TokenSealer {
	if key == "" {
		return nil
	}
	var info strings.Builder
	info.WriteString(tokenKeyInfo)
	for _, b := range bound {
		// The length keeps two lists from running into the same text.
		fmt.Fprintf(&info, "\x00%d:%s", len(b), b)
	}
	derived, err := hkdf.Key(sha256.New, []byte(key), nil, info.String(), 32)
	if err != nil {
		panic(err) // only a key longer than HKDF can derive fails
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		panic(err) // a 32-byte key is AES-256's
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err) // AES has GCM's block size
	}
	return &TokenSealer{aead: aead}
}

// Seal returns token encrypted under a fresh nonce, as text; "" for an
// empty token, and for any token without a key.
func (t *TokenSealer) Seal(token string) string {
	if t == nil || token == "" {
		return ""
	}
	nonce := make([]byte, t.aead.NonceSize())
	rand.Read(nonce) // never fails
	return base64.RawURLEncoding.EncodeToString(t.aead.Seal(nonce, nonce, []byte(token), nil))
}

// Open returns the token Seal encrypted, and false for anything else: text
// Seal did not make, or made under another key or for other bound values.
func (t *TokenSealer) Open(sealed string) (string, bool) {
	if t == nil {
		return "", false
	}
	b, err := base64.RawURLEncoding.DecodeString(sealed)
	n := t.aead.NonceSize()
	if err != nil || len(b) < n {
		return "", false
	}
	token, err := t.aead.Open(nil, b[:n], b[n:], nil)
	if err != nil || len(token) == 0 {
		return "", false
	}
	return string(token), true
}
