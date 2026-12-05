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

func FuzzCleanRef(f *testing.F) {
	for _, ref := range []string{
		"refs/heads/main", " refs/tags/v* ", "refs/*", "refs/heads/*/x", "refs/heads/**", "main", "refs/", "refs/heads/a b", "", "*", "refs/\x00",
	} {
		f.Add(ref, "refs/heads/main")
	}
	f.Fuzz(func(t *testing.T, in, job string) {
		ref, err := publisher.CleanRef(in)
		if err != nil {
			return
		}
		if again, err := publisher.CleanRef(ref); err != nil || again != ref {
			t.Errorf("CleanRef(%q) = %q, %v; want %q again", ref, again, err, ref)
		}
		if ref == "" {
			return
		}
		if !strings.HasPrefix(ref, "refs/") || strings.Contains(strings.TrimSuffix(ref, "*"), "*") {
			t.Errorf("CleanRef(%q) = %q, want a full ref or the start of one ending in *", in, ref)
		}
		one := []publisher.Publisher{{ID: 1, Ref: ref}}
		prefix, glob := strings.CutSuffix(ref, "*")
		if _, ok := publisher.Pick(one, prefix+job, ""); glob && !ok {
			t.Errorf("the ref %q does not admit %q", ref, prefix+job)
		}
		if _, ok := publisher.Pick(one, job, ""); ok != (glob && strings.HasPrefix(job, prefix) || !glob && job == ref) {
			t.Errorf("the ref %q admits %q: %v", ref, job, ok)
		}
	})
}
