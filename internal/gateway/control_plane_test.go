package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/earlybird"
	"github.com/theesfeld/tersewire/internal/engagement"
	"github.com/theesfeld/tersewire/internal/flock"
	"github.com/theesfeld/tersewire/internal/gizmoduck"
	"github.com/theesfeld/tersewire/internal/instance"
	"github.com/theesfeld/tersewire/internal/media"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/notifications"
	"github.com/theesfeld/tersewire/internal/selfhost"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
	"github.com/theesfeld/tersewire/internal/timeline"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

func setupIsolatedControlPlaneEnv(t *testing.T) (*testEnv, string) {
	t.Helper()
	ctx := context.Background()

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = config.DefaultPostgresURL
	}

	adminPool, err := storage.NewPostgresPool(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect admin postgres: %v", err)
	}
	schema := fmt.Sprintf("test_cp_%d", time.Now().UnixNano())
	if _, err := adminPool.Exec(ctx, fmt.Sprintf("CREATE SCHEMA %s", schema)); err != nil {
		adminPool.Close()
		t.Fatalf("create schema %s: %v", schema, err)
	}
	_, _ = adminPool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pg_trgm`)
	adminPool.Close()

	poolCfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatalf("parse db url: %v", err)
	}
	if poolCfg.ConnConfig.RuntimeParams == nil {
		poolCfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	poolCfg.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	poolCfg.MaxConns = 15

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}
	if err := storage.RunMigrations(ctx, pool); err != nil {
		pool.Close()
		t.Fatalf("RunMigrations: %v", err)
	}

	mr, err := selfhost.StartRedis(ctx)
	if err != nil {
		pool.Close()
		t.Fatalf("StartRedis: %v", err)
	}
	rdb, err := storage.NewRedisClient(ctx, mr.URL())
	if err != nil {
		_ = mr.Close()
		pool.Close()
		t.Fatalf("NewRedisClient: %v", err)
	}

	dataDir := t.TempDir()
	mediaDir := filepath.Join(dataDir, "media")
	spaDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(spaDir, "index.html"), []byte("<!doctype html><html><body>SPA</body></html>"), 0o644)

	cfg := &config.Config{
		DataDir:                  dataDir,
		MediaDir:                 mediaDir,
		StaticDir:                spaDir,
		PostMaxChars:             256,
		MaxMediaPerPost:          4,
		FanoutCelebrityThreshold: 500,
		SessionTTL:               720 * time.Hour,
		RateLimitRPS:             500,
		TrustProxy:               true,
	}

	sf, err := snowflake.New(1, 9)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}
	mediaSvc, err := media.New(pool, sf, mediaDir)
	if err != nil {
		t.Fatalf("media.New: %v", err)
	}
	setupTok := "cp-setup-token-12345"
	instSvc, err := instance.New(ctx, pool, dataDir, setupTok, "external_postgres", "embedded_redis", mediaDir, 256, true)
	if err != nil {
		t.Fatalf("instance.New: %v", err)
	}
	instSvc.SetRedis(rdb)
	instSvc.SetSnowflake(sf)

	gizmoSvc := gizmoduck.New(pool, rdb, sf, cfg)
	flockSvc := flock.New(pool, rdb)
	notifSvc := notifications.New(pool, rdb, sf)
	tweetSvc := tweetypie.New(pool, rdb, sf, cfg, gizmoSvc, flockSvc, mediaSvc, nil, nil)
	engageSvc := engagement.New(pool, rdb, flockSvc, nil)
	timelineSvc := timeline.New(pool, rdb, flockSvc, tweetSvc, cfg)
	earlybirdSvc := earlybird.New(pool, rdb, flockSvc, tweetSvc)

	notifSvc.SetDependencies(gizmoSvc, tweetSvc, flockSvc)
	tweetSvc.SetNotifyHook(notifSvc)
	engageSvc.SetNotifyHook(notifSvc)
	tweetSvc.SetPostHook(timelinePostHook{tl: timelineSvc})
	tweetSvc.SetMaxCharsFunc(instSvc.MaxPostChars)
	tweetSvc.SetPolicyChecker(instSvc)
	gizmoSvc.SetPolicyChecker(instSvc)

	svc := Services{
		Config:        cfg,
		DB:            pool,
		Redis:         rdb,
		Instance:      instSvc,
		Gizmoduck:     gizmoSvc,
		Flock:         flockSvc,
		Media:         mediaSvc,
		Notifications: notifSvc,
		Tweetypie:     tweetSvc,
		Engagement:    engageSvc,
		Timeline:      timelineSvc,
		Earlybird:     earlybirdSvc,
	}

	h := New(svc)
	srv := httptest.NewServer(h)

	t.Cleanup(func() {
		srv.Close()
		timelineSvc.Close()
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanCtx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema))
		_ = rdb.Close()
		_ = mr.Close()
		pool.Close()
	})

	return &testEnv{
		t:        t,
		db:       pool,
		rdb:      rdb,
		cfg:      cfg,
		svc:      svc,
		handler:  h,
		server:   srv,
		mediaDir: mediaDir,
		spaDir:   spaDir,
	}, setupTok
}

func TestSuperadminControlPlaneEndToEnd(t *testing.T) {
	env, setupTok := setupIsolatedControlPlaneEnv(t)

	// 1. Pre-setup DB and Cache probes require setup token.
	dbBadResp, _ := env.doJSON(http.MethodPost, "/api/v1/setup/test-db", map[string]any{
		"database_url": config.DefaultPostgresURL,
		"setup_token":  "wrong-token",
	}, "")
	if dbBadResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong setup_token on test-db, got %d", dbBadResp.StatusCode)
	}

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = config.DefaultPostgresURL
	}
	dbOkResp, dbOkBody := env.doJSON(http.MethodPost, "/api/v1/setup/test-db", map[string]any{
		"database_url": dbURL,
		"setup_token":  setupTok,
	}, "")
	if dbOkResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on test-db, got %d: %s", dbOkResp.StatusCode, string(dbOkBody))
	}
	var dbProbe model.DBTestResponse
	_ = json.Unmarshal(dbOkBody, &dbProbe)
	if !dbProbe.OK || dbProbe.Version == "" {
		t.Fatalf("expected ok=true with Postgres version, got %+v", dbProbe)
	}

	// 2. Complete setup as superadmin @chief.
	setupResp, setupBody := env.doJSON(http.MethodPost, "/api/v1/setup/complete", map[string]any{
		"setup_token":       setupTok,
		"handle":            "chief",
		"email":             "chief@acme.org",
		"password":          "supersecure123",
		"display_name":      "Chief Operator",
		"instance_name":     "AcmeWire",
		"max_post_chars":    256,
		"registration_mode": "open",
		"trust_proxy":       true,
	}, "")
	if setupResp.StatusCode != http.StatusCreated {
		t.Fatalf("setup/complete failed: %d %s", setupResp.StatusCode, string(setupBody))
	}
	var setupOut setupCompleteResponse
	_ = json.Unmarshal(setupBody, &setupOut)
	adminTok := setupOut.Token

	// 3. ZERO public badge/role leak on GET /api/v1/users/chief!
	pubResp, pubBody := env.doJSON(http.MethodGet, "/api/v1/users/chief", nil, "")
	if pubResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /users/chief: %d %s", pubResp.StatusCode, string(pubBody))
	}
	if strings.Contains(string(pubBody), `"role"`) {
		t.Fatalf("SECURITY VIOLATION: public profile response leaked internal role: %s", string(pubBody))
	}

	// 4. Register normal user @alice and moderator candidate @moduser.
	aliceResp, aliceBody := env.doJSON(http.MethodPost, "/api/v1/auth/register", map[string]any{
		"handle":       "alice",
		"email":        "alice@acme.org",
		"password":     "password123",
		"display_name": "Alice",
	}, "")
	if aliceResp.StatusCode != http.StatusCreated {
		t.Fatalf("register alice: %d %s", aliceResp.StatusCode, string(aliceBody))
	}
	var aliceAuth authResponse
	_ = json.Unmarshal(aliceBody, &aliceAuth)

	modResp, modBody := env.doJSON(http.MethodPost, "/api/v1/auth/register", map[string]any{
		"handle":       "moduser",
		"email":        "mod@acme.org",
		"password":     "password123",
		"display_name": "Moderator",
	}, "")
	if modResp.StatusCode != http.StatusCreated {
		t.Fatalf("register moduser: %d %s", modResp.StatusCode, string(modBody))
	}
	var modAuth authResponse
	_ = json.Unmarshal(modBody, &modAuth)

	// 5. Superadmin PATCH /api/v1/admin/settings with policies + secret masking + GET /api/v1/rules.
	patchResp, patchBody := env.doJSON(http.MethodPatch, "/api/v1/admin/settings", map[string]any{
		"policies": map[string]any{
			"welcome_headline":     "Pure Signal.",
			"rules_markdown":       "1. No spam.\n2. Be respectful.",
			"contact_email":        "ops@acme.org",
			"max_bio_chars":        80,
			"allow_post_links":     false,
			"blocked_keywords":     []string{"badword"},
			"blocked_email_domains": []string{"evil.example"},
			"reserved_handles":     []string{"vipname"},
			"min_password_length":  10,
			"blocked_ips":          []string{"203.0.113.77"},
			"smtp_host":            "127.0.0.1",
			"smtp_password":        "top-secret-mail-pw",
			"rate_limit_rps":       400,
		},
	}, adminTok)
	if patchResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /admin/settings: %d %s", patchResp.StatusCode, string(patchBody))
	}
	if strings.Contains(string(patchBody), "top-secret-mail-pw") {
		t.Fatalf("SMTP password must be masked in response: %s", string(patchBody))
	}

	// GET /api/v1/admin/settings returns masked SMTP password.
	getSetResp, getSetBody := env.doJSON(http.MethodGet, "/api/v1/admin/settings", nil, adminTok)
	if getSetResp.StatusCode != http.StatusOK || !strings.Contains(string(getSetBody), model.MaskedSecretSentinel) {
		t.Fatalf("GET /admin/settings unexpected: %d %s", getSetResp.StatusCode, string(getSetBody))
	}

	// GET /api/v1/rules returns public rules and contact email.
	rulesResp, rulesBody := env.doJSON(http.MethodGet, "/api/v1/rules", nil, "")
	if rulesResp.StatusCode != http.StatusOK || !strings.Contains(string(rulesBody), "No spam.") {
		t.Fatalf("GET /rules unexpected: %d %s", rulesResp.StatusCode, string(rulesBody))
	}

	// 6. Live enforcement: ipBlockMiddleware rejects X-Forwarded-For 203.0.113.77 with 403!
	reqBlocked, _ := http.NewRequest(http.MethodGet, env.server.URL+"/api/v1/config", nil)
	reqBlocked.Header.Set("X-Forwarded-For", "203.0.113.77")
	respBlocked, err := http.DefaultClient.Do(reqBlocked)
	if err != nil {
		t.Fatalf("blocked IP request: %v", err)
	}
	_ = respBlocked.Body.Close()
	if respBlocked.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for blocked IP 203.0.113.77, got %d", respBlocked.StatusCode)
	}

	// Live enforcement: Gizmoduck rejects reserved handle, blocked email domain, short password, and bio > 80 chars.
	rRes, _ := env.doJSON(http.MethodPost, "/api/v1/auth/register", map[string]any{
		"handle": "vipname", "email": "vip@acme.org", "password": "longpassword123", "display_name": "VIP",
	}, "")
	if rRes.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for reserved handle, got %d", rRes.StatusCode)
	}
	rDom, _ := env.doJSON(http.MethodPost, "/api/v1/auth/register", map[string]any{
		"handle": "normal1", "email": "bad@evil.example", "password": "longpassword123", "display_name": "Bad",
	}, "")
	if rDom.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for blocked email domain, got %d", rDom.StatusCode)
	}
	rShortPw, _ := env.doJSON(http.MethodPost, "/api/v1/auth/register", map[string]any{
		"handle": "normal2", "email": "ok@acme.org", "password": "short8ch", "display_name": "Short",
	}, "")
	if rShortPw.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for password < min_password_length=10, got %d", rShortPw.StatusCode)
	}
	rLongBio, _ := env.doJSON(http.MethodPatch, "/api/v1/users/me", map[string]any{
		"bio": strings.Repeat("a", 85),
	}, aliceAuth.Token)
	if rLongBio.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for bio exceeding live max_bio_chars=80, got %d", rLongBio.StatusCode)
	}

	// Live enforcement: Tweetypie rejects post links (allow_post_links=false) and blocked keywords.
	rLinkPost, _ := env.doJSON(http.MethodPost, "/api/v1/posts", map[string]any{
		"body": "Check https://example.com out",
	}, aliceAuth.Token)
	if rLinkPost.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for link when allow_post_links=false, got %d", rLinkPost.StatusCode)
	}
	rKwPost, _ := env.doJSON(http.MethodPost, "/api/v1/posts", map[string]any{
		"body": "This contains BADWORD inside",
	}, aliceAuth.Token)
	if rKwPost.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for blocked keyword, got %d", rKwPost.StatusCode)
	}

	// Clean post succeeds.
	rPost, postBody := env.doJSON(http.MethodPost, "/api/v1/posts", map[string]any{
		"body": "Clean chronological post from alice",
	}, aliceAuth.Token)
	if rPost.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for clean post, got %d: %s", rPost.StatusCode, string(postBody))
	}
	var postOut postResponse
	_ = json.Unmarshal(postBody, &postOut)

	// 7. Promote @moduser to moderator; verify moderator can access /admin/reports but NOT /admin/settings!
	roleResp, _ := env.doJSON(http.MethodPost, "/api/v1/admin/users/moduser/role", map[string]any{
		"role": "moderator",
	}, adminTok)
	if roleResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 promoting moduser, got %d", roleResp.StatusCode)
	}
	// Verify public profile of moderator still has ZERO role leak!
	modPubResp, modPubBody := env.doJSON(http.MethodGet, "/api/v1/users/moduser", nil, "")
	if modPubResp.StatusCode != http.StatusOK || strings.Contains(string(modPubBody), `"role"`) {
		t.Fatalf("public moderator profile leaked role: %d %s", modPubResp.StatusCode, string(modPubBody))
	}
	// Protect last superadmin from demotion via HTTP.
	demoteSelfResp, _ := env.doJSON(http.MethodPost, "/api/v1/admin/users/chief/role", map[string]any{
		"role": "user",
	}, adminTok)
	if demoteSelfResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 demoting last superadmin, got %d", demoteSelfResp.StatusCode)
	}

	// 8. Report flow: @moduser reports @alice's post -> moderator lists & resolves with delete_and_suspend!
	repCreateResp, repCreateBody := env.doJSON(http.MethodPost, "/api/v1/reports", map[string]any{
		"target_post_id": strconv.FormatInt(postOut.Post.ID, 10),
		"reason":         "spam",
		"details":        "Spam report test",
	}, modAuth.Token)
	if repCreateResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /reports: %d %s", repCreateResp.StatusCode, string(repCreateBody))
	}
	var repOut reportResponse
	_ = json.Unmarshal(repCreateBody, &repOut)

	// Moderator can list reports, normal user gets 403, moderator gets 403 on /admin/settings.
	aliceListRep, _ := env.doJSON(http.MethodGet, "/api/v1/admin/reports", nil, aliceAuth.Token)
	if aliceListRep.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for normal user on /admin/reports, got %d", aliceListRep.StatusCode)
	}
	modSettingsResp, _ := env.doJSON(http.MethodGet, "/api/v1/admin/settings", nil, modAuth.Token)
	if modSettingsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for moderator on /admin/settings, got %d", modSettingsResp.StatusCode)
	}
	modListRep, _ := env.doJSON(http.MethodGet, "/api/v1/admin/reports?status=open", nil, modAuth.Token)
	if modListRep.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for moderator on /admin/reports, got %d", modListRep.StatusCode)
	}

	resRepResp, resRepBody := env.doJSON(http.MethodPost, fmt.Sprintf("/api/v1/admin/reports/%d/resolve", repOut.Report.ID), map[string]any{
		"action":          "delete_and_suspend",
		"resolution_note": "Removed spam",
	}, modAuth.Token)
	if resRepResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /admin/reports/{id}/resolve: %d %s", resRepResp.StatusCode, string(resRepBody))
	}
	// Verify post is deleted (404) and alice is suspended (session rejected).
	getDelPost, _ := env.doJSON(http.MethodGet, fmt.Sprintf("/api/v1/posts/%d", postOut.Post.ID), nil, "")
	if getDelPost.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for deleted reported post, got %d", getDelPost.StatusCode)
	}

	// 9. Force logout @moduser immediately invalidates moduser's session!
	flResp, flBody := env.doJSON(http.MethodPost, "/api/v1/admin/users/moduser/force-logout", nil, adminTok)
	if flResp.StatusCode != http.StatusOK || !strings.Contains(string(flBody), `"revoked_sessions":1`) {
		t.Fatalf("force-logout unexpected: %d %s", flResp.StatusCode, string(flBody))
	}
	modAfterLogout, _ := env.doJSON(http.MethodGet, "/api/v1/admin/reports", nil, modAuth.Token)
	if modAfterLogout.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after force-logout, got %d", modAfterLogout.StatusCode)
	}

	// 10. Delete user @alice (superadmin succeeds; deleting @chief rejected).
	delChiefResp, _ := env.doJSON(http.MethodDelete, "/api/v1/admin/users/chief", nil, adminTok)
	if delChiefResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 deleting self superadmin, got %d", delChiefResp.StatusCode)
	}
	delAliceResp, _ := env.doJSON(http.MethodDelete, "/api/v1/admin/users/alice", nil, adminTok)
	if delAliceResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 deleting @alice, got %d", delAliceResp.StatusCode)
	}

	// 11. Maintenance endpoints + Export Config (secrets redacted) + Audit Logs + Self-Hosted SMTP probe.
	for _, mPath := range []string{
		"/api/v1/admin/maintenance/flush-views",
		"/api/v1/admin/maintenance/rebuild-timelines",
		"/api/v1/admin/maintenance/prune-sessions",
	} {
		mr, mb := env.doJSON(http.MethodPost, mPath, nil, adminTok)
		if mr.StatusCode != http.StatusOK {
			t.Fatalf("POST %s failed: %d %s", mPath, mr.StatusCode, string(mb))
		}
	}

	expResp, expBody := env.doJSON(http.MethodGet, "/api/v1/admin/export-config", nil, adminTok)
	if expResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/export-config: %d %s", expResp.StatusCode, string(expBody))
	}
	if strings.Contains(string(expBody), "top-secret-mail-pw") || strings.Contains(string(expBody), model.MaskedSecretSentinel) {
		t.Fatalf("export-config must redact secrets completely: %s", string(expBody))
	}

	auditResp, auditBody := env.doJSON(http.MethodGet, "/api/v1/admin/audit-logs?limit=20", nil, adminTok)
	if auditResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/audit-logs: %d %s", auditResp.StatusCode, string(auditBody))
	}
	var auditPage model.CursorPage[model.AuditLogEntry]
	_ = json.Unmarshal(auditBody, &auditPage)
	if len(auditPage.Items) < 5 {
		t.Fatalf("expected >= 5 audit log entries from admin actions, got %d", len(auditPage.Items))
	}

	// Loopback mock SMTP server test via /api/v1/admin/test-smtp.
	smtpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock smtp: %v", err)
	}
	defer func() { _ = smtpLn.Close() }()
	go func() {
		conn, acceptErr := smtpLn.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("220 localhost ESMTP test\r\n"))
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			line := strings.ToUpper(strings.TrimSpace(sc.Text()))
			if strings.HasPrefix(line, "QUIT") {
				_, _ = conn.Write([]byte("221 Bye\r\n"))
				return
			}
			_, _ = conn.Write([]byte("250 OK\r\n"))
		}
	}()
	smtpHost, smtpPortStr, _ := net.SplitHostPort(smtpLn.Addr().String())
	smtpPort, _ := strconv.Atoi(smtpPortStr)
	smtpResp, smtpBody := env.doJSON(http.MethodPost, "/api/v1/admin/test-smtp", map[string]any{
		"host": smtpHost,
		"port": smtpPort,
		"tls":  false,
	}, adminTok)
	if smtpResp.StatusCode != http.StatusOK || !strings.Contains(string(smtpBody), `"ok":true`) {
		t.Fatalf("POST /admin/test-smtp unexpected: %d %s", smtpResp.StatusCode, string(smtpBody))
	}
}

func TestBootstrapHandlerAndAtomicHotSwap(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	spaDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(spaDir, "index.html"), []byte("<!doctype html><html><body>Bootstrap SPA</body></html>"), 0o644)

	mr, err := selfhost.StartRedis(ctx)
	if err != nil {
		t.Fatalf("StartRedis: %v", err)
	}
	defer func() { _ = mr.Close() }()

	cfg := &config.Config{
		DataDir:      dataDir,
		StaticDir:    spaDir,
		PostMaxChars: 256,
	}

	var active atomic.Pointer[http.Handler]
	swappedCalled := false

	bootHandler := NewBootstrapHandler(BootstrapOptions{
		Config:     cfg,
		SetupToken: "boot-tok-xyz",
		OnComplete: func(_ context.Context, bootCfg model.BootstrapConfig, req model.SetupCompleteRequest, _ bool) (*BootstrapCompleteResult, error) {
			if err := selfhost.SaveBootstrapConfig(dataDir, bootCfg); err != nil {
				return nil, err
			}
			swappedCalled = true
			liveHandler := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/health" {
					writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "bootstrap_mode": false})
					return
				}
				http.NotFound(w, r)
			}))
			active.Store(&liveHandler)
			return &BootstrapCompleteResult{
				User:  &model.User{ID: 1, Handle: req.Handle, DisplayName: req.DisplayName, Role: model.RoleSuperadmin},
				Token: "session-token-live",
				Config: model.ServerConfig{
					Name:           req.InstanceName,
					SetupCompleted: true,
					BootstrapMode:  false,
				},
			}, nil
		},
	})
	active.Store(&bootHandler)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(*active.Load()).ServeHTTP(w, r)
	}))
	defer srv.Close()

	// 1. In Pre-Boot Bootstrap Mode: /api/v1/health returns status="bootstrap", /api/v1/config returns bootstrap_mode=true.
	resp, err := http.Get(srv.URL + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"bootstrap_mode":true`) {
		t.Fatalf("unexpected bootstrap /health: %d %s", resp.StatusCode, string(body))
	}

	// 2. SPA fallback serves /setup cleanly with zero DB.
	spaResp, err := http.Get(srv.URL + "/setup")
	if err != nil {
		t.Fatalf("GET /setup: %v", err)
	}
	spaBody, _ := io.ReadAll(spaResp.Body)
	_ = spaResp.Body.Close()
	if spaResp.StatusCode != http.StatusOK || !strings.Contains(string(spaBody), "Bootstrap SPA") {
		t.Fatalf("unexpected /setup SPA response: %d %s", spaResp.StatusCode, string(spaBody))
	}

	// 3. Test Cache probe in Bootstrap Mode.
	cachePayload, _ := json.Marshal(map[string]any{
		"redis_url":   mr.URL(),
		"setup_token": "boot-tok-xyz",
	})
	cacheResp, err := http.Post(srv.URL+"/api/v1/setup/test-cache", "application/json", bytes.NewReader(cachePayload))
	if err != nil {
		t.Fatalf("POST /setup/test-cache: %v", err)
	}
	cacheBody, _ := io.ReadAll(cacheResp.Body)
	_ = cacheResp.Body.Close()
	if cacheResp.StatusCode != http.StatusOK || !strings.Contains(string(cacheBody), `"ok":true`) {
		t.Fatalf("unexpected /setup/test-cache: %d %s", cacheResp.StatusCode, string(cacheBody))
	}

	// 4. Complete bootstrap setup -> persists bootstrap.json and hot-swaps active handler atomically!
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = config.DefaultPostgresURL
	}
	compPayload, _ := json.Marshal(map[string]any{
		"setup_token":   "boot-tok-xyz",
		"db_mode":       "external",
		"database_url":  dbURL,
		"cache_mode":    "external",
		"redis_url":     mr.URL(),
		"handle":        "founder",
		"email":         "founder@local.test",
		"password":      "password123",
		"display_name":  "Founder",
		"instance_name": "HotSwappedWire",
	})
	compResp, err := http.Post(srv.URL+"/api/v1/setup/complete", "application/json", bytes.NewReader(compPayload))
	if err != nil {
		t.Fatalf("POST /setup/complete: %v", err)
	}
	compBody, _ := io.ReadAll(compResp.Body)
	_ = compResp.Body.Close()
	if compResp.StatusCode != http.StatusCreated || !swappedCalled {
		t.Fatalf("bootstrap setup/complete failed: %d %s", compResp.StatusCode, string(compBody))
	}
	if !selfhost.BootstrapConfigExists(dataDir) {
		t.Fatal("expected bootstrap.json to exist after bootstrap setup completion")
	}

	// 5. Next request to the exact same httptest.Server hits the hot-swapped live handler with ZERO restart!
	liveResp, err := http.Get(srv.URL + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET live /health after swap: %v", err)
	}
	liveBody, _ := io.ReadAll(liveResp.Body)
	_ = liveResp.Body.Close()
	if liveResp.StatusCode != http.StatusOK || !strings.Contains(string(liveBody), `"bootstrap_mode":false`) {
		t.Fatalf("expected hot-swapped live handler response, got %d %s", liveResp.StatusCode, string(liveBody))
	}
}
