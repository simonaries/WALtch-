package h2

import (
	"testing"
)

func TestNewGenerationID(t *testing.T) {
	id := newGenerationID()
	if len(id) != 16 {
		t.Errorf("newGenerationID() length = %d, want 16", len(id))
	}
	for _, c := range id {
		if !((c >= 'a' && c <= 'f') || (c >= '0' && c <= '9')) {
			t.Errorf("newGenerationID() contains invalid hex character %q", c)
		}
	}
}

func TestNewGenerationID_Uniqueness(t *testing.T) {
	seen := make(map[string]bool, 1000)
	for i := 0; i < 1000; i++ {
		id := newGenerationID()
		if seen[id] {
			t.Errorf("duplicate generation ID %q after %d iterations", id, i)
		}
		seen[id] = true
	}
}

func TestParseModSum(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want int64
	}{
		{"plain marker", "Change\n@42@\n(1 row)", 42},
		{"zero", "@0@", 0},
		{"negative", "Change\n@-5@\n", -5},
		{"boxed table", "+----+\n| @42@ |\n+----+", 42},
		{"no marker", "some output without markers", 0},
		{"empty", "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseModSum(tt.out); got != tt.want {
				t.Errorf("parseModSum() = %d, want %d", got, tt.want)
			}
		})
	}
}
