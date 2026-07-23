package h2

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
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

// modMarkerRe extracts a numeric value wrapped in @...@ markers from H2 Shell
// output. Using markers makes parsing robust against the Shell's boxed-table
// formatting.
var modMarkerRe = regexp.MustCompile(`@(-?\d+)@`)

// modSumSQL queries the total modification counter across all non-system
// tables. The result is wrapped in @ markers so it can be reliably extracted
// from the H2 Shell's formatted output. Returns 0 if no user tables exist.
const modSumSQL = `SELECT '@' || CAST(COALESCE(SUM(LAST_MODIFICATION), 0) AS VARCHAR(20)) || '@' FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA <> 'INFORMATION_SCHEMA';`

// parseModSum extracts the modification sum from H2 Shell output.
func parseModSum(out string) int64 {
	m := modMarkerRe.FindStringSubmatch(out)
	if len(m) >= 2 {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return n
		}
	}
	return 0
}

// queryModSum runs the modification-sum query against H2. An error is returned
// (along with 0) when LAST_MODIFICATION is not supported by the running H2
// version; callers fall back to flushing on every poll in that case.
func queryModSum(ctx context.Context, cfg config.Database) (int64, error) {
	out, err := runH2Shell(ctx, cfg, modSumSQL)
	if err != nil {
		return 0, err
	}
	return parseModSum(out), nil
}

// h2Streamer polls H2 for changes and flushes SCRIPT dump segments to storage.
// Since H2 lacks a native WAL replication mechanism, streaming is implemented
// by periodically querying INFORMATION_SCHEMA.TABLES.LAST_MODIFICATION and
// uploading a full SCRIPT dump whenever changes are detected.
type h2Streamer struct {
	pctx         plugin.PluginContext
	generation   string
	syncInterval time.Duration
	lastModSum   int64
}

// newH2Streamer constructs an h2Streamer using the streaming config.
func newH2Streamer(pctx plugin.PluginContext, generation string) *h2Streamer {
	syncInterval := pctx.Config.Backup.Streaming.SyncInterval.Std()
	if syncInterval <= 0 {
		syncInterval = 1 * time.Second
	}
	return &h2Streamer{
		pctx:         pctx,
		generation:   generation,
		syncInterval: syncInterval,
	}
}

// Run polls H2 for changes at syncInterval, creating a SCRIPT dump segment
// whenever table modifications are detected. It blocks until ctx is cancelled.
// The position is tracked as a Unix timestamp in LogPosition.Offset.
func (s *h2Streamer) Run(ctx context.Context, from model.LogPosition) error {
	// Initialize the modification counter from the current state so we only
	// capture changes after streaming starts. If the query fails, lastModSum
	// stays 0 and we fall back to flushing on every poll.
	if sum, err := queryModSum(ctx, s.pctx.Config); err == nil {
		s.lastModSum = sum
	}

	startTS := time.Now().UTC().Format("20060102T150405Z")
	segmentIndex := 0
	lastPos := from

	ticker := time.NewTicker(s.syncInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			// Final flush of any pending changes using a detached context so
			// the upload can complete after cancellation (e.g. SIGINT).
			finalCtx, finalCancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer finalCancel()
			current, qerr := queryModSum(finalCtx, s.pctx.Config)
			if qerr != nil || current != s.lastModSum {
				if err := s.flushSegment(finalCtx, startTS, &segmentIndex, lastPos); err != nil {
					return err
				}
			}
			return nil
		case <-ticker.C:
			current, qerr := queryModSum(ctx, s.pctx.Config)
			if qerr == nil && current == s.lastModSum {
				continue
			}
			if qerr == nil {
				s.lastModSum = current
			}
			if err := s.flushSegment(ctx, startTS, &segmentIndex, lastPos); err != nil {
				return err
			}
			lastPos = model.LogPosition{Offset: uint32(time.Now().UTC().Unix())}
		}
	}
}

// flushSegment runs SCRIPT, uploads the dump as a streaming segment, and saves
// metadata. Empty dumps are skipped. Uploads and metadata saves use detached
// contexts so they complete even if the parent context is cancelled.
func (s *h2Streamer) flushSegment(ctx context.Context, startTS string, segmentIndex *int, fromPos model.LogPosition) error {
	start := time.Now().UTC()
	cfg := s.pctx.Config

	dump, err := runH2Shell(ctx, cfg, "SCRIPT;")
	if err != nil {
		return fmt.Errorf("h2 script for segment: %w", err)
	}
	cleaned := cleanH2Script(dump)
	if strings.TrimSpace(cleaned) == "" {
		return nil
	}

	segPath := fmt.Sprintf("h2/stream/%s/%s/%s_%d.sql.gz",
		cfg.Name, s.generation, startTS, *segmentIndex)

	uploadCtx, uploadCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer uploadCancel()
	objInfo, err := s.pctx.Storage.Upload(uploadCtx, segPath, bytes.NewReader([]byte(cleaned)), storage.UploadMeta{
		Compress: true,
		Encrypt:  s.pctx.Encryption,
	})
	if err != nil {
		return fmt.Errorf("upload segment: %w", err)
	}

	now := time.Now().UTC()
	meta := model.BackupMetadata{
		ID:           newBackupID(),
		InstanceName: cfg.Name,
		DatabaseType: "h2",
		BackupType:   model.BackupTypeStreaming,
		StartTime:    start,
		EndTime:      now,
		FromPosition: fromPos,
		ToPosition:   model.LogPosition{Offset: uint32(now.Unix())},
		StoragePaths: []string{segPath},
		Size:         objInfo.Size,
		Encrypted:    objInfo.Encrypted,
		Checksum:     objInfo.Checksum,
		Generation:   s.generation,
	}
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer saveCancel()
	if err := s.pctx.Metadata.Save(saveCtx, meta); err != nil {
		_ = s.pctx.Storage.Delete(context.Background(), segPath)
		return fmt.Errorf("save segment metadata: %w", err)
	}
	*segmentIndex++
	return nil
}
