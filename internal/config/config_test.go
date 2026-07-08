package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoad_EnvExpansion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
storage:
  type: local
  local_path: ${WALTCH_TEST_LOCAL}
databases:
  - type: mysql
    name: prod-mysql
    host: ${WALTCH_TEST_HOST}
    port: 3306
    user: root
    password: ${WALTCH_TEST_PASS}
    backup:
      full_interval: 1h
      incremental: true
      retention_days: 7
      retention_min_full: 2
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WALTCH_TEST_LOCAL", "/tmp/waltch-test")
	t.Setenv("WALTCH_TEST_HOST", "127.0.0.1")
	t.Setenv("WALTCH_TEST_PASS", "s3cret")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Storage.LocalPath != "/tmp/waltch-test" {
		t.Errorf("local_path = %q, want /tmp/waltch-test", cfg.Storage.LocalPath)
	}
	if cfg.Databases[0].Host != "127.0.0.1" {
		t.Errorf("host = %q, want 127.0.0.1", cfg.Databases[0].Host)
	}
	if cfg.Databases[0].Password != "s3cret" {
		t.Errorf("password not expanded, got %q", cfg.Databases[0].Password)
	}
}

func TestLoad_MissingEnvFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
storage:
  type: local
  local_path: ${WALTCH_NEVER_SET_VAR_XYZ}
databases:
  - type: mysql
    name: x
    host: h
    port: 3306
    user: u
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// Ensure the variable is unset.
	os.Unsetenv("WALTCH_NEVER_SET_VAR_XYZ")
	_, err := Load(path)
	if err == nil {
		t.Fatalf("expected error for unset env var, got nil")
	}
}

func TestValidate_DefaultsApplied(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
storage:
  type: local
  local_path: /tmp/waltch
databases:
  - type: mysql
    name: prod-mysql
    host: 127.0.0.1
    port: 3306
    user: root
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Databases[0].Backup.FullInterval.Std() != 24*time.Hour {
		t.Errorf("default full_interval = %v, want 24h", cfg.Databases[0].Backup.FullInterval)
	}
	if cfg.Databases[0].Backup.RetentionMinFull != 3 {
		t.Errorf("default retention_min_full = %v, want 3", cfg.Databases[0].Backup.RetentionMinFull)
	}
	if cfg.Logging.Level != "info" {
		t.Errorf("default log level = %q, want info", cfg.Logging.Level)
	}
}

func TestValidate_DuplicateInstanceName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
storage:
  type: local
  local_path: /tmp/waltch
databases:
  - type: mysql
    name: dup
    host: h
    port: 3306
    user: u
  - type: h2
    name: dup
    jdbc_url: jdbc:h2:mem:x
    h2_jar_path: /opt/h2/h2.jar
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatalf("expected duplicate-name error")
	}
}

func TestValidate_EncryptionKeyBadLength(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	// 16 bytes -> not 32, should fail.
	content := `
storage:
  type: local
  local_path: /tmp/waltch
  encryption_key: MDEyMzQ1Njc4OWFiY2RlZmdo # 16 bytes
databases:
  - type: mysql
    name: x
    host: h
    port: 3306
    user: u
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatalf("expected error for short encryption key")
	}
}

func TestValidate_EncryptionKeyValid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	// 32 bytes -> valid.
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	content := `
storage:
  type: local
  local_path: /tmp/waltch
  encryption_key: ` + base64Std(key) + `
databases:
  - type: mysql
    name: x
    host: h
    port: 3306
    user: u
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("expected success, got %v", err)
	}
}
