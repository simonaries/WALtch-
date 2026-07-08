package mysql

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"waltch/internal/config"
	"waltch/internal/model"
	"waltch/internal/storage"
)

// replayer converts stored binlog JSONL events back into SQL and replays them.
type replayer struct {
	cfg config.Database
}

func newReplayer(cfg config.Database) *replayer { return &replayer{cfg: cfg} }

// Replay downloads an incremental backup, converts events to SQL, and applies them.
// It stops replaying events whose timestamp is after stopAt.
func (r *replayer) Replay(ctx context.Context, s storage.Storage, meta model.BackupMetadata, stopAt time.Time) error {
	if len(meta.StoragePaths) == 0 {
		return nil
	}
	for _, path := range meta.StoragePaths {
		if err := r.replaySegment(ctx, s, path, stopAt); err != nil {
			return err
		}
	}
	return nil
}

func (r *replayer) replaySegment(ctx context.Context, s storage.Storage, path string, stopAt time.Time) error {
	rc, err := s.Download(ctx, path)
	if err != nil {
		return fmt.Errorf("download segment %s: %w", path, err)
	}
	defer rc.Close()

	var sqlBuf strings.Builder
	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec eventRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if !stopAt.IsZero() && rec.TS > stopAt.Unix() {
			break
		}
		if stmts := r.recordToSQL(rec); stmts != "" {
			sqlBuf.WriteString(stmts)
		}
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return fmt.Errorf("scan segment %s: %w", path, err)
	}
	if sqlBuf.Len() == 0 {
		return nil
	}
	if err := runMysql(ctx, r.cfg, []byte(sqlBuf.String())); err != nil {
		return fmt.Errorf("replay segment %s: %w", path, err)
	}
	return nil
}

// recordToSQL converts an eventRecord to SQL statements.
func (r *replayer) recordToSQL(rec eventRecord) string {
	switch rec.Type {
	case "Query":
		if rec.DDL == "" {
			return ""
		}
		return rec.DDL + ";\n"
	case "GTID":
		// We do not set GTID_NEXT explicitly to avoid conflicts; rely on XID/BEGIN.
		return ""
	case "XID":
		return "COMMIT;\n"
	case "WriteRows":
		return r.renderWriteRows(rec)
	case "UpdateRows":
		return r.renderUpdateRows(rec)
	case "DeleteRows":
		return r.renderDeleteRows(rec)
	}
	return ""
}

func (r *replayer) renderWriteRows(rec eventRecord) string {
	if rec.Schema == "" || rec.Tbl == "" || len(rec.Rows) == 0 {
		return ""
	}
	var b strings.Builder
	for _, row := range rec.Rows {
		values := make([]string, 0, len(row))
		for _, v := range row {
			values = append(values, v)
		}
		fmt.Fprintf(&b, "INSERT INTO `%s`.`%s` VALUES (%s);\n", rec.Schema, rec.Tbl, strings.Join(values, ", "))
	}
	return b.String()
}

func (r *replayer) renderDeleteRows(rec eventRecord) string {
	if rec.Schema == "" || rec.Tbl == "" || len(rec.Rows) == 0 {
		return ""
	}
	var b strings.Builder
	for _, row := range rec.Rows {
		conditions := make([]string, 0, len(row))
		for i, v := range row {
			col := fmt.Sprintf("col%d", i)
			if v == "NULL" {
				conditions = append(conditions, fmt.Sprintf("`%s` IS NULL", col))
			} else {
				conditions = append(conditions, fmt.Sprintf("`%s` = %s", col, v))
			}
		}
		fmt.Fprintf(&b, "DELETE FROM `%s`.`%s` WHERE %s LIMIT 1;\n", rec.Schema, rec.Tbl, strings.Join(conditions, " AND "))
	}
	return b.String()
}

func (r *replayer) renderUpdateRows(rec eventRecord) string {
	if rec.Schema == "" || rec.Tbl == "" || len(rec.Rows) == 0 {
		return ""
	}
	var b strings.Builder
	// In ROW format, an update row contains [before, after] pairs.
	// Without column names we can only emit a best-effort UPDATE; the column
	// names would be needed from binlog_row_metadata=FULL. We approximate by
	// using positional column names and matching the before image.
	for i := 0; i+1 < len(rec.Rows); i += 2 {
		before := rec.Rows[i]
		after := rec.Rows[i+1]
		setParts := make([]string, 0, len(after))
		for j, v := range after {
			setParts = append(setParts, fmt.Sprintf("`col%d` = %s", j, v))
		}
		whereParts := make([]string, 0, len(before))
		for j, v := range before {
			col := fmt.Sprintf("col%d", j)
			if v == "NULL" {
				whereParts = append(whereParts, fmt.Sprintf("`%s` IS NULL", col))
			} else {
				whereParts = append(whereParts, fmt.Sprintf("`%s` = %s", col, v))
			}
		}
		fmt.Fprintf(&b, "UPDATE `%s`.`%s` SET %s WHERE %s LIMIT 1;\n",
			rec.Schema, rec.Tbl, strings.Join(setParts, ", "), strings.Join(whereParts, " AND "))
	}
	return b.String()
}
