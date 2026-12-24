package gateway

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/theesfeld/tersewire/internal/model"
)

type healthResponse struct {
	Status   string `json:"status"`
	Postgres string `json:"postgres"`
	Redis    string `json:"redis"`
}

type registerRequest struct {
	Handle      string `json:"handle"`
	Email       string `json:"email"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
	InviteCode  string `json:"invite_code"`
}

type loginRequest struct {
	Identifier string `json:"identifier"`
	Password   string `json:"password"`
}

type authResponse struct {
	User  *model.User `json:"user"`
	Token string      `json:"token"`
}

type userResponse struct {
	User *model.User `json:"user"`
}

func (g *gateway) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	resp := healthResponse{
		Status:   "ok",
		Postgres: "ok",
		Redis:    "ok",
	}
	httpStatus := http.StatusOK

	if g.svc.DB == nil {
		resp.Postgres = "error"
		resp.Status = "degraded"
		httpStatus = http.StatusServiceUnavailable
	} else if err := g.svc.DB.Ping(ctx); err != nil {
		resp.Postgres = "error"
		resp.Status = "degraded"
		httpStatus = http.StatusServiceUnavailable
	}

	if g.svc.Redis == nil {
		resp.Redis = "error"
		resp.Status = "degraded"
		httpStatus = http.StatusServiceUnavailable
	} else if err := g.svc.Redis.Ping(ctx).Err(); err != nil {
		resp.Redis = "error"
		resp.Status = "degraded"
		httpStatus = http.StatusServiceUnavailable
	}

	writeJSON(w, httpStatus, resp)
}

func (g *gateway) handleConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, g.serverConfig())
}

func (g *gateway) serverConfig() model.ServerConfig {
	basePath := ""
	maxMedia := 4
	if g.svc.Config != nil {
		basePath = g.svc.Config.BasePath
		if g.svc.Config.MaxMediaPerPost > 0 {
			maxMedia = g.svc.Config.MaxMediaPerPost
		}
	}

	if g.svc.Instance != nil {
		return g.svc.Instance.ServerConfig(basePath)
	}

	defaults := model.DefaultInstancePolicies()
	maxChars := 256
	var (
		publicURL    string
		publicDomain string
		trustProxy   bool
		autoTLS      bool
	)
	if g.svc.Config != nil {
		if g.svc.Config.PostMaxChars > 0 {
			maxChars = g.svc.Config.PostMaxChars
		}
		publicURL = g.svc.Config.PublicURL
		publicDomain = g.svc.Config.PublicDomain
		trustProxy = g.svc.Config.TrustProxy
		autoTLS = g.svc.Config.AutoTLS
	}
	return model.ServerConfig{
		Name:                  "Tersewire",
		MaxPostChars:          maxChars,
		MaxMediaPerPost:       maxMedia,
		BioLinksAllowed:       false,
		FeedOrder:             "reverse_chronological",
		SetupCompleted:        true,
		PublicURL:             publicURL,
		PublicDomain:          publicDomain,
		BasePath:              basePath,
		RegistrationMode:      model.RegistrationOpen,
		TrustProxy:            trustProxy,
		AutoTLS:               autoTLS,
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
		BootstrapMode:         false,
	}
}

func (g *gateway) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	var consumedInvite string
	if g.svc.Instance != nil {
		if !g.svc.Instance.IsSetupCompleted() {
			writeError(w, model.NewAppError(
				http.StatusConflict,
				model.ErrCodeConflict,
				"Instance setup has not been completed yet; visit /setup first",
			))
			return
		}

		mode := g.svc.Instance.Settings().RegistrationMode
		switch mode {
		case model.RegistrationClosed:
			writeError(w, model.ErrRegistrationClosed(""))
			return
		case model.RegistrationInviteOnly:
			if err := g.svc.Instance.ValidateAndConsumeInvite(r.Context(), req.InviteCode); err != nil {
				writeError(w, err)
				return
			}
			consumedInvite = strings.ToUpper(strings.TrimSpace(req.InviteCode))
		}
	}

	user, token, err := g.svc.Gizmoduck.Register(r.Context(), req.Handle, req.Email, req.Password, req.DisplayName)
	if err != nil {
		// Refund invite use count if registration failed validation or conflicted.
		if consumedInvite != "" && g.svc.DB != nil {
			_, _ = g.svc.DB.Exec(
				r.Context(),
				`UPDATE invite_codes SET use_count = GREATEST(use_count - 1, 0) WHERE code = $1`,
				consumedInvite,
			)
		}
		writeError(w, err)
		return
	}

	// Best-effort onboarding auto-follows configured by superadmin.
	if g.svc.Instance != nil && g.svc.Flock != nil {
		for _, h := range g.svc.Instance.Policies().DefaultFollowHandles {
			target, lookupErr := g.svc.Gizmoduck.GetByHandle(r.Context(), h)
			if lookupErr != nil || target == nil || target.ID == user.ID {
				continue
			}
			if created, fErr := g.svc.Flock.Follow(r.Context(), user.ID, target.ID); fErr == nil && created && g.svc.Timeline != nil {
				_ = g.svc.Timeline.OnFollow(r.Context(), user.ID, target.ID)
			}
		}
	}

	setSessionCookie(w, r, g.svc.Config, g.isTrustProxy(), token)
	writeJSON(w, http.StatusCreated, authResponse{
		User:  user,
		Token: token,
	})
}

func (g *gateway) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	user, token, err := g.svc.Gizmoduck.Login(r.Context(), req.Identifier, req.Password)
	if err != nil {
		writeError(w, err)
		return
	}

	setSessionCookie(w, r, g.svc.Config, g.isTrustProxy(), token)
	writeJSON(w, http.StatusOK, authResponse{
		User:  user,
		Token: token,
	})
}

func (g *gateway) handleLogout(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireViewer(w, r); !ok {
		return
	}

	if token := rawTokenFromContext(r.Context()); token != "" {
		if err := g.svc.Gizmoduck.Logout(r.Context(), token); err != nil {
			writeError(w, err)
			return
		}
	}

	clearSessionCookie(w, r, g.svc.Config, g.isTrustProxy())
	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleMe(w http.ResponseWriter, r *http.Request) {
	// Return 200 OK {"user": null} for unauthenticated visitors to avoid noisy
	// 401 console errors on guest page loads.
	writeJSON(w, http.StatusOK, userResponse{User: viewerFromContext(r.Context())})
}
