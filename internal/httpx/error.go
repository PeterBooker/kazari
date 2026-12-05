package httpx

import (
	"errors"
	"net/http"
	"time"

	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/wire"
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
func Error(err error) (int, wire.Error) {
	if re, ok := errors.AsType[resumable](err); ok {
		cur := re.Resume()
		return http.StatusConflict, wire.Error{Code: errcode.OffsetMismatch, Message: re.Error(), Current: &cur}
	}
	if code, msg, ok := errcode.Public(err); ok {
		return errcode.Status(code), wire.Error{Code: code, Message: msg}
	}
	if mbe, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return http.StatusRequestEntityTooLarge, wire.Error{Code: errcode.TooLarge, Message: "request body exceeds " + bytesize.Format(mbe.Limit)}
	}
	return http.StatusInternalServerError, wire.Error{Code: errcode.Internal, Message: "internal error"}
}

func errorResponse(err error) (int, wire.Error, time.Duration) {
	if se, ok := errors.AsType[*StatusError](err); ok {
		return se.Status, wire.Error{Code: se.Code, Message: se.Message}, se.RetryAfter
	}
	status, body := Error(err)
	if body.Code == errcode.Busy {
		return status, body, busyRetryAfter
	}
	return status, body, 0
}

// busyRetryAfter: a password hash takes well under a second, so the queue is short-lived.
const busyRetryAfter = 5 * time.Second

// PageCode gives a page's status the API's error code, so traces read the same whichever surface failed. A 2xx or 3xx has none.
func PageCode(status int) string {
	switch {
	case status < http.StatusBadRequest:
		return ""
	case status == http.StatusUnauthorized:
		return errcode.Unauthorized
	case status == http.StatusForbidden:
		return errcode.Forbidden
	case status == http.StatusNotFound:
		return errcode.NotFound
	case status == http.StatusTooManyRequests:
		return errcode.RateLimited
	case status >= http.StatusInternalServerError:
		return errcode.Internal
	}
	return errcode.InvalidArgument
}
