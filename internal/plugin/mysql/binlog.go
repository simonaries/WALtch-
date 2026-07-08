package mysql

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	binlogmysql "github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-mysql-org/go-mysql/replication"

	"waltch/internal/config"
	"waltch/internal/model"
	"waltch/internal/storage"
)

// binlogStreamer wraps the go-mysql replication.BinlogSyncer.
type binlogStreamer struct {
	cfg          config.Database
	storage      storage.Storage
	encrypt      bool
	segmentBytes int64
}

// newBinlogStreamer constructs a streamer.
func newBinlogStreamer(cfg config.Database, s storage.Storage, encrypt bool, segmentBytes int64) *binlogStreamer {
	if segmentBytes <= 0 {
		segmentBytes = 16 * 1024 * 1024
	}
	return &binlogStreamer{cfg: cfg, storage: s, encrypt: encrypt, segmentBytes: segmentBytes}
}

// Run streams events from from until ctx is cancelled or stopAt is reached.
// It flushes segments to storage at size or time boundaries.
// Returns the list of segment storage paths and the last known log position.
func (b *binlogStreamer) Run(ctx context.Context, from model.LogPosition, stopAt time.Time, flushInterval time.Duration) ([]string, model.LogPosition, error) {
	syncer := replication.NewBinlogSyncer(replication.BinlogSyncerConfig{
		ServerID:  uint32(pickServerID(b.cfg)),
		Flavor:    "mysql",
		Host:      b.cfg.Host,
		Port:      uint16(b.cfg.Port),
		User:      b.cfg.User,
		Password:  b.cfg.Password,
	})
	defer syncer.Close()

	var streamer *replication.BinlogStreamer
	var startFile string
	var startPos uint32
	var err error
	if from.GTID != "" {
		gtidSet, gerr := binlogmysql.ParseGTIDSet("mysql", from.GTID)
		if gerr != nil {
			return nil, from, fmt.Errorf("parse gtid set: %w", gerr)
		}
		streamer, err = syncer.StartSyncGTID(gtidSet)
		startFile = from.File
		startPos = from.Offset
	} else if from.File != "" {
		streamer, err = syncer.StartSync(binlogmysql.Position{Name: from.File, Pos: from.Offset})
		startFile = from.File
		startPos = from.Offset
	} else {
		pos, perr := b.currentPosition(ctx)
		if perr != nil {
			return nil, from, fmt.Errorf("get current position: %w", perr)
		}
		streamer, err = syncer.StartSync(binlogmysql.Position{Name: pos.File, Pos: pos.Offset})
		startFile = pos.File
		startPos = pos.Offset
	}
	if err != nil {
		return nil, from, fmt.Errorf("start sync: %w", err)
	}

	var segPaths []string
	currentPos := from
	currentPos.File = startFile
	currentPos.Offset = startPos
	segmentIndex := 0
	buffer := &bytes.Buffer{}
	flushTimer := time.NewTicker(flushInterval)
	defer flushTimer.Stop()

	startTS := time.Now().UTC()
	flushSegment := func() error {
		if buffer.Len() == 0 {
			return nil
		}
		segPath := fmt.Sprintf("mysql/binlog/%s/%s_%s_%d.events.gz",
			b.cfg.Name, startTS.Format("20060102T150405Z"), backupIDForStream(startTS), segmentIndex)
		// Use a detached context for the upload so the flush can complete
		// even when the parent context is cancelled (e.g. SIGINT received).
		uploadCtx, uploadCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer uploadCancel()
		_, err := b.storage.Upload(uploadCtx, segPath, bytes.NewReader(buffer.Bytes()), storage.UploadMeta{
			Compress: true,
			Encrypt:  b.encrypt,
		})
		if err != nil {
			return fmt.Errorf("upload segment: %w", err)
		}
		segPaths = append(segPaths, segPath)
		segmentIndex++
		buffer.Reset()
		return nil
	}

	for {
		select {
		case <-ctx.Done():
			if err := flushSegment(); err != nil {
				return segPaths, currentPos, err
			}
			return segPaths, currentPos, nil
		case <-flushTimer.C:
			if err := flushSegment(); err != nil {
				return segPaths, currentPos, err
			}
		default:
		}

		ev, err := streamer.GetEvent(ctx)
		if err != nil {
			if errors_is(err, context.Canceled) || errors_is(err, io.EOF) {
				if ferr := flushSegment(); ferr != nil {
					return segPaths, currentPos, ferr
				}
				return segPaths, currentPos, nil
			}
			_ = flushSegment()
			return segPaths, currentPos, fmt.Errorf("get binlog event: %w", err)
		}

		// Track log filename via RotateEvent since EventHeader doesn't carry it.
		if ev.Header.EventType == replication.ROTATE_EVENT {
			if re, ok := ev.Event.(*replication.RotateEvent); ok {
				currentPos.File = strings.TrimSpace(string(re.NextLogName))
				currentPos.Offset = uint32(re.Position)
			}
		}
		if ev.Header.LogPos > 0 {
			currentPos.Offset = ev.Header.LogPos
		}

		ts := time.Unix(int64(ev.Header.Timestamp), 0).UTC()
		if !stopAt.IsZero() && ts.After(stopAt) {
			_ = flushSegment()
			return segPaths, currentPos, nil
		}

		record, ok := convertEvent(ev, &currentPos)
		if !ok {
			continue
		}

		line, err := json.Marshal(record)
		if err != nil {
			continue
		}
		buffer.Write(line)
		buffer.WriteByte('\n')

		if int64(buffer.Len()) >= b.segmentBytes {
			if err := flushSegment(); err != nil {
				return segPaths, currentPos, err
			}
		}
	}
}

// currentPosition queries SHOW MASTER STATUS to get the current binlog position.
func (b *binlogStreamer) currentPosition(ctx context.Context) (model.LogPosition, error) {
	db, err := openDB(ctx, b.cfg, 5*time.Second)
	if err != nil {
		return model.LogPosition{}, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "SHOW MASTER STATUS")
	if err != nil {
		return model.LogPosition{}, fmt.Errorf("show master status: %w", err)
	}
	defer rows.Close()
	var file string
	var pos uint32
	var gtid string
	var dummy interface{}
	if rows.Next() {
		// Columns: File, Position, Binlog_Do_DB, Binlog_Ignore_DB, Executed_Gtid_Set
		if err := rows.Scan(&file, &pos, &dummy, &dummy, &gtid); err != nil {
			_ = err
		}
	}
	return model.LogPosition{File: file, Offset: pos, GTID: gtid}, nil
}

// pickServerID returns a stable server ID derived from the instance name.
func pickServerID(cfg config.Database) int {
	sum := 0
	for _, c := range cfg.Name {
		sum = sum*31 + int(c)
	}
	if sum < 1 {
		sum = 1
	}
	return (sum%99999) + 1
}

// backupIDForStream returns an ID string for naming binlog segment files.
func backupIDForStream(start time.Time) string {
	return start.Format("20060102T150405Z")
}

// convertEvent translates a binlog event into a JSONL record.
// Returns ok=false for events that should not be serialized (e.g. heartbeat).
func convertEvent(ev *replication.BinlogEvent, currentPos *model.LogPosition) (eventRecord, bool) {
	header := ev.Header
	rec := eventRecord{
		TS:  int64(header.Timestamp),
		Log: currentPos.File,
		Pos: currentPos.Offset,
	}
	switch e := ev.Event.(type) {
	case *replication.GTIDEvent:
		rec.Type = "GTID"
		rec.GTID = formatGTIDEvent(e)
		return rec, true
	case *replication.QueryEvent:
		query := string(e.Query)
		if isHeartbeatOrSystem(query) {
			return rec, false
		}
		rec.Type = "Query"
		rec.DDL = query
		rec.Schema = string(e.Schema)
		return rec, true
	case *replication.RowsEvent:
		rec.Type = rowsEventType(header.EventType)
		rec.Schema = string(e.Table.Schema)
		rec.Tbl = string(e.Table.Table)
		for _, row := range e.Rows {
			rowStrs := make([]string, 0, len(row))
			for _, col := range row {
				rowStrs = append(rowStrs, encodeColumnValue(col))
			}
			rec.Rows = append(rec.Rows, rowStrs)
		}
		return rec, true
	case *replication.XIDEvent:
		rec.Type = "XID"
		if e.GSet != nil {
			rec.GTID = e.GSet.String()
		}
		return rec, true
	default:
		return rec, false
	}
}

func rowsEventType(et replication.EventType) string {
	switch et {
	case replication.WRITE_ROWS_EVENTv1, replication.WRITE_ROWS_EVENTv2:
		return "WriteRows"
	case replication.UPDATE_ROWS_EVENTv1, replication.UPDATE_ROWS_EVENTv2:
		return "UpdateRows"
	case replication.DELETE_ROWS_EVENTv1, replication.DELETE_ROWS_EVENTv2:
		return "DeleteRows"
	}
	return fmt.Sprintf("RowsEvent(0x%x)", byte(et))
}

// encodeColumnValue turns a binlog column value into a SQL-ready string literal.
func encodeColumnValue(v interface{}) string {
	if v == nil {
		return "NULL"
	}
	switch t := v.(type) {
	case []byte:
		s := string(t)
		return stringLiteral(s)
	case string:
		return stringLiteral(t)
	case int64:
		return fmt.Sprintf("%d", t)
	case uint64:
		return fmt.Sprintf("%d", t)
	case float32:
		return fmt.Sprintf("%g", t)
	case float64:
		return fmt.Sprintf("%g", t)
	case bool:
		if t {
			return "1"
		}
		return "0"
	default:
		return stringLiteral(fmt.Sprintf("%v", t))
	}
}

// formatGTIDEvent formats a GTIDEvent as "UUID:GNO".
func formatGTIDEvent(e *replication.GTIDEvent) string {
	if e == nil || len(e.SID) < 16 {
		return ""
	}
	sid := e.SID
	uuid := fmt.Sprintf("%s-%s-%s-%s-%s",
		hexStr(sid[0:4]),
		hexStr(sid[4:6]),
		hexStr(sid[6:8]),
		hexStr(sid[8:10]),
		hexStr(sid[10:16]),
	)
	return fmt.Sprintf("%s:%d", uuid, e.GNO)
}

func hexStr(b []byte) string {
	const hexchars = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = hexchars[v>>4]
		out[i*2+1] = hexchars[v&0x0f]
	}
	return string(out)
}

func isHeartbeatOrSystem(query string) bool {
	q := strings.ToUpper(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	if strings.HasPrefix(q, "BEGIN") || strings.HasPrefix(q, "COMMIT") {
		return false
	}
	return false
}

// errors_is is a thin wrapper to avoid importing errors everywhere.
func errors_is(err, target error) bool {
	if err == nil {
		return false
	}
	for {
		if err == target {
			return true
		}
		x, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = x.Unwrap()
		if err == nil {
			return false
		}
	}
}
