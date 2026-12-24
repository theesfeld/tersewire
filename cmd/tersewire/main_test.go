package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/theesfeld/tersewire/internal/app"
	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/selfhost"
	"github.com/theesfeld/tersewire/internal/storage"
)

func TestCompleteBootstrapSetupRejectsAlreadyInitializedExternalDB(t *testing.T) {
	baseDBURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if baseDBURL == "" {
		baseDBURL = config.DefaultPostgresURL
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminPool, err := storage.NewPostgresPool(ctx, baseDBURL)
	if err != nil {
		t.Fatalf("connect admin postgres: %v", err)
	}
	defer adminPool.Close()

	schema := fmt.Sprintf("test_boot_guard_%d", time.Now().UnixNano())
	if _, err := adminPool.Exec(ctx, fmt.Sprintf("CREATE SCHEMA %s", schema)); err != nil {
		t.Fatalf("create isolated schema %s: %v", schema, err)
	}
	_, _ = adminPool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pg_trgm`)
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		_, _ = adminPool.Exec(cleanCtx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema))
	})

	parsedURL, err := url.Parse(baseDBURL)
	if err != nil {
		t.Fatalf("parse base DB URL: %v", err)
	}
	q := parsedURL.Query()
	q.Set("search_path", schema+",public")
	parsedURL.RawQuery = q.Encode()
	isoDSN := parsedURL.String()

	isoPool, err := storage.NewPostgresPool(ctx, isoDSN)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}
	defer isoPool.Close()

	if err := storage.RunMigrations(ctx, isoPool); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	// Mark the external database as already initialized with an existing superadmin & custom instance name.
	if _, err := isoPool.Exec(ctx, `
		INSERT INTO instance_settings (id, setup_completed, instance_name, max_post_chars, setup_completed_at)
		VALUES (1, TRUE, 'Original Wire', 256, NOW())
		ON CONFLICT (id) DO UPDATE
		SET setup_completed = TRUE,
		    instance_name = 'Original Wire',
		    max_post_chars = 256,
		    setup_completed_at = NOW()
	`); err != nil {
		t.Fatalf("seed instance_settings: %v", err)
	}
	if _, err := isoPool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES (1001, 'origadmin', 'origadmin', 'origadmin@local.test', 'hash', 'Original Admin', 'superadmin')
	`); err != nil {
		t.Fatalf("seed existing superadmin: %v", err)
	}

	dataDir := t.TempDir()
	baseCfg := &config.Config{
		DataDir:         dataDir,
		MediaDir:        dataDir + "/media",
		PostMaxChars:    256,
		MaxMediaPerPost: 4,
		SessionTTL:      24 * time.Hour,
		RateLimitRPS:    100,
	}

	onReadyCalled := false
	res, err := completeBootstrapSetup(
		ctx,
		baseCfg,
		model.BootstrapConfig{
			DBMode:      "external",
			DatabaseURL: isoDSN,
			CacheMode:   "embedded",
		},
		model.SetupCompleteRequest{
			InstanceName: "Hijacked Instance",
			MaxPostChars: 128,
			Handle:       "attacker",
			Email:        "attacker@evil.test",
			Password:     "Sup3rStr0ngPass!",
			DisplayName:  "Attacker",
		},
		false,
		func(a *app.App) {
			onReadyCalled = true
			_ = a.Close(context.Background())
		},
	)
	if res != nil {
		t.Fatalf("expected nil result on already-initialized DB, got %+v", res)
	}
	var appErr *model.AppError
	if !errors.As(err, &appErr) || appErr.Status != http.StatusConflict || appErr.Code != model.ErrCodeSetupCompleted {
		t.Fatalf("expected 409 SETUP_COMPLETED, got %v", err)
	}
	if onReadyCalled {
		t.Fatal("expected onReady NOT to be called when setup is already completed")
	}
	if selfhost.BootstrapConfigExists(dataDir) {
		t.Fatal("expected bootstrap.json NOT to be written when rejecting already-initialized DB")
	}

	// Verify the external database was NOT mutated.
	var instName string
	var maxChars int
	if err := isoPool.QueryRow(ctx, `SELECT instance_name, max_post_chars FROM instance_settings WHERE id = 1`).Scan(&instName, &maxChars); err != nil {
		t.Fatalf("verify instance_settings: %v", err)
	}
	if instName != "Original Wire" || maxChars != 256 {
		t.Fatalf("external instance_settings mutated: got name=%q max_post_chars=%d", instName, maxChars)
	}

	var attackerCount int
	if err := isoPool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE handle_lower = 'attacker'`).Scan(&attackerCount); err != nil {
		t.Fatalf("verify users table: %v", err)
	}
	if attackerCount != 0 {
		t.Fatalf("expected 0 attacker accounts created in external DB, got %d", attackerCount)
	}
}
