package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings for the Tersewire server.
type Config struct {
	Port                     int
	DatabaseURL              string
	RedisURL                 string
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
	TrustProxy               bool
}

// Load reads configuration from environment variables with sane self-hosted defaults.
func Load() (*Config, error) {
	cfg := &Config{
		Port:                     8080,
		DatabaseURL:              "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable",
		RedisURL:                 "redis://localhost:6379/0",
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
	}
	if v := envStr("TRUST_PROXY"); v != "" {
		cfg.TrustProxy, err = strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid TRUST_PROXY %q: %w", v, err)
		}
	}

	return cfg, nil
}

// Addr returns the TCP listen address (":<port>").
func (c *Config) Addr() string {
	return fmt.Sprintf(":%d", c.Port)
}

func envStr(key string) string {
	return strings.TrimSpace(os.Getenv(key))
}
