package postgresql

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"waltch/internal/config"
	"waltch/internal/model"
	"waltch/internal/plugin"
	"waltch/internal/storage"
)

// newGenerationID returns a random 16-character hex string, similar to
// Litestream generation IDs.
func newGenerationID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "0000000000000000"
	}
	return hex.EncodeToString(b)
}

// walStreamer streams PostgreSQL WAL changes via pg_recvlogical.
type walStreamer struct {
	pctx         plugin.PluginContext
	generation   string
	segmentBytes int64
	syncInterval time.Duration
	slotName     string
}

// newWalStreamer constructs a walStreamer using the streaming config.
func newWalStreamer(pctx plugin.PluginContext, generation string) *walStreamer {
	cfg := pctx.Config
	slotName := cfg.Backup.Streaming.SlotName
	if slotName == "" {
		slotName = "waltch_" + cfg.Name
	}
	segmentBytes := cfg.Backup.Streaming.MaxSegmentBytes
	if segmentBytes <= 0 {
		segmentBytes = 16 * 1024 * 1024
	}
	syncInterval := cfg.Backup.Streaming.SyncInterval.Std()
	if syncInterval <= 0 {
		syncInterval = 1 * time.Second
	}
	return &walStreamer{
		pctx:         pctx,
		generation:   generation,
		segmentBytes: segmentBytes,
		syncInterval: syncInterval,
		slotName:     slotName,
	}
}

// ensureSlot creates the logical replication slot if it doesn't already exist.
func (w *walStreamer) ensureSlot(ctx context.Context) error {
	args := []string{
		"-h", w.pctx.Config.Host,
		"-p", fmt.Sprintf("%d", w.pctx.Config.Port),
		"-U", w.pctx.Config.User,
		"-d", w.pctx.Config.Database,
		"--slot", w.slotName,
		"--create-slot",
		"-P", "wal2json",
	}
	cmd := exec.CommandContext(ctx, "pg_recvlogical", args...)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+w.pctx.Config.Password)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// If the slot already exists, pg_recvlogical returns an error; treat as success.
		if strings.Contains(stderr.String(), "already exists") {
			return nil
		}
		return fmt.Errorf("create replication slot: %w; stderr: %s", err, stderr.String())
	}
	return nil
}

// Run streams WAL changes until ctx is cancelled, flushing segments to storage
// at size or time boundaries. Metadata is saved for each segment.
func (w *walStreamer) Run(ctx context.Context, from model.LogPosition) error {
	if err := w.ensureSlot(ctx); err != nil {
		return fmt.Errorf("ensure slot: %w", err)
	}

	args := []string{
		"-h", w.pctx.Config.Host,
		"-p", fmt.Sprintf("%d", w.pctx.Config.Port),
		"-U", w.pctx.Config.User,
		"-d", w.pctx.Config.Database,
		"--slot", w.slotName,
		"--start",
		"-o", "format=json",
		"-o", "include-lsn=true",
		"-o", "include-timestamp=true",
		"-f", "-",
	}
	cmd := exec.CommandContext(ctx, "pg_recvlogical", args...)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+w.pctx.Config.Password)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start pg_recvlogical: %w", err)
	}

	startTS := time.Now().UTC().Format("20060102T150405Z")
	segmentIndex := 0
	buffer := &bytes.Buffer{}
	currentLSN := from.LSN

	flushSegment := func() error {
		if buffer.Len() == 0 {
			return nil
		}
		segPath := fmt.Sprintf("postgresql/stream/%s/%s/%s_%d.wal.jsonl.gz",
			w.pctx.Config.Name, w.generation, startTS, segmentIndex)
		// Use a detached context for the upload so the flush can complete
		// even when the parent context is cancelled (e.g. SIGINT received).
		uploadCtx, uploadCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer uploadCancel()
		objInfo, err := w.pctx.Storage.Upload(uploadCtx, segPath, bytes.NewReader(buffer.Bytes()), storage.UploadMeta{
			Compress: true,
			Encrypt:  w.pctx.Encryption,
		})
		if err != nil {
			return fmt.Errorf("upload segment: %w", err)
		}
		meta := model.BackupMetadata{
			ID:           newBackupID(),
			InstanceName: w.pctx.Config.Name,
			DatabaseType: "postgresql",
			BackupType:   model.BackupTypeStreaming,
			StartTime:    time.Now().UTC(),
			EndTime:      time.Now().UTC(),
			FromPosition: model.LogPosition{LSN: currentLSN},
			ToPosition:   model.LogPosition{LSN: currentLSN},
			StoragePaths: []string{segPath},
			Size:         objInfo.Size,
			Encrypted:    objInfo.Encrypted,
			Checksum:     objInfo.Checksum,
			Generation:   w.generation,
		}
		saveCtx, saveCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer saveCancel()
		if err := w.pctx.Metadata.Save(saveCtx, meta); err != nil {
			return fmt.Errorf("save segment metadata: %w", err)
		}
		segmentIndex++
		buffer.Reset()
		return nil
	}

	flushTimer := time.NewTicker(w.syncInterval)
	defer flushTimer.Stop()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)

	lineCh := make(chan []byte, 16)
	go func() {
		defer close(lineCh)
		for scanner.Scan() {
			line := make([]byte, len(scanner.Bytes()))
			copy(line, scanner.Bytes())
			select {
			case lineCh <- line:
			case <-ctx.Done():
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			for range lineCh {
			}
			err := flushSegment()
			_ = cmd.Wait()
			if err != nil {
				return err
			}
			return nil
		case <-flushTimer.C:
			if err := flushSegment(); err != nil {
				_ = cmd.Process.Kill()
				for range lineCh {
				}
				_ = cmd.Wait()
				return err
			}
		case line, ok := <-lineCh:
			if !ok {
				_ = flushSegment()
				waitErr := cmd.Wait()
				if ctx.Err() != nil {
					return nil
				}
				if waitErr != nil {
					return fmt.Errorf("pg_recvlogical exited: %w; stderr: %s", waitErr, stderr.String())
				}
				return fmt.Errorf("pg_recvlogical exited unexpectedly; stderr: %s", stderr.String())
			}
			if lsn := extractLSN(line); lsn != "" {
				currentLSN = lsn
			}
			buffer.Write(line)
			buffer.WriteByte('\n')
			if int64(buffer.Len()) >= w.segmentBytes {
				if err := flushSegment(); err != nil {
					_ = cmd.Process.Kill()
					for range lineCh {
					}
					_ = cmd.Wait()
					return err
				}
			}
		}
	}
}

// extractLSN parses the nextlsn field from a wal2json JSON line.
func extractLSN(line []byte) string {
	var partial struct {
		NextLSN string `json:"nextlsn"`
	}
	if err := json.Unmarshal(line, &partial); err != nil {
		return ""
	}
	return partial.NextLSN
}

// walReplayer converts stored WAL JSONL changes back into SQL and replays them.
type walReplayer struct {
	cfg config.Database
}

func newWalReplayer(cfg config.Database) *walReplayer { return &walReplayer{cfg: cfg} }

// walTransaction is the top-level wal2json JSON object for one transaction.
type walTransaction struct {
	NextLSN   string      `json:"nextlsn"`
	Timestamp string      `json:"timestamp"`
	Changes   []walChange `json:"change"`
}

// walChange is a single change within a wal2json transaction.
type walChange struct {
	Kind         string        `json:"kind"`
	Schema       string        `json:"schema"`
	Table        string        `json:"table"`
	ColumnNames  []string      `json:"columnnames"`
	ColumnValues []interface{} `json:"columnvalues"`
	OldKeys      *walOldKeys   `json:"oldkeys,omitempty"`
}

// walOldKeys holds the primary key values for update/delete changes.
type walOldKeys struct {
	KeyNames  []string      `json:"keynames"`
	KeyValues []interface{} `json:"keyvalues"`
}

// Replay downloads a streaming segment and applies its changes via psql.
func (r *walReplayer) Replay(ctx context.Context, s storage.Storage, meta model.BackupMetadata, stopAt time.Time) error {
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

func (r *walReplayer) replaySegment(ctx context.Context, s storage.Storage, path string, stopAt time.Time) error {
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
		var txn walTransaction
		if err := json.Unmarshal(line, &txn); err != nil {
			continue
		}
		if !stopAt.IsZero() && txn.Timestamp != "" {
			if ts, perr := time.Parse(time.RFC3339Nano, txn.Timestamp); perr == nil && ts.After(stopAt) {
				break
			}
		}
		for _, ch := range txn.Changes {
			if stmt := r.changeToSQL(ch); stmt != "" {
				sqlBuf.WriteString(stmt)
			}
		}
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return fmt.Errorf("scan segment %s: %w", path, err)
	}
	if sqlBuf.Len() == 0 {
		return nil
	}
	if err := runPsqlScript(ctx, r.cfg, []byte(sqlBuf.String())); err != nil {
		return fmt.Errorf("replay segment %s: %w", path, err)
	}
	return nil
}

// changeToSQL converts a wal2json change to a SQL statement.
func (r *walReplayer) changeToSQL(ch walChange) string {
	switch ch.Kind {
	case "insert":
		return r.renderInsert(ch)
	case "update":
		return r.renderUpdate(ch)
	case "delete":
		return r.renderDelete(ch)
	case "truncate":
		if ch.Schema == "" || ch.Table == "" {
			return ""
		}
		return fmt.Sprintf("TRUNCATE TABLE %s.%s;\n", quoteIdent(ch.Schema), quoteIdent(ch.Table))
	}
	return ""
}

func (r *walReplayer) renderInsert(ch walChange) string {
	if ch.Schema == "" || ch.Table == "" || len(ch.ColumnValues) == 0 {
		return ""
	}
	cols := make([]string, 0, len(ch.ColumnNames))
	for _, c := range ch.ColumnNames {
		cols = append(cols, quoteIdent(c))
	}
	values := make([]string, 0, len(ch.ColumnValues))
	for _, v := range ch.ColumnValues {
		values = append(values, pgLiteral(v))
	}
	if len(cols) > 0 {
		return fmt.Sprintf("INSERT INTO %s.%s (%s) VALUES (%s);\n",
			quoteIdent(ch.Schema), quoteIdent(ch.Table), strings.Join(cols, ", "), strings.Join(values, ", "))
	}
	return fmt.Sprintf("INSERT INTO %s.%s VALUES (%s);\n",
		quoteIdent(ch.Schema), quoteIdent(ch.Table), strings.Join(values, ", "))
}

func (r *walReplayer) renderUpdate(ch walChange) string {
	if ch.Schema == "" || ch.Table == "" || len(ch.ColumnValues) == 0 {
		return ""
	}
	setParts := make([]string, 0, len(ch.ColumnNames))
	for i, name := range ch.ColumnNames {
		if i < len(ch.ColumnValues) {
			setParts = append(setParts, fmt.Sprintf("%s = %s", quoteIdent(name), pgLiteral(ch.ColumnValues[i])))
		}
	}
	if len(setParts) == 0 {
		return ""
	}
	var whereParts []string
	if ch.OldKeys != nil && len(ch.OldKeys.KeyNames) > 0 {
		for i, name := range ch.OldKeys.KeyNames {
			if i < len(ch.OldKeys.KeyValues) {
				whereParts = append(whereParts, fmt.Sprintf("%s = %s", quoteIdent(name), pgLiteral(ch.OldKeys.KeyValues[i])))
			}
		}
	}
	if len(whereParts) == 0 {
		// No primary key info; use all columns as the where clause (best effort).
		for i, name := range ch.ColumnNames {
			if i < len(ch.ColumnValues) {
				whereParts = append(whereParts, fmt.Sprintf("%s = %s", quoteIdent(name), pgLiteral(ch.ColumnValues[i])))
			}
		}
	}
	if len(whereParts) == 0 {
		return ""
	}
	return fmt.Sprintf("UPDATE %s.%s SET %s WHERE %s;\n",
		quoteIdent(ch.Schema), quoteIdent(ch.Table), strings.Join(setParts, ", "), strings.Join(whereParts, " AND "))
}

func (r *walReplayer) renderDelete(ch walChange) string {
	if ch.Schema == "" || ch.Table == "" || ch.OldKeys == nil || len(ch.OldKeys.KeyNames) == 0 {
		return ""
	}
	whereParts := make([]string, 0, len(ch.OldKeys.KeyNames))
	for i, name := range ch.OldKeys.KeyNames {
		if i < len(ch.OldKeys.KeyValues) {
			whereParts = append(whereParts, fmt.Sprintf("%s = %s", quoteIdent(name), pgLiteral(ch.OldKeys.KeyValues[i])))
		}
	}
	if len(whereParts) == 0 {
		return ""
	}
	return fmt.Sprintf("DELETE FROM %s.%s WHERE %s;\n",
		quoteIdent(ch.Schema), quoteIdent(ch.Table), strings.Join(whereParts, " AND "))
}

// pgLiteral converts a Go value (as decoded from JSON) to a PostgreSQL literal.
func pgLiteral(v interface{}) string {
	if v == nil {
		return "NULL"
	}
	switch t := v.(type) {
	case bool:
		if t {
			return "TRUE"
		}
		return "FALSE"
	case float64:
		// JSON numbers are decoded as float64; render integers without decimals.
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%g", t)
	case string:
		return "'" + strings.ReplaceAll(t, "'", "''") + "'"
	default:
		s := fmt.Sprintf("%v", t)
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
}

// quoteIdent quotes a PostgreSQL identifier using double quotes.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
