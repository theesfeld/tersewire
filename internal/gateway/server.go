package gateway

import (
	"compress/gzip"
	"context"
	"hash/fnv"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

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
	"github.com/theesfeld/tersewire/internal/seed"
	"github.com/theesfeld/tersewire/internal/timeline"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

// Services bundles all backend dependencies wired into the Tersewire HTTP gateway.
type Services struct {
	Config        *config.Config
	DB            *pgxpool.Pool
	Redis         *redis.Client
	Instance      *instance.Service
	SeedFunc      func(ctx context.Context) (*seed.Summary, error)
	Gizmoduck     *gizmoduck.Service
	Flock         *flock.Service
	Media         *media.Service
	Notifications *notifications.Service
	Tweetypie     *tweetypie.Service
	Engagement    *engagement.Service
	Timeline      *timeline.Service
	Earlybird     *earlybird.Service
	GeoIP         *geoip.Service
	Power         *power.Service
	DM            *dm.Service
	RSS           *rss.Service
}

type gateway struct {
	svc         Services
	limiter     *rateLimiter
	authLimiter *authRateLimiter
	sseHub      *globalSSEHub
	setupMu     sync.Mutex
}

func (g *gateway) isTrustProxy() bool {
	return (g.svc.Config != nil && g.svc.Config.TrustProxy) ||
		(g.svc.Instance != nil && g.svc.Instance.TrustProxy())
}

func (g *gateway) livePolicies() *model.InstancePolicies {
	if g.svc.Instance == nil {
		return nil
	}
	p := g.svc.Instance.Policies()
	return &p
}

// New constructs the full Tersewire HTTP handler (REST /api/v1/*, GraphQL /graphql,
// SSE /api/v1/stream, RSS 2.0 feeds, local media /media/*, and static/embedded SPA fallback).
func New(svc Services) http.Handler {
	rps := 100.0
	if svc.Config != nil && svc.Config.RateLimitRPSFromEnv && svc.Config.RateLimitRPS > 0 {
		rps = svc.Config.RateLimitRPS
	} else if svc.Instance != nil && svc.Instance.Policies().RateLimitRPS > 0 {
		policyRPS := svc.Instance.Policies().RateLimitRPS
		if policyRPS != 100 || svc.Config == nil || svc.Config.RateLimitRPS <= 0 || svc.Config.RateLimitRPS == 100 {
			rps = float64(policyRPS)
		} else {
			rps = svc.Config.RateLimitRPS
		}
	} else if svc.Config != nil && svc.Config.RateLimitRPS > 0 {
		rps = svc.Config.RateLimitRPS
	}

	g := &gateway{
		svc:         svc,
		limiter:     newRateLimiter(rps),
		authLimiter: newAuthRateLimiter(),
	}
	if svc.Redis != nil {
		g.sseHub = newGlobalSSEHub(svc.Redis)
	}

	r := chi.NewRouter()
	r.Use(g.dynamicRealIPMiddleware)
	r.Use(g.ipBlockMiddleware)
	r.Use(middleware.RequestID)
	if svc.Config != nil && svc.Config.AccessLog {
		r.Use(accessLogMiddleware)
	}
	r.Use(g.recoverMiddleware)
	r.Use(securityHeadersMiddleware)
	r.Use(g.dynamicCORSMiddleware)
	r.Use(g.csrfProtectionMiddleware)
	r.Use(gzipMiddleware)
	r.Use(g.optionalAuthMiddleware)
	r.Use(g.geoBlockMiddleware)
	r.Use(g.guestBrowsingMiddleware)
	r.Use(g.rateLimitMiddleware)

	// REST API v1
	r.Route("/api/v1", func(api chi.Router) {
		// Health, Config & Public Instance Rules
		api.Get("/health", g.handleHealth)
		api.Head("/health", g.handleHealth)
		api.Get("/config", g.handleConfig)
		api.Get("/rules", g.handleRules)

		// Moderation Reports (authenticated users)
		api.Post("/reports", g.handleCreateReport)

		// First-run Setup Wizard
		api.Get("/setup/status", g.handleSetupStatus)
		api.Post("/setup/test-db", g.handleSetupTestDB)
		api.Post("/setup/test-cache", g.handleSetupTestCache)
		api.Post("/setup/complete", g.handleSetupComplete)

		// Superadmin & Moderation Control Plane
		api.Route("/admin", func(admin chi.Router) {
			// Moderation reports queue (accessible to superadmin and moderator staff)
			admin.Group(func(staff chi.Router) {
				staff.Use(g.requireStaff)
				staff.Get("/reports", g.handleAdminListReports)
				staff.Post("/reports/{id}/resolve", g.handleAdminResolveReport)
			})

			// Superadmin-only instance control plane
			admin.Group(func(sa chi.Router) {
				sa.Use(g.requireSuperadmin)
				sa.Get("/overview", g.handleAdminOverview)
				sa.Get("/settings", g.handleAdminGetSettings)
				sa.Patch("/settings", g.handleAdminUpdateSettings)
				sa.Post("/test-smtp", g.handleAdminTestSMTP)
				sa.Get("/invites", g.handleAdminListInvites)
				sa.Post("/invites", g.handleAdminCreateInvite)
				sa.Delete("/invites/{code}", g.handleAdminRevokeInvite)
				sa.Get("/users", g.handleAdminListUsers)
				sa.Post("/users/{handle}/suspend", g.handleAdminSuspendUser)
				sa.Post("/users/{handle}/restore", g.handleAdminRestoreUser)
				sa.Post("/users/{handle}/role", g.handleAdminSetUserRole)
				sa.Post("/users/{handle}/force-logout", g.handleAdminForceLogoutUser)
				sa.Delete("/users/{handle}", g.handleAdminDeleteUser)
				sa.Post("/maintenance/flush-views", g.handleAdminFlushViews)
				sa.Post("/maintenance/rebuild-timelines", g.handleAdminRebuildTimelines)
				sa.Post("/maintenance/prune-sessions", g.handleAdminPruneSessions)
				sa.Get("/export-config", g.handleAdminExportConfig)
				sa.Get("/audit-logs", g.handleAdminListAuditLogs)

				// Offline GeoIP management
				sa.Get("/geoip/status", g.handleAdminGeoIPStatus)
				sa.Post("/geoip/upload", g.handleAdminGeoIPUpload)
				sa.Post("/geoip/test", g.handleAdminGeoIPTest)
			})
		})

		// Auth & TOTP 2FA (Gizmoduck)
		api.Post("/auth/register", g.handleRegister)
		api.Post("/auth/login", g.handleLogin)
		api.Post("/auth/logout", g.handleLogout)
		api.Get("/auth/me", g.handleMe)
		api.Post("/auth/2fa/verify", g.handleVerify2FA)
		api.Post("/auth/2fa/setup", g.handleBegin2FASetup)
		api.Post("/auth/2fa/confirm", g.handleConfirm2FASetup)
		api.Post("/auth/2fa/disable", g.handleDisable2FA)

		// Current user profile, settings, export, muted words & safety lists
		api.Patch("/users/me", g.handleUpdateMe)
		api.Patch("/users/me/settings", g.handleUpdateMySettings)
		api.Get("/users/me/muted", g.handleMyMuted)
		api.Get("/users/me/blocked", g.handleMyBlocked)
		api.Get("/me/muted", g.handleMyMuted)
		api.Get("/me/blocked", g.handleMyBlocked)
		api.Get("/me/export", g.handleAccountExport)
		api.Get("/me/muted-words", g.handleListMutedWords)
		api.Post("/me/muted-words", g.handleAddMutedWord)
		api.Delete("/me/muted-words/{id}", g.handleDeleteMutedWord)

		// Protected account follow requests
		api.Get("/follow-requests", g.handleListFollowRequests)
		api.Post("/follow-requests/{handle}/approve", g.handleApproveFollowRequest)
		api.Delete("/follow-requests/{handle}", g.handleDeclineFollowRequest)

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

		// Posts (Tweetypie), Edits, Polls, Pinning & Engagement
		api.Post("/posts", g.handleCreatePost)
		api.Post("/posts/views", g.handleRecordViews)
		api.Get("/posts/{id}", g.handleGetPost)
		api.Patch("/posts/{id}", g.handleEditPost)
		api.Delete("/posts/{id}", g.handleDeletePost)
		api.Get("/posts/{id}/history", g.handlePostEditHistory)
		api.Post("/posts/{id}/poll/vote", g.handleVotePoll)
		api.Post("/posts/{id}/pin", g.handlePinPost)
		api.Delete("/posts/{id}/pin", g.handleUnpinPost)
		api.Post("/posts/{id}/like", g.handleLikePost)
		api.Delete("/posts/{id}/like", g.handleUnlikePost)
		api.Post("/posts/{id}/repost", g.handleRepost)
		api.Delete("/posts/{id}/repost", g.handleUnrepost)
		api.Post("/posts/{id}/bookmark", g.handleBookmark)
		api.Delete("/posts/{id}/bookmark", g.handleUnbookmark)

		// Bookmarks & Bookmark Folders
		api.Get("/bookmarks", g.handleListBookmarks)
		api.Delete("/bookmarks", g.handleClearBookmarks)
		api.Patch("/bookmarks/{post_id}", g.handleAssignBookmarkFolder)
		api.Get("/bookmark-folders", g.handleListBookmarkFolders)
		api.Post("/bookmark-folders", g.handleCreateBookmarkFolder)
		api.Patch("/bookmark-folders/{id}", g.handleRenameBookmarkFolder)
		api.Delete("/bookmark-folders/{id}", g.handleDeleteBookmarkFolder)

		// Drafts & Scheduled Posts
		api.Get("/drafts", g.handleListDrafts)
		api.Post("/drafts", g.handleCreateDraft)
		api.Patch("/drafts/{id}", g.handleUpdateDraft)
		api.Delete("/drafts/{id}", g.handleDeleteDraft)

		// Chronological Lists & Pinned Lists
		api.Get("/lists", g.handleListLists)
		api.Post("/lists", g.handleCreateList)
		api.Get("/lists/pinned", g.handleListPinnedLists)
		api.Get("/lists/{id}", g.handleGetList)
		api.Patch("/lists/{id}", g.handleUpdateList)
		api.Delete("/lists/{id}", g.handleDeleteList)
		api.Post("/lists/{id}/members/{handle}", g.handleAddListMember)
		api.Delete("/lists/{id}/members/{handle}", g.handleRemoveListMember)
		api.Post("/lists/{id}/pin", g.handlePinList)
		api.Delete("/lists/{id}/pin", g.handleUnpinList)
		api.Get("/lists/{id}/timeline", g.handleListTimeline)

		// Starter Packs
		api.Get("/starter-packs", g.handleListStarterPacks)
		api.Post("/starter-packs", g.handleCreateStarterPack)
		api.Get("/starter-packs/{slug}", g.handleGetStarterPack)
		api.Post("/starter-packs/{slug}/follow-all", g.handleFollowAllStarterPack)
		api.Delete("/starter-packs/{id}", g.handleDeleteStarterPack)

		// Timelines & Read-Position Markers (strictly reverse-chronological)
		api.Get("/timelines/following", g.handleFollowingTimeline)
		api.Get("/timelines/latest", g.handleLatestTimeline)
		api.Get("/timelines/marker", g.handleGetTimelineMarker)
		api.Put("/timelines/marker", g.handlePutTimelineMarker)

		// Private 1:1 Direct Messages
		api.Get("/dms", g.handleListDMConversations)
		api.Post("/dms/with/{handle}", g.handleOpenDMWith)
		api.Get("/dms/{conv_id}/messages", g.handleListDMMessages)
		api.Post("/dms/{conv_id}/messages", g.handleSendDMMessage)
		api.Post("/dms/{conv_id}/read", g.handleMarkDMRead)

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

	// Native RSS 2.0 XML Feeds
	r.Get("/rss/users/{handle}.xml", g.handleRSSUserFeed)
	r.Get("/rss/tags/{tag}.xml", g.handleRSSTagFeed)
	r.Get("/rss/lists/{id}.xml", g.handleRSSListFeed)
	r.Get("/{handle}.rss", g.handleRSSUserFeed)

	// GraphQL BFF
	r.Post("/graphql", g.handleGraphQL)

	// Local static media serving
	r.Get("/media/{filename}", g.handleServeMedia)
	r.Head("/media/{filename}", g.handleServeMedia)

	// Built SPA static assets (disk override or embedded web/dist) + client-side fallback
	staticDir := "./web/dist"
	basePath := ""
	if svc.Config != nil {
		if strings.TrimSpace(svc.Config.StaticDir) != "" {
			staticDir = svc.Config.StaticDir
		}
		basePath = svc.Config.BasePath
	}
	spaHandler := newSPAHandler(staticDir, basePath)
	r.NotFound(spaHandler.ServeHTTP)

	if basePath != "" {
		return basePathHandler(basePath, r)
	}

	return r
}

func basePathHandler(basePath string, next http.Handler) http.Handler {
	prefix := basePath + "/"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == basePath {
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			if r2.URL.RawPath != "" {
				r2.URL.RawPath = "/"
			}
			next.ServeHTTP(w, r2)
			return
		}
		if strings.HasPrefix(r.URL.Path, prefix) {
			r2 := r.Clone(r.Context())
			r2.URL.Path = strings.TrimPrefix(r2.URL.Path, basePath)
			if r2.URL.RawPath != "" && strings.HasPrefix(r2.URL.RawPath, prefix) {
				r2.URL.RawPath = strings.TrimPrefix(r2.URL.RawPath, basePath)
			}
			next.ServeHTTP(w, r2)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func parseIPAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	if host, _, err := net.SplitHostPort(s); err == nil && host != "" {
		s = host
	}
	s = strings.Trim(s, "[]")
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func isPrivateOrLoopback(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate()
}

// extractTrustedClientIP resolves the client IP without trusting spoofing-prone
// headers such as True-Client-IP. Proxy headers (X-Forwarded-For, X-Real-IP) are
// inspected ONLY when trustProxy is true AND the direct TCP peer is loopback or
// private/RFC1918/ULA. For X-Forwarded-For, hops are walked right-to-left and
// the rightmost non-private/non-loopback IP is selected (falling back to the
// leftmost valid IP only if all hops are private/LAN).
func extractTrustedClientIP(r *http.Request, trustProxy bool) string {
	if r == nil {
		return ""
	}
	peerAddr, peerOK := parseIPAddr(r.RemoteAddr)
	if !trustProxy || !peerOK || !isPrivateOrLoopback(peerAddr) {
		if peerOK {
			return peerAddr.String()
		}
		return ""
	}

	var xffHops []string
	for _, hdr := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(hdr, ",") {
			if p := strings.TrimSpace(part); p != "" {
				xffHops = append(xffHops, p)
			}
		}
	}

	if len(xffHops) > 0 {
		var leftmostValid string
		for i := len(xffHops) - 1; i >= 0; i-- {
			addr, ok := parseIPAddr(xffHops[i])
			if !ok {
				continue
			}
			leftmostValid = addr.String()
			if !isPrivateOrLoopback(addr) {
				return addr.String()
			}
		}
		if leftmostValid != "" {
			return leftmostValid
		}
		return peerAddr.String()
	}

	if xRealIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); xRealIP != "" {
		if addr, ok := parseIPAddr(xRealIP); ok {
			return addr.String()
		}
	}

	return peerAddr.String()
}

func peerIsPrivateOrLoopback(remoteAddr string) bool {
	addr, ok := parseIPAddr(remoteAddr)
	return ok && isPrivateOrLoopback(addr)
}

func isTrustedProxyRequest(r *http.Request, trustProxy bool) bool {
	if !trustProxy || r == nil {
		return false
	}
	if trusted, ok := trustedProxyPeerFromContext(r.Context()); ok {
		return trusted
	}
	return peerIsPrivateOrLoopback(r.RemoteAddr)
}

func (g *gateway) isTrustedProxyRequest(r *http.Request) bool {
	return isTrustedProxyRequest(r, g.isTrustProxy())
}

func newTrustedRealIPMiddleware(trustProxyFn func() bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			trustProxy := trustProxyFn != nil && trustProxyFn()
			peerAddr, peerOK := parseIPAddr(r.RemoteAddr)
			peerIsLocal := peerOK && isPrivateOrLoopback(peerAddr)
			r = r.WithContext(withTrustedProxyPeer(r.Context(), peerIsLocal))
			if trustProxy && peerIsLocal {
				if ip := extractTrustedClientIP(r, true); ip != "" {
					r.RemoteAddr = net.JoinHostPort(ip, "0")
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (g *gateway) dynamicRealIPMiddleware(next http.Handler) http.Handler {
	return newTrustedRealIPMiddleware(g.isTrustProxy)(next)
}

func (g *gateway) ipBlockMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Never block local health checks or loopback peers so allowed_ips never breaks Docker HEALTHCHECK.
		if r.URL.Path == "/api/v1/health" {
			next.ServeHTTP(w, r)
			return
		}
		ipStr := clientIP(r)
		if addr, ok := parseIPAddr(ipStr); ok && addr.IsLoopback() {
			next.ServeHTTP(w, r)
			return
		}
		if g.svc.Instance != nil && g.svc.Instance.IsIPBlocked(ipStr) {
			writeError(w, model.ErrForbidden("Access denied by instance IP policy"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (g *gateway) dynamicCORSMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" && g.isAllowedCORSOrigin(origin) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Add("Vary", "Origin")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS, HEAD")
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Setup-Token, Accept, X-Requested-With")
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isUnsafeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func hasBearerAuth(r *http.Request) bool {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	return len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") && strings.TrimSpace(authz[7:]) != ""
}

func hasSessionCookie(r *http.Request) bool {
	if c, err := r.Cookie(SessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return true
	}
	if c, err := r.Cookie(AltSessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return true
	}
	return false
}

func normalizeOrigin(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" || strings.EqualFold(s, "null") {
		return strings.ToLower(s)
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.ToLower(s)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		return scheme + "://" + host + ":" + port
	}
	return scheme + "://" + host
}

func (g *gateway) isAllowedCORSOrigin(origin string) bool {
	if origin == "" || strings.EqualFold(origin, "null") || g.svc.Instance == nil {
		return false
	}
	normOrigin := normalizeOrigin(origin)
	for _, candidate := range g.svc.Instance.Policies().AllowedCORSOrigins {
		c := strings.TrimSpace(candidate)
		if c == "" || strings.EqualFold(c, "null") {
			continue
		}
		if normalizeOrigin(c) == normOrigin {
			return true
		}
	}
	return false
}

func (g *gateway) csrfProtectionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isUnsafeMethod(r.Method) {
			next.ServeHTTP(w, r)
			return
		}
		// Skip requests that are not cookie-authenticated (e.g., Bearer-token API clients
		// or unauthenticated requests carrying no session cookie).
		if hasBearerAuth(r) || !hasSessionCookie(r) {
			next.ServeHTTP(w, r)
			return
		}

		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			if g.isAllowedCORSOrigin(origin) {
				next.ServeHTTP(w, r)
				return
			}
			effectiveOrigin, _ := detectOriginAndHost(r, g.isTrustedProxyRequest(r))
			if effectiveOrigin != "" && normalizeOrigin(origin) == normalizeOrigin(effectiveOrigin) {
				next.ServeHTTP(w, r)
				return
			}
			writeError(w, model.ErrForbidden("Cross-origin request blocked"))
			return
		}

		if secFetchSite := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); strings.EqualFold(secFetchSite, "cross-site") {
			writeError(w, model.ErrForbidden("Cross-origin request blocked"))
			return
		}

		next.ServeHTTP(w, r)
	})
}

func (g *gateway) guestBrowsingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.svc.Instance == nil || g.svc.Instance.Policies().AllowGuestBrowsing {
			next.ServeHTTP(w, r)
			return
		}
		if viewerFromContext(r.Context()) != nil {
			next.ServeHTTP(w, r)
			return
		}
		path := r.URL.Path
		if isGuestRestrictedPath(path) && !isGuestExemptPath(path) {
			writeError(w, model.ErrUnauthorized("Sign in required to browse this instance"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isGuestRestrictedPath(p string) bool {
	return p == "/api" || strings.HasPrefix(p, "/api/") ||
		p == "/graphql" || strings.HasPrefix(p, "/graphql/") ||
		p == "/rss" || strings.HasPrefix(p, "/rss/") ||
		strings.HasSuffix(p, ".rss") ||
		p == "/media" || strings.HasPrefix(p, "/media/")
}

func isGuestExemptPath(p string) bool {
	return p == "/api/v1/health" ||
		p == "/api/v1/config" ||
		p == "/api/v1/rules" ||
		p == "/api/v1/instance/rules" ||
		p == "/api/v1/auth/login" ||
		p == "/api/v1/auth/register" ||
		p == "/api/v1/auth/2fa/verify" ||
		p == "/api/v1/auth/logout" ||
		p == "/api/v1/auth/me" ||
		p == "/api/v1/setup" ||
		strings.HasPrefix(p, "/api/v1/setup/")
}

const (
	authRateLimitWindow   = 15 * time.Minute
	authRateLimitMaxKeys  = 4096
	defaultLoginAttempts  = 15
)

type authRateLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
	ops      uint64
}

func newAuthRateLimiter() *authRateLimiter {
	return &authRateLimiter{
		attempts: make(map[string][]time.Time, 64),
	}
}

func (a *authRateLimiter) allow(ip string, limit int, now time.Time) bool {
	if limit <= 0 {
		limit = defaultLoginAttempts
	}
	cutoff := now.Add(-authRateLimitWindow)

	a.mu.Lock()
	defer a.mu.Unlock()

	a.ops++
	if a.ops%256 == 0 || len(a.attempts) > authRateLimitMaxKeys {
		for k, ts := range a.attempts {
			kept := ts[:0]
			for _, t := range ts {
				if t.After(cutoff) {
					kept = append(kept, t)
				}
			}
			if len(kept) == 0 {
				delete(a.attempts, k)
			} else {
				a.attempts[k] = kept
			}
		}
		if len(a.attempts) > authRateLimitMaxKeys {
			for k := range a.attempts {
				delete(a.attempts, k)
				if len(a.attempts) <= authRateLimitMaxKeys/2 {
					break
				}
			}
		}
	}

	ts := a.attempts[ip]
	kept := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= limit {
		a.attempts[ip] = kept
		return false
	}
	kept = append(kept, now)
	a.attempts[ip] = kept
	return true
}

func (g *gateway) loginAttemptsPer15m() int {
	if g.svc.Instance != nil {
		if v := g.svc.Instance.Policies().LoginAttemptsPer15m; v > 0 {
			return v
		}
	}
	return defaultLoginAttempts
}

func (g *gateway) allowAuthAttempt(w http.ResponseWriter, r *http.Request) bool {
	if g.authLimiter == nil {
		return true
	}
	if !g.authLimiter.allow(clientIP(r), g.loginAttemptsPer15m(), time.Now()) {
		w.Header().Set("Retry-After", "900")
		writeError(w, model.ErrRateLimited())
		return false
	}
	return true
}

func accessLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		status := ww.Status()
		if status == 0 {
			status = http.StatusOK
		}
		log.Printf("%s %s -> %d (%s)", r.Method, r.URL.RequestURI(), status, time.Since(start).Round(time.Microsecond))
	})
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
	rpsBits   atomic.Uint64
	burstBits atomic.Uint64
	shards    [rateLimitShards]rateShard
}

func newRateLimiter(rps float64) *rateLimiter {
	rl := &rateLimiter{}
	rl.SetRPS(rps)
	for i := range rl.shards {
		rl.shards[i].buckets = make(map[string]*tokenBucket, 64)
	}
	return rl
}

// SetRPS hot-updates the live rate limit RPS and burst capacity without restarting the server.
func (rl *rateLimiter) SetRPS(rps float64) {
	if rps <= 0 {
		rps = 100
	}
	burst := math.Max(rps*2, 2)
	if rps >= 20 {
		burst = math.Max(burst, 50)
	}
	rl.rpsBits.Store(math.Float64bits(rps))
	rl.burstBits.Store(math.Float64bits(burst))
}

func (rl *rateLimiter) allow(key string) bool {
	rps := math.Float64frombits(rl.rpsBits.Load())
	burst := math.Float64frombits(rl.burstBits.Load())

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
			tokens:   burst - 1,
			lastSeen: now,
		}
		return true
	}

	elapsed := now.Sub(b.lastSeen).Seconds()
	if elapsed > 0 {
		b.tokens = math.Min(burst, b.tokens+elapsed*rps)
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
		strings.HasPrefix(ct, "application/rss+xml") ||
		strings.HasPrefix(ct, "application/xml") ||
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
