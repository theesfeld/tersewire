package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/dm"
	"github.com/theesfeld/tersewire/internal/earlybird"
	"github.com/theesfeld/tersewire/internal/engagement"
	"github.com/theesfeld/tersewire/internal/flock"
	"github.com/theesfeld/tersewire/internal/geoip"
	"github.com/theesfeld/tersewire/internal/gizmoduck"
	"github.com/theesfeld/tersewire/internal/instance"
	"github.com/theesfeld/tersewire/internal/media"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/notifications"
	"github.com/theesfeld/tersewire/internal/power"
	"github.com/theesfeld/tersewire/internal/rss"
	"github.com/theesfeld/tersewire/internal/selfhost"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
	"github.com/theesfeld/tersewire/internal/timeline"
	"github.com/theesfeld/tersewire/internal/totp"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

type v2TestEnv struct {
	t          *testing.T
	db         *pgxpool.Pool
	svc        Services
	server     *httptest.Server
	adminToken string
	adminUser  *model.User
	dataDir    string
}

func setupV2TestEnv(t *testing.T) *v2TestEnv {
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
	schema := fmt.Sprintf("test_v2_gw_%d", time.Now().UnixNano())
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
	_ = os.WriteFile(filepath.Join(spaDir, "index.html"), []byte("<!doctype html><html><body>Tersewire v2 SPA</body></html>"), 0o644)

	cfg := &config.Config{
		DataDir:                  dataDir,
		MediaDir:                 mediaDir,
		StaticDir:                spaDir,
		PostMaxChars:             256,
		MaxMediaPerPost:          4,
		FanoutCelebrityThreshold: 500,
		SessionTTL:               720 * time.Hour,
		RateLimitRPS:             1000,
		TrustProxy:               true,
	}

	sf, err := snowflake.New(1, 11)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}
	mediaSvc, err := media.New(pool, sf, mediaDir)
	if err != nil {
		t.Fatalf("media.New: %v", err)
	}
	setupTok := "v2-setup-token-98765"
	instSvc, err := instance.New(ctx, pool, dataDir, setupTok, "external_postgres", "embedded_redis", mediaDir, 256, true)
	if err != nil {
		t.Fatalf("instance.New: %v", err)
	}
	instSvc.SetRedis(rdb)
	instSvc.SetSnowflake(sf)

	geoSvc := geoip.New(dataDir, "")
	gizmoSvc := gizmoduck.New(pool, rdb, sf, cfg)
	flockSvc := flock.New(pool, rdb)
	notifSvc := notifications.New(pool, rdb, sf)
	tweetSvc := tweetypie.New(pool, rdb, sf, cfg, gizmoSvc, flockSvc, mediaSvc, nil, nil)
	engageSvc := engagement.New(pool, rdb, flockSvc, nil)
	timelineSvc := timeline.New(pool, rdb, flockSvc, tweetSvc, cfg)
	earlybirdSvc := earlybird.New(pool, rdb, flockSvc, tweetSvc)
	powerSvc := power.New(pool, sf)
	dmSvc := dm.New(pool, rdb, sf, gizmoSvc, flockSvc)
	rssSvc := rss.New(pool)

	notifSvc.SetDependencies(gizmoSvc, tweetSvc, flockSvc)
	tweetSvc.SetNotifyHook(notifSvc)
	engageSvc.SetNotifyHook(notifSvc)
	tweetSvc.SetPostHook(timelinePostHook{tl: timelineSvc})
	tweetSvc.SetMaxCharsFunc(instSvc.MaxPostChars)
	tweetSvc.SetPolicyChecker(instSvc)
	gizmoSvc.SetPolicyChecker(instSvc)

	showCountryTagFn := func() bool {
		return instSvc.Policies().ShowAccountCountryTag
	}
	gizmoSvc.SetShowCountryTagFunc(showCountryTagFn)
	tweetSvc.SetShowCountryTagFunc(showCountryTagFn)

	// Create superadmin and complete setup so all public endpoints are live.
	adminUser, adminTok, err := gizmoSvc.Register(ctx, "superadmin", "admin@tersewire.local", "SuperSecret123!", "Super Admin")
	if err != nil {
		t.Fatalf("register superadmin: %v", err)
	}
	if err := gizmoSvc.SetUserRole(ctx, adminUser.ID, model.RoleSuperadmin); err != nil {
		t.Fatalf("set superadmin role: %v", err)
	}
	adminUser.Role = model.RoleSuperadmin
	if _, err := instSvc.CompleteSetup(ctx, model.AdminSettingsPatch{}); err != nil {
		t.Fatalf("CompleteSetup: %v", err)
	}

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
		GeoIP:         geoSvc,
		Power:         powerSvc,
		DM:            dmSvc,
		RSS:           rssSvc,
	}

	handler := New(svc)
	srv := httptest.NewServer(handler)

	t.Cleanup(func() {
		srv.Close()
		timelineSvc.Close()
		_ = geoSvc.Close()
		_ = rdb.Close()
		_ = mr.Close()
		pool.Close()

		dropPool, dropErr := storage.NewPostgresPool(context.Background(), dbURL)
		if dropErr == nil {
			_, _ = dropPool.Exec(context.Background(), fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema))
			dropPool.Close()
		}
	})

	return &v2TestEnv{
		t:          t,
		db:         pool,
		svc:        svc,
		server:     srv,
		adminToken: adminTok,
		adminUser:  adminUser,
		dataDir:    dataDir,
	}
}

func (e *v2TestEnv) doReq(method, path string, token string, body any, headers map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal body: %v", err)
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.server.URL+path, bodyReader)
	if err != nil {
		e.t.Fatalf("new request %s %s: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("do %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read response %s %s: %v", method, path, err)
	}
	return resp, raw
}

func (e *v2TestEnv) registerUser(handle, email, password, displayName string, headers map[string]string) (*model.User, string) {
	e.t.Helper()
	resp, raw := e.doReq(http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"handle":       handle,
		"email":        email,
		"password":     password,
		"display_name": displayName,
	}, headers)
	if resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("register %s failed (%d): %s", handle, resp.StatusCode, string(raw))
	}
	var out authResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		e.t.Fatalf("decode register %s: %v", handle, err)
	}
	return out.User, out.Token
}

func (e *v2TestEnv) createPost(token string, payload map[string]any) *model.Post {
	e.t.Helper()
	resp, raw := e.doReq(http.MethodPost, "/api/v1/posts", token, payload, nil)
	if resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("create post failed (%d): %s", resp.StatusCode, string(raw))
	}
	var out postResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		e.t.Fatalf("decode post: %v", err)
	}
	return out.Post
}

func (e *v2TestEnv) patchPolicies(policies map[string]any) {
	e.t.Helper()
	resp, raw := e.doReq(http.MethodPatch, "/api/v1/admin/settings", e.adminToken, map[string]any{
		"policies": policies,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("patch policies failed (%d): %s", resp.StatusCode, string(raw))
	}
}

// buildSyntheticMMDB builds a valid, spec-compliant offline MaxMind DB v2.0 binary in memory.
type gwMMDBEntry struct {
	prefix     string
	countryISO string
}

func buildSyntheticMMDB(t *testing.T, dbType string, entries []gwMMDBEntry) []byte {
	t.Helper()

	type trieNode struct {
		left  int
		right int
	}
	nodes := []trieNode{{left: -1, right: -1}}
	var dataBuf bytes.Buffer

	var encodeControl func(buf *bytes.Buffer, typ byte, size int)
	encodeControl = func(buf *bytes.Buffer, typ byte, size int) {
		var ext byte
		if typ > 7 {
			ext = typ - 7
			typ = 0
		}
		if size < 29 {
			buf.WriteByte((typ << 5) | byte(size))
			if typ == 0 {
				buf.WriteByte(ext)
			}
			return
		}
		buf.WriteByte((typ << 5) | 29)
		if typ == 0 {
			buf.WriteByte(ext)
		}
		buf.WriteByte(byte(size - 29))
	}

	trimZero := func(b []byte) []byte {
		i := 0
		for i < len(b) && b[i] == 0 {
			i++
		}
		return b[i:]
	}

	var encodeVal func(buf *bytes.Buffer, v any)
	encodeVal = func(buf *bytes.Buffer, v any) {
		switch val := v.(type) {
		case string:
			encodeControl(buf, 2, len(val))
			buf.WriteString(val)
		case uint16:
			var b [2]byte
			binary.BigEndian.PutUint16(b[:], val)
			tr := trimZero(b[:])
			encodeControl(buf, 5, len(tr))
			buf.Write(tr)
		case uint32:
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], val)
			tr := trimZero(b[:])
			encodeControl(buf, 6, len(tr))
			buf.Write(tr)
		case uint64:
			var b [8]byte
			binary.BigEndian.PutUint64(b[:], val)
			tr := trimZero(b[:])
			encodeControl(buf, 9, len(tr))
			buf.Write(tr)
		case []any:
			encodeControl(buf, 11, len(val))
			for _, elem := range val {
				encodeVal(buf, elem)
			}
		case map[string]any:
			encodeControl(buf, 7, len(val))
			for k, elem := range val {
				encodeVal(buf, k)
				encodeVal(buf, elem)
			}
		}
	}

	for _, e := range entries {
		pfx := netip.MustParsePrefix(e.prefix)
		a4 := pfx.Addr().As4()
		bits := pfx.Bits()

		dataOffset := dataBuf.Len()
		encodeVal(&dataBuf, map[string]any{
			"country": map[string]any{"iso_code": e.countryISO},
		})
		dataMarker := -(dataOffset + 2)

		cur := 0
		for i := 0; i < bits; i++ {
			bit := (a4[i/8] >> uint(7-(i%8))) & 1
			isLast := i == bits-1
			if bit == 0 {
				if isLast {
					nodes[cur].left = dataMarker
				} else {
					if nodes[cur].left < 0 {
						next := len(nodes)
						nodes = append(nodes, trieNode{left: -1, right: -1})
						nodes[cur].left = next
					}
					cur = nodes[cur].left
				}
			} else {
				if isLast {
					nodes[cur].right = dataMarker
				} else {
					if nodes[cur].right < 0 {
						next := len(nodes)
						nodes = append(nodes, trieNode{left: -1, right: -1})
						nodes[cur].right = next
					}
					cur = nodes[cur].right
				}
			}
		}
	}

	nodeCount := uint32(len(nodes))
	var out bytes.Buffer
	writeRec24 := func(v int) {
		var val uint32
		switch {
		case v == -1:
			val = nodeCount
		case v < -1:
			val = nodeCount + 16 + uint32(-(v+2))
		default:
			val = uint32(v)
		}
		out.WriteByte(byte(val >> 16))
		out.WriteByte(byte(val >> 8))
		out.WriteByte(byte(val))
	}
	for _, n := range nodes {
		writeRec24(n.left)
		writeRec24(n.right)
	}
	out.Write(make([]byte, 16))
	out.Write(dataBuf.Bytes())
	out.Write([]byte("\xab\xcd\xefMaxMind.com"))
	encodeVal(&out, map[string]any{
		"binary_format_major_version": uint16(2),
		"binary_format_minor_version": uint16(0),
		"build_epoch":                 uint64(1735000000),
		"database_type":               dbType,
		"description":                 map[string]any{"en": "Offline GeoIP test db"},
		"ip_version":                  uint16(4),
		"languages":                   []any{"en"},
		"node_count":                  nodeCount,
		"record_size":                 uint16(24),
	})
	return out.Bytes()
}

func (e *v2TestEnv) uploadMMDB(mmdbBytes []byte) *http.Response {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "country.mmdb")
	if err != nil {
		e.t.Fatalf("create form file: %v", err)
	}
	if _, err := fw.Write(mmdbBytes); err != nil {
		e.t.Fatalf("write mmdb part: %v", err)
	}
	if err := mw.Close(); err != nil {
		e.t.Fatalf("close multipart: %v", err)
	}

	req, err := http.NewRequest(http.MethodPost, e.server.URL+"/api/v1/admin/geoip/upload", &buf)
	if err != nil {
		e.t.Fatalf("new upload req: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+e.adminToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("upload mmdb: %v", err)
	}
	return resp
}

func TestV2GeoIPBlockingAndCountryTagToggle(t *testing.T) {
	env := setupV2TestEnv(t)

	// 1. Default status: unloaded, geo-blocking OFF, full ISO country catalog returned.
	resp, raw := env.doReq(http.MethodGet, "/api/v1/admin/geoip/status", env.adminToken, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("geoip status: %d %s", resp.StatusCode, string(raw))
	}
	var st geoIPStatusResponse
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("decode geoip status: %v", err)
	}
	if st.Loaded || st.Enabled {
		t.Fatalf("expected geoip unloaded & disabled by default, got loaded=%v enabled=%v", st.Loaded, st.Enabled)
	}
	if len(st.Countries) < 200 {
		t.Fatalf("expected full ISO country list, got %d", len(st.Countries))
	}

	// 2. Upload real offline synthetic MMDB via multipart endpoint.
	mmdb := buildSyntheticMMDB(t, "Tersewire-Test-Country", []gwMMDBEntry{
		{prefix: "198.51.100.0/24", countryISO: "DE"},
		{prefix: "203.0.113.0/24", countryISO: "JP"},
		{prefix: "192.0.2.0/24", countryISO: "US"},
	})
	upResp := env.uploadMMDB(mmdb)
	upBody, _ := io.ReadAll(upResp.Body)
	upResp.Body.Close()
	if upResp.StatusCode != http.StatusOK {
		t.Fatalf("upload mmdb failed (%d): %s", upResp.StatusCode, string(upBody))
	}
	var upSt geoIPStatusResponse
	if err := json.Unmarshal(upBody, &upSt); err != nil {
		t.Fatalf("decode upload status: %v", err)
	}
	if !upSt.Loaded || upSt.DBType != "Tersewire-Test-Country" {
		t.Fatalf("expected loaded MMDB with type Tersewire-Test-Country, got %+v", upSt)
	}

	// 3. Default OFF: request from DE (198.51.100.42) passes through.
	resp, _ = env.doReq(http.MethodGet, "/api/v1/timelines/latest", "", nil, map[string]string{
		"X-Forwarded-For": "198.51.100.42",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 when geo-blocking disabled, got %d", resp.StatusCode)
	}

	// 4. Register user from US (192.0.2.15) to verify Country-of-Origin recording & toggle.
	usUser, usToken := env.registerUser("usperson", "us@example.com", "Password123!", "US Person", map[string]string{
		"X-Forwarded-For": "192.0.2.15",
	})
	if usUser.OriginCountry != "US" {
		t.Fatalf("expected registered user OriginCountry=US, got %q", usUser.OriginCountry)
	}
	_ = env.createPost(usToken, map[string]any{"body": "Hello from the US!"})

	// Country tag defaults to OFF -> hidden on public profile & timeline posts.
	resp, raw = env.doReq(http.MethodGet, "/api/v1/users/usperson", "", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get usperson: %d %s", resp.StatusCode, string(raw))
	}
	var uResp userResponse
	_ = json.Unmarshal(raw, &uResp)
	if uResp.User.OriginCountry != "" {
		t.Fatalf("expected OriginCountry hidden when show_account_country_tag=false, got %q", uResp.User.OriginCountry)
	}

	// Superadmin turns on show_account_country_tag -> now exposed!
	env.patchPolicies(map[string]any{"show_account_country_tag": true})
	resp, raw = env.doReq(http.MethodGet, "/api/v1/users/usperson", "", nil, nil)
	_ = json.Unmarshal(raw, &uResp)
	if uResp.User.OriginCountry != "US" {
		t.Fatalf("expected OriginCountry=US when show_account_country_tag=true, got %q", uResp.User.OriginCountry)
	}

	// 5. Enable GeoIP blocklist (scope: all, countries: [DE]).
	env.patchPolicies(map[string]any{
		"geo_block_enabled":   true,
		"geo_block_mode":      "blocklist",
		"geo_block_scope":     "all",
		"geo_block_countries": []string{"DE"},
	})

	// Test IP endpoint for DE vs loopback.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/admin/geoip/test", env.adminToken, map[string]any{"ip": "198.51.100.42"}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("geoip test DE: %d %s", resp.StatusCode, string(raw))
	}
	var testRes model.GeoIPTestResponse
	_ = json.Unmarshal(raw, &testRes)
	if testRes.CountryCode != "DE" || testRes.Source != geoip.SourceMMDB || !testRes.Blocked {
		t.Fatalf("expected DE mmdb blocked=true, got %+v", testRes)
	}

	resp, raw = env.doReq(http.MethodPost, "/api/v1/admin/geoip/test", env.adminToken, map[string]any{"ip": "127.0.0.1"}, nil)
	_ = json.Unmarshal(raw, &testRes)
	if testRes.Source != geoip.SourcePrivate || testRes.Blocked {
		t.Fatalf("expected loopback private blocked=false, got %+v", testRes)
	}

	// Blocked IP gets 403 GEO_BLOCKED on normal endpoints.
	resp, raw = env.doReq(http.MethodGet, "/api/v1/timelines/latest", "", nil, map[string]string{
		"X-Forwarded-For": "198.51.100.42",
	})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), string(model.ErrCodeGeoBlocked)) {
		t.Fatalf("expected 403 GEO_BLOCKED for DE, got %d %s", resp.StatusCode, string(raw))
	}

	// Non-blocked IP (JP) succeeds.
	resp, _ = env.doReq(http.MethodGet, "/api/v1/timelines/latest", "", nil, map[string]string{
		"X-Forwarded-For": "203.0.113.10",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for JP under DE blocklist, got %d", resp.StatusCode)
	}

	// Exempt routes: /health, /config, and authenticated superadmin /admin/* NEVER locked out!
	for _, exemptPath := range []string{"/api/v1/health", "/api/v1/config", "/api/v1/admin/geoip/status"} {
		tok := ""
		if strings.HasPrefix(exemptPath, "/api/v1/admin/") {
			tok = env.adminToken
		}
		resp, raw = env.doReq(http.MethodGet, exemptPath, tok, nil, map[string]string{
			"X-Forwarded-For": "198.51.100.42",
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected exempt path %s to stay 200 even from blocked DE IP, got %d %s", exemptPath, resp.StatusCode, string(raw))
		}
	}

	// 6. Allowlist mode (only US allowed -> JP blocked, US allowed).
	env.patchPolicies(map[string]any{
		"geo_block_mode":      "allowlist",
		"geo_block_countries": []string{"US"},
	})
	resp, _ = env.doReq(http.MethodGet, "/api/v1/timelines/latest", "", nil, map[string]string{"X-Forwarded-For": "192.0.2.9"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected US allowed under US allowlist, got %d", resp.StatusCode)
	}
	resp, _ = env.doReq(http.MethodGet, "/api/v1/timelines/latest", "", nil, map[string]string{"X-Forwarded-For": "203.0.113.10"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected JP blocked under US allowlist, got %d", resp.StatusCode)
	}

	// 7. Scope = register: reads pass from DE, registration blocked from DE.
	env.patchPolicies(map[string]any{
		"geo_block_mode":      "blocklist",
		"geo_block_scope":     "register",
		"geo_block_countries": []string{"DE"},
	})
	resp, _ = env.doReq(http.MethodGet, "/api/v1/timelines/latest", "", nil, map[string]string{"X-Forwarded-For": "198.51.100.42"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected GET allowed under scope=register, got %d", resp.StatusCode)
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/auth/register", "", map[string]any{
		"handle": "blockedde", "email": "de@example.com", "password": "Password123!", "display_name": "DE",
	}, map[string]string{"X-Forwarded-For": "198.51.100.42"})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), string(model.ErrCodeGeoBlocked)) {
		t.Fatalf("expected register blocked from DE, got %d %s", resp.StatusCode, string(raw))
	}

	// 8. Scope = write + trust header fallback (X-Geo-Country on unmapped public IP 8.8.8.8).
	env.patchPolicies(map[string]any{
		"geo_block_scope":        "write",
		"geo_block_trust_header": true,
	})
	resp, _ = env.doReq(http.MethodGet, "/api/v1/timelines/latest", "", nil, map[string]string{
		"X-Forwarded-For": "8.8.8.8",
		"X-Geo-Country":   "DE",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected GET allowed under scope=write, got %d", resp.StatusCode)
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/posts", usToken, map[string]any{"body": "blocked write"}, map[string]string{
		"X-Forwarded-For": "8.8.8.8",
		"X-Geo-Country":   "DE",
	})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), string(model.ErrCodeGeoBlocked)) {
		t.Fatalf("expected POST blocked via X-Geo-Country under scope=write, got %d %s", resp.StatusCode, string(raw))
	}
}

func TestV2TOTP2FAFlow(t *testing.T) {
	env := setupV2TestEnv(t)
	_, tok := env.registerUser("totpuser", "totp@example.com", "Password123!", "TOTP User", nil)

	// 1. Begin 2FA setup.
	resp, raw := env.doReq(http.MethodPost, "/api/v1/auth/2fa/setup", tok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("2fa setup: %d %s", resp.StatusCode, string(raw))
	}
	var setupRes model.TOTPSetupResponse
	if err := json.Unmarshal(raw, &setupRes); err != nil {
		t.Fatalf("decode 2fa setup: %v", err)
	}
	if setupRes.Secret == "" || !strings.HasPrefix(setupRes.ProvisioningURI, "otpauth://totp/") || !strings.HasPrefix(setupRes.QRDataURI, "data:image/png;base64,") {
		t.Fatalf("unexpected 2fa setup payload: %+v", setupRes)
	}

	// 2. Confirm 2FA with live generated code -> receives 8 recovery codes.
	code, err := totp.GenerateCode(setupRes.Secret, time.Now().UTC())
	if err != nil {
		t.Fatalf("GenerateCode: %v", err)
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/auth/2fa/confirm", tok, map[string]any{"code": code}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("2fa confirm: %d %s", resp.StatusCode, string(raw))
	}
	var confRes confirm2FAResponse
	_ = json.Unmarshal(raw, &confRes)
	if len(confRes.RecoveryCodes) != 8 {
		t.Fatalf("expected 8 recovery codes, got %d", len(confRes.RecoveryCodes))
	}

	// 3. Login returns requires_2fa=true + challenge_token with NO session cookie.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"identifier": "totpuser",
		"password":   "Password123!",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login with 2fa: %d %s", resp.StatusCode, string(raw))
	}
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookieName && c.Value != "" {
			t.Fatalf("expected no session cookie before 2FA verification")
		}
	}
	var chall twoFactorChallengeResponse
	_ = json.Unmarshal(raw, &chall)
	if !chall.Requires2FA || chall.ChallengeToken == "" {
		t.Fatalf("expected requires_2fa challenge, got %+v", chall)
	}

	// 4. Invalid code rejected with 401 INVALID_TOTP.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/auth/2fa/verify", "", map[string]any{
		"challenge_token": chall.ChallengeToken,
		"code":            "000000",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(raw), string(model.ErrCodeInvalidTOTP)) {
		t.Fatalf("expected 401 INVALID_TOTP, got %d %s", resp.StatusCode, string(raw))
	}

	// 5. Valid recovery code completes login and sets session cookie.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/auth/2fa/verify", "", map[string]any{
		"challenge_token": chall.ChallengeToken,
		"code":            confRes.RecoveryCodes[0],
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("2fa verify: %d %s", resp.StatusCode, string(raw))
	}
	var authOut authResponse
	_ = json.Unmarshal(raw, &authOut)
	if authOut.Token == "" || authOut.User == nil || !authOut.User.TOTPEnabled {
		t.Fatalf("expected verified user & token, got %+v", authOut)
	}

	// 6. Replaying the confirmation TOTP step is rejected; advancing to the next step (+30s) disables 2FA -> 204.
	replayResp, _ := env.doReq(http.MethodPost, "/api/v1/auth/2fa/disable", authOut.Token, map[string]any{
		"password": "Password123!",
		"code":     code,
	}, nil)
	if replayResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when replaying already-used TOTP step on 2fa disable, got %d", replayResp.StatusCode)
	}
	code2, _ := totp.GenerateCode(setupRes.Secret, time.Now().UTC().Add(30*time.Second))
	resp, raw = env.doReq(http.MethodPost, "/api/v1/auth/2fa/disable", authOut.Token, map[string]any{
		"password": "Password123!",
		"code":     code2,
	}, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("2fa disable: %d %s", resp.StatusCode, string(raw))
	}

	resp, raw = env.doReq(http.MethodPost, "/api/v1/auth/login", "", map[string]any{
		"identifier": "totpuser",
		"password":   "Password123!",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login after disable: %d %s", resp.StatusCode, string(raw))
	}
	var directAuth authResponse
	_ = json.Unmarshal(raw, &directAuth)
	if directAuth.Token == "" {
		t.Fatalf("expected direct login token after disabling 2FA, got %s", string(raw))
	}
}

func TestV2ProtectedAccountsFollowRequestsAndPinning(t *testing.T) {
	env := setupV2TestEnv(t)
	_, aliceTok := env.registerUser("alice_priv", "alicep@example.com", "Password123!", "Alice Priv", nil)
	_, bobTok := env.registerUser("bob_req", "bobr@example.com", "Password123!", "Bob Req", nil)
	_, carolTok := env.registerUser("carol_dec", "carold@example.com", "Password123!", "Carol Dec", nil)

	// Alice protects her account and sets dm_policy & auto_delete_days.
	resp, raw := env.doReq(http.MethodPatch, "/api/v1/users/me/settings", aliceTok, map[string]any{
		"is_protected":     true,
		"dm_policy":        "following",
		"auto_delete_days": 90,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update settings: %d %s", resp.StatusCode, string(raw))
	}
	var uResp userResponse
	_ = json.Unmarshal(raw, &uResp)
	if !uResp.User.IsProtected || uResp.User.DMPolicy != "following" || uResp.User.AutoDeleteDays != 90 {
		t.Fatalf("unexpected settings: %+v", uResp.User)
	}

	// Alice publishes two posts and pins the older one.
	p1 := env.createPost(aliceTok, map[string]any{"body": "Older pinned post"})
	p2 := env.createPost(aliceTok, map[string]any{"body": "Newer chronological post"})

	resp, raw = env.doReq(http.MethodPost, fmt.Sprintf("/api/v1/posts/%d/pin", p1.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pin post: %d %s", resp.StatusCode, string(raw))
	}

	// Non-follower Bob sees empty items on Alice's profile posts.
	resp, raw = env.doReq(http.MethodGet, "/api/v1/users/alice_priv/posts", bobTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("non-follower user posts: %d %s", resp.StatusCode, string(raw))
	}
	var emptyPage model.CursorPage[model.Post]
	_ = json.Unmarshal(raw, &emptyPage)
	if len(emptyPage.Items) != 0 {
		t.Fatalf("expected 0 visible posts for non-follower of protected account, got %d", len(emptyPage.Items))
	}

	// Bob & Carol request to follow Alice.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/users/alice_priv/follow", bobTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("follow protected: %d %s", resp.StatusCode, string(raw))
	}
	var fResp followResponse
	_ = json.Unmarshal(raw, &fResp)
	if fResp.Following || !fResp.Requested {
		t.Fatalf("expected following=false requested=true, got %+v", fResp)
	}
	resp, _ = env.doReq(http.MethodPost, "/api/v1/users/alice_priv/follow", carolTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("carol follow protected: %d", resp.StatusCode)
	}

	// Alice lists follow requests -> sees Bob and Carol hydrated.
	resp, raw = env.doReq(http.MethodGet, "/api/v1/follow-requests", aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list follow requests: %d %s", resp.StatusCode, string(raw))
	}
	var reqsResp followRequestsResponse
	_ = json.Unmarshal(raw, &reqsResp)
	if len(reqsResp.Requests) != 2 || reqsResp.Requests[0].Requester == nil {
		t.Fatalf("expected 2 hydrated follow requests, got %+v", reqsResp.Requests)
	}

	// Alice approves Bob and declines Carol.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/follow-requests/bob_req/approve", aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve bob: %d %s", resp.StatusCode, string(raw))
	}
	resp, _ = env.doReq(http.MethodDelete, "/api/v1/follow-requests/carol_dec", aliceTok, nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("decline carol: %d", resp.StatusCode)
	}

	// Approved follower Bob sees Alice's posts with p1 pinned FIRST and deduplicated!
	resp, raw = env.doReq(http.MethodGet, "/api/v1/users/alice_priv/posts", bobTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("follower user posts: %d %s", resp.StatusCode, string(raw))
	}
	var bobPage model.CursorPage[model.Post]
	_ = json.Unmarshal(raw, &bobPage)
	if len(bobPage.Items) != 2 {
		t.Fatalf("expected 2 deduplicated posts, got %d", len(bobPage.Items))
	}
	if bobPage.Items[0].ID != p1.ID || !bobPage.Items[0].IsPinned || bobPage.Items[1].ID != p2.ID {
		t.Fatalf("expected pinned p1 first then p2, got [0]=%d(pinned=%v) [1]=%d", bobPage.Items[0].ID, bobPage.Items[0].IsPinned, bobPage.Items[1].ID)
	}

	// Unpin post -> 204, order returns to pure reverse-chronological (p2 first).
	resp, _ = env.doReq(http.MethodDelete, fmt.Sprintf("/api/v1/posts/%d/pin", p1.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("unpin post: %d", resp.StatusCode)
	}
	resp, raw = env.doReq(http.MethodGet, "/api/v1/users/alice_priv/posts", bobTok, nil, nil)
	_ = json.Unmarshal(raw, &bobPage)
	if len(bobPage.Items) != 2 || bobPage.Items[0].ID != p2.ID {
		t.Fatalf("expected p2 first after unpin, got %+v", bobPage.Items)
	}
}

func TestV2PostEditsHistoryAndPolls(t *testing.T) {
	env := setupV2TestEnv(t)
	_, aliceTok := env.registerUser("alice_ed", "alicee@example.com", "Password123!", "Alice Ed", nil)
	_, bobTok := env.registerUser("bob_poll", "bobp@example.com", "Password123!", "Bob Poll", nil)

	// 1. Edit post + view edit history.
	post := env.createPost(aliceTok, map[string]any{"body": "Original draft text #v1"})
	resp, raw := env.doReq(http.MethodPatch, fmt.Sprintf("/api/v1/posts/%d", post.ID), aliceTok, map[string]any{
		"body": "Edited crisp text #v2",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("edit post: %d %s", resp.StatusCode, string(raw))
	}
	var edited postResponse
	_ = json.Unmarshal(raw, &edited)
	if edited.Post.Body != "Edited crisp text #v2" || edited.Post.EditCount != 1 || edited.Post.EditedAt == nil {
		t.Fatalf("unexpected edited post: %+v", edited.Post)
	}

	resp, raw = env.doReq(http.MethodGet, fmt.Sprintf("/api/v1/posts/%d/history", post.ID), bobTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post history: %d %s", resp.StatusCode, string(raw))
	}
	var hist postHistoryResponse
	_ = json.Unmarshal(raw, &hist)
	if len(hist.Edits) != 1 || hist.Edits[0].PreviousBody != "Original draft text #v1" {
		t.Fatalf("unexpected edit history: %+v", hist.Edits)
	}

	// 2. Native poll create + vote.
	pollPost := env.createPost(aliceTok, map[string]any{
		"body": "Best systems language?",
		"poll": map[string]any{
			"options":      []string{"Go", "Rust", "Zig"},
			"duration_min": 1440,
		},
	})
	if pollPost.Poll == nil || len(pollPost.Poll.Options) != 3 {
		t.Fatalf("expected 3 poll options, got %+v", pollPost.Poll)
	}

	resp, raw = env.doReq(http.MethodPost, fmt.Sprintf("/api/v1/posts/%d/poll/vote", pollPost.ID), bobTok, map[string]any{
		"option_position": 0,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("vote poll: %d %s", resp.StatusCode, string(raw))
	}
	var pRes pollResponse
	_ = json.Unmarshal(raw, &pRes)
	if pRes.Poll == nil || pRes.Poll.TotalVotes != 1 || pRes.Poll.ViewerVote == nil || *pRes.Poll.ViewerVote != 0 {
		t.Fatalf("unexpected voted poll: %+v", pRes.Poll)
	}
}

func TestV2PowerFeaturesDMsRSSAndExport(t *testing.T) {
	env := setupV2TestEnv(t)
	_, aliceTok := env.registerUser("alice_pwr", "alicepwr@example.com", "Password123!", "Alice Power", nil)
	_, bobTok := env.registerUser("bob_pwr", "bobpwr@example.com", "Password123!", "Bob Power", nil)
	_, carolTok := env.registerUser("carol_pwr", "carolpwr@example.com", "Password123!", "Carol Power", nil)

	// Bob posts two posts: one with a muted word ("spoiler") and one clean with hashtag #golang.
	pSpoiler := env.createPost(bobTok, map[string]any{"body": "Major movie spoiler alert"})
	pClean := env.createPost(bobTok, map[string]any{"body": "Self-hosted #golang microblogging rocks"})

	// 1. Muted Words filtering on timelines.
	resp, raw := env.doReq(http.MethodPost, "/api/v1/me/muted-words", aliceTok, map[string]any{
		"phrase":         "spoiler",
		"match_mode":     "contains",
		"scope":          "timelines",
		"duration_hours": 24,
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("add muted word: %d %s", resp.StatusCode, string(raw))
	}
	var mwRes mutedWordResponse
	_ = json.Unmarshal(raw, &mwRes)

	resp, raw = env.doReq(http.MethodGet, "/api/v1/timelines/latest", aliceTok, nil, nil)
	var latestPage model.CursorPage[model.Post]
	_ = json.Unmarshal(raw, &latestPage)
	for _, it := range latestPage.Items {
		if it.ID == pSpoiler.ID {
			t.Fatalf("expected post containing muted word 'spoiler' to be filtered out of latest timeline")
		}
	}

	// 2. Bookmark Folders + Searchable Bookmarks.
	resp, _ = env.doReq(http.MethodPost, fmt.Sprintf("/api/v1/posts/%d/bookmark", pClean.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bookmark pClean: %d", resp.StatusCode)
	}
	resp, _ = env.doReq(http.MethodPost, fmt.Sprintf("/api/v1/posts/%d/bookmark", pSpoiler.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bookmark pSpoiler: %d", resp.StatusCode)
	}

	resp, raw = env.doReq(http.MethodPost, "/api/v1/bookmark-folders", aliceTok, map[string]any{"name": "Tech"}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create folder: %d %s", resp.StatusCode, string(raw))
	}
	var fRes bookmarkFolderResponse
	_ = json.Unmarshal(raw, &fRes)

	resp, raw = env.doReq(http.MethodPatch, fmt.Sprintf("/api/v1/bookmark-folders/%d", fRes.Folder.ID), aliceTok, map[string]any{"name": "Go Reading"}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rename folder: %d %s", resp.StatusCode, string(raw))
	}

	resp, _ = env.doReq(http.MethodPatch, fmt.Sprintf("/api/v1/bookmarks/%d", pClean.ID), aliceTok, map[string]any{
		"folder_id": strconv.FormatInt(fRes.Folder.ID, 10),
	}, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("assign bookmark folder: %d", resp.StatusCode)
	}

	resp, raw = env.doReq(http.MethodGet, fmt.Sprintf("/api/v1/bookmarks?folder_id=%d&q=golang", fRes.Folder.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("search bookmarks: %d %s", resp.StatusCode, string(raw))
	}
	var bmPage model.CursorPage[model.Post]
	_ = json.Unmarshal(raw, &bmPage)
	if len(bmPage.Items) != 1 || bmPage.Items[0].ID != pClean.ID {
		t.Fatalf("expected 1 matching bookmark pClean, got %+v", bmPage.Items)
	}

	// 3. Drafts & Scheduled Posts CRUD.
	sched := time.Now().UTC().Add(2 * time.Hour)
	resp, raw = env.doReq(http.MethodPost, "/api/v1/drafts", aliceTok, map[string]any{
		"body":         "Scheduled post draft",
		"scheduled_at": sched,
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create draft: %d %s", resp.StatusCode, string(raw))
	}
	var drRes draftResponse
	_ = json.Unmarshal(raw, &drRes)

	resp, raw = env.doReq(http.MethodPatch, fmt.Sprintf("/api/v1/drafts/%d", drRes.Draft.ID), aliceTok, map[string]any{
		"body": "Updated draft body",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update draft: %d %s", resp.StatusCode, string(raw))
	}

	resp, raw = env.doReq(http.MethodGet, "/api/v1/drafts", aliceTok, nil, nil)
	var drList draftsResponse
	_ = json.Unmarshal(raw, &drList)
	if len(drList.Drafts) != 1 || drList.Drafts[0].Body != "Updated draft body" {
		t.Fatalf("unexpected drafts list: %+v", drList.Drafts)
	}

	resp, _ = env.doReq(http.MethodDelete, fmt.Sprintf("/api/v1/drafts/%d", drRes.Draft.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete draft: %d", resp.StatusCode)
	}

	// 4. Chronological Lists + Pin + List Timeline (also respects muted words!).
	resp, raw = env.doReq(http.MethodPost, "/api/v1/lists", aliceTok, map[string]any{
		"name":        "Core Devs",
		"description": "Systems engineers",
		"is_private":  false,
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create list: %d %s", resp.StatusCode, string(raw))
	}
	var listRes listResponse
	_ = json.Unmarshal(raw, &listRes)

	resp, _ = env.doReq(http.MethodPost, fmt.Sprintf("/api/v1/lists/%d/members/bob_pwr", listRes.List.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("add list member: %d", resp.StatusCode)
	}
	resp, _ = env.doReq(http.MethodPost, fmt.Sprintf("/api/v1/lists/%d/pin", listRes.List.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("pin list: %d", resp.StatusCode)
	}

	resp, raw = env.doReq(http.MethodGet, "/api/v1/lists/pinned", aliceTok, nil, nil)
	var pinnedLists listsResponse
	_ = json.Unmarshal(raw, &pinnedLists)
	if len(pinnedLists.Lists) != 1 || pinnedLists.Lists[0].ID != listRes.List.ID {
		t.Fatalf("expected 1 pinned list, got %+v", pinnedLists.Lists)
	}

	resp, raw = env.doReq(http.MethodGet, fmt.Sprintf("/api/v1/lists/%d/timeline", listRes.List.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list timeline: %d %s", resp.StatusCode, string(raw))
	}
	var listTL model.CursorPage[model.Post]
	_ = json.Unmarshal(raw, &listTL)
	if len(listTL.Items) != 1 || listTL.Items[0].ID != pClean.ID {
		t.Fatalf("expected list timeline with pClean (and pSpoiler muted), got %+v", listTL.Items)
	}

	// 5. Starter Pack + Follow-All.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/starter-packs", aliceTok, map[string]any{
		"name":           "Go Builders",
		"description":    "People shipping Go",
		"member_handles": []string{"bob_pwr", "carol_pwr"},
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create starter pack: %d %s", resp.StatusCode, string(raw))
	}
	var spRes starterPackResponse
	_ = json.Unmarshal(raw, &spRes)
	if spRes.StarterPack.Slug == "" || len(spRes.StarterPack.Members) != 2 {
		t.Fatalf("unexpected starter pack: %+v", spRes.StarterPack)
	}

	resp, raw = env.doReq(http.MethodPost, fmt.Sprintf("/api/v1/starter-packs/%s/follow-all", spRes.StarterPack.Slug), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("follow-all starter pack: %d %s", resp.StatusCode, string(raw))
	}
	var faRes followAllStarterPackResponse
	_ = json.Unmarshal(raw, &faRes)
	if faRes.Followed != 2 || faRes.Requested != 0 {
		t.Fatalf("expected followed=2 requested=0, got %+v", faRes)
	}

	// 6. Timeline Read-Position Marker.
	resp, raw = env.doReq(http.MethodGet, "/api/v1/timelines/marker?feed=following", aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get unset marker: %d %s", resp.StatusCode, string(raw))
	}
	var mkRes timelineMarkerResponse
	_ = json.Unmarshal(raw, &mkRes)
	if mkRes.Marker != nil {
		t.Fatalf("expected nil marker initially, got %+v", mkRes.Marker)
	}

	resp, raw = env.doReq(http.MethodPut, "/api/v1/timelines/marker", aliceTok, map[string]any{
		"feed_key":          "following",
		"last_read_post_id": strconv.FormatInt(pClean.ID, 10),
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put marker: %d %s", resp.StatusCode, string(raw))
	}
	_ = json.Unmarshal(raw, &mkRes)
	if mkRes.Marker == nil || mkRes.Marker.LastReadPostID != pClean.ID {
		t.Fatalf("unexpected saved marker: %+v", mkRes.Marker)
	}

	// 7. Private 1:1 Direct Messages.
	resp, raw = env.doReq(http.MethodPost, "/api/v1/dms/with/bob_pwr", aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("open DM: %d %s", resp.StatusCode, string(raw))
	}
	var convRes dmConversationResponse
	_ = json.Unmarshal(raw, &convRes)

	resp, raw = env.doReq(http.MethodPost, fmt.Sprintf("/api/v1/dms/%d/messages", convRes.Conversation.ID), aliceTok, map[string]any{
		"body": "Hey Bob, private check-in!",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send DM: %d %s", resp.StatusCode, string(raw))
	}
	var dmMsg dmMessageResponse
	_ = json.Unmarshal(raw, &dmMsg)

	resp, raw = env.doReq(http.MethodGet, "/api/v1/dms", bobTok, nil, nil)
	var convList dmConversationsResponse
	_ = json.Unmarshal(raw, &convList)
	if convList.UnreadCount != 1 || len(convList.Conversations) != 1 {
		t.Fatalf("expected 1 unread DM for Bob, got %+v", convList)
	}

	resp, _ = env.doReq(http.MethodPost, fmt.Sprintf("/api/v1/dms/%d/read", convRes.Conversation.ID), bobTok, map[string]any{
		"last_message_id": strconv.FormatInt(dmMsg.Message.ID, 10),
	}, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("mark DM read: %d", resp.StatusCode)
	}
	resp, raw = env.doReq(http.MethodGet, "/api/v1/dms", bobTok, nil, nil)
	_ = json.Unmarshal(raw, &convList)
	if convList.UnreadCount != 0 {
		t.Fatalf("expected 0 unread DMs after MarkRead, got %d", convList.UnreadCount)
	}

	// Carol sets dm_policy="nobody" -> 403 DM_DISABLED.
	resp, _ = env.doReq(http.MethodPatch, "/api/v1/users/me/settings", carolTok, map[string]any{"dm_policy": "nobody"}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("carol dm_policy: %d", resp.StatusCode)
	}
	resp, raw = env.doReq(http.MethodPost, "/api/v1/dms/with/carol_pwr", aliceTok, nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), string(model.ErrCodeDMDisabled)) {
		t.Fatalf("expected 403 DM_DISABLED for carol, got %d %s", resp.StatusCode, string(raw))
	}

	// 8. Native RSS 2.0 XML Feeds (user .xml, .rss shortcut, tag .xml, list .xml) + SPA non-shadowing.
	rssPaths := []string{
		"/rss/users/bob_pwr.xml",
		"/bob_pwr.rss",
		"/rss/tags/golang.xml",
		fmt.Sprintf("/rss/lists/%d.xml", listRes.List.ID),
	}
	for _, rp := range rssPaths {
		resp, raw = env.doReq(http.MethodGet, rp, "", nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("RSS %s: %d %s", rp, resp.StatusCode, string(raw))
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/rss+xml") {
			t.Fatalf("RSS %s unexpected Content-Type: %q", rp, ct)
		}
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "max-age=120") {
			t.Fatalf("RSS %s unexpected Cache-Control: %q", rp, cc)
		}
		var doc struct {
			XMLName xml.Name `xml:"rss"`
			Version string   `xml:"version,attr"`
			Channel struct {
				Title string `xml:"title"`
				Items []struct {
					Description string `xml:"description"`
				} `xml:"item"`
			} `xml:"channel"`
		}
		if err := xml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("RSS %s invalid XML: %v\n%s", rp, err, string(raw))
		}
		if doc.Version != "2.0" || len(doc.Channel.Items) == 0 {
			t.Fatalf("RSS %s expected version 2.0 with items, got version=%q items=%d", rp, doc.Version, len(doc.Channel.Items))
		}
	}

	// SPA profile route /bob_pwr still serves index.html cleanly!
	resp, raw = env.doReq(http.MethodGet, "/bob_pwr", "", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "Tersewire v2 SPA") {
		t.Fatalf("expected SPA index.html for /bob_pwr, got %d %s", resp.StatusCode, string(raw))
	}

	// 9. Self-service Portable JSON Account Export.
	resp, raw = env.doReq(http.MethodGet, "/api/v1/me/export", aliceTok, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("account export: %d %s", resp.StatusCode, string(raw))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, `tersewire-export.json`) {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}
	var exp model.AccountExport
	if err := json.Unmarshal(raw, &exp); err != nil {
		t.Fatalf("decode account export: %v", err)
	}
	if exp.User == nil || exp.User.Handle != "alice_pwr" || len(exp.Following) != 2 || len(exp.Bookmarks) != 2 {
		t.Fatalf("unexpected account export summary: user=%+v following=%d bookmarks=%d", exp.User, len(exp.Following), len(exp.Bookmarks))
	}
	if strings.Contains(string(raw), "password_hash") || strings.Contains(string(raw), "totp_secret") {
		t.Fatalf("account export leaked sensitive secret fields")
	}

	// Clean up muted word & starter pack.
	resp, _ = env.doReq(http.MethodDelete, fmt.Sprintf("/api/v1/me/muted-words/%d", mwRes.MutedWord.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete muted word: %d", resp.StatusCode)
	}
	resp, _ = env.doReq(http.MethodDelete, fmt.Sprintf("/api/v1/starter-packs/%d", spRes.StarterPack.ID), aliceTok, nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete starter pack: %d", resp.StatusCode)
	}
}
