package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/user"
)

var oauthT0 = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

func oauthTestDB(t *testing.T) *db.DB {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, h := range []string{"alice", "bob"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO user (handle, role, quota_bytes, created_at) VALUES (?, 'member', 0, ?)`,
			h, oauthT0.UnixNano()); err != nil {
			t.Fatalf("create user %s: %v", h, err)
		}
	}
	return db
}

func oauthTestStores(t *testing.T) *oauth.Store {
	t.Helper()
	ctx := context.Background()
	s := oauth.NewStore(oauthTestDB(t))
	if err := s.UpsertClient(ctx, &oauth.Client{ID: "dcr_test", Name: "Test", RedirectURIs: []string{"https://app.example/cb"}, CreatedAt: oauthT0}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOAuthStoreClient(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t)
	fetched, fresh := oauthT0.Add(time.Minute), oauthT0.Add(time.Hour)
	want := &oauth.Client{ID: "https://client.example/meta.json", Name: "CIMD",
		RedirectURIs: []string{"http://localhost/cb", "http://127.0.0.1/cb"}, CreatedAt: oauthT0, FetchedAt: &fetched, FreshUntil: &fresh}
	if err := s.UpsertClient(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetClient(ctx, want.ID)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetClient (-want +got):\n%s", diff)
	}

	refetched, refresh := oauthT0.Add(2*time.Hour), oauthT0.Add(26*time.Hour)
	update := &oauth.Client{ID: want.ID, Name: "Renamed", RedirectURIs: []string{"https://x.example/cb"},
		CreatedAt: oauthT0.Add(time.Hour), FetchedAt: &refetched, FreshUntil: &refresh}
	if err := s.UpsertClient(ctx, update); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetClient(ctx, want.ID)
	if err != nil {
		t.Fatal(err)
	}
	update.CreatedAt = oauthT0
	if diff := cmp.Diff(update, got); diff != "" {
		t.Errorf("GetClient after upsert (-want +got):\n%s", diff)
	}

	if _, err := s.GetClient(ctx, "nope"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("GetClient(nope) err = %v, want ErrNotFound", err)
	}
}

func TestOAuthStoreRequest(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t)
	want := &oauth.Request{ID: "req1", ClientID: "dcr_test", RedirectURI: "https://app.example/cb",
		Scopes: []string{"artifacts:read", "artifacts:write"}, CodeChallenge: "chal", Resource: "https://mcp.example/",
		ClientState: "cs", Nonce: "n", UpstreamState: "us", UpstreamVerifier: "uv", ExpiresAt: oauthT0.Add(10 * time.Minute)}
	if err := s.CreateRequest(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRequest(ctx, "req1")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetRequest (-want +got):\n%s", diff)
	}

	if err := s.BindRequest(ctx, "req1", "ghost"); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("BindRequest(ghost) err = %v, want user.ErrNotFound", err)
	}
	if err := s.BindRequest(ctx, "req1", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := s.BindRequest(ctx, "req1", "bob"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("second BindRequest err = %v, want ErrNotFound", err)
	}
	if err := s.BindRequest(ctx, "missing", "bob"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("BindRequest(missing) err = %v, want ErrNotFound", err)
	}
	got, err = s.GetRequest(ctx, "req1")
	if err != nil {
		t.Fatal(err)
	}
	if got.UserHandle != "alice" {
		t.Errorf("UserHandle = %q, want alice", got.UserHandle)
	}

	if err := s.DeleteRequest(ctx, "req1"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRequest(ctx, "req1"); err != nil {
		t.Errorf("second DeleteRequest: %v", err)
	}
	if _, err := s.GetRequest(ctx, "req1"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("GetRequest after delete err = %v, want ErrNotFound", err)
	}
}

func TestOAuthStoreConsumeCode(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t)
	c := &oauth.Code{Hash: "h1", ClientID: "dcr_test", UserHandle: "alice", Scopes: []string{"artifacts:read"},
		RedirectURI: "https://app.example/cb", CodeChallenge: "chal", Resource: "r", ExpiresAt: oauthT0.Add(5 * time.Minute)}
	if err := s.CreateCode(ctx, c); err != nil {
		t.Fatal(err)
	}
	used := oauthT0.Add(time.Second)
	got, err := s.ConsumeCode(ctx, "h1", used)
	if err != nil {
		t.Fatal(err)
	}
	want := *c
	want.UsedAt = &used
	if diff := cmp.Diff(&want, got); diff != "" {
		t.Errorf("ConsumeCode (-want +got):\n%s", diff)
	}
	if err := s.LinkCodeFamily(ctx, "h1", 7); err != nil {
		t.Fatal(err)
	}
	again, err := s.ConsumeCode(ctx, "h1", used)
	if !errors.Is(err, oauth.ErrCodeUsed) {
		t.Errorf("second ConsumeCode err = %v, want ErrCodeUsed", err)
	}
	if again == nil || again.FamilyID != 7 {
		t.Errorf("second ConsumeCode code = %+v, want FamilyID 7", again)
	}
	if _, err := s.ConsumeCode(ctx, "nope", used); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("ConsumeCode(nope) err = %v, want ErrNotFound", err)
	}
	if err := s.LinkCodeFamily(ctx, "nope", 7); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("LinkCodeFamily(nope) err = %v, want ErrNotFound", err)
	}
}

func TestOAuthStoreConsumeCodeConcurrent(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t)
	if err := s.CreateCode(ctx, &oauth.Code{Hash: "h", ClientID: "dcr_test", UserHandle: "alice",
		RedirectURI: "https://app.example/cb", CodeChallenge: "c", ExpiresAt: oauthT0.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	const n = 8
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)
	for range n {
		wg.Go(func() {
			_, err := s.ConsumeCode(ctx, "h", oauthT0)
			switch {
			case err == nil:
				mu.Lock()
				wins++
				mu.Unlock()
			case !errors.Is(err, oauth.ErrCodeUsed):
				t.Errorf("ConsumeCode: %v", err)
			}
		})
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("%d of %d concurrent ConsumeCode calls succeeded, want 1", wins, n)
	}
}

func TestOAuthStoreKeyPrefix(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t)
	c := &oauth.Code{Hash: "hk", ClientID: "dcr_test", UserHandle: "alice", RedirectURI: "https://app.example/cb",
		CodeChallenge: "chal", KeyPrefix: "abcdefgh", ExpiresAt: oauthT0.Add(5 * time.Minute)}
	if err := s.CreateCode(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, err := s.ConsumeCode(ctx, "hk", oauthT0)
	if err != nil {
		t.Fatal(err)
	}
	if got.KeyPrefix != "abcdefgh" {
		t.Errorf("code KeyPrefix = %q, want abcdefgh", got.KeyPrefix)
	}

	a1, r1 := oauthPair("alice", nil, oauthT0, 0)
	a1.KeyPrefix, r1.KeyPrefix = "abcdefgh", "abcdefgh"
	if err := s.CreateTokens(ctx, a1, r1); err != nil {
		t.Fatal(err)
	}
	a2, r2 := oauthPair("alice", nil, oauthT0, 1)
	a2.KeyPrefix, r2.KeyPrefix = "abcdefgh", "abcdefgh"
	if err := s.Rotate(ctx, r1.ID, oauthT0, a2, r2); err != nil {
		t.Fatal(err)
	}
	for _, tok := range []*oauth.Token{a1, a2, r2} {
		got, err := s.GetToken(ctx, tok.Hash)
		if err != nil {
			t.Fatal(err)
		}
		if got.KeyPrefix != "abcdefgh" {
			t.Errorf("%s token %d KeyPrefix = %q, want abcdefgh", got.Kind, got.ID, got.KeyPrefix)
		}
	}
	grants, err := s.ListGrants(ctx, "alice", oauthT0)
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].KeyPrefix != "abcdefgh" {
		t.Errorf("ListGrants = %+v, want one grant with the key prefix", grants)
	}
}

func oauthPair(handle string, scopes []string, now time.Time, n int) (*oauth.Token, *oauth.Token) {
	mk := func(kind string, ttl time.Duration) *oauth.Token {
		return &oauth.Token{Hash: kind + "-" + handle + "-" + string(rune('a'+n)), Kind: kind, ClientID: "dcr_test",
			UserHandle: handle, Scopes: scopes, Resource: "r", CreatedAt: now, ExpiresAt: now.Add(ttl)}
	}
	return mk(oauth.KindAccess, time.Hour), mk(oauth.KindRefresh, 30*24*time.Hour)
}

func TestOAuthStoreTokens(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t)
	scopes := []string{"artifacts:read"}

	a1, r1 := oauthPair("alice", scopes, oauthT0, 0)
	if err := s.CreateTokens(ctx, a1, r1); err != nil {
		t.Fatal(err)
	}
	if r1.ID == 0 || a1.ID == 0 || r1.FamilyID != r1.ID || a1.FamilyID != r1.ID {
		t.Fatalf("ids: access %d refresh %d families %d %d", a1.ID, r1.ID, a1.FamilyID, r1.FamilyID)
	}
	got, err := s.GetToken(ctx, r1.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(r1, got); diff != "" {
		t.Errorf("GetToken (-want +got):\n%s", diff)
	}
	if _, err := s.GetToken(ctx, "nope"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("GetToken(nope) err = %v, want ErrNotFound", err)
	}

	t1 := oauthT0.Add(time.Hour)
	a2, r2 := oauthPair("alice", scopes, t1, 1)
	if err := s.Rotate(ctx, r1.ID, t1, a2, r2); err != nil {
		t.Fatal(err)
	}
	if r2.FamilyID != r1.ID || a2.FamilyID != r1.ID {
		t.Errorf("rotated family = %d/%d, want %d", a2.FamilyID, r2.FamilyID, r1.ID)
	}
	old, err := s.GetToken(ctx, r1.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if old.RevokedAt == nil || !old.RevokedAt.Equal(t1) || old.ReplacedBy == nil || *old.ReplacedBy != r2.ID {
		t.Errorf("old refresh token = revoked %v replaced %v, want %v and %d", old.RevokedAt, old.ReplacedBy, t1, r2.ID)
	}
	a3, r3 := oauthPair("alice", scopes, t1, 2)
	if err := s.Rotate(ctx, r1.ID, t1, a3, r3); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("Rotate of rotated token err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetToken(ctx, r3.Hash); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("failed Rotate left its tokens behind: %v", err)
	}
	if err := s.Rotate(ctx, a2.ID, t1, a3, r3); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("Rotate of access token err = %v, want ErrNotFound", err)
	}

	a4, r4 := oauthPair("alice", scopes, t1.Add(time.Minute), 3)
	if err := s.CreateTokens(ctx, a4, r4); err != nil {
		t.Fatal(err)
	}
	a5, r5 := oauthPair("bob", scopes, t1, 4)
	if err := s.CreateTokens(ctx, a5, r5); err != nil {
		t.Fatal(err)
	}

	grantIDs := func(handle string, now time.Time) []int64 {
		t.Helper()
		gs, err := s.ListGrants(ctx, handle, now)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, g := range gs {
			ids = append(ids, g.ID)
		}
		return ids
	}
	if diff := cmp.Diff([]int64{r4.ID, r2.ID}, grantIDs("alice", t1)); diff != "" {
		t.Errorf("ListGrants(alice) (-want +got):\n%s", diff)
	}
	if got := grantIDs("alice", oauthT0.Add(60*24*time.Hour)); got != nil {
		t.Errorf("ListGrants after expiry = %v, want none", got)
	}

	if owner, err := s.RevokeGrant(ctx, r2.FamilyID, t1); err != nil || owner != "alice" {
		t.Fatalf("RevokeGrant = %q, %v; want alice", owner, err)
	}
	for _, h := range []string{a1.Hash, a2.Hash, r2.Hash} {
		tok, err := s.GetToken(ctx, h)
		if err != nil {
			t.Fatal(err)
		}
		if tok.RevokedAt == nil {
			t.Errorf("token %s not revoked by RevokeGrant", h)
		}
	}
	if diff := cmp.Diff([]int64{r4.ID}, grantIDs("alice", t1)); diff != "" {
		t.Errorf("ListGrants after revoke (-want +got):\n%s", diff)
	}
	if _, err := s.RevokeGrant(ctx, a4.ID, t1); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("RevokeGrant(access token) err = %v, want ErrNotFound", err)
	}

	if err := s.RevokeFamily(ctx, r4.FamilyID, t1); err != nil {
		t.Fatal(err)
	}
	if got := grantIDs("alice", t1); got != nil {
		t.Errorf("ListGrants after RevokeFamily = %v", got)
	}
	if err := s.RevokeAllForUser(ctx, "alice", t1); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]int64{r5.ID}, grantIDs("bob", t1)); diff != "" {
		t.Errorf("ListGrants(bob) (-want +got):\n%s", diff)
	}
	if err := s.RevokeAllForUser(ctx, "bob", t1); err != nil {
		t.Fatal(err)
	}
	if got := grantIDs("bob", t1); got != nil {
		t.Errorf("ListGrants(bob) after RevokeAllForUser = %v", got)
	}
}

func TestOAuthStoreRevokeClient(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t)
	other := &oauth.Client{ID: "dcr_other", RedirectURIs: []string{"https://app.example/cb"}, CreatedAt: oauthT0}
	if err := s.UpsertClient(ctx, other); err != nil {
		t.Fatal(err)
	}
	scopes := []string{"artifacts:read"}
	a1, r1 := oauthPair("alice", scopes, oauthT0, 0)
	a2, r2 := oauthPair("bob", scopes, oauthT0, 1)
	a3, r3 := oauthPair("alice", scopes, oauthT0, 2)
	a3.ClientID, r3.ClientID = other.ID, other.ID
	for _, p := range [][2]*oauth.Token{{a1, r1}, {a2, r2}, {a3, r3}} {
		if err := s.CreateTokens(ctx, p[0], p[1]); err != nil {
			t.Fatal(err)
		}
	}
	t1 := oauthT0.Add(time.Minute)
	a4, r4 := oauthPair("alice", scopes, t1, 3)
	if err := s.Rotate(ctx, r1.ID, t1, a4, r4); err != nil {
		t.Fatal(err)
	}

	got, err := s.RevokeClient(ctx, "dcr_test", t1)
	if err != nil {
		t.Fatal(err)
	}
	want := []oauth.Token{
		{ClientID: "dcr_test", UserHandle: "alice", FamilyID: r1.FamilyID},
		{ClientID: "dcr_test", UserHandle: "bob", FamilyID: r2.FamilyID},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("RevokeClient grants (-want +got):\n%s", diff)
	}
	for _, tok := range []*oauth.Token{a1, r1, a2, r2, a4, r4, a3, r3} {
		stored, err := s.GetToken(ctx, tok.Hash)
		if err != nil {
			t.Fatal(err)
		}
		if revoked := stored.RevokedAt != nil; revoked != (tok.ClientID == "dcr_test") {
			t.Errorf("token %s of %s revoked = %v, want %v", tok.Hash, tok.ClientID, revoked, !revoked)
		}
	}
	if got, err := s.RevokeClient(ctx, "dcr_test", t1); err != nil || len(got) != 0 {
		t.Errorf("second RevokeClient = %v, %v; want no grants", got, err)
	}
}

func TestOAuthStoreAddClient(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t) // dcr_test, without a grant
	add := func(id string) error {
		return s.AddClient(ctx, &oauth.Client{ID: id, RedirectURIs: []string{"https://app.example/cb"}, CreatedAt: oauthT0}, 2)
	}
	if err := add("dcr_second"); err != nil {
		t.Fatal(err)
	}
	if err := add("dcr_third"); !errors.Is(err, oauth.ErrClientLimit) {
		t.Fatalf("add at the limit: err = %v, want ErrClientLimit", err)
	}
	if _, err := s.GetClient(ctx, "dcr_third"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("refused client stored: %v", err)
	}
	// A grant takes a client out of the count.
	a, r := oauthPair("alice", nil, oauthT0.Add(time.Minute), 0)
	if err := s.CreateTokens(ctx, a, r); err != nil {
		t.Fatal(err)
	}
	if err := add("dcr_third"); err != nil {
		t.Errorf("add after a grant: %v", err)
	}
}

func TestOAuthStoreAddClientConcurrent(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t)
	const limit = 4 // dcr_test is the first
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		added   int
		refused int
	)
	for i := range 12 {
		wg.Go(func() {
			err := s.AddClient(ctx, &oauth.Client{ID: fmt.Sprintf("dcr_%d", i), RedirectURIs: []string{"https://app.example/cb"}, CreatedAt: oauthT0}, limit)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				added++
			case errors.Is(err, oauth.ErrClientLimit):
				refused++
			default:
				t.Errorf("AddClient: %v", err)
			}
		})
	}
	wg.Wait()
	if added != limit-1 || refused != 12-(limit-1) {
		t.Errorf("added %d, refused %d; want %d, %d", added, refused, limit-1, 12-(limit-1))
	}
}

func TestOAuthStoreDeleteUnusedClients(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t)
	for _, id := range []string{"dcr_unused", "dcr_pending", "dcr_coded", "dcr_young"} {
		created := oauthT0
		if id == "dcr_young" {
			created = oauthT0.Add(time.Hour)
		}
		if err := s.UpsertClient(ctx, &oauth.Client{ID: id, RedirectURIs: []string{"https://app.example/cb"}, CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateRequest(ctx, &oauth.Request{ID: "r", ClientID: "dcr_pending", RedirectURI: "u", CodeChallenge: "c", ExpiresAt: oauthT0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateCode(ctx, &oauth.Code{Hash: "h", ClientID: "dcr_coded", UserHandle: "alice", RedirectURI: "u", CodeChallenge: "c", ExpiresAt: oauthT0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// dcr_test completes a grant, which CreateTokens records on the client.
	a, r := oauthPair("alice", nil, oauthT0.Add(time.Minute), 0)
	if err := s.CreateTokens(ctx, a, r); err != nil {
		t.Fatal(err)
	}
	granted, err := s.GetClient(ctx, "dcr_test")
	if err != nil {
		t.Fatal(err)
	}
	if granted.GrantedAt == nil || !granted.GrantedAt.Equal(oauthT0.Add(time.Minute)) {
		t.Fatalf("GrantedAt = %v, want %v", granted.GrantedAt, oauthT0.Add(time.Minute))
	}
	// A later upsert (a CIMD refetch) keeps it.
	granted.Name = "renamed"
	if err := s.UpsertClient(ctx, granted); err != nil {
		t.Fatal(err)
	}

	n, err := s.DeleteUnusedClients(ctx, oauthT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("DeleteUnusedClients = %d, want 1", n)
	}
	if _, err := s.GetClient(ctx, "dcr_unused"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("unused client kept: %v", err)
	}
	for _, id := range []string{"dcr_test", "dcr_pending", "dcr_coded", "dcr_young"} {
		if _, err := s.GetClient(ctx, id); err != nil {
			t.Errorf("GetClient(%s) after cleanup: %v", id, err)
		}
	}
}

func TestOAuthStoreDeleteExpired(t *testing.T) {
	ctx := context.Background()
	s := oauthTestStores(t)
	if err := s.CreateRequest(ctx, &oauth.Request{ID: "old", ClientID: "dcr_test", RedirectURI: "u", CodeChallenge: "c", ExpiresAt: oauthT0}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRequest(ctx, &oauth.Request{ID: "new", ClientID: "dcr_test", RedirectURI: "u", CodeChallenge: "c", ExpiresAt: oauthT0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateCode(ctx, &oauth.Code{Hash: "old", ClientID: "dcr_test", UserHandle: "alice", RedirectURI: "u", CodeChallenge: "c", ExpiresAt: oauthT0}); err != nil {
		t.Fatal(err)
	}
	// r1 is rotated into r2 so replaced_by references survive the delete.
	a1, r1 := oauthPair("alice", nil, oauthT0.Add(-time.Hour), 0)
	if err := s.CreateTokens(ctx, a1, r1); err != nil {
		t.Fatal(err)
	}
	a2, r2 := oauthPair("alice", nil, oauthT0.Add(-time.Hour), 1)
	if err := s.Rotate(ctx, r1.ID, oauthT0.Add(-time.Hour), a2, r2); err != nil {
		t.Fatal(err)
	}

	n, err := s.DeleteExpired(ctx, oauthT0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 { // request "old", code "old", access tokens a1 and a2
		t.Errorf("DeleteExpired = %d, want 4", n)
	}
	if _, err := s.GetRequest(ctx, "old"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("expired request kept: %v", err)
	}
	if _, err := s.GetRequest(ctx, "new"); err != nil {
		t.Errorf("live request deleted: %v", err)
	}
	if _, err := s.GetToken(ctx, a1.Hash); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("expired access token kept: %v", err)
	}
	if _, err := s.GetToken(ctx, r1.Hash); err != nil {
		t.Errorf("live refresh token deleted: %v", err)
	}

	n, err = s.DeleteExpired(ctx, oauthT0.Add(31*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 { // request "new", r1, r2
		t.Errorf("second DeleteExpired = %d, want 3", n)
	}
}

// A backlog larger than one statement removes goes all the same.
func TestOAuthStoreDeleteExpiredBacklog(t *testing.T) {
	ctx := t.Context()
	d := oauthTestDB(t)
	s := oauth.NewStore(d)
	if err := s.UpsertClient(ctx, &oauth.Client{ID: "dcr_test", Name: "Test", RedirectURIs: []string{"https://app.example/cb"}, CreatedAt: oauthT0}); err != nil {
		t.Fatal(err)
	}
	const expired = 2*oauth.ExpiredBatch + 1
	if _, err := d.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?1)
		INSERT INTO oauth_request (id, client_id, redirect_uri, code_challenge, expires_at)
		SELECT 'r' || i, 'dcr_test', 'u', 'c', ?2 - i FROM n`, expired, db.Nanos(oauthT0)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRequest(ctx, &oauth.Request{ID: "new", ClientID: "dcr_test", RedirectURI: "u", CodeChallenge: "c", ExpiresAt: oauthT0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	n, err := s.DeleteExpired(ctx, oauthT0)
	if err != nil {
		t.Fatal(err)
	}
	if n != expired {
		t.Errorf("DeleteExpired = %d, want %d", n, expired)
	}
	var left int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM oauth_request`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 {
		t.Errorf("%d requests left, want the 1 that has not expired", left)
	}
}

func TestOAuthStoreReissue(t *testing.T) {
	ctx := context.Background()
	scopes := []string{"artifacts:read"}
	const window = 30 * time.Second
	t1 := oauthT0.Add(time.Hour)

	// rotated returns a store whose family was rotated once at t1: r1 to r2.
	rotated := func(t *testing.T) (s *oauth.Store, r1, r2 *oauth.Token) {
		t.Helper()
		s = oauthTestStores(t)
		a1, r1 := oauthPair("alice", scopes, oauthT0, 0)
		if err := s.CreateTokens(ctx, a1, r1); err != nil {
			t.Fatal(err)
		}
		a2, r2 := oauthPair("alice", scopes, t1, 1)
		if err := s.Rotate(ctx, r1.ID, t1, a2, r2); err != nil {
			t.Fatal(err)
		}
		return s, r1, r2
	}
	reissue := func(s *oauth.Store, oldID int64, at time.Time, n int) (*oauth.Token, *oauth.Token, error) {
		a, r := oauthPair("alice", scopes, at, n)
		return a, r, s.Reissue(ctx, oldID, at.Add(-window), a, r)
	}
	refused := func(t *testing.T, s *oauth.Store, r *oauth.Token, err error) {
		t.Helper()
		if !errors.Is(err, oauth.ErrNotFound) {
			t.Errorf("Reissue err = %v, want ErrNotFound", err)
		}
		if _, err := s.GetToken(ctx, r.Hash); !errors.Is(err, oauth.ErrNotFound) {
			t.Errorf("a refused Reissue stored its tokens: %v", err)
		}
	}

	t.Run("inside the window, once", func(t *testing.T) {
		s, r1, r2 := rotated(t)
		at := t1.Add(window - time.Nanosecond)
		a3, r3, err := reissue(s, r1.ID, at, 2)
		if err != nil {
			t.Fatal(err)
		}
		if r3.FamilyID != r1.FamilyID || a3.FamilyID != r1.FamilyID || r3.ID <= r2.ID {
			t.Errorf("reissued pair: family %d/%d, id %d; want family %d and an id above %d", a3.FamilyID, r3.FamilyID, r3.ID, r1.FamilyID, r2.ID)
		}
		for name, tok := range map[string]*oauth.Token{"the first successor": r2, "the reissued token": r3} {
			got, err := s.GetToken(ctx, tok.Hash)
			if err != nil || got.RevokedAt != nil || got.ReplacedBy != nil {
				t.Errorf("%s = %+v, %v; want it live and unrotated", name, got, err)
			}
		}
		old, _ := s.GetToken(ctx, r1.Hash)
		if old.ReplacedBy == nil || *old.ReplacedBy != r2.ID || !old.RevokedAt.Equal(t1) {
			t.Errorf("the reused token changed: %+v", old)
		}
		_, r4, err := reissue(s, r1.ID, at, 3)
		refused(t, s, r4, err)

		grants, err := s.ListGrants(ctx, "alice", at)
		if err != nil || len(grants) != 1 || grants[0].ID != r3.ID || grants[0].FamilyID != r1.FamilyID {
			t.Errorf("ListGrants = %+v, %v; want the family once, as its newest token", grants, err)
		}
	})
	t.Run("at the edge of the window", func(t *testing.T) {
		s, r1, _ := rotated(t)
		_, r3, err := reissue(s, r1.ID, t1.Add(window), 2)
		refused(t, s, r3, err)
	})
	t.Run("after the successor was rotated", func(t *testing.T) {
		s, r1, r2 := rotated(t)
		at := t1.Add(time.Second)
		a3, r3 := oauthPair("alice", scopes, at, 2)
		if err := s.Rotate(ctx, r2.ID, at, a3, r3); err != nil {
			t.Fatal(err)
		}
		_, r4, err := reissue(s, r1.ID, at, 3)
		refused(t, s, r4, err)
		// The token before last is inside the window, and its successor intact.
		if _, _, err := reissue(s, r2.ID, at, 4); err != nil {
			t.Errorf("Reissue for the last rotated token: %v", err)
		}
	})
	t.Run("in a revoked family", func(t *testing.T) {
		s, r1, _ := rotated(t)
		if err := s.RevokeFamily(ctx, r1.FamilyID, t1.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		_, r3, err := reissue(s, r1.ID, t1.Add(2*time.Second), 2)
		refused(t, s, r3, err)
	})
	t.Run("an unrotated token, an access token, an unknown id", func(t *testing.T) {
		s, r1, r2 := rotated(t)
		at := t1.Add(time.Second)
		for _, id := range []int64{r2.ID, r1.ID - 1, r2.ID - 1, 9999} {
			if id == r1.ID {
				continue
			}
			_, r3, err := reissue(s, id, at, 2)
			refused(t, s, r3, err)
		}
	})
	t.Run("after the successor expired", func(t *testing.T) {
		s, r1, r2 := rotated(t)
		a, r := oauthPair("alice", scopes, r2.ExpiresAt, 2)
		refused(t, s, r, s.Reissue(ctx, r1.ID, t1.Add(-time.Second), a, r))
	})
	t.Run("many at once", func(t *testing.T) {
		s, r1, _ := rotated(t)
		at := t1.Add(time.Second)
		const n = 8
		var (
			wg   sync.WaitGroup
			errs = make([]error, n)
		)
		for i := range n {
			wg.Go(func() {
				_, _, errs[i] = reissue(s, r1.ID, at, 10+i)
			})
		}
		wg.Wait()
		ok := 0
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case !errors.Is(err, oauth.ErrNotFound):
				t.Errorf("Reissue err = %v", err)
			}
		}
		if ok != 1 {
			t.Errorf("%d of %d concurrent Reissues succeeded, want 1", ok, n)
		}
	})
}

// The log export hides quoted text, so a store error leaves out what it
// cannot quote.
func TestStoreErrorsLeaveOutIDs(t *testing.T) {
	ctx := context.Background()
	db := oauthTestDB(t)
	o := oauth.NewStore(db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, revokeErr := o.RevokeGrant(ctx, 4242, oauthT0)
	for _, err := range []error{revokeErr, o.RevokeFamily(ctx, 4242, oauthT0)} {
		if err == nil || strings.Contains(err.Error(), "4242") {
			t.Errorf("err = %v, want one without the id", err)
		}
	}
}

// Disabling a user (RevokeAllForUser) ends their browser sessions too.
func TestOAuthStoreRevokeAllEndsSessions(t *testing.T) {
	ctx := context.Background()
	db := oauthTestDB(t)
	o := oauth.NewStore(db)
	expires := oauthT0.Add(time.Hour).UnixNano()
	for _, h := range []string{"alice", "bob"} {
		res, err := db.ExecContext(ctx, `INSERT INTO signin_session (token_hash, browser, user_id, key_prefix, created_at, expires_at)
			SELECT ?, '', id, '', ?, ? FROM user WHERE handle = ?`, "s-"+h, oauthT0.UnixNano(), expires, h)
		if err != nil {
			t.Fatal(err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO view_session (token_hash, session_id, host, created_at, expires_at)
			VALUES (?, ?, 'demo', ?, ?)`, "v-"+h, id, oauthT0.UnixNano(), expires); err != nil {
			t.Fatal(err)
		}
	}
	if err := o.RevokeAllForUser(ctx, "alice", oauthT0); err != nil {
		t.Fatal(err)
	}
	exists := func(table, hash string) bool {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+table+` WHERE token_hash = ?`, hash).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	if exists("signin_session", "s-alice") {
		t.Fatal("alice's session is still there, want gone")
	}
	if exists("view_session", "v-alice") {
		t.Fatal("alice's view session is still there, want gone")
	}
	if !exists("view_session", "v-bob") {
		t.Fatal("bob's view session is gone")
	}
}

// A missing row and a second use are expected outcomes: their spans name a
// code and record no exception.
func TestStoreSpans(t *testing.T) {
	ctx := context.Background()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { tp.Shutdown(context.Background()) })
	path := filepath.Join(t.TempDir(), "kazari.db")
	emptyDB.Copy(t, path)
	db, err := db.Open(ctx, path, db.Options{Telemetry: instrument.Providers{TracerProvider: tp}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.ExecContext(ctx, `INSERT INTO user (handle, role, quota_bytes, created_at) VALUES ('alice', 'member', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	s := oauth.NewStore(db)
	if err := s.UpsertClient(ctx, &oauth.Client{ID: "dcr_test", RedirectURIs: []string{"https://app.example/cb"}, CreatedAt: oauthT0}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateCode(ctx, &oauth.Code{Hash: "h", ClientID: "dcr_test", UserHandle: "alice",
		RedirectURI: "https://app.example/cb", CodeChallenge: "c", ExpiresAt: oauthT0.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumeCode(ctx, "h", oauthT0); err != nil {
		t.Fatal(err)
	}

	parentCtx, parent := tp.Tracer("test").Start(ctx, "test")
	if _, err := s.GetClient(parentCtx, "nope"); !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("GetClient(nope) err = %v, want ErrNotFound", err)
	}
	if _, err := s.ConsumeCode(parentCtx, "h", oauthT0); !errors.Is(err, oauth.ErrCodeUsed) {
		t.Fatalf("second ConsumeCode err = %v, want ErrCodeUsed", err)
	}
	parent.End()

	want := map[string]string{"OAuthStore.GetClient": "not_found", "OAuthStore.ConsumeCode": "invalid_argument"}
	for _, span := range rec.Ended() {
		code, ok := want[span.Name()]
		if !ok {
			continue
		}
		delete(want, span.Name())
		attrs := map[string]string{}
		for _, kv := range span.Attributes() {
			attrs[string(kv.Key)] = kv.Value.String()
		}
		fn := "github.com/PeterBooker/kazari/internal/oauth.(*" + strings.Replace(span.Name(), ".", ").", 1)
		if attrs["error.type"] != code || attrs["code.function.name"] != fn {
			t.Errorf("%s attributes = %v, want error.type %s and code.function.name %s", span.Name(), attrs, code, fn)
		}
		if len(span.Events()) != 0 {
			t.Errorf("%s recorded an exception: %v", span.Name(), span.Events())
		}
	}
	for name := range want {
		t.Errorf("no %s span", name)
	}
}

// TestEveryStoreMethodTraced keeps new store methods from going untraced:
// each exported method of *store starts with
// ctx, end := s.op(ctx, "OAuthStore.<Method>") and defer func() { end(err) }().
func TestEveryStoreMethodTraced(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	methods := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !fn.Name.IsExported() {
				continue
			}
			star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			if recv, ok := star.X.(*ast.Ident); !ok || recv.Name != "store" {
				continue
			}
			methods++
			want := "OAuthStore." + fn.Name.Name
			if !startsWithOp(fn, want) {
				t.Errorf("%s: %s must begin with ctx, end := s.op(ctx, %q) and defer func() { end(err) }()", fset.Position(fn.Pos()), want, want)
			}
		}
	}
	if methods < 20 {
		t.Errorf("found %d store methods; the check is not seeing the store", methods)
	}
}

func startsWithOp(fn *ast.FuncDecl, name string) bool {
	if fn.Body == nil || len(fn.Body.List) < 2 {
		return false
	}
	assign, ok := fn.Body.List[0].(*ast.AssignStmt)
	if !ok || len(assign.Rhs) != 1 {
		return false
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	if !ok || len(call.Args) != 2 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "op" {
		return false
	}
	lit, ok := call.Args[1].(*ast.BasicLit)
	if !ok {
		return false
	}
	got, err := strconv.Unquote(lit.Value)
	if err != nil || got != name {
		return false
	}
	def, ok := fn.Body.List[1].(*ast.DeferStmt)
	if !ok {
		return false
	}
	deferred, ok := def.Call.Fun.(*ast.FuncLit)
	if !ok || len(deferred.Body.List) != 1 {
		return false
	}
	stmt, ok := deferred.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	endCall, ok := stmt.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	ident, ok := endCall.Fun.(*ast.Ident)
	return ok && ident.Name == "end"
}
