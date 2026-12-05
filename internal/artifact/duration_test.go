package artifact_test

import (
	"errors"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
)

func TestParseDuration(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want time.Duration
		err  error
	}{
		{name: "empty", in: "", want: 0},
		{name: "blank", in: "  ", want: 0},
		{name: "hours", in: "72h", want: 72 * time.Hour},
		{name: "days", in: "14d", want: 14 * 24 * time.Hour},
		{name: "weeks", in: "2w", want: 14 * 24 * time.Hour},
		{name: "days and hours", in: "1d12h", want: 36 * time.Hour},
		{name: "weeks and days", in: "1w2d", want: 9 * 24 * time.Hour},
		{name: "days after hours", in: "12h1d", err: artifact.ErrInvalidArgument},
		{name: "signed after days", in: "1d-2h", err: artifact.ErrInvalidArgument},
		{name: "spaces around", in: " 90m ", want: 90 * time.Minute},
		{name: "zero", in: "0", err: artifact.ErrInvalidArgument},
		{name: "zero days", in: "0d", err: artifact.ErrInvalidArgument},
		{name: "negative", in: "-1h", err: artifact.ErrInvalidArgument},
		{name: "negative days", in: "-3d", err: artifact.ErrInvalidArgument},
		{name: "part of a day", in: "1.5d", err: artifact.ErrInvalidArgument},
		{name: "no unit", in: "72", err: artifact.ErrInvalidArgument},
		{name: "not a duration", in: "soon", err: artifact.ErrInvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := artifact.ParseDuration("expires_in", tt.in)
			if got != tt.want || !errors.Is(err, tt.err) {
				t.Errorf("ParseDuration(%q) = %v, %v, want %v, %v", tt.in, got, err, tt.want, tt.err)
			}
		})
	}
}
