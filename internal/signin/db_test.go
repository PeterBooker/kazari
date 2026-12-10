package signin_test

import (
	"context"
	"errors"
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
	"github.com/PeterBooker/kazari/internal/dbtemplate"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/user"
)

var emptyDB = dbtemplate.New(func(ctx context.Context, path string) error {
	db, err := db.Open(ctx, path, db.Options{})
	if err != nil {
		return err
	}
	return db.Close()
})

var t0 = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

func testDB(t *testing.T) *db.DB {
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
		createUser(t, db, h)
	}
	return db
}

func createUser(t *testing.T, db *db.DB, handle string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), `INSERT INTO user (handle, role, quota_bytes, created_at) VALUES (?, 'member', 0, ?)`,
		handle, t0.UnixNano()); err != nil {
		t.Fatalf("create user %s: %v", handle, err)
	}
}

func newStore(t *testing.T) *signin.Store {
	t.Helper()
	return signin.NewStore(testDB(t))
}

func TestSignInStoreSignIn(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	want := &signin.Request{ID: "v.state", Binding: "b", Nonce: "n", UpstreamVerifier: "pv",
		Host: "demo--v2", Path: "/report?x=1", NonceHash: "nh", ExpiresAt: t0.Add(10 * time.Minute)}
	if err := s.CreateSignIn(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSignIn(ctx, "v.state")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetSignIn (-want +got):\n%s", diff)
	}
	if err := s.DeleteSignIn(ctx, "v.state"); err != nil {
		t.Fatal(err)
	}
	// The second delete loses, so two racing callbacks cannot both go on.
	if err := s.DeleteSignIn(ctx, "v.state"); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("second DeleteSignIn = %v, want ErrNotFound", err)
	}
	if _, err := s.GetSignIn(ctx, "v.state"); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("GetSignIn after delete = %v", err)
	}
}

func TestSignInStoreSessions(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	sess := &signin.Session{Hash: "sh", Browser: "bh", UserHandle: "alice", KeyPrefix: "abcdefgh", CreatedAt: t0, ExpiresAt: t0.Add(12 * time.Hour)}
	if err := s.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if sess.ID == 0 {
		t.Fatal("CreateSession set no ID")
	}
	if err := s.CreateSession(ctx, &signin.Session{Hash: "x", UserHandle: "nobody", CreatedAt: t0, ExpiresAt: t0}); !errors.Is(err, user.ErrNotFound) {
		t.Fatalf("CreateSession for an unknown user = %v", err)
	}
	for _, get := range []func() (*signin.Session, error){
		func() (*signin.Session, error) { return s.GetSession(ctx, "sh") },
		func() (*signin.Session, error) { return s.GetSessionByID(ctx, sess.ID) },
	} {
		got, err := get()
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(sess, got); diff != "" {
			t.Errorf("session (-want +got):\n%s", diff)
		}
	}

	code := &signin.ViewCode{Hash: "ch", SessionID: sess.ID, Host: "demo", Path: "/", NonceHash: "nh", ExpiresAt: t0.Add(time.Minute)}
	if err := s.CreateViewCode(ctx, code); err != nil {
		t.Fatal(err)
	}
	peeked, err := s.GetViewCode(ctx, "ch")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(code, peeked); diff != "" {
		t.Errorf("GetViewCode (-want +got):\n%s", diff)
	}
	if _, err := s.GetViewCode(ctx, "unknown"); !errors.Is(err, signin.ErrNotFound) {
		t.Errorf("GetViewCode unknown = %v, want ErrNotFound", err)
	}
	used := t0.Add(time.Second)
	got, err := s.ConsumeViewCode(ctx, "ch", used)
	if err != nil {
		t.Fatal(err)
	}
	code.UsedAt = &used
	if diff := cmp.Diff(code, got); diff != "" {
		t.Errorf("ConsumeViewCode (-want +got):\n%s", diff)
	}
	if _, err := s.ConsumeViewCode(ctx, "ch", used); !errors.Is(err, signin.ErrCodeUsed) {
		t.Fatalf("second ConsumeViewCode = %v, want ErrCodeUsed", err)
	}
	if peeked, err = s.GetViewCode(ctx, "ch"); err != nil || peeked.UsedAt == nil || !peeked.UsedAt.Equal(used) {
		t.Errorf("GetViewCode after ConsumeViewCode = %+v, %v; want used at %v", peeked, err, used)
	}
	if _, err := s.ConsumeViewCode(ctx, "unknown", used); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("ConsumeViewCode unknown = %v, want ErrNotFound", err)
	}

	view := &signin.ViewSession{Hash: "vh", SessionID: sess.ID, Host: "demo", CreatedAt: t0, ExpiresAt: sess.ExpiresAt}
	if err := s.CreateViewSession(ctx, view); err != nil {
		t.Fatal(err)
	}
	gotView, err := s.GetViewSession(ctx, "vh")
	if err != nil {
		t.Fatal(err)
	}
	view.UserHandle, view.KeyPrefix = "alice", "abcdefgh"
	if diff := cmp.Diff(view, gotView); diff != "" {
		t.Errorf("GetViewSession (-want +got):\n%s", diff)
	}

	// Deleting the session ends its codes and view sessions.
	if err := s.CreateViewCode(ctx, &signin.ViewCode{Hash: "ch2", SessionID: sess.ID, Host: "demo", Path: "/", NonceHash: "nh", ExpiresAt: t0}); err != nil {
		t.Fatal(err)
	}
	// Deleting a view session leaves its session; a second delete is fine.
	if err := s.CreateViewSession(ctx, &signin.ViewSession{Hash: "vh2", SessionID: sess.ID, Host: "other",
		CreatedAt: t0, ExpiresAt: sess.ExpiresAt}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.DeleteViewSession(ctx, "vh2"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.GetViewSession(ctx, "vh2"); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("view session after DeleteViewSession = %v", err)
	}
	if _, err := s.GetViewSession(ctx, "vh"); err != nil {
		t.Fatalf("other view session after DeleteViewSession = %v", err)
	}
	if err := s.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetViewSession(ctx, "vh"); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("view session after DeleteSession = %v", err)
	}
	if _, err := s.ConsumeViewCode(ctx, "ch2", used); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("code after DeleteSession = %v", err)
	}
	if err := s.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatalf("DeleteSession of a missing session = %v", err)
	}
}

// Every request for a gated page with a view session runs this lookup, so it
// runs the statement the pool keeps prepared: once that one is closed, the
// lookup has nothing to run.
func TestSignInStoreGetViewSessionIsPrepared(t *testing.T) {
	ctx := t.Context()
	d := testDB(t)
	s := signin.NewStore(d)
	sess := &signin.Session{Hash: "sh", UserHandle: "alice", CreatedAt: t0, ExpiresAt: t0.Add(12 * time.Hour)}
	if err := s.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateViewSession(ctx, &signin.ViewSession{Hash: "vh", SessionID: sess.ID, Host: "demo", CreatedAt: t0, ExpiresAt: sess.ExpiresAt}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetViewSession(ctx, "vh"); err != nil {
		t.Fatalf("GetViewSession(vh) = %v", err)
	}
	stmt, err := d.Prepared(ctx, signin.ViewSessionQuery)
	if err != nil {
		t.Fatal(err)
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetViewSession(ctx, "vh"); err == nil || errors.Is(err, signin.ErrNotFound) {
		t.Errorf("GetViewSession(vh) with the pool's prepared statement closed = %v, want it to fail on the closed statement: "+
			"the lookup parsed a statement of its own", err)
	}
}

// DeleteSession takes the session's browser with it, and nothing else:
// sessions with no browser are not one browser.
func TestSignInStoreDeleteSessionEndsItsBrowser(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	ids := map[string]int64{}
	for _, c := range []struct{ hash, browser string }{
		{"one", "b1"}, {"two", "b1"}, {"elsewhere", "b2"}, {"old", ""}, {"older", ""},
	} {
		sess := &signin.Session{Hash: c.hash, Browser: c.browser, UserHandle: "alice", CreatedAt: t0, ExpiresAt: t0.Add(time.Hour)}
		if err := s.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateViewSession(ctx, &signin.ViewSession{Hash: "v-" + c.hash, SessionID: sess.ID, Host: "demo",
			CreatedAt: t0, ExpiresAt: t0.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		ids[c.hash] = sess.ID
	}
	check := func(gone, kept []string) {
		t.Helper()
		for _, h := range gone {
			if _, err := s.GetSession(ctx, h); !errors.Is(err, signin.ErrNotFound) {
				t.Errorf("session %s = %v, want gone", h, err)
			}
			if _, err := s.GetViewSession(ctx, "v-"+h); !errors.Is(err, signin.ErrNotFound) {
				t.Errorf("view session %s = %v, want gone", h, err)
			}
		}
		for _, h := range kept {
			if _, err := s.GetSession(ctx, h); err != nil {
				t.Errorf("session %s: %v", h, err)
			}
		}
	}
	if err := s.DeleteSession(ctx, ids["two"]); err != nil {
		t.Fatal(err)
	}
	check([]string{"one", "two"}, []string{"elsewhere", "old", "older"})
	if err := s.DeleteSession(ctx, ids["old"]); err != nil {
		t.Fatal(err)
	}
	check([]string{"old"}, []string{"elsewhere", "older"})
	if err := s.DeleteSession(ctx, ids["old"]); err != nil {
		t.Fatalf("DeleteSession of a missing session = %v", err)
	}
}

// A session and its view sessions say whether their person is disabled, so
// that a use of one needs no second read.
func TestSignInStoreReadsUserDisabled(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	s := signin.NewStore(db)
	sess := &signin.Session{Hash: "sh", UserHandle: "alice", CreatedAt: t0, ExpiresAt: t0.Add(time.Hour)}
	if err := s.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateViewSession(ctx, &signin.ViewSession{Hash: "vh", SessionID: sess.ID, Host: "demo",
		CreatedAt: t0, ExpiresAt: sess.ExpiresAt}); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		if got, err := s.GetSession(ctx, "sh"); err != nil {
			t.Error(err)
		} else if got.UserDisabled != want {
			t.Errorf("GetSession: UserDisabled = %v, want %v", got.UserDisabled, want)
		}
		if got, err := s.GetViewSession(ctx, "vh"); err != nil {
			t.Error(err)
		} else if got.UserDisabled != want {
			t.Errorf("GetViewSession: UserDisabled = %v, want %v", got.UserDisabled, want)
		}
	}
	check(false)
	if _, err := db.ExecContext(ctx, `UPDATE user SET disabled_at = ? WHERE handle = 'alice'`, t0.UnixNano()); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestSignInStoreConsumeViewCodeConcurrent(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	sess := &signin.Session{Hash: "sh", UserHandle: "alice", CreatedAt: t0, ExpiresAt: t0.Add(time.Hour)}
	if err := s.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateViewCode(ctx, &signin.ViewCode{Hash: "ch", SessionID: sess.ID, Host: "demo", Path: "/", NonceHash: "nh",
		ExpiresAt: t0.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)
	for range 8 {
		wg.Go(func() {
			if _, err := s.ConsumeViewCode(ctx, "ch", t0); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d redemptions of one code succeeded, want 1", wins)
	}
}

func TestSignInStoreDeleteExpiredSignIns(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.CreateSignIn(ctx, &signin.Request{ID: "v.old", ExpiresAt: t0}); err != nil {
		t.Fatal(err)
	}
	old := &signin.Session{Hash: "old", UserHandle: "alice", CreatedAt: t0, ExpiresAt: t0}
	live := &signin.Session{Hash: "live", UserHandle: "alice", CreatedAt: t0, ExpiresAt: t0.Add(time.Hour)}
	for _, sess := range []*signin.Session{old, live} {
		if err := s.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}
	// An expired code and view session of the live session go; so does the
	// view session of the expired one.
	if err := s.CreateViewCode(ctx, &signin.ViewCode{Hash: "c", SessionID: live.ID, ExpiresAt: t0}); err != nil {
		t.Fatal(err)
	}
	for i, v := range []*signin.ViewSession{
		{Hash: "v1", SessionID: live.ID, ExpiresAt: t0},
		{Hash: "v2", SessionID: old.ID, ExpiresAt: t0},
		{Hash: "v3", SessionID: live.ID, ExpiresAt: t0.Add(time.Hour)},
	} {
		v.Host = "demo"
		v.CreatedAt = t0.Add(time.Duration(i))
		if err := s.CreateViewSession(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.DeleteExpired(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 { // sign-in, code, v1, v2, session "old"
		t.Errorf("DeleteExpired = %d, want 5", n)
	}
	if _, err := s.GetViewSession(ctx, "v3"); err != nil {
		t.Errorf("live view session deleted: %v", err)
	}
	if _, err := s.GetSession(ctx, "live"); err != nil {
		t.Errorf("live session deleted: %v", err)
	}
}

func TestSignInStoreUserSessions(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	s := signin.NewStore(db)
	createUser(t, db, "ana")
	createUser(t, db, "ben")
	session := func(handle, hash, browser string, expires time.Time) int64 {
		t.Helper()
		sess := &signin.Session{Hash: hash, Browser: browser, UserHandle: handle, CreatedAt: t0, ExpiresAt: expires}
		if err := s.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		return sess.ID
	}
	later := t0.Add(time.Hour)
	keep := session("ana", "a1", "laptop", later)
	session("ana", "a2", "laptop", later)
	session("ana", "a3", "phone", later)
	session("ana", "a4", "", later)
	session("ana", "a5", "old", t0)
	bens := session("ben", "b1", "laptop", later)

	if n, err := s.CountSessions(ctx, "ana", t0); err != nil || n != 4 {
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
	createUser(t, db, "alice")
	s := signin.NewStore(db)
	sess := &signin.Session{Hash: "sh", UserHandle: "alice", CreatedAt: t0, ExpiresAt: t0.Add(time.Hour)}
	if err := s.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateViewCode(ctx, &signin.ViewCode{Hash: "ch", SessionID: sess.ID, Host: "demo", Path: "/", NonceHash: "nh",
		ExpiresAt: t0.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConsumeViewCode(ctx, "ch", t0); err != nil {
		t.Fatal(err)
	}

	parentCtx, parent := tp.Tracer("test").Start(ctx, "test")
	if _, err := s.GetSignIn(parentCtx, "nope"); !errors.Is(err, signin.ErrNotFound) {
		t.Fatalf("GetSignIn(nope) err = %v, want ErrNotFound", err)
	}
	if _, err := s.ConsumeViewCode(parentCtx, "ch", t0); !errors.Is(err, signin.ErrCodeUsed) {
		t.Fatalf("second ConsumeViewCode err = %v, want ErrCodeUsed", err)
	}
	parent.End()

	want := map[string]string{"SignInStore.GetSignIn": "not_found", "SignInStore.ConsumeViewCode": "invalid_argument"}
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
		fn := "github.com/PeterBooker/kazari/internal/signin.(*" + strings.Replace(span.Name(), ".", ").", 1)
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
// ctx, end := s.op(ctx, "SignInStore.<Method>") and defer func() { end(err) }().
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
			want := "SignInStore." + fn.Name.Name
			if !startsWithOp(fn, want) {
				t.Errorf("%s: %s must begin with ctx, end := s.op(ctx, %q) and defer func() { end(err) }()", fset.Position(fn.Pos()), want, want)
			}
		}
	}
	if methods < 16 {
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
