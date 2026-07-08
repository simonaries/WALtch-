package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"

	"waltch/internal/model"
	"waltch/internal/storage"
)

// Verify downloads a backup, recomputes the SHA-256 of the original plaintext,
// and compares it to the metadata's checksum. Returns nil on success.
func Verify(ctx context.Context, s storage.Storage, meta model.BackupMetadata, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	if len(meta.StoragePaths) == 0 {
		return fmt.Errorf("backup %s has no storage paths", meta.ID)
	}
	for _, path := range meta.StoragePaths {
		if err := verifyObject(ctx, s, path, meta.Checksum, log); err != nil {
			return err
		}
	}
	return nil
}

func verifyObject(ctx context.Context, s storage.Storage, path, expected string, log *slog.Logger) error {
	r, err := s.Download(ctx, path)
	if err != nil {
		return fmt.Errorf("download %s: %w", path, err)
	}
	defer r.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, r); err != nil {
		return fmt.Errorf("hash %s: %w", path, err)
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if expected == "" {
		log.WarnContext(ctx, "no recorded checksum; computed value", "path", path, "checksum", actual)
		return nil
	}
	if actual != expected {
		return fmt.Errorf("checksum mismatch for %s: expected %s got %s", path, expected, actual)
	}
	log.InfoContext(ctx, "checksum ok", "path", path)
	return nil
}
