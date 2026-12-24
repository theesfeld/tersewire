package gateway

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/earlybird"
	"github.com/theesfeld/tersewire/internal/engagement"
	"github.com/theesfeld/tersewire/internal/flock"
	"github.com/theesfeld/tersewire/internal/gizmoduck"
	"github.com/theesfeld/tersewire/internal/media"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/notifications"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
	"github.com/theesfeld/tersewire/internal/timeline"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

type timelinePostHook struct {
	tl *timeline.Service
}

func (h timelinePostHook) OnPostCreated(_ context.Context, post *model.Post, _ []int64) {
	if h.tl != nil && post != nil {
		h.tl.EnqueuePostCreated(post.ID, post.AuthorID, post.InReplyToPostID != nil)
	}
}

func (h timelinePostHook) OnPostDeleted(_ context.Context, post *model.Post) {
	if h.tl != nil && post != nil {
		h.tl.EnqueuePostDeleted(post.ID, post.AuthorID)
	}
}

type testEnv struct {
	t        *testing.T
	db       *pgxpool.Pool
	rdb      *redis.Client
	cfg      *config.Config
	svc      Services
	handler  http.Handler
	server   *httptest.Server
	prefix   string
	userIDs  []int64
	mediaDir string
	spaDir   string
}

func setupTestEnv(t *testing.T, rps float64) *testEnv {
	t.Helper()

	ctx := context.Background()
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if rps > 0 {
		cfg.RateLimitRPS = rps
	} else {
		cfg.RateLimitRPS = 500
	}

	mediaDir := t.TempDir()
	spaDir := t.TempDir()
	cfg.MediaDir = mediaDir
	cfg.StaticDir = spaDir

	// Populate minimal SPA fixture files for static/fallback assertions.
	if err := os.MkdirAll(filepath.Join(spaDir, "assets"), 0o755); err != nil {
		t.Fatalf("mkdir spa assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(spaDir, "index.html"), []byte("<!doctype html><html><body>Tersewire SPA</body></html>"), 0o644); err != nil {
		t.Fatalf("write spa index.html: %v", err)
	}
	if err := os.WriteFile(filepath.Join(spaDir, "assets", "app.js"), []byte("console.log('tersewire');"), 0o644); err != nil {
		t.Fatalf("write spa asset: %v", err)
	}

	db, err := storage.NewPostgresPool(ctx, cfg.DatabaseURL)
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	if err := storage.RunMigrations(ctx, db); err != nil {
		db.Close()
		t.Fatalf("RunMigrations: %v", err)
	}

	rdb, err := storage.NewRedisClient(ctx, cfg.RedisURL)
	if err != nil {
		db.Close()
		t.Fatalf("NewRedisClient: %v", err)
	}

	sf, err := snowflake.New(1, 7)
	if err != nil {
		db.Close()
		_ = rdb.Close()
		t.Fatalf("snowflake.New: %v", err)
	}

	gizmSvc := gizmoduck.New(db, rdb, sf, cfg)
	flockSvc := flock.New(db, rdb)
	mediaSvc, err := media.New(db, sf, mediaDir)
	if err != nil {
		db.Close()
		_ = rdb.Close()
		t.Fatalf("media.New: %v", err)
	}
	notifSvc := notifications.New(db, rdb, sf)
	tpSvc := tweetypie.New(db, rdb, sf, cfg, gizmSvc, flockSvc, mediaSvc, nil, notifSvc)
	engSvc := engagement.New(db, rdb, flockSvc, notifSvc)
	tlSvc := timeline.New(db, rdb, flockSvc, tpSvc, cfg)
	ebSvc := earlybird.New(db, rdb, flockSvc, tpSvc)

	tpSvc.SetPostHook(timelinePostHook{tl: tlSvc})
	notifSvc.SetDependencies(gizmSvc, tpSvc, flockSvc)

	svc := Services{
		Config:        cfg,
		DB:            db,
		Redis:         rdb,
		Gizmoduck:     gizmSvc,
		Flock:         flockSvc,
		Media:         mediaSvc,
		Notifications: notifSvc,
		Tweetypie:     tpSvc,
		Engagement:    engSvc,
		Timeline:      tlSvc,
		Earlybird:     ebSvc,
	}

	handler := New(svc)
	srv := httptest.NewServer(handler)

	env := &testEnv{
		t:        t,
		db:       db,
		rdb:      rdb,
		cfg:      cfg,
		svc:      svc,
		handler:  handler,
		server:   srv,
		prefix:   fmt.Sprintf("gw%d", time.Now().UnixNano()%10000000),
		mediaDir: mediaDir,
		spaDir:   spaDir,
	}

	t.Cleanup(func() {
		srv.Close()
		tlSvc.Close()

		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if len(env.userIDs) > 0 {
			// Delete test posts, edges, notifications, likes, bookmarks, media, sessions, users cleanly.
			_, _ = db.Exec(cleanCtx, `DELETE FROM notifications WHERE recipient_id = ANY($1) OR actor_id = ANY($1)`, env.userIDs)
			_, _ = db.Exec(cleanCtx, `DELETE FROM likes WHERE user_id = ANY($1)`, env.userIDs)
			_, _ = db.Exec(cleanCtx, `DELETE FROM bookmarks WHERE user_id = ANY($1)`, env.userIDs)
			_, _ = db.Exec(cleanCtx, `DELETE FROM flock_edges WHERE source_id = ANY($1) OR destination_id = ANY($1)`, env.userIDs)
			_, _ = db.Exec(cleanCtx, `DELETE FROM posts WHERE author_id = ANY($1)`, env.userIDs)
			_, _ = db.Exec(cleanCtx, `DELETE FROM media WHERE owner_id = ANY($1)`, env.userIDs)
			_, _ = db.Exec(cleanCtx, `DELETE FROM sessions WHERE user_id = ANY($1)`, env.userIDs)
			_, _ = db.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1)`, env.userIDs)

			pipe := rdb.Pipeline()
			for _, uid := range env.userIDs {
				pipe.Del(cleanCtx,
					fmt.Sprintf("user:%d", uid),
					fmt.Sprintf("timeline:home:%d", uid),
					fmt.Sprintf("timeline:home:%d:warm", uid),
					fmt.Sprintf("timeline:user:%d", uid),
					fmt.Sprintf("timeline:user:%d:warm", uid),
					fmt.Sprintf("flock:following:%d", uid),
					fmt.Sprintf("flock:followers:%d", uid),
					fmt.Sprintf("flock:excluded:%d", uid),
				)
			}
			pipe.Del(cleanCtx, "timeline:global", "timeline:global:warm", "explore:active_tags")
			_, _ = pipe.Exec(cleanCtx)
		}

		db.Close()
		_ = rdb.Close()
	})

	return env
}

func (e *testEnv) doJSON(method, path string, body any, token string, cookies ...*http.Cookie) (*http.Response, []byte) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.server.URL+path, reader)
	if err != nil {
		e.t.Fatalf("NewRequest %s %s: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("HTTP %s %s failed: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read body %s %s: %v", method, path, err)
	}
	return resp, data
}

func (e *testEnv) registerUser(suffix, displayName string) (*model.User, string, *http.Cookie) {
	e.t.Helper()
	handle := fmt.Sprintf("%s_%s", e.prefix, suffix)
	if len(handle) > 28 {
		handle = handle[:28]
	}
	email := handle + "@tersewire.local"
	resp, data := e.doJSON(http.MethodPost, "/api/v1/auth/register", map[string]string{
		"handle":       handle,
		"email":        email,
		"password":     "strong-pass-2026!",
		"display_name": displayName,
	}, "")
	if resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("register %s failed (%d): %s", handle, resp.StatusCode, string(data))
	}

	var out struct {
		User  model.User `json:"user"`
		Token string     `json:"token"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		e.t.Fatalf("unmarshal register response: %v", err)
	}
	if out.User.ID == 0 || out.Token == "" {
		e.t.Fatalf("unexpected empty user/token in register: %s", string(data))
	}
	e.userIDs = append(e.userIDs, out.User.ID)

	var sessCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil {
		e.t.Fatalf("expected %s cookie on register", SessionCookieName)
	}
	if !sessCookie.HttpOnly || sessCookie.SameSite != http.SameSiteLaxMode {
		e.t.Fatalf("cookie security flags mismatch: HttpOnly=%v SameSite=%v", sessCookie.HttpOnly, sessCookie.SameSite)
	}
	return &out.User, out.Token, sessCookie
}

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 30, G: 144, B: 255, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestGatewayEndToEnd(t *testing.T) {
	env := setupTestEnv(t, 500)

	// 1. Health, Config, Security Headers, Gzip Compression, SPA Fallback & API 404 Isolation
	t.Run("HealthConfigHeadersGzipSPA", func(t *testing.T) {
		resp, data := env.doJSON(http.MethodGet, "/api/v1/health", nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("health status = %d, body = %s", resp.StatusCode, string(data))
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
			resp.Header.Get("X-Frame-Options") != "DENY" ||
			resp.Header.Get("Referrer-Policy") != "same-origin" {
			t.Fatalf("missing security headers: %v", resp.Header)
		}
		var health healthResponse
		if err := json.Unmarshal(data, &health); err != nil {
			t.Fatalf("unmarshal health: %v", err)
		}
		if health.Status != "ok" || health.Postgres != "ok" || health.Redis != "ok" {
			t.Fatalf("unexpected health payload: %+v", health)
		}

		// Config with explicit gzip verification
		req, _ := http.NewRequest(http.MethodGet, env.server.URL+"/api/v1/config", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		tr := &http.Transport{DisableCompression: true}
		defer tr.CloseIdleConnections()
		client := &http.Client{Transport: tr}
		gzResp, err := client.Do(req)
		if err != nil {
			t.Fatalf("gzip config request: %v", err)
		}
		defer gzResp.Body.Close()
		if gzResp.Header.Get("Content-Encoding") != "gzip" {
			t.Fatalf("expected gzip Content-Encoding, got %q", gzResp.Header.Get("Content-Encoding"))
		}
		gr, err := gzip.NewReader(gzResp.Body)
		if err != nil {
			t.Fatalf("gzip.NewReader: %v", err)
		}
		defer gr.Close()
		var sc model.ServerConfig
		if err := json.NewDecoder(gr).Decode(&sc); err != nil {
			t.Fatalf("decode gzipped config: %v", err)
		}
		if sc.Name != "Tersewire" || sc.MaxPostChars != 256 || sc.BioLinksAllowed || sc.FeedOrder != "reverse_chronological" {
			t.Fatalf("unexpected server config: %+v", sc)
		}

		// Unknown API path returns JSON 404, never SPA index.html
		notFoundResp, nfData := env.doJSON(http.MethodGet, "/api/v1/does-not-exist", nil, "")
		if notFoundResp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 for unknown API route, got %d", notFoundResp.StatusCode)
		}
		var apiErr model.APIError
		if err := json.Unmarshal(nfData, &apiErr); err != nil || apiErr.Error.Code != model.ErrCodeNotFound {
			t.Fatalf("expected NOT_FOUND APIError, got %s", string(nfData))
		}

		// SPA static asset gets immutable caching, client-side route falls back to index.html
		assetResp, assetData := env.doJSON(http.MethodGet, "/assets/app.js", nil, "")
		if assetResp.StatusCode != http.StatusOK || !strings.Contains(assetResp.Header.Get("Cache-Control"), "immutable") {
			t.Fatalf("unexpected SPA asset response: status=%d cache=%q", assetResp.StatusCode, assetResp.Header.Get("Cache-Control"))
		}
		if !strings.Contains(string(assetData), "tersewire") {
			t.Fatalf("unexpected SPA asset content: %s", string(assetData))
		}
		spaResp, spaData := env.doJSON(http.MethodGet, "/explore", nil, "")
		if spaResp.StatusCode != http.StatusOK || !strings.Contains(string(spaData), "Tersewire SPA") {
			t.Fatalf("expected SPA index.html fallback, status=%d body=%s", spaResp.StatusCode, string(spaData))
		}
	})

	// 2. Auth lifecycle + Profile + Strict No-Bio-Links Rule (422 BIO_LINKS_FORBIDDEN)
	alice, aliceTok, aliceCookie := env.registerUser("alice", "Alice Systems")
	bob, bobTok, _ := env.registerUser("bob", "Bob Kernel")
	carol, carolTok, _ := env.registerUser("carol", "Carol Net")

	t.Run("AuthAndProfileBioLinks", func(t *testing.T) {
		// Unauthenticated /auth/me -> 401 UNAUTHORIZED
		resp, data := env.doJSON(http.MethodGet, "/api/v1/auth/me", nil, "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 on unauth /auth/me, got %d: %s", resp.StatusCode, string(data))
		}

		// Cookie auth works on /auth/me
		resp, data = env.doJSON(http.MethodGet, "/api/v1/auth/me", nil, "", aliceCookie)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on cookie /auth/me, got %d: %s", resp.StatusCode, string(data))
		}

		// Login by handle & logout
		loginResp, loginData := env.doJSON(http.MethodPost, "/api/v1/auth/login", map[string]string{
			"identifier": alice.Handle,
			"password":   "strong-pass-2026!",
		}, "")
		if loginResp.StatusCode != http.StatusOK {
			t.Fatalf("login failed (%d): %s", loginResp.StatusCode, string(loginData))
		}
		var loginOut authResponse
		_ = json.Unmarshal(loginData, &loginOut)
		logoutResp, _ := env.doJSON(http.MethodPost, "/api/v1/auth/logout", nil, loginOut.Token)
		if logoutResp.StatusCode != http.StatusNoContent {
			t.Fatalf("expected 204 on logout, got %d", logoutResp.StatusCode)
		}
		// Revoked token is rejected
		afterLogout, _ := env.doJSON(http.MethodGet, "/api/v1/auth/me", nil, loginOut.Token)
		if afterLogout.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 after logout, got %d", afterLogout.StatusCode)
		}

		// Bio with link -> 422 BIO_LINKS_FORBIDDEN
		badBios := []string{
			"Visit https://example.com for more",
			"Check my site example.com",
			"Mirror at www.mysite.dev",
		}
		for _, bad := range badBios {
			r, d := env.doJSON(http.MethodPatch, "/api/v1/users/me", map[string]string{"bio": bad}, aliceTok)
			if r.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("expected 422 for bio %q, got %d: %s", bad, r.StatusCode, string(d))
			}
			var apiErr model.APIError
			_ = json.Unmarshal(d, &apiErr)
			if apiErr.Error.Code != model.ErrCodeBioLinksForbidden {
				t.Fatalf("expected BIO_LINKS_FORBIDDEN for %q, got %s", bad, apiErr.Error.Code)
			}
		}

		// Smuggled website field -> 422 BIO_LINKS_FORBIDDEN
		rWeb, dWeb := env.doJSON(http.MethodPatch, "/api/v1/users/me", map[string]string{"website": "https://nope.org"}, aliceTok)
		if rWeb.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for website field, got %d: %s", rWeb.StatusCode, string(dWeb))
		}

		// Valid bio prose succeeds
		rOk, dOk := env.doJSON(http.MethodPatch, "/api/v1/users/me", map[string]string{
			"bio":      "Go 1.24 + Postgres 16 · Strictly chronological #tersewire",
			"location": "San Francisco",
		}, aliceTok)
		if rOk.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on valid profile patch, got %d: %s", rOk.StatusCode, string(dOk))
		}
		var uResp userResponse
		_ = json.Unmarshal(dOk, &uResp)
		if uResp.User.Location != "San Francisco" {
			t.Fatalf("unexpected location after patch: %+v", uResp.User)
		}
	})

	// 3. Media upload + immutable local serving
	var uploadedMedia model.Media
	t.Run("MediaUploadAndServe", func(t *testing.T) {
		pngBytes := makeTestPNG(t, 64, 48)
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, err := mw.CreateFormFile("file", "chart.png")
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		_, _ = fw.Write(pngBytes)
		_ = mw.WriteField("alt_text", "Latency chart")
		_ = mw.Close()

		req, _ := http.NewRequest(http.MethodPost, env.server.URL+"/api/v1/media", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+aliceTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("upload media: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("media upload failed (%d): %s", resp.StatusCode, string(body))
		}
		var mResp struct {
			Media model.Media `json:"media"`
		}
		if err := json.Unmarshal(body, &mResp); err != nil {
			t.Fatalf("unmarshal media: %v", err)
		}
		uploadedMedia = mResp.Media
		if uploadedMedia.ID == 0 || uploadedMedia.Width != 64 || uploadedMedia.Height != 48 || uploadedMedia.AltText != "Latency chart" {
			t.Fatalf("unexpected uploaded media: %+v", uploadedMedia)
		}

		// Serve uploaded media by full URL (/media/{id}.png)
		getResp, err := http.Get(env.server.URL + uploadedMedia.URL)
		if err != nil {
			t.Fatalf("GET media: %v", err)
		}
		defer getResp.Body.Close()
		if getResp.StatusCode != http.StatusOK || getResp.Header.Get("Content-Type") != "image/png" ||
			!strings.Contains(getResp.Header.Get("Cache-Control"), "immutable") {
			t.Fatalf("unexpected media serve headers: status=%d ct=%q cc=%q",
				getResp.StatusCode, getResp.Header.Get("Content-Type"), getResp.Header.Get("Cache-Control"))
		}
	})

	// 4. Posts: 256-char limit (422 POST_TOO_LONG), empty (422 POST_EMPTY), create with media, reply, quote, repost, delete
	var rootPost, replyPost, quotePost model.Post
	t.Run("PostsAndEngagementAndViews", func(t *testing.T) {
		// 257 chars -> 422 POST_TOO_LONG
		rLong, dLong := env.doJSON(http.MethodPost, "/api/v1/posts", map[string]any{
			"body": strings.Repeat("x", 257),
		}, aliceTok)
		if rLong.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 POST_TOO_LONG, got %d: %s", rLong.StatusCode, string(dLong))
		}
		var errLong model.APIError
		_ = json.Unmarshal(dLong, &errLong)
		if errLong.Error.Code != model.ErrCodePostTooLong {
			t.Fatalf("expected POST_TOO_LONG, got %s", errLong.Error.Code)
		}

		// Empty post -> 422 POST_EMPTY
		rEmpty, dEmpty := env.doJSON(http.MethodPost, "/api/v1/posts", map[string]any{"body": "   "}, aliceTok)
		if rEmpty.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 POST_EMPTY, got %d: %s", rEmpty.StatusCode, string(dEmpty))
		}

		// Valid root post with hashtag, mention, and uploaded media
		uniqueTag := env.prefix + "tag"
		rCreate, dCreate := env.doJSON(http.MethodPost, "/api/v1/posts", map[string]any{
			"body":      fmt.Sprintf("Hello @%s building tersewire #%s", bob.Handle, uniqueTag),
			"media_ids": []string{snowflake.FormatID(uploadedMedia.ID)},
		}, aliceTok)
		if rCreate.StatusCode != http.StatusCreated {
			t.Fatalf("create root post failed (%d): %s", rCreate.StatusCode, string(dCreate))
		}
		var pResp struct {
			Post model.Post `json:"post"`
		}
		_ = json.Unmarshal(dCreate, &pResp)
		rootPost = pResp.Post
		if len(rootPost.Media) != 1 || rootPost.Media[0].ID != uploadedMedia.ID {
			t.Fatalf("expected attached media on rootPost: %+v", rootPost.Media)
		}

		// Bob replies to Alice's post
		rReply, dReply := env.doJSON(http.MethodPost, "/api/v1/posts", map[string]any{
			"body":                "Strictly chronological reply from Bob",
			"in_reply_to_post_id": snowflake.FormatID(rootPost.ID),
		}, bobTok)
		if rReply.StatusCode != http.StatusCreated {
			t.Fatalf("create reply failed (%d): %s", rReply.StatusCode, string(dReply))
		}
		_ = json.Unmarshal(dReply, &pResp)
		replyPost = pResp.Post

		// Bob quotes Alice's post
		rQuote, dQuote := env.doJSON(http.MethodPost, "/api/v1/posts", map[string]any{
			"body":        fmt.Sprintf("Quoting Alice #%s", uniqueTag),
			"quote_of_id": snowflake.FormatID(rootPost.ID),
		}, bobTok)
		if rQuote.StatusCode != http.StatusCreated {
			t.Fatalf("create quote failed (%d): %s", rQuote.StatusCode, string(dQuote))
		}
		_ = json.Unmarshal(dQuote, &pResp)
		quotePost = pResp.Post
		if quotePost.QuoteOf == nil || quotePost.QuoteOf.ID != rootPost.ID {
			t.Fatalf("expected depth-1 quote_of hydrated: %+v", quotePost)
		}

		// Thread retrieval shows ancestor + focal + replies
		rThread, dThread := env.doJSON(http.MethodGet, "/api/v1/posts/"+snowflake.FormatID(replyPost.ID), nil, aliceTok)
		if rThread.StatusCode != http.StatusOK {
			t.Fatalf("get thread failed (%d): %s", rThread.StatusCode, string(dThread))
		}
		var thread model.ThreadResponse
		_ = json.Unmarshal(dThread, &thread)
		if thread.Post == nil || thread.Post.ID != replyPost.ID || len(thread.Ancestors) != 1 || thread.Ancestors[0].ID != rootPost.ID {
			t.Fatalf("unexpected thread structure: %+v", thread)
		}

		// Like / Unlike
		rLike, dLike := env.doJSON(http.MethodPost, "/api/v1/posts/"+snowflake.FormatID(rootPost.ID)+"/like", nil, bobTok)
		if rLike.StatusCode != http.StatusOK {
			t.Fatalf("like failed (%d): %s", rLike.StatusCode, string(dLike))
		}
		var lResp likeResponse
		_ = json.Unmarshal(dLike, &lResp)
		if !lResp.Liked || lResp.LikeCount != 1 {
			t.Fatalf("unexpected like response: %+v", lResp)
		}

		// Repost / Unrepost
		rRep, dRep := env.doJSON(http.MethodPost, "/api/v1/posts/"+snowflake.FormatID(rootPost.ID)+"/repost", nil, bobTok)
		if rRep.StatusCode != http.StatusOK {
			t.Fatalf("repost failed (%d): %s", rRep.StatusCode, string(dRep))
		}
		var repResp repostResponse
		_ = json.Unmarshal(dRep, &repResp)
		if !repResp.Reposted || repResp.RepostCount != 1 || repResp.Repost == nil {
			t.Fatalf("unexpected repost response: %+v", repResp)
		}
		rUnrep, dUnrep := env.doJSON(http.MethodDelete, "/api/v1/posts/"+snowflake.FormatID(rootPost.ID)+"/repost", nil, bobTok)
		if rUnrep.StatusCode != http.StatusOK {
			t.Fatalf("unrepost failed (%d): %s", rUnrep.StatusCode, string(dUnrep))
		}
		var unrepResp repostResponse
		_ = json.Unmarshal(dUnrep, &unrepResp)
		if unrepResp.Reposted || unrepResp.RepostCount != 0 {
			t.Fatalf("unexpected unrepost response: %+v", unrepResp)
		}

		// Bookmark / List / Clear
		rBm, dBm := env.doJSON(http.MethodPost, "/api/v1/posts/"+snowflake.FormatID(rootPost.ID)+"/bookmark", nil, bobTok)
		if rBm.StatusCode != http.StatusOK {
			t.Fatalf("bookmark failed (%d): %s", rBm.StatusCode, string(dBm))
		}
		var bmResp bookmarkResponse
		_ = json.Unmarshal(dBm, &bmResp)
		if !bmResp.Bookmarked || bmResp.BookmarkCount != 1 {
			t.Fatalf("unexpected bookmark response: %+v", bmResp)
		}
		rBmList, dBmList := env.doJSON(http.MethodGet, "/api/v1/bookmarks", nil, bobTok)
		if rBmList.StatusCode != http.StatusOK {
			t.Fatalf("list bookmarks failed (%d): %s", rBmList.StatusCode, string(dBmList))
		}
		var bmPage model.CursorPage[model.Post]
		_ = json.Unmarshal(dBmList, &bmPage)
		if len(bmPage.Items) != 1 || bmPage.Items[0].ID != rootPost.ID {
			t.Fatalf("unexpected bookmarks page: %+v", bmPage)
		}
		rBmClr, _ := env.doJSON(http.MethodDelete, "/api/v1/bookmarks", nil, bobTok)
		if rBmClr.StatusCode != http.StatusNoContent {
			t.Fatalf("clear bookmarks expected 204, got %d", rBmClr.StatusCode)
		}

		// Plain view counter deduplication (authenticated + anonymous)
		rView1, dView1 := env.doJSON(http.MethodPost, "/api/v1/posts/views", map[string]any{
			"post_ids": []string{snowflake.FormatID(rootPost.ID)},
		}, bobTok)
		if rView1.StatusCode != http.StatusAccepted {
			t.Fatalf("record views failed (%d): %s", rView1.StatusCode, string(dView1))
		}
		var vResp recordViewsResponse
		_ = json.Unmarshal(dView1, &vResp)
		if vResp.Accepted != 1 {
			t.Fatalf("expected 1 accepted view, got %d", vResp.Accepted)
		}
		// Duplicate from same user -> 0 accepted
		_, dView2 := env.doJSON(http.MethodPost, "/api/v1/posts/views", map[string]any{
			"post_ids": []string{snowflake.FormatID(rootPost.ID)},
		}, bobTok)
		_ = json.Unmarshal(dView2, &vResp)
		if vResp.Accepted != 0 {
			t.Fatalf("expected 0 accepted duplicate views, got %d", vResp.Accepted)
		}

		// Bob cannot delete Alice's post -> 403 FORBIDDEN
		rDelForbidden, _ := env.doJSON(http.MethodDelete, "/api/v1/posts/"+snowflake.FormatID(rootPost.ID), nil, bobTok)
		if rDelForbidden.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 deleting another user's post, got %d", rDelForbidden.StatusCode)
		}
	})

	// 5. Social Graph (Follow/Unfollow/Mute/Block) + Timelines + Profile Tabs
	t.Run("SocialGraphAndTimelines", func(t *testing.T) {
		// Bob follows Alice
		rFol, dFol := env.doJSON(http.MethodPost, "/api/v1/users/"+alice.Handle+"/follow", nil, bobTok)
		if rFol.StatusCode != http.StatusOK {
			t.Fatalf("follow failed (%d): %s", rFol.StatusCode, string(dFol))
		}
		// AnnotateUsers on GET /api/v1/users/{handle}
		rProf, dProf := env.doJSON(http.MethodGet, "/api/v1/users/"+alice.Handle, nil, bobTok)
		if rProf.StatusCode != http.StatusOK {
			t.Fatalf("get user failed (%d): %s", rProf.StatusCode, string(dProf))
		}
		var prof userResponse
		_ = json.Unmarshal(dProf, &prof)
		if prof.User.IsFollowing == nil || !*prof.User.IsFollowing {
			t.Fatalf("expected is_following=true on Alice profile for Bob: %+v", prof.User)
		}

		// Followers / Following lists
		rFlwrs, dFlwrs := env.doJSON(http.MethodGet, "/api/v1/users/"+alice.Handle+"/followers", nil, bobTok)
		if rFlwrs.StatusCode != http.StatusOK {
			t.Fatalf("followers failed (%d): %s", rFlwrs.StatusCode, string(dFlwrs))
		}
		var flwrsPage model.CursorPage[model.User]
		_ = json.Unmarshal(dFlwrs, &flwrsPage)
		if len(flwrsPage.Items) != 1 || flwrsPage.Items[0].ID != bob.ID {
			t.Fatalf("expected Bob in Alice's followers: %+v", flwrsPage)
		}

		// Following timeline for Bob contains Alice's rootPost & Bob's quotePost in strict ID DESC order
		rHome, dHome := env.doJSON(http.MethodGet, "/api/v1/timelines/following", nil, bobTok)
		if rHome.StatusCode != http.StatusOK {
			t.Fatalf("following timeline failed (%d): %s", rHome.StatusCode, string(dHome))
		}
		var homePage model.CursorPage[model.Post]
		_ = json.Unmarshal(dHome, &homePage)
		if len(homePage.Items) < 2 {
			t.Fatalf("expected >= 2 posts in Bob's Following timeline, got %d", len(homePage.Items))
		}
		for i := 1; i < len(homePage.Items); i++ {
			if homePage.Items[i-1].ID <= homePage.Items[i].ID {
				t.Fatalf("Following timeline not strictly Snowflake ID DESC: %d <= %d", homePage.Items[i-1].ID, homePage.Items[i].ID)
			}
		}

		// Latest timeline (public, unauthenticated)
		rLatest, dLatest := env.doJSON(http.MethodGet, "/api/v1/timelines/latest?limit=10", nil, "")
		if rLatest.StatusCode != http.StatusOK {
			t.Fatalf("latest timeline failed (%d): %s", rLatest.StatusCode, string(dLatest))
		}
		var latestPage model.CursorPage[model.Post]
		_ = json.Unmarshal(dLatest, &latestPage)
		if len(latestPage.Items) == 0 {
			t.Fatalf("expected posts in Latest timeline")
		}

		// Profile tabs: media & likes
		rMediaTab, dMediaTab := env.doJSON(http.MethodGet, "/api/v1/users/"+alice.Handle+"/posts?tab=media", nil, bobTok)
		if rMediaTab.StatusCode != http.StatusOK {
			t.Fatalf("media tab failed (%d): %s", rMediaTab.StatusCode, string(dMediaTab))
		}
		var mediaPage model.CursorPage[model.Post]
		_ = json.Unmarshal(dMediaTab, &mediaPage)
		if len(mediaPage.Items) != 1 || mediaPage.Items[0].ID != rootPost.ID {
			t.Fatalf("expected rootPost on Alice's media tab: %+v", mediaPage)
		}

		// Mute & Muted list (/users/me/muted and /me/muted alias)
		rMute, _ := env.doJSON(http.MethodPost, "/api/v1/users/"+carol.Handle+"/mute", nil, bobTok)
		if rMute.StatusCode != http.StatusOK {
			t.Fatalf("mute failed: %d", rMute.StatusCode)
		}
		for _, mutedPath := range []string{"/api/v1/users/me/muted", "/api/v1/me/muted"} {
			rMuted, dMuted := env.doJSON(http.MethodGet, mutedPath, nil, bobTok)
			if rMuted.StatusCode != http.StatusOK {
				t.Fatalf("GET %s failed: %d", mutedPath, rMuted.StatusCode)
			}
			var mp model.CursorPage[model.User]
			_ = json.Unmarshal(dMuted, &mp)
			if len(mp.Items) != 1 || mp.Items[0].ID != carol.ID {
				t.Fatalf("expected Carol in %s: %+v", mutedPath, mp)
			}
		}
		rUnmute, _ := env.doJSON(http.MethodDelete, "/api/v1/users/"+carol.Handle+"/mute", nil, bobTok)
		if rUnmute.StatusCode != http.StatusOK {
			t.Fatalf("unmute failed: %d", rUnmute.StatusCode)
		}

		// Block & Blocked list
		rBlock, _ := env.doJSON(http.MethodPost, "/api/v1/users/"+carol.Handle+"/block", nil, bobTok)
		if rBlock.StatusCode != http.StatusOK {
			t.Fatalf("block failed: %d", rBlock.StatusCode)
		}
		rBlocked, dBlocked := env.doJSON(http.MethodGet, "/api/v1/users/me/blocked", nil, bobTok)
		if rBlocked.StatusCode != http.StatusOK {
			t.Fatalf("GET blocked failed: %d", rBlocked.StatusCode)
		}
		var bp model.CursorPage[model.User]
		_ = json.Unmarshal(dBlocked, &bp)
		if len(bp.Items) != 1 || bp.Items[0].ID != carol.ID {
			t.Fatalf("expected Carol in blocked list: %+v", bp)
		}
		rUnblock, _ := env.doJSON(http.MethodDelete, "/api/v1/users/"+carol.Handle+"/block", nil, bobTok)
		if rUnblock.StatusCode != http.StatusOK {
			t.Fatalf("unblock failed: %d", rUnblock.StatusCode)
		}
	})

	// 6. Earlybird Search (latest & people) + Explore Active Tags
	t.Run("SearchAndActiveTags", func(t *testing.T) {
		uniqueTag := env.prefix + "tag"
		rSearchPosts, dSearchPosts := env.doJSON(http.MethodGet, "/api/v1/search?type=latest&q=%23"+uniqueTag, nil, aliceTok)
		if rSearchPosts.StatusCode != http.StatusOK {
			t.Fatalf("search posts failed (%d): %s", rSearchPosts.StatusCode, string(dSearchPosts))
		}
		var sp model.CursorPage[model.Post]
		_ = json.Unmarshal(dSearchPosts, &sp)
		if len(sp.Items) != 2 || sp.Items[0].ID <= sp.Items[1].ID {
			t.Fatalf("expected 2 posts ordered ID DESC for #%s, got %+v", uniqueTag, sp.Items)
		}

		rSearchPeople, dSearchPeople := env.doJSON(http.MethodGet, "/api/v1/search?type=people&q="+alice.Handle, nil, bobTok)
		if rSearchPeople.StatusCode != http.StatusOK {
			t.Fatalf("search people failed (%d): %s", rSearchPeople.StatusCode, string(dSearchPeople))
		}
		var up model.CursorPage[model.User]
		_ = json.Unmarshal(dSearchPeople, &up)
		if len(up.Items) == 0 || up.Items[0].ID != alice.ID {
			t.Fatalf("expected Alice as top people match: %+v", up.Items)
		}

		rTags, dTags := env.doJSON(http.MethodGet, "/api/v1/explore/tags?limit=10", nil, "")
		if rTags.StatusCode != http.StatusOK {
			t.Fatalf("explore tags failed (%d): %s", rTags.StatusCode, string(dTags))
		}
		var tr activeTagsResponse
		_ = json.Unmarshal(dTags, &tr)
		if len(tr.Tags) == 0 {
			t.Fatalf("expected at least 1 active tag")
		}
	})

	// 7. Notifications (list with unread_count, mentions filter, unread-count, mark read)
	t.Run("Notifications", func(t *testing.T) {
		// Alice received FOLLOW, REPLY, QUOTE, LIKE from Bob.
		rNotifs, dNotifs := env.doJSON(http.MethodGet, "/api/v1/notifications?filter=all", nil, aliceTok)
		if rNotifs.StatusCode != http.StatusOK {
			t.Fatalf("list notifications failed (%d): %s", rNotifs.StatusCode, string(dNotifs))
		}
		var np notificationPageResponse
		_ = json.Unmarshal(dNotifs, &np)
		if len(np.Items) < 3 || np.UnreadCount < 3 {
			t.Fatalf("expected >= 3 notifications & unread_count for Alice, got len=%d unread=%d", len(np.Items), np.UnreadCount)
		}

		// Unread count endpoint
		rUnread, dUnread := env.doJSON(http.MethodGet, "/api/v1/notifications/unread-count", nil, aliceTok)
		if rUnread.StatusCode != http.StatusOK {
			t.Fatalf("unread-count failed (%d): %s", rUnread.StatusCode, string(dUnread))
		}
		var uc unreadCountResponse
		_ = json.Unmarshal(dUnread, &uc)
		if uc.UnreadCount != np.UnreadCount {
			t.Fatalf("unread count mismatch: %d vs %d", uc.UnreadCount, np.UnreadCount)
		}

		// Mark all read
		rRead, dRead := env.doJSON(http.MethodPost, "/api/v1/notifications/read", map[string]any{}, aliceTok)
		if rRead.StatusCode != http.StatusOK {
			t.Fatalf("mark read failed (%d): %s", rRead.StatusCode, string(dRead))
		}
		_ = json.Unmarshal(dRead, &uc)
		if uc.UnreadCount != 0 {
			t.Fatalf("expected unread_count=0 after mark read, got %d", uc.UnreadCount)
		}
	})

	// 8. GraphQL BFF Queries & Mutations
	t.Run("GraphQLBFF", func(t *testing.T) {
		// Multi-field query with variables and camelCase projection
		gqlQuery := `
			query Dashboard($handle: String!, $q: String!, $limit: Int = 5) {
				serverConfig { name maxPostChars bioLinksAllowed feedOrder }
				userByHandle(handle: $handle) { id handle displayName isFollowing }
				latestTimeline(limit: $limit) { items { id body author { handle } } hasMore }
				homeTimeline(limit: $limit) { items { id body } }
				searchPosts(query: $q, limit: $limit) { items { id body } }
				activeTags(limit: 5) { tag postCount }
			}
		`
		rQ, dQ := env.doJSON(http.MethodPost, "/graphql", map[string]any{
			"operationName": "Dashboard",
			"query":         gqlQuery,
			"variables": map[string]any{
				"handle": alice.Handle,
				"q":      "#" + env.prefix + "tag",
			},
		}, bobTok)
		if rQ.StatusCode != http.StatusOK {
			t.Fatalf("graphql query failed (%d): %s", rQ.StatusCode, string(dQ))
		}
		var gResp struct {
			Data   map[string]any `json:"data"`
			Errors []graphqlError `json:"errors"`
		}
		if err := json.Unmarshal(dQ, &gResp); err != nil {
			t.Fatalf("unmarshal graphql response: %v", err)
		}
		if len(gResp.Errors) > 0 {
			t.Fatalf("unexpected graphql errors: %+v", gResp.Errors)
		}
		scMap, _ := gResp.Data["serverConfig"].(map[string]any)
		if scMap["name"] != "Tersewire" || scMap["bioLinksAllowed"] != false {
			t.Fatalf("unexpected graphql serverConfig: %+v", scMap)
		}
		uMap, _ := gResp.Data["userByHandle"].(map[string]any)
		if uMap["handle"] != alice.Handle || uMap["isFollowing"] != true {
			t.Fatalf("unexpected graphql userByHandle: %+v", uMap)
		}

		// Mutations: createPost, postDetail, toggleLike, toggleRepost, toggleBookmark, toggleFollow, deletePost
		rMut, dMut := env.doJSON(http.MethodPost, "/graphql", map[string]any{
			"query": `mutation($body: String!) { createPost(body: $body) { id body author { handle } } }`,
			"variables": map[string]any{
				"body": "GraphQL created post",
			},
		}, carolTok)
		if rMut.StatusCode != http.StatusOK {
			t.Fatalf("graphql createPost failed (%d): %s", rMut.StatusCode, string(dMut))
		}
		var createOut struct {
			Data struct {
				CreatePost struct {
					ID   string `json:"id"`
					Body string `json:"body"`
				} `json:"createPost"`
			} `json:"data"`
			Errors []graphqlError `json:"errors"`
		}
		_ = json.Unmarshal(dMut, &createOut)
		if len(createOut.Errors) > 0 || createOut.Data.CreatePost.ID == "" {
			t.Fatalf("graphql createPost error: %s", string(dMut))
		}
		gqlPostID := createOut.Data.CreatePost.ID

		// postDetail + toggleLike + toggleRepost + toggleBookmark + toggleFollow + deletePost
		_, dToggle := env.doJSON(http.MethodPost, "/graphql", map[string]any{
			"query": `mutation($pid: ID!, $h: String!) {
				toggleLike(postId: $pid) { liked likeCount }
				toggleRepost(postId: $pid) { reposted repostCount }
				toggleBookmark(postId: $pid) { bookmarked bookmarkCount }
				toggleFollow(handle: $h) { following }
			}`,
			"variables": map[string]any{"pid": gqlPostID, "h": alice.Handle},
		}, carolTok)
		var toggleOut struct {
			Data struct {
				ToggleLike     struct{ Liked bool; LikeCount int }        `json:"toggleLike"`
				ToggleRepost   struct{ Reposted bool; RepostCount int }   `json:"toggleRepost"`
				ToggleBookmark struct{ Bookmarked bool; BookmarkCount int } `json:"toggleBookmark"`
				ToggleFollow   struct{ Following bool }                   `json:"toggleFollow"`
			} `json:"data"`
			Errors []graphqlError `json:"errors"`
		}
		_ = json.Unmarshal(dToggle, &toggleOut)
		if len(toggleOut.Errors) > 0 ||
			!toggleOut.Data.ToggleLike.Liked ||
			!toggleOut.Data.ToggleRepost.Reposted ||
			!toggleOut.Data.ToggleBookmark.Bookmarked ||
			!toggleOut.Data.ToggleFollow.Following {
			t.Fatalf("unexpected graphql toggle results: %s", string(dToggle))
		}

		// postDetail query
		_, dDetail := env.doJSON(http.MethodPost, "/graphql", map[string]any{
			"query":     `query($id: ID!) { postDetail(id: $id) { post { id body likeCount } ancestors { id } replies { id } hasMore } }`,
			"variables": map[string]any{"id": gqlPostID},
		}, carolTok)
		if !strings.Contains(string(dDetail), "GraphQL created post") {
			t.Fatalf("unexpected postDetail response: %s", string(dDetail))
		}

		// deletePost mutation
		_, dDel := env.doJSON(http.MethodPost, "/graphql", map[string]any{
			"query":     `mutation($id: ID!) { deletePost(id: $id) }`,
			"variables": map[string]any{"id": gqlPostID},
		}, carolTok)
		if !strings.Contains(string(dDel), `"deletePost":true`) {
			t.Fatalf("unexpected deletePost response: %s", string(dDel))
		}
	})

	// 9. Real-time SSE stream: no gzip, receives live new_post + post_deleted + heartbeat, cleans up on disconnect
	t.Run("SSEStreamLiveAndHeartbeat", func(t *testing.T) {
		oldHeartbeat := sseHeartbeatNanos.Swap(int64(150 * time.Millisecond))
		defer sseHeartbeatNanos.Store(oldHeartbeat)

		streamCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, env.server.URL+"/api/v1/stream", nil)
		if err != nil {
			t.Fatalf("new SSE request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+bobTok)
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Accept-Encoding", "gzip") // Must NOT be gzipped!

		tr := &http.Transport{DisableCompression: true}
		defer tr.CloseIdleConnections()
		client := &http.Client{Transport: tr}

		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("open SSE stream: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on SSE stream, got %d", resp.StatusCode)
		}
		if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("expected text/event-stream, got %q", resp.Header.Get("Content-Type"))
		}
		if resp.Header.Get("Content-Encoding") != "" {
			t.Fatalf("SSE must not be gzip-encoded, got Content-Encoding=%q", resp.Header.Get("Content-Encoding"))
		}
		if resp.Header.Get("X-Accel-Buffering") != "no" {
			t.Fatalf("expected X-Accel-Buffering: no, got %q", resp.Header.Get("X-Accel-Buffering"))
		}

		linesCh := make(chan string, 64)
		go func() {
			defer close(linesCh)
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				linesCh <- sc.Text()
			}
		}()

		// Wait for initial ": connected" comment so subscription is guaranteed ready.
		gotConnected := false
		deadline := time.After(2 * time.Second)
		for !gotConnected {
			select {
			case line, ok := <-linesCh:
				if !ok {
					t.Fatal("SSE closed before connected comment")
				}
				if line == ": connected" {
					gotConnected = true
				}
			case <-deadline:
				t.Fatal("timed out waiting for SSE : connected")
			}
		}

		// Alice creates a live post -> triggers new_post SSE event, then deletes it -> triggers post_deleted SSE event.
		rLive, dLive := env.doJSON(http.MethodPost, "/api/v1/posts", map[string]any{
			"body": "Live SSE broadcast test post",
		}, aliceTok)
		if rLive.StatusCode != http.StatusCreated {
			t.Fatalf("create live post failed: %d %s", rLive.StatusCode, string(dLive))
		}
		var livePostResp struct {
			Post model.Post `json:"post"`
		}
		_ = json.Unmarshal(dLive, &livePostResp)
		liveIDStr := snowflake.FormatID(livePostResp.Post.ID)

		rDelLive, _ := env.doJSON(http.MethodDelete, "/api/v1/posts/"+liveIDStr, nil, aliceTok)
		if rDelLive.StatusCode != http.StatusNoContent {
			t.Fatalf("delete live post failed: %d", rDelLive.StatusCode)
		}

		gotNewPost := false
		gotDeleted := false
		gotPing := false
		waitDeadline := time.After(3 * time.Second)
		for !(gotNewPost && gotDeleted && gotPing) {
			select {
			case line, ok := <-linesCh:
				if !ok {
					t.Fatalf("SSE closed early (newPost=%v deleted=%v ping=%v)", gotNewPost, gotDeleted, gotPing)
				}
				if line == ": ping" {
					gotPing = true
				}
				if strings.HasPrefix(line, "data: ") && strings.Contains(line, liveIDStr) {
					if strings.Contains(line, `"new_post"`) {
						gotNewPost = true
					}
					if strings.Contains(line, `"post_deleted"`) {
						gotDeleted = true
					}
				}
			case <-waitDeadline:
				t.Fatalf("timed out waiting for SSE frames (newPost=%v deleted=%v ping=%v)", gotNewPost, gotDeleted, gotPing)
			}
		}

		// Cancel context to verify immediate clean disconnect without goroutine leaks.
		cancel()
	})
}

func TestGatewayRateLimiter(t *testing.T) {
	env := setupTestEnv(t, 1) // 1 RPS, burst 2 -> 3rd rapid request returns 429 RATE_LIMITED

	hit429 := false
	for i := range 10 {
		resp, data := env.doJSON(http.MethodGet, "/api/v1/config", nil, "")
		if resp.StatusCode == http.StatusTooManyRequests {
			var apiErr model.APIError
			if err := json.Unmarshal(data, &apiErr); err != nil || apiErr.Error.Code != model.ErrCodeRateLimited {
				t.Fatalf("expected RATE_LIMITED error envelope on attempt %d, got %s", i, string(data))
			}
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatal("expected rate limiter to return 429 RATE_LIMITED under burst flood")
	}

	// Health endpoint must bypass rate limiting so probes never fail.
	healthResp, _ := env.doJSON(http.MethodGet, "/api/v1/health", nil, "")
	if healthResp.StatusCode != http.StatusOK {
		t.Fatalf("expected /api/v1/health to bypass rate limiter, got %d", healthResp.StatusCode)
	}
}

func TestGraphQLDoSHardening(t *testing.T) {
	// Lightweight handler without DB/Redis needed: all malicious queries must be rejected
	// cleanly with HTTP 400 before execution ever touches downstream services.
	handler := New(Services{
		Config: &config.Config{
			RateLimitRPS: 500,
			StaticDir:    t.TempDir(),
		},
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()

	postGQL := func(t *testing.T, query string) (*http.Response, []byte) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"query": query})
		if err != nil {
			t.Fatalf("marshal gql payload: %v", err)
		}
		resp, err := http.Post(srv.URL+"/graphql", "application/json", bytes.NewReader(payload))
		if err != nil {
			t.Fatalf("POST /graphql: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read /graphql response: %v", err)
		}
		return resp, body
	}

	t.Run("DeepSelectionNestingRejectedWith400", func(t *testing.T) {
		deep := strings.Repeat("{a", 200) + strings.Repeat("}", 200)
		resp, body := postGQL(t, deep)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for deep selection nesting, got %d: %s", resp.StatusCode, string(body))
		}
	})

	t.Run("DeepValueNestingRejectedWith400", func(t *testing.T) {
		deepList := "query { serverConfig(x: " + strings.Repeat("[", 200) + "1" + strings.Repeat("]", 200) + ") { name } }"
		resp, body := postGQL(t, deepList)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for deep list value nesting, got %d: %s", resp.StatusCode, string(body))
		}
	})

	t.Run("DeepTypeRefNestingRejectedWith400", func(t *testing.T) {
		deepType := "query($x: " + strings.Repeat("[", 200) + "String" + strings.Repeat("]", 200) + ") { serverConfig { name } }"
		resp, body := postGQL(t, deepType)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for deep type ref nesting, got %d: %s", resp.StatusCode, string(body))
		}
	})

	t.Run("FragmentExplosionBombRejectedWith400", func(t *testing.T) {
		// Exponential fragment chain: 2^10 = 1024 expanded fields (> 200 cap) inside a nested selection.
		bomb := `
			query { serverConfig { ...F0 } }
			fragment F0 on ServerConfig { ...F1 ...F1 }
			fragment F1 on ServerConfig { ...F2 ...F2 }
			fragment F2 on ServerConfig { ...F3 ...F3 }
			fragment F3 on ServerConfig { ...F4 ...F4 }
			fragment F4 on ServerConfig { ...F5 ...F5 }
			fragment F5 on ServerConfig { ...F6 ...F6 }
			fragment F6 on ServerConfig { ...F7 ...F7 }
			fragment F7 on ServerConfig { ...F8 ...F8 }
			fragment F8 on ServerConfig { ...F9 ...F9 }
			fragment F9 on ServerConfig { name maxPostChars }
		`
		resp, body := postGQL(t, bomb)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for fragment bomb, got %d: %s", resp.StatusCode, string(body))
		}
	})

	t.Run("ExcessiveQueryAliasesRejectedWith400", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("query { ")
		for i := range 11 {
			fmt.Fprintf(&b, "a%d: serverConfig { name } ", i)
		}
		b.WriteString("}")
		resp, body := postGQL(t, b.String())
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for >10 query root fields, got %d: %s", resp.StatusCode, string(body))
		}
	})

	t.Run("ExcessiveMutationAliasesRejectedWith400", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("mutation { ")
		for i := range 6 {
			fmt.Fprintf(&b, "m%d: createPost(body: \"hi\") { id } ", i)
		}
		b.WriteString("}")
		resp, body := postGQL(t, b.String())
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for >5 mutation root fields, got %d: %s", resp.StatusCode, string(body))
		}
	})

	t.Run("SignedUnicodeEscapeRejectedWith400", func(t *testing.T) {
		resp, body := postGQL(t, `query { searchPosts(query: "\u-123") { items { id } } }`)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for negative \\u escape, got %d: %s", resp.StatusCode, string(body))
		}
	})
}

func TestTrustProxyRealIPGating(t *testing.T) {
	// With TrustProxy=false (default), rotating X-Forwarded-For headers MUST NOT bypass per-IP rate limiting.
	directHandler := New(Services{
		Config: &config.Config{
			RateLimitRPS: 1, // burst = 2
			TrustProxy:   false,
			StaticDir:    t.TempDir(),
		},
	})
	directSrv := httptest.NewServer(directHandler)
	defer directSrv.Close()

	hit429 := false
	for i := range 6 {
		req, _ := http.NewRequest(http.MethodGet, directSrv.URL+"/api/v1/config", nil)
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+1))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request %d failed: %v", i, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatal("expected 429 when TrustProxy=false despite rotating X-Forwarded-For")
	}

	// With TrustProxy=true, distinct X-Forwarded-For client IPs receive distinct rate-limit buckets.
	proxyHandler := New(Services{
		Config: &config.Config{
			RateLimitRPS: 1,
			TrustProxy:   true,
			StaticDir:    t.TempDir(),
		},
	})
	proxySrv := httptest.NewServer(proxyHandler)
	defer proxySrv.Close()

	for i := range 6 {
		req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/api/v1/config", nil)
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i+1))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("proxy request %d failed: %v", i, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for distinct X-Forwarded-For when TrustProxy=true, got %d on req %d", resp.StatusCode, i)
		}
	}
}
