package storage

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

func TestCryptor_RoundTrip(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	c, err := NewCryptor(key)
	if err != nil {
		t.Fatalf("NewCryptor: %v", err)
	}
	plaintext := []byte("the quick brown fox jumps over the lazy dog")
	ct, err := c.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if bytes.Equal(ct, plaintext) {
		t.Fatalf("ciphertext equals plaintext")
	}
	pt, err := c.Decrypt(ct)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if !bytes.Equal(pt, plaintext) {
		t.Errorf("roundtrip mismatch: got %q want %q", pt, plaintext)
	}
}

func TestCryptor_WrongKeyFails(t *testing.T) {
	key1 := make([]byte, 32)
	key2 := make([]byte, 32)
	key2[0] = 1
	c1, _ := NewCryptor(key1)
	c2, _ := NewCryptor(key2)
	plaintext := []byte("secret backup data")
	ct, err := c1.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if _, err := c2.Decrypt(ct); err == nil {
		t.Fatalf("expected decryption failure with wrong key")
	}
}

func TestCryptor_DisabledPassthrough(t *testing.T) {
	c, _ := NewCryptor(nil)
	if c.Enabled() {
		t.Fatalf("nil-key cryptor should not be enabled")
	}
	plaintext := []byte("plain")
	ct, err := c.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if !bytes.Equal(ct, plaintext) {
		t.Errorf("disabled cryptor modified plaintext")
	}
}

func TestLocalStorage_RoundTrip(t *testing.T) {
	ctx := context.Background()
	s, err := NewLocalStorage(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}
	payload := strings.Repeat("WALtch storage test ", 500)
	info, err := s.Upload(ctx, "backups/test.txt", strings.NewReader(payload), UploadMeta{Compress: true})
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if info.Size != int64(len(payload)) {
		t.Errorf("info.Size = %d, want %d", info.Size, len(payload))
	}
	if info.Checksum == "" {
		t.Errorf("expected non-empty checksum")
	}
	if !info.Compressed {
		t.Errorf("expected compressed=true")
	}
	r, err := s.Download(ctx, "backups/test.txt")
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != payload {
		t.Errorf("download mismatch: got %d bytes, want %d", len(got), len(payload))
	}
	objs, err := s.List(ctx, "backups/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(objs) != 1 {
		t.Errorf("List returned %d objects, want 1", len(objs))
	}
}

func TestLocalStorage_ListAndDelete(t *testing.T) {
	ctx := context.Background()
	s, _ := NewLocalStorage(t.TempDir(), nil)
	for _, p := range []string{"a/x.txt", "a/y.txt", "b/z.txt"} {
		_, err := s.Upload(ctx, p, strings.NewReader("x"), UploadMeta{})
		if err != nil {
			t.Fatalf("Upload %s: %v", p, err)
		}
	}
	objs, _ := s.List(ctx, "a/")
	if len(objs) != 2 {
		t.Errorf("List a/ = %d, want 2", len(objs))
	}
	if err := s.Delete(ctx, "a/x.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	objs, _ = s.List(ctx, "a/")
	if len(objs) != 1 {
		t.Errorf("List a/ after delete = %d, want 1", len(objs))
	}
	// Idempotent delete.
	if err := s.Delete(ctx, "a/x.txt"); err != nil {
		t.Errorf("idempotent delete should not error, got %v", err)
	}
}

func TestLocalStorage_EncryptedRoundTrip(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	c, _ := NewCryptor(key)
	s, err := NewLocalStorage(t.TempDir(), c)
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}
	if !s.Encrypted() {
		t.Fatalf("expected s.Encrypted()=true")
	}
	payload := []byte("encrypted-waltch-payload")
	info, err := s.Upload(ctx, "enc/x.bin", bytes.NewReader(payload), UploadMeta{Compress: true, Encrypt: true})
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if !info.Encrypted {
		t.Errorf("expected encrypted=true in ObjectInfo")
	}
	r, err := s.Download(ctx, "enc/x.bin")
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	defer r.Close()
	got, _ := io.ReadAll(r)
	if !bytes.Equal(got, payload) {
		t.Errorf("decrypted mismatch: got %q want %q", got, payload)
	}
}
