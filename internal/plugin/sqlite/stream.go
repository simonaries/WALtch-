package sqlite

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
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

// walPath returns the path to the -wal sidecar file for the database.
func walPath(cfg config.Database) string {
	return cfg.FilePath + "-wal"
}

// walFileSize returns the current size of the -wal file, or 0 if it doesn't exist.
func walFileSize(cfg config.Database) int64 {
	fi, err := os.Stat(walPath(cfg))
	if err != nil {
		return 0
	}
	return fi.Size()
}

// enableWALMode enables WAL journal mode and disables auto-checkpointing so
// the streamer can control checkpoints manually (like Litestream).
func enableWALMode(ctx context.Context, cfg config.Database) error {
	if _, err := runSqlite3(ctx, cfg, "PRAGMA journal_mode=WAL;"); err != nil {
		return fmt.Errorf("enable WAL mode: %w", err)
	}
	if _, err := runSqlite3(ctx, cfg, "PRAGMA wal_autocheckpoint=0;"); err != nil {
		return fmt.Errorf("disable wal autocheckpoint: %w", err)
	}
	return nil
}

// checkpointTruncate runs PRAGMA wal_checkpoint(TRUNCATE) to flush WAL pages
// into the main database and reset the -wal file to zero bytes.
func checkpointTruncate(ctx context.Context, cfg config.Database) error {
	if _, err := runSqlite3(ctx, cfg, "PRAGMA wal_checkpoint(TRUNCATE);"); err != nil {
		return fmt.Errorf("wal checkpoint truncate: %w", err)
	}
	return nil
}

// readWALBytes reads the WAL bytes in [offset, size) from the -wal file.
func readWALBytes(cfg config.Database, offset, size int64) ([]byte, error) {
	if size <= offset {
		return nil, nil
	}
	f, err := os.Open(walPath(cfg))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, size-offset))
}

// walStreamer streams SQLite WAL changes by monitoring the -wal file.
type walStreamer struct {
	pctx         plugin.PluginContext
	generation   string
	segmentBytes int64
	syncInterval time.Duration
}

// newWalStreamer constructs a walStreamer using the streaming config.
func newWalStreamer(pctx plugin.PluginContext, generation string) *walStreamer {
	cfg := pctx.Config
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
	}
}

// Run streams WAL changes until ctx is cancelled, flushing segments to storage
// at size or time boundaries. Metadata is saved for each segment. After each
// flush the WAL is checkpointed and truncated so the next segment starts from
// offset 0 of a fresh WAL file.
func (w *walStreamer) Run(ctx context.Context, from model.LogPosition) error {
	cfg := w.pctx.Config
	if err := enableWALMode(ctx, cfg); err != nil {
		return err
	}

	walFile := walPath(cfg)
	// Determine the starting offset. If `from` carries an offset for this WAL
	// file, resume from there; otherwise start from the current WAL size so
	// we only capture changes after the snapshot.
	var offset int64
	if from.File == walFile && from.Offset > 0 {
		offset = int64(from.Offset)
	} else {
		offset = walFileSize(cfg)
	}
	segmentStartOffset := offset

	startTS := time.Now().UTC().Format("20060102T150405Z")
	segmentIndex := 0
	buffer := &bytes.Buffer{}

	flushSegment := func() error {
		// Capture any WAL bytes that appeared since the last poll to minimize
		// the race window before truncating.
		size := walFileSize(cfg)
		if size > offset {
			chunk, err := readWALBytes(cfg, offset, size)
			if err != nil {
				return fmt.Errorf("read wal bytes before flush: %w", err)
			}
			if len(chunk) > 0 {
				buffer.Write(chunk)
				offset = size
			}
		}
		if buffer.Len() == 0 {
			return nil
		}
		segPath := fmt.Sprintf("sqlite/stream/%s/%s/%s_%d.wal.gz",
			cfg.Name, w.generation, startTS, segmentIndex)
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
			InstanceName: cfg.Name,
			DatabaseType: "sqlite",
			BackupType:   model.BackupTypeStreaming,
			StartTime:    time.Now().UTC(),
			EndTime:      time.Now().UTC(),
			FromPosition: model.LogPosition{File: walFile, Offset: uint32(segmentStartOffset)},
			ToPosition:   model.LogPosition{File: walFile, Offset: uint32(offset)},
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
		// Manually checkpoint and truncate the WAL so the next segment
		// starts from offset 0 of a fresh WAL file.
		if err := checkpointTruncate(ctx, cfg); err != nil {
			return err
		}
		offset = 0
		segmentStartOffset = 0
		return nil
	}

	flushTimer := time.NewTicker(w.syncInterval)
	defer flushTimer.Stop()

	// Poll the WAL file size at a shorter interval than the flush timer so
	// size-based flushing can trigger promptly.
	pollInterval := w.syncInterval / 4
	if pollInterval < 100*time.Millisecond {
		pollInterval = 100 * time.Millisecond
	}
	if pollInterval > w.syncInterval {
		pollInterval = w.syncInterval
	}
	pollTimer := time.NewTicker(pollInterval)
	defer pollTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			return flushSegment()
		case <-flushTimer.C:
			if err := flushSegment(); err != nil {
				return err
			}
		case <-pollTimer.C:
			size := walFileSize(cfg)
			if size > offset {
				chunk, err := readWALBytes(cfg, offset, size)
				if err != nil {
					return fmt.Errorf("read wal bytes: %w", err)
				}
				if len(chunk) > 0 {
					buffer.Write(chunk)
					offset = size
				}
			}
			if int64(buffer.Len()) >= w.segmentBytes {
				if err := flushSegment(); err != nil {
					return err
				}
			}
		}
	}
}

// walReplayer applies stored WAL segments to a restored SQLite database.
type walReplayer struct {
	cfg config.Database
}

func newWalReplayer(cfg config.Database) *walReplayer { return &walReplayer{cfg: cfg} }

// Replay downloads a streaming segment and applies it by writing the WAL bytes
// to the -wal file and checkpointing. Segments whose start time is after stopAt
// are skipped.
func (r *walReplayer) Replay(ctx context.Context, s storage.Storage, meta model.BackupMetadata, stopAt time.Time) error {
	if len(meta.StoragePaths) == 0 {
		return nil
	}
	if !stopAt.IsZero() && meta.StartTime.After(stopAt) {
		return nil
	}
	for _, path := range meta.StoragePaths {
		if err := r.replaySegment(ctx, s, path); err != nil {
			return err
		}
	}
	return nil
}

func (r *walReplayer) replaySegment(ctx context.Context, s storage.Storage, path string) error {
	rc, err := s.Download(ctx, path)
	if err != nil {
		return fmt.Errorf("download segment %s: %w", path, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return fmt.Errorf("read segment %s: %w", path, err)
	}
	if len(data) == 0 {
		return nil
	}
	walFile := walPath(r.cfg)
	// Remove the wal-index (-shm) file so SQLite rebuilds it from the WAL
	// we're about to write, rather than trusting stale salt values.
	_ = os.Remove(r.cfg.FilePath + "-shm")
	f, err := os.OpenFile(walFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("open wal file %s: %w", walFile, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write wal file %s: %w", walFile, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close wal file %s: %w", walFile, err)
	}
	// Apply the WAL to the main database and reset the WAL file.
	if _, err := runSqlite3(ctx, r.cfg, "PRAGMA wal_checkpoint(RESTART);"); err != nil {
		return fmt.Errorf("wal checkpoint restart: %w", err)
	}
	return nil
}

// isSnapshotPath reports whether the storage path points to a streaming
// snapshot (as opposed to a WAL segment).
func isSnapshotPath(path string) bool {
	return strings.HasSuffix(path, ".db.gz")
}

// restoreSnapshot downloads a snapshot and copies it to the target database
// file path, removing any stale -wal/-shm sidecar files.
func restoreSnapshot(ctx context.Context, s storage.Storage, path, targetPath string) error {
	rc, err := s.Download(ctx, path)
	if err != nil {
		return fmt.Errorf("download snapshot: %w", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return fmt.Errorf("read snapshot: %w", err)
	}
	if err := os.WriteFile(targetPath, data, 0644); err != nil {
		return fmt.Errorf("write snapshot to %s: %w", targetPath, err)
	}
	// Remove stale sidecar files so the restored snapshot starts clean.
	_ = os.Remove(targetPath + "-wal")
	_ = os.Remove(targetPath + "-shm")
	return nil
}
