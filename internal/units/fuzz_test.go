package units_test

import (
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

func FuzzParseBytes(f *testing.F) {
	for _, s := range []string{"4MiB", "1000 KB", "52428800", "2 GiB", "1tib", "0", "1536KiB", "5B", " 7 mb ", "9223372036854775807",
		"9223372036854775808", "8388608TiB", "8388607TiB", "-1", "1.5MiB", "MiB", "1 XB", "1KiBB", "", "١"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		b, err := units.ParseBytes(s)
		if err != nil {
			if b != 0 {
				t.Errorf("ParseBytes(%q) = %d with an error, want 0", s, b)
			}
			return
		}
		if b < 0 {
			t.Errorf("ParseBytes(%q) = %d, want a size from 0", s, b)
		}
		if again, err := units.ParseBytes(b.String()); err != nil || again != b {
			t.Errorf("ParseBytes(%q) = %d, %v, want %d", b.String(), again, err, b)
		}
		var u units.Bytes
		if err := u.UnmarshalText([]byte(s)); err != nil || u != b {
			t.Errorf("UnmarshalText(%q) = %d, %v, want %d", s, u, err, b)
		}
	})
}

func FuzzParseMemory(f *testing.F) {
	for _, s := range []string{"5%", "2.5%", "0.25%", "12.50%", "100%", "101%", "0%", "0", "64MiB", " 5 % ", "-5%", "+5%", "5.%",
		".5%", "5.125%", "%", "5%%", "1e1%", "NaN%", "５%", "9223372036854775807", "8388608TiB", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		m, err := units.ParseMemory(s)
		if err != nil {
			if m != (units.Memory{}) {
				t.Errorf("ParseMemory(%q) = %+v with an error, want the zero value", s, m)
			}
			return
		}
		if m.Size < 0 || m.Share < 0 || m.Share > 100*100 || m.Share > 0 && m.Size != 0 {
			t.Errorf("ParseMemory(%q) = %+v, want a size from 0 or a share of at most 100%%", s, m)
		}
		if again, err := units.ParseMemory(m.String()); err != nil || again != m {
			t.Errorf("ParseMemory(%q) = %+v, %v, want %+v", m.String(), again, err, m)
		}
		var u units.Memory
		if err := u.UnmarshalText([]byte(s)); err != nil || u != m {
			t.Errorf("UnmarshalText(%q) = %+v, %v, want %+v", s, u, err, m)
		}
		if n := m.Of(1 << 40); n < 0 || n > 1<<40 && m.Share > 0 {
			t.Errorf("%+v.Of(1 TiB) = %d, want from 0 to 1 TiB", m, n)
		}
	})
}

func FuzzParseDuration(f *testing.F) {
	for _, s := range []string{"15m", "336h", "14d", "2w", "1w2d", "1w-1h", "1d12h", "0", "0d", "1h0m0s", "90s", "1.5h", "-5m", " 2d ", "106751d", "106752d",
		"106751d23h47m16.854775807s", "106751d24h", "1d-1h", "1d+1h", "-1d", "1.5d", "d", "1d1d", "5", "1dh", "", "١d"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		d, err := units.ParseDuration(s)
		if err != nil {
			if d != 0 {
				t.Errorf("ParseDuration(%q) = %d with an error, want 0", s, d)
			}
			return
		}
		if again, err := units.ParseDuration(d.String()); err != nil || again != d {
			t.Errorf("ParseDuration(%q) = %d, %v, want %d", d.String(), again, err, d)
		}
		if std, err := time.ParseDuration(strings.TrimSpace(s)); err == nil && std != d.Std() {
			t.Errorf("ParseDuration(%q) = %v, want %v as time.ParseDuration gives", s, d.Std(), std)
		}
		if days, rest, ok := strings.Cut(strings.TrimSpace(s), "d"); ok && rest != "" {
			whole, err1 := units.ParseDuration(days + "d")
			part, err2 := units.ParseDuration(rest)
			if err1 != nil || err2 != nil || whole+part != d {
				t.Errorf("ParseDuration(%q) = %v, want %v (%v) and %v (%v) together", s, d, whole, err1, part, err2)
			}
		}
	})
}
