package artifact

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// ParseDuration reads a Go duration optionally led by weeks and days ("1d12h"). Empty is 0; field names the input in the ErrInvalidArgument.
func ParseDuration(field, s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	d, ok := parseLongDuration(s)
	if !ok || d <= 0 {
		return 0, Errorf(ErrInvalidArgument, "%s %q must be a positive duration such as 72h, 14d or 2w", field, s)
	}
	return d, nil
}

const maxUnits = 10000

func parseLongDuration(s string) (time.Duration, bool) {
	var total time.Duration
	for _, u := range []struct {
		suffix byte
		unit   time.Duration
	}{{'w', 7 * 24 * time.Hour}, {'d', 24 * time.Hour}} {
		i := strings.IndexByte(s, u.suffix)
		if i <= 0 {
			continue
		}
		n, err := strconv.Atoi(s[:i])
		if err != nil || n < 0 || n > maxUnits || strings.ContainsAny(s[:i], "+-") {
			return 0, false
		}
		total += time.Duration(n) * u.unit
		s = s[i+1:]
	}
	if s == "" {
		return total, true
	}
	if s[0] == '+' || s[0] == '-' {
		return 0, false
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 || d > math.MaxInt64-total {
		return 0, false
	}
	return total + d, true
}
