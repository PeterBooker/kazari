package user_test

import (
	"testing"

	"github.com/PeterBooker/kazari/internal/user"
)

func TestTokenSealer(t *testing.T) {
	s := user.NewTokenSealer(tokenKey, issuer, clientID)
	const token = "0AXoA-refresh_token"
	sealed := s.Seal(token)
	if sealed == "" || sealed == token {
		t.Fatalf("Seal(%q) = %q, want it encrypted", token, sealed)
	}
	if got, ok := s.Open(sealed); !ok || got != token {
		t.Errorf("Open(Seal(%q)) = %q, %v; want the token", token, got, ok)
	}
	if again := s.Seal(token); again == sealed {
		t.Errorf("Seal(%q) twice = %q both times, want a nonce of its own for each", token, sealed)
	}

	// Text that Seal did not make under this key opens for nobody.
	tampered := []byte(sealed)
	// The first character: the low bits of the last one are padding, which decodes the same.
	tampered[0] ^= 1
	refused := []struct {
		name   string
		sealer *user.TokenSealer
		sealed string
	}{
		{"another key", user.NewTokenSealer("another-token-key-of-32-chars!!!", issuer, clientID), sealed},
		{"another issuer", user.NewTokenSealer(tokenKey, "https://another.example", clientID), sealed},
		{"another client id", user.NewTokenSealer(tokenKey, issuer, "another-client"), sealed},
		{"the bound values run together", user.NewTokenSealer(tokenKey, issuer+clientID), sealed},
		{"no key", user.NewTokenSealer("", issuer, clientID), sealed},
		{"tampered", s, string(tampered)},
		{"cut short", s, sealed[:8]},
		{"the token itself", s, token},
		{"empty", s, ""},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			if got, ok := tt.sealer.Open(tt.sealed); ok || got != "" {
				t.Errorf("Open(%q) = %q, %v; want nothing", tt.sealed, got, ok)
			}
		})
	}

	// Nothing is kept of an empty token, nor of any token without a key.
	if got := s.Seal(""); got != "" {
		t.Errorf(`Seal("") = %q, want ""`, got)
	}
	if got := user.NewTokenSealer("", issuer, clientID).Seal(token); got != "" {
		t.Errorf("Seal(%q) without a key = %q, want nothing kept", token, got)
	}
}
