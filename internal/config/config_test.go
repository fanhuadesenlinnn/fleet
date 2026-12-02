package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fanhuadesenlinnn/fleet/internal/vault"
)

func TestAutoEncryptPlaintextPreservesComments(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	raw := `# 我的生产环境配置
version: 1

defaults:
  user: root
  password: "default-plain-pass" # 默认密码注释

hosts:
  # Web 节点 1
  - name: web01
    host: 10.0.0.11
    tags: [prod, web]
    password: "web01-secret" # 行尾注释
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := Load(cfgPath, false)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !store.Cfg.HasPlaintextPasswords() {
		t.Fatalf("expected plaintext passwords")
	}

	sess := vault.NewSession(func(initNew bool) (string, error) {
		return "master-123", nil
	})
	n, err := store.AutoEncryptPlaintext(sess)
	if err != nil {
		t.Fatalf("AutoEncryptPlaintext failed: %v", err)
	}
	if n != 2 {
		t.Fatalf("encrypted count = %d, want 2", n)
	}

	updated, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(updated)
	if strings.Contains(text, "default-plain-pass") || strings.Contains(text, "web01-secret") {
		t.Fatalf("plaintext password still present in file:\n%s", text)
	}
	if !strings.Contains(text, "password_enc:") {
		t.Fatalf("expected password_enc key in file:\n%s", text)
	}
	if !strings.Contains(text, "# 我的生产环境配置") || !strings.Contains(text, "# Web 节点 1") {
		t.Fatalf("comments were lost:\n%s", text)
	}

	// Reload and verify decryption works.
	reloaded, err := Load(cfgPath, false)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if reloaded.Cfg.HasPlaintextPasswords() {
		t.Fatalf("reloaded config should not have plaintext passwords")
	}
	key, _, err := sess.EnsureKey(reloaded.Cfg.Vault)
	if err != nil {
		t.Fatalf("unlock reloaded failed: %v", err)
	}
	got, err := vault.Decrypt(key, reloaded.Cfg.Hosts[0].PasswordEnc)
	if err != nil || got != "web01-secret" {
		t.Fatalf("decrypt host password = %q, %v", got, err)
	}
}

func TestMinimalFourLineConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	raw := `hosts:
  - host: 192.168.1.10
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Load(cfgPath, true)
	if err != nil {
		t.Fatalf("Load minimal failed: %v", err)
	}
	r := store.Cfg.ResolveHost(store.Cfg.Hosts[0])
	if r.Name != "192.168.1.10" || r.User != "root" || r.Port != 22 {
		t.Fatalf("unexpected resolved host: %+v", r)
	}
}

func TestConflictValidation(t *testing.T) {
	cfg := Config{
		Hosts: []HostConfig{
			{Name: "web01", Host: "10.0.0.1", Password: "a", PasswordEnc: "v1:AESGCM:b"},
		},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error when both password and password_enc are set")
	}

	cfg2 := Config{
		Hosts: []HostConfig{
			{Name: "web01", Host: "10.0.0.1", ManagedKey: "nonexistent"},
		},
	}
	if err := cfg2.Validate(); err == nil {
		t.Fatal("expected error when managed_key does not exist")
	}
}
