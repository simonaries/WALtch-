package mysql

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
