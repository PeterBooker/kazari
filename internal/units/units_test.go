package units_test

import (
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/units"
)

func TestParseBytes(t *testing.T) {
	tests := []struct {
		in   string
		want units.Bytes
	}{
		{"0", 0},
		{"52428800", 50 * units.MiB},
		{"50MiB", 50 * units.MiB},
		{"2GiB", 2 * units.GiB},
		{"4 MiB", 4 * units.MiB},
		{"4mib", 4 * units.MiB},
		{"1KiB", 1024},
		{"1TiB", units.TiB},
		{"10B", 10},
		{"1KB", 1000},
		{"3mb", 3_000_000},
		{"1GB", 1_000_000_000},
		{"2TB", 2_000_000_000_000},
		{" 7 KiB ", 7 * units.KiB},
	}
	for _, tt := range tests {
		got, err := units.ParseBytes(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("ParseBytes(%q) = %d, %v; want %d", tt.in, got, err, tt.want)
		}
	}

	for _, in := range []string{"", "MiB", "-1MiB", "1.5GiB", "10 PiB", "1 MiBs", "abc", "9999999999TiB", "99999999999999999999"} {
		if got, err := units.ParseBytes(in); err == nil {
			t.Errorf("ParseBytes(%q) = %d, want error", in, got)
		}
	}
}

func TestParseMemory(t *testing.T) {
	tests := []struct {
		in   string
		want units.Memory
		text string
	}{
		{"0", units.Memory{}, "0B"},
		{"64MiB", units.Memory{Size: 64 * units.MiB}, "64MiB"},
		{"52428800", units.Memory{Size: 50 * units.MiB}, "50MiB"},
		{"5%", units.Memory{Share: 500}, "5%"},
		{" 5 % ", units.Memory{Share: 500}, "5%"},
		{"2.5%", units.Memory{Share: 250}, "2.5%"},
		{"0.25%", units.Memory{Share: 25}, "0.25%"},
		{"12.50%", units.Memory{Share: 1250}, "12.5%"},
		{"100%", units.Memory{Share: 10000}, "100%"},
	}
	for _, tt := range tests {
		got, err := units.ParseMemory(tt.in)
		if err != nil || got != tt.want || got.String() != tt.text {
			t.Errorf("ParseMemory(%q) = %+v (%q), %v; want %+v (%q)", tt.in, got, got.String(), err, tt.want, tt.text)
		}
	}
	for _, in := range []string{"", "%", "0%", "0.0%", "-5%", "+5%", "5.%", ".5%", "5.125%", "101%", "1000%", "5%%", "5 percent",
		"1e1%", "NaN%", "5MiB%", "-1MiB", "lots"} {
		if got, err := units.ParseMemory(in); err == nil {
			t.Errorf("ParseMemory(%q) = %+v, want error", in, got)
		}
	}
}

func TestBytesString(t *testing.T) {
	tests := []struct {
		in   units.Bytes
		want string
	}{
		{0, "0B"},
		{1000, "1000B"},
		{1024, "1KiB"},
		{1536 * units.KiB, "1536KiB"},
		{50 * units.MiB, "50MiB"},
		{2 * units.GiB, "2GiB"},
		{3 * units.TiB, "3TiB"},
	}
	for _, tt := range tests {
		if got := tt.in.String(); got != tt.want {
			t.Errorf("Bytes(%d).String() = %q, want %q", int64(tt.in), got, tt.want)
		}
		var back units.Bytes
		if err := back.UnmarshalText([]byte(tt.want)); err != nil || back != tt.in {
			t.Errorf("round trip %q = %d, %v", tt.want, back, err)
		}
	}
}

func TestParseDuration(t *testing.T) {
	tests := []struct {
		in   string
		want time.Duration
	}{
		{"0", 0},
		{"15m", 15 * time.Minute},
		{"1h", time.Hour},
		{"336h", 14 * 24 * time.Hour},
		{"14d", 14 * 24 * time.Hour},
		{"1d12h", 36 * time.Hour},
		{"2w", 14 * 24 * time.Hour},
		{"1w2d3h", 9*24*time.Hour + 3*time.Hour},
		{"0d", 0},
		{"1h30m", 90 * time.Minute},
		{"500ms", 500 * time.Millisecond},
	}
	for _, tt := range tests {
		got, err := units.ParseDuration(tt.in)
		if err != nil || got.Std() != tt.want {
			t.Errorf("ParseDuration(%q) = %v, %v; want %v", tt.in, got, err, tt.want)
		}
	}

	for _, in := range []string{"", "d", "14", "-1d", "+1d", "1.5d", "1d-2h", "1dx", "soon", "999999999d"} {
		if got, err := units.ParseDuration(in); err == nil {
			t.Errorf("ParseDuration(%q) = %v, want error", in, got)
		}
	}
}

func TestDurationString(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want string
	}{
		{0, "0s"},
		{time.Hour, "1h"},
		{15 * time.Minute, "15m"},
		{90 * time.Minute, "1h30m"},
		{14 * 24 * time.Hour, "336h"},
		{time.Hour + 30*time.Second, "1h0m30s"},
		{1500 * time.Millisecond, "1.5s"},
	}
	for _, tt := range tests {
		if got := units.Duration(tt.in).String(); got != tt.want {
			t.Errorf("Duration(%v).String() = %q, want %q", tt.in, got, tt.want)
		}
		var back units.Duration
		if err := back.UnmarshalText([]byte(tt.want)); err != nil || back.Std() != tt.in {
			t.Errorf("round trip %q = %v, %v", tt.want, back, err)
		}
	}
}
