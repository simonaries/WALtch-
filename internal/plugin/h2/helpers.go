package h2

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// newBackupID returns a sortable, unique ID.
func newBackupID() string {
	return time.Now().UTC().Format("20060102T150405Z") + "-" + randHex(6)
}

// randHex returns n random hex characters.
func randHex(n int) string {
	b := make([]byte, n/2+1)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)[:n]
}

// writeTempFile writes bytes to a temp file and returns its path.
func writeTempFile(data []byte) (string, error) {
	f, err := os.CreateTemp("", "waltch-h2-*.sql")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("write temp file: %w", err)
	}
	return f.Name(), nil
}

// cleanupTempFile removes a temp file (best effort).
func cleanupTempFile(path string) {
	_ = os.Remove(filepath.Clean(path))
}
