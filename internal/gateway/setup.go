package gateway

import (
	"log"
	"net"
	"net/http"
	"strings"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/seed"
	"github.com/theesfeld/tersewire/internal/selfhost"
)

type setupCompletePayload struct {
	model.SetupCompleteRequest
	SeedDemoData bool `json:"seed_demo_data"`
}

type setupCompleteResponse struct {
	User   *model.User        `json:"user"`
	Token  string             `json:"token"`
	Config model.ServerConfig `json:"config"`
	Seeded *seed.Summary      `json:"seeded,omitempty"`
}

func (g *gateway) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	origin, host := detectOriginAndHost(r, g.isTrustedProxyRequest(r))

	if g.svc.Instance == nil {
		sc := g.serverConfig()
		dataDir := ""
		if g.svc.Config != nil {
			dataDir = g.svc.Config.DataDir
		}
		writeJSON(w, http.StatusOK, model.SetupStatus{
			SetupCompleted:         true,
			SetupTokenRequired:     false,
			DetectedOrigin:         origin,
			DetectedHost:           host,
			InstanceName:           sc.Name,
			PublicURL:              sc.PublicURL,
			PublicDomain:           sc.PublicDomain,
			MaxPostChars:           sc.MaxPostChars,
			RegistrationMode:       sc.RegistrationMode,
			TrustProxy:             sc.TrustProxy,
			AutoTLS:                sc.AutoTLS,
			DBMode:                 sc.DBMode,
			CacheMode:              sc.CacheMode,
			LocalPostgresAvailable: selfhost.LocalPostgresAvailable(dataDir),
			BootstrapMode:          false,
		})
		return
	}

	writeJSON(w, http.StatusOK, g.svc.Instance.SetupStatus(origin, host))
}

func (g *gateway) authorizeSetupProbe(r *http.Request, bodyToken string) error {
	if g.svc.Instance == nil {
		if viewer := viewerFromContext(r.Context()); viewer != nil && viewer.IsSuperadmin() {
			return nil
		}
		return model.ErrSetupCompleted()
	}
	if g.svc.Instance.IsSetupCompleted() {
		if viewer := viewerFromContext(r.Context()); viewer != nil && viewer.IsSuperadmin() {
			return nil
		}
		return model.ErrSetupCompleted()
	}

	tok := strings.TrimSpace(bodyToken)
	if tok == "" {
		tok = strings.TrimSpace(r.Header.Get("X-Setup-Token"))
	}
	if g.svc.Instance.SetupToken() != "" && !g.svc.Instance.ValidateSetupToken(tok) {
		return model.ErrInvalidSetupToken()
	}
	return nil
}

func (g *gateway) handleSetupTestDB(w http.ResponseWriter, r *http.Request) {
	var req model.DBTestRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if err := g.authorizeSetupProbe(r, req.SetupToken); err != nil {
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

func (g *gateway) handleSetupTestCache(w http.ResponseWriter, r *http.Request) {
	var req model.CacheTestRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if err := g.authorizeSetupProbe(r, req.SetupToken); err != nil {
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

func (g *gateway) handleSetupComplete(w http.ResponseWriter, r *http.Request) {
	if g.svc.Instance == nil || g.svc.Gizmoduck == nil {
		writeError(w, model.ErrSetupCompleted())
		return
	}

	var req setupCompletePayload
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	g.setupMu.Lock()
	defer g.setupMu.Unlock()

	if g.svc.Instance.IsSetupCompleted() {
		writeError(w, model.ErrSetupCompleted())
		return
	}

	if !g.svc.Instance.ValidateSetupToken(req.SetupToken) {
		writeError(w, model.ErrInvalidSetupToken())
		return
	}

	patch := BuildSetupSettingsPatch(req.SetupCompleteRequest)

	// Validate and stage instance settings before registering the superadmin
	// so invalid settings (e.g. out-of-range char limit or malformed domain)
	// return 422 without leaving a partially-created user behind.
	if _, err := g.svc.Instance.SaveSettings(r.Context(), patch); err != nil {
		writeError(w, err)
		return
	}

	adminUser, token, err := g.svc.Gizmoduck.Register(
		r.Context(),
		req.Handle,
		req.Email,
		req.Password,
		req.DisplayName,
	)
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Gizmoduck.SetUserRole(r.Context(), adminUser.ID, model.RoleSuperadmin); err != nil {
		writeError(w, err)
		return
	}
	adminUser.Role = model.RoleSuperadmin

	if _, err := g.svc.Instance.CompleteSetup(r.Context(), patch); err != nil {
		writeError(w, err)
		return
	}

	var seeded *seed.Summary
	wantSeed := req.SeedDemo || req.SeedDemoData
	if wantSeed && g.svc.SeedFunc != nil {
		summary, seedErr := g.svc.SeedFunc(r.Context())
		if seedErr != nil {
			log.Printf("setup: demo seed warning: %v", seedErr)
		} else {
			seeded = summary
		}
	}

	setSessionCookie(w, r, g.svc.Config, g.livePolicies(), g.isTrustedProxyRequest(r), token)
	writeJSON(w, http.StatusCreated, setupCompleteResponse{
		User:   adminUser,
		Token:  token,
		Config: g.serverConfig(),
		Seeded: seeded,
	})
}

// BuildSetupSettingsPatch converts a SetupCompleteRequest into a validated AdminSettingsPatch.
func BuildSetupSettingsPatch(req model.SetupCompleteRequest) model.AdminSettingsPatch {
	patch := model.AdminSettingsPatch{
		TrustProxy: &req.TrustProxy,
		AutoTLS:    &req.AutoTLS,
	}
	if strings.TrimSpace(req.InstanceName) != "" {
		v := req.InstanceName
		patch.InstanceName = &v
	}
	if strings.TrimSpace(req.PublicURL) != "" {
		v := req.PublicURL
		patch.PublicURL = &v
	}
	if strings.TrimSpace(req.PublicDomain) != "" {
		v := req.PublicDomain
		patch.PublicDomain = &v
	}
	if req.MaxPostChars != 0 {
		v := req.MaxPostChars
		patch.MaxPostChars = &v
	}
	if strings.TrimSpace(req.RegistrationMode) != "" {
		v := req.RegistrationMode
		patch.RegistrationMode = &v
	}
	return patch
}

func detectOriginAndHost(r *http.Request, trustProxy bool) (origin, bareHost string) {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if trustProxy {
		if xfProto := firstHeaderToken(r.Header.Get("X-Forwarded-Proto")); xfProto != "" {
			if strings.EqualFold(xfProto, "https") {
				scheme = "https"
			} else if strings.EqualFold(xfProto, "http") {
				scheme = "http"
			}
		}
	}

	hostHeader := strings.TrimSpace(r.Host)
	if trustProxy {
		if xfHost := firstHeaderToken(r.Header.Get("X-Forwarded-Host")); xfHost != "" {
			hostHeader = xfHost
		}
	}

	if hostHeader != "" {
		origin = scheme + "://" + hostHeader
		if h, _, err := net.SplitHostPort(hostHeader); err == nil && h != "" {
			bareHost = h
		} else {
			bareHost = hostHeader
		}
		bareHost = strings.Trim(bareHost, "[]")
	}

	return origin, bareHost
}

func firstHeaderToken(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, ','); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}
