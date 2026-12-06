package dashboard

import "testing"

func TestTrend(t *testing.T) {
	tests := []struct {
		now, before int64
		want        string
	}{
		{0, 0, "none in the week before either"},
		{3, 0, "none in the week before"},
		{4, 4, "the same as the week before"},
		{6, 4, "up 50% on the week before"},
		{1, 4, "down 75% on the week before"},
		{1000, 1001, "about the same as the week before"},
	}
	for _, tt := range tests {
		if got := trend(tt.now, tt.before); got != tt.want {
			t.Errorf("trend(%d, %d) = %q, want %q", tt.now, tt.before, got, tt.want)
		}
	}
}
