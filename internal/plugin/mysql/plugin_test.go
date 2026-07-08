package mysql

import (
	"strings"
	"testing"

	"waltch/internal/model"
)

func TestParseBinlogPosition_FileAndPos(t *testing.T) {
	dump := []byte(`-- dump header
CHANGE MASTER TO MASTER_LOG_FILE='mysql-bin.000003', MASTER_LOG_POS=12345;
SET @@GLOBAL.GTID_PURGED='3E11FA47-71CA-11E1-9E33-C80AA9429562:1-5';
CREATE TABLE foo (id INT);
`)
	pos := parseBinlogPosition(dump)
	if pos.File != "mysql-bin.000003" {
		t.Errorf("file = %q, want mysql-bin.000003", pos.File)
	}
	if pos.Offset != 12345 {
		t.Errorf("offset = %d, want 12345", pos.Offset)
	}
	wantGTID := "3E11FA47-71CA-11E1-9E33-C80AA9429562:1-5"
	if pos.GTID != wantGTID {
		t.Errorf("gtid = %q, want %q", pos.GTID, wantGTID)
	}
}

func TestParseBinlogPosition_Empty(t *testing.T) {
	pos := parseBinlogPosition([]byte("nothing here"))
	if pos != (model.LogPosition{}) {
		t.Errorf("expected zero value, got %+v", pos)
	}
}

func TestParseBinlogPosition_MySQL80GTID(t *testing.T) {
	// MySQL 8.0 emits GTID_PURGED with a versioned comment: /*!80000 '+'*/
	dump := []byte(`-- GTID state at the beginning of the backup
SET @@GLOBAL.GTID_PURGED=/*!80000 '+'*/ '9fb5384a-7adc-11f1-99b9-c2f40c46be6e:1-15';
-- CHANGE MASTER TO MASTER_LOG_FILE='mysql-bin.000003', MASTER_LOG_POS=2380;
`)
	pos := parseBinlogPosition(dump)
	if pos.File != "mysql-bin.000003" {
		t.Errorf("file = %q, want mysql-bin.000003", pos.File)
	}
	if pos.Offset != 2380 {
		t.Errorf("offset = %d, want 2380", pos.Offset)
	}
	wantGTID := "9fb5384a-7adc-11f1-99b9-c2f40c46be6e:1-15"
	if pos.GTID != wantGTID {
		t.Errorf("gtid = %q, want %q", pos.GTID, wantGTID)
	}
}

func TestStringLiteral_Escaping(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"hello", "'hello'"},
		{"it's me", "'it''s me'"},
		{`back\slash`, `'back\\slash'`},
	}
	for _, c := range cases {
		got := stringLiteral(c.in)
		if got != c.want {
			t.Errorf("stringLiteral(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestEncodeColumnValue(t *testing.T) {
	if got := encodeColumnValue(nil); got != "NULL" {
		t.Errorf("nil -> %q, want NULL", got)
	}
	if got := encodeColumnValue(int64(42)); got != "42" {
		t.Errorf("int64 -> %q", got)
	}
	if got := encodeColumnValue([]byte("hello")); got != "'hello'" {
		t.Errorf("[]byte -> %q, want 'hello'", got)
	}
	if got := encodeColumnValue(true); got != "1" {
		t.Errorf("true -> %q, want 1", got)
	}
	if got := encodeColumnValue(false); got != "0" {
		t.Errorf("false -> %q, want 0", got)
	}
}

func TestReplayer_RenderWriteRows(t *testing.T) {
	r := &replayer{}
	rec := eventRecord{
		Type:   "WriteRows",
		Schema: "app",
		Tbl:    "users",
		Rows:   [][]string{{"1", "'Alice'", "'a@example.com'"}},
	}
	got := r.recordToSQL(rec)
	if !strings.Contains(got, "INSERT INTO `app`.`users` VALUES (1, 'Alice', 'a@example.com');") {
		t.Errorf("unexpected SQL: %q", got)
	}
}

func TestReplayer_RenderDeleteRows(t *testing.T) {
	r := &replayer{}
	rec := eventRecord{
		Type:   "DeleteRows",
		Schema: "app",
		Tbl:    "users",
		Rows:   [][]string{{"1", "'Alice'"}},
	}
	got := r.recordToSQL(rec)
	if !strings.Contains(got, "DELETE FROM `app`.`users`") {
		t.Errorf("unexpected SQL: %q", got)
	}
	if !strings.Contains(got, "`col0` = 1") {
		t.Errorf("expected WHERE on col0, got: %q", got)
	}
}

func TestReplayer_RenderUpdateRows(t *testing.T) {
	r := &replayer{}
	rec := eventRecord{
		Type:   "UpdateRows",
		Schema: "app",
		Tbl:    "users",
		// [before, after]
		Rows: [][]string{{"1", "'old'"}, {"1", "'new'"}},
	}
	got := r.recordToSQL(rec)
	if !strings.Contains(got, "UPDATE `app`.`users` SET") {
		t.Errorf("unexpected SQL: %q", got)
	}
	if !strings.Contains(got, "`col1` = 'new'") {
		t.Errorf("expected SET col1='new', got: %q", got)
	}
	if !strings.Contains(got, "`col1` = 'old'") {
		t.Errorf("expected WHERE col1='old', got: %q", got)
	}
}

func TestReplayer_QueryEvent(t *testing.T) {
	r := &replayer{}
	rec := eventRecord{Type: "Query", DDL: "CREATE TABLE t (id INT)"}
	got := r.recordToSQL(rec)
	if !strings.HasSuffix(got, ";\n") {
		t.Errorf("expected trailing semicolon-newline, got: %q", got)
	}
}

func TestReplayer_XIDEvent(t *testing.T) {
	r := &replayer{}
	rec := eventRecord{Type: "XID"}
	got := r.recordToSQL(rec)
	if got != "COMMIT;\n" {
		t.Errorf("XID -> %q, want COMMIT;\\n", got)
	}
}
