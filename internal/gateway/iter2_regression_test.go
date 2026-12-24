package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/instance"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/selfhost"
	"github.com/theesfeld/tersewire/internal/storage"
)

func TestGlobalSSEHubPerRunStateNoCrossGenerationRace(t *testing.T) {
	ctx := context.Background()

	// 1. Unreachable Redis: hammer concurrent subscribe waves so failed runs tear down
	// and new runs start while earlier waiters are still reading run.readyErr.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral port: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	badRDB := redis.NewClient(&redis.Options{
		Addr:        closedAddr,
		DialTimeout: 100 * time.Millisecond,
		MaxRetries:  0,
	})
	defer func() { _ = badRDB.Close() }()

	failHub := newGlobalSSEHub(badRDB)
	for wave := 0; wave < 4; wave++ {
		var wg sync.WaitGroup
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				subCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				_, _, _, subErr := failHub.subscribe(subCtx)
				if subErr == nil {
					t.Errorf("expected error subscribing to unreachable Redis, got nil")
				}
			}()
		}
		wg.Wait()
	}

	failHub.mu.Lock()
	if failHub.current != nil || len(failHub.clients) != 0 {
		failHub.mu.Unlock()
		t.Fatalf("expected failHub to be idle with 0 clients after failed waves")
	}
	failHub.mu.Unlock()

	// 2. Live Redis: rapid concurrent subscribe/unsubscribe cycles across generations.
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

	liveHub := newGlobalSSEHub(rdb)
	for wave := 0; wave < 5; wave++ {
		var wg sync.WaitGroup
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ch, _, unsub, subErr := liveHub.subscribe(ctx)
				if subErr != nil {
					t.Errorf("live subscribe failed: %v", subErr)
					return
				}
				_ = ch
				time.Sleep(5 * time.Millisecond)
				unsub()
			}()
		}
		wg.Wait()
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		liveHub.mu.Lock()
		idle := liveHub.current == nil && len(liveHub.clients) == 0
		liveHub.mu.Unlock()
		if idle {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected liveHub to shut down cleanly after all clients unsubscribed")
}

func TestDirectPublicPeerCannotSpoofGeoOrHTTPSWhenTrustProxyEnabled(t *testing.T) {
	env := setupV2TestEnv(t)
	handler := env.server.Config.Handler

	_, _ = env.registerUser("peeruser", "peeruser@example.com", "Password123!", "Peer User", nil)

	// Load a synthetic MMDB mapping 198.51.100.0/24 -> DE (leaving 203.0.113.9 unmapped in MMDB
	// so allowlist mode enforces blocking unless a trusted proxy header resolves US).
	mmdbBytes := buildSyntheticMMDB(t, "Tersewire-PeerTrust-Test", []gwMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "DE"},
	})
	mmdbPath := filepath.Join(env.dataDir, "geoip-peer-trust-test.mmdb")
	if err := os.WriteFile(mmdbPath, mmdbBytes, 0o644); err != nil {
		t.Fatalf("write mmdb: %v", err)
	}
	if err := env.svc.GeoIP.LoadFile(mmdbPath); err != nil {
		t.Fatalf("load mmdb: %v", err)
	}

	// Enable TRUST_PROXY (already true in setupV2TestEnv), allowlist only US, and trust geo header.
	env.patchPolicies(map[string]any{
		"geo_block_enabled":        true,
		"geo_block_mode":           "allowlist",
		"geo_block_scope":          "all",
		"geo_block_countries":      []string{"US"},
		"geo_block_trust_header":   true,
		"show_account_country_tag": true,
		"force_https_cookies":      false,
		"cookie_same_site":         "lax",
	})

	// 1. Direct public peer (203.0.113.9:4321) spoofs X-Geo-Country: US -> MUST be blocked (403 GEO_BLOCKED).
	spoofGeoReq := httptest.NewRequest(http.MethodGet, "http://tersewire.local/api/v1/timelines/latest", nil)
	spoofGeoReq.RemoteAddr = "203.0.113.9:4321"
	spoofGeoReq.Header.Set("X-Geo-Country", "US")
	spoofGeoReq.Header.Set("X-Forwarded-Proto", "https")
	spoofGeoRec := httptest.NewRecorder()
	handler.ServeHTTP(spoofGeoRec, spoofGeoReq)
	if spoofGeoRec.Code != http.StatusForbidden || !strings.Contains(spoofGeoRec.Body.String(), string(model.ErrCodeGeoBlocked)) {
		t.Fatalf("expected direct public peer with spoofed X-Geo-Country: US to be geo-blocked (403 GEO_BLOCKED), got %d %s",
			spoofGeoRec.Code, spoofGeoRec.Body.String())
	}

	// 2. Direct public peer spoofs X-Forwarded-Proto: https and X-Geo-Country: US on login ->
	//    cookie Secure MUST remain false AND OriginCountry MUST remain empty!
	loginBody, _ := json.Marshal(map[string]string{
		"identifier": "peeruser",
		"password":   "Password123!",
	})
	spoofHTTPSReq := httptest.NewRequest(http.MethodPost, "http://tersewire.local/api/v1/auth/login", bytes.NewReader(loginBody))
	spoofHTTPSReq.RemoteAddr = "203.0.113.9:4321"
	spoofHTTPSReq.Header.Set("Content-Type", "application/json")
	spoofHTTPSReq.Header.Set("X-Forwarded-Proto", "https")
	spoofHTTPSReq.Header.Set("X-Geo-Country", "US")
	spoofHTTPSRec := httptest.NewRecorder()
	handler.ServeHTTP(spoofHTTPSRec, spoofHTTPSReq)
	if spoofHTTPSRec.Code != http.StatusOK {
		t.Fatalf("login from direct public peer failed: %d %s", spoofHTTPSRec.Code, spoofHTTPSRec.Body.String())
	}
	var spoofLoginOut authResponse
	if err := json.Unmarshal(spoofHTTPSRec.Body.Bytes(), &spoofLoginOut); err != nil {
		t.Fatalf("unmarshal login response: %v", err)
	}
	if spoofLoginOut.User == nil || spoofLoginOut.User.OriginCountry != "" {
		t.Fatalf("direct public peer spoofed X-Geo-Country on login: got OriginCountry=%q", spoofLoginOut.User.OriginCountry)
	}
	var directCookie *http.Cookie
	for _, c := range spoofHTTPSRec.Result().Cookies() {
		if c.Name == SessionCookieName {
			directCookie = c
			break
		}
	}
	if directCookie == nil {
		t.Fatal("expected session cookie on login response")
	}
	if directCookie.Secure {
		t.Fatal("direct public peer spoofed X-Forwarded-Proto: https and received Secure=true cookie")
	}

	// 3. Direct public peer spoofs X-Forwarded-Proto/Host on /api/v1/setup/status -> ignored!
	spoofSetupReq := httptest.NewRequest(http.MethodGet, "http://tersewire.local/api/v1/setup/status", nil)
	spoofSetupReq.Host = "tersewire.local"
	spoofSetupReq.RemoteAddr = "203.0.113.9:4321"
	spoofSetupReq.Header.Set("X-Forwarded-Proto", "https")
	spoofSetupReq.Header.Set("X-Forwarded-Host", "evil.example")
	spoofSetupRec := httptest.NewRecorder()
	handler.ServeHTTP(spoofSetupRec, spoofSetupReq)
	if spoofSetupRec.Code != http.StatusOK {
		t.Fatalf("setup/status failed: %d %s", spoofSetupRec.Code, spoofSetupRec.Body.String())
	}
	var spoofStatus model.SetupStatus
	if err := json.Unmarshal(spoofSetupRec.Body.Bytes(), &spoofStatus); err != nil {
		t.Fatalf("unmarshal setup status: %v", err)
	}
	if spoofStatus.DetectedOrigin != "http://tersewire.local" || spoofStatus.DetectedHost != "tersewire.local" {
		t.Fatalf("direct public peer spoofed setup origin/host: got origin=%q host=%q",
			spoofStatus.DetectedOrigin, spoofStatus.DetectedHost)
	}

	// 4. Legitimate loopback reverse proxy (127.0.0.1:54321) forwarding public client 203.0.113.9:
	//    X-Geo-Country: US IS trusted (200 OK), X-Forwarded-Proto: https IS trusted (Secure=true)!
	proxyGeoReq := httptest.NewRequest(http.MethodGet, "http://tersewire.local/api/v1/timelines/latest", nil)
	proxyGeoReq.RemoteAddr = "127.0.0.1:54321"
	proxyGeoReq.Header.Set("X-Forwarded-For", "203.0.113.9")
	proxyGeoReq.Header.Set("X-Geo-Country", "US")
	proxyGeoRec := httptest.NewRecorder()
	handler.ServeHTTP(proxyGeoRec, proxyGeoReq)
	if proxyGeoRec.Code != http.StatusOK {
		t.Fatalf("expected trusted loopback proxy with X-Geo-Country: US to be allowed (200), got %d %s",
			proxyGeoRec.Code, proxyGeoRec.Body.String())
	}

	proxyLoginReq := httptest.NewRequest(http.MethodPost, "http://tersewire.local/api/v1/auth/login", bytes.NewReader(loginBody))
	proxyLoginReq.RemoteAddr = "127.0.0.1:54321"
	proxyLoginReq.Header.Set("Content-Type", "application/json")
	proxyLoginReq.Header.Set("X-Forwarded-For", "203.0.113.9")
	proxyLoginReq.Header.Set("X-Forwarded-Proto", "https")
	proxyLoginReq.Header.Set("X-Geo-Country", "US")
	proxyLoginRec := httptest.NewRecorder()
	handler.ServeHTTP(proxyLoginRec, proxyLoginReq)
	if proxyLoginRec.Code != http.StatusOK {
		t.Fatalf("proxied login failed: %d %s", proxyLoginRec.Code, proxyLoginRec.Body.String())
	}
	var proxyLoginOut authResponse
	if err := json.Unmarshal(proxyLoginRec.Body.Bytes(), &proxyLoginOut); err != nil {
		t.Fatalf("unmarshal proxied login response: %v", err)
	}
	if proxyLoginOut.User == nil || proxyLoginOut.User.OriginCountry != "US" {
		t.Fatalf("expected trusted loopback proxy login to record OriginCountry=US, got %+v", proxyLoginOut.User)
	}
	var proxiedCookie *http.Cookie
	for _, c := range proxyLoginRec.Result().Cookies() {
		if c.Name == SessionCookieName {
			proxiedCookie = c
			break
		}
	}
	if proxiedCookie == nil || !proxiedCookie.Secure {
		t.Fatalf("expected Secure=true cookie from trusted loopback proxy with X-Forwarded-Proto: https, got %+v", proxiedCookie)
	}
}

func TestCookieSameSiteNoneForcesSecure(t *testing.T) {
	// Unit checks on cookieSameSite and cookieSecure.
	if got := cookieSameSite(nil); got != http.SameSiteLaxMode {
		t.Fatalf("cookieSameSite(nil) = %v, want Lax", got)
	}
	if got := cookieSameSite(&model.InstancePolicies{CookieSameSite: "strict"}); got != http.SameSiteStrictMode {
		t.Fatalf("cookieSameSite(strict) = %v, want Strict", got)
	}
	if got := cookieSameSite(&model.InstancePolicies{CookieSameSite: "none"}); got != http.SameSiteNoneMode {
		t.Fatalf("cookieSameSite(none) = %v, want None", got)
	}
	if got := cookieSameSite(&model.InstancePolicies{CookieSameSite: "NONE"}); got != http.SameSiteNoneMode {
		t.Fatalf("cookieSameSite(NONE) = %v, want None", got)
	}

	plainReq := httptest.NewRequest(http.MethodPost, "http://example.com/api/v1/auth/login", nil)
	if !cookieSecure(plainReq, &config.Config{CookieSecure: false}, &model.InstancePolicies{CookieSameSite: "none", ForceHTTPSCookies: false}, false) {
		t.Fatal("expected cookieSecure=true whenever cookie_same_site='none', even on plain HTTP")
	}

	// End-to-end login/logout test with live policy cookie_same_site='none' and force_https_cookies=false.
	env := setupV2TestEnv(t)
	_, _ = env.registerUser("samesiteusr", "samesite@example.com", "Password123!", "SameSite User", nil)

	env.patchPolicies(map[string]any{
		"cookie_same_site":    "none",
		"force_https_cookies": false,
	})

	resp, raw := env.doReq(http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"identifier": "samesiteusr",
		"password":   "Password123!",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: %d %s", resp.StatusCode, string(raw))
	}
	var loginCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookieName {
			loginCookie = c
			break
		}
	}
	if loginCookie == nil || loginCookie.SameSite != http.SameSiteNoneMode || !loginCookie.Secure {
		t.Fatalf("expected SameSite=None and Secure=true on login cookie, got %+v", loginCookie)
	}

	var authOut authResponse
	_ = json.Unmarshal(raw, &authOut)
	logoutResp, _ := env.doReq(http.MethodPost, "/api/v1/auth/logout", authOut.Token, nil, nil)
	if logoutResp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout failed: %d", logoutResp.StatusCode)
	}
	var clearCookie *http.Cookie
	for _, c := range logoutResp.Cookies() {
		if c.Name == SessionCookieName {
			clearCookie = c
			break
		}
	}
	if clearCookie == nil || clearCookie.SameSite != http.SameSiteNoneMode || !clearCookie.Secure {
		t.Fatalf("expected SameSite=None and Secure=true on cleared cookie, got %+v", clearCookie)
	}
}

func TestStarterPackHydratesOwnerRelationshipFlags(t *testing.T) {
	env := setupV2TestEnv(t)

	owner, ownerTok := env.registerUser("spowner", "spowner@example.com", "Password123!", "Pack Owner", nil)
	member, _ := env.registerUser("spmember", "spmember@example.com", "Password123!", "Pack Member", nil)
	_, viewerTok := env.registerUser("spviewer", "spviewer@example.com", "Password123!", "Pack Viewer", nil)

	// Owner creates a starter pack containing member.
	createResp, createRaw := env.doReq(http.MethodPost, "/api/v1/starter-packs", ownerTok, map[string]any{
		"name":           "Go Hackers",
		"description":    "Systems builders",
		"member_handles": []string{member.Handle},
	}, nil)
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create starter pack: %d %s", createResp.StatusCode, string(createRaw))
	}
	var created starterPackResponse
	if err := json.Unmarshal(createRaw, &created); err != nil {
		t.Fatalf("unmarshal created starter pack: %v", err)
	}

	// Viewer follows owner and mutes member.
	if resp, raw := env.doReq(http.MethodPost, "/api/v1/users/"+owner.Handle+"/follow", viewerTok, nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("follow owner: %d %s", resp.StatusCode, string(raw))
	}
	if resp, raw := env.doReq(http.MethodPost, "/api/v1/users/"+member.Handle+"/mute", viewerTok, nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("mute member: %d %s", resp.StatusCode, string(raw))
	}

	// Fetch starter pack as viewer: pack.Owner MUST carry is_following=true AND pack.Members[0] MUST carry is_muting=true.
	getResp, getRaw := env.doReq(http.MethodGet, "/api/v1/starter-packs/"+created.StarterPack.Slug, viewerTok, nil, nil)
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("get starter pack: %d %s", getResp.StatusCode, string(getRaw))
	}
	var fetched starterPackResponse
	if err := json.Unmarshal(getRaw, &fetched); err != nil {
		t.Fatalf("unmarshal fetched starter pack: %v", err)
	}
	if fetched.StarterPack == nil || fetched.StarterPack.Owner == nil {
		t.Fatalf("expected hydrated starter pack owner, got %+v", fetched.StarterPack)
	}
	if fetched.StarterPack.Owner.IsFollowing == nil || !*fetched.StarterPack.Owner.IsFollowing {
		t.Fatalf("expected pack.Owner.IsFollowing=true, got %v", fetched.StarterPack.Owner.IsFollowing)
	}
	if len(fetched.StarterPack.Members) != 1 || fetched.StarterPack.Members[0].IsMuting == nil || !*fetched.StarterPack.Members[0].IsMuting {
		t.Fatalf("expected pack.Members[0].IsMuting=true, got %+v", fetched.StarterPack.Members)
	}

	// Also verify follow_request_pending on pack.Owner when owner is protected and viewer requests follow.
	if resp, raw := env.doReq(http.MethodDelete, "/api/v1/users/"+owner.Handle+"/follow", viewerTok, nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("unfollow owner: %d %s", resp.StatusCode, string(raw))
	}
	if resp, raw := env.doReq(http.MethodPatch, "/api/v1/users/me/settings", ownerTok, map[string]any{"is_protected": true}, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("protect owner: %d %s", resp.StatusCode, string(raw))
	}
	if resp, raw := env.doReq(http.MethodPost, "/api/v1/users/"+owner.Handle+"/follow", viewerTok, nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("request follow owner: %d %s", resp.StatusCode, string(raw))
	}

	getResp2, getRaw2 := env.doReq(http.MethodGet, "/api/v1/starter-packs/"+created.StarterPack.Slug, viewerTok, nil, nil)
	if getResp2.StatusCode != http.StatusOK {
		t.Fatalf("get starter pack 2: %d %s", getResp2.StatusCode, string(getRaw2))
	}
	var fetched2 starterPackResponse
	if err := json.Unmarshal(getRaw2, &fetched2); err != nil {
		t.Fatalf("unmarshal fetched2 starter pack: %v", err)
	}
	if !fetched2.StarterPack.Owner.FollowRequestPending {
		t.Fatalf("expected pack.Owner.FollowRequestPending=true, got false")
	}
}

func TestTrustedRealIPMiddlewareStoresImmutablePeerLocality(t *testing.T) {
	// 1. Middleware unit test: initial TRUST_PROXY=false must still record direct peer locality
	//    so that flipping trustProxy to true mid-request (e.g. POST /api/v1/setup/complete)
	//    accurately trusts local reverse proxy peers and rejects direct public peers.
	var (
		localTrustFalse, localTrustTrue, localCookieSec bool
		localRemoteAfter                                string
		pubTrustFalse, pubTrustTrue, pubCookieSec       bool
	)

	mw := newTrustedRealIPMiddleware(func() bool { return false })
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/local" {
			localTrustFalse = isTrustedProxyRequest(r, false)
			localTrustTrue = isTrustedProxyRequest(r, true)
			localCookieSec = cookieSecure(r, &config.Config{}, nil, localTrustTrue)
			localRemoteAfter = r.RemoteAddr
		} else {
			pubTrustFalse = isTrustedProxyRequest(r, false)
			pubTrustTrue = isTrustedProxyRequest(r, true)
			pubCookieSec = cookieSecure(r, &config.Config{}, nil, pubTrustTrue)
		}
		w.WriteHeader(http.StatusOK)
	}))

	localReq := httptest.NewRequest(http.MethodPost, "http://tersewire.local/local", nil)
	localReq.RemoteAddr = "127.0.0.1:54321"
	localReq.Header.Set("X-Forwarded-Proto", "https")
	localReq.Header.Set("X-Forwarded-For", "203.0.113.9")
	h.ServeHTTP(httptest.NewRecorder(), localReq)

	if localTrustFalse {
		t.Fatal("expected isTrustedProxyRequest(r, false) == false for local peer when trustProxy is false")
	}
	if !localTrustTrue {
		t.Fatal("expected isTrustedProxyRequest(r, true) == true for local proxy peer 127.0.0.1:54321 even when initial TRUST_PROXY=false")
	}
	if !localCookieSec {
		t.Fatal("expected cookieSecure == true for local proxy peer with X-Forwarded-Proto: https once trustProxy flips to true")
	}
	if localRemoteAfter != "127.0.0.1:54321" {
		t.Fatalf("expected RemoteAddr unchanged when initial trustProxy=false, got %q", localRemoteAfter)
	}

	pubReq := httptest.NewRequest(http.MethodPost, "http://tersewire.local/public", nil)
	pubReq.RemoteAddr = "203.0.113.9:4321"
	pubReq.Header.Set("X-Forwarded-Proto", "https")
	h.ServeHTTP(httptest.NewRecorder(), pubReq)

	if pubTrustFalse {
		t.Fatal("expected isTrustedProxyRequest(r, false) == false for direct public peer")
	}
	if pubTrustTrue {
		t.Fatal("expected isTrustedProxyRequest(r, true) == false for direct public peer 203.0.113.9:4321")
	}
	if pubCookieSec {
		t.Fatal("expected cookieSecure == false for direct public peer spoofing X-Forwarded-Proto: https")
	}

	// 2. End-to-end bootstrap POST /api/v1/setup/complete with initial TRUST_PROXY=false
	//    enabling trust_proxy=true mid-request: local proxy peer gets Secure=true cookie,
	//    while direct public peer gets Secure=false cookie.
	makeBootstrap := func() http.Handler {
		return NewBootstrapHandler(BootstrapOptions{
			Config:     &config.Config{DataDir: t.TempDir(), TrustProxy: false},
			SetupToken: "setup-tok-123",
			OnComplete: func(_ context.Context, _ model.BootstrapConfig, _ model.SetupCompleteRequest, _ bool) (*BootstrapCompleteResult, error) {
				return &BootstrapCompleteResult{
					User:  &model.User{ID: 1, Handle: "admin", Role: model.RoleSuperadmin},
					Token: "boot-session-token",
				}, nil
			},
		})
	}

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = config.DefaultPostgresURL
	}
	setupPayload, _ := json.Marshal(map[string]any{
		"setup_token":  "setup-tok-123",
		"trust_proxy":  true,
		"db_mode":      "external",
		"database_url": dbURL,
		"cache_mode":   "embedded",
	})

	localBootReq := httptest.NewRequest(http.MethodPost, "http://tersewire.local/api/v1/setup/complete", bytes.NewReader(setupPayload))
	localBootReq.RemoteAddr = "127.0.0.1:54321"
	localBootReq.Header.Set("Content-Type", "application/json")
	localBootReq.Header.Set("X-Forwarded-Proto", "https")
	localBootRec := httptest.NewRecorder()
	makeBootstrap().ServeHTTP(localBootRec, localBootReq)
	if localBootRec.Code != http.StatusCreated {
		t.Fatalf("local bootstrap setup/complete failed: %d %s", localBootRec.Code, localBootRec.Body.String())
	}
	var localBootCookie *http.Cookie
	for _, c := range localBootRec.Result().Cookies() {
		if c.Name == SessionCookieName {
			localBootCookie = c
			break
		}
	}
	if localBootCookie == nil || !localBootCookie.Secure {
		t.Fatalf("expected Secure=true cookie on local proxy setup/complete enabling trust_proxy, got %+v", localBootCookie)
	}

	pubBootReq := httptest.NewRequest(http.MethodPost, "http://tersewire.local/api/v1/setup/complete", bytes.NewReader(setupPayload))
	pubBootReq.RemoteAddr = "203.0.113.9:4321"
	pubBootReq.Header.Set("Content-Type", "application/json")
	pubBootReq.Header.Set("X-Forwarded-Proto", "https")
	pubBootRec := httptest.NewRecorder()
	makeBootstrap().ServeHTTP(pubBootRec, pubBootReq)
	if pubBootRec.Code != http.StatusCreated {
		t.Fatalf("public bootstrap setup/complete failed: %d %s", pubBootRec.Code, pubBootRec.Body.String())
	}
	var pubBootCookie *http.Cookie
	for _, c := range pubBootRec.Result().Cookies() {
		if c.Name == SessionCookieName {
			pubBootCookie = c
			break
		}
	}
	if pubBootCookie == nil || pubBootCookie.Secure {
		t.Fatalf("expected Secure=false cookie for direct public peer on setup/complete, got %+v", pubBootCookie)
	}
}

func TestPersistedRateLimitRPSHonoredOnRestart(t *testing.T) {
	// 1. Verify config.Load() tracks explicit RATE_LIMIT_RPS env override accurately.
	t.Setenv("RATE_LIMIT_RPS", "")
	cfgDefault, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load default: %v", err)
	}
	if cfgDefault.RateLimitRPS != 100 || cfgDefault.RateLimitRPSFromEnv {
		t.Fatalf("expected default RateLimitRPS=100 FromEnv=false, got %v %v", cfgDefault.RateLimitRPS, cfgDefault.RateLimitRPSFromEnv)
	}

	t.Setenv("RATE_LIMIT_RPS", "75")
	cfgEnv, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load with RATE_LIMIT_RPS: %v", err)
	}
	if cfgEnv.RateLimitRPS != 75 || !cfgEnv.RateLimitRPSFromEnv {
		t.Fatalf("expected RateLimitRPS=75 FromEnv=true, got %v %v", cfgEnv.RateLimitRPS, cfgEnv.RateLimitRPSFromEnv)
	}

	// 2. Persist rate_limit_rps=25 via admin settings, reload instance.Service fresh (simulating restart),
	//    and construct a fresh gateway.New with default cfg.RateLimitRPS=100 & RateLimitRPSFromEnv=false.
	env, _ := setupIsolatedControlPlaneEnv(t)
	ctx := context.Background()

	rps25 := 25
	if _, err := env.svc.Instance.SaveSettings(ctx, model.AdminSettingsPatch{
		Policies: &model.InstancePoliciesPatch{
			RateLimitRPS: &rps25,
		},
	}); err != nil {
		t.Fatalf("SaveSettings rate_limit_rps=25: %v", err)
	}

	restartedInst, err := instance.New(ctx, env.db, t.TempDir(), "", "external", "embedded", "", 256, false)
	if err != nil {
		t.Fatalf("instance.New restart: %v", err)
	}
	if got := restartedInst.Policies().RateLimitRPS; got != 25 {
		t.Fatalf("expected reloaded instance policy RateLimitRPS=25, got %d", got)
	}

	// Restarted gateway without RATE_LIMIT_RPS env override: burst for rps=25 is 50 (vs 200 for rps=100).
	restartedHandler := New(Services{
		Config: &config.Config{
			RateLimitRPS:        100,
			RateLimitRPSFromEnv: false,
		},
		Instance: restartedInst,
	})
	hit429 := false
	for i := 1; i <= 55; i++ {
		req := httptest.NewRequest(http.MethodGet, "http://tersewire.local/api/v1/config", nil)
		req.RemoteAddr = "198.51.100.25:12345"
		rec := httptest.NewRecorder()
		restartedHandler.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			hit429 = true
			if i <= 45 {
				t.Fatalf("rate limited too early on request #%d for persisted rps=25 (burst=50)", i)
			}
			break
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("unexpected status %d on request #%d", rec.Code, i)
		}
	}
	if !hit429 {
		t.Fatal("expected HTTP 429 within 55 rapid requests when persisted rate_limit_rps=25 (burst=50) is honored on restart")
	}

	// Explicit env override (RateLimitRPSFromEnv=true) MUST win over persisted DB policy 25.
	envOverrideHandler := New(Services{
		Config: &config.Config{
			RateLimitRPS:        200,
			RateLimitRPSFromEnv: true,
		},
		Instance: restartedInst,
	})
	for i := 1; i <= 60; i++ {
		req := httptest.NewRequest(http.MethodGet, "http://tersewire.local/api/v1/config", nil)
		req.RemoteAddr = "198.51.100.26:12345"
		rec := httptest.NewRecorder()
		envOverrideHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 with env override RateLimitRPS=200 on request #%d, got %d", i, rec.Code)
		}
	}
}


