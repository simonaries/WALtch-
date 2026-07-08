// Package storage provides a unified interface over local and S3 backends,
// with built-in gzip compression, optional AES-256-GCM encryption and
// SHA-256 checksums.
package storage

import (
	"context"
	"io"
	"time"
)

// Storage is the unified storage backend interface used by plugins and core.
type Storage interface {
	// Upload stores the data read from r at the logical path.
	// The caller-provided meta controls compression and encryption.
	// On success, meta fields (size, checksum, encrypted) are returned via ObjectInfo.
	Upload(ctx context.Context, path string, r io.Reader, meta UploadMeta) (ObjectInfo, error)

	// Download returns a reader that yields the original plaintext bytes.
	Download(ctx context.Context, path string) (io.ReadCloser, error)

	// List enumerates objects under the given prefix.
	List(ctx context.Context, prefix string) ([]ObjectInfo, error)

	// Delete removes an object. A missing object is not an error.
	Delete(ctx context.Context, path string) error

	// Stat returns metadata for a single object.
	Stat(ctx context.Context, path string) (ObjectInfo, error)

	// Encrypted reports whether objects are encrypted with the configured key.
	Encrypted() bool
}

// UploadMeta controls per-object compression and encryption.
type UploadMeta struct {
	Compress   bool
	Encrypt    bool
	// ContentType is informational only.
	ContentType string
}

// ObjectInfo describes a stored object.
type ObjectInfo struct {
	Path       string
	Size       int64
	Checksum   string // hex-encoded SHA-256 of original plaintext
	Encrypted  bool
	Compressed bool
	Modified   time.Time
}
