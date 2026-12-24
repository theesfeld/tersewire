package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultPostgresURL is the default external PostgreSQL DSN for local Docker/dev setups.
	DefaultPostgresURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"

	// DefaultRedisURL is the default external Redis URL for local Docker/dev setups.
	DefaultRedisURL = "redis://localhost:6379/0"
)

// Config holds all runtime settings for the Tersewire server.
type Config struct {
	Port                     int
	DatabaseURL              string
	RedisURL                 string
	DataDir                  string
	PublicURL                string
	PublicDomain             string
	BasePath                 string
	AutoTLS                  bool
	SetupToken               string
	AccessLog                bool
	PostMaxChars             int
	MaxMediaPerPost          int
	FanoutCelebrityThreshold int
	MediaDir                 string
	CookieSecure             bool
	SessionTTL               time.Duration
	DatacenterID             int64
	WorkerID                 int64
	StaticDir                string
	RateLimitRPS             float64
	RateLimitRPSFromEnv      bool
	TrustProxy               bool
	GeoIPDBPath              string
}

// Load reads configuration from environment variables with sane self-hosted defaults.
// When DATABASE_URL or REDIS_URL is unset, it remains empty so the application can
// launch its self-managed embedded database and in-process Redis-compatible cache.
func Load() (*Config, error) {
	cfg := &Config{
		Port:                     8080,
		DatabaseURL:              "",
		RedisURL:                 "",
		DataDir:                  "./data",
		PublicURL:                "",
		PublicDomain:             "",
		BasePath:                 "",
		AutoTLS:                  false,
		SetupToken:               "",
		AccessLog:                false,
		PostMaxChars:             256,
		MaxMediaPerPost:          4,
		FanoutCelebrityThreshold: 500,
		MediaDir:                 "./data/media",
		CookieSecure:             false,
		SessionTTL:               720 * time.Hour,
		DatacenterID:             0,
		WorkerID:                 0,
		StaticDir:                "./web/dist",
		RateLimitRPS:             100,
		TrustProxy:               false,
		GeoIPDBPath:              "",
	}

	var err error
	if v := envStr("PORT"); v != "" {
		cfg.Port, err = strconv.Atoi(v)
		if err != nil || cfg.Port < 1 || cfg.Port > 65535 {
			return nil, fmt.Errorf("invalid PORT %q: must be 1..65535", v)
		}
	}
	if v := envStr("DATABASE_URL"); v != "" {
		cfg.DatabaseURL = v
	}
	if v := envStr("REDIS_URL"); v != "" {
		cfg.RedisURL = v
	}
	dataDirOverridden := false
	if v := envStr("DATA_DIR"); v != "" {
		cfg.DataDir = filepath.Clean(v)
		dataDirOverridden = true
	}
	if v := envStr("PUBLIC_URL"); v != "" {
		normalized, normErr := normalizePublicURL(v)
		if normErr != nil {
			return nil, fmt.Errorf("invalid PUBLIC_URL %q: %w", v, normErr)
		}
		cfg.PublicURL = normalized
	}
	if v := envStr("PUBLIC_DOMAIN"); v != "" {
		normalized, normErr := normalizePublicDomain(v)
		if normErr != nil {
			return nil, fmt.Errorf("invalid PUBLIC_DOMAIN %q: %w", v, normErr)
		}
		cfg.PublicDomain = normalized
	}
	if v := envStr("BASE_PATH"); v != "" {
		cfg.BasePath, err = NormalizeBasePath(v)
		if err != nil {
			return nil, fmt.Errorf("invalid BASE_PATH %q: %w", v, err)
		}
	}
	if v := envStr("AUTO_TLS"); v != "" {
		cfg.AutoTLS, err = strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid AUTO_TLS %q: %w", v, err)
		}
	}
	if v := envStr("TERSEWIRE_SETUP_TOKEN"); v != "" {
		cfg.SetupToken = v
	}
	if v := envStr("ACCESS_LOG"); v != "" {
		cfg.AccessLog, err = strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid ACCESS_LOG %q: %w", v, err)
		}
	}
	if v := envStr("POST_MAX_CHARS"); v != "" {
		cfg.PostMaxChars, err = strconv.Atoi(v)
		if err != nil || cfg.PostMaxChars < 1 || cfg.PostMaxChars > 4096 {
			return nil, fmt.Errorf("invalid POST_MAX_CHARS %q: must be 1..4096", v)
		}
	}
	if v := envStr("MAX_MEDIA_PER_POST"); v != "" {
		cfg.MaxMediaPerPost, err = strconv.Atoi(v)
		if err != nil || cfg.MaxMediaPerPost < 1 || cfg.MaxMediaPerPost > 4 {
			return nil, fmt.Errorf("invalid MAX_MEDIA_PER_POST %q: must be 1..4", v)
		}
	}
	if v := envStr("FANOUT_CELEBRITY_THRESHOLD"); v != "" {
		cfg.FanoutCelebrityThreshold, err = strconv.Atoi(v)
		if err != nil || cfg.FanoutCelebrityThreshold < 1 {
			return nil, fmt.Errorf("invalid FANOUT_CELEBRITY_THRESHOLD %q: must be >= 1", v)
		}
	}
	if v := envStr("MEDIA_DIR"); v != "" {
		cfg.MediaDir = v
	} else if dataDirOverridden {
		cfg.MediaDir = filepath.Join(cfg.DataDir, "media")
	}
	if v := envStr("COOKIE_SECURE"); v != "" {
		cfg.CookieSecure, err = strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid COOKIE_SECURE %q: %w", v, err)
		}
	}
	if v := envStr("SESSION_TTL"); v != "" {
		cfg.SessionTTL, err = time.ParseDuration(v)
		if err != nil || cfg.SessionTTL <= 0 {
			return nil, fmt.Errorf("invalid SESSION_TTL %q: must be positive duration", v)
		}
	}
	if v := envStr("DATACENTER_ID"); v != "" {
		cfg.DatacenterID, err = strconv.ParseInt(v, 10, 64)
		if err != nil || cfg.DatacenterID < 0 || cfg.DatacenterID > 31 {
			return nil, fmt.Errorf("invalid DATACENTER_ID %q: must be 0..31", v)
		}
	}
	if v := envStr("WORKER_ID"); v != "" {
		cfg.WorkerID, err = strconv.ParseInt(v, 10, 64)
		if err != nil || cfg.WorkerID < 0 || cfg.WorkerID > 31 {
			return nil, fmt.Errorf("invalid WORKER_ID %q: must be 0..31", v)
		}
	}
	if v := envStr("STATIC_DIR"); v != "" {
		cfg.StaticDir = v
	}
	if v := envStr("RATE_LIMIT_RPS"); v != "" {
		cfg.RateLimitRPS, err = strconv.ParseFloat(v, 64)
		if err != nil || cfg.RateLimitRPS <= 0 {
			return nil, fmt.Errorf("invalid RATE_LIMIT_RPS %q: must be > 0", v)
		}
		cfg.RateLimitRPSFromEnv = true
	}
	if v := envStr("TRUST_PROXY"); v != "" {
		cfg.TrustProxy, err = strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid TRUST_PROXY %q: %w", v, err)
		}
	}
	if v := envStr("GEOIP_DB_PATH"); v != "" {
		cfg.GeoIPDBPath = filepath.Clean(v)
	}

	return cfg, nil
}

// Addr returns the TCP listen address (":<port>").
func (c *Config) Addr() string {
	return fmt.Sprintf(":%d", c.Port)
}

// PostgresDir returns the private embedded PostgreSQL cluster directory inside DataDir.
func (c *Config) PostgresDir() string {
	return filepath.Join(c.DataDir, "postgres")
}

// CertsDir returns the local ACME TLS certificate cache directory inside DataDir.
func (c *Config) CertsDir() string {
	return filepath.Join(c.DataDir, "certs")
}

// UseEmbeddedPostgres reports whether Tersewire should manage a private local PostgreSQL cluster.
func (c *Config) UseEmbeddedPostgres() bool {
	return strings.TrimSpace(c.DatabaseURL) == ""
}

// UseEmbeddedRedis reports whether Tersewire should launch the in-process Redis-compatible cache.
func (c *Config) UseEmbeddedRedis() bool {
	return strings.TrimSpace(c.RedisURL) == ""
}

// NormalizeBasePath canonicalizes an optional URL path prefix such as "" or "/social".
func NormalizeBasePath(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if strings.ContainsAny(s, " \t\r\n?#\\") || strings.Contains(s, "://") {
		return "", fmt.Errorf("must be a clean URL path prefix without whitespace, query, fragment, or scheme")
	}
	trimmed := strings.Trim(s, "/")
	if trimmed == "" {
		return "", nil
	}
	parts := strings.Split(trimmed, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", fmt.Errorf("contains empty or relative path segment")
		}
		for _, r := range p {
			if r < 0x20 || r == 0x7f {
				return "", fmt.Errorf("contains control character")
			}
		}
	}
	return "/" + strings.Join(parts, "/"), nil
}

func normalizePublicURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(s)
	if err != nil {
		return "", err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("must include http:// or https:// scheme and host")
	}
	return s, nil
}

func normalizePublicDomain(raw string) (string, error) {
	d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if d == "" {
		return "", nil
	}
	if strings.ContainsAny(d, " \t\r\n/:@?*#\\") {
		return "", fmt.Errorf("must be a bare hostname without scheme, port, or path")
	}
	return d, nil
}

func envStr(key string) string {
	return strings.TrimSpace(os.Getenv(key))
}
