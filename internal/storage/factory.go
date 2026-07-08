package storage

import (
	"context"
	"encoding/base64"
	"fmt"

	"waltch/internal/config"
)

// New constructs a Storage from configuration.
func New(ctx context.Context, cfg config.StorageConfig) (Storage, error) {
	var cryptor *Cryptor
	if cfg.EncryptionKey != "" {
		keyBytes, err := base64.StdEncoding.DecodeString(cfg.EncryptionKey)
		if err != nil {
			keyBytes, err = base64.RawStdEncoding.DecodeString(cfg.EncryptionKey)
			if err != nil {
				return nil, fmt.Errorf("decode encryption key: %w", err)
			}
		}
		cryptor, err = NewCryptor(keyBytes)
		if err != nil {
			return nil, err
		}
	}
	switch cfg.Type {
	case "local":
		return NewLocalStorage(cfg.LocalPath, cryptor)
	case "s3":
		usePathStyle := cfg.UsePathStyle || cfg.ForcePathStyle
		return NewS3Storage(ctx, S3Options{
			Bucket:       cfg.Bucket,
			Region:       cfg.Region,
			Endpoint:     cfg.Endpoint,
			AccessKey:    cfg.AccessKey,
			SecretKey:    cfg.SecretKey,
			UsePathStyle: usePathStyle,
		}, cryptor)
	default:
		return nil, fmt.Errorf("unsupported storage type %q", cfg.Type)
	}
}
