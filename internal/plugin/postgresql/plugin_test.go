package postgresql

import (
	"regexp"
	"testing"
)

func TestStripPrivilegedStatements(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name: "removes SESSION_REPLICATION_ROLE",
			input: `SET SESSION_REPLICATION_ROLE = 'replica';
CREATE TABLE users (id INT);`,
			expected: `-- stripped for restore
CREATE TABLE users (id INT);`,
		},
		{
			name: "removes role",
			input: `SET role = 'admin';
SELECT * FROM users;`,
			expected: `-- stripped for restore
SELECT * FROM users;`,
		},
		{
			name: "removes search_path",
			input: `SET search_path = public, pg_catalog;
INSERT INTO users VALUES (1);`,
			expected: `-- stripped for restore
INSERT INTO users VALUES (1);`,
		},
		{
			name: "removes client_min_messages",
			input: `SET client_min_messages = WARNING;
DELETE FROM users WHERE id = 1;`,
			expected: `-- stripped for restore
DELETE FROM users WHERE id = 1;`,
		},
		{
			name: "removes row_security",
			input: `SET row_security = ON;
UPDATE users SET name = 'test';`,
			expected: `-- stripped for restore
UPDATE users SET name = 'test';`,
		},
		{
			name: "preserves normal SET statements",
			input: `SET NAMES 'utf8mb4';
SET TIME ZONE 'UTC';`,
			expected: `SET NAMES 'utf8mb4';
SET TIME ZONE 'UTC';`,
		},
		{
			name:     "empty input",
			input:    "",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := string(stripPrivilegedStatements([]byte(tt.input)))
			if result != tt.expected {
				t.Errorf("stripPrivilegedStatements() = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestPgPrivilegedRe(t *testing.T) {
	re := regexp.MustCompile(`(?m)^SET\s+(SESSION_REPLICATION_ROLE|role|search_path|client_min_messages|row_security).*;\s*$`)

	matches := []string{
		`SET SESSION_REPLICATION_ROLE = 'replica';`,
		`SET role = 'admin';`,
		`SET search_path = public;`,
		`SET client_min_messages = WARNING;`,
		`SET row_security = ON;`,
	}

	noMatches := []string{
		`SET NAMES 'utf8';`,
		`SET TIME ZONE 'UTC';`,
		`SELECT * FROM users;`,
		`CREATE TABLE test (id INT);`,
	}

	for _, s := range matches {
		if !re.MatchString(s) {
			t.Errorf("pgPrivilegedRe should match %q", s)
		}
	}

	for _, s := range noMatches {
		if re.MatchString(s) {
			t.Errorf("pgPrivilegedRe should NOT match %q", s)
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