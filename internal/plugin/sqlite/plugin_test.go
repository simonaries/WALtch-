package sqlite

import (
	"regexp"
	"testing"
)

func TestCleanSqliteDump(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "removes PRAGMA statements",
			input: `PRAGMA foreign_keys=ON;
PRAGMA schema_version;
CREATE TABLE users (id INT);`,
			expected: `-- pragma stripped for restore
-- pragma stripped for restore
CREATE TABLE users (id INT);`,
		},
		{
			name: "preserves SQL statements",
			input: `CREATE TABLE users (id INT);
INSERT INTO users VALUES (1);
SELECT * FROM users;`,
			expected: `CREATE TABLE users (id INT);
INSERT INTO users VALUES (1);
SELECT * FROM users;`,
		},
		{
			name: "removes multiple PRAGMAs",
			input: `PRAGMA auto_vacuum=INCREMENTAL;
PRAGMA cache_size=-20000;
PRAGMA journal_mode=WAL;
BEGIN TRANSACTION;`,
			expected: `-- pragma stripped for restore
-- pragma stripped for restore
-- pragma stripped for restore
BEGIN TRANSACTION;`,
		},
		{
			name:     "empty input",
			input:    "",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(cleanSqliteDump([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("cleanSqliteDump() = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestSqlitePragmaRe(t *testing.T) {
	re := regexp.MustCompile(`(?m)^PRAGMA\s+.*;\s*$`)

	matches := []string{
		`PRAGMA foreign_keys=ON;`,
		`PRAGMA schema_version;`,
		`PRAGMA auto_vacuum=INCREMENTAL;`,
		`PRAGMA cache_size=-20000;`,
		`PRAGMA journal_mode=WAL;`,
	}

	noMatches := []string{
		`CREATE TABLE users (id INT);`,
		`INSERT INTO users VALUES (1);`,
		`BEGIN TRANSACTION;`,
		`COMMIT;`,
		`SELECT * FROM users;`,
	}

	for _, s := range matches {
		if !re.MatchString(s) {
			t.Errorf("sqlitePragmaRe should match %q", s)
		}
	}

	for _, s := range noMatches {
		if re.MatchString(s) {
			t.Errorf("sqlitePragmaRe should NOT match %q", s)
		}
	}
}

func TestNewBackupID(t *testing.T) {
	id := newBackupID()
	if len(id) != 6 {
		t.Errorf("newBackupID() = %q, want 6 characters", id)
	}
	for _, c := range id {
		if !((c >= 'a' && c <= 'f') || (c >= '0' && c <= '9')) {
			t.Errorf("newBackupID() contains invalid character %q", c)
		}
	}
}