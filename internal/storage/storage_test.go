package storage

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestPostgresRedisAndMigrationsIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	}
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379/0"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := NewPostgresPool(ctx, dbURL)
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	defer pool.Close()

	rdb, err := NewRedisClient(ctx, redisURL)
	if err != nil {
		t.Fatalf("NewRedisClient: %v", err)
	}
	defer func() { _ = rdb.Close() }()

	// Run migrations twice to verify strict idempotency.
	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatalf("first RunMigrations: %v", err)
	}
	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatalf("second RunMigrations (idempotency): %v", err)
	}

	// Verify expected tables exist and forbidden columns do not exist on users.
	expectedTables := []string{
		"users", "sessions", "posts", "media", "post_media",
		"flock_edges", "likes", "bookmarks", "post_hashtags",
		"post_mentions", "notifications", "schema_migrations",
	}
	for _, tbl := range expectedTables {
		var exists bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = $1
			)
		`, tbl).Scan(&exists)
		if err != nil || !exists {
			t.Fatalf("expected table %q to exist (exists=%v, err=%v)", tbl, exists, err)
		}
	}

	for _, forbiddenCol := range []string{"website", "verified", "badge", "premium"} {
		var exists bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = 'public' AND table_name = 'users' AND column_name = $1
			)
		`, forbiddenCol).Scan(&exists)
		if err != nil {
			t.Fatalf("check forbidden column %q: %v", forbiddenCol, err)
		}
		if exists {
			t.Fatalf("forbidden column %q must not exist on users table", forbiddenCol)
		}
	}
}
