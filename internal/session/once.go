package session

import (
	"crypto/rand"
	"errors"
	"time"

	"github.com/PeterBooker/kazari/internal/seal"
)

const OnceField = "once"

// onceTTL is how long a form may stay open and a used value is remembered.
const onceTTL = 12 * time.Hour

var (
	// ErrFormUsed: the form was sent before, e.g. by a reload.
	ErrFormUsed = errors.New("session: form already sent")
	// ErrFormExpired: the value is missing, another session's, or older than the form may stay open or than the server.
	ErrFormExpired = errors.New("session: form expired")
)

// Once returns a value for a form whose POST must take effect once (e.g. one
// that shows a secret once); Claim takes it the first time. Every page load gets another.
func (s *Session) Once() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand panics rather than fail
	return s.m.once.Seal(s.oncePurpose(), b[:])
}

// Claim returns ErrFormUsed when the value was taken before, ErrFormExpired when
// it is not a live value of this session.
func (s *Session) Claim(value string) error {
	_, err := s.m.once.Open(s.oncePurpose(), value)
	switch {
	case errors.Is(err, seal.ErrUsed):
		return ErrFormUsed
	case err != nil:
		return ErrFormExpired
	}
	return nil
}

func (s *Session) oncePurpose() string {
	return "once\x00" + s.host + "\x00" + s.token
}
