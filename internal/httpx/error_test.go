package httpx_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/backup"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/textedit"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

// errorRows has a row per sentinel; one answered before Error sees it says where in elsewhere.
var errorRows = []struct {
	name      string
	err       error
	status    int
	code      string
	elsewhere string
}{
	{name: "artifact.ErrNotFound", err: artifact.ErrNotFound, status: http.StatusNotFound, code: errcode.NotFound},
	{name: "artifact.ErrVersionNotFound", err: artifact.ErrVersionNotFound, status: http.StatusNotFound, code: errcode.VersionNotFound},
	{name: "artifact.ErrFileNotFound", err: artifact.ErrFileNotFound, status: http.StatusNotFound, code: errcode.FileNotFound},
	{name: "artifact.ErrSlugTaken", err: artifact.ErrSlugTaken, status: http.StatusConflict, code: errcode.SlugTaken},
	{name: "artifact.ErrVersionConflict", err: artifact.ErrVersionConflict, status: http.StatusPreconditionFailed, code: errcode.VersionConflict},
	{name: "artifact.ErrPublishedNotLatest", err: artifact.ErrPublishedNotLatest, status: http.StatusConflict, code: errcode.PublishedNotLatest},
	{name: "artifact.ErrTooLarge", err: artifact.ErrTooLarge, status: http.StatusRequestEntityTooLarge, code: errcode.TooLarge},
	{name: "artifact.ErrTooManyFiles", err: artifact.ErrTooManyFiles, status: http.StatusUnprocessableEntity, code: errcode.TooManyFiles},
	{name: "artifact.ErrQuotaExceeded", err: artifact.ErrQuotaExceeded, status: http.StatusForbidden, code: errcode.QuotaExceeded},
	{name: "artifact.ErrInvalidSlug", err: artifact.ErrInvalidSlug, status: http.StatusUnprocessableEntity, code: errcode.InvalidSlug},
	{name: "artifact.ErrInvalidPath", err: artifact.ErrInvalidPath, status: http.StatusUnprocessableEntity, code: errcode.InvalidPath},
	{name: "artifact.ErrInvalidMetadata", err: artifact.ErrInvalidMetadata, status: http.StatusUnprocessableEntity, code: errcode.InvalidMetadata},
	{name: "artifact.ErrInvalidArgument", err: artifact.ErrInvalidArgument, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "artifact.ErrForbidden", err: artifact.ErrForbidden, status: http.StatusForbidden, code: errcode.Forbidden},
	{name: "artifact.ErrGone", err: artifact.ErrGone, status: http.StatusGone, code: errcode.Gone},
	{name: "artifact.ErrOffsetMismatch", err: artifact.ErrOffsetMismatch, status: http.StatusConflict, code: errcode.OffsetMismatch},
	{name: "artifact.ErrUploadNotFound", err: artifact.ErrUploadNotFound, status: http.StatusNotFound, code: errcode.UploadNotFound},
	{name: "artifact.ErrLinkNotFound", err: artifact.ErrLinkNotFound, status: http.StatusNotFound, code: errcode.LinkNotFound},
	{name: "artifact.ErrLinkPassword", err: artifact.ErrLinkPassword,
		elsewhere: "a marker the share-link forms match; the refusals it marks carry invalid_argument"},
	{name: "artifact.ErrTooManyUploads", err: artifact.ErrTooManyUploads, status: http.StatusForbidden, code: errcode.TooManyUploads},
	{name: "artifact.ErrDigestMismatch", err: artifact.ErrDigestMismatch, status: http.StatusUnprocessableEntity, code: errcode.DigestMismatch},
	{name: "textedit.ErrNotFound", err: textedit.ErrNotFound, status: http.StatusUnprocessableEntity, code: errcode.EditNotFound},
	{name: "textedit.ErrAmbiguous", err: textedit.ErrAmbiguous, status: http.StatusUnprocessableEntity, code: errcode.EditAmbiguous},
	{name: "textedit.ErrAnchorMismatch", err: textedit.ErrAnchorMismatch, status: http.StatusConflict, code: errcode.AnchorMismatch},
	{name: "textedit.ErrInvalid", err: textedit.ErrInvalid, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "textedit.ErrTooLarge", err: textedit.ErrTooLarge, status: http.StatusRequestEntityTooLarge, code: errcode.TooLarge},
	{name: "artifact.ErrFetchFailed", err: artifact.ErrFetchFailed, status: http.StatusBadGateway, code: errcode.FetchFailed},
	{name: "textedit.ErrFileRead", err: textedit.ErrFileRead, elsewhere: "httpapi: it ends a body that is already being streamed"},

	{name: "auth.ErrInvalidToken", err: auth.ErrInvalidToken, status: http.StatusUnauthorized, code: errcode.Unauthorized},
	{name: "auth.ErrIdentityRefused", err: auth.ErrIdentityRefused, elsewhere: "user: CheckIdentities, in the oidc-check job"},
	{name: "auth.ErrIdentityProviderDown", err: auth.ErrIdentityProviderDown, elsewhere: "user: CheckIdentities, in the oidc-check job"},

	{name: "user.ErrNotFound", err: user.ErrNotFound, status: http.StatusNotFound, code: errcode.NotFound},
	{name: "user.ErrKeyNotFound", err: user.ErrKeyNotFound, status: http.StatusNotFound, code: errcode.NotFound},
	{name: "user.ErrHandleTaken", err: user.ErrHandleTaken, status: http.StatusConflict, code: errcode.HandleTaken},
	{name: "user.ErrEmailTaken", err: user.ErrEmailTaken, status: http.StatusConflict, code: errcode.EmailTaken},
	{name: "user.ErrInvalidHandle", err: user.ErrInvalidHandle, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "user.ErrInvalidRole", err: user.ErrInvalidRole, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "user.ErrInvalidScope", err: user.ErrInvalidScope, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "user.ErrInvalidKey", err: user.ErrInvalidKey, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "user.ErrKeyRotated", err: user.ErrKeyRotated, status: http.StatusConflict, code: errcode.KeyRotated},
	{name: "user.ErrKeyTooWide", err: user.ErrKeyTooWide, status: http.StatusForbidden, code: errcode.Forbidden},
	{name: "user.ErrDisabled", err: user.ErrDisabled, status: http.StatusForbidden, code: errcode.Forbidden},
	{name: "user.ErrNotProvisioned", err: user.ErrNotProvisioned, status: http.StatusForbidden, code: errcode.Forbidden},
	{name: "user.ErrLastAdmin", err: user.ErrLastAdmin, status: http.StatusConflict, code: errcode.LastAdmin},
	{name: "user.ErrSelf", err: user.ErrSelf, status: http.StatusForbidden, code: errcode.Forbidden},
	{name: "user.ErrTooManyKeys", err: user.ErrTooManyKeys, status: http.StatusForbidden, code: errcode.TooManyKeys},
	{name: "user.ErrBadPassword", err: user.ErrBadPassword, status: http.StatusUnauthorized, code: errcode.Unauthorized},
	{name: "user.ErrWeakPassword", err: user.ErrWeakPassword, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "user.ErrLinkNotFound", err: user.ErrLinkNotFound, status: http.StatusNotFound, code: errcode.NotFound},
	{name: "user.ErrSetupDone", err: user.ErrSetupDone, status: http.StatusConflict, code: errcode.SetupDone},
	{name: "user.ErrBusy", err: user.ErrBusy, status: http.StatusServiceUnavailable, code: errcode.Busy},
	{name: "user.ErrHasPassword", err: user.ErrHasPassword, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "user.ErrLocalOff", err: user.ErrLocalOff, status: http.StatusForbidden, code: errcode.Forbidden},
	{name: "user.ErrInvalidIdentity", err: user.ErrInvalidIdentity, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "user.ErrBadRecoveryCode", err: user.ErrBadRecoveryCode, elsewhere: "account: the recovery page"},
	{name: "user.ErrPasskeyNotFound", err: user.ErrPasskeyNotFound, elsewhere: "account: the passkey pages"},
	{name: "user.ErrPasskeyExists", err: user.ErrPasskeyExists, elsewhere: "account: the passkey pages"},
	{name: "user.ErrTooManyPasskeys", err: user.ErrTooManyPasskeys, elsewhere: "account: the passkey pages"},
	{name: "user.ErrPasskeyStale", err: user.ErrPasskeyStale, elsewhere: "account: the passkey pages"},

	{name: "review.ErrThreadNotFound", err: review.ErrThreadNotFound, status: http.StatusNotFound, code: errcode.ThreadNotFound},
	{name: "review.ErrCommentNotFound", err: review.ErrCommentNotFound, status: http.StatusNotFound, code: errcode.NotFound},
	{name: "review.ErrGuestNotFound", err: review.ErrGuestNotFound, status: http.StatusNotFound, code: errcode.NotFound},
	{name: "review.ErrThreadClaimed", err: review.ErrThreadClaimed, status: http.StatusConflict, code: errcode.ThreadClaimed},
	{name: "review.ErrCommentLimit", err: review.ErrCommentLimit, status: http.StatusForbidden, code: errcode.CommentLimit},
	{name: "review.ErrDisabled", err: review.ErrDisabled, status: http.StatusNotFound, code: errcode.ReviewDisabled},
	{name: "review.ErrInvalid", err: review.ErrInvalid, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "review.ErrForbidden", err: review.ErrForbidden, status: http.StatusForbidden, code: errcode.Forbidden},
	{name: "review.ErrAnchorMismatch", err: review.ErrAnchorMismatch, status: http.StatusConflict, code: errcode.AnchorMismatch},

	{name: "audit.ErrInvalidQuery", err: audit.ErrInvalidQuery, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},

	{name: "backup.ErrRunning", err: backup.ErrRunning, status: http.StatusConflict, code: errcode.BackupRunning},
	{name: "backup.ErrNoSpace", err: backup.ErrNoSpace, status: http.StatusInsufficientStorage, code: errcode.NoSpace},
	{name: "backup.ErrHeld", err: backup.ErrHeld, status: http.StatusUnprocessableEntity, code: errcode.InvalidArgument},
	{name: "backup.ErrTooManyHeld", err: backup.ErrTooManyHeld, status: http.StatusRequestEntityTooLarge, code: errcode.TooLarge},
	{name: "backup.ErrUnsafeEntry", err: backup.ErrUnsafeEntry, elsewhere: "cli: admin backup and admin restore-backup unpack on the client"},
	{name: "backup.ErrNotEmpty", err: backup.ErrNotEmpty, elsewhere: "cli: admin backup and admin restore-backup unpack on the client"},
	{name: "backup.ErrLiveDatabase", err: backup.ErrLiveDatabase, elsewhere: "cli: admin restore-backup, with the server stopped"},
	{name: "backup.ErrNoInstance", err: backup.ErrNoInstance, elsewhere: "cli: admin restore-backup, with the server stopped"},
	{name: "backup.ErrNotBackup", err: backup.ErrNotBackup, elsewhere: "cli: admin restore-backup, with the server stopped"},
	{name: "backup.ErrLive", err: backup.ErrLive, elsewhere: "cli: admin verify-backup, which reads files on the client"},
	{name: "backup.ErrVariables", err: backup.ErrVariables, elsewhere: "cli: admin restore-backup and admin verify-backup read the archive on the client"},

	{name: "scheduler.ErrUnknownJob", err: scheduler.ErrUnknownJob, status: http.StatusNotFound, code: errcode.NotFound},
	{name: "scheduler.ErrRunning", err: scheduler.ErrRunning, status: http.StatusConflict, code: errcode.JobRunning},

	{name: "upload.OffsetMismatchError", err: &upload.OffsetMismatchError{Path: "a", Current: 7}, status: http.StatusConflict, code: errcode.OffsetMismatch},
	{name: "http.MaxBytesError", err: &http.MaxBytesError{Limit: 10}, status: http.StatusRequestEntityTooLarge, code: errcode.TooLarge},
	{name: "an error no package declares", err: errors.New("boom"), status: http.StatusInternalServerError, code: errcode.Internal},
}

func sentinels(t *testing.T, pkg string) []string {
	t.Helper()
	dir := filepath.Join("..", pkg)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	fset := token.NewFileSet()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, s := range gd.Specs {
				for _, name := range s.(*ast.ValueSpec).Names {
					if strings.HasPrefix(name.Name, "Err") {
						names = append(names, pkg+"."+name.Name)
					}
				}
			}
		}
	}
	return names
}

func TestErrorRowForEverySentinel(t *testing.T) {
	var want []string
	for _, pkg := range []string{"artifact", "audit", "auth", "backup", "review", "scheduler", "textedit", "upload", "user"} {
		want = append(want, sentinels(t, pkg)...)
	}
	if len(want) == 0 {
		t.Fatal("found no sentinels in the packages' source")
	}
	var got []string
	for _, row := range errorRows {
		if _, name, ok := strings.Cut(row.name, "."); ok && strings.HasPrefix(name, "Err") {
			got = append(got, row.name)
		}
	}
	slices.Sort(want)
	slices.Sort(got)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("errorRows differs from the declared sentinels (-declared +rows):\n%s", diff)
	}
}

func TestError(t *testing.T) {
	for _, tt := range errorRows {
		t.Run(tt.name, func(t *testing.T) {
			wantStatus, wantCode := tt.status, tt.code
			if tt.elsewhere != "" {
				wantStatus, wantCode = http.StatusInternalServerError, errcode.Internal
			}
			status, body := httpx.Error(tt.err)
			if status != wantStatus || body.Code != wantCode {
				t.Errorf("Error(%v) = %d %s, want %d %s", tt.err, status, body.Code, wantStatus, wantCode)
			}
			if !slices.Contains(errcode.Codes, body.Code) {
				t.Errorf("Error(%v) has code %q, which errcode.Codes does not list", tt.err, body.Code)
			}
			if body.Message == "" {
				t.Errorf("Error(%v) has no message", tt.err)
			}

			wrapped := fmt.Errorf("list things: %w", tt.err)
			status, body = httpx.Error(wrapped)
			if status != wantStatus || body.Code != wantCode {
				t.Errorf("Error(%v) = %d %s, want %d %s", wrapped, status, body.Code, wantStatus, wantCode)
			}
		})
	}
}

func TestSentinelsMatchOnlyThemselves(t *testing.T) {
	var rows []int
	for i, row := range errorRows {
		if _, name, _ := strings.Cut(row.name, "."); strings.HasPrefix(name, "Err") {
			rows = append(rows, i)
		}
	}
	for _, i := range rows {
		for _, j := range rows {
			a, b := errorRows[i], errorRows[j]
			wrapped := fmt.Errorf("list things: %w", a.err)
			if got, want := errors.Is(wrapped, b.err), i == j; got != want {
				t.Errorf("errors.Is(%s, %s) = %v, want %v", a.name, b.name, got, want)
			}
		}
	}
}

func TestErrorDetail(t *testing.T) {
	t.Run("a user error shows its words whatever wraps it", func(t *testing.T) {
		err := fmt.Errorf("disable %q: %w", "ann", user.ErrLastAdmin)
		status, body := httpx.Error(err)
		want := wire.Error{Code: errcode.LastAdmin, Message: "the last active admin cannot be disabled or demoted; make another person an admin first"}
		if diff := cmp.Diff(want, body); status != http.StatusConflict || diff != "" {
			t.Errorf("Error(%v) = %d, want %d; body (-want +got):\n%s", err, status, http.StatusConflict, diff)
		}
	})
	t.Run("an identity without an issuer names what was refused", func(t *testing.T) {
		err := fmt.Errorf("link identity: %w", user.ErrInvalidIdentity)
		status, body := httpx.Error(err)
		want := wire.Error{Code: errcode.InvalidArgument, Message: "link identity: user: identity needs an issuer and a subject"}
		if diff := cmp.Diff(want, body); status != http.StatusUnprocessableEntity || diff != "" {
			t.Errorf("Error(%v) = %d, want %d; body (-want +got):\n%s", err, status, http.StatusUnprocessableEntity, diff)
		}
	})
	t.Run("an artifact error keeps its own message", func(t *testing.T) {
		err := artifact.Errorf(artifact.ErrSlugTaken, "slug %q is already taken", "demo")
		status, body := httpx.Error(err)
		want := wire.Error{Code: errcode.SlugTaken, Message: `slug "demo" is already taken`}
		if diff := cmp.Diff(want, body); status != http.StatusConflict || diff != "" {
			t.Errorf("Error(%v) = %d, want %d; body (-want +got):\n%s", err, status, http.StatusConflict, diff)
		}
	})
	t.Run("an offset mismatch carries the staged size", func(t *testing.T) {
		err := fmt.Errorf("append: %w", &upload.OffsetMismatchError{Path: "a", Current: 7})
		_, body := httpx.Error(err)
		if body.Current == nil || *body.Current != 7 {
			t.Errorf("Error(%v).Current = %v, want 7", err, body.Current)
		}
	})
	t.Run("a body over the limit names the limit", func(t *testing.T) {
		err := &http.MaxBytesError{Limit: 10}
		_, body := httpx.Error(err)
		if want := "request body exceeds 10 B"; body.Message != want {
			t.Errorf("Error(%v).Message = %q, want %q", err, body.Message, want)
		}
	})
	t.Run("an unknown error keeps its text to itself", func(t *testing.T) {
		err := errors.New("secret detail")
		_, body := httpx.Error(err)
		if want := "internal error"; body.Message != want {
			t.Errorf("Error(%v).Message = %q, want %q", err, body.Message, want)
		}
	})
	t.Run("a code Error does not know is a server error", func(t *testing.T) {
		err := &artifact.Error{Code: "made_up", Message: "x"}
		if status, _ := httpx.Error(err); status != http.StatusInternalServerError {
			t.Errorf("Error(%v) = %d, want %d", err, status, http.StatusInternalServerError)
		}
	})
}

func TestDigestMismatch(t *testing.T) {
	if status, body := httpx.Error(artifact.ErrDigestMismatch); status != http.StatusUnprocessableEntity || body.Code != errcode.DigestMismatch {
		t.Errorf("Error(ErrDigestMismatch) = %d %+v", status, body)
	}
}

func TestAccountErrors(t *testing.T) {
	status, body := httpx.Error(fmt.Errorf("user: invite %q: %w", "ana", user.ErrHasPassword))
	if status != http.StatusUnprocessableEntity || body.Code != errcode.InvalidArgument || !strings.Contains(body.Message, "reset link") {
		t.Errorf("ErrHasPassword = %d %+v", status, body)
	}
	status, body = httpx.Error(fmt.Errorf("user: check password: %w", user.ErrBusy))
	if status != http.StatusServiceUnavailable || body.Code != errcode.Busy || !slices.Contains(errcode.Codes, errcode.Busy) {
		t.Errorf("ErrBusy = %d %+v", status, body)
	}
}

func TestPageCode(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusOK: "", http.StatusSeeOther: "", http.StatusBadRequest: errcode.InvalidArgument,
		http.StatusUnauthorized: errcode.Unauthorized, http.StatusForbidden: errcode.Forbidden, http.StatusNotFound: errcode.NotFound,
		http.StatusConflict: errcode.InvalidArgument, http.StatusUnprocessableEntity: errcode.InvalidArgument,
		http.StatusTooManyRequests: errcode.RateLimited, http.StatusInternalServerError: errcode.Internal,
		http.StatusInsufficientStorage: errcode.Internal,
	} {
		if got := httpx.PageCode(status); got != want {
			t.Errorf("PageCode(%d) = %q, want %q", status, got, want)
		}
		if got := httpx.PageCode(status); got != "" && !slices.Contains(errcode.Codes, got) {
			t.Errorf("PageCode(%d) = %q, which is not one of the API's codes", status, got)
		}
	}
}
