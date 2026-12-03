package publisher_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/publisher"
)

func FuzzUnverifiedIssuer(f *testing.F) {
	payload := func(s string) string { return "e30." + base64.RawURLEncoding.EncodeToString([]byte(s)) + ".c2ln" }
	for _, token := range []string{
		payload(`{"iss":"https://token.actions.githubusercontent.com","aud":"x"}`), payload(`{"iss":""}`), payload(`{"iss":7}`),
		payload(`[]`), payload(`{"iss":"a","iss":"b"}`), "a.b", "a.b.c.d", "..", "e30.e30=.c2ln", "",
	} {
		f.Add(token)
	}
	f.Fuzz(func(t *testing.T, token string) {
		issuer, ok := publisher.UnverifiedIssuer(token)
		if ok != (issuer != "") {
			t.Errorf("UnverifiedIssuer(%q) = %q, %v", token, issuer, ok)
		}
		if ok && strings.Count(token, ".") != 2 {
			t.Errorf("UnverifiedIssuer(%q) read an issuer from what is no compact token", token)
		}
	})
}
