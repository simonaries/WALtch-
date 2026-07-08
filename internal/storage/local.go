package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// LocalStorage stores objects on the local filesystem.
type LocalStorage struct {
	root    string
	cryptor *Cryptor
}

// NewLocalStorage creates a LocalStorage rooted at root.
func NewLocalStorage(root string, cryptor *Cryptor) (*LocalStorage, error) {
	if root == "" {
		return nil, fmt.Errorf("local storage root is empty")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("create storage root: %w", err)
	}
	return &LocalStorage{root: root, cryptor: cryptor}, nil
}

// Root returns the local storage root path.
func (s *LocalStorage) Root() string { return s.root }

func (s *LocalStorage) abs(path string) string {
	clean := filepath.Clean(path)
	if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		// Prevent escaping the storage root.
		clean = strings.TrimPrefix(clean, "/")
	}
	return filepath.Join(s.root, clean)
}

// Encrypted reports whether objects will be encrypted at rest.
func (s *LocalStorage) Encrypted() bool { return s.cryptor != nil && s.cryptor.Enabled() }

// Upload stores an object.
func (s *LocalStorage) Upload(ctx context.Context, path string, r io.Reader, meta UploadMeta) (ObjectInfo, error) {
	plaintext, err := io.ReadAll(r)
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("read upload: %w", err)
	}
	payload, checksum, encrypted, compressed, err := processUpload(plaintext, meta, s.cryptor)
	if err != nil {
		return ObjectInfo{}, err
	}
	dst := s.abs(path)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return ObjectInfo{}, fmt.Errorf("mkdir: %w", err)
	}
	if err := os.WriteFile(dst, payload, 0o644); err != nil {
		return ObjectInfo{}, fmt.Errorf("write object: %w", err)
	}
	info := ObjectInfo{
		Path:       path,
		Size:       int64(len(plaintext)),
		Checksum:   checksum,
		Encrypted:  encrypted,
		Compressed: compressed,
		Modified:   time.Now().UTC(),
	}
	if err := s.writeSidecar(path, info); err != nil {
		return ObjectInfo{}, fmt.Errorf("write sidecar: %w", err)
	}
	return info, nil
}

// Download returns the original plaintext bytes.
func (s *LocalStorage) Download(ctx context.Context, path string) (io.ReadCloser, error) {
	payload, err := os.ReadFile(s.abs(path))
	if err != nil {
		return nil, fmt.Errorf("read object: %w", err)
	}
	info, err := s.Stat(ctx, path)
	if err != nil {
		return nil, err
	}
	plaintext, err := processDownload(payload, info, s.cryptor)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(plaintext)), nil
}

// Stat returns object metadata, persisted alongside the object as a sidecar.
func (s *LocalStorage) Stat(ctx context.Context, path string) (ObjectInfo, error) {
	dst := s.abs(path)
	fi, err := os.Stat(dst)
	if err != nil {
		if os.IsNotExist(err) {
			return ObjectInfo{}, fmt.Errorf("object %q not found", path)
		}
		return ObjectInfo{}, err
	}
	info := ObjectInfo{
		Path:     path,
		Size:     fi.Size(),
		Modified: fi.ModTime().UTC(),
	}
	if side, err := os.ReadFile(dst + ".wltmeta"); err == nil {
		var stored ObjectInfo
		if err := json.Unmarshal(side, &stored); err == nil {
			info.Checksum = stored.Checksum
			info.Encrypted = stored.Encrypted
			info.Compressed = stored.Compressed
			info.Size = stored.Size
		}
	}
	return info, nil
}

// List enumerates objects under prefix.
func (s *LocalStorage) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	var out []ObjectInfo
	err := filepath.Walk(s.root, func(p string, fi os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if fi.IsDir() {
			return nil
		}
		if strings.HasSuffix(p, ".wltmeta") {
			return nil
		}
		rel, err := filepath.Rel(s.root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if prefix != "" && !strings.HasPrefix(rel, prefix) {
			return nil
		}
		info, err := s.Stat(ctx, rel)
		if err != nil {
			return nil
		}
		info.Path = rel
		out = append(out, info)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list %q: %w", prefix, err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// Delete removes an object and its sidecar. Missing objects are not an error.
func (s *LocalStorage) Delete(ctx context.Context, path string) error {
	dst := s.abs(path)
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("delete object: %w", err)
	}
	_ = os.Remove(dst + ".wltmeta")
	return nil
}

// writeSidecar persists ObjectInfo next to the object.
func (s *LocalStorage) writeSidecar(path string, info ObjectInfo) error {
	b, err := json.Marshal(info)
	if err != nil {
		return err
	}
	return os.WriteFile(s.abs(path)+".wltmeta", b, 0o644)
}
