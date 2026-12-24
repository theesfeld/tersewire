package gateway

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/seed"
	"github.com/theesfeld/tersewire/internal/selfhost"
)

// BootstrapCompleteResult is returned by BootstrapOptions.OnComplete after booting
// the full application, creating the superadmin account, and hot-swapping the live handler.
type BootstrapCompleteResult struct {
	User   *model.User
	Token  string
	Config model.ServerConfig
	Seeded *seed.Summary
}

// BootstrapOptions configures Tersewire's zero-database Pre-Boot Bootstrap Mode HTTP handler.
type BootstrapOptions struct {
	Config     *config.Config
	SetupToken string
	OnComplete func(ctx context.Context, bootCfg model.BootstrapConfig, req model.SetupCompleteRequest, seedDemo bool) (*BootstrapCompleteResult, error)
}

type bootstrapGateway struct {
	cfg        *config.Config
	setupToken string
	onComplete func(ctx context.Context, bootCfg model.BootstrapConfig, req model.SetupCompleteRequest, seedDemo bool) (*BootstrapCompleteResult, error)

	mu        sync.Mutex
	completed bool
}

type bootstrapHealthResponse struct {
	Status        string `json:"status"`
	Postgres      string `json:"postgres"`
	Redis         string `json:"redis"`
	BootstrapMode bool   `json:"bootstrap_mode"`
}

// NewBootstrapHandler creates a lightweight HTTP handler for zero-DB Pre-Boot Bootstrap Mode.
// It serves the embedded/disk SPA and pre-boot setup/probe endpoints until /api/v1/setup/complete
// persists {DATA_DIR}/bootstrap.json and hot-swaps into the full live gateway.
func NewBootstrapHandler(opts BootstrapOptions) http.Handler {
	cfg := opts.Config
	if cfg == nil {
		cfg = &config.Config{
			DataDir:         "./data",
			StaticDir:       "./web/dist",
			PostMaxChars:    256,
			MaxMediaPerPost: 4,
		}
	}

	bg := &bootstrapGateway{
		cfg:        cfg,
		setupToken: strings.TrimSpace(opts.SetupToken),
		onComplete: opts.OnComplete,
	}

	r := chi.NewRouter()
	r.Use(newTrustedRealIPMiddleware(func() bool { return cfg.TrustProxy }))
	r.Use(middleware.RequestID)
	if cfg.AccessLog {
		r.Use(accessLogMiddleware)
	}
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					if rec == http.ErrAbortHandler {
						panic(rec)
					}
					writeJSON(w, http.StatusInternalServerError, model.NewAPIError(
						model.ErrCodeInternal,
						"Internal server error",
					))
				}
			}()
			next.ServeHTTP(w, r)
		})
	})
	r.Use(securityHeadersMiddleware)
	r.Use(gzipMiddleware)

	r.Route("/api/v1", func(api chi.Router) {
		api.Get("/health", bg.handleHealth)
		api.Head("/health", bg.handleHealth)
		api.Get("/config", bg.handleConfig)
		api.Get("/auth/me", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, userResponse{User: nil})
		})
		api.Get("/rules", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, rulesResponse{})
		})
		api.Get("/setup/status", bg.handleSetupStatus)
		api.Post("/setup/test-db", bg.handleSetupTestDB)
		api.Post("/setup/test-cache", bg.handleSetupTestCache)
		api.Post("/setup/complete", bg.handleSetupComplete)

		api.NotFound(func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, model.ErrNotFound("API endpoint not available during pre-boot setup"))
		})
	})

	r.HandleFunc("/api/*", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, model.ErrNotFound("API endpoint not available during pre-boot setup"))
	})

	staticDir := "./web/dist"
	if strings.TrimSpace(cfg.StaticDir) != "" {
		staticDir = cfg.StaticDir
	}
	spa := newSPAHandler(staticDir, cfg.BasePath)
	r.NotFound(spa.ServeHTTP)

	if cfg.BasePath != "" {
		return basePathHandler(cfg.BasePath, r)
	}
	return r
}

func (b *bootstrapGateway) validateToken(candidate string) bool {
	if b.setupToken == "" {
		return true
	}
	c := strings.TrimSpace(candidate)
	if c == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c), []byte(b.setupToken)) == 1
}

func (b *bootstrapGateway) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, http.StatusOK, bootstrapHealthResponse{
		Status:        "bootstrap",
		Postgres:      "unconfigured",
		Redis:         "unconfigured",
		BootstrapMode: true,
	})
}

func (b *bootstrapGateway) handleConfig(w http.ResponseWriter, _ *http.Request) {
	defaults := model.DefaultInstancePolicies()
	maxChars := b.cfg.PostMaxChars
	if maxChars <= 0 {
		maxChars = 256
	}
	maxMedia := b.cfg.MaxMediaPerPost
	if maxMedia <= 0 {
		maxMedia = 4
	}
	writeJSON(w, http.StatusOK, model.ServerConfig{
		Name:                  "Tersewire",
		MaxPostChars:          maxChars,
		MaxMediaPerPost:       maxMedia,
		BioLinksAllowed:       false,
		FeedOrder:             "reverse_chronological",
		SetupCompleted:        false,
		PublicURL:             b.cfg.PublicURL,
		PublicDomain:          b.cfg.PublicDomain,
		BasePath:              b.cfg.BasePath,
		RegistrationMode:      model.RegistrationOpen,
		DBMode:                "unconfigured",
		CacheMode:             "unconfigured",
		TrustProxy:            b.cfg.TrustProxy,
		AutoTLS:               b.cfg.AutoTLS,
		WelcomeHeadline:       defaults.WelcomeHeadline,
		WelcomeSubheadline:    defaults.WelcomeSubheadline,
		InstanceDescription:   defaults.InstanceDescription,
		DefaultTheme:          defaults.DefaultTheme,
		DefaultAccent:         defaults.DefaultAccent,
		AllowGuestBrowsing:    defaults.AllowGuestBrowsing,
		EnableGlobalLatestTab: defaults.EnableGlobalLatestTab,
		EnableViewCounters:    defaults.EnableViewCounters,
		MaxBioChars:           defaults.MaxBioChars,
		AllowPostLinks:        defaults.AllowPostLinks,
		ContactEmail:          defaults.ContactEmail,
		HasRules:              false,
		BootstrapMode:         true,
	})
}

func (b *bootstrapGateway) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	origin, host := detectOriginAndHost(r, isTrustedProxyRequest(r, b.cfg.TrustProxy))
	localPG := selfhost.LocalPostgresAvailable(b.cfg.DataDir)
	defaultDBMode := "external"
	if localPG {
		defaultDBMode = "embedded"
	}
	maxChars := b.cfg.PostMaxChars
	if maxChars <= 0 {
		maxChars = 256
	}

	writeJSON(w, http.StatusOK, model.SetupStatus{
		SetupCompleted:         false,
		SetupTokenRequired:     b.setupToken != "",
		DetectedOrigin:         origin,
		DetectedHost:           host,
		InstanceName:           "Tersewire",
		PublicURL:              b.cfg.PublicURL,
		PublicDomain:           b.cfg.PublicDomain,
		MaxPostChars:           maxChars,
		RegistrationMode:       model.RegistrationOpen,
		TrustProxy:             b.cfg.TrustProxy,
		AutoTLS:                b.cfg.AutoTLS,
		DBMode:                 defaultDBMode,
		CacheMode:              "embedded",
		LocalPostgresAvailable: localPG,
		BootstrapMode:          true,
	})
}

func (b *bootstrapGateway) authorizeProbe(r *http.Request, bodyToken string) error {
	b.mu.Lock()
	done := b.completed
	b.mu.Unlock()
	if done {
		return model.ErrSetupCompleted()
	}

	tok := strings.TrimSpace(bodyToken)
	if tok == "" {
		tok = strings.TrimSpace(r.Header.Get("X-Setup-Token"))
	}
	if !b.validateToken(tok) {
		return model.ErrInvalidSetupToken()
	}
	return nil
}

func (b *bootstrapGateway) handleSetupTestDB(w http.ResponseWriter, r *http.Request) {
	var req model.DBTestRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if err := b.authorizeProbe(r, req.SetupToken); err != nil {
		writeError(w, err)
		return
	}

	version, latencyMs, err := selfhost.TestPostgresConnection(r.Context(), req.DatabaseURL)
	if err != nil {
		writeJSON(w, http.StatusOK, model.DBTestResponse{
			OK:        false,
			LatencyMs: latencyMs,
			Error:     err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, model.DBTestResponse{
		OK:        true,
		Version:   version,
		LatencyMs: latencyMs,
	})
}

func (b *bootstrapGateway) handleSetupTestCache(w http.ResponseWriter, r *http.Request) {
	var req model.CacheTestRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if err := b.authorizeProbe(r, req.SetupToken); err != nil {
		writeError(w, err)
		return
	}

	latencyMs, err := selfhost.TestRedisConnection(r.Context(), req.RedisURL)
	if err != nil {
		writeJSON(w, http.StatusOK, model.CacheTestResponse{
			OK:        false,
			LatencyMs: latencyMs,
			Error:     err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, model.CacheTestResponse{
		OK:        true,
		LatencyMs: latencyMs,
	})
}

func (b *bootstrapGateway) handleSetupComplete(w http.ResponseWriter, r *http.Request) {
	var req setupCompletePayload
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.completed {
		writeError(w, model.ErrSetupCompleted())
		return
	}
	if !b.validateToken(req.SetupToken) {
		writeError(w, model.ErrInvalidSetupToken())
		return
	}
	if b.onComplete == nil {
		writeError(w, model.NewAppError(http.StatusInternalServerError, model.ErrCodeInternal, "Bootstrap completion handler is not configured"))
		return
	}

	bootCfg, err := resolveBootstrapStorage(b.cfg.DataDir, req.SetupCompleteRequest)
	if err != nil {
		writeError(w, err)
		return
	}

	// Probe external backends upfront so bad DSNs fail cleanly with 422 before booting app.New.
	if bootCfg.DBMode == "external" {
		if _, _, probeErr := selfhost.TestPostgresConnection(r.Context(), bootCfg.DatabaseURL); probeErr != nil {
			writeError(w, model.ErrValidation("Failed to connect to PostgreSQL: "+probeErr.Error()))
			return
		}
	}
	if bootCfg.CacheMode == "external" {
		if _, probeErr := selfhost.TestRedisConnection(r.Context(), bootCfg.RedisURL); probeErr != nil {
			writeError(w, model.ErrValidation("Failed to connect to Redis: "+probeErr.Error()))
			return
		}
	}

	wantSeed := req.SeedDemo || req.SeedDemoData
	result, err := b.onComplete(r.Context(), bootCfg, req.SetupCompleteRequest, wantSeed)
	if err != nil {
		writeError(w, err)
		return
	}

	b.completed = true
	trustProxy := b.cfg.TrustProxy || req.TrustProxy
	setSessionCookie(w, r, b.cfg, nil, isTrustedProxyRequest(r, trustProxy), result.Token)
	writeJSON(w, http.StatusCreated, setupCompleteResponse{
		User:   result.User,
		Token:  result.Token,
		Config: result.Config,
		Seeded: result.Seeded,
	})
}

func resolveBootstrapStorage(dataDir string, req model.SetupCompleteRequest) (model.BootstrapConfig, error) {
	dbMode := strings.ToLower(strings.TrimSpace(req.DBMode))
	dbURL := strings.TrimSpace(req.DatabaseURL)
	if dbMode == "" {
		if dbURL != "" {
			dbMode = "external"
		} else {
			dbMode = "embedded"
		}
	}
	switch dbMode {
	case "embedded", "embedded_postgres":
		dbMode = "embedded"
		dbURL = ""
		if !selfhost.LocalPostgresAvailable(dataDir) {
			return model.BootstrapConfig{}, model.ErrValidation("Local PostgreSQL binaries are not installed on this host; choose external PostgreSQL and enter a DATABASE_URL")
		}
	case "external", "external_postgres":
		dbMode = "external"
		if dbURL == "" {
			return model.BootstrapConfig{}, model.ErrValidation("database_url is required when db_mode is 'external'")
		}
	default:
		return model.BootstrapConfig{}, model.ErrValidation("db_mode must be 'embedded' or 'external'")
	}

	cacheMode := strings.ToLower(strings.TrimSpace(req.CacheMode))
	redisURL := strings.TrimSpace(req.RedisURL)
	if cacheMode == "" {
		if redisURL != "" {
			cacheMode = "external"
		} else {
			cacheMode = "embedded"
		}
	}
	switch cacheMode {
	case "embedded", "embedded_redis":
		cacheMode = "embedded"
		redisURL = ""
	case "external", "external_redis":
		cacheMode = "external"
		if redisURL == "" {
			return model.BootstrapConfig{}, model.ErrValidation("redis_url is required when cache_mode is 'external'")
		}
	default:
		return model.BootstrapConfig{}, model.ErrValidation("cache_mode must be 'embedded' or 'external'")
	}

	return model.BootstrapConfig{
		DBMode:      dbMode,
		DatabaseURL: dbURL,
		CacheMode:   cacheMode,
		RedisURL:    redisURL,
	}, nil
}
