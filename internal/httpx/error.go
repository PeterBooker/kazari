package httpx

import (
	"errors"
	"net/http"
	"time"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/errcode"
)

// StatusError is an answer no domain error describes, such as a missing route.
type StatusError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration // sent as Retry-After on 429
}

func (e *StatusError) Error() string { return e.Code + ": " + e.Message }

// resumable is an error that tells the client where to resume, as an upload's offset mismatch does.
type resumable interface {
	error
	Resume() int64
}

// Error turns unknown errors into 500 internal with a generic message so nothing leaks.
func Error(err error) (int, api.Error) {
	if re, ok := errors.AsType[resumable](err); ok {
		cur := re.Resume()
		return http.StatusConflict, api.Error{Code: api.CodeOffsetMismatch, Message: re.Error(), Current: &cur}
	}
	if code, msg, ok := errcode.Public(err); ok {
		return errcode.Status(code), api.Error{Code: code, Message: msg}
	}
	if mbe, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return http.StatusRequestEntityTooLarge, api.Error{Code: api.CodeTooLarge, Message: "request body exceeds " + bytesize.Format(mbe.Limit)}
	}
	return http.StatusInternalServerError, api.Error{Code: api.CodeInternal, Message: "internal error"}
}

func errorResponse(err error) (int, api.Error, time.Duration) {
	if se, ok := errors.AsType[*StatusError](err); ok {
		return se.Status, api.Error{Code: se.Code, Message: se.Message}, se.RetryAfter
	}
	status, body := Error(err)
	if body.Code == api.CodeBusy {
		return status, body, busyRetryAfter
	}
	return status, body, 0
}

// busyRetryAfter: a password hash takes well under a second, so the queue is short-lived.
const busyRetryAfter = 5 * time.Second
