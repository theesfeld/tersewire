package gateway

import (
	"compress/gzip"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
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
	"github.com/theesfeld/tersewire/internal/timeline"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

// Services bundles all backend dependencies wired into the Tersewire HTTP gateway.
type Services struct {
	Config        *config.Config
	DB            *pgxpool.Pool
	Redis         *redis.Client
	Gizmoduck     *gizmoduck.Service
	Flock         *flock.Service
	Media         *media.Service
	Notifications *notifications.Service
	Tweetypie     *tweetypie.Service
	Engagement    *engagement.Service
	Timeline      *timeline.Service
	Earlybird     *earlybird.Service
}

type gateway struct {
	svc     Services
	limiter *rateLimiter
}

// New constructs the full Tersewire HTTP handler (REST /api/v1/*, GraphQL /graphql,
// SSE /api/v1/stream, local media /media/*, and static SPA fallback).
func New(svc Services) http.Handler {
	rps := 100.0
	if svc.Config != nil && svc.Config.RateLimitRPS > 0 {
		rps = svc.Config.RateLimitRPS
	}

	g := &gateway{
		svc:     svc,
		limiter: newRateLimiter(rps),
	}

	r := chi.NewRouter()
	if svc.Config != nil && svc.Config.TrustProxy {
		r.Use(middleware.RealIP)
	}
	r.Use(middleware.RequestID)
	r.Use(g.recoverMiddleware)
	r.Use(securityHeadersMiddleware)
	r.Use(gzipMiddleware)
	r.Use(g.optionalAuthMiddleware)
	r.Use(g.rateLimitMiddleware)

	// REST API v1
	r.Route("/api/v1", func(api chi.Router) {
		// Health & Config
		api.Get("/health", g.handleHealth)
		api.Get("/config", g.handleConfig)

		// Auth (Gizmoduck)
		api.Post("/auth/register", g.handleRegister)
		api.Post("/auth/login", g.handleLogin)
		api.Post("/auth/logout", g.handleLogout)
		api.Get("/auth/me", g.handleMe)

		// Current user profile & safety lists
		api.Patch("/users/me", g.handleUpdateMe)
		api.Get("/users/me/muted", g.handleMyMuted)
		api.Get("/users/me/blocked", g.handleMyBlocked)
		api.Get("/me/muted", g.handleMyMuted)
		api.Get("/me/blocked", g.handleMyBlocked)

		// Public user profiles, posts, and social graph (Flock)
		api.Get("/users/{handle}", g.handleGetUser)
		api.Get("/users/{handle}/posts", g.handleUserPosts)
		api.Get("/users/{handle}/followers", g.handleUserFollowers)
		api.Get("/users/{handle}/following", g.handleUserFollowing)
		api.Post("/users/{handle}/follow", g.handleFollow)
		api.Delete("/users/{handle}/follow", g.handleUnfollow)
		api.Post("/users/{handle}/block", g.handleBlock)
		api.Delete("/users/{handle}/block", g.handleUnblock)
		api.Post("/users/{handle}/mute", g.handleMute)
		api.Delete("/users/{handle}/mute", g.handleUnmute)

		// Posts (Tweetypie) & Engagement
		api.Post("/posts", g.handleCreatePost)
		api.Post("/posts/views", g.handleRecordViews)
		api.Get("/posts/{id}", g.handleGetPost)
		api.Delete("/posts/{id}", g.handleDeletePost)
		api.Post("/posts/{id}/like", g.handleLikePost)
		api.Delete("/posts/{id}/like", g.handleUnlikePost)
		api.Post("/posts/{id}/repost", g.handleRepost)
		api.Delete("/posts/{id}/repost", g.handleUnrepost)
		api.Post("/posts/{id}/bookmark", g.handleBookmark)
		api.Delete("/posts/{id}/bookmark", g.handleUnbookmark)

		// Bookmarks
		api.Get("/bookmarks", g.handleListBookmarks)
		api.Delete("/bookmarks", g.handleClearBookmarks)

		// Timelines (strictly reverse-chronological)
		api.Get("/timelines/following", g.handleFollowingTimeline)
		api.Get("/timelines/latest", g.handleLatestTimeline)

		// Search & Active Tags (Earlybird)
		api.Get("/search", g.handleSearch)
		api.Get("/explore/tags", g.handleActiveTags)

		// Notifications
		api.Get("/notifications", g.handleListNotifications)
		api.Get("/notifications/unread-count", g.handleUnreadCount)
		api.Post("/notifications/read", g.handleMarkNotificationsRead)

		// Media upload
		api.Post("/media", g.handleUploadMedia)

		// Real-time SSE stream
		api.Get("/stream", g.handleStream)

		api.NotFound(func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, model.ErrNotFound("API endpoint not found"))
		})
	})

	// Reject any unknown /api/* paths as JSON 404 (never SPA index.html).
	r.HandleFunc("/api/*", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, model.ErrNotFound("API endpoint not found"))
	})

	// GraphQL BFF
	r.Post("/graphql", g.handleGraphQL)

	// Local static media serving
	r.Get("/media/{filename}", g.handleServeMedia)
	r.Head("/media/{filename}", g.handleServeMedia)

	// Built SPA static assets + client-side fallback
	staticDir := "./web/dist"
	if svc.Config != nil && strings.TrimSpace(svc.Config.StaticDir) != "" {
		staticDir = svc.Config.StaticDir
	}
	spaHandler := newSPAHandler(staticDir)
	r.NotFound(spaHandler.ServeHTTP)

	return r
}

func (g *gateway) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				writeJSON(w, http.StatusInternalServerError, model.NewAPIError(
					model.ErrCodeInternal,
					"Internal server error",
				))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (g *gateway) optionalAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.svc.Gizmoduck == nil {
			next.ServeHTTP(w, r)
			return
		}
		token := extractAuthToken(r)
		if token == "" {
			next.ServeHTTP(w, r)
			return
		}
		user, err := g.svc.Gizmoduck.AuthenticateToken(r.Context(), token)
		if err == nil && user != nil {
			r = r.WithContext(withAuthContext(r.Context(), user, token))
		}
		next.ServeHTTP(w, r)
	})
}

func (g *gateway) rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.limiter == nil {
			next.ServeHTTP(w, r)
			return
		}
		path := r.URL.Path
		if path == "/api/v1/health" || strings.HasPrefix(path, "/media/") || strings.HasPrefix(path, "/assets/") {
			next.ServeHTTP(w, r)
			return
		}

		var key string
		if viewer := viewerFromContext(r.Context()); viewer != nil {
			key = "u:" + strconv.FormatInt(viewer.ID, 10)
		} else {
			key = "ip:" + clientIP(r)
		}

		if !g.limiter.allow(key) {
			w.Header().Set("Retry-After", "1")
			writeError(w, model.ErrRateLimited())
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Sharded in-memory token-bucket rate limiter tuned for high concurrency with
// bounded memory via per-shard lazy eviction of stale buckets.
const (
	rateLimitShards     = 64
	rateLimitMaxPerShrd = 4096
	rateLimitIdleEvict  = 3 * time.Minute
)

type tokenBucket struct {
	tokens   float64
	lastSeen time.Time
}

type rateShard struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	ops     uint64
}

type rateLimiter struct {
	rps    float64
	burst  float64
	shards [rateLimitShards]rateShard
}

func newRateLimiter(rps float64) *rateLimiter {
	if rps <= 0 {
		rps = 100
	}
	// Burst allows smooth SPA parallel fetches while capping sustained floods.
	burst := math.Max(rps*2, 2)
	if rps >= 20 {
		burst = math.Max(burst, 50)
	}
	rl := &rateLimiter{
		rps:   rps,
		burst: burst,
	}
	for i := range rl.shards {
		rl.shards[i].buckets = make(map[string]*tokenBucket, 64)
	}
	return rl
}

func (rl *rateLimiter) allow(key string) bool {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	shard := &rl.shards[h.Sum32()%rateLimitShards]

	now := time.Now()
	shard.mu.Lock()
	defer shard.mu.Unlock()

	shard.ops++
	if shard.ops%1024 == 0 || len(shard.buckets) > rateLimitMaxPerShrd {
		for k, b := range shard.buckets {
			if now.Sub(b.lastSeen) > rateLimitIdleEvict {
				delete(shard.buckets, k)
			}
		}
		// Hard memory cap if flooded by distinct keys inside the idle window.
		if len(shard.buckets) > rateLimitMaxPerShrd {
			for k := range shard.buckets {
				delete(shard.buckets, k)
				if len(shard.buckets) <= rateLimitMaxPerShrd/2 {
					break
				}
			}
		}
	}

	b, ok := shard.buckets[key]
	if !ok {
		shard.buckets[key] = &tokenBucket{
			tokens:   rl.burst - 1,
			lastSeen: now,
		}
		return true
	}

	elapsed := now.Sub(b.lastSeen).Seconds()
	if elapsed > 0 {
		b.tokens = math.Min(rl.burst, b.tokens+elapsed*rl.rps)
		b.lastSeen = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// High-throughput pooled gzip middleware that strictly skips SSE and media paths.
var gzipWriterPool = sync.Pool{
	New: func() any {
		gw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return gw
	},
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gw          *gzip.Writer
	wroteHeader bool
	compressing bool
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true

	if code == http.StatusNoContent || code == http.StatusNotModified || code < 200 {
		w.ResponseWriter.WriteHeader(code)
		return
	}

	ct := strings.ToLower(w.Header().Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") ||
		w.Header().Get("Content-Encoding") != "" ||
		!isCompressibleContentType(ct) {
		w.ResponseWriter.WriteHeader(code)
		return
	}

	w.Header().Del("Content-Length")
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Add("Vary", "Accept-Encoding")
	w.compressing = true

	gw := gzipWriterPool.Get().(*gzip.Writer)
	gw.Reset(w.ResponseWriter)
	w.gw = gw
	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", http.DetectContentType(p))
		}
		w.WriteHeader(http.StatusOK)
	}
	if w.compressing && w.gw != nil {
		return w.gw.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *gzipResponseWriter) Flush() {
	if w.compressing && w.gw != nil {
		_ = w.gw.Flush()
	}
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (w *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *gzipResponseWriter) close() {
	if w.gw != nil {
		_ = w.gw.Close()
		w.gw.Reset(io.Discard)
		gzipWriterPool.Put(w.gw)
		w.gw = nil
	}
}

func isCompressibleContentType(ct string) bool {
	if ct == "" {
		return false
	}
	return strings.HasPrefix(ct, "application/json") ||
		strings.HasPrefix(ct, "text/") ||
		strings.HasPrefix(ct, "application/javascript") ||
		strings.HasPrefix(ct, "image/svg+xml")
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead ||
			r.URL.Path == "/api/v1/stream" ||
			strings.HasPrefix(r.URL.Path, "/media/") ||
			strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream") ||
			!strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
			next.ServeHTTP(w, r)
			return
		}

		grw := &gzipResponseWriter{ResponseWriter: w}
		defer grw.close()
		next.ServeHTTP(grw, r)
	})
}
