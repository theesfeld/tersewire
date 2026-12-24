package selfhost

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/theesfeld/tersewire/internal/model"
)

func TestBootstrapConfigSaveAndLoad(t *testing.T) {
	dataDir := t.TempDir()

	if BootstrapConfigExists(dataDir) {
		t.Fatal("expected BootstrapConfigExists to be false before save")
	}
	if _, err := LoadBootstrapConfig(dataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist, got %v", err)
	}

	want := model.BootstrapConfig{
		DBMode:      "external",
		DatabaseURL: "postgres://tersewire:secret@127.0.0.1:5432/tersewire?sslmode=disable",
		CacheMode:   "embedded",
	}
	if err := SaveBootstrapConfig(dataDir, want); err != nil {
		t.Fatalf("SaveBootstrapConfig: %v", err)
	}

	if !BootstrapConfigExists(dataDir) {
		t.Fatal("expected BootstrapConfigExists to be true after save")
	}

	info, err := os.Stat(BootstrapConfigPath(dataDir))
	if err != nil {
		t.Fatalf("stat bootstrap.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected bootstrap.json perms 0600, got %o", perm)
	}

	got, err := LoadBootstrapConfig(dataDir)
	if err != nil {
		t.Fatalf("LoadBootstrapConfig: %v", err)
	}
	if got.DBMode != "external" || got.DatabaseURL != want.DatabaseURL || got.CacheMode != "embedded" || got.RedisURL != "" {
		t.Fatalf("unexpected loaded bootstrap config: %+v", got)
	}

	// Reject external DB mode with missing DSN.
	if err := SaveBootstrapConfig(dataDir, model.BootstrapConfig{DBMode: "external", CacheMode: "embedded"}); err == nil {
		t.Fatal("expected error when saving external db_mode without database_url")
	}
}

func TestEnsureSetupTokenLifecycle(t *testing.T) {
	dataDir := t.TempDir()

	tok1, path1, err := EnsureSetupToken(dataDir, "")
	if err != nil {
		t.Fatalf("EnsureSetupToken generate: %v", err)
	}
	if len(tok1) < 24 || path1 == "" {
		t.Fatalf("unexpected generated token=%q path=%q", tok1, path1)
	}
	info, err := os.Stat(path1)
	if err != nil {
		t.Fatalf("stat setup-token: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected setup-token perms 0600, got %o", perm)
	}

	// Second call reuses persisted token.
	tok2, _, err := EnsureSetupToken(dataDir, "")
	if err != nil {
		t.Fatalf("EnsureSetupToken reuse: %v", err)
	}
	if tok2 != tok1 {
		t.Fatalf("expected reused token %q, got %q", tok1, tok2)
	}

	// Explicit env token overrides persisted file.
	tok3, _, err := EnsureSetupToken(dataDir, "explicit-bootstrap-token")
	if err != nil {
		t.Fatalf("EnsureSetupToken env override: %v", err)
	}
	if tok3 != "explicit-bootstrap-token" {
		t.Fatalf("expected env override token, got %q", tok3)
	}
}

func TestPostgresAndRedisConnectionProbes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Test Redis probe against our self-managed embedded Redis server.
	mr, err := StartRedis(ctx)
	if err != nil {
		t.Fatalf("StartRedis: %v", err)
	}
	defer func() { _ = mr.Close() }()

	latMs, err := TestRedisConnection(ctx, mr.URL())
	if err != nil {
		t.Fatalf("TestRedisConnection valid: %v", err)
	}
	if latMs < 0 {
		t.Fatalf("expected non-negative latency, got %d", latMs)
	}

	if _, err := TestRedisConnection(ctx, "not-a-redis-url"); err == nil {
		t.Fatal("expected error for malformed Redis URL")
	}

	// Test Postgres probe against local Postgres when available.
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	}
	ver, pgLat, err := TestPostgresConnection(ctx, dbURL)
	if err != nil {
		t.Fatalf("TestPostgresConnection valid: %v", err)
	}
	if ver == "" || pgLat < 0 {
		t.Fatalf("unexpected postgres probe output: version=%q latency=%d", ver, pgLat)
	}

	if _, _, err := TestPostgresConnection(ctx, ""); err == nil {
		t.Fatal("expected error for empty PostgreSQL DSN")
	}
}
