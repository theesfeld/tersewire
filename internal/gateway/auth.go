package gateway

import (
	"context"
	"net/http"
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
	maxChars := 256
	maxMedia := 4
	if g.svc.Config != nil {
		if g.svc.Config.PostMaxChars > 0 {
			maxChars = g.svc.Config.PostMaxChars
		}
		if g.svc.Config.MaxMediaPerPost > 0 {
			maxMedia = g.svc.Config.MaxMediaPerPost
		}
	}
	return model.ServerConfig{
		Name:            "Tersewire",
		MaxPostChars:    maxChars,
		MaxMediaPerPost: maxMedia,
		BioLinksAllowed: false,
		FeedOrder:       "reverse_chronological",
	}
}

func (g *gateway) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	user, token, err := g.svc.Gizmoduck.Register(r.Context(), req.Handle, req.Email, req.Password, req.DisplayName)
	if err != nil {
		writeError(w, err)
		return
	}

	setSessionCookie(w, g.svc.Config, token)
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

	setSessionCookie(w, g.svc.Config, token)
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

	clearSessionCookie(w, r, g.svc.Config)
	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleMe(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, userResponse{User: viewer})
}
