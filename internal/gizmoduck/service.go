package gizmoduck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/text/unicode/norm"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

const (
	userCacheTTL      = 10 * time.Minute
	minPasswordLen    = 8
	maxPasswordLen    = 1024
	maxDisplayNameLen = 50
	maxLocationLen    = 50
	maxEmailLen       = 255
	pgUniqueViolation = "23505"
)

var (
	reValidHandleChars = regexp.MustCompile(`^[A-Za-z0-9_]{1,30}$`)
	reLocalMediaURL    = regexp.MustCompile(`^/media/[0-9]+(?:\.(?:jpg|jpeg|png|gif|webp|svg))?$`)
	reCountryCode      = regexp.MustCompile(`^[A-Z]{2}$`)

	reservedHandles = map[string]struct{}{
		"home": {}, "explore": {}, "notifications": {}, "bookmarks": {},
		"settings": {}, "search": {}, "api": {}, "graphql": {}, "media": {},
		"login": {}, "register": {}, "logout": {}, "admin": {}, "compose": {},
		"i": {}, "about": {}, "help": {}, "signup": {}, "signin": {}, "me": {},
		"status": {}, "posts": {}, "users": {}, "timelines": {}, "health": {},
		"config": {}, "stream": {}, "setup": {}, "rules": {},
	}
)

const userSelectColumns = `id, handle, display_name, bio, location, avatar_url, banner_url,
		       follower_count, following_count, post_count, created_at, role, suspended_at,
		       origin_country, is_protected, pinned_post_id, dm_policy, auto_delete_days, totp_enabled`

// PolicyChecker provides live superadmin registration and profile policies without circular imports.
type PolicyChecker interface {
	CheckHandleAllowed(handle string) error
	CheckRegistrationEmail(email string) error
	MinPasswordLength() int
	MaxBioChars() int
	SessionTTLHours() int
}

// ProfilePatch holds optional profile fields for partial updates via PATCH /api/v1/users/me.
// Intentionally omits website/URL, verified, badge, and premium fields.
type ProfilePatch struct {
	DisplayName *string `json:"display_name,omitempty"`
	Bio         *string `json:"bio,omitempty"`
	Location    *string `json:"location,omitempty"`
	AvatarURL   *string `json:"avatar_url,omitempty"`
	BannerURL   *string `json:"banner_url,omitempty"`
}

// AccountSettingsPatch holds optional v2 privacy and retention settings for an account.
type AccountSettingsPatch struct {
	IsProtected    *bool   `json:"is_protected,omitempty"`
	DMPolicy       *string `json:"dm_policy,omitempty"`
	AutoDeleteDays *int    `json:"auto_delete_days,omitempty"`
}

// Service implements Gizmoduck: user accounts, Argon2id auth, opaque sessions,
// profile management with strict no-bio-links enforcement, and zero-N+1 batch hydration.
type Service struct {
	db  *pgxpool.Pool
	rdb *redis.Client
	sf  *snowflake.Generator
	cfg *config.Config

	policyMu         sync.RWMutex
	policy           PolicyChecker
	showCountryTagFn func() bool

	challengeMu sync.Mutex
	challenges  map[string]totpChallengeEntry
}

// New constructs a Gizmoduck Service.
func New(db *pgxpool.Pool, rdb *redis.Client, sf *snowflake.Generator, cfg *config.Config) *Service {
	return &Service{
		db:         db,
		rdb:        rdb,
		sf:         sf,
		cfg:        cfg,
		challenges: make(map[string]totpChallengeEntry),
	}
}

// SetPolicyChecker wires an optional live policy provider (e.g. *instance.Service).
func (s *Service) SetPolicyChecker(p PolicyChecker) {
	s.policyMu.Lock()
	s.policy = p
	s.policyMu.Unlock()
}

func (s *Service) getPolicy() PolicyChecker {
	s.policyMu.RLock()
	p := s.policy
	s.policyMu.RUnlock()
	return p
}

// SetShowCountryTagFunc wires an optional superadmin toggle controlling whether
// users' origin_country metadata is exposed on public profile responses (default false).
func (s *Service) SetShowCountryTagFunc(fn func() bool) {
	s.policyMu.Lock()
	s.showCountryTagFn = fn
	s.policyMu.Unlock()
}

// ShowCountryTag reports whether superadmin-enabled public country tags are active (default false).
func (s *Service) ShowCountryTag() bool {
	s.policyMu.RLock()
	fn := s.showCountryTagFn
	s.policyMu.RUnlock()
	return fn != nil && fn()
}

// PublicCopy returns a sanitized public copy of u, stripping OriginCountry whenever
// ShowCountryTag() is false (default).
func (s *Service) PublicCopy(u *model.User) *model.User {
	pub := u.PublicCopy()
	if pub != nil && !s.ShowCountryTag() {
		pub.OriginCountry = ""
	}
	return pub
}

func userCacheKey(id int64) string {
	return "user:" + strconv.FormatInt(id, 10)
}

func handleCacheKey(handleLower string) string {
	return "user:handle:" + handleLower
}

// Register validates registration fields, creates a new user account with a Snowflake ID
// and Argon2id password hash, and issues an initial session token.
func (s *Service) Register(ctx context.Context, handle, email, password, displayName string) (*model.User, string, error) {
	policy := s.getPolicy()

	handle = strings.TrimSpace(handle)
	if !reValidHandleChars.MatchString(handle) {
		return nil, "", model.ErrValidation("Handle must be 3-30 characters using only letters, numbers, and underscores")
	}
	if policy != nil {
		if err := policy.CheckHandleAllowed(handle); err != nil {
			return nil, "", err
		}
	} else if len(handle) < 3 {
		return nil, "", model.ErrValidation("Handle must be 3-30 characters using only letters, numbers, and underscores")
	}
	handleLower := strings.ToLower(handle)
	if _, reserved := reservedHandles[handleLower]; reserved {
		return nil, "", model.ErrValidation("Handle is reserved")
	}

	email = strings.ToLower(strings.TrimSpace(email))
	if err := validateEmail(email); err != nil {
		return nil, "", err
	}
	if policy != nil {
		if err := policy.CheckRegistrationEmail(email); err != nil {
			return nil, "", err
		}
	}

	minPass := minPasswordLen
	if policy != nil {
		if n := policy.MinPasswordLength(); n >= 6 && n <= 128 {
			minPass = n
		}
	}
	if len(password) < minPass {
		return nil, "", model.ErrValidation(fmt.Sprintf("Password must be at least %d characters", minPass))
	}
	if len(password) > maxPasswordLen {
		return nil, "", model.ErrValidation("Password is too long")
	}

	displayName = norm.NFC.String(strings.TrimSpace(displayName))
	if err := validateTextLength(displayName, 1, maxDisplayNameLen, "Display name"); err != nil {
		return nil, "", err
	}

	id, err := s.sf.NextID()
	if err != nil {
		return nil, "", fmt.Errorf("generate user snowflake id: %w", err)
	}

	passwordHash, err := HashPassword(password)
	if err != nil {
		return nil, "", fmt.Errorf("hash password: %w", err)
	}

	user, err := scanUser(s.db.QueryRow(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+userSelectColumns, id, handle, handleLower, email, passwordHash, displayName))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
			switch {
			case strings.Contains(pgErr.ConstraintName, "email"):
				return nil, "", model.ErrConflict("Email is already registered")
			default:
				return nil, "", model.ErrConflict("Handle is already taken")
			}
		}
		return nil, "", fmt.Errorf("insert user: %w", err)
	}

	token, err := s.CreateSession(ctx, user.ID)
	if err != nil {
		return nil, "", err
	}

	s.cacheUser(ctx, user)
	return user, token, nil
}

// verifyLoginCredentials validates handle/email + password and suspension state without creating a session.
func (s *Service) verifyLoginCredentials(ctx context.Context, identifier, password string) (*model.User, error) {
	ident := strings.TrimSpace(identifier)
	if ident == "" || password == "" {
		return nil, model.ErrUnauthorized("Invalid credentials")
	}

	// Support optional leading '@' when logging in by handle (e.g. "@ada").
	if strings.HasPrefix(ident, "@") && !strings.Contains(ident[1:], "@") {
		ident = ident[1:]
	}
	identLower := strings.ToLower(ident)

	var query string
	if strings.Contains(identLower, "@") {
		query = `
			SELECT ` + userSelectColumns + `, password_hash
			FROM users
			WHERE email = $1
		`
	} else {
		query = `
			SELECT ` + userSelectColumns + `, password_hash
			FROM users
			WHERE handle_lower = $1
		`
	}

	user, passwordHash, err := scanUserWithPasswordHash(s.db.QueryRow(ctx, query, identLower))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			_, _ = VerifyPassword(password, dummyArgon2Hash)
			return nil, model.ErrUnauthorized("Invalid credentials")
		}
		return nil, fmt.Errorf("query login user: %w", err)
	}

	ok, err := VerifyPassword(password, passwordHash)
	if err != nil || !ok {
		return nil, model.ErrUnauthorized("Invalid credentials")
	}

	if user.SuspendedAt != nil {
		return nil, model.ErrAccountSuspended()
	}

	return user, nil
}

// finalizeLoginTx re-checks suspension and (optionally) TOTP status under a Tier 5
// users(id) FOR UPDATE row lock after Argon2id verification, then inserts the session
// atomically inside the same transaction so concurrent SuspendUser or ConfirmTOTPSetup
// cannot be bypassed.
func (s *Service) finalizeLoginTx(ctx context.Context, userID int64, check2FA bool) (user *model.User, sessionToken string, challengeToken string, requires2FA bool, err error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, "", "", false, fmt.Errorf("begin finalize login tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	u, err := scanUser(tx.QueryRow(ctx, `
		SELECT `+userSelectColumns+`
		FROM users
		WHERE id = $1
		FOR UPDATE
	`, userID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", "", false, model.ErrUnauthorized("Invalid credentials")
		}
		return nil, "", "", false, fmt.Errorf("lock login user: %w", err)
	}

	if u.SuspendedAt != nil {
		return nil, "", "", false, model.ErrAccountSuspended()
	}

	if check2FA && u.TOTPEnabled {
		challengeToken, err = generateChallengeToken()
		if err != nil {
			return nil, "", "", false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, "", "", false, fmt.Errorf("commit 2fa login check tx: %w", err)
		}
		s.storeChallenge(ctx, challengeToken, u.ID)
		return u, "", challengeToken, true, nil
	}

	rawToken, hexDigest, ttl, err := s.createSessionTx(ctx, tx, u.ID)
	if err != nil {
		return nil, "", "", false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, "", "", false, fmt.Errorf("commit login session tx: %w", err)
	}

	s.cacheSessionToken(ctx, hexDigest, u.ID, ttl)
	return u, rawToken, "", false, nil
}

// Login authenticates a user by handle or email (case-insensitive) and issues a new session token.
func (s *Service) Login(ctx context.Context, identifier, password string) (*model.User, string, error) {
	user, err := s.verifyLoginCredentials(ctx, identifier, password)
	if err != nil {
		return nil, "", err
	}

	lockedUser, token, _, _, err := s.finalizeLoginTx(ctx, user.ID, false)
	if err != nil {
		return nil, "", err
	}
	return lockedUser, token, nil
}

// Logout invalidates an active session token.
func (s *Service) Logout(ctx context.Context, rawToken string) error {
	return s.DeleteSession(ctx, rawToken)
}

// GetByID fetches a user by Snowflake ID using Redis cache (user:{id}, 10m TTL)
// with PostgreSQL fallback.
func (s *Service) GetByID(ctx context.Context, id int64) (*model.User, error) {
	if id <= 0 {
		return nil, model.ErrNotFound("User not found")
	}

	if s.rdb != nil {
		if raw, err := s.rdb.Get(ctx, userCacheKey(id)).Bytes(); err == nil {
			var u model.User
			if unmarshalErr := json.Unmarshal(raw, &u); unmarshalErr == nil && u.ID == id {
				u.Role = normalizeRole(u.Role)
				u.OriginCountry = normalizeCountryValue(u.OriginCountry)
				return &u, nil
			}
		}
	}

	user, err := scanUser(s.db.QueryRow(ctx, `
		SELECT `+userSelectColumns+`
		FROM users
		WHERE id = $1
	`, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("get user by id: %w", err)
	}

	s.cacheUser(ctx, user)
	return user, nil
}

// GetByHandle fetches a user case-insensitively via handle_lower.
// Public lookups strip OriginCountry unless superadmin enabled ShowAccountCountryTag.
func (s *Service) GetByHandle(ctx context.Context, handle string) (*model.User, error) {
	handleLower := normalizeHandleLookup(handle)
	if handleLower == "" {
		return nil, model.ErrNotFound("User not found")
	}

	if s.rdb != nil {
		if rawID, err := s.rdb.Get(ctx, handleCacheKey(handleLower)).Result(); err == nil {
			if id, parseErr := strconv.ParseInt(rawID, 10, 64); parseErr == nil && id > 0 {
				user, getErr := s.GetByID(ctx, id)
				if getErr == nil {
					return s.applyCountryTagPolicy(user), nil
				}
				var appErr *model.AppError
				if errors.As(getErr, &appErr) && appErr.Code == model.ErrCodeNotFound {
					_ = s.rdb.Del(ctx, handleCacheKey(handleLower)).Err()
				} else {
					return nil, getErr
				}
			}
		}
	}

	user, err := scanUser(s.db.QueryRow(ctx, `
		SELECT `+userSelectColumns+`
		FROM users
		WHERE handle_lower = $1
	`, handleLower))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("get user by handle: %w", err)
	}

	s.cacheUser(ctx, user)
	return s.applyCountryTagPolicy(user), nil
}

// BatchGetByIDs hydrates users in bulk using a single Redis MGET followed by a single
// PostgreSQL WHERE id = ANY($1) query for misses — strictly zero N+1 queries.
// Returned user copies omit internal role, private account settings, and (unless enabled) origin_country.
func (s *Service) BatchGetByIDs(ctx context.Context, ids []int64) (map[int64]*model.User, error) {
	result := make(map[int64]*model.User, len(ids))
	if len(ids) == 0 {
		return result, nil
	}

	seen := make(map[int64]struct{}, len(ids))
	uniqueIDs := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			uniqueIDs = append(uniqueIDs, id)
		}
	}
	if len(uniqueIDs) == 0 {
		return result, nil
	}

	missingIDs := uniqueIDs
	if s.rdb != nil {
		keys := make([]string, len(uniqueIDs))
		for i, id := range uniqueIDs {
			keys[i] = userCacheKey(id)
		}
		vals, err := s.rdb.MGet(ctx, keys...).Result()
		if err == nil && len(vals) == len(uniqueIDs) {
			missingIDs = make([]int64, 0)
			for i, val := range vals {
				if val == nil {
					missingIDs = append(missingIDs, uniqueIDs[i])
					continue
				}
				var raw []byte
				switch v := val.(type) {
				case string:
					raw = []byte(v)
				case []byte:
					raw = v
				default:
					missingIDs = append(missingIDs, uniqueIDs[i])
					continue
				}
				var u model.User
				if unmarshalErr := json.Unmarshal(raw, &u); unmarshalErr == nil && u.ID == uniqueIDs[i] {
					u.OriginCountry = normalizeCountryValue(u.OriginCountry)
					result[u.ID] = s.PublicCopy(&u)
				} else {
					missingIDs = append(missingIDs, uniqueIDs[i])
				}
			}
		}
	}

	if len(missingIDs) == 0 {
		return result, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT `+userSelectColumns+`
		FROM users
		WHERE id = ANY($1)
	`, missingIDs)
	if err != nil {
		return nil, fmt.Errorf("batch get users by ids: %w", err)
	}
	defer rows.Close()

	fetched := make([]*model.User, 0, len(missingIDs))
	for rows.Next() {
		u, scanErr := scanUser(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan batch user: %w", scanErr)
		}
		result[u.ID] = s.PublicCopy(u)
		fetched = append(fetched, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate batch users: %w", err)
	}

	s.cacheUsersPipeline(ctx, fetched)
	return result, nil
}

// BatchGetSuspendedIDs returns the set of user IDs whose accounts are currently suspended
// (suspended_at IS NOT NULL). Checks cached user:{id} JSON (which preserves SuspendedAt before
// PublicCopy strips it) via Redis MGET with a single PostgreSQL fallback query for cache misses.
func (s *Service) BatchGetSuspendedIDs(ctx context.Context, ids []int64) (map[int64]bool, error) {
	result := make(map[int64]bool)
	if len(ids) == 0 {
		return result, nil
	}

	seen := make(map[int64]struct{}, len(ids))
	uniqueIDs := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			uniqueIDs = append(uniqueIDs, id)
		}
	}
	if len(uniqueIDs) == 0 {
		return result, nil
	}

	missingIDs := uniqueIDs
	if s.rdb != nil {
		keys := make([]string, len(uniqueIDs))
		for i, id := range uniqueIDs {
			keys[i] = userCacheKey(id)
		}
		vals, err := s.rdb.MGet(ctx, keys...).Result()
		if err == nil && len(vals) == len(uniqueIDs) {
			missingIDs = make([]int64, 0)
			for i, val := range vals {
				if val == nil {
					missingIDs = append(missingIDs, uniqueIDs[i])
					continue
				}
				var raw []byte
				switch v := val.(type) {
				case string:
					raw = []byte(v)
				case []byte:
					raw = v
				default:
					missingIDs = append(missingIDs, uniqueIDs[i])
					continue
				}
				var u model.User
				if unmarshalErr := json.Unmarshal(raw, &u); unmarshalErr == nil && u.ID == uniqueIDs[i] {
					if u.SuspendedAt != nil {
						result[u.ID] = true
					}
				} else {
					missingIDs = append(missingIDs, uniqueIDs[i])
				}
			}
		}
	}

	if len(missingIDs) == 0 || s.db == nil {
		return result, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT id
		FROM users
		WHERE id = ANY($1::bigint[])
		  AND suspended_at IS NOT NULL
	`, missingIDs)
	if err != nil {
		return nil, fmt.Errorf("batch get suspended user ids: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			return nil, fmt.Errorf("scan suspended user id: %w", scanErr)
		}
		result[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate suspended user ids: %w", err)
	}

	return result, nil
}


// BatchGetByHandles hydrates users by handle in bulk (case-insensitive, keyed by
// lowercase handle) using a single PostgreSQL WHERE handle_lower = ANY($1) query
// for any cache misses — strictly zero N+1 queries.
func (s *Service) BatchGetByHandles(ctx context.Context, handles []string) (map[string]*model.User, error) {
	result := make(map[string]*model.User, len(handles))
	if len(handles) == 0 {
		return result, nil
	}

	seen := make(map[string]struct{}, len(handles))
	uniqueHandles := make([]string, 0, len(handles))
	for _, h := range handles {
		normH := normalizeHandleLookup(h)
		if normH == "" {
			continue
		}
		if _, dup := seen[normH]; !dup {
			seen[normH] = struct{}{}
			uniqueHandles = append(uniqueHandles, normH)
		}
	}
	if len(uniqueHandles) == 0 {
		return result, nil
	}

	missingHandles := uniqueHandles
	if s.rdb != nil {
		keys := make([]string, len(uniqueHandles))
		for i, h := range uniqueHandles {
			keys[i] = handleCacheKey(h)
		}
		vals, err := s.rdb.MGet(ctx, keys...).Result()
		if err == nil && len(vals) == len(uniqueHandles) {
			cachedIDs := make([]int64, 0, len(uniqueHandles))
			idToHandle := make(map[int64]string, len(uniqueHandles))
			missingHandles = make([]string, 0)
			for i, val := range vals {
				if val == nil {
					missingHandles = append(missingHandles, uniqueHandles[i])
					continue
				}
				strVal, ok := val.(string)
				if !ok {
					missingHandles = append(missingHandles, uniqueHandles[i])
					continue
				}
				id, parseErr := strconv.ParseInt(strVal, 10, 64)
				if parseErr != nil || id <= 0 {
					missingHandles = append(missingHandles, uniqueHandles[i])
					continue
				}
				cachedIDs = append(cachedIDs, id)
				idToHandle[id] = uniqueHandles[i]
			}
			if len(cachedIDs) > 0 {
				usersByID, batchErr := s.BatchGetByIDs(ctx, cachedIDs)
				if batchErr == nil {
					for id, h := range idToHandle {
						if u, ok := usersByID[id]; ok {
							result[h] = u
						} else {
							missingHandles = append(missingHandles, h)
						}
					}
				} else {
					missingHandles = uniqueHandles
				}
			}
		}
	}

	if len(missingHandles) == 0 {
		return result, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT `+userSelectColumns+`
		FROM users
		WHERE handle_lower = ANY($1)
	`, missingHandles)
	if err != nil {
		return nil, fmt.Errorf("batch get users by handles: %w", err)
	}
	defer rows.Close()

	fetched := make([]*model.User, 0, len(missingHandles))
	for rows.Next() {
		u, scanErr := scanUser(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan batch handle user: %w", scanErr)
		}
		result[strings.ToLower(u.Handle)] = s.PublicCopy(u)
		fetched = append(fetched, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate batch handle users: %w", err)
	}

	s.cacheUsersPipeline(ctx, fetched)
	return result, nil
}

// UpdateProfile validates and applies partial profile updates, enforcing ValidateBio
// (strict no-bio-links), local-only media URLs, and invalidating cached profile entries.
func (s *Service) UpdateProfile(ctx context.Context, userID int64, patch ProfilePatch) (*model.User, error) {
	if userID <= 0 {
		return nil, model.ErrNotFound("User not found")
	}

	setClauses := make([]string, 0, 5)
	args := make([]any, 0, 6)
	argPos := 1

	if patch.DisplayName != nil {
		dn := norm.NFC.String(strings.TrimSpace(*patch.DisplayName))
		if err := validateTextLength(dn, 1, maxDisplayNameLen, "Display name"); err != nil {
			return nil, err
		}
		setClauses = append(setClauses, fmt.Sprintf("display_name = $%d", argPos))
		args = append(args, dn)
		argPos++
	}

	if patch.Bio != nil {
		rawBio := *patch.Bio
		maxBio := MaxBioGraphemes
		if policy := s.getPolicy(); policy != nil {
			if n := policy.MaxBioChars(); n >= 1 && n <= MaxBioGraphemes {
				maxBio = n
			}
		}
		if err := ValidateBioWithLimit(rawBio, maxBio); err != nil {
			return nil, err
		}
		bioNFC := norm.NFC.String(rawBio)
		if len([]rune(bioNFC)) > MaxBioGraphemes {
			return nil, model.ErrValidation("Bio exceeds maximum storage length of 160 characters")
		}
		setClauses = append(setClauses, fmt.Sprintf("bio = $%d", argPos))
		args = append(args, bioNFC)
		argPos++
	}

	if patch.Location != nil {
		loc := norm.NFC.String(strings.TrimSpace(*patch.Location))
		if loc != "" {
			if err := validateTextLength(loc, 0, maxLocationLen, "Location"); err != nil {
				return nil, err
			}
		}
		setClauses = append(setClauses, fmt.Sprintf("location = $%d", argPos))
		args = append(args, loc)
		argPos++
	}

	if patch.AvatarURL != nil {
		avatarURL := strings.TrimSpace(*patch.AvatarURL)
		if err := validateLocalMediaURL(avatarURL, "Avatar URL"); err != nil {
			return nil, err
		}
		setClauses = append(setClauses, fmt.Sprintf("avatar_url = $%d", argPos))
		args = append(args, avatarURL)
		argPos++
	}

	if patch.BannerURL != nil {
		bannerURL := strings.TrimSpace(*patch.BannerURL)
		if err := validateLocalMediaURL(bannerURL, "Banner URL"); err != nil {
			return nil, err
		}
		setClauses = append(setClauses, fmt.Sprintf("banner_url = $%d", argPos))
		args = append(args, bannerURL)
		argPos++
	}

	if len(setClauses) == 0 {
		return s.GetByID(ctx, userID)
	}

	args = append(args, userID)
	query := fmt.Sprintf(`
		UPDATE users
		SET %s
		WHERE id = $%d
		RETURNING %s
	`, strings.Join(setClauses, ", "), argPos, userSelectColumns)

	user, err := scanUser(s.db.QueryRow(ctx, query, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("update profile: %w", err)
	}

	s.InvalidateUserCache(ctx, userID)
	return user, nil
}

// SetOriginCountry records an uppercase 2-letter ISO-3166 alpha-2 origin country code
// (or clears it when country is empty) and invalidates the cached profile.
func (s *Service) SetOriginCountry(ctx context.Context, userID int64, country string) error {
	if userID <= 0 {
		return model.ErrNotFound("User not found")
	}
	code := strings.ToUpper(strings.TrimSpace(country))
	var val any
	if code != "" {
		if !reCountryCode.MatchString(code) {
			return model.ErrValidation("Origin country must be a 2-letter ISO country code")
		}
		val = code
	}

	tag, err := s.db.Exec(ctx, `UPDATE users SET origin_country = $1 WHERE id = $2`, val, userID)
	if err != nil {
		return fmt.Errorf("set origin country: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound("User not found")
	}

	s.InvalidateUserCache(ctx, userID)
	return nil
}

// UpdateAccountSettings updates privacy and retention settings (is_protected, dm_policy,
// auto_delete_days) for userID and invalidates the Redis profile cache.
func (s *Service) UpdateAccountSettings(ctx context.Context, userID int64, patch AccountSettingsPatch) (*model.User, error) {
	if userID <= 0 {
		return nil, model.ErrNotFound("User not found")
	}

	setClauses := make([]string, 0, 3)
	args := make([]any, 0, 4)
	argPos := 1

	if patch.IsProtected != nil {
		setClauses = append(setClauses, fmt.Sprintf("is_protected = $%d", argPos))
		args = append(args, *patch.IsProtected)
		argPos++
	}

	if patch.DMPolicy != nil {
		policy := strings.ToLower(strings.TrimSpace(*patch.DMPolicy))
		switch policy {
		case model.DMPolicyEveryone, model.DMPolicyFollowing, model.DMPolicyNobody:
		default:
			return nil, model.ErrValidation("dm_policy must be 'everyone', 'following', or 'nobody'")
		}
		setClauses = append(setClauses, fmt.Sprintf("dm_policy = $%d", argPos))
		args = append(args, policy)
		argPos++
	}

	if patch.AutoDeleteDays != nil {
		days := *patch.AutoDeleteDays
		switch days {
		case 0, 30, 90, 365:
		default:
			return nil, model.ErrValidation("auto_delete_days must be 0, 30, 90, or 365")
		}
		setClauses = append(setClauses, fmt.Sprintf("auto_delete_days = $%d", argPos))
		args = append(args, days)
		argPos++
	}

	if len(setClauses) == 0 {
		return s.GetByID(ctx, userID)
	}

	args = append(args, userID)
	query := fmt.Sprintf(`
		UPDATE users
		SET %s
		WHERE id = $%d
		RETURNING %s
	`, strings.Join(setClauses, ", "), argPos, userSelectColumns)

	user, err := scanUser(s.db.QueryRow(ctx, query, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("update account settings: %w", err)
	}

	s.InvalidateUserCache(ctx, userID)
	return user, nil
}

// PinPost pins an original (non-repost, non-deleted) post authored by userID to their profile.
func (s *Service) PinPost(ctx context.Context, userID, postID int64) error {
	if userID <= 0 {
		return model.ErrNotFound("User not found")
	}
	if postID <= 0 {
		return model.ErrNotFound("Post not found")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin pin post tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Acquire Tier 1 posts FOR KEY SHARE BEFORE Tier 5 users UPDATE so the FK
	// check on users.pinned_post_id never inverts posts -> users lock order.
	var authorID int64
	var repostOfID *int64
	err = tx.QueryRow(ctx, `
		SELECT author_id, repost_of_id
		FROM posts
		WHERE id = $1 AND deleted_at IS NULL
		FOR KEY SHARE
	`, postID).Scan(&authorID, &repostOfID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Post not found")
		}
		return fmt.Errorf("lookup post to pin: %w", err)
	}
	if authorID != userID {
		return model.ErrForbidden("You can only pin your own posts")
	}
	if repostOfID != nil {
		return model.ErrValidation("Cannot pin a repost")
	}

	tag, err := tx.Exec(ctx, `UPDATE users SET pinned_post_id = $1 WHERE id = $2`, postID, userID)
	if err != nil {
		return fmt.Errorf("pin post: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound("User not found")
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit pin post tx: %w", err)
	}

	s.InvalidateUserCache(ctx, userID)
	return nil
}

// UnpinPost clears any pinned post from userID's profile and invalidates the user cache.
func (s *Service) UnpinPost(ctx context.Context, userID int64) error {
	if userID <= 0 {
		return model.ErrNotFound("User not found")
	}

	tag, err := s.db.Exec(ctx, `UPDATE users SET pinned_post_id = NULL WHERE id = $1`, userID)
	if err != nil {
		return fmt.Errorf("unpin post: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound("User not found")
	}

	s.InvalidateUserCache(ctx, userID)
	return nil
}

// SetUserRole updates a user's internal authorization role ('user', 'moderator', or 'superadmin')
// in PostgreSQL and invalidates the Redis profile cache.
// Role is strictly internal authorization and never displayed as a public badge.
func (s *Service) SetUserRole(ctx context.Context, userID int64, role string) error {
	if userID <= 0 {
		return model.ErrNotFound("User not found")
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role != model.RoleUser && role != model.RoleModerator && role != model.RoleSuperadmin {
		return model.ErrValidation("Role must be 'user', 'moderator', or 'superadmin'")
	}

	tag, err := s.db.Exec(ctx, `UPDATE users SET role = $1 WHERE id = $2`, role, userID)
	if err != nil {
		return fmt.Errorf("set user role: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound("User not found")
	}

	s.InvalidateUserCache(ctx, userID)
	return nil
}

// InvalidateUserCache removes the cached profile for userID from Redis.
func (s *Service) InvalidateUserCache(ctx context.Context, userID int64) {
	if s.rdb == nil || userID <= 0 {
		return
	}
	_ = s.rdb.Del(ctx, userCacheKey(userID)).Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanUser(row rowScanner) (*model.User, error) {
	u := &model.User{}
	var dbRole string
	var originCountry *string
	err := row.Scan(
		&u.ID, &u.Handle, &u.DisplayName, &u.Bio, &u.Location,
		&u.AvatarURL, &u.BannerURL, &u.FollowerCount, &u.FollowingCount,
		&u.PostCount, &u.CreatedAt, &dbRole, &u.SuspendedAt,
		&originCountry, &u.IsProtected, &u.PinnedPostID, &u.DMPolicy, &u.AutoDeleteDays, &u.TOTPEnabled,
	)
	if err != nil {
		return nil, err
	}
	u.Role = normalizeRole(dbRole)
	if originCountry != nil {
		u.OriginCountry = normalizeCountryValue(*originCountry)
	}
	return u, nil
}

func scanUserWithPasswordHash(row rowScanner) (*model.User, string, error) {
	u := &model.User{}
	var dbRole string
	var originCountry *string
	var passwordHash string
	err := row.Scan(
		&u.ID, &u.Handle, &u.DisplayName, &u.Bio, &u.Location,
		&u.AvatarURL, &u.BannerURL, &u.FollowerCount, &u.FollowingCount,
		&u.PostCount, &u.CreatedAt, &dbRole, &u.SuspendedAt,
		&originCountry, &u.IsProtected, &u.PinnedPostID, &u.DMPolicy, &u.AutoDeleteDays, &u.TOTPEnabled,
		&passwordHash,
	)
	if err != nil {
		return nil, "", err
	}
	u.Role = normalizeRole(dbRole)
	if originCountry != nil {
		u.OriginCountry = normalizeCountryValue(*originCountry)
	}
	return u, passwordHash, nil
}

func normalizeCountryValue(v string) string {
	return strings.ToUpper(strings.TrimSpace(v))
}

func (s *Service) applyCountryTagPolicy(u *model.User) *model.User {
	if u == nil || s.ShowCountryTag() || u.OriginCountry == "" {
		return u
	}
	cp := *u
	if u.PinnedPostID != nil {
		id := *u.PinnedPostID
		cp.PinnedPostID = &id
	}
	cp.OriginCountry = ""
	return &cp
}

func normalizeRole(role string) string {
	switch role {
	case model.RoleSuperadmin, model.RoleModerator:
		return role
	default:
		return ""
	}
}

func (s *Service) cacheUser(ctx context.Context, u *model.User) {
	if s.rdb == nil || u == nil {
		return
	}
	raw, err := json.Marshal(u)
	if err != nil {
		return
	}
	pipe := s.rdb.Pipeline()
	pipe.Set(ctx, userCacheKey(u.ID), raw, userCacheTTL)
	pipe.Set(ctx, handleCacheKey(strings.ToLower(u.Handle)), strconv.FormatInt(u.ID, 10), userCacheTTL)
	_, _ = pipe.Exec(ctx)
}

func (s *Service) cacheUsersPipeline(ctx context.Context, users []*model.User) {
	if s.rdb == nil || len(users) == 0 {
		return
	}
	pipe := s.rdb.Pipeline()
	for _, u := range users {
		raw, err := json.Marshal(u)
		if err != nil {
			continue
		}
		pipe.Set(ctx, userCacheKey(u.ID), raw, userCacheTTL)
		pipe.Set(ctx, handleCacheKey(strings.ToLower(u.Handle)), strconv.FormatInt(u.ID, 10), userCacheTTL)
	}
	_, _ = pipe.Exec(ctx)
}

func validateEmail(email string) error {
	if email == "" || len(email) > maxEmailLen || strings.ContainsAny(email, " \t\r\n") {
		return model.ErrValidation("Invalid email address")
	}
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email {
		return model.ErrValidation("Invalid email address")
	}
	atIdx := strings.LastIndexByte(email, '@')
	if atIdx <= 0 || atIdx >= len(email)-1 {
		return model.ErrValidation("Invalid email address")
	}
	domain := email[atIdx+1:]
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return model.ErrValidation("Invalid email address")
	}
	return nil
}

func validateLocalMediaURL(u, fieldName string) error {
	if u == "" {
		return nil
	}
	if !reLocalMediaURL.MatchString(u) {
		return model.ErrValidation(fieldName + " must be a local /media/{id} path")
	}
	return nil
}

func normalizeHandleLookup(handle string) string {
	h := strings.TrimSpace(handle)
	h = strings.TrimPrefix(h, "@")
	return strings.ToLower(h)
}
