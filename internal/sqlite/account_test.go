package sqlite

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/signin"
)

var userT0 = time.Date(2026, 10, 24, 12, 0, 0, 123456789, time.UTC)

func accountTestDB(t *testing.T, handles ...string) *DB {
	t.Helper()
	path := t.TempDir() + "/kazari.db"
	EmptyDB.Copy(t, path)
	db, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, h := range handles {
		if _, err := db.ExecContext(t.Context(),
			`INSERT INTO user (handle, role, quota_bytes, created_at) VALUES (?, 'member', 0, ?)`, h, userT0.UnixNano()); err != nil {
			t.Fatalf("create user %s: %v", h, err)
		}
	}
	return db
}

func TestSignInStoreUserSessions(t *testing.T) {
	ctx := context.Background()
	s := NewSignInStore(accountTestDB(t, "ana", "ben"))
	session := func(handle, hash, browser string, expires time.Time) int64 {
		t.Helper()
		sess := &signin.Session{Hash: hash, Browser: browser, UserHandle: handle, CreatedAt: userT0, ExpiresAt: expires}
		if err := s.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		return sess.ID
	}
	later := userT0.Add(time.Hour)
	keep := session("ana", "a1", "laptop", later)
	session("ana", "a2", "laptop", later)
	session("ana", "a3", "phone", later)
	session("ana", "a4", "", later)
	session("ana", "a5", "old", userT0)
	bens := session("ben", "b1", "laptop", later)

	if n, err := s.CountSessions(ctx, "ana", userT0); err != nil || n != 4 {
		t.Fatalf("CountSessions = %d, %v; want the 4 that have not expired", n, err)
	}
	n, err := s.DeleteUserSessions(ctx, "ana", keep)
	if err != nil || n != 3 {
		t.Fatalf("DeleteUserSessions = %d, %v; want 3: the phone, the unbound one and the expired one", n, err)
	}
	for hash, want := range map[string]bool{"a1": true, "a2": true, "a3": false, "a4": false, "a5": false, "b1": true} {
		_, err := s.GetSession(ctx, hash)
		if (err == nil) != want {
			t.Errorf("session %s exists = %v, want %v", hash, err == nil, want)
		}
	}
	if n, err := s.DeleteUserSessions(ctx, "ana", 0); err != nil || n != 2 {
		t.Errorf("DeleteUserSessions keeping none = %d, %v; want 2", n, err)
	}
	if _, err := s.GetSessionByID(ctx, bens); err != nil {
		t.Errorf("another person's session went too: %v", err)
	}
	if n, err := s.DeleteUserSessions(ctx, "nobody", 0); err != nil || n != 0 {
		t.Errorf("DeleteUserSessions of an unknown user = %d, %v", n, err)
	}
}

// The log export hides quoted text, so a store error leaves out what it cannot quote.
func TestStoreErrorsLeaveOutIDs(t *testing.T) {
	ctx := context.Background()
	db := accountTestDB(t)
	o := NewOAuthStore(db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, revokeErr := o.RevokeGrant(ctx, 4242, userT0)
	for _, err := range []error{revokeErr, o.RevokeFamily(ctx, 4242, userT0)} {
		if err == nil || strings.Contains(err.Error(), "4242") {
			t.Errorf("err = %v, want one without the id", err)
		}
	}
}
