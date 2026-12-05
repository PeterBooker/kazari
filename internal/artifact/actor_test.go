package artifact_test

import (
	"errors"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
)

func TestActorOperator(t *testing.T) {
	tests := []struct {
		source string
		want   bool
	}{
		{auth.SourceAdminToken, true},
		{auth.SourceLocal, true},
		{auth.SourceAPIKey, false},
		{auth.SourceOAuth, false},
		{"", false},
	}
	for _, tt := range tests {
		if got := artifact.ActorOf(auth.Principal{Handle: "admin", Admin: true, Source: tt.source}).Operator; got != tt.want {
			t.Errorf("ActorOf(source %q).Operator = %v, want %v", tt.source, got, tt.want)
		}
	}
}

func TestActorCredential(t *testing.T) {
	tests := []struct {
		p    auth.Principal
		want string
	}{
		{auth.Principal{Handle: "alice", Source: auth.SourceAPIKey, KeyID: "kzk_abc123"}, "api_key:kzk_abc123"},
		{auth.Principal{Handle: "alice", Source: auth.SourceOAuth, KeyID: "oauth:42"}, "oauth:42"},
		{auth.Principal{Handle: "alice", Source: auth.SourceOAuth, KeyID: "grant-7"}, "oauth:grant-7"},
		{auth.Principal{Handle: "admin", Admin: true, Source: auth.SourceAdminToken}, "admin_token"},
		{auth.Principal{Handle: "alice"}, ""},
	}
	for _, tt := range tests {
		a := artifact.ActorOf(tt.p)
		if a.Credential != tt.want || a.Handle != tt.p.Handle || a.Admin != tt.p.Admin {
			t.Errorf("ActorOf(%+v) = %+v, want credential %q", tt.p, a, tt.want)
		}
	}
}

func TestActorCanDelete(t *testing.T) {
	tests := []struct {
		p    auth.Principal
		want bool
	}{
		{auth.Principal{Handle: "alice", Scopes: auth.MemberScopes}, true},
		{auth.Principal{Handle: "alice", Scopes: []string{auth.ScopeRead, auth.ScopeWrite}}, false},
		{auth.Principal{Handle: "root", Admin: true}, true},
	}
	for _, tt := range tests {
		if got := artifact.ActorOf(tt.p).CanDelete; got != tt.want {
			t.Errorf("ActorOf(%+v).CanDelete = %v, want %v", tt.p, got, tt.want)
		}
	}
}

func TestRequireShare(t *testing.T) {
	tests := []struct {
		name       string
		p          auth.Principal
		visibility string
		err        error
	}{
		{name: "no visibility named", p: auth.Principal{Scopes: []string{auth.ScopeWrite}}, visibility: ""},
		{name: "with the scope", p: auth.Principal{Scopes: []string{auth.ScopeWrite, auth.ScopeShare}}, visibility: "public"},
		{name: "an admin", p: auth.Principal{Admin: true}, visibility: "members"},
		{name: "without the scope", p: auth.Principal{Scopes: []string{auth.ScopeWrite}}, visibility: "public", err: artifact.ErrForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := artifact.RequireShare(tt.p, tt.visibility); !errors.Is(err, tt.err) {
				t.Errorf("RequireShare(%+v, %q) = %v, want %v", tt.p, tt.visibility, err, tt.err)
			}
		})
	}
}
