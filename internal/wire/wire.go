// Package wire holds what every answer of the REST API shares: the error body, the bare
// acknowledgement and the health answer. Each feature declares its own wire types beside
// its domain types; these are here because the server and the client both need them, and
// the rate limiter, below the REST mechanism, writes the error body itself.
package wire

// Error is the body of every error answer, under "error".
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Current is set on upload_offset_mismatch: the staged size to resume from.
	Current *int64 `json:"current,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

type ErrorResponse struct {
	Error Error `json:"error"`
}

type OK struct {
	OK bool `json:"ok"`
}

type Health struct {
	Status  string `json:"status"`
	Version string `json:"version,omitempty"` // admin host only
}
