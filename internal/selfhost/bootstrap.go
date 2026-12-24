package selfhost

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	bootstrapFileName   = "bootstrap.json"
	setupTokenFileName  = "setup-token"
	setupTokenByteCount = 24
	probeTimeout        = 8 * time.Second
)

// BootstrapConfigPath returns the path to {dataDir}/bootstrap.json.
func BootstrapConfigPath(dataDir string) string {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		dir = "./data"
	}
	return filepath.Join(filepath.Clean(dir), bootstrapFileName)
}

// BootstrapConfigExists reports whether {dataDir}/bootstrap.json exists as a regular file.
func BootstrapConfigExists(dataDir string) bool {
	info, err := os.Stat(BootstrapConfigPath(dataDir))
	return err == nil && !info.IsDir()
}

// LoadBootstrapConfig reads and validates {dataDir}/bootstrap.json.
// Returns os.ErrNotExist when the file does not exist.
func LoadBootstrapConfig(dataDir string) (*model.BootstrapConfig, error) {
	path := BootstrapConfigPath(dataDir)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var cfg model.BootstrapConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse bootstrap config %s: %w", path, err)
	}

	cfg.DBMode = normalizeStorageMode(cfg.DBMode)
	cfg.CacheMode = normalizeStorageMode(cfg.CacheMode)
	cfg.DatabaseURL = strings.TrimSpace(cfg.DatabaseURL)
	cfg.RedisURL = strings.TrimSpace(cfg.RedisURL)

	if cfg.DBMode != "embedded" && cfg.DBMode != "external" {
		return nil, fmt.Errorf("invalid db_mode %q in bootstrap config", cfg.DBMode)
	}
	if cfg.DBMode == "external" && cfg.DatabaseURL == "" {
		return nil, errors.New("bootstrap config sets db_mode=external without database_url")
	}
	if cfg.CacheMode != "embedded" && cfg.CacheMode != "external" {
		return nil, fmt.Errorf("invalid cache_mode %q in bootstrap config", cfg.CacheMode)
	}
	if cfg.CacheMode == "external" && cfg.RedisURL == "" {
		return nil, errors.New("bootstrap config sets cache_mode=external without redis_url")
	}

	return &cfg, nil
}

// SaveBootstrapConfig atomically writes {dataDir}/bootstrap.json with strict 0600 permissions.
func SaveBootstrapConfig(dataDir string, cfg model.BootstrapConfig) error {
	cfg.DBMode = normalizeStorageMode(cfg.DBMode)
	cfg.CacheMode = normalizeStorageMode(cfg.CacheMode)
	cfg.DatabaseURL = strings.TrimSpace(cfg.DatabaseURL)
	cfg.RedisURL = strings.TrimSpace(cfg.RedisURL)

	if cfg.DBMode == "" {
		if cfg.DatabaseURL != "" {
			cfg.DBMode = "external"
		} else {
			cfg.DBMode = "embedded"
		}
	}
	if cfg.DBMode != "embedded" && cfg.DBMode != "external" {
		return fmt.Errorf("invalid db_mode %q: must be 'embedded' or 'external'", cfg.DBMode)
	}
	if cfg.DBMode == "embedded" {
		cfg.DatabaseURL = ""
	} else if cfg.DatabaseURL == "" {
		return errors.New("database_url is required when db_mode is 'external'")
	}

	if cfg.CacheMode == "" {
		if cfg.RedisURL != "" {
			cfg.CacheMode = "external"
		} else {
			cfg.CacheMode = "embedded"
		}
	}
	if cfg.CacheMode != "embedded" && cfg.CacheMode != "external" {
		return fmt.Errorf("invalid cache_mode %q: must be 'embedded' or 'external'", cfg.CacheMode)
	}
	if cfg.CacheMode == "embedded" {
		cfg.RedisURL = ""
	} else if cfg.RedisURL == "" {
		return errors.New("redis_url is required when cache_mode is 'external'")
	}

	path := BootstrapConfigPath(dataDir)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create data dir for bootstrap config: %w", err)
	}

	payload, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal bootstrap config: %w", err)
	}
	payload = append(payload, '\n')

	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, payload, 0o600); err != nil {
		return fmt.Errorf("write bootstrap config temp file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod bootstrap config temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("commit bootstrap config: %w", err)
	}

	return nil
}

// LocalPostgresAvailable reports whether local PostgreSQL cluster binaries are available
// to launch Tersewire's self-managed embedded PostgreSQL cluster.
func LocalPostgresAvailable(dataDir string) bool {
	_, err := FindPostgresBinaries(dataDir)
	return err == nil
}

// TestPostgresConnection connects to dsn via pgx, executes SELECT version(), measures
// round-trip latency in milliseconds, and closes the connection cleanly.
func TestPostgresConnection(ctx context.Context, dsn string) (version string, latencyMs int64, err error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return "", 0, errors.New("PostgreSQL connection URL is required")
	}

	probeCtx, cancel := withProbeTimeout(ctx)
	defer cancel()

	start := time.Now()
	conn, err := pgx.Connect(probeCtx, dsn)
	if err != nil {
		return "", time.Since(start).Milliseconds(), fmt.Errorf("connect postgres: %w", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		_ = conn.Close(closeCtx)
	}()

	if err := conn.QueryRow(probeCtx, `SELECT version()`).Scan(&version); err != nil {
		return "", time.Since(start).Milliseconds(), fmt.Errorf("query postgres version: %w", err)
	}

	return version, time.Since(start).Milliseconds(), nil
}

// TestRedisConnection connects to redisURL via go-redis, sends PING, measures
// round-trip latency in milliseconds, and closes the client cleanly.
func TestRedisConnection(ctx context.Context, redisURL string) (latencyMs int64, err error) {
	redisURL = strings.TrimSpace(redisURL)
	if redisURL == "" {
		return 0, errors.New("Redis connection URL is required")
	}

	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		return 0, fmt.Errorf("parse redis url: %w", err)
	}
	opts.DialTimeout = 5 * time.Second
	opts.ReadTimeout = 3 * time.Second
	opts.WriteTimeout = 3 * time.Second
	opts.PoolSize = 1

	probeCtx, cancel := withProbeTimeout(ctx)
	defer cancel()

	start := time.Now()
	client := redis.NewClient(opts)
	defer func() { _ = client.Close() }()

	if err := client.Ping(probeCtx).Err(); err != nil {
		return time.Since(start).Milliseconds(), fmt.Errorf("ping redis: %w", err)
	}

	return time.Since(start).Milliseconds(), nil
}

// EnsureSetupToken returns the active one-time setup token for Pre-Boot Bootstrap Mode,
// preferring envToken, then an existing {dataDir}/setup-token file, or generating a new
// cryptographically random token written with 0600 permissions.
func EnsureSetupToken(dataDir, envToken string) (token string, tokenPath string, err error) {
	dir := strings.TrimSpace(dataDir)
	if dir != "" {
		tokenPath = filepath.Join(filepath.Clean(dir), setupTokenFileName)
	}

	envToken = strings.TrimSpace(envToken)
	if envToken != "" {
		if tokenPath != "" {
			if err := writeSecretFile(tokenPath, envToken+"\n"); err != nil {
				return "", tokenPath, err
			}
		}
		return envToken, tokenPath, nil
	}

	if tokenPath != "" {
		if raw, readErr := os.ReadFile(tokenPath); readErr == nil {
			if existing := strings.TrimSpace(string(raw)); existing != "" {
				return existing, tokenPath, nil
			}
		} else if !errors.Is(readErr, os.ErrNotExist) {
			return "", tokenPath, fmt.Errorf("read setup token file: %w", readErr)
		}
	}

	buf := make([]byte, setupTokenByteCount)
	if _, err := rand.Read(buf); err != nil {
		return "", tokenPath, fmt.Errorf("generate setup token: %w", err)
	}
	tok := base64.RawURLEncoding.EncodeToString(buf)

	if tokenPath != "" {
		if err := writeSecretFile(tokenPath, tok+"\n"); err != nil {
			return "", tokenPath, err
		}
	}

	return tok, tokenPath, nil
}

func writeSecretFile(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create dir for %s: %w", filepath.Base(path), err)
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename %s: %w", filepath.Base(path), err)
	}
	return nil
}

func normalizeStorageMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "embedded", "embedded_postgres", "embedded_redis":
		return "embedded"
	case "external", "external_postgres", "external_redis":
		return "external"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func withProbeTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.WithTimeout(context.Background(), probeTimeout)
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, probeTimeout)
}
