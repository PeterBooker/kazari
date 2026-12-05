package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/PeterBooker/kazari/internal/artifact"
)

// JSONLimit is the body limit of a JSON request without inline files.
const JSONLimit = 1 << 20

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Invalid is a 422 invalid_argument whose message the client sees.
func Invalid(format string, args ...any) error {
	return artifact.Errorf(artifact.ErrInvalidArgument, format, args...)
}

// DecodeJSON rejects unknown fields, trailing data and bodies over limit
// (413). An empty body is a 422 unless optional, which leaves v as it is.
func DecodeJSON(w http.ResponseWriter, r *http.Request, limit int64, v any, optional bool) error {
	body := http.MaxBytesReader(w, r.Body, limit)
	return DecodeStrict(body, v, optional)
}

func DecodeStrict(rd io.Reader, v any, optional bool) error {
	dec := json.NewDecoder(rd)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			if optional {
				return nil
			}
			return Invalid("a JSON request body is required")
		}
		return BodyError("malformed JSON body", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			if mbe := maxBytesErr(err); mbe != nil {
				return mbe
			}
		}
		return Invalid("unexpected data after the JSON body")
	}
	return nil
}

// BodyError is a body over its limit as such, and any other read error as invalid, naming what was read.
func BodyError(what string, err error) error {
	if mbe := maxBytesErr(err); mbe != nil {
		return mbe
	}
	return Invalid("%s: %v", what, err)
}

func maxBytesErr(err error) error {
	if mbe, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return mbe
	}
	return nil
}

func QueryBool(r *http.Request, name string) (bool, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		return false, Invalid("%s must be true or false", name)
	}
	return b, nil
}

func QueryInt(r *http.Request, name string) (int, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, Invalid("%s must be a non-negative integer", name)
	}
	return n, nil
}
