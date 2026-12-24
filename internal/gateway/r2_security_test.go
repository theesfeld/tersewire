package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
)

func TestHealthEndpointSupportsHEADLiveAndBootstrap(t *testing.T) {
	env := setupV2TestEnv(t)

	// 1. Live gateway HEAD /api/v1/health -> 200 OK with empty body.
	headResp, headBody := env.doReq(http.MethodHead, "/api/v1/health", "", nil, nil)
	if headResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for live HEAD /api/v1/health, got %d (%s)", headResp.StatusCode, string(headBody))
	}
	if len(headBody) != 0 {
		t.Fatalf("expected empty body for live HEAD /api/v1/health, got %q", string(headBody))
	}

	// Verify live GET /api/v1/health still returns healthy JSON.
	getResp, getBody := env.doReq(http.MethodGet, "/api/v1/health", "", nil, nil)
	if getResp.StatusCode != http.StatusOK || !strings.Contains(string(getBody), `"status":"ok"`) {
		t.Fatalf("expected 200 status ok for live GET /api/v1/health, got %d %s", getResp.StatusCode, string(getBody))
	}

	// 2. Bootstrap gateway HEAD /api/v1/health -> 200 OK with empty body.
	bootHandler := NewBootstrapHandler(BootstrapOptions{
		Config: &config.Config{
			DataDir:   t.TempDir(),
			StaticDir: t.TempDir(),
		},
	})
	bootHeadRec := httptest.NewRecorder()
	bootHandler.ServeHTTP(bootHeadRec, httptest.NewRequest(http.MethodHead, "http://127.0.0.1:8080/api/v1/health", nil))
	if bootHeadRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for bootstrap HEAD /api/v1/health, got %d (%s)", bootHeadRec.Code, bootHeadRec.Body.String())
	}
	if bootHeadRec.Body.Len() != 0 {
		t.Fatalf("expected empty body for bootstrap HEAD /api/v1/health, got %q", bootHeadRec.Body.String())
	}

	bootGetRec := httptest.NewRecorder()
	bootHandler.ServeHTTP(bootGetRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/health", nil))
	if bootGetRec.Code != http.StatusOK || !strings.Contains(bootGetRec.Body.String(), `"bootstrap_mode":true`) {
		t.Fatalf("expected 200 bootstrap_mode=true for bootstrap GET /api/v1/health, got %d %s", bootGetRec.Code, bootGetRec.Body.String())
	}
}

func TestCookieAuthCSRFAndStrictJSONContentType(t *testing.T) {
	env := setupV2TestEnv(t)
	handler := env.server.Config.Handler

	_, aliceTok := env.registerUser("csrfalice", "csrfalice@example.com", "Password123!", "CSRF Alice", nil)

	sendWithCookie := func(method, path, contentType, body string, extraHeaders map[string]string) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, env.server.URL+path, reader)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: aliceTok})
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do request: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp, raw
	}

	// 1. Cookie-authenticated POST with Content-Type: text/plain -> 415 Unsupported Media Type.
	resp, raw := sendWithCookie(http.MethodPost, "/api/v1/posts", "text/plain", `{"body":"csrf form post"}`, map[string]string{
		"Origin": env.server.URL,
	})
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for Content-Type: text/plain, got %d: %s", resp.StatusCode, string(raw))
	}

	// 2. Cookie-authenticated POST with missing Content-Type on required JSON endpoint -> 415.
	resp, raw = sendWithCookie(http.MethodPost, "/api/v1/posts", "", `{"body":"missing ct"}`, map[string]string{
		"Origin": env.server.URL,
	})
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for missing Content-Type on POST /api/v1/posts, got %d: %s", resp.StatusCode, string(raw))
	}

	// 3. decodeOptionalJSON endpoint: text/plain rejected (415), non-empty body with no Content-Type rejected (415),
	//    empty body with no Content-Type allowed (204).
	resp, raw = sendWithCookie(http.MethodPost, "/api/v1/notifications/read", "text/plain", `{}`, map[string]string{
		"Origin": env.server.URL,
	})
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain on decodeOptionalJSON, got %d: %s", resp.StatusCode, string(raw))
	}
	resp, raw = sendWithCookie(http.MethodPost, "/api/v1/notifications/read", "", `{"up_to_id":"1"}`, map[string]string{
		"Origin": env.server.URL,
	})
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for non-empty body without Content-Type on decodeOptionalJSON, got %d: %s", resp.StatusCode, string(raw))
	}
	resp, raw = sendWithCookie(http.MethodPost, "/api/v1/notifications/read", "", "", map[string]string{
		"Origin": env.server.URL,
	})
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200/204 for empty body without Content-Type on decodeOptionalJSON, got %d: %s", resp.StatusCode, string(raw))
	}

	// 4. Cross-site Origin on cookie-authenticated unsafe request -> 403 FORBIDDEN.
	resp, raw = sendWithCookie(http.MethodPost, "/api/v1/posts", "application/json", `{"body":"evil origin"}`, map[string]string{
		"Origin": "https://evil.example",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Origin, got %d: %s", resp.StatusCode, string(raw))
	}

	// 5. Origin: null on cookie-authenticated unsafe request -> 403 FORBIDDEN.
	resp, raw = sendWithCookie(http.MethodPost, "/api/v1/posts", "application/json", `{"body":"null origin"}`, map[string]string{
		"Origin": "null",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for Origin: null, got %d: %s", resp.StatusCode, string(raw))
	}

	// 6. Sec-Fetch-Site: cross-site without Origin header -> 403 FORBIDDEN.
	resp, raw = sendWithCookie(http.MethodPost, "/api/v1/posts", "application/json", `{"body":"cross site fetch"}`, map[string]string{
		"Sec-Fetch-Site": "cross-site",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Site: cross-site, got %d: %s", resp.StatusCode, string(raw))
	}

	// 7. Same-origin cookie-authenticated POST with application/json; charset=utf-8 -> 201 Created.
	resp, raw = sendWithCookie(http.MethodPost, "/api/v1/posts", "application/json; charset=utf-8", `{"body":"same origin ok"}`, map[string]string{
		"Origin":         env.server.URL,
		"Sec-Fetch-Site": "same-origin",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for same-origin cookie POST, got %d: %s", resp.StatusCode, string(raw))
	}

	// 8. Allowed CORS origin with Sec-Fetch-Site: cross-site -> allowed (201 Created).
	env.patchPolicies(map[string]any{
		"allowed_cors_origins": []string{"https://trusted-client.example"},
	})
	resp, raw = sendWithCookie(http.MethodPost, "/api/v1/posts", "application/json", `{"body":"allowed cors origin"}`, map[string]string{
		"Origin":         "https://trusted-client.example",
		"Sec-Fetch-Site": "cross-site",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for allowed CORS origin, got %d: %s", resp.StatusCode, string(raw))
	}

	// 9. Bearer-authenticated request skips cookie CSRF check even with cross-site headers.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/posts", aliceTok, map[string]any{"body": "bearer ok"}, map[string]string{
		"Origin":         "https://evil.example",
		"Sec-Fetch-Site": "cross-site",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for Bearer-authenticated POST with cross-site headers, got %d: %s", resp.StatusCode, string(raw))
	}

	// 9b. Valid Bearer token takes precedence over a stale/expired session cookie.
	bearerWithStaleCookieReq := httptest.NewRequest(http.MethodPost, "http://internal.local/api/v1/posts", bytes.NewBufferString(`{"body":"bearer over stale cookie"}`))
	bearerWithStaleCookieReq.Header.Set("Content-Type", "application/json")
	bearerWithStaleCookieReq.Header.Set("Authorization", "Bearer "+aliceTok)
	bearerWithStaleCookieReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "stale-invalid-session-token"})
	bearerWithStaleCookieRec := httptest.NewRecorder()
	handler.ServeHTTP(bearerWithStaleCookieRec, bearerWithStaleCookieReq)
	if bearerWithStaleCookieRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid Bearer token alongside stale session cookie, got %d: %s", bearerWithStaleCookieRec.Code, bearerWithStaleCookieRec.Body.String())
	}

	// 9c. Valid session cookie + bogus Authorization: Bearer + evil Origin must NOT authenticate via cookie.
	bogusBearerWithCookieReq := httptest.NewRequest(http.MethodPost, "http://internal.local/api/v1/posts", bytes.NewBufferString(`{"body":"bogus bearer bypass"}`))
	bogusBearerWithCookieReq.Header.Set("Content-Type", "application/json")
	bogusBearerWithCookieReq.Header.Set("Authorization", "Bearer bogus-token-x")
	bogusBearerWithCookieReq.Header.Set("Origin", "https://evil.example")
	bogusBearerWithCookieReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: aliceTok})
	bogusBearerWithCookieRec := httptest.NewRecorder()
	handler.ServeHTTP(bogusBearerWithCookieRec, bogusBearerWithCookieReq)
	if bogusBearerWithCookieRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bogus Bearer header alongside valid cookie, got %d: %s", bogusBearerWithCookieRec.Code, bogusBearerWithCookieRec.Body.String())
	}

	// 10. Trusted proxy effective origin matches X-Forwarded-Proto/Host only for trusted peers.
	proxyReq := httptest.NewRequest(http.MethodPost, "http://internal.local/api/v1/posts", bytes.NewBufferString(`{"body":"via trusted proxy"}`))
	proxyReq.RemoteAddr = "127.0.0.1:43210"
	proxyReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: aliceTok})
	proxyReq.Header.Set("Content-Type", "application/json")
	proxyReq.Header.Set("X-Forwarded-Proto", "https")
	proxyReq.Header.Set("X-Forwarded-Host", "wire.example.com")
	proxyReq.Header.Set("Origin", "https://wire.example.com")
	proxyRec := httptest.NewRecorder()
	handler.ServeHTTP(proxyRec, proxyReq)
	if proxyRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for trusted proxy matching effective origin, got %d: %s", proxyRec.Code, proxyRec.Body.String())
	}

	spoofProxyReq := httptest.NewRequest(http.MethodPost, "http://internal.local/api/v1/posts", bytes.NewBufferString(`{"body":"spoofed proxy"}`))
	spoofProxyReq.RemoteAddr = "203.0.113.55:43210"
	spoofProxyReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: aliceTok})
	spoofProxyReq.Header.Set("Content-Type", "application/json")
	spoofProxyReq.Header.Set("X-Forwarded-Proto", "https")
	spoofProxyReq.Header.Set("X-Forwarded-Host", "wire.example.com")
	spoofProxyReq.Header.Set("Origin", "https://wire.example.com")
	spoofProxyRec := httptest.NewRecorder()
	handler.ServeHTTP(spoofProxyRec, spoofProxyReq)
	if spoofProxyRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for untrusted public peer spoofing X-Forwarded-Proto/Host, got %d: %s", spoofProxyRec.Code, spoofProxyRec.Body.String())
	}
}

func TestSocialGraphPrivacyBlockAndSuspension(t *testing.T) {
	env := setupV2TestEnv(t)

	_, ownerTok := env.registerUser("graphowner", "graphowner@example.com", "Password123!", "Graph Owner", nil)
	_, followerTok := env.registerUser("graphfollower", "graphfollower@example.com", "Password123!", "Graph Follower", nil)
	_, outsiderTok := env.registerUser("graphoutsider", "graphoutsider@example.com", "Password123!", "Graph Outsider", nil)
	_, friendTok := env.registerUser("graphfriend", "graphfriend@example.com", "Password123!", "Graph Friend", nil)
	_, blockedTok := env.registerUser("graphblocked", "graphblocked@example.com", "Password123!", "Graph Blocked", nil)
	_, suspendedTok := env.registerUser("graphsuspended", "graphsuspended@example.com", "Password123!", "Graph Suspended", nil)

	// Set up follow edges before protecting graphowner.
	resp, raw := env.doReq(http.MethodPost, "/api/v1/users/graphowner/follow", followerTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("follower -> owner follow failed (%d): %s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/users/graphfriend/follow", ownerTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner -> friend follow failed (%d): %s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/users/graphfriend/follow", outsiderTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("outsider -> friend follow failed (%d): %s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/users/graphoutsider/follow", friendTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("friend -> outsider follow failed (%d): %s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/users/graphsuspended/follow", outsiderTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("outsider -> suspended follow failed (%d): %s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/users/graphoutsider/follow", suspendedTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("suspended -> outsider follow failed (%d): %s", resp.StatusCode, string(raw))
	}

	// 1. Protect graphowner.
	resp, raw = env.doReq(http.MethodPatch, "/api/v1/users/me/settings", ownerTok, map[string]any{
		"is_protected": true,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("protect owner failed (%d): %s", resp.StatusCode, string(raw))
	}

	fetchUserList := func(path, token string) (int, model.CursorPage[model.User]) {
		t.Helper()
		r, body := env.doReq(http.MethodGet, path, token, nil, nil)
		var page model.CursorPage[model.User]
		if r.StatusCode == http.StatusOK {
			if err := json.Unmarshal(body, &page); err != nil {
				t.Fatalf("unmarshal %s: %v (%s)", path, err, string(body))
			}
		}
		return r.StatusCode, page
	}

	// Guest and non-follower MUST get empty pages for protected account's followers & following.
	for _, ep := range []string{"/api/v1/users/graphowner/followers", "/api/v1/users/graphowner/following"} {
		if code, page := fetchUserList(ep, ""); code != http.StatusOK || len(page.Items) != 0 || page.HasMore {
			t.Fatalf("expected empty 200 page for guest on %s, got code=%d items=%d has_more=%v", ep, code, len(page.Items), page.HasMore)
		}
		if code, page := fetchUserList(ep, outsiderTok); code != http.StatusOK || len(page.Items) != 0 || page.HasMore {
			t.Fatalf("expected empty 200 page for non-follower on %s, got code=%d items=%d has_more=%v", ep, code, len(page.Items), page.HasMore)
		}
		// Approved follower and self MUST see the lists.
		if code, page := fetchUserList(ep, followerTok); code != http.StatusOK || len(page.Items) != 1 {
			t.Fatalf("expected 1 item for approved follower on %s, got code=%d items=%d", ep, code, len(page.Items))
		}
		if code, page := fetchUserList(ep, ownerTok); code != http.StatusOK || len(page.Items) != 1 {
			t.Fatalf("expected 1 item for owner self on %s, got code=%d items=%d", ep, code, len(page.Items))
		}
	}

	// 2. Block-either-way: graphfriend blocks graphblocked -> both directions return empty pages.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/users/graphblocked/block", friendTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("friend block blocked failed (%d): %s", resp.StatusCode, string(raw))
	}
	// Have blocked follow outsider so blocked has a non-empty following list before checking reverse block.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/users/graphoutsider/follow", blockedTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("blocked -> outsider follow failed (%d): %s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/users/graphblocked/follow", outsiderTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("outsider -> blocked follow failed (%d): %s", resp.StatusCode, string(raw))
	}

	// Blocked viewer looking at blocker's lists -> empty.
	for _, ep := range []string{"/api/v1/users/graphfriend/followers", "/api/v1/users/graphfriend/following"} {
		if code, page := fetchUserList(ep, blockedTok); code != http.StatusOK || len(page.Items) != 0 || page.HasMore {
			t.Fatalf("expected empty 200 page for blocked viewer on %s, got code=%d items=%d", ep, code, len(page.Items))
		}
		// Unblocked outsider still sees graphfriend's public lists.
		if code, page := fetchUserList(ep, outsiderTok); code != http.StatusOK || len(page.Items) == 0 {
			t.Fatalf("expected non-empty page for unblocked outsider on %s, got code=%d items=%d", ep, code, len(page.Items))
		}
	}
	// Blocker looking at blocked user's lists -> also empty (block-either-way).
	for _, ep := range []string{"/api/v1/users/graphblocked/followers", "/api/v1/users/graphblocked/following"} {
		if code, page := fetchUserList(ep, friendTok); code != http.StatusOK || len(page.Items) != 0 || page.HasMore {
			t.Fatalf("expected empty 200 page for blocker viewing blocked user on %s, got code=%d items=%d", ep, code, len(page.Items))
		}
	}

	// 3. Suspended user -> 404 NOT_FOUND on /followers and /following.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/admin/users/graphsuspended/suspend", env.adminToken, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("suspend graphsuspended failed (%d): %s", resp.StatusCode, string(raw))
	}
	for _, ep := range []string{"/api/v1/users/graphsuspended/followers", "/api/v1/users/graphsuspended/following"} {
		if code, _ := fetchUserList(ep, outsiderTok); code != http.StatusNotFound {
			t.Fatalf("expected 404 for suspended user on %s, got %d", ep, code)
		}
		if code, _ := fetchUserList(ep, ""); code != http.StatusNotFound {
			t.Fatalf("expected 404 for guest on suspended user %s, got %d", ep, code)
		}
	}
}

func TestRegisterEndpointRateLimited(t *testing.T) {
	env := setupV2TestEnv(t)

	// Tighten auth attempt limit to 3 per 15 minutes per IP.
	env.patchPolicies(map[string]any{
		"login_attempts_per_15m": 3,
	})

	floodHeaders := map[string]string{
		"X-Forwarded-For": "198.51.100.77",
	}
	for i := 1; i <= 3; i++ {
		resp, raw := env.doReq(http.MethodPost, "/api/v1/auth/register", "", map[string]any{
			"handle":       fmt.Sprintf("reglimit%d", i),
			"email":        fmt.Sprintf("reglimit%d@example.com", i),
			"password":     "Password123!",
			"display_name": fmt.Sprintf("Reg Limit %d", i),
		}, floodHeaders)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("expected attempt %d to succeed (201), got %d: %s", i, resp.StatusCode, string(raw))
		}
	}

	// 4th attempt from the same IP MUST be rate-limited (429 RATE_LIMITED).
	resp, raw := env.doReq(http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"handle":       "reglimit4",
		"email":        "reglimit4@example.com",
		"password":     "Password123!",
		"display_name": "Reg Limit 4",
	}, floodHeaders)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(raw), string(model.ErrCodeRateLimited)) {
		t.Fatalf("expected 429 RATE_LIMITED on 4th registration attempt, got %d: %s", resp.StatusCode, string(raw))
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429 registration response")
	}

	// A distinct client IP is still allowed to register.
	otherResp, otherRaw := env.doReq(http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"handle":       "reglimitother",
		"email":        "reglimitother@example.com",
		"password":     "Password123!",
		"display_name": "Reg Limit Other",
	}, map[string]string{
		"X-Forwarded-For": "198.51.100.78",
	})
	if otherResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected distinct IP registration to succeed (201), got %d: %s", otherResp.StatusCode, string(otherRaw))
	}
}

func TestCreateReportStripsTargetPostBodyForNonStaff(t *testing.T) {
	env := setupV2TestEnv(t)

	_, authorTok := env.registerUser("repauthor", "repauthor@example.com", "Password123!", "Report Author", nil)
	_, reporterTok := env.registerUser("repreporter", "repreporter@example.com", "Password123!", "Report Reporter", nil)

	const secretBody = "Sensitive reported post body 987654321"
	post := env.createPost(authorTok, map[string]any{
		"body": secretBody,
	})

	// Standard user submits report -> TargetPostBody MUST be omitted from 201 response.
	resp, raw := env.doReq(http.MethodPost, "/api/v1/reports", reporterTok, map[string]any{
		"target_post_id": strconv.FormatInt(post.ID, 10),
		"reason":         "spam",
		"details":        "Reporting this post",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Created for standard user report, got %d: %s", resp.StatusCode, string(raw))
	}
	if strings.Contains(string(raw), secretBody) || strings.Contains(string(raw), `"target_post_body"`) {
		t.Fatalf("expected target_post_body to be stripped for non-staff reporter, got: %s", string(raw))
	}

	var out reportResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode report response: %v", err)
	}
	if out.Report == nil || out.Report.TargetPostBody != "" {
		t.Fatalf("expected empty TargetPostBody for non-staff reporter, got %+v", out.Report)
	}
}
