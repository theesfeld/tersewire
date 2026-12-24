package config

import (
	"path/filepath"
	"testing"
)

func clearConfigEnv(t *testing.T) {
	t.Helper()
	keys := []string{
		"PORT", "DATABASE_URL", "REDIS_URL", "DATA_DIR",
		"PUBLIC_URL", "PUBLIC_DOMAIN", "BASE_PATH", "AUTO_TLS",
		"TERSEWIRE_SETUP_TOKEN", "ACCESS_LOG",
		"POST_MAX_CHARS", "MAX_MEDIA_PER_POST", "FANOUT_CELEBRITY_THRESHOLD",
		"MEDIA_DIR", "COOKIE_SECURE", "SESSION_TTL",
		"DATACENTER_ID", "WORKER_ID", "STATIC_DIR", "RATE_LIMIT_RPS", "TRUST_PROXY",
	}
	for _, k := range keys {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearConfigEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.Port != 8080 {
		t.Fatalf("Port = %d, want 8080", cfg.Port)
	}
	if cfg.DatabaseURL != "" {
		t.Fatalf("DatabaseURL = %q, want empty for embedded mode", cfg.DatabaseURL)
	}
	if !cfg.UseEmbeddedPostgres() {
		t.Fatalf("UseEmbeddedPostgres() = false, want true")
	}
	if cfg.RedisURL != "" {
		t.Fatalf("RedisURL = %q, want empty for embedded mode", cfg.RedisURL)
	}
	if !cfg.UseEmbeddedRedis() {
		t.Fatalf("UseEmbeddedRedis() = false, want true")
	}
	if cfg.DataDir != "./data" {
		t.Fatalf("DataDir = %q, want ./data", cfg.DataDir)
	}
	if cfg.MediaDir != "./data/media" {
		t.Fatalf("MediaDir = %q, want ./data/media", cfg.MediaDir)
	}
	if cfg.PublicURL != "" || cfg.PublicDomain != "" || cfg.BasePath != "" {
		t.Fatalf("unexpected public defaults: url=%q domain=%q basePath=%q", cfg.PublicURL, cfg.PublicDomain, cfg.BasePath)
	}
	if cfg.AutoTLS || cfg.AccessLog || cfg.TrustProxy || cfg.CookieSecure {
		t.Fatalf("expected bool defaults to be false")
	}
	if cfg.SetupToken != "" {
		t.Fatalf("SetupToken = %q, want empty", cfg.SetupToken)
	}
	if cfg.PostgresDir() != filepath.Join("./data", "postgres") {
		t.Fatalf("PostgresDir() = %q", cfg.PostgresDir())
	}
	if cfg.CertsDir() != filepath.Join("./data", "certs") {
		t.Fatalf("CertsDir() = %q", cfg.CertsDir())
	}
}

func TestLoadSelfHostedEnvOverrides(t *testing.T) {
	clearConfigEnv(t)

	t.Setenv("DATA_DIR", "/var/lib/tersewire")
	t.Setenv("DATABASE_URL", DefaultPostgresURL)
	t.Setenv("REDIS_URL", DefaultRedisURL)
	t.Setenv("PUBLIC_URL", "https://wire.example.com/social/")
	t.Setenv("PUBLIC_DOMAIN", "Wire.Example.Com.")
	t.Setenv("BASE_PATH", "social/")
	t.Setenv("AUTO_TLS", "true")
	t.Setenv("TERSEWIRE_SETUP_TOKEN", "setup-secret-123")
	t.Setenv("ACCESS_LOG", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.UseEmbeddedPostgres() || cfg.UseEmbeddedRedis() {
		t.Fatalf("expected external DB/Redis mode when URLs are explicitly provided")
	}
	if cfg.DataDir != "/var/lib/tersewire" {
		t.Fatalf("DataDir = %q, want /var/lib/tersewire", cfg.DataDir)
	}
	if cfg.MediaDir != "/var/lib/tersewire/media" {
		t.Fatalf("MediaDir = %q, want /var/lib/tersewire/media", cfg.MediaDir)
	}
	if cfg.PublicURL != "https://wire.example.com/social" {
		t.Fatalf("PublicURL = %q, want https://wire.example.com/social", cfg.PublicURL)
	}
	if cfg.PublicDomain != "wire.example.com" {
		t.Fatalf("PublicDomain = %q, want wire.example.com", cfg.PublicDomain)
	}
	if cfg.BasePath != "/social" {
		t.Fatalf("BasePath = %q, want /social", cfg.BasePath)
	}
	if !cfg.AutoTLS || !cfg.AccessLog {
		t.Fatalf("AutoTLS=%v AccessLog=%v, want both true", cfg.AutoTLS, cfg.AccessLog)
	}
	if cfg.SetupToken != "setup-secret-123" {
		t.Fatalf("SetupToken = %q, want setup-secret-123", cfg.SetupToken)
	}

	// Explicit MEDIA_DIR takes precedence over DATA_DIR/media.
	t.Setenv("MEDIA_DIR", "/mnt/uploads")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() with MEDIA_DIR error: %v", err)
	}
	if cfg.MediaDir != "/mnt/uploads" {
		t.Fatalf("MediaDir = %q, want /mnt/uploads", cfg.MediaDir)
	}
}

func TestNormalizeBasePath(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"/", ""},
		{"   ", ""},
		{"social", "/social"},
		{"/social", "/social"},
		{"/social/", "/social"},
		{"apps/social/", "/apps/social"},
	}
	for _, tc := range valid {
		got, err := NormalizeBasePath(tc.in)
		if err != nil {
			t.Fatalf("NormalizeBasePath(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeBasePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"/a//b",
		"/../secret",
		"/social?x=1",
		"/social#frag",
		"https://example.com/social",
		"/bad path",
	}
	for _, in := range invalid {
		if _, err := NormalizeBasePath(in); err == nil {
			t.Fatalf("NormalizeBasePath(%q) expected error, got nil", in)
		}
	}
}

func TestLoadValidationErrors(t *testing.T) {
	cases := []struct {
		key string
		val string
	}{
		{"PUBLIC_URL", "ftp://example.com"},
		{"PUBLIC_URL", "not-a-url"},
		{"PUBLIC_DOMAIN", "https://wire.example.com"},
		{"PUBLIC_DOMAIN", "wire.example.com:8080"},
		{"BASE_PATH", "/../etc"},
		{"AUTO_TLS", "maybe"},
		{"ACCESS_LOG", "nope"},
	}

	for _, tc := range cases {
		t.Run(tc.key+"="+tc.val, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv(tc.key, tc.val)
			if _, err := Load(); err == nil {
				t.Fatalf("Load() with %s=%q expected error, got nil", tc.key, tc.val)
			}
		})
	}
}
