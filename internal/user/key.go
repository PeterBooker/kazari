package user

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	prefixBytes = 5  // 40 bits encode to exactly 8 characters
	secretBytes = 32 // 256 bits encode to 52 characters

	PrefixLen = 8
	SecretLen = 52
	KeyLen    = len(KeyPrefix) + PrefixLen + 1 + SecretLen
)

var keyEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

func newKey() (key, prefix string, err error) {
	var b [prefixBytes + secretBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", fmt.Errorf("user: generate key: %w", err)
	}
	prefix = keyEncoding.EncodeToString(b[:prefixBytes])
	secret := keyEncoding.EncodeToString(b[prefixBytes:])
	return KeyPrefix + prefix + "_" + secret, prefix, nil
}

// ok is false unless token is exactly kzk_<prefix>_<secret>.
func ParseKey(token string) (prefix, secret string, ok bool) {
	rest, found := strings.CutPrefix(token, KeyPrefix)
	if !found {
		return "", "", false
	}
	prefix, secret, found = strings.Cut(rest, "_")
	if !found || len(prefix) != PrefixLen || len(secret) != SecretLen ||
		!isBase32(prefix) || !isBase32(secret) {
		return "", "", false
	}
	return prefix, secret, true
}

func isBase32(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}

func HashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
