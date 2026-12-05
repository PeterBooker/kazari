package httpapi

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/instrument"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

func TestBusyAnswersRetryAfter(t *testing.T) {
	var logged strings.Builder
	b := newBase(slog.New(slog.NewTextHandler(&logged, nil)), artifact.Links{}, instrument.Providers{})
	w := httptest.NewRecorder()
	b.WriteError(w, httptest.NewRequest(http.MethodPost, "/v1/invites", nil), fmt.Errorf("user: redeem: %w", user.ErrBusy))

	var body wire.ErrorResponse
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusServiceUnavailable || body.Error.Code != errcode.Busy || w.Header().Get("Retry-After") != "5" {
		t.Errorf("status %d, code %q, Retry-After %q; want 503, busy, 5", w.Code, body.Error.Code, w.Header().Get("Retry-After"))
	}
	if logged.Len() != 0 {
		t.Errorf("a busy answer was logged: %s", logged.String())
	}
}
