package sqlite

import (
	"testing"

	"waltch/internal/config"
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

func TestWalPath(t *testing.T) {
	tests := []struct {
		name   string
		dbPath string
		want   string
	}{
		{"absolute", "/var/db/test.db", "/var/db/test.db-wal"},
		{"relative", "data.db", "data.db-wal"},
		{"with extension", "app.sqlite3", "app.sqlite3-wal"},
		{"empty", "", "-wal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Database{FilePath: tt.dbPath}
			if got := walPath(cfg); got != tt.want {
				t.Errorf("walPath() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIsSnapshotPath(t *testing.T) {
	tests := []struct {
		name string
		path string
		want bool
	}{
		{"snapshot db.gz", "sqlite/stream/i/gen1/snapshot_a.db.gz", true},
		{"wal segment", "sqlite/stream/i/gen1/seg_0.wal.gz", false},
		{"plain db", "backups/test.db", false},
		{"sql dump", "backups/test.sql.gz", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isSnapshotPath(tt.path); got != tt.want {
				t.Errorf("isSnapshotPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}
