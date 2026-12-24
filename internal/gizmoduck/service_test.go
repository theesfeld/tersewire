package gizmoduck

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
	"github.com/theesfeld/tersewire/internal/totp"
)

func TestValidateBioRejectsLinks(t *testing.T) {
	forbiddenBios := []struct {
		name string
		bio  string
	}{
		{"http scheme", "Visit http://example.com for details"},
		{"https scheme", "Check out https://tersewire.example/posts"},
		{"uppercase https", "HTTPS://EXAMPLE.COM/path?a=1&b=2"},
		{"ftp scheme", "Mirror at ftp://files.example.org/pub"},
		{"ftps scheme", "Secure ftps://files.example.org"},
		{"mailto scheme", "Reach me at mailto:ada@example.com"},
		{"tg scheme", "Channel tg://resolve?domain=news"},
		{"protocol relative", "Look at //example.org/test"},
		{"www lowercase", "Find me at www.example.com"},
		{"www uppercase", "WWW.EXAMPLE.ORG"},
		{"www in parens", "Builder (www.mysite.dev)"},
		{"bare com", "My site is example.com"},
		{"bare com uppercase", "Check EXAMPLE.COM"},
		{"bare shortener x.co", "Read more at x.co/abc"},
		{"bare shortener t.co", "Link: t.co/12345"},
		{"bare linktr.ee", "All links: linktr.ee/foo"},
		{"bare github with path", "Code at github.com/u"},
		{"subdomain org", "Docs at sub.domain.org"},
		{"deep subdomain dev", "a.b.c.example.dev"},
		{"bare io", "API at tersewire.io"},
		{"bare ai", "Notes at notes.ai"},
		{"bare app", "Try my.app today"},
		{"bare gg", "Join server.gg/abc"},
		{"bare me", "Reach t.me/channel"},
		{"bare tv", "Streaming at twitch.tv/ada"},
		{"bare xyz", "Portfolio on ada.xyz"},
		{"bare ly", "Short bit.ly/3abc"},
		{"bare cc", "tiny.cc/123"},
		{"bare sh", "deploy.sh"},
		{"bare to", "go.to/notes"},
		{"bare uk", "news.bbc.co.uk"},
		{"bare de", "heise.de"},
		{"bare jp", "example.jp"},
		{"bare social", "mastodon.social"},
		{"bare bio", "links.bio"},
		{"bare world", "hello.world"},
		{"bare cloud", "myhost.cloud"},
		{"bare design", "ada.design"},
		{"bare works", "studio.works"},
		{"bare with port", "example.com:8080"},
		{"bare after ellipsis", "Check this out...example.com"},
		{"bare after code token no space", "Node.js,example.com"},
		{"bare email domain", "Contact ada@example.com"},
		{"punycode domain", "xn--bcher-kva.example"},
		{"punycode com", "xn--80ak6aa92e.com"},
		{"one dot leader U+2024", "example\u2024com"},
		{"fullwidth dot U+FF0E", "example\uFF0Ecom"},
		{"ideographic dot U+3002", "example\u3002com"},
		{"glued middle dot", "example\u00B7com"},
		{"bracket dot spaced", "example [dot] com"},
		{"bracket dot tight", "example[dot]com"},
		{"paren dot spaced", "example (dot) org"},
		{"paren dot tight", "example(dot)io"},
		{"brace dot", "example{dot}dev"},
		{"bracket literal dot", "example[.]com"},
		{"paren literal dot", "example (.) net"},
		{"spoken dot com", "Find me at myblog dot com"},
		{"zero-width char in domain", "ex\u200Bample.com"},
		{"zero-width char before dot", "example\uFEFF.io"},
		{"zero-width char in scheme", "ht\u200Ctps://example.com"},
		{"fullwidth ascii url", "\uFF48\uFF54\uFF54\uFF50\uFF53\uFF1A\uFF0F\uFF0F\uFF45\uFF58\uFF41\uFF4D\uFF50\uFF4C\uFF45\uFF0E\uFF43\uFF4F\uFF4D"},
		{"fullwidth bare domain", "\uFF45\uFF58\uFF41\uFF4D\uFF50\uFF4C\uFF45\uFF0E\uFF43\uFF4F\uFF4D"},
		{"ipv4 bare", "Server at 192.168.1.1"},
		{"ipv4 with path", "DNS 8.8.8.8/query"},
		{"ipv4 with port", "Local 127.0.0.1:8080"},
		{"custom tld with path", "Read foo.museum/archive"},
		{"unicode Cf function application in scheme and domain", "ht\u2061tps://ex\u2061ample.c\u2061om"},
		{"unicode Cf invisible times in domain", "ex\u2062ample.com"},
		{"unicode CGJ U+034F before dot", "example\u034f.com"},
		{"unicode Mongolian vowel separator U+180E", "example\u180e.com"},
		{"unicode IDN domain cafe.com", "caf\u00e9.com"},
		{"unicode IDN domain buecher.de", "b\u00fccher.de"},
		{"unicode IDN after www", "www.caf\u00e9.com"},
		{"unicode IDN spoken dot", "Find me at caf\u00e9 dot com"},
		{"unicode IDN protocol relative", "Look at //b\u00fccher.de/catalog"},
		{"leading hyphen bare domain with path", "-example.com/shop"},
		{"leading hyphen linktr.ee", "-linktr.ee/spam"},
		{"leading hyphen after space", "Shop at -example.com/deals"},
		{"double leading hyphen domain", "--example.com/promo"},
		{"leading hyphen custom tld with path", "-foo.museum/archive"},
		{"leading hyphen spoken dot", "-example dot com"},
		{"leading hyphen spoken dot after space", "Visit -myblog dot org"},
		{"leading hyphen punycode", "-xn--bcher-kva.example"},
		{"hyphenated domain label", "foo-bar.com"},
		{"variation selector VS15 inside domain", "ex\uFE0Eample.com"},
		{"variation selector VS16 before dot", "example\uFE0F.com"},
		{"variation selector VS1 inside TLD", "example.c\uFE00om"},
		{"variation selector VS16 in scheme", "ht\uFE0Ftps://example.com"},
		{"variation selector supplement U+E0100 in domain", "ex\U000E0100ample.com"},
		{"variation selector supplement U+E01EF before dot", "example\U000E01EF.io"},
		{"variation selector in spoken dot", "example\uFE0F dot c\U000E0101om"},
	}

	for _, tc := range forbiddenBios {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBio(tc.bio)
			if err == nil {
				t.Fatalf("expected BioLinksForbidden for %q, got nil", tc.bio)
			}
			var appErr *model.AppError
			if !errors.As(err, &appErr) {
				t.Fatalf("expected *model.AppError, got %T: %v", err, err)
			}
			if appErr.Status != http.StatusUnprocessableEntity || appErr.Code != model.ErrCodeBioLinksForbidden {
				t.Fatalf("expected 422 BIO_LINKS_FORBIDDEN for %q, got %d %s", tc.bio, appErr.Status, appErr.Code)
			}
		})
	}
}

func TestValidateBioAllowsValidProse(t *testing.T) {
	validBios := []struct {
		name string
		bio  string
	}{
		{"empty", ""},
		{"prose with mentions and hashtags", "I build systems. Sometimes fast. Also @mentions and #hashtags!"},
		{"version numbers", "Go 1.24 + Postgres 16"},
		{"semver short", "v2.0"},
		{"semver full", "Shipping v2.1.3-rc1 daily"},
		{"cpp", "C++ and Rust kernel hacker"},
		{"nodejs", "Node.js"},
		{"nodejs with slash", "Node.js/React + PostgreSQL + Redis"},
		{"hyphenated code filename", "Maintaining my-tool.js/v2 and cli-helper.go"},
		{"code filenames", "Writing main.py, lib.rs, main.go, and README.md"},
		{"spaced middle dot separators", "Engineer \u00B7 Distributed Systems \u00B7 Coffee"},
		{"abbreviations", "Ph.D. in CS, U.S. based, e.g. compilers & databases"},
		{"ellipsis", "Hello, World! Building fast software..."},
		{"mr and dr", "Dr.Who fan and Mr.Robot enthusiast"},
		{"exact 160 ascii", strings.Repeat("a", 160)},
		{"exact 160 combining accents", strings.Repeat("e\u0301", 160)},
		{"exact 160 zwj emojis", strings.Repeat("\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466", 160)},
	}

	for _, tc := range validBios {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateBio(tc.bio); err != nil {
				t.Fatalf("expected valid bio %q to pass, got error: %v", tc.bio, err)
			}
		})
	}
}

func TestValidateBioLengthLimit(t *testing.T) {
	cases := []struct {
		name string
		bio  string
	}{
		{"161 ascii", strings.Repeat("a", 161)},
		{"161 emojis", strings.Repeat("\U0001F680", 161)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateBio(tc.bio)
			var appErr *model.AppError
			if !errors.As(err, &appErr) || appErr.Status != http.StatusUnprocessableEntity || appErr.Code != model.ErrCodeValidationError {
				t.Fatalf("expected 422 VALIDATION_ERROR for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestArgon2idPasswordHashing(t *testing.T) {
	password := "correct-horse-battery-staple-2026!"

	h1, err := HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword 1: %v", err)
	}
	h2, err := HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword 2: %v", err)
	}

	if !strings.HasPrefix(h1, "$argon2id$v=19$") {
		t.Fatalf("expected PHC argon2id prefix, got %q", h1)
	}
	if h1 == h2 {
		t.Fatal("expected distinct random salts to produce distinct hashes")
	}

	ok, err := VerifyPassword(password, h1)
	if err != nil || !ok {
		t.Fatalf("expected valid password to verify true, got ok=%v err=%v", ok, err)
	}

	ok, err = VerifyPassword("wrong-password", h1)
	if err != nil || ok {
		t.Fatalf("expected wrong password to verify false, got ok=%v err=%v", ok, err)
	}

	if _, err := VerifyPassword(password, "not-a-phc-hash"); err == nil {
		t.Fatal("expected error for malformed PHC hash")
	}
}

type testEnv struct {
	pool *pgxpool.Pool
	rdb  *redis.Client
	sf   *snowflake.Generator
	svc  *Service
}

func setupTestEnv(t *testing.T) *testEnv {
	t.Helper()

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	}
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379/0"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := storage.NewPostgresPool(ctx, dbURL)
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	rdb, err := storage.NewRedisClient(ctx, redisURL)
	if err != nil {
		pool.Close()
		t.Fatalf("NewRedisClient: %v", err)
	}
	if err := storage.RunMigrations(ctx, pool); err != nil {
		_ = rdb.Close()
		pool.Close()
		t.Fatalf("RunMigrations: %v", err)
	}

	sf, err := snowflake.New(1, 1)
	if err != nil {
		_ = rdb.Close()
		pool.Close()
		t.Fatalf("snowflake.New: %v", err)
	}

	cfg := &config.Config{SessionTTL: 24 * time.Hour}
	svc := New(pool, rdb, sf, cfg)

	t.Cleanup(func() {
		_ = rdb.Close()
		pool.Close()
	})

	return &testEnv{pool: pool, rdb: rdb, sf: sf, svc: svc}
}

func cleanupUsers(t *testing.T, pool *pgxpool.Pool, rdb *redis.Client, userIDs []int64, handles []string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if len(userIDs) > 0 {
			_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = ANY($1)`, userIDs)
			keys := make([]string, 0, len(userIDs)+len(handles))
			for _, id := range userIDs {
				keys = append(keys, userCacheKey(id))
			}
			for _, h := range handles {
				keys = append(keys, handleCacheKey(strings.ToLower(h)))
			}
			_ = rdb.Del(ctx, keys...).Err()
		}
	})
}

func uniqueSuffix() string {
	return fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000)
}

func TestGizmoduckRegisterLoginSessionsAndCollisions(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	suf := uniqueSuffix()
	handle := "Ada_" + suf
	email := "Ada." + suf + "@tersewire.local"
	password := "super-secret-pass-123"

	// Validation checks.
	if _, _, err := env.svc.Register(ctx, "ab", email, password, "Short"); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for 2-char handle, got %v", err)
	}
	if _, _, err := env.svc.Register(ctx, "bad-handle!", email, password, "Bad"); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for invalid handle chars, got %v", err)
	}
	for _, reserved := range []string{"home", "explore", "API", "graphql", "admin", "settings", "notifications", "bookmarks", "login", "register", "i"} {
		if _, _, err := env.svc.Register(ctx, reserved, email, password, "Reserved"); !isAppErr(err, model.ErrCodeValidationError) {
			t.Fatalf("expected validation error for reserved handle %q, got %v", reserved, err)
		}
	}
	if _, _, err := env.svc.Register(ctx, handle, "not-an-email", password, "Ada"); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for bad email, got %v", err)
	}
	if _, _, err := env.svc.Register(ctx, handle, email, "short7", "Ada"); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for short password, got %v", err)
	}

	// Register user.
	user, token, err := env.svc.Register(ctx, handle, email, password, "Ada Lovelace")
	if err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	cleanupUsers(t, env.pool, env.rdb, []int64{user.ID}, []string{user.Handle})
	if user.Handle != handle || user.DisplayName != "Ada Lovelace" || token == "" {
		t.Fatalf("unexpected registered user/token: %+v tokenLen=%d", user, len(token))
	}

	// Duplicate handle (different case) -> 409 CONFLICT.
	if _, _, err := env.svc.Register(ctx, strings.ToLower(handle), "other."+suf+"@tersewire.local", password, "Dup"); !isAppErr(err, model.ErrCodeConflict) {
		t.Fatalf("expected CONFLICT on duplicate handle, got %v", err)
	}

	// Duplicate email (different case) -> 409 CONFLICT.
	if _, _, err := env.svc.Register(ctx, "Other_"+suf, strings.ToUpper(email), password, "Dup"); !isAppErr(err, model.ErrCodeConflict) {
		t.Fatalf("expected CONFLICT on duplicate email, got %v", err)
	}

	// AuthenticateToken via Redis cache hit.
	authed, err := env.svc.AuthenticateToken(ctx, token)
	if err != nil || authed.ID != user.ID {
		t.Fatalf("AuthenticateToken (cached) failed: user=%+v err=%v", authed, err)
	}

	// Clear Redis session key to verify PG fallback + cache re-hydration.
	_, hexDigest := hashSessionToken(token)
	_ = env.rdb.Del(ctx, sessionCacheKey(hexDigest)).Err()
	authed, err = env.svc.AuthenticateToken(ctx, token)
	if err != nil || authed.ID != user.ID {
		t.Fatalf("AuthenticateToken (PG fallback) failed: user=%+v err=%v", authed, err)
	}

	// Login by handle (case-insensitive & with '@') and by email.
	for _, ident := range []string{strings.ToLower(handle), strings.ToUpper(handle), "@" + handle, strings.ToUpper(email)} {
		u, tok, loginErr := env.svc.Login(ctx, ident, password)
		if loginErr != nil || u.ID != user.ID || tok == "" {
			t.Fatalf("Login(%q) failed: user=%+v err=%v", ident, u, loginErr)
		}
		if err := env.svc.Logout(ctx, tok); err != nil {
			t.Fatalf("Logout(%q) failed: %v", ident, err)
		}
		if _, authErr := env.svc.AuthenticateToken(ctx, tok); !isAppErr(authErr, model.ErrCodeUnauthorized) {
			t.Fatalf("expected UNAUTHORIZED after Logout, got %v", authErr)
		}
	}

	// Wrong password & unknown user -> 401 UNAUTHORIZED.
	if _, _, err := env.svc.Login(ctx, handle, "wrong-password-123"); !isAppErr(err, model.ErrCodeUnauthorized) {
		t.Fatalf("expected UNAUTHORIZED for wrong password, got %v", err)
	}
	if _, _, err := env.svc.Login(ctx, "nobody_"+suf, password); !isAppErr(err, model.ErrCodeUnauthorized) {
		t.Fatalf("expected UNAUTHORIZED for unknown user, got %v", err)
	}

	// Expired session -> 401 UNAUTHORIZED.
	expiredToken, err := env.svc.CreateSession(ctx, user.ID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	expHash, expHex := hashSessionToken(expiredToken)
	_, err = env.pool.Exec(ctx, `UPDATE sessions SET expires_at = NOW() - INTERVAL '1 minute' WHERE token_hash = $1`, expHash)
	if err != nil {
		t.Fatalf("expire session: %v", err)
	}
	_ = env.rdb.Del(ctx, sessionCacheKey(expHex)).Err()
	if _, err := env.svc.AuthenticateToken(ctx, expiredToken); !isAppErr(err, model.ErrCodeUnauthorized) {
		t.Fatalf("expected UNAUTHORIZED for expired session, got %v", err)
	}
}

func TestGizmoduckProfileUpdateAndBatchHydration(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	suf := uniqueSuffix()

	u1, _, err := env.svc.Register(ctx, "User1_"+suf, "u1."+suf+"@tersewire.local", "password123", "User One")
	if err != nil {
		t.Fatalf("Register u1: %v", err)
	}
	u2, _, err := env.svc.Register(ctx, "User2_"+suf, "u2."+suf+"@tersewire.local", "password123", "User Two")
	if err != nil {
		t.Fatalf("Register u2: %v", err)
	}
	u3, _, err := env.svc.Register(ctx, "User3_"+suf, "u3."+suf+"@tersewire.local", "password123", "User Three")
	if err != nil {
		t.Fatalf("Register u3: %v", err)
	}
	cleanupUsers(t, env.pool, env.rdb, []int64{u1.ID, u2.ID, u3.ID}, []string{u1.Handle, u2.Handle, u3.Handle})

	// UpdateProfile rejects bio links with 422 BIO_LINKS_FORBIDDEN.
	badBio := "Check my site https://example.com"
	if _, err := env.svc.UpdateProfile(ctx, u1.ID, ProfilePatch{Bio: &badBio}); !isAppErr(err, model.ErrCodeBioLinksForbidden) {
		t.Fatalf("expected BIO_LINKS_FORBIDDEN on UpdateProfile, got %v", err)
	}

	// UpdateProfile rejects external avatar URLs and path traversal (Prime Directive #1: zero external assets).
	extAvatar := "https://cdn.example.com/avatar.png"
	if _, err := env.svc.UpdateProfile(ctx, u1.ID, ProfilePatch{AvatarURL: &extAvatar}); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected VALIDATION_ERROR for external avatar URL, got %v", err)
	}
	traversalBanner := "/media/../secret.png"
	if _, err := env.svc.UpdateProfile(ctx, u1.ID, ProfilePatch{BannerURL: &traversalBanner}); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected VALIDATION_ERROR for path traversal banner URL, got %v", err)
	}

	// Valid UpdateProfile updates fields and invalidates Redis cache.
	newName := "Ada Updated"
	goodBio := "Go 1.24 + Postgres 16. @mentions #tersewire"
	newLoc := "London"
	localAvatar := "/media/1871520193847193601"
	localBanner := "/media/1871520193847193602.png"
	updated, err := env.svc.UpdateProfile(ctx, u1.ID, ProfilePatch{
		DisplayName: &newName,
		Bio:         &goodBio,
		Location:    &newLoc,
		AvatarURL:   &localAvatar,
		BannerURL:   &localBanner,
	})
	if err != nil {
		t.Fatalf("UpdateProfile valid failed: %v", err)
	}
	if updated.DisplayName != newName || updated.Bio != goodBio || updated.Location != newLoc || updated.AvatarURL != localAvatar || updated.BannerURL != localBanner {
		t.Fatalf("unexpected updated user: %+v", updated)
	}

	// Re-fetch via GetByID and GetByHandle (case-insensitive) to verify fresh value after cache invalidation.
	fetchedByID, err := env.svc.GetByID(ctx, u1.ID)
	if err != nil || fetchedByID.Bio != goodBio {
		t.Fatalf("GetByID after update mismatch: %+v err=%v", fetchedByID, err)
	}
	fetchedByHandle, err := env.svc.GetByHandle(ctx, strings.ToLower(u1.Handle))
	if err != nil || fetchedByHandle.ID != u1.ID || fetchedByHandle.Bio != goodBio {
		t.Fatalf("GetByHandle after update mismatch: %+v err=%v", fetchedByHandle, err)
	}

	// Evict u2 from Redis so BatchGetByIDs exercises mixed Redis-hit + PG-miss path.
	env.svc.InvalidateUserCache(ctx, u2.ID)
	batchIDs, err := env.svc.BatchGetByIDs(ctx, []int64{u1.ID, u2.ID, u3.ID, u1.ID, 999999999999})
	if err != nil {
		t.Fatalf("BatchGetByIDs failed: %v", err)
	}
	if len(batchIDs) != 3 {
		t.Fatalf("expected 3 users in BatchGetByIDs, got %d", len(batchIDs))
	}
	if batchIDs[u1.ID].DisplayName != newName || batchIDs[u2.ID].Handle != u2.Handle || batchIDs[u3.ID].Handle != u3.Handle {
		t.Fatalf("unexpected BatchGetByIDs payload: %+v", batchIDs)
	}

	// Evict handle cache for u3 so BatchGetByHandles exercises mixed cache + PG fallback.
	_ = env.rdb.Del(ctx, handleCacheKey(strings.ToLower(u3.Handle))).Err()
	batchHandles, err := env.svc.BatchGetByHandles(ctx, []string{
		strings.ToUpper(u1.Handle),
		"@" + strings.ToLower(u2.Handle),
		u3.Handle,
		"nonexistent_" + suf,
	})
	if err != nil {
		t.Fatalf("BatchGetByHandles failed: %v", err)
	}
	if len(batchHandles) != 3 {
		t.Fatalf("expected 3 users in BatchGetByHandles, got %d", len(batchHandles))
	}
	if batchHandles[strings.ToLower(u1.Handle)].ID != u1.ID ||
		batchHandles[strings.ToLower(u2.Handle)].ID != u2.ID ||
		batchHandles[strings.ToLower(u3.Handle)].ID != u3.ID {
		t.Fatalf("unexpected BatchGetByHandles result: %+v", batchHandles)
	}
}

func isAppErr(err error, code model.ErrorCode) bool {
	var appErr *model.AppError
	return errors.As(err, &appErr) && appErr.Code == code
}

func TestDummyArgon2HashIsValidPHC(t *testing.T) {
	ok, err := VerifyPassword("some-random-password", dummyArgon2Hash)
	if err != nil {
		t.Fatalf("VerifyPassword rejected dummyArgon2Hash: %v", err)
	}
	if ok {
		t.Fatal("dummyArgon2Hash must never authenticate a real password")
	}
}

func TestGizmoduckRoleAndSuspension(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	suf := uniqueSuffix()

	// "setup" handle must be reserved.
	if _, _, err := env.svc.Register(ctx, "setup", "setup."+suf+"@tersewire.local", "password123", "Setup"); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected VALIDATION_ERROR for reserved handle 'setup', got %v", err)
	}

	u, token, err := env.svc.Register(ctx, "AdminTest_"+suf, "adm."+suf+"@tersewire.local", "password123", "Admin Candidate")
	if err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	cleanupUsers(t, env.pool, env.rdb, []int64{u.ID}, []string{u.Handle})

	if u.Role != "" || u.IsSuperadmin() {
		t.Fatalf("normal user should have empty Role, got %q", u.Role)
	}

	// Reject invalid role and unknown user.
	if err := env.svc.SetUserRole(ctx, u.ID, "owner"); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected VALIDATION_ERROR for invalid role, got %v", err)
	}
	if err := env.svc.SetUserRole(ctx, 999999999999, model.RoleSuperadmin); !isAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND for unknown user, got %v", err)
	}

	// Promote to moderator and verify IsModerator/IsStaff + PublicCopy strips internal role.
	if err := env.svc.SetUserRole(ctx, u.ID, model.RoleModerator); err != nil {
		t.Fatalf("SetUserRole moderator: %v", err)
	}
	modUser, err := env.svc.GetByID(ctx, u.ID)
	if err != nil || !modUser.IsModerator() || !modUser.IsStaff() || modUser.IsSuperadmin() {
		t.Fatalf("expected moderator from GetByID, got %+v err=%v", modUser, err)
	}
	if pub := modUser.PublicCopy(); pub.Role != "" || pub.IsStaff() {
		t.Fatalf("expected PublicCopy to strip moderator role, got %+v", pub)
	}

	// Promote to superadmin and verify cache invalidation + GetByID / GetByHandle / AuthenticateToken / Login.
	if err := env.svc.SetUserRole(ctx, u.ID, model.RoleSuperadmin); err != nil {
		t.Fatalf("SetUserRole superadmin: %v", err)
	}
	byID, err := env.svc.GetByID(ctx, u.ID)
	if err != nil || !byID.IsSuperadmin() {
		t.Fatalf("expected superadmin from GetByID, got %+v err=%v", byID, err)
	}
	byHandle, err := env.svc.GetByHandle(ctx, u.Handle)
	if err != nil || !byHandle.IsSuperadmin() {
		t.Fatalf("expected superadmin from GetByHandle, got %+v err=%v", byHandle, err)
	}
	authed, err := env.svc.AuthenticateToken(ctx, token)
	if err != nil || !authed.IsSuperadmin() {
		t.Fatalf("expected superadmin from AuthenticateToken, got %+v err=%v", authed, err)
	}
	loggedIn, loginTok, err := env.svc.Login(ctx, u.Handle, "password123")
	if err != nil || !loggedIn.IsSuperadmin() {
		t.Fatalf("expected superadmin from Login, got %+v err=%v", loggedIn, err)
	}

	// Batch hydration for public timelines must NEVER expose internal role.
	batchByID, err := env.svc.BatchGetByIDs(ctx, []int64{u.ID})
	if err != nil || batchByID[u.ID] == nil {
		t.Fatalf("BatchGetByIDs failed: %v", err)
	}
	if batchByID[u.ID].Role != "" {
		t.Fatalf("BatchGetByIDs must strip internal role, got %q", batchByID[u.ID].Role)
	}
	batchByHandle, err := env.svc.BatchGetByHandles(ctx, []string{u.Handle})
	if err != nil || batchByHandle[strings.ToLower(u.Handle)] == nil {
		t.Fatalf("BatchGetByHandles failed: %v", err)
	}
	if batchByHandle[strings.ToLower(u.Handle)].Role != "" {
		t.Fatalf("BatchGetByHandles must strip internal role, got %q", batchByHandle[strings.ToLower(u.Handle)].Role)
	}

	// Demote back to normal user.
	if err := env.svc.SetUserRole(ctx, u.ID, model.RoleUser); err != nil {
		t.Fatalf("SetUserRole user: %v", err)
	}
	demoted, err := env.svc.GetByID(ctx, u.ID)
	if err != nil || demoted.Role != "" || demoted.IsSuperadmin() {
		t.Fatalf("expected normal user after demotion, got %+v err=%v", demoted, err)
	}

	// Suspend user and verify 403 ACCOUNT_SUSPENDED on Login and AuthenticateToken (cached + uncached).
	if _, err := env.pool.Exec(ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, u.ID); err != nil {
		t.Fatalf("suspend user in db: %v", err)
	}
	env.svc.InvalidateUserCache(ctx, u.ID)

	if _, _, err := env.svc.Login(ctx, u.Handle, "password123"); !isAppErr(err, model.ErrCodeAccountSuspended) {
		t.Fatalf("expected ACCOUNT_SUSPENDED on Login, got %v", err)
	}
	// Wrong password on suspended account must still return UNAUTHORIZED (don't leak suspension before password check).
	if _, _, err := env.svc.Login(ctx, u.Handle, "wrong-password-123"); !isAppErr(err, model.ErrCodeUnauthorized) {
		t.Fatalf("expected UNAUTHORIZED for wrong password on suspended account, got %v", err)
	}
	if _, err := env.svc.AuthenticateToken(ctx, loginTok); !isAppErr(err, model.ErrCodeAccountSuspended) {
		t.Fatalf("expected ACCOUNT_SUSPENDED on cached AuthenticateToken, got %v", err)
	}
	// Clear Redis session cache and test PG fallback path.
	_, hexDigest := hashSessionToken(loginTok)
	_ = env.rdb.Del(ctx, sessionCacheKey(hexDigest)).Err()
	if _, err := env.svc.AuthenticateToken(ctx, loginTok); !isAppErr(err, model.ErrCodeAccountSuspended) {
		t.Fatalf("expected ACCOUNT_SUSPENDED on PG-fallback AuthenticateToken, got %v", err)
	}
}

type stubPolicyChecker struct {
	sessionTTLHours int
}

func (s *stubPolicyChecker) CheckHandleAllowed(_ string) error     { return nil }
func (s *stubPolicyChecker) CheckRegistrationEmail(_ string) error { return nil }
func (s *stubPolicyChecker) MinPasswordLength() int                { return 8 }
func (s *stubPolicyChecker) MaxBioChars() int                      { return 160 }
func (s *stubPolicyChecker) SessionTTLHours() int                  { return s.sessionTTLHours }

func TestCreateSessionHonorsLiveSessionTTLHours(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	suf := uniqueSuffix()

	u, _, err := env.svc.Register(ctx, "TTLTest_"+suf, "ttl."+suf+"@tersewire.local", "password123", "TTL Tester")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	cleanupUsers(t, env.pool, env.rdb, []int64{u.ID}, []string{u.Handle})

	checkSessionExpiry := func(rawTok string, wantDuration time.Duration) {
		t.Helper()
		tokenHash, _ := hashSessionToken(rawTok)
		var expiresAt time.Time
		if err := env.pool.QueryRow(ctx, `SELECT expires_at FROM sessions WHERE token_hash = $1`, tokenHash).Scan(&expiresAt); err != nil {
			t.Fatalf("query session expires_at: %v", err)
		}
		remaining := time.Until(expiresAt)
		if remaining < wantDuration-2*time.Minute || remaining > wantDuration+2*time.Minute {
			t.Fatalf("session expires_at remaining=%v, want ~%v", remaining, wantDuration)
		}
	}

	// 1. Live policy SessionTTLHours takes precedence over cfg.SessionTTL.
	pol := &stubPolicyChecker{sessionTTLHours: 6}
	env.svc.SetPolicyChecker(pol)
	defer env.svc.SetPolicyChecker(nil)

	tok6h, err := env.svc.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatalf("CreateSession (6h): %v", err)
	}
	checkSessionExpiry(tok6h, 6*time.Hour)

	// 2. Updating live policy takes effect immediately on the next CreateSession.
	pol.sessionTTLHours = 48
	tok48h, err := env.svc.CreateSession(ctx, u.ID)
	if err != nil {
		t.Fatalf("CreateSession (48h): %v", err)
	}
	checkSessionExpiry(tok48h, 48*time.Hour)

	// 3. When policy returns 0, falls back to cfg.SessionTTL (24h in setupTestEnv).
	pol.sessionTTLHours = 0
	if got := env.svc.sessionTTL(); got != env.svc.cfg.SessionTTL {
		t.Fatalf("expected fallback to cfg.SessionTTL (%v), got %v", env.svc.cfg.SessionTTL, got)
	}

	// 4. When both policy and cfg.SessionTTL are unset/zero, falls back to defaultSessionTTL (30d).
	bareSvc := New(env.pool, env.rdb, env.sf, &config.Config{})
	if got := bareSvc.sessionTTL(); got != defaultSessionTTL {
		t.Fatalf("expected fallback to defaultSessionTTL (%v), got %v", defaultSessionTTL, got)
	}
}

func TestPinPostLockOrderNoDeadlockAndValidation(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	suf := uniqueSuffix()

	alice, _, err := env.svc.Register(ctx, "pin_a_"+suf, "pin_a_"+suf+"@tersewire.local", "password1234", "Pin Alice")
	if err != nil {
		t.Fatalf("Register alice: %v", err)
	}
	bob, _, err := env.svc.Register(ctx, "pin_b_"+suf, "pin_b_"+suf+"@tersewire.local", "password1234", "Pin Bob")
	if err != nil {
		t.Fatalf("Register bob: %v", err)
	}
	cleanupUsers(t, env.pool, env.rdb, []int64{alice.ID, bob.ID}, []string{alice.Handle, bob.Handle})

	alicePostID := env.sf.MustNextID()
	bobPostID := env.sf.MustNextID()
	deletedPostID := env.sf.MustNextID()
	repostID := env.sf.MustNextID()
	emptyEntities := []byte(`{"mentions":[],"hashtags":[],"urls":[]}`)

	if _, err := env.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id)
		VALUES ($1, $2, 'Alice pin target', $3, $1),
		       ($4, $5, 'Bob foreign post', $3, $4)
	`, alicePostID, alice.ID, emptyEntities, bobPostID, bob.ID); err != nil {
		t.Fatalf("insert test posts: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id, deleted_at)
		VALUES ($1, $2, 'Already deleted', $3, $1, NOW())
	`, deletedPostID, alice.ID, emptyEntities); err != nil {
		t.Fatalf("insert deleted post: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id, repost_of_id)
		VALUES ($1, $2, '', $3, $1, $4)
	`, repostID, alice.ID, emptyEntities, bobPostID); err != nil {
		t.Fatalf("insert repost: %v", err)
	}

	// Reject deleted, foreign, repost, and non-existent posts.
	if err := env.svc.PinPost(ctx, alice.ID, deletedPostID); !isAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND pinning deleted post, got %v", err)
	}
	if err := env.svc.PinPost(ctx, alice.ID, bobPostID); !isAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected FORBIDDEN pinning foreign post, got %v", err)
	}
	if err := env.svc.PinPost(ctx, alice.ID, repostID); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected VALIDATION_ERROR pinning repost, got %v", err)
	}
	if err := env.svc.PinPost(ctx, alice.ID, env.sf.MustNextID()); !isAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND pinning missing post, got %v", err)
	}

	// 1. Concurrent tx locking posts(alicePostID) FOR UPDATE -> users(alice.ID) FOR UPDATE
	// must NEVER deadlock with PinPost(alice.ID, alicePostID).
	txA, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txA: %v", err)
	}
	defer func() { _ = txA.Rollback(ctx) }()

	var lockedID int64
	if err := txA.QueryRow(ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, alicePostID).Scan(&lockedID); err != nil {
		t.Fatalf("txA lock post: %v", err)
	}

	pinDone := make(chan error, 1)
	go func() {
		pinDone <- env.svc.PinPost(ctx, alice.ID, alicePostID)
	}()

	// Allow PinPost to reach its posts FOR KEY SHARE lock (must block BEFORE locking users).
	time.Sleep(80 * time.Millisecond)

	if err := txA.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, alice.ID).Scan(&lockedID); err != nil {
		t.Fatalf("txA lock user (deadlock if PinPost locked users before posts): %v", err)
	}
	if err := txA.Commit(ctx); err != nil {
		t.Fatalf("txA commit: %v", err)
	}

	if err := <-pinDone; err != nil {
		t.Fatalf("PinPost after txA commit: %v", err)
	}
	gotUser, err := env.svc.GetByID(ctx, alice.ID)
	if err != nil || gotUser.PinnedPostID == nil || *gotUser.PinnedPostID != alicePostID {
		t.Fatalf("expected PinnedPostID=%d, got user=%+v err=%v", alicePostID, gotUser, err)
	}

	// 2. Concurrent soft-delete holding posts FOR UPDATE -> users FOR UPDATE must cause
	// waiting PinPost to re-evaluate deleted_at IS NULL and cleanly return 404 NOT_FOUND.
	txB, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txB: %v", err)
	}
	defer func() { _ = txB.Rollback(ctx) }()

	if err := txB.QueryRow(ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, alicePostID).Scan(&lockedID); err != nil {
		t.Fatalf("txB lock post: %v", err)
	}
	if _, err := txB.Exec(ctx, `UPDATE posts SET deleted_at = NOW() WHERE id = $1`, alicePostID); err != nil {
		t.Fatalf("txB soft-delete post: %v", err)
	}

	pinDeletedDone := make(chan error, 1)
	go func() {
		pinDeletedDone <- env.svc.PinPost(ctx, alice.ID, alicePostID)
	}()

	time.Sleep(80 * time.Millisecond)

	if err := txB.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, alice.ID).Scan(&lockedID); err != nil {
		t.Fatalf("txB lock user: %v", err)
	}
	if _, err := txB.Exec(ctx, `UPDATE users SET pinned_post_id = NULL WHERE id = $1`, alice.ID); err != nil {
		t.Fatalf("txB clear pinned_post_id: %v", err)
	}
	if err := txB.Commit(ctx); err != nil {
		t.Fatalf("txB commit: %v", err)
	}
	env.svc.InvalidateUserCache(ctx, alice.ID)

	if err := <-pinDeletedDone; !isAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND when post was concurrently soft-deleted, got %v", err)
	}
	gotAfterDelete, err := env.svc.GetByID(ctx, alice.ID)
	if err != nil || gotAfterDelete.PinnedPostID != nil {
		t.Fatalf("expected nil PinnedPostID after concurrent soft-delete, got %+v err=%v", gotAfterDelete, err)
	}
}

func TestBeginTOTPSetupConcurrentWithConfirmNeverDisables2FA(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	suf := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)

	var createdIDs []int64
	var createdHandles []string
	t.Cleanup(func() {
		cleanupUsers(t, env.pool, env.rdb, createdIDs, createdHandles)
	})

	// 1. Deterministic serialization: hold users(id) FOR UPDATE while enabling 2FA,
	// start BeginTOTPSetup concurrently, commit -> BeginTOTPSetup must reject with 409 CONFLICT
	// and never reset totp_enabled or overwrite totp_secret.
	user, _, err := env.svc.Register(ctx, "tdet_"+suf, "tdet_"+suf+"@tersewire.local", "CorrectHorseBatteryStaple1!", "TOTP Det")
	if err != nil {
		t.Fatalf("register user: %v", err)
	}
	createdIDs = append(createdIDs, user.ID)
	createdHandles = append(createdHandles, user.Handle)

	setup1, err := env.svc.BeginTOTPSetup(ctx, user.ID, "Tersewire")
	if err != nil {
		t.Fatalf("initial BeginTOTPSetup: %v", err)
	}

	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var lockedID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, user.ID).Scan(&lockedID); err != nil {
		t.Fatalf("lock user row: %v", err)
	}

	beginErrCh := make(chan error, 1)
	go func() {
		_, bErr := env.svc.BeginTOTPSetup(ctx, user.ID, "Tersewire")
		beginErrCh <- bErr
	}()

	time.Sleep(80 * time.Millisecond)

	if _, err := tx.Exec(ctx, `
		UPDATE users
		SET totp_enabled = TRUE, totp_last_used_step = 42
		WHERE id = $1
	`, user.ID); err != nil {
		t.Fatalf("enable totp in tx: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit tx: %v", err)
	}

	if err := <-beginErrCh; !isAppErr(err, model.ErrCodeConflict) {
		t.Fatalf("expected CONFLICT from concurrent BeginTOTPSetup after confirm, got %v", err)
	}

	var (
		enabled      bool
		storedSecret string
		lastStep     int64
	)
	if err := env.pool.QueryRow(ctx, `
		SELECT totp_enabled, totp_secret, totp_last_used_step
		FROM users
		WHERE id = $1
	`, user.ID).Scan(&enabled, &storedSecret, &lastStep); err != nil {
		t.Fatalf("query user totp state: %v", err)
	}
	if !enabled || storedSecret != setup1.Secret || lastStep != 42 {
		t.Fatalf("expected confirmed 2FA intact (enabled=true, secret=%q, step=42), got enabled=%v secret=%q step=%d",
			setup1.Secret, enabled, storedSecret, lastStep)
	}

	// 2. Concurrent race stress: 20 rounds racing BeginTOTPSetup against ConfirmTOTPSetup.
	for round := 0; round < 20; round++ {
		h := fmt.Sprintf("tr%d_%s", round, suf)
		u, _, err := env.svc.Register(ctx, h, h+"@tersewire.local", "CorrectHorseBatteryStaple1!", "TOTP Race")
		if err != nil {
			t.Fatalf("round %d register: %v", round, err)
		}
		createdIDs = append(createdIDs, u.ID)
		createdHandles = append(createdHandles, u.Handle)

		initial, err := env.svc.BeginTOTPSetup(ctx, u.ID, "Tersewire")
		if err != nil {
			t.Fatalf("round %d initial BeginTOTPSetup: %v", round, err)
		}
		code, err := totp.GenerateCode(initial.Secret, time.Now().UTC())
		if err != nil {
			t.Fatalf("round %d GenerateCode: %v", round, err)
		}

		start := make(chan struct{})
		var (
			wg         sync.WaitGroup
			beginErr   error
			confirmErr error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, beginErr = env.svc.BeginTOTPSetup(ctx, u.ID, "Tersewire")
		}()
		go func() {
			defer wg.Done()
			<-start
			_, confirmErr = env.svc.ConfirmTOTPSetup(ctx, u.ID, code)
		}()
		close(start)
		wg.Wait()

		var (
			dbEnabled bool
			dbSecret  string
		)
		if err := env.pool.QueryRow(ctx, `SELECT totp_enabled, totp_secret FROM users WHERE id = $1`, u.ID).Scan(&dbEnabled, &dbSecret); err != nil {
			t.Fatalf("round %d inspect db: %v", round, err)
		}

		if confirmErr == nil {
			if !dbEnabled || dbSecret != initial.Secret {
				t.Fatalf("round %d: ConfirmTOTPSetup succeeded but DB had enabled=%v secret=%q (expected true, %q)",
					round, dbEnabled, dbSecret, initial.Secret)
			}
			if !isAppErr(beginErr, model.ErrCodeConflict) {
				t.Fatalf("round %d: ConfirmTOTPSetup succeeded, expected concurrent BeginTOTPSetup CONFLICT, got %v", round, beginErr)
			}
		} else {
			if beginErr != nil {
				t.Fatalf("round %d: both BeginTOTPSetup (%v) and ConfirmTOTPSetup (%v) failed", round, beginErr, confirmErr)
			}
			if dbEnabled {
				t.Fatalf("round %d: expected totp_enabled=false when ConfirmTOTPSetup failed (%v)", round, confirmErr)
			}
		}
	}
}

func TestLoginAnd2FAFinalizeSerializesAgainstSuspendAndTOTPConfirm(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	suf := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)

	var createdIDs []int64
	var createdHandles []string
	t.Cleanup(func() {
		cleanupUsers(t, env.pool, env.rdb, createdIDs, createdHandles)
	})

	// 1. Suspension during LoginWithChallenge's Argon2id window:
	// Hold users(id) FOR UPDATE while LoginWithChallenge runs (reading unlocked pre-Argon2id snapshot),
	// then mark suspended_at = NOW(), delete sessions, invalidate cache, and commit.
	// LoginWithChallenge must block on FOR UPDATE, see suspended_at != nil, reject with ACCOUNT_SUSPENDED,
	// create 0 sessions, and leave Redis user:{id} unpoisoned.
	u1, _, err := env.svc.Register(ctx, "lsusp_"+suf, "lsusp_"+suf+"@tersewire.local", "CorrectHorseBatteryStaple1!", "Login Suspend")
	if err != nil {
		t.Fatalf("register u1: %v", err)
	}
	createdIDs = append(createdIDs, u1.ID)
	createdHandles = append(createdHandles, u1.Handle)

	tx1, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx1: %v", err)
	}
	defer func() { _ = tx1.Rollback(ctx) }()

	var lockedID int64
	if err := tx1.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, u1.ID).Scan(&lockedID); err != nil {
		t.Fatalf("lock u1: %v", err)
	}

	type loginResult struct {
		token       string
		requires2FA bool
		err         error
	}
	resCh := make(chan loginResult, 1)
	go func() {
		_, tok, _, req2FA, lErr := env.svc.LoginWithChallenge(ctx, u1.Handle, "CorrectHorseBatteryStaple1!")
		resCh <- loginResult{token: tok, requires2FA: req2FA, err: lErr}
	}()

	// Wait long enough for verifyLoginCredentials' unlocked read + Argon2id to complete and block on FOR UPDATE.
	time.Sleep(150 * time.Millisecond)

	if _, err := tx1.Exec(ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, u1.ID); err != nil {
		t.Fatalf("suspend u1: %v", err)
	}
	if _, err := tx1.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, u1.ID); err != nil {
		t.Fatalf("delete u1 sessions: %v", err)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("commit tx1: %v", err)
	}
	env.svc.InvalidateUserCache(ctx, u1.ID)

	res := <-resCh
	if !isAppErr(res.err, model.ErrCodeAccountSuspended) {
		t.Fatalf("expected ACCOUNT_SUSPENDED on concurrent suspend during LoginWithChallenge, got err=%v token=%q", res.err, res.token)
	}
	if res.token != "" {
		t.Fatalf("expected empty session token, got %q", res.token)
	}
	var sessCount int
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM sessions WHERE user_id = $1`, u1.ID).Scan(&sessCount); err != nil {
		t.Fatalf("count u1 sessions: %v", err)
	}
	if sessCount != 0 {
		t.Fatalf("expected 0 sessions in PG after concurrent suspend, got %d", sessCount)
	}
	gotU1, err := env.svc.GetByID(ctx, u1.ID)
	if err != nil || gotU1.SuspendedAt == nil {
		t.Fatalf("expected non-nil SuspendedAt (no stale Redis poisoning), got user=%+v err=%v", gotU1, err)
	}

	// 2. Concurrent ConfirmTOTPSetup during LoginWithChallenge's Argon2id window:
	// Must return requires2FA=true with empty session token and 0 sessions in PG.
	u2, _, err := env.svc.Register(ctx, "l2fa_"+suf, "l2fa_"+suf+"@tersewire.local", "CorrectHorseBatteryStaple1!", "Login 2FA")
	if err != nil {
		t.Fatalf("register u2: %v", err)
	}
	createdIDs = append(createdIDs, u2.ID)
	createdHandles = append(createdHandles, u2.Handle)
	if _, err := env.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, u2.ID); err != nil {
		t.Fatalf("clear u2 register session: %v", err)
	}

	setup2, err := env.svc.BeginTOTPSetup(ctx, u2.ID, "Tersewire")
	if err != nil {
		t.Fatalf("BeginTOTPSetup u2: %v", err)
	}

	tx2, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx2: %v", err)
	}
	defer func() { _ = tx2.Rollback(ctx) }()
	if err := tx2.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, u2.ID).Scan(&lockedID); err != nil {
		t.Fatalf("lock u2: %v", err)
	}

	res2Ch := make(chan loginResult, 1)
	go func() {
		_, tok, chall, req2FA, lErr := env.svc.LoginWithChallenge(ctx, u2.Handle, "CorrectHorseBatteryStaple1!")
		if lErr == nil && req2FA && chall == "" {
			lErr = fmt.Errorf("missing challenge token")
		}
		res2Ch <- loginResult{token: tok, requires2FA: req2FA, err: lErr}
	}()

	time.Sleep(150 * time.Millisecond)

	if _, err := tx2.Exec(ctx, `UPDATE users SET totp_enabled = TRUE, totp_secret = $1 WHERE id = $2`, setup2.Secret, u2.ID); err != nil {
		t.Fatalf("enable totp u2: %v", err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("commit tx2: %v", err)
	}
	env.svc.InvalidateUserCache(ctx, u2.ID)

	res2 := <-res2Ch
	if res2.err != nil {
		t.Fatalf("LoginWithChallenge after concurrent 2FA enable: %v", res2.err)
	}
	if !res2.requires2FA || res2.token != "" {
		t.Fatalf("expected requires2FA=true and empty session token, got requires2FA=%v token=%q", res2.requires2FA, res2.token)
	}
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM sessions WHERE user_id = $1`, u2.ID).Scan(&sessCount); err != nil {
		t.Fatalf("count u2 sessions: %v", err)
	}
	if sessCount != 0 {
		t.Fatalf("expected 0 sessions in PG when 2FA enabled concurrently, got %d", sessCount)
	}

	// 3. Verify2FAChallenge inserts session atomically inside its FOR UPDATE tx:
	// Holding users(id) FOR UPDATE while Verify2FAChallenge runs and suspending before commit
	// must reject with ACCOUNT_SUSPENDED and leave 0 sessions in PG.
	u3, _, err := env.svc.Register(ctx, "v2fa_"+suf, "v2fa_"+suf+"@tersewire.local", "CorrectHorseBatteryStaple1!", "Verify 2FA Suspend")
	if err != nil {
		t.Fatalf("register u3: %v", err)
	}
	createdIDs = append(createdIDs, u3.ID)
	createdHandles = append(createdHandles, u3.Handle)
	if _, err := env.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, u3.ID); err != nil {
		t.Fatalf("clear u3 register session: %v", err)
	}

	setup3, err := env.svc.BeginTOTPSetup(ctx, u3.ID, "Tersewire")
	if err != nil {
		t.Fatalf("BeginTOTPSetup u3: %v", err)
	}
	confirmCode3, err := totp.GenerateCode(setup3.Secret, time.Now().UTC())
	if err != nil {
		t.Fatalf("GenerateCode u3: %v", err)
	}
	recoveryCodes3, err := env.svc.ConfirmTOTPSetup(ctx, u3.ID, confirmCode3)
	if err != nil {
		t.Fatalf("ConfirmTOTPSetup u3: %v", err)
	}

	_, _, challenge3, req2FA3, err := env.svc.LoginWithChallenge(ctx, u3.Handle, "CorrectHorseBatteryStaple1!")
	if err != nil || !req2FA3 || challenge3 == "" {
		t.Fatalf("LoginWithChallenge u3: req2FA=%v chall=%q err=%v", req2FA3, challenge3, err)
	}

	tx3, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx3: %v", err)
	}
	defer func() { _ = tx3.Rollback(ctx) }()
	if err := tx3.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, u3.ID).Scan(&lockedID); err != nil {
		t.Fatalf("lock u3: %v", err)
	}

	verifyErrCh := make(chan error, 1)
	go func() {
		_, _, vErr := env.svc.Verify2FAChallenge(ctx, challenge3, recoveryCodes3[0])
		verifyErrCh <- vErr
	}()

	time.Sleep(80 * time.Millisecond)

	if _, err := tx3.Exec(ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, u3.ID); err != nil {
		t.Fatalf("suspend u3: %v", err)
	}
	if err := tx3.Commit(ctx); err != nil {
		t.Fatalf("commit tx3: %v", err)
	}
	env.svc.InvalidateUserCache(ctx, u3.ID)

	if err := <-verifyErrCh; !isAppErr(err, model.ErrCodeAccountSuspended) {
		t.Fatalf("expected ACCOUNT_SUSPENDED from Verify2FAChallenge on concurrent suspend, got %v", err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM sessions WHERE user_id = $1`, u3.ID).Scan(&sessCount); err != nil {
		t.Fatalf("count u3 sessions: %v", err)
	}
	if sessCount != 0 {
		t.Fatalf("expected 0 sessions in PG for u3 after concurrent suspend, got %d", sessCount)
	}
}




