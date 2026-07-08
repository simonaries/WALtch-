package h2

import (
	"strings"
	"testing"
)

func TestCleanH2Script_RemovesFraming(t *testing.T) {
	raw := `-- some header
+----+------+
| ID | NAME |
+----+------+
| 1  | Bob  |
+----+------+
INSERT INTO PUBLIC.USERS VALUES (1, 'Bob');
`
	cleaned := cleanH2Script(raw)
	if strings.Contains(cleaned, "+----+") {
		t.Errorf("separator not stripped: %q", cleaned)
	}
	if strings.Contains(cleaned, "| ID |") {
		t.Errorf("header row not stripped: %q", cleaned)
	}
	if !strings.Contains(cleaned, "INSERT INTO PUBLIC.USERS VALUES") {
		t.Errorf("SCRIPT output dropped: %q", cleaned)
	}
}

func TestCleanH2Script_KeepsBlankLines(t *testing.T) {
	raw := "SELECT 1;\n\nINSERT INTO x VALUES (1);"
	cleaned := cleanH2Script(raw)
	if !strings.Contains(cleaned, "SELECT 1;") {
		t.Errorf("blank line handling dropped SQL: %q", cleaned)
	}
}
