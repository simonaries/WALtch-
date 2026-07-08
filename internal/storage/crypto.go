package storage

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

// magic identifies a WALtch encrypted object.
const (
	magic       = "WLT1"
	versionByte = byte(1)
)

// Cryptor handles AES-256-GCM encryption of object payloads.
type Cryptor struct {
	key []byte
}

// NewCryptor creates a Cryptor from a 32-byte key. Passing nil disables encryption.
func NewCryptor(key []byte) (*Cryptor, error) {
	if len(key) == 0 {
		return &Cryptor{}, nil
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("encryption key must be 32 bytes, got %d", len(key))
	}
	cipherBlock, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}
	_ = cipherBlock // validate only
	return &Cryptor{key: append([]byte(nil), key...)}, nil
}

// Enabled reports whether encryption is configured.
func (c *Cryptor) Enabled() bool {
	return len(c.key) == 32
}

// Encrypt returns the ciphertext for plaintext.
// Format: magic(4) | version(1) | nonce(12) | ciphertext.
func (c *Cryptor) Encrypt(plaintext []byte) ([]byte, error) {
	if !c.Enabled() {
		return plaintext, nil
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create GCM: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("read nonce: %w", err)
	}
	header := append([]byte(magic), versionByte)
	out := make([]byte, 0, len(header)+len(nonce)+len(plaintext)+gcm.Overhead())
	out = append(out, header...)
	out = append(out, nonce...)
	out = gcm.Seal(out, nonce, plaintext, nil)
	return out, nil
}

// Decrypt reverses Encrypt.
func (c *Cryptor) Decrypt(ciphertext []byte) ([]byte, error) {
	if !c.Enabled() {
		return ciphertext, nil
	}
	if len(ciphertext) < len(magic)+1 {
		return nil, errors.New("ciphertext too short")
	}
	if string(ciphertext[:len(magic)]) != magic {
		return nil, errors.New("invalid magic header")
	}
	if ciphertext[len(magic)] != versionByte {
		return nil, fmt.Errorf("unsupported ciphertext version %d", ciphertext[len(magic)])
	}
	ciphertext = ciphertext[len(magic)+1:]
	if len(ciphertext) < 12 {
		return nil, errors.New("ciphertext missing nonce")
	}
	nonce := ciphertext[:12]
	ciphertext = ciphertext[12:]
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create GCM: %w", err)
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt: %w", err)
	}
	return plaintext, nil
}

// compressGzip gzip-compresses data.
func compressGzip(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		return nil, fmt.Errorf("gzip write: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("gzip close: %w", err)
	}
	return buf.Bytes(), nil
}

// decompressGzip gzip-decompresses data.
func decompressGzip(data []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("gzip reader: %w", err)
	}
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("gzip read: %w", err)
	}
	return out, nil
}

// processUpload applies the pipeline: compress -> encrypt. Returns the
// resulting bytes, the SHA-256 of the original plaintext, and flags.
func processUpload(plaintext []byte, meta UploadMeta, cryptor *Cryptor) (payload []byte, checksum string, encrypted bool, compressed bool, err error) {
	hash := sha256.Sum256(plaintext)
	checksum = hex.EncodeToString(hash[:])

	data := plaintext
	if meta.Compress {
		data, err = compressGzip(data)
		if err != nil {
			return nil, "", false, false, err
		}
		compressed = true
	}
	if meta.Encrypt && cryptor != nil && cryptor.Enabled() {
		data, err = cryptor.Encrypt(data)
		if err != nil {
			return nil, "", false, false, err
		}
		encrypted = true
	}
	return data, checksum, encrypted, compressed, nil
}

// processDownload reverses processUpload.
func processDownload(payload []byte, info ObjectInfo, cryptor *Cryptor) ([]byte, error) {
	data := payload
	if info.Encrypted {
		if cryptor == nil || !cryptor.Enabled() {
			return nil, errors.New("object is encrypted but no decryption key configured")
		}
		decrypted, err := cryptor.Decrypt(data)
		if err != nil {
			return nil, err
		}
		data = decrypted
	}
	if info.Compressed {
		decompressed, err := decompressGzip(data)
		if err != nil {
			return nil, err
		}
		data = decompressed
	}
	return data, nil
}
