package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/selfhost"
	"github.com/theesfeld/tersewire/internal/storage"
)

func TestExtractTrustedClientIPAndAntiSpoofing(t *testing.T) {
	tests := []struct {
		name       string
		remoteAddr string
		trustProxy bool
		headers    map[string][]string
		want       string
	}{
		{
			name:       "trustProxy false ignores X-Forwarded-For and X-Real-IP",
			remoteAddr: "127.0.0.1:54321",
			trustProxy: false,
			headers: map[string][]string{
				"X-Forwarded-For": {"203.0.113.5"},
				"X-Real-IP":       {"198.51.100.9"},
			},
			want: "127.0.0.1",
		},
		{
			name:       "public direct peer cannot spoof via X-Forwarded-For even when trustProxy true",
			remoteAddr: "203.0.113.5:54321",
			trustProxy: true,
			headers: map[string][]string{
				"X-Forwarded-For": {"127.0.0.1"},
				"X-Real-IP":       {"127.0.0.1"},
				"True-Client-IP":  {"127.0.0.1"},
			},
			want: "203.0.113.5",
		},
		{
			name:       "True-Client-IP is NEVER trusted from loopback proxy",
			remoteAddr: "127.0.0.1:443",
			trustProxy: true,
			headers: map[string][]string{
				"True-Client-IP": {"198.51.100.9"},
			},
			want: "127.0.0.1",
		},
		{
			name:       "True-Client-IP cannot override X-Forwarded-For to spoof loopback",
			remoteAddr: "127.0.0.1:443",
			trustProxy: true,
			headers: map[string][]string{
				"True-Client-IP":  {"127.0.0.1"},
				"X-Forwarded-For": {"203.0.113.5"},
			},
			want: "203.0.113.5",
		},
		{
			name:       "forged leftmost X-Forwarded-For loopback cannot bypass rightmost public IP",
			remoteAddr: "127.0.0.1:443",
			trustProxy: true,
			headers: map[string][]string{
				"X-Forwarded-For": {"127.0.0.1, 203.0.113.5"},
			},
			want: "203.0.113.5",
		},
		{
			name:       "multi-hop proxy walks right-to-left skipping private proxies",
			remoteAddr: "10.0.0.5:443",
			trustProxy: true,
			headers: map[string][]string{
				"X-Forwarded-For": {"127.0.0.1, 198.51.100.7, 203.0.113.5, 10.0.0.2"},
			},
			want: "203.0.113.5",
		},
		{
			name:       "all-private X-Forwarded-For falls back to leftmost valid IP",
			remoteAddr: "10.0.0.5:443",
			trustProxy: true,
			headers: map[string][]string{
				"X-Forwarded-For": {"192.168.1.50, 10.0.0.2"},
			},
			want: "192.168.1.50",
		},
		{
			name:       "absent X-Forwarded-For falls back to valid X-Real-IP",
			remoteAddr: "127.0.0.1:443",
			trustProxy: true,
			headers: map[string][]string{
				"X-Real-IP": {"198.51.100.42"},
			},
			want: "198.51.100.42",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
			req.RemoteAddr = tc.remoteAddr
			for k, vals := range tc.headers {
				for _, v := range vals {
					req.Header.Add(k, v)
				}
			}
			got := extractTrustedClientIP(req, tc.trustProxy)
			if got != tc.want {
				t.Fatalf("extractTrustedClientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSpoofedHeadersCannotBypassIPBlock(t *testing.T) {
	env := setupV2TestEnv(t)

	// Block 203.0.113.77 via live IP policy.
	env.patchPolicies(map[string]any{
		"blocked_ips": []string{"203.0.113.77"},
	})

	// Attacker tries to spoof loopback with True-Client-IP + forged leftmost X-Forwarded-For.
	resp, _ := env.doReq(http.MethodGet, "/api/v1/timelines/latest", "", nil, map[string]string{
		"True-Client-IP":  "127.0.0.1",
		"X-Forwarded-For": "127.0.0.1, 203.0.113.77",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when attacker sends forged leftmost XFF + True-Client-IP, got %d", resp.StatusCode)
	}
}

func TestGuestBrowsingPolicyEnforcedServerSide(t *testing.T) {
	env := setupV2TestEnv(t)

	// Disable guest browsing.
	env.patchPolicies(map[string]any{
		"allow_guest_browsing": false,
	})

	// Non-exempt API/GraphQL/RSS/SSE/media routes MUST return 401 for unauthenticated guests.
	blockedGuestCases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/timelines/latest", nil},
		{http.MethodGet, "/api/v1/users/v2admin", nil},
		{http.MethodGet, "/api/v1/search?q=hello", nil},
		{http.MethodGet, "/api/v1/stream", nil},
		{http.MethodPost, "/graphql", map[string]any{"query": "{ serverConfig { name } }"}},
		{http.MethodGet, "/rss/users/v2admin.xml", nil},
		{http.MethodGet, "/v2admin.rss", nil},
		{http.MethodGet, "/media/12345.png", nil},
	}
	for _, tc := range blockedGuestCases {
		resp, raw := env.doReq(tc.method, tc.path, "", tc.body, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 for guest %s %s when allow_guest_browsing=false, got %d: %s", tc.method, tc.path, resp.StatusCode, string(raw))
		}
	}

	// Exempt routes + SPA root MUST remain accessible so guests can load / and sign in.
	exemptGuestPaths := []string{
		"/api/v1/health",
		"/api/v1/config",
		"/api/v1/rules",
		"/api/v1/auth/me",
		"/api/v1/setup/status",
		"/",
	}
	for _, p := range exemptGuestPaths {
		resp, raw := env.doReq(http.MethodGet, p, "", nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for exempt guest path %s, got %d: %s", p, resp.StatusCode, string(raw))
		}
	}

	// Authenticated users continue to browse normally.
	resp, raw := env.doReq(http.MethodGet, "/api/v1/timelines/latest", env.adminToken, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for authenticated user when allow_guest_browsing=false, got %d: %s", resp.StatusCode, string(raw))
	}
}

func TestLiveCookieAndCORSPolicies(t *testing.T) {
	env := setupV2TestEnv(t)
	_, _ = env.registerUser("cookieusr", "cookie@example.com", "Password123!", "Cookie User", nil)

	// Configure strict cookie policy, forced HTTPS cookies, custom session TTL, and allowed CORS origin.
	env.patchPolicies(map[string]any{
		"cookie_same_site":     "strict",
		"force_https_cookies":  true,
		"session_ttl_hours":    12,
		"allowed_cors_origins": []string{"https://app.example.com"},
	})

	// Login and verify live session cookie attributes.
	resp, raw := env.doReq(http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"identifier": "cookieusr",
		"password":   "Password123!",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: %d %s", resp.StatusCode, string(raw))
	}

	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil {
		t.Fatal("expected tersewire_session cookie on login response")
	}
	if !sessionCookie.Secure {
		t.Fatal("expected Secure=true when force_https_cookies=true")
	}
	if sessionCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected SameSite=Strict, got %v", sessionCookie.SameSite)
	}
	if sessionCookie.MaxAge != 12*3600 {
		t.Fatalf("expected MaxAge=%d, got %d", 12*3600, sessionCookie.MaxAge)
	}

	// Logout clears cookie with matching Secure + SameSite policy.
	var loginOut authResponse
	_ = json.Unmarshal(raw, &loginOut)
	logoutResp, _ := env.doReq(http.MethodPost, "/api/v1/auth/logout", loginOut.Token, nil, nil)
	if logoutResp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout failed: %d", logoutResp.StatusCode)
	}
	var clearedCookie *http.Cookie
	for _, c := range logoutResp.Cookies() {
		if c.Name == SessionCookieName {
			clearedCookie = c
			break
		}
	}
	if clearedCookie == nil || !clearedCookie.Secure || clearedCookie.SameSite != http.SameSiteStrictMode || clearedCookie.MaxAge >= 0 {
		t.Fatalf("expected cleared cookie with Secure=true SameSite=Strict MaxAge<0, got %+v", clearedCookie)
	}

	// CORS preflight for allowed origin returns 204 with credentials + Vary: Origin.
	preflightResp, _ := env.doReq(http.MethodOptions, "/api/v1/timelines/latest", "", nil, map[string]string{
		"Origin": "https://app.example.com",
	})
	if preflightResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 for allowed CORS preflight, got %d", preflightResp.StatusCode)
	}
	if got := preflightResp.Header.Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("expected ACAO https://app.example.com, got %q", got)
	}
	if got := preflightResp.Header.Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("expected ACAC true, got %q", got)
	}
	if !strings.Contains(strings.Join(preflightResp.Header.Values("Vary"), ","), "Origin") {
		t.Fatalf("expected Vary: Origin header, got %v", preflightResp.Header.Values("Vary"))
	}

	// Disallowed origin receives NO Access-Control-Allow-Origin header.
	disallowedResp, _ := env.doReq(http.MethodGet, "/api/v1/config", "", nil, map[string]string{
		"Origin": "https://evil.example.net",
	})
	if disallowedResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on GET /config, got %d", disallowedResp.StatusCode)
	}
	if got := disallowedResp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO for disallowed origin, got %q", got)
	}
}

func TestGeoBlockAntiLockoutAndIPBlockLoopbackHealthcheck(t *testing.T) {
	env := setupV2TestEnv(t)

	// Load synthetic MMDB mapping 198.51.100.42 -> DE and block DE on all routes.
	mmdbBytes := buildSyntheticMMDB(t, "Tersewire-Lockout-Test", []gwMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "DE"},
	})
	mmdbPath := filepath.Join(env.dataDir, "geoip-lockout-test.mmdb")
	if err := os.WriteFile(mmdbPath, mmdbBytes, 0o644); err != nil {
		t.Fatalf("write mmdb: %v", err)
	}
	if err := env.svc.GeoIP.LoadFile(mmdbPath); err != nil {
		t.Fatalf("load mmdb: %v", err)
	}

	env.patchPolicies(map[string]any{
		"geo_block_enabled":   true,
		"geo_block_mode":      "blocklist",
		"geo_block_scope":     "all",
		"geo_block_countries": []string{"DE"},
	})

	deHeaders := map[string]string{"X-Forwarded-For": "198.51.100.42"}

	// Guest from DE is blocked on normal endpoints.
	resp, raw := env.doReq(http.MethodGet, "/api/v1/timelines/latest", "", nil, deHeaders)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), string(model.ErrCodeGeoBlocked)) {
		t.Fatalf("expected 403 GEO_BLOCKED for DE guest, got %d %s", resp.StatusCode, string(raw))
	}

	// Auth recovery & admin/setup SPA routes are NEVER geo-blocked so remote superadmins can log in.
	for _, exemptPath := range []string{"/api/v1/auth/me", "/admin", "/setup", "/brand/logo.svg"} {
		rExempt, bodyExempt := env.doReq(http.MethodGet, exemptPath, "", nil, deHeaders)
		if rExempt.StatusCode == http.StatusForbidden && strings.Contains(string(bodyExempt), string(model.ErrCodeGeoBlocked)) {
			t.Fatalf("expected %s to be exempt from geo-blocking, got 403 GEO_BLOCKED", exemptPath)
		}
	}
	loginResp, loginBody := env.doReq(http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"identifier": "v2admin",
		"password":   "wrong-password",
	}, deHeaders)
	if loginResp.StatusCode == http.StatusForbidden && strings.Contains(string(loginBody), string(model.ErrCodeGeoBlocked)) {
		t.Fatalf("expected POST /api/v1/auth/login to be exempt from geo-blocking, got 403 GEO_BLOCKED")
	}

	// Authenticated superadmin is exempt on ALL routes (not just /api/v1/admin/*).
	saResp, saBody := env.doReq(http.MethodGet, "/api/v1/timelines/latest", env.adminToken, nil, deHeaders)
	if saResp.StatusCode != http.StatusOK {
		t.Fatalf("expected authenticated superadmin exempt from geo-block on all routes, got %d %s", saResp.StatusCode, string(saBody))
	}

	// Reset GeoIP block and test ipBlockMiddleware allowed_ips exemption for /api/v1/health + loopback.
	env.patchPolicies(map[string]any{
		"geo_block_enabled": false,
		"allowed_ips":       []string{"203.0.113.50"},
	})

	// Non-allowed public IP is blocked on normal routes.
	rDenied, _ := env.doReq(http.MethodGet, "/api/v1/timelines/latest", "", nil, map[string]string{
		"X-Forwarded-For": "203.0.113.99",
	})
	if rDenied.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-allowed IP, got %d", rDenied.StatusCode)
	}

	// /api/v1/health is ALWAYS exempt even from non-allowed IP.
	rHealthPub, _ := env.doReq(http.MethodGet, "/api/v1/health", "", nil, map[string]string{
		"X-Forwarded-For": "203.0.113.99",
	})
	if rHealthPub.StatusCode != http.StatusOK {
		t.Fatalf("expected /api/v1/health exempt from allowed_ips, got %d", rHealthPub.StatusCode)
	}

	// Loopback (127.0.0.1, no XFF) is ALWAYS exempt so Docker HEALTHCHECK and local probes never break.
	rHealthLocal, _ := env.doReq(http.MethodGet, "/api/v1/health", "", nil, nil)
	if rHealthLocal.StatusCode != http.StatusOK {
		t.Fatalf("expected loopback /api/v1/health to return 200 under allowed_ips, got %d", rHealthLocal.StatusCode)
	}
	rCfgLocal, _ := env.doReq(http.MethodGet, "/api/v1/config", "", nil, nil)
	if rCfgLocal.StatusCode != http.StatusOK {
		t.Fatalf("expected loopback /api/v1/config to return 200 under allowed_ips, got %d", rCfgLocal.StatusCode)
	}
}

func TestDedicatedLoginAnd2FARateLimiter(t *testing.T) {
	env := setupV2TestEnv(t)

	// Tighten live LoginAttemptsPer15m to 3 attempts per 15 minutes per IP.
	env.patchPolicies(map[string]any{
		"login_attempts_per_15m": 3,
	})

	loginHeaders := map[string]string{"X-Forwarded-For": "198.51.100.88"}
	for i := 1; i <= 3; i++ {
		resp, _ := env.doReq(http.MethodPost, "/api/v1/auth/login", "", map[string]any{
			"identifier": "nobody",
			"password":   "wrongpass123",
		}, loginHeaders)
		if resp.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("login attempt %d should not be rate limited yet", i)
		}
	}
	resp, raw := env.doReq(http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"identifier": "nobody",
		"password":   "wrongpass123",
	}, loginHeaders)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(raw), string(model.ErrCodeRateLimited)) {
		t.Fatalf("expected 429 RATE_LIMITED on 4th login attempt, got %d %s", resp.StatusCode, string(raw))
	}

	// Separate IP hits /api/v1/auth/2fa/verify and is independently rate-limited after 3 attempts.
	tfaHeaders := map[string]string{"X-Forwarded-For": "198.51.100.89"}
	for i := 1; i <= 3; i++ {
		r2, _ := env.doReq(http.MethodPost, "/api/v1/auth/2fa/verify", "", map[string]any{
			"challenge_token": "bogus",
			"code":            "000000",
		}, tfaHeaders)
		if r2.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("2fa verify attempt %d should not be rate limited yet", i)
		}
	}
	r2Blocked, raw2 := env.doReq(http.MethodPost, "/api/v1/auth/2fa/verify", "", map[string]any{
		"challenge_token": "bogus",
		"code":            "000000",
	}, tfaHeaders)
	if r2Blocked.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(raw2), string(model.ErrCodeRateLimited)) {
		t.Fatalf("expected 429 RATE_LIMITED on 4th 2fa verify attempt, got %d %s", r2Blocked.StatusCode, string(raw2))
	}
}

func TestGraphQLParityAndNotificationsMutedWords(t *testing.T) {
	env := setupV2TestEnv(t)

	privUser, privTok := env.registerUser("privgql", "privgql@example.com", "Password123!", "Private GQL", nil)
	viewerUser, viewerTok := env.registerUser("viewergql", "viewergql@example.com", "Password123!", "Viewer GQL", nil)
	posterUser, posterTok := env.registerUser("postergql", "postergql@example.com", "Password123!", "Poster GQL", nil)
	_ = privUser
	_ = posterUser

	// 1. Mark privgql as protected.
	resp, raw := env.doReq(http.MethodPatch, "/api/v1/users/me/settings", privTok, map[string]any{
		"is_protected": true,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("protect privgql: %d %s", resp.StatusCode, string(raw))
	}

	// 2. GraphQL toggleFollow against protected account creates follow request instead of immediate follow.
	resp, raw = env.doReq(http.MethodPost, "/graphql", viewerTok, map[string]any{
		"query": `mutation { toggleFollow(handle: "privgql") { following requested } }`,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("graphql toggleFollow: %d %s", resp.StatusCode, string(raw))
	}
	var tfResp struct {
		Data struct {
			ToggleFollow struct {
				Following bool `json:"following"`
				Requested bool `json:"requested"`
			} `json:"toggleFollow"`
		} `json:"data"`
		Errors []graphqlError `json:"errors"`
	}
	if err := json.Unmarshal(raw, &tfResp); err != nil {
		t.Fatalf("unmarshal toggleFollow: %v", err)
	}
	if len(tfResp.Errors) > 0 || tfResp.Data.ToggleFollow.Following || !tfResp.Data.ToggleFollow.Requested {
		t.Fatalf("expected following=false requested=true for protected user via GraphQL, got %s", string(raw))
	}

	// privgql received FOLLOW_REQUEST notification.
	nResp, nRaw := env.doReq(http.MethodGet, "/api/v1/notifications", privTok, nil, nil)
	if nResp.StatusCode != http.StatusOK || !strings.Contains(string(nRaw), string(model.NotificationFollowRequest)) {
		t.Fatalf("expected FOLLOW_REQUEST notification for privgql, got %d %s", nResp.StatusCode, string(nRaw))
	}

	// 2b. Toggling follow again on protected account cancels the pending follow request.
	resp, raw = env.doReq(http.MethodPost, "/graphql", viewerTok, map[string]any{
		"query": `mutation { toggleFollow(handle: "privgql") { following requested } }`,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("graphql toggleFollow cancel: %d %s", resp.StatusCode, string(raw))
	}
	var tfCancel struct {
		Data struct {
			ToggleFollow struct {
				Following bool `json:"following"`
				Requested bool `json:"requested"`
			} `json:"toggleFollow"`
		} `json:"data"`
		Errors []graphqlError `json:"errors"`
	}
	if err := json.Unmarshal(raw, &tfCancel); err != nil {
		t.Fatalf("unmarshal toggleFollow cancel: %v", err)
	}
	if len(tfCancel.Errors) > 0 || tfCancel.Data.ToggleFollow.Following || tfCancel.Data.ToggleFollow.Requested {
		t.Fatalf("expected following=false requested=false when canceling pending follow request via GraphQL, got %s", string(raw))
	}
	// Confirm follow request was actually removed from privgql's pending list.
	frResp, frRaw := env.doReq(http.MethodGet, "/api/v1/follow-requests", privTok, nil, nil)
	if frResp.StatusCode != http.StatusOK || strings.Contains(string(frRaw), viewerUser.Handle) {
		t.Fatalf("expected viewer follow request to be canceled, got %d %s", frResp.StatusCode, string(frRaw))
	}

	// 3. Disable global latest tab -> GraphQL latestTimeline returns 403 FORBIDDEN error.
	env.patchPolicies(map[string]any{
		"enable_global_latest_tab": false,
	})
	resp, raw = env.doReq(http.MethodPost, "/graphql", viewerTok, map[string]any{
		"query": `{ latestTimeline(limit: 10) { items { id body } } }`,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("graphql latestTimeline disabled status: %d %s", resp.StatusCode, string(raw))
	}
	var ltDisabled struct {
		Errors []graphqlError `json:"errors"`
	}
	_ = json.Unmarshal(raw, &ltDisabled)
	if len(ltDisabled.Errors) == 0 || ltDisabled.Errors[0].Extensions["code"] != string(model.ErrCodeForbidden) {
		t.Fatalf("expected GraphQL FORBIDDEN error when enable_global_latest_tab=false, got %s", string(raw))
	}

	// Re-enable global latest tab.
	env.patchPolicies(map[string]any{
		"enable_global_latest_tab": true,
	})

	// 4. Muted words filtering on GraphQL homeTimeline, latestTimeline, and REST notifications.
	// Viewer follows posterUser and mutes "spoiler" across timelines + notifications.
	resp, _ = env.doReq(http.MethodPost, "/api/v1/users/postergql/follow", viewerTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("follow postergql: %d", resp.StatusCode)
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/me/muted-words", viewerTok, map[string]any{
		"phrase":     "spoiler",
		"match_mode": "contains",
		"scope":      "both",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("add muted word: %d %s", resp.StatusCode, string(raw))
	}

	// Poster publishes a muted mention and a clean mention.
	_, _ = env.doReq(http.MethodPost, "/api/v1/posts", posterTok, map[string]any{
		"body": "Hey @" + viewerUser.Handle + " huge spoiler ending!",
	}, nil)
	_, _ = env.doReq(http.MethodPost, "/api/v1/posts", posterTok, map[string]any{
		"body": "Hey @" + viewerUser.Handle + " clean update!",
	}, nil)

	// Wait briefly for async timeline fanout.
	time.Sleep(150 * time.Millisecond)

	// GraphQL latestTimeline & homeTimeline exclude the muted post.
	for _, field := range []string{"latestTimeline", "homeTimeline"} {
		resp, raw = env.doReq(http.MethodPost, "/graphql", viewerTok, map[string]any{
			"query": `{ ` + field + `(limit: 20) { items { id body } } }`,
		}, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("graphql %s: %d %s", field, resp.StatusCode, string(raw))
		}
		if strings.Contains(string(raw), "huge spoiler ending") {
			t.Fatalf("expected GraphQL %s to filter muted word 'spoiler', got %s", field, string(raw))
		}
		if !strings.Contains(string(raw), "clean update") {
			t.Fatalf("expected GraphQL %s to keep non-muted post, got %s", field, string(raw))
		}
	}

	// REST GET /api/v1/notifications excludes the notification attached to the muted post.
	nResp, nRaw = env.doReq(http.MethodGet, "/api/v1/notifications", viewerTok, nil, nil)
	if nResp.StatusCode != http.StatusOK {
		t.Fatalf("list notifications: %d %s", nResp.StatusCode, string(nRaw))
	}
	if strings.Contains(string(nRaw), "huge spoiler ending") {
		t.Fatalf("expected GET /api/v1/notifications to filter muted word notification, got %s", string(nRaw))
	}
	if !strings.Contains(string(nRaw), "clean update") {
		t.Fatalf("expected GET /api/v1/notifications to preserve clean mention notification, got %s", string(nRaw))
	}
}

func TestBookmarkFolderIDAnnotation(t *testing.T) {
	env := setupV2TestEnv(t)
	_, tok := env.registerUser("bmuser", "bmuser@example.com", "Password123!", "Bookmark User", nil)

	// Create two posts.
	r1, b1 := env.doReq(http.MethodPost, "/api/v1/posts", tok, map[string]any{"body": "Filed bookmark post"}, nil)
	if r1.StatusCode != http.StatusCreated {
		t.Fatalf("create post 1: %d %s", r1.StatusCode, string(b1))
	}
	var p1 postResponse
	_ = json.Unmarshal(b1, &p1)

	r2, b2 := env.doReq(http.MethodPost, "/api/v1/posts", tok, map[string]any{"body": "Unfiled bookmark post"}, nil)
	if r2.StatusCode != http.StatusCreated {
		t.Fatalf("create post 2: %d %s", r2.StatusCode, string(b2))
	}
	var p2 postResponse
	_ = json.Unmarshal(b2, &p2)

	// Create a bookmark folder.
	rf, bf := env.doReq(http.MethodPost, "/api/v1/bookmark-folders", tok, map[string]any{"name": "Reading List"}, nil)
	if rf.StatusCode != http.StatusCreated {
		t.Fatalf("create folder: %d %s", rf.StatusCode, string(bf))
	}
	var fResp bookmarkFolderResponse
	_ = json.Unmarshal(bf, &fResp)

	// Bookmark both posts and assign only post 1 to the folder.
	p1IDStr := strconv.FormatInt(p1.Post.ID, 10)
	p2IDStr := strconv.FormatInt(p2.Post.ID, 10)
	folderIDStr := strconv.FormatInt(fResp.Folder.ID, 10)

	_, _ = env.doReq(http.MethodPost, "/api/v1/posts/"+p1IDStr+"/bookmark", tok, nil, nil)
	_, _ = env.doReq(http.MethodPost, "/api/v1/posts/"+p2IDStr+"/bookmark", tok, nil, nil)
	ra, ba := env.doReq(http.MethodPatch, "/api/v1/bookmarks/"+p1IDStr, tok, map[string]any{"folder_id": folderIDStr}, nil)
	if ra.StatusCode != http.StatusNoContent {
		t.Fatalf("assign bookmark folder: %d %s", ra.StatusCode, string(ba))
	}

	// List all bookmarks and verify BookmarkFolderID annotation.
	rl, bl := env.doReq(http.MethodGet, "/api/v1/bookmarks", tok, nil, nil)
	if rl.StatusCode != http.StatusOK {
		t.Fatalf("list bookmarks: %d %s", rl.StatusCode, string(bl))
	}
	var page model.CursorPage[model.Post]
	if err := json.Unmarshal(bl, &page); err != nil {
		t.Fatalf("unmarshal bookmarks: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("expected 2 bookmarks, got %d", len(page.Items))
	}

	foundFiled := false
	foundUnfiled := false
	for _, item := range page.Items {
		if item.ID == p1.Post.ID {
			if item.BookmarkFolderID == nil || *item.BookmarkFolderID != fResp.Folder.ID {
				t.Fatalf("expected post 1 BookmarkFolderID=%d, got %v", fResp.Folder.ID, item.BookmarkFolderID)
			}
			foundFiled = true
		}
		if item.ID == p2.Post.ID {
			if item.BookmarkFolderID != nil {
				t.Fatalf("expected post 2 BookmarkFolderID=nil, got %d", *item.BookmarkFolderID)
			}
			foundUnfiled = true
		}
	}
	if !foundFiled || !foundUnfiled {
		t.Fatalf("missing expected bookmarks in response: filed=%v unfiled=%v", foundFiled, foundUnfiled)
	}
}

func TestSharedGlobalSSEHubMultiplexing(t *testing.T) {
	ctx := context.Background()
	mr, err := selfhost.StartRedis(ctx)
	if err != nil {
		t.Fatalf("StartRedis: %v", err)
	}
	defer func() { _ = mr.Close() }()

	rdb, err := storage.NewRedisClient(ctx, mr.URL())
	if err != nil {
		t.Fatalf("NewRedisClient: %v", err)
	}
	defer func() { _ = rdb.Close() }()

	g := &gateway{
		svc:    Services{Redis: rdb},
		sseHub: newGlobalSSEHub(rdb),
	}

	srv := httptest.NewServer(http.HandlerFunc(g.handleStream))
	defer srv.Close()

	// Connect two concurrent guest SSE clients.
	c1Ctx, c1Cancel := context.WithCancel(ctx)
	defer c1Cancel()
	req1, _ := http.NewRequestWithContext(c1Ctx, http.MethodGet, srv.URL+"/api/v1/stream", nil)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("connect guest SSE 1: %v", err)
	}
	defer resp1.Body.Close()

	c2Ctx, c2Cancel := context.WithCancel(ctx)
	defer c2Cancel()
	req2, _ := http.NewRequestWithContext(c2Ctx, http.MethodGet, srv.URL+"/api/v1/stream", nil)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("connect guest SSE 2: %v", err)
	}
	defer resp2.Body.Close()

	r1 := bufio.NewReader(resp1.Body)
	r2 := bufio.NewReader(resp2.Body)

	// Read initial ": connected" comment from both streams.
	line1, err := r1.ReadString('\n')
	if err != nil || !strings.Contains(line1, ": connected") {
		t.Fatalf("client 1 expected : connected, got %q err=%v", line1, err)
	}
	line2, err := r2.ReadString('\n')
	if err != nil || !strings.Contains(line2, ": connected") {
		t.Fatalf("client 2 expected : connected, got %q err=%v", line2, err)
	}

	// Verify BOTH guest tabs share a SINGLE Redis sse:global subscription loop!
	if starts := g.sseHub.subStarts.Load(); starts != 1 {
		t.Fatalf("expected 1 shared sse:global Redis subscription for 2 guest tabs, got %d", starts)
	}

	// Broadcast one global event and assert BOTH tabs receive it.
	payload := `{"type":"new_post","post_id":"987654321","author_id":"123456"}`
	if err := rdb.Publish(ctx, sseGlobalChannel, payload).Err(); err != nil {
		t.Fatalf("publish global SSE event: %v", err)
	}

	readEventData := func(br *bufio.Reader) string {
		for {
			l, rErr := br.ReadString('\n')
			if rErr != nil {
				return ""
			}
			if strings.HasPrefix(l, "data: ") {
				return strings.TrimSpace(strings.TrimPrefix(l, "data: "))
			}
		}
	}

	got1 := make(chan string, 1)
	got2 := make(chan string, 1)
	go func() { got1 <- readEventData(r1) }()
	go func() { got2 <- readEventData(r2) }()

	for i, ch := range []chan string{got1, got2} {
		select {
		case d := <-ch:
			if d != payload {
				t.Fatalf("client %d got %q, want %q", i+1, d, payload)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("client %d timed out waiting for broadcasted SSE frame", i+1)
		}
	}

	// Disconnect both clients and confirm hub shuts down cleanly with 0 active clients.
	c1Cancel()
	c2Cancel()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		g.sseHub.mu.Lock()
		running := g.sseHub.current != nil
		count := len(g.sseHub.clients)
		g.sseHub.mu.Unlock()
		if !running && count == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected globalSSEHub to stop cleanly once all SSE clients disconnected")
}

func TestSPABasePathMetaAndAssetRewriting(t *testing.T) {
	spaDir := t.TempDir()
	rawHTML := `<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8" />
    <meta property="og:image" content="/brand/og-card.png" />
    <link rel="icon" href="/brand/logo-mark.svg" />
    <link rel="stylesheet" href="/assets/app.css" />
    <script type="module" src="/assets/app.js"></script>
  </head>
  <body><div id="root"></div></body>
</html>`
	if err := os.WriteFile(filepath.Join(spaDir, "index.html"), []byte(rawHTML), 0o644); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	// 1. With BASE_PATH=/wire
	hSub := New(Services{
		Config: &config.Config{
			StaticDir: spaDir,
			BasePath:  "/wire",
		},
	})
	rec := httptest.NewRecorder()
	hSub.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wire/explore", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /wire/explore, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<meta name="tersewire-base-path" content="/wire" />`,
		`href="/wire/assets/app.css"`,
		`src="/wire/assets/app.js"`,
		`href="/wire/brand/logo-mark.svg"`,
		`content="/wire/brand/og-card.png"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected transformed index.html to contain %q, got:\n%s", want, body)
		}
	}

	// 2. With empty BASE_PATH
	hRoot := New(Services{
		Config: &config.Config{
			StaticDir: spaDir,
			BasePath:  "",
		},
	})
	recRoot := httptest.NewRecorder()
	hRoot.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if recRoot.Code != http.StatusOK {
		t.Fatalf("expected 200 for /, got %d", recRoot.Code)
	}
	rootBody := recRoot.Body.String()
	if !strings.Contains(rootBody, `<meta name="tersewire-base-path" content="" />`) {
		t.Fatalf("expected empty base-path meta tag, got:\n%s", rootBody)
	}
	if !strings.Contains(rootBody, `href="/assets/app.css"`) || !strings.Contains(rootBody, `href="/brand/logo-mark.svg"`) {
		t.Fatalf("expected root asset/brand URLs preserved when BasePath is empty, got:\n%s", rootBody)
	}
}
