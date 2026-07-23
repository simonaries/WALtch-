package postgresql

import (
	"strings"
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

func TestPgLiteral(t *testing.T) {
	tests := []struct {
		name string
		v    interface{}
		want string
	}{
		{"nil", nil, "NULL"},
		{"bool true", true, "TRUE"},
		{"bool false", false, "FALSE"},
		{"integer", float64(42), "42"},
		{"float", float64(3.14), "3.14"},
		{"string", "hello", "'hello'"},
		{"string with quote", "it's", "'it''s'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pgLiteral(tt.v); got != tt.want {
				t.Errorf("pgLiteral(%v) = %q, want %q", tt.v, got, tt.want)
			}
		})
	}
}

func TestQuoteIdent(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"simple", "users", `"users"`},
		{"schema", "public", `"public"`},
		{"with quote", `a"b`, `"a""b"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := quoteIdent(tt.input); got != tt.want {
				t.Errorf("quoteIdent(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestChangeToSQL_Insert(t *testing.T) {
	r := newWalReplayer(config.Database{})
	ch := walChange{
		Kind:         "insert",
		Schema:       "public",
		Table:        "users",
		ColumnNames:  []string{"id", "name"},
		ColumnValues: []interface{}{float64(1), "Alice"},
	}
	got := r.changeToSQL(ch)
	want := `INSERT INTO "public"."users" ("id", "name") VALUES (1, 'Alice');` + "\n"
	if got != want {
		t.Errorf("changeToSQL(insert) = %q, want %q", got, want)
	}
}

func TestChangeToSQL_Update(t *testing.T) {
	r := newWalReplayer(config.Database{})
	ch := walChange{
		Kind:         "update",
		Schema:       "public",
		Table:        "users",
		ColumnNames:  []string{"id", "name"},
		ColumnValues: []interface{}{float64(1), "Alice"},
		OldKeys: &walOldKeys{
			KeyNames:  []string{"id"},
			KeyValues: []interface{}{float64(1)},
		},
	}
	got := r.changeToSQL(ch)
	if want := `UPDATE "public"."users" SET`; !strings.Contains(got, want) {
		t.Errorf("changeToSQL(update) = %q, want to contain %q", got, want)
	}
	if want := `WHERE "id" = 1`; !strings.Contains(got, want) {
		t.Errorf("changeToSQL(update) = %q, want to contain %q", got, want)
	}
}

func TestChangeToSQL_Delete(t *testing.T) {
	r := newWalReplayer(config.Database{})
	ch := walChange{
		Kind:   "delete",
		Schema: "public",
		Table:  "users",
		OldKeys: &walOldKeys{
			KeyNames:  []string{"id"},
			KeyValues: []interface{}{float64(1)},
		},
	}
	got := r.changeToSQL(ch)
	want := `DELETE FROM "public"."users" WHERE "id" = 1;` + "\n"
	if got != want {
		t.Errorf("changeToSQL(delete) = %q, want %q", got, want)
	}
}

func TestChangeToSQL_Truncate(t *testing.T) {
	r := newWalReplayer(config.Database{})
	ch := walChange{
		Kind:   "truncate",
		Schema: "public",
		Table:  "users",
	}
	got := r.changeToSQL(ch)
	want := `TRUNCATE TABLE "public"."users";` + "\n"
	if got != want {
		t.Errorf("changeToSQL(truncate) = %q, want %q", got, want)
	}
}

func TestChangeToSQL_UnknownKind(t *testing.T) {
	r := newWalReplayer(config.Database{})
	ch := walChange{Kind: "unknown"}
	if got := r.changeToSQL(ch); got != "" {
		t.Errorf("changeToSQL(unknown) = %q, want empty", got)
	}
}
