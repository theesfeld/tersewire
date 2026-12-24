package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

const (
	// SessionCookieName is the canonical session cookie name from API_CONTRACT.md.
	SessionCookieName = "tersewire_session"
	// AltSessionCookieName is accepted as a fallback cookie name on incoming requests.
	AltSessionCookieName = "tw_session"

	defaultPageLimit = 20
	maxPageLimit     = 50
	maxJSONBodyBytes = 1 << 20 // 1 MiB
)

type ctxKey uint8

const (
	ctxKeyViewer ctxKey = iota + 1
	ctxKeyToken
	ctxKeyTrustedProxyPeer
)

func withAuthContext(ctx context.Context, user *model.User, rawToken string) context.Context {
	ctx = context.WithValue(ctx, ctxKeyViewer, user)
	ctx = context.WithValue(ctx, ctxKeyToken, rawToken)
	return ctx
}

func withTrustedProxyPeer(ctx context.Context, trusted bool) context.Context {
	return context.WithValue(ctx, ctxKeyTrustedProxyPeer, trusted)
}

func trustedProxyPeerFromContext(ctx context.Context) (trusted bool, ok bool) {
	v, ok := ctx.Value(ctxKeyTrustedProxyPeer).(bool)
	return v, ok
}

func viewerFromContext(ctx context.Context) *model.User {
	u, _ := ctx.Value(ctxKeyViewer).(*model.User)
	return u
}

func viewerIDFromContext(ctx context.Context) *int64 {
	u := viewerFromContext(ctx)
	if u == nil {
		return nil
	}
	id := u.ID
	return &id
}

func rawTokenFromContext(ctx context.Context) string {
	t, _ := ctx.Value(ctxKeyToken).(string)
	return t
}

func requireViewer(w http.ResponseWriter, r *http.Request) (*model.User, bool) {
	u := viewerFromContext(r.Context())
	if u == nil {
		writeError(w, model.ErrUnauthorized("Authentication required"))
		return nil, false
	}
	return u, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}

	var appErr *model.AppError
	if errors.As(err, &appErr) {
		status := appErr.Status
		if status < 400 || status > 599 {
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, appErr.ToAPIError())
		return
	}

	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		writeJSON(w, http.StatusRequestEntityTooLarge, model.NewAPIError(
			model.ErrCodeValidationError,
			"Request body exceeds maximum allowed size",
		))
		return
	}

	writeJSON(w, http.StatusInternalServerError, model.NewAPIError(
		model.ErrCodeInternal,
		"Internal server error",
	))
}

func requireJSONContentType(r *http.Request) error {
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct == "" {
		return model.NewAppError(http.StatusUnsupportedMediaType, model.ErrCodeValidationError, "Content-Type must be application/json")
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		return model.NewAppError(http.StatusUnsupportedMediaType, model.ErrCodeValidationError, "Content-Type must be application/json")
	}
	return nil
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if err := requireJSONContentType(r); err != nil {
		return err
	}
	if r.Body == nil {
		return model.ErrValidation("Request body is required")
	}
	limited := http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(limited)
	if err := dec.Decode(dst); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return maxBytesErr
		}
		if errors.Is(err, io.EOF) {
			return model.ErrValidation("Request body is empty")
		}
		return model.ErrValidation("Malformed JSON request body")
	}
	// Reject trailing garbage after the first JSON value.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return model.ErrValidation("Unexpected trailing data in JSON request body")
	}
	return nil
}

func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct != "" {
		if err := requireJSONContentType(r); err != nil {
			return err
		}
	}
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	limited := http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	raw, err := io.ReadAll(limited)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return maxBytesErr
		}
		return model.ErrValidation("Malformed JSON request body")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if ct == "" {
		return requireJSONContentType(r)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(dst); err != nil {
		return model.ErrValidation("Malformed JSON request body")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return model.ErrValidation("Unexpected trailing data in JSON request body")
	}
	return nil
}

func parseCursorAndLimit(r *http.Request, defaultLim int) (cursor int64, limit int, err error) {
	if defaultLim <= 0 {
		defaultLim = defaultPageLimit
	}
	limit = defaultLim

	q := r.URL.Query()
	if rawCursor := strings.TrimSpace(q.Get("cursor")); rawCursor != "" {
		c, parseErr := snowflake.ParseID(rawCursor)
		if parseErr != nil {
			return 0, 0, model.ErrValidation("Invalid cursor parameter")
		}
		cursor = c
	}

	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, parseErr := strconv.Atoi(rawLimit)
		if parseErr != nil || n <= 0 {
			return 0, 0, model.ErrValidation("Invalid limit parameter")
		}
		if n > maxPageLimit {
			n = maxPageLimit
		}
		limit = n
	}

	return cursor, limit, nil
}

func parseSnowflakeParam(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(chi.URLParam(r, name))
	id, err := snowflake.ParseID(raw)
	if err != nil {
		return 0, model.ErrValidation("Invalid " + name + " identifier")
	}
	return id, nil
}

func extractAuthToken(r *http.Request) string {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		if tok := strings.TrimSpace(authz[7:]); tok != "" {
			return tok
		}
	}
	if c, err := r.Cookie(SessionCookieName); err == nil {
		if v := strings.TrimSpace(c.Value); v != "" {
			return v
		}
	}
	if c, err := r.Cookie(AltSessionCookieName); err == nil {
		if v := strings.TrimSpace(c.Value); v != "" {
			return v
		}
	}
	return ""
}

func sessionMaxAge(cfg *config.Config, policies *model.InstancePolicies) int {
	if policies != nil && policies.SessionTTLHours > 0 {
		return policies.SessionTTLHours * 3600
	}
	ttl := 720 * time.Hour
	if cfg != nil && cfg.SessionTTL > 0 {
		ttl = cfg.SessionTTL
	}
	return int(ttl.Seconds())
}

func isHTTPSRequest(r *http.Request, trustProxy bool) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if trustProxy {
		xfProto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
		if idx := strings.IndexByte(xfProto, ','); idx >= 0 {
			xfProto = strings.TrimSpace(xfProto[:idx])
		}
		if strings.EqualFold(xfProto, "https") {
			return true
		}
	}
	return false
}

func cookieSecure(r *http.Request, cfg *config.Config, policies *model.InstancePolicies, trustProxy bool) bool {
	if cookieSameSite(policies) == http.SameSiteNoneMode {
		return true
	}
	if cfg != nil && cfg.CookieSecure {
		return true
	}
	if policies != nil && policies.ForceHTTPSCookies {
		return true
	}
	return isHTTPSRequest(r, trustProxy)
}

func cookieSameSite(policies *model.InstancePolicies) http.SameSite {
	if policies != nil {
		switch strings.ToLower(strings.TrimSpace(policies.CookieSameSite)) {
		case "strict":
			return http.SameSiteStrictMode
		case "none":
			return http.SameSiteNoneMode
		}
	}
	return http.SameSiteLaxMode
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, cfg *config.Config, policies *model.InstancePolicies, trustProxy bool, token string) {
	maxAge := sessionMaxAge(cfg, policies)
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		Expires:  time.Now().UTC().Add(time.Duration(maxAge) * time.Second),
		HttpOnly: true,
		Secure:   cookieSecure(r, cfg, policies, trustProxy),
		SameSite: cookieSameSite(policies),
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request, cfg *config.Config, policies *model.InstancePolicies, trustProxy bool) {
	sec := cookieSecure(r, cfg, policies, trustProxy)
	sameSite := cookieSameSite(policies)
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		Secure:   sec,
		SameSite: sameSite,
	})
	if _, err := r.Cookie(AltSessionCookieName); err == nil {
		http.SetCookie(w, &http.Cookie{
			Name:     AltSessionCookieName,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			Expires:  time.Unix(0, 0).UTC(),
			HttpOnly: true,
			Secure:   sec,
			SameSite: sameSite,
		})
	}
}

func clientIP(r *http.Request) string {
	addr := strings.TrimSpace(r.RemoteAddr)
	if addr == "" {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(addr)
	if err == nil && host != "" {
		return host
	}
	return addr
}
