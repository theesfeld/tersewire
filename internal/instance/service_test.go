package instance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/storage"
)

type isolatedDB struct {
	pool   *pgxpool.Pool
	rdb    *redis.Client
	schema string
}

func setupIsolatedDB(t *testing.T) *isolatedDB {
	t.Helper()

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	}
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379/0"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	adminPool, err := storage.NewPostgresPool(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect admin postgres: %v", err)
	}

	schema := fmt.Sprintf("test_inst_%d", time.Now().UnixNano())
	if _, err := adminPool.Exec(ctx, fmt.Sprintf("CREATE SCHEMA %s", schema)); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated schema %s: %v", schema, err)
	}
	// Ensure pg_trgm extension exists in public so search_path finds it.
	_, _ = adminPool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pg_trgm`)
	adminPool.Close()

	poolCfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatalf("parse db url: %v", err)
	}
	if poolCfg.ConnConfig.RuntimeParams == nil {
		poolCfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	poolCfg.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	poolCfg.MaxConns = 15

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}

	if err := storage.RunMigrations(ctx, pool); err != nil {
		pool.Close()
		t.Fatalf("RunMigrations in %s: %v", schema, err)
	}

	rdb, err := storage.NewRedisClient(ctx, redisURL)
	if err != nil {
		pool.Close()
		t.Fatalf("NewRedisClient: %v", err)
	}

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema))
		_ = rdb.Close()
		pool.Close()
	})

	return &isolatedDB{pool: pool, rdb: rdb, schema: schema}
}

func isAppErr(err error, status int, code model.ErrorCode) bool {
	var appErr *model.AppError
	return errors.As(err, &appErr) && appErr.Status == status && appErr.Code == code
}

func strPtr(s string) *string { return &s }
func intPtr(i int) *int       { return &i }
func boolPtr(b bool) *bool    { return &b }

func TestSetupTokenLifecycleAndCompletion(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	mediaDir := filepath.Join(dataDir, "media")

	// 1. Fresh DB -> setup_completed=false, token created with 0600 perms.
	svc, err := New(ctx, iso.pool, dataDir, "", "embedded", "embedded", mediaDir, 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if svc.IsSetupCompleted() {
		t.Fatal("expected IsSetupCompleted() == false on empty DB")
	}
	tok := svc.SetupToken()
	if len(tok) < 24 {
		t.Fatalf("expected strong setup token, got %q", tok)
	}
	tokPath := svc.SetupTokenPath()
	info, err := os.Stat(tokPath)
	if err != nil {
		t.Fatalf("stat setup-token file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected setup-token mode 0600, got %o", perm)
	}

	// ValidateSetupToken checks constant-time match.
	if !svc.ValidateSetupToken(tok) {
		t.Fatal("expected exact setup token to validate")
	}
	if svc.ValidateSetupToken(tok + "x") || svc.ValidateSetupToken("") || svc.ValidateSetupToken("wrong") {
		t.Fatal("expected invalid setup tokens to be rejected")
	}

	// SetupStatus reflects uncompleted state and detected host/origin.
	status := svc.SetupStatus("https://wire.example.com", "wire.example.com")
	if status.SetupCompleted || !status.SetupTokenRequired {
		t.Fatalf("unexpected SetupStatus: %+v", status)
	}
	if status.DetectedOrigin != "https://wire.example.com" || status.DetectedHost != "wire.example.com" {
		t.Fatalf("unexpected detected origin/host: %+v", status)
	}
	if status.DBMode != "embedded" || status.CacheMode != "embedded" {
		t.Fatalf("unexpected db/cache modes: %+v", status)
	}

	// Restarting before setup completes reuses the persisted token from file.
	svc2, err := New(ctx, iso.pool, dataDir, "", "embedded", "embedded", mediaDir, 256, false)
	if err != nil {
		t.Fatalf("second New: %v", err)
	}
	if svc2.SetupToken() != tok {
		t.Fatalf("expected restart to reuse setup token %q, got %q", tok, svc2.SetupToken())
	}

	// Explicit envToken overrides file token.
	svcEnv, err := New(ctx, iso.pool, dataDir, "custom-env-setup-token", "embedded", "embedded", mediaDir, 256, false)
	if err != nil {
		t.Fatalf("envToken New: %v", err)
	}
	if !svcEnv.ValidateSetupToken("custom-env-setup-token") {
		t.Fatal("expected envToken to validate")
	}

	// 2. CompleteSetup applies settings, marks completed, deletes setup-token file, clears token.
	completed, err := svcEnv.CompleteSetup(ctx, model.AdminSettingsPatch{
		InstanceName:     strPtr("Wire Studio"),
		PublicURL:        strPtr("https://wire.example.com/"),
		PublicDomain:     strPtr("WIRE.EXAMPLE.COM"),
		MaxPostChars:     intPtr(300),
		RegistrationMode: strPtr(model.RegistrationInviteOnly),
		TrustProxy:       boolPtr(true),
		AutoTLS:          boolPtr(true),
	})
	if err != nil {
		t.Fatalf("CompleteSetup: %v", err)
	}
	if !completed.SetupCompleted || completed.SetupCompletedAt == nil {
		t.Fatalf("expected setup_completed=true with timestamp, got %+v", completed)
	}
	if completed.InstanceName != "Wire Studio" || completed.PublicURL != "https://wire.example.com" || completed.PublicDomain != "wire.example.com" {
		t.Fatalf("unexpected completed settings: %+v", completed)
	}
	if svcEnv.MaxPostChars() != 300 || !svcEnv.TrustProxy() || !svcEnv.IsSetupCompleted() {
		t.Fatalf("in-memory cache did not refresh: max=%d trust=%v done=%v", svcEnv.MaxPostChars(), svcEnv.TrustProxy(), svcEnv.IsSetupCompleted())
	}
	if svcEnv.SetupToken() != "" {
		t.Fatalf("expected SetupToken() empty after completion, got %q", svcEnv.SetupToken())
	}
	if svcEnv.ValidateSetupToken("custom-env-setup-token") {
		t.Fatal("expected ValidateSetupToken to return false after completion")
	}
	if _, err := os.Stat(tokPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected setup-token file to be deleted after completion, stat err=%v", err)
	}

	// ServerConfig exposes live settings + basePath.
	sc := svcEnv.ServerConfig("/social")
	if sc.Name != "Wire Studio" || sc.MaxPostChars != 300 || !sc.SetupCompleted || sc.BasePath != "/social" || sc.RegistrationMode != model.RegistrationInviteOnly || !sc.TrustProxy || !sc.AutoTLS {
		t.Fatalf("unexpected ServerConfig: %+v", sc)
	}

	// Second CompleteSetup must fail with 409 SETUP_COMPLETED.
	if _, err := svcEnv.CompleteSetup(ctx, model.AdminSettingsPatch{InstanceName: strPtr("Again")}); !isAppErr(err, http.StatusConflict, model.ErrCodeSetupCompleted) {
		t.Fatalf("expected 409 SETUP_COMPLETED on second CompleteSetup, got %v", err)
	}
}

func TestAutoDetectPriorSeedAndMarkSetupCompleted(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()
	dataDir := t.TempDir()

	// Seed a user directly while setup_completed is still FALSE.
	_, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name)
		VALUES (1001, 'ada', 'ada', 'ada@tersewire.local', 'hash', 'Ada Lovelace')
	`)
	if err != nil {
		t.Fatalf("insert seeded user: %v", err)
	}

	// Write a stale setup-token file to confirm New() cleans it up.
	staleTokenPath := filepath.Join(dataDir, setupTokenFile)
	if err := os.WriteFile(staleTokenPath, []byte("stale\n"), 0o600); err != nil {
		t.Fatalf("write stale token: %v", err)
	}

	svc, err := New(ctx, iso.pool, dataDir, "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !svc.IsSetupCompleted() {
		t.Fatal("expected New() to auto-detect existing users and mark setup_completed=true")
	}
	if svc.SetupToken() != "" {
		t.Fatalf("expected empty setup token when auto-completed, got %q", svc.SetupToken())
	}
	if _, err := os.Stat(staleTokenPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale setup-token to be removed, err=%v", err)
	}

	// MarkSetupCompleted must also be idempotent.
	if err := svc.MarkSetupCompleted(ctx); err != nil {
		t.Fatalf("MarkSetupCompleted: %v", err)
	}
}

func TestSaveSettingsValidationAndLiveUpdates(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "embedded", "embedded", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	badPatches := []struct {
		name  string
		patch model.AdminSettingsPatch
	}{
		{"empty name", model.AdminSettingsPatch{InstanceName: strPtr("   ")}},
		{"name too long", model.AdminSettingsPatch{InstanceName: strPtr(strings.Repeat("a", 61))}},
		{"max chars too low", model.AdminSettingsPatch{MaxPostChars: intPtr(63)}},
		{"max chars too high", model.AdminSettingsPatch{MaxPostChars: intPtr(513)}},
		{"bad registration mode", model.AdminSettingsPatch{RegistrationMode: strPtr("public")}},
		{"bad url scheme", model.AdminSettingsPatch{PublicURL: strPtr("ftp://example.com")}},
		{"url with query", model.AdminSettingsPatch{PublicURL: strPtr("https://example.com?a=1")}},
		{"domain with scheme", model.AdminSettingsPatch{PublicDomain: strPtr("https://example.com")}},
		{"domain with slash", model.AdminSettingsPatch{PublicDomain: strPtr("example.com/social")}},
		{"auto_tls without domain", model.AdminSettingsPatch{AutoTLS: boolPtr(true)}},
		{"auto_tls with localhost", model.AdminSettingsPatch{PublicDomain: strPtr("localhost"), AutoTLS: boolPtr(true)}},
	}

	for _, tc := range badPatches {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.SaveSettings(ctx, tc.patch); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
				t.Fatalf("expected 422 VALIDATION_ERROR for %s, got %v", tc.name, err)
			}
		})
	}

	updated, err := svc.SaveSettings(ctx, model.AdminSettingsPatch{
		InstanceName:     strPtr("Tersewire Labs"),
		PublicURL:        strPtr("https://example.com/social/"),
		PublicDomain:     strPtr("social.example.com"),
		MaxPostChars:     intPtr(512),
		RegistrationMode: strPtr(model.RegistrationClosed),
		TrustProxy:       boolPtr(true),
		AutoTLS:          boolPtr(true),
	})
	if err != nil {
		t.Fatalf("SaveSettings valid: %v", err)
	}
	if updated.PublicURL != "https://example.com/social" || updated.MaxPostChars != 512 || updated.RegistrationMode != model.RegistrationClosed {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}
	if svc.MaxPostChars() != 512 || !svc.TrustProxy() {
		t.Fatalf("cache mismatch after SaveSettings: max=%d trust=%v", svc.MaxPostChars(), svc.TrustProxy())
	}

	// Concurrent reads while saving must be race-free under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = svc.Settings()
				_ = svc.MaxPostChars()
				_ = svc.TrustProxy()
				_ = svc.ServerConfig("")
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(v int) {
			defer wg.Done()
			_, _ = svc.SaveSettings(ctx, model.AdminSettingsPatch{MaxPostChars: intPtr(128 + v*32)})
		}(i)
	}
	wg.Wait()
}

func TestInviteCodesAndAtomicConcurrency(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	// Create superadmin user to own invites.
	_, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES (2001, 'rootadmin', 'rootadmin', 'root@tersewire.local', 'hash', 'Root Admin', 'superadmin')
	`)
	if err != nil {
		t.Fatalf("insert superadmin: %v", err)
	}

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "embedded", "embedded", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Create invite with max_uses=3 and test 20 concurrent consumers -> exactly 3 succeed!
	inv, err := svc.CreateInvite(ctx, 2001, "Team batch", 3, 24)
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	if inv.MaxUses != 3 || inv.UseCount != 0 || inv.ExpiresAt == nil || !strings.HasPrefix(inv.Code, "TW-") {
		t.Fatalf("unexpected invite: %+v", inv)
	}

	var succeeded atomic.Int32
	var failed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := svc.ValidateAndConsumeInvite(ctx, strings.ToLower(inv.Code))
			if err == nil {
				succeeded.Add(1)
			} else if isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeInvalidInvite) {
				failed.Add(1)
			} else {
				t.Errorf("unexpected error consuming invite: %v", err)
			}
		}()
	}
	wg.Wait()

	if succeeded.Load() != 3 || failed.Load() != 17 {
		t.Fatalf("expected exactly 3 successes and 17 INVALID_INVITE failures, got ok=%d fail=%d", succeeded.Load(), failed.Load())
	}

	// Revoke invite prevents consumption even when uses remain.
	inv2, err := svc.CreateInvite(ctx, 2001, "Revocable", 5, 0)
	if err != nil {
		t.Fatalf("CreateInvite 2: %v", err)
	}
	if err := svc.RevokeInvite(ctx, inv2.Code); err != nil {
		t.Fatalf("RevokeInvite: %v", err)
	}
	if err := svc.ValidateAndConsumeInvite(ctx, inv2.Code); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeInvalidInvite) {
		t.Fatalf("expected INVALID_INVITE for revoked code, got %v", err)
	}

	// Expired invite fails.
	inv3, err := svc.CreateInvite(ctx, 2001, "Expiring", 5, 1)
	if err != nil {
		t.Fatalf("CreateInvite 3: %v", err)
	}
	if _, err := iso.pool.Exec(ctx, `UPDATE invite_codes SET expires_at = NOW() - INTERVAL '1 minute' WHERE code = $1`, inv3.Code); err != nil {
		t.Fatalf("backdate invite: %v", err)
	}
	if err := svc.ValidateAndConsumeInvite(ctx, inv3.Code); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeInvalidInvite) {
		t.Fatalf("expected INVALID_INVITE for expired code, got %v", err)
	}

	// Revoking nonexistent invite returns 404.
	if err := svc.RevokeInvite(ctx, "TW-DOES-NOT-EXIST"); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		t.Fatalf("expected 404 NOT_FOUND for unknown invite, got %v", err)
	}

	// ListInvites returns all 3 invites.
	list, err := svc.ListInvites(ctx)
	if err != nil {
		t.Fatalf("ListInvites: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 invites, got %d", len(list))
	}
}

func TestOverviewUserListingAndSuspension(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()
	mediaDir := t.TempDir()

	// Write two local media files so GetOverview measures real disk bytes.
	if err := os.WriteFile(filepath.Join(mediaDir, "101.png"), make([]byte, 1200), 0o644); err != nil {
		t.Fatalf("write media file 1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mediaDir, "102.png"), make([]byte, 800), 0o644); err != nil {
		t.Fatalf("write media file 2: %v", err)
	}

	// Seed 2 superadmins + 1 regular user + 2 active posts + 1 deleted post + 1 session for regular user.
	_, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role) VALUES
			(3001, 'admin1', 'admin1', 'a1@tersewire.local', 'h', 'Primary Admin', 'superadmin'),
			(3002, 'admin2', 'admin2', 'a2@tersewire.local', 'h', 'Backup Admin', 'superadmin'),
			(3003, 'alice',  'alice',  'alice@tersewire.local', 'h', 'Alice Writer', 'user');

		INSERT INTO posts (id, author_id, body, conversation_id, deleted_at) VALUES
			(4001, 3001, 'hello one', 4001, NULL),
			(4002, 3003, 'hello two', 4002, NULL),
			(4003, 3003, 'deleted post', 4003, NOW());

		INSERT INTO sessions (token_hash, user_id, expires_at) VALUES
			(E'\\xdeadbeef', 3003, NOW() + INTERVAL '1 day');
	`)
	if err != nil {
		t.Fatalf("seed overview fixture: %v", err)
	}

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "embedded", "embedded", mediaDir, 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	// Warm a cached user key in Redis to confirm SuspendUser/RestoreUser evict it.
	if err := iso.rdb.Set(ctx, "user:3003", `{"id":"3003"}`, time.Minute).Err(); err != nil {
		t.Fatalf("seed redis user cache: %v", err)
	}

	overview, err := svc.GetOverview(ctx)
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if overview.TotalUsers != 3 || overview.ActivePosts != 2 {
		t.Fatalf("unexpected counts: %+v", overview)
	}
	if overview.MediaFileCount != 2 || overview.MediaDiskBytes != 2000 {
		t.Fatalf("unexpected media stats: %+v", overview)
	}
	if overview.DBMode != "embedded" || overview.CacheMode != "embedded" || overview.GoVersion != runtime.Version() {
		t.Fatalf("unexpected runtime overview: %+v", overview)
	}

	// ListUsers unfiltered & filtered.
	allUsers, err := svc.ListUsers(ctx, "", 50)
	if err != nil || len(allUsers) != 3 {
		t.Fatalf("ListUsers all failed: len=%d err=%v", len(allUsers), err)
	}
	filtered, err := svc.ListUsers(ctx, "writer", 50)
	if err != nil || len(filtered) != 1 || filtered[0].Handle != "alice" || filtered[0].Role != "" {
		t.Fatalf("ListUsers filtered unexpected: %+v err=%v", filtered, err)
	}

	// Cannot suspend self.
	if err := svc.SuspendUser(ctx, 3001, 3001); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected 422 on self-suspend, got %v", err)
	}
	// Cannot suspend another superadmin.
	if err := svc.SuspendUser(ctx, 3001, 3002); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 on suspending superadmin, got %v", err)
	}
	// Suspend normal user -> sets suspended_at, deletes sessions, evicts Redis cache.
	if err := svc.SuspendUser(ctx, 3001, 3003); err != nil {
		t.Fatalf("SuspendUser alice: %v", err)
	}
	var sessionCount int
	if err := iso.pool.QueryRow(ctx, `SELECT COUNT(*) FROM sessions WHERE user_id = 3003`).Scan(&sessionCount); err != nil || sessionCount != 0 {
		t.Fatalf("expected 0 active sessions after suspend, got count=%d err=%v", sessionCount, err)
	}
	if exists, _ := iso.rdb.Exists(ctx, "user:3003").Result(); exists != 0 {
		t.Fatal("expected user:3003 Redis cache to be evicted on SuspendUser")
	}

	afterSuspend, err := svc.ListUsers(ctx, "alice", 10)
	if err != nil || len(afterSuspend) != 1 || afterSuspend[0].SuspendedAt == nil {
		t.Fatalf("expected alice SuspendedAt != nil, got %+v err=%v", afterSuspend, err)
	}

	// RestoreUser clears suspended_at.
	if err := svc.RestoreUser(ctx, 3003); err != nil {
		t.Fatalf("RestoreUser alice: %v", err)
	}
	afterRestore, err := svc.ListUsers(ctx, "alice", 10)
	if err != nil || len(afterRestore) != 1 || afterRestore[0].SuspendedAt != nil {
		t.Fatalf("expected alice SuspendedAt == nil after restore, got %+v err=%v", afterRestore, err)
	}
	if err := svc.RestoreUser(ctx, 999999); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		t.Fatalf("expected 404 on restoring unknown user, got %v", err)
	}
}
