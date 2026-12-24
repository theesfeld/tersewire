package instance

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/text/unicode/norm"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/selfhost"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

const (
	minPostChars      = 64
	maxPostChars      = 512
	defaultPostChars  = 256
	maxInstanceName   = 60
	maxPublicURLLen   = 512
	maxPublicDomain   = 255
	maxInviteNoteLen  = 120
	maxInviteUses     = 10000
	maxInviteTTLHours = 24 * 365
	defaultUserLimit  = 50
	maxUserLimit      = 200
	setupTokenFile    = "setup-token"
	setupTokenBytes   = 24
	inviteAlphabet    = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

var (
	reDomainLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	likeEscaper   = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
)

// Service manages singleton instance_settings (with an RWMutex in-memory cache),
// live policies, reports, audit logs, the one-time setup token, invite codes,
// and strictly operational admin operations.
type Service struct {
	db                *pgxpool.Pool
	dataDir           string
	dbMode            string
	cacheMode         string
	mediaDir          string
	defaultMaxChars   int
	defaultTrustProxy bool
	startedAt         time.Time

	writeMu sync.Mutex

	mu         sync.RWMutex
	settings   model.InstanceSettings
	ipPolicy   compiledIPPolicy
	setupToken string
	rdb        *redis.Client
	sf         *snowflake.Generator
}

// New loads live instance settings from PostgreSQL, auto-completes setup if users
// already exist from a prior CLI seed, and initializes the one-time setup token when
// setup has not yet been completed.
func New(
	ctx context.Context,
	db *pgxpool.Pool,
	dataDir, envToken, dbMode, cacheMode, mediaDir string,
	defaultMaxChars int,
	defaultTrustProxy bool,
) (*Service, error) {
	if db == nil {
		return nil, errors.New("instance service requires a non-nil database pool")
	}
	if defaultMaxChars < minPostChars || defaultMaxChars > maxPostChars {
		defaultMaxChars = defaultPostChars
	}

	s := &Service{
		db:                db,
		dataDir:           strings.TrimSpace(dataDir),
		dbMode:            strings.TrimSpace(dbMode),
		cacheMode:         strings.TrimSpace(cacheMode),
		mediaDir:          strings.TrimSpace(mediaDir),
		defaultMaxChars:   defaultMaxChars,
		defaultTrustProxy: defaultTrustProxy,
		startedAt:         time.Now().UTC(),
	}

	st, err := s.loadOrCreateSettings(ctx)
	if err != nil {
		return nil, err
	}

	// Auto-detect prior CLI seed or pre-existing users: if setup_completed is false
	// but users already exist in the database, mark setup completed automatically.
	if !st.SetupCompleted {
		var hasUsers bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users LIMIT 1)`).Scan(&hasUsers); err != nil {
			return nil, fmt.Errorf("check existing users: %w", err)
		}
		if hasUsers {
			st, err = s.markSetupCompletedLocked(ctx)
			if err != nil {
				return nil, err
			}
		}
	}

	var token string
	if st.SetupCompleted {
		s.removeSetupTokenFile()
	} else {
		token, err = s.initSetupToken(strings.TrimSpace(envToken))
		if err != nil {
			return nil, err
		}
	}

	s.mu.Lock()
	s.settings = st
	s.ipPolicy = compileIPPolicy(st.Policies.BlockedIPs, st.Policies.AllowedIPs)
	s.setupToken = token
	s.mu.Unlock()

	return s, nil
}

// SetRedis optionally attaches a Redis client so user suspension, force logout,
// deletion, and restoration immediately invalidate cached profile and session entries.
func (s *Service) SetRedis(rdb *redis.Client) {
	s.mu.Lock()
	s.rdb = rdb
	s.mu.Unlock()
}

// SetSnowflake attaches the shared Snowflake generator for report and audit log IDs.
func (s *Service) SetSnowflake(sf *snowflake.Generator) {
	s.mu.Lock()
	s.sf = sf
	s.mu.Unlock()
}

func (s *Service) nextID() (int64, error) {
	s.mu.RLock()
	sf := s.sf
	s.mu.RUnlock()
	if sf == nil {
		s.mu.Lock()
		if s.sf == nil {
			gen, err := snowflake.New(0, 0)
			if err != nil {
				s.mu.Unlock()
				return 0, err
			}
			s.sf = gen
		}
		sf = s.sf
		s.mu.Unlock()
	}
	return sf.NextID()
}

// Settings returns a snapshot of the cached instance settings without touching the DB.
func (s *Service) Settings() model.InstanceSettings {
	s.mu.RLock()
	st := s.settings
	s.mu.RUnlock()
	return st
}

// MaxPostChars returns the live configured maximum post character limit.
func (s *Service) MaxPostChars() int {
	s.mu.RLock()
	n := s.settings.MaxPostChars
	s.mu.RUnlock()
	if n < minPostChars || n > maxPostChars {
		return s.defaultMaxChars
	}
	return n
}

// IsSetupCompleted reports whether initial instance setup has been completed.
func (s *Service) IsSetupCompleted() bool {
	s.mu.RLock()
	done := s.settings.SetupCompleted
	s.mu.RUnlock()
	return done
}

// TrustProxy reports whether reverse proxy headers (X-Forwarded-For / X-Forwarded-Proto) are trusted.
func (s *Service) TrustProxy() bool {
	s.mu.RLock()
	tp := s.settings.TrustProxy
	s.mu.RUnlock()
	return tp
}

// SetupToken returns the active one-time setup token, or "" once setup is completed.
func (s *Service) SetupToken() string {
	s.mu.RLock()
	if s.settings.SetupCompleted {
		s.mu.RUnlock()
		return ""
	}
	tok := s.setupToken
	s.mu.RUnlock()
	return tok
}

// SetupTokenPath returns the filesystem path of the setup token file, or "" when dataDir is unset.
func (s *Service) SetupTokenPath() string {
	if s.dataDir == "" {
		return ""
	}
	return filepath.Join(s.dataDir, setupTokenFile)
}

// ServerConfig constructs the public /api/v1/config payload from the live in-memory settings.
func (s *Service) ServerConfig(basePath string) model.ServerConfig {
	st := s.Settings()
	p := st.Policies
	maxMedia := p.MaxMediaPerPost
	if maxMedia < 0 || maxMedia > 4 {
		maxMedia = 4
	}
	maxBio := p.MaxBioChars
	if maxBio < 1 || maxBio > 160 {
		maxBio = 160
	}
	editWindow := p.PostEditWindowMin
	if editWindow < 1 || editWindow > 60 {
		editWindow = 15
	}
	return model.ServerConfig{
		Name:                    st.InstanceName,
		MaxPostChars:            st.MaxPostChars,
		MaxMediaPerPost:         maxMedia,
		BioLinksAllowed:         false,
		FeedOrder:               "reverse_chronological",
		SetupCompleted:          st.SetupCompleted,
		PublicURL:               st.PublicURL,
		PublicDomain:            st.PublicDomain,
		BasePath:                basePath,
		RegistrationMode:        st.RegistrationMode,
		DBMode:                  s.dbMode,
		CacheMode:               s.cacheMode,
		TrustProxy:              st.TrustProxy,
		AutoTLS:                 st.AutoTLS,
		WelcomeHeadline:         p.WelcomeHeadline,
		WelcomeSubheadline:      p.WelcomeSubheadline,
		InstanceDescription:     p.InstanceDescription,
		DefaultTheme:            p.DefaultTheme,
		DefaultAccent:           p.DefaultAccent,
		AllowGuestBrowsing:      p.AllowGuestBrowsing,
		EnableGlobalLatestTab:   p.EnableGlobalLatestTab,
		EnableViewCounters:      p.EnableViewCounters,
		MaxBioChars:             maxBio,
		AllowPostLinks:          p.AllowPostLinks,
		ContactEmail:            p.ContactEmail,
		HasRules:                strings.TrimSpace(p.RulesMarkdown) != "",
		BootstrapMode:           false,
		ShowAccountCountryTag:   p.ShowAccountCountryTag,
		EnablePostEditing:       p.EnablePostEditing,
		PostEditWindowMin:       editWindow,
		EnablePolls:             p.EnablePolls,
		Enable2FA:               p.Enable2FA,
		EnableProtectedAccounts: p.EnableProtectedAccounts,
		EnableRSS:               p.EnableRSS,
		EnableDMs:               p.EnableDMs,
	}
}

// SetupStatus returns the first-run wizard state and detected origin/host info.
func (s *Service) SetupStatus(detectedOrigin, detectedHost string) model.SetupStatus {
	s.mu.RLock()
	st := s.settings
	tokenReq := !st.SetupCompleted && s.setupToken != ""
	s.mu.RUnlock()

	return model.SetupStatus{
		SetupCompleted:         st.SetupCompleted,
		SetupTokenRequired:     tokenReq,
		DetectedOrigin:         strings.TrimSpace(detectedOrigin),
		DetectedHost:           strings.TrimSpace(detectedHost),
		InstanceName:           st.InstanceName,
		PublicURL:              st.PublicURL,
		PublicDomain:           st.PublicDomain,
		MaxPostChars:           st.MaxPostChars,
		RegistrationMode:       st.RegistrationMode,
		TrustProxy:             st.TrustProxy,
		AutoTLS:                st.AutoTLS,
		DBMode:                 s.dbMode,
		CacheMode:              s.cacheMode,
		LocalPostgresAvailable: selfhost.LocalPostgresAvailable(s.dataDir),
		BootstrapMode:          false,
	}
}

// ValidateSetupToken checks candidate token against the active one-time setup token
// in constant time. Always returns false after setup has been completed.
func (s *Service) ValidateSetupToken(token string) bool {
	candidate := strings.TrimSpace(token)
	s.mu.RLock()
	completed := s.settings.SetupCompleted
	expected := s.setupToken
	s.mu.RUnlock()

	if completed || expected == "" || candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) == 1
}

// SaveSettings validates and persists partial runtime settings updates to PostgreSQL
// and atomically refreshes the in-memory cache.
func (s *Service) SaveSettings(ctx context.Context, patch model.AdminSettingsPatch) (model.InstanceSettings, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	cur := s.Settings()
	next, err := applySettingsPatch(cur, patch)
	if err != nil {
		return model.InstanceSettings{}, err
	}

	updated, err := s.updateSettingsRow(ctx, next, false)
	if err != nil {
		return model.InstanceSettings{}, err
	}

	ipPol := compileIPPolicy(updated.Policies.BlockedIPs, updated.Policies.AllowedIPs)
	s.mu.Lock()
	s.settings = updated
	s.ipPolicy = ipPol
	s.mu.Unlock()

	return updated, nil
}

// CompleteSetup applies initial wizard settings, permanently marks setup_completed = true,
// clears the in-memory setup token, and deletes {dataDir}/setup-token.
func (s *Service) CompleteSetup(ctx context.Context, patch model.AdminSettingsPatch) (model.InstanceSettings, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	cur := s.Settings()
	if cur.SetupCompleted {
		return model.InstanceSettings{}, model.ErrSetupCompleted()
	}

	next, err := applySettingsPatch(cur, patch)
	if err != nil {
		return model.InstanceSettings{}, err
	}

	updated, err := s.updateSettingsRow(ctx, next, true)
	if err != nil {
		return model.InstanceSettings{}, err
	}

	ipPol := compileIPPolicy(updated.Policies.BlockedIPs, updated.Policies.AllowedIPs)
	s.mu.Lock()
	s.settings = updated
	s.ipPolicy = ipPol
	s.setupToken = ""
	s.mu.Unlock()

	s.removeSetupTokenFile()
	return updated, nil
}

// MarkSetupCompleted idempotently marks setup_completed = true (e.g. when called from cmd/seed)
// and deletes any pending setup-token file.
func (s *Service) MarkSetupCompleted(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	updated, err := s.markSetupCompletedLocked(ctx)
	if err != nil {
		return err
	}

	ipPol := compileIPPolicy(updated.Policies.BlockedIPs, updated.Policies.AllowedIPs)
	s.mu.Lock()
	s.settings = updated
	s.ipPolicy = ipPol
	s.setupToken = ""
	s.mu.Unlock()

	s.removeSetupTokenFile()
	return nil
}

// CreateInvite generates and persists a new cryptographically random invite code.
// maxUses defaults to 1 when 0. ttlHours == 0 creates a non-expiring invite.
func (s *Service) CreateInvite(ctx context.Context, creatorID int64, note string, maxUses int, ttlHours int) (*model.InviteCode, error) {
	if creatorID <= 0 {
		return nil, model.ErrValidation("Invalid creator ID")
	}

	note = norm.NFC.String(strings.TrimSpace(note))
	if utf8.RuneCountInString(note) > maxInviteNoteLen {
		return nil, model.ErrValidation(fmt.Sprintf("Invite note must be at most %d characters", maxInviteNoteLen))
	}

	if maxUses == 0 {
		maxUses = 1
	}
	if maxUses < 1 || maxUses > maxInviteUses {
		return nil, model.ErrValidation(fmt.Sprintf("max_uses must be between 1 and %d", maxInviteUses))
	}

	if ttlHours < 0 || ttlHours > maxInviteTTLHours {
		return nil, model.ErrValidation(fmt.Sprintf("ttl_hours must be between 0 and %d", maxInviteTTLHours))
	}

	var expiresAt *time.Time
	if ttlHours > 0 {
		exp := time.Now().UTC().Add(time.Duration(ttlHours) * time.Hour)
		expiresAt = &exp
	}

	code, err := generateInviteCode()
	if err != nil {
		return nil, fmt.Errorf("generate invite code: %w", err)
	}

	inv := &model.InviteCode{}
	err = s.db.QueryRow(ctx, `
		INSERT INTO invite_codes (code, created_by, note, max_uses, expires_at)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING code, created_by, note, max_uses, use_count, expires_at, revoked_at, created_at
	`, code, creatorID, note, maxUses, expiresAt).Scan(
		&inv.Code, &inv.CreatedBy, &inv.Note, &inv.MaxUses,
		&inv.UseCount, &inv.ExpiresAt, &inv.RevokedAt, &inv.CreatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("insert invite code: %w", err)
	}

	return inv, nil
}

// ListInvites returns invite codes ordered newest-first.
func (s *Service) ListInvites(ctx context.Context) ([]model.InviteCode, error) {
	rows, err := s.db.Query(ctx, `
		SELECT code, created_by, note, max_uses, use_count, expires_at, revoked_at, created_at
		FROM invite_codes
		ORDER BY created_at DESC, code ASC
		LIMIT 200
	`)
	if err != nil {
		return nil, fmt.Errorf("list invites: %w", err)
	}
	defer rows.Close()

	invites := make([]model.InviteCode, 0)
	for rows.Next() {
		var inv model.InviteCode
		if err := rows.Scan(
			&inv.Code, &inv.CreatedBy, &inv.Note, &inv.MaxUses,
			&inv.UseCount, &inv.ExpiresAt, &inv.RevokedAt, &inv.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan invite: %w", err)
		}
		invites = append(invites, inv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate invites: %w", err)
	}
	return invites, nil
}

// RevokeInvite marks an invite code revoked so it can no longer be used for registration.
func (s *Service) RevokeInvite(ctx context.Context, code string) error {
	code = normalizeInviteCode(code)
	if code == "" {
		return model.ErrNotFound("Invite code not found")
	}

	tag, err := s.db.Exec(ctx, `
		UPDATE invite_codes
		SET revoked_at = COALESCE(revoked_at, NOW())
		WHERE code = $1
	`, code)
	if err != nil {
		return fmt.Errorf("revoke invite: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound("Invite code not found")
	}
	return nil
}

// ValidateAndConsumeInvite atomically validates and increments use_count on an invite code.
// Returns 422 INVALID_INVITE if the code does not exist, is revoked, expired, or exhausted.
func (s *Service) ValidateAndConsumeInvite(ctx context.Context, code string) error {
	code = normalizeInviteCode(code)
	if code == "" {
		return model.ErrInvalidInvite("Invite code is required")
	}

	tag, err := s.db.Exec(ctx, `
		UPDATE invite_codes
		SET use_count = use_count + 1
		WHERE code = $1
		  AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > NOW())
		  AND use_count < max_uses
	`, code)
	if err != nil {
		return fmt.Errorf("consume invite code: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrInvalidInvite("Invite code is invalid, expired, revoked, or exhausted")
	}
	return nil
}

// GetOverview returns strictly operational instance metrics (counts, open reports,
// DB pool stats, disk usage, storage modes, uptime, Go runtime).
// Never computes user reach or engagement analytics.
func (s *Service) GetOverview(ctx context.Context) (*model.AdminOverview, error) {
	var totalUsers int64
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&totalUsers); err != nil {
		return nil, fmt.Errorf("count users: %w", err)
	}

	var activePosts int64
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM posts WHERE deleted_at IS NULL`).Scan(&activePosts); err != nil {
		return nil, fmt.Errorf("count active posts: %w", err)
	}

	var openReports int64
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM reports WHERE status = 'open'`).Scan(&openReports); err != nil {
		return nil, fmt.Errorf("count open reports: %w", err)
	}

	mediaFiles, mediaBytes, err := s.measureMediaStorage(ctx)
	if err != nil {
		return nil, err
	}

	uptime := int64(time.Since(s.startedAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}

	stat := s.db.Stat()
	poolStats := model.PoolStats{
		AcquiredConns: stat.AcquiredConns(),
		IdleConns:     stat.IdleConns(),
		TotalConns:    stat.TotalConns(),
		MaxConns:      stat.MaxConns(),
	}

	return &model.AdminOverview{
		TotalUsers:        totalUsers,
		ActivePosts:       activePosts,
		MediaFileCount:    mediaFiles,
		MediaDiskBytes:    mediaBytes,
		OpenReportsCount:  openReports,
		PoolAcquiredConns: poolStats.AcquiredConns,
		PoolIdleConns:     poolStats.IdleConns,
		PoolTotalConns:    poolStats.TotalConns,
		PoolMaxConns:      poolStats.MaxConns,
		Pool:              poolStats,
		DBMode:            s.dbMode,
		CacheMode:         s.cacheMode,
		UptimeSeconds:     uptime,
		GoVersion:         runtime.Version(),
	}, nil
}

// ListUsers returns accounts for superadmin management, optionally filtered by handle or display name.
func (s *Service) ListUsers(ctx context.Context, query string, limit int) ([]model.User, error) {
	if limit <= 0 {
		limit = defaultUserLimit
	}
	if limit > maxUserLimit {
		limit = maxUserLimit
	}

	q := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(query), "@"))

	var (
		rows pgx.Rows
		err  error
	)
	if q == "" {
		rows, err = s.db.Query(ctx, `
			SELECT id, handle, display_name, bio, location, avatar_url, banner_url,
			       follower_count, following_count, post_count, created_at, role, suspended_at
			FROM users
			ORDER BY created_at DESC, id DESC
			LIMIT $1
		`, limit)
	} else {
		pattern := "%" + likeEscaper.Replace(q) + "%"
		rows, err = s.db.Query(ctx, `
			SELECT id, handle, display_name, bio, location, avatar_url, banner_url,
			       follower_count, following_count, post_count, created_at, role, suspended_at
			FROM users
			WHERE handle_lower LIKE $1 ESCAPE '\'
			   OR LOWER(display_name) LIKE $1 ESCAPE '\'
			ORDER BY created_at DESC, id DESC
			LIMIT $2
		`, pattern, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list admin users: %w", err)
	}
	defer rows.Close()

	users := make([]model.User, 0)
	for rows.Next() {
		var u model.User
		var dbRole string
		if err := rows.Scan(
			&u.ID, &u.Handle, &u.DisplayName, &u.Bio, &u.Location,
			&u.AvatarURL, &u.BannerURL, &u.FollowerCount, &u.FollowingCount,
			&u.PostCount, &u.CreatedAt, &dbRole, &u.SuspendedAt,
		); err != nil {
			return nil, fmt.Errorf("scan admin user: %w", err)
		}
		if dbRole == model.RoleSuperadmin || dbRole == model.RoleModerator {
			u.Role = dbRole
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate admin users: %w", err)
	}
	return users, nil
}

// SuspendUser suspends targetID and revokes all of targetID's active sessions in PG and Redis.
// Prevents suspending oneself or another superadmin.
func (s *Service) SuspendUser(ctx context.Context, actorID, targetID int64) error {
	if targetID <= 0 {
		return model.ErrNotFound("User not found")
	}
	if actorID == targetID {
		return model.ErrValidation("You cannot suspend your own account")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin suspend user tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var targetRole string
	err = tx.QueryRow(ctx, `SELECT role FROM users WHERE id = $1 FOR UPDATE`, targetID).Scan(&targetRole)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("User not found")
		}
		return fmt.Errorf("lookup target user: %w", err)
	}
	if targetRole == model.RoleSuperadmin {
		return model.ErrForbidden("Cannot suspend a superadmin account")
	}

	if _, err := tx.Exec(ctx, `
		UPDATE users SET suspended_at = COALESCE(suspended_at, NOW()) WHERE id = $1
	`, targetID); err != nil {
		return fmt.Errorf("suspend user: %w", err)
	}

	sessionHashes, err := deleteUserSessionsTx(ctx, tx, targetID)
	if err != nil {
		return fmt.Errorf("revoke suspended user sessions: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit suspend user tx: %w", err)
	}

	s.invalidateUserCache(ctx, targetID)
	s.invalidateSessionCaches(ctx, sessionHashes)
	s.invalidateSuspendedUserTimelineCaches(ctx, targetID)
	return nil
}

// RestoreUser clears suspended_at on targetID and invalidates the cached profile and timeline caches.
func (s *Service) RestoreUser(ctx context.Context, targetID int64) error {
	if targetID <= 0 {
		return model.ErrNotFound("User not found")
	}

	tag, err := s.db.Exec(ctx, `UPDATE users SET suspended_at = NULL WHERE id = $1`, targetID)
	if err != nil {
		return fmt.Errorf("restore user: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound("User not found")
	}

	s.invalidateUserCache(ctx, targetID)
	s.invalidateRestoredUserTimelineCaches(ctx, targetID)
	return nil
}

// SetUserRole updates targetID's internal role ('user', 'moderator', or 'superadmin').
// Protects the instance by forbidding demotion of the last remaining superadmin.
func (s *Service) SetUserRole(ctx context.Context, actorID, targetID int64, role string) error {
	if targetID <= 0 {
		return model.ErrNotFound("User not found")
	}
	role = strings.ToLower(strings.TrimSpace(role))
	switch role {
	case model.RoleUser, model.RoleModerator, model.RoleSuperadmin:
	default:
		return model.ErrValidation("role must be 'user', 'moderator', or 'superadmin'")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin set user role tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock all current superadmins plus targetID in one strictly ascending Tier 5
	// (users.id ASC FOR UPDATE) pass so concurrent demotions of the last superadmins
	// serialize cleanly without deadlocks or write-skew.
	rows, err := tx.Query(ctx, `
		SELECT id, role
		FROM users
		WHERE role = 'superadmin' OR id = $1
		ORDER BY id ASC
		FOR UPDATE
	`, targetID)
	if err != nil {
		return fmt.Errorf("lock users for role change: %w", err)
	}
	var (
		targetFound     bool
		currentRole     string
		superadminCount int64
	)
	for rows.Next() {
		var (
			uid   int64
			uRole string
		)
		if scanErr := rows.Scan(&uid, &uRole); scanErr != nil {
			rows.Close()
			return fmt.Errorf("scan locked user for role change: %w", scanErr)
		}
		if uRole == model.RoleSuperadmin {
			superadminCount++
		}
		if uid == targetID {
			targetFound = true
			currentRole = uRole
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate locked users for role change: %w", err)
	}
	rows.Close()

	if !targetFound {
		return model.ErrNotFound("User not found")
	}

	if currentRole == model.RoleSuperadmin && role != model.RoleSuperadmin {
		if superadminCount <= 1 {
			return model.ErrValidation("Cannot demote the last superadmin on the instance")
		}
	}

	if _, err := tx.Exec(ctx, `UPDATE users SET role = $1 WHERE id = $2`, role, targetID); err != nil {
		return fmt.Errorf("update user role: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit set user role tx: %w", err)
	}

	s.invalidateUserCache(ctx, targetID)
	return nil
}

// ForceLogoutUser revokes every active session for targetID in PostgreSQL and Redis.
func (s *Service) ForceLogoutUser(ctx context.Context, targetID int64) (int64, error) {
	if targetID <= 0 {
		return 0, model.ErrNotFound("User not found")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin force logout tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, targetID).Scan(&exists); err != nil {
		return 0, fmt.Errorf("check user for force logout: %w", err)
	}
	if !exists {
		return 0, model.ErrNotFound("User not found")
	}

	sessionHashes, err := deleteUserSessionsTx(ctx, tx, targetID)
	if err != nil {
		return 0, fmt.Errorf("delete user sessions: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit force logout tx: %w", err)
	}

	s.invalidateSessionCaches(ctx, sessionHashes)
	return int64(len(sessionHashes)), nil
}

type cascadedRepost struct {
	PostID     int64
	ReposterID int64
}

type deletedUserCacheState struct {
	targetID         int64
	postIDs          []int64
	followerIDs      []int64
	followingIDs     []int64
	blockMutePeerIDs []int64
	affectedPostIDs  []int64
	cascadedReposts  []cascadedRepost
}

type deleteUserCommitResult struct {
	handleLower      string
	sessionHashes    [][]byte
	postIDs          []int64
	followerIDs      []int64
	followingIDs     []int64
	blockMutePeerIDs []int64
	affectedPostIDs  []int64
	cascadedReposts  []cascadedRepost
}

// DeleteUserAccount permanently deletes targetID (protecting oneself and all superadmin accounts),
// reconciles surviving users', posts', polls', lists', and starter packs' denormalized counters
// atomically under the global 6-tier lock DAG:
//
//	Tier 1: posts (id ASC) -> Tier 2: likes/bookmarks/post_mentions -> Tier 3: poll_options (id ASC) -> poll_votes
//	-> Tier 4: lists (id ASC) / starter_packs (id ASC) -> Tier 5: users (id ASC)
//	-> Tier 6: flock_edges, follow_requests, dm_conversations, notifications, reports (PK ASC) -> deferred bare reposts -> sessions -> users
//
// After acquiring users(targetID) FOR UPDATE in Tier 5, it verifies no unreconciled row snuck into
// the Tier 1..4 -> Tier 5 micro-window (rolling back and retrying up to 8 attempts if any did),
// guaranteeing zero deadlocks, zero unlocked cascades, and zero counter drift, then purges all
// affected user, post, graph, timeline, and session cache entries from Redis.
func (s *Service) DeleteUserAccount(ctx context.Context, actorID, targetID int64) error {
	if targetID <= 0 {
		return model.ErrNotFound("User not found")
	}
	if actorID == targetID {
		return model.ErrValidation("You cannot delete your own account from the admin console")
	}

	const maxDeleteUserAttempts = 8
	var (
		res       deleteUserCommitResult
		committed bool
	)
	for attempt := 0; attempt < maxDeleteUserAttempts; attempt++ {
		var (
			retry bool
			err   error
		)
		res, retry, err = s.deleteUserAccountAttempt(ctx, targetID)
		if err != nil {
			return err
		}
		if !retry {
			committed = true
			break
		}
	}
	if !committed {
		return fmt.Errorf("delete user account: exceeded %d retries due to concurrent user activity", maxDeleteUserAttempts)
	}

	s.invalidateUserAndHandleCache(ctx, targetID, res.handleLower)
	s.invalidateSessionCaches(ctx, res.sessionHashes)
	s.invalidateDeletedUserCaches(ctx, deletedUserCacheState{
		targetID:         targetID,
		postIDs:          res.postIDs,
		followerIDs:      res.followerIDs,
		followingIDs:     res.followingIDs,
		blockMutePeerIDs: res.blockMutePeerIDs,
		affectedPostIDs:  res.affectedPostIDs,
		cascadedReposts:  res.cascadedReposts,
	})
	return nil
}

func (s *Service) deleteUserAccountAttempt(ctx context.Context, targetID int64) (deleteUserCommitResult, bool, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return deleteUserCommitResult{}, false, fmt.Errorf("begin delete user tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Fast read-only pre-check (no users row lock yet so global 6-tier lock DAG is preserved).
	// Re-verified under FOR UPDATE once Tier 5 locks all touched users rows in id ASC order.
	var targetRole, handleLower string
	err = tx.QueryRow(ctx, `SELECT role, handle_lower FROM users WHERE id = $1`, targetID).Scan(&targetRole, &handleLower)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return deleteUserCommitResult{}, false, model.ErrNotFound("User not found")
		}
		return deleteUserCommitResult{}, false, fmt.Errorf("lookup user for delete: %w", err)
	}
	if targetRole == model.RoleSuperadmin {
		return deleteUserCommitResult{}, false, model.ErrForbidden("Cannot delete a superadmin account")
	}

	// Tier 1 -> Tier 2: Lock ALL touched posts in ONE strictly-ascending id ASC FOR UPDATE pass
	// BEFORE deleting any likes/bookmarks or mutating any posts rows, clear outgoing & incoming
	// likes/bookmarks/post_mentions while holding posts FOR UPDATE, reconcile surviving post
	// counters, soft-delete owned live posts and other users' bare reposts targeting owned posts,
	// and explicitly NULL out ON DELETE SET NULL FK columns on surviving posts. Hard-deletion of
	// allRepostIDs is deferred until Tier 6 (after Tier 5 users locks and Tier 6 notifications/reports
	// cleanup) so post deletion never cascades to Tier 6 tables before Tier 5.
	affectedPostIDs, cascadedReposts, ownedPostIDs, allRepostIDs, err := reconcileAndCascadePostsTx(ctx, tx, targetID)
	if err != nil {
		return deleteUserCommitResult{}, false, fmt.Errorf("reconcile and cascade posts before delete: %w", err)
	}
	deletedPostIDs := make([]int64, 0, len(ownedPostIDs)+len(allRepostIDs))
	deletedPostIDs = append(deletedPostIDs, ownedPostIDs...)
	deletedPostIDs = append(deletedPostIDs, allRepostIDs...)
	if len(deletedPostIDs) > 0 {
		slices.Sort(deletedPostIDs)
	}

	// Tier 3: Lock ALL touched poll_options (from targetID's votes AND deleted posts' polls)
	// in ONE strictly-ascending id ASC FOR UPDATE pass BEFORE deleting poll_votes and decrementing
	// surviving poll_options.vote_count.
	lockedPollOptionIDs, affectedPollPostIDs, err := reconcilePollsTx(ctx, tx, targetID, deletedPostIDs)
	if err != nil {
		return deleteUserCommitResult{}, false, fmt.Errorf("reconcile poll_options vote_count before delete: %w", err)
	}
	if len(affectedPollPostIDs) > 0 {
		affectedPostIDs = appendUniqueInt64(affectedPostIDs, affectedPollPostIDs...)
	}

	// Tier 4: Lock ALL touched lists (owned by targetID, containing targetID, OR pinned by targetID)
	// in id ASC FOR UPDATE order, delete targetID's pinned list rows, reconcile surviving lists'
	// member_count, and explicitly DELETE targetID's own lists right here (before Tier 5).
	// Do the exact same for starter_packs.
	if err := reconcileListsTx(ctx, tx, targetID); err != nil {
		return deleteUserCommitResult{}, false, fmt.Errorf("reconcile lists before delete: %w", err)
	}
	if err := reconcileStarterPacksTx(ctx, tx, targetID); err != nil {
		return deleteUserCommitResult{}, false, fmt.Errorf("reconcile starter_packs before delete: %w", err)
	}

	// Tier 5: Lock ALL touched users rows (targetID + surviving followers/followees/reposters)
	// in strictly ascending ORDER BY id ASC FOR UPDATE so concurrent Flock (ORDER BY id ASC FOR UPDATE)
	// and post/list/poll writers can never deadlock with DeleteUserAccount.
	reposterCounts := make(map[int64]int, len(cascadedReposts))
	for _, cr := range cascadedReposts {
		if cr.ReposterID > 0 && cr.ReposterID != targetID {
			reposterCounts[cr.ReposterID]++
		}
	}

	var lockedRole, lockedHandleLower string
	const maxUserLockAttempts = 16
	lockedAllUsers := false
	for attempt := 0; attempt < maxUserLockAttempts; attempt++ {
		if _, err := tx.Exec(ctx, `SAVEPOINT before_user_locks`); err != nil {
			return deleteUserCommitResult{}, false, fmt.Errorf("create user-lock savepoint: %w", err)
		}

		followPeers, err := listActiveFollowPeersTx(ctx, tx, targetID)
		if err != nil {
			return deleteUserCommitResult{}, false, fmt.Errorf("list active follow peers before user lock: %w", err)
		}

		lockSet := make(map[int64]struct{}, 1+len(reposterCounts)+len(followPeers))
		lockSet[targetID] = struct{}{}
		for uid := range reposterCounts {
			lockSet[uid] = struct{}{}
		}
		for _, pid := range followPeers {
			if pid > 0 {
				lockSet[pid] = struct{}{}
			}
		}
		lockIDs := make([]int64, 0, len(lockSet))
		for uid := range lockSet {
			lockIDs = append(lockIDs, uid)
		}
		slices.Sort(lockIDs)

		lockedIDs, err := queryInt64ListTx(ctx, tx, `
			SELECT id
			FROM users
			WHERE id = ANY($1::bigint[])
			ORDER BY id ASC
			FOR UPDATE
		`, lockIDs)
		if err != nil {
			return deleteUserCommitResult{}, false, fmt.Errorf("lock touched users in ascending order: %w", err)
		}
		lockedMap := make(map[int64]struct{}, len(lockedIDs))
		for _, uid := range lockedIDs {
			lockedMap[uid] = struct{}{}
		}

		if _, ok := lockedMap[targetID]; !ok {
			return deleteUserCommitResult{}, false, model.ErrNotFound("User not found")
		}
		err = tx.QueryRow(ctx, `SELECT role, handle_lower FROM users WHERE id = $1`, targetID).Scan(&lockedRole, &lockedHandleLower)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return deleteUserCommitResult{}, false, model.ErrNotFound("User not found")
			}
			return deleteUserCommitResult{}, false, fmt.Errorf("re-verify target user under lock: %w", err)
		}
		if lockedRole == model.RoleSuperadmin {
			return deleteUserCommitResult{}, false, model.ErrForbidden("Cannot delete a superadmin account")
		}

		// With targetID now locked FOR UPDATE, no new Flock follow/unfollow/block involving targetID
		// can commit. Verify no new peer appeared between reading followPeers and acquiring FOR UPDATE.
		currentPeers, err := listActiveFollowPeersTx(ctx, tx, targetID)
		if err != nil {
			return deleteUserCommitResult{}, false, fmt.Errorf("re-check active follow peers under user lock: %w", err)
		}
		missingPeer := false
		for _, pid := range currentPeers {
			if pid > 0 {
				if _, ok := lockedMap[pid]; !ok {
					missingPeer = true
					break
				}
			}
		}
		if missingPeer {
			if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_user_locks`); err != nil {
				return deleteUserCommitResult{}, false, fmt.Errorf("rollback to user-lock savepoint: %w", err)
			}
			continue
		}

		if _, err := tx.Exec(ctx, `RELEASE SAVEPOINT before_user_locks`); err != nil {
			return deleteUserCommitResult{}, false, fmt.Errorf("release user-lock savepoint: %w", err)
		}
		lockedAllUsers = true
		break
	}
	if !lockedAllUsers {
		return deleteUserCommitResult{}, false, fmt.Errorf("lock touched users: exceeded %d retries due to concurrent graph updates", maxUserLockAttempts)
	}
	handleLower = lockedHandleLower

	// Completeness check (under users(targetID) FOR UPDATE):
	// Now that no concurrent transaction can acquire FK FOR KEY SHARE on users(targetID) to insert
	// new rows referencing targetID, verify zero unreconciled rows snuck into the Tier 1..4 -> Tier 5
	// micro-window. If any exist, roll back cleanly and retry from Tier 1.
	dirty, err := hasUnreconciledUserRowsTx(ctx, tx, targetID, ownedPostIDs, allRepostIDs, lockedPollOptionIDs)
	if err != nil {
		return deleteUserCommitResult{}, false, fmt.Errorf("verify user deletion completeness: %w", err)
	}
	if dirty {
		return deleteUserCommitResult{}, true, nil
	}

	// Tier 6a: Lock ALL flock_edges touching targetID (FOLLOW, BLOCK, MUTE, active and inactive) in
	// deterministic PK (source_id, edge_type, destination_id) ASC order, collect active follow/block/mute
	// peers, and delete them explicitly so concurrent DeleteUserAccount calls never deadlock on FK cascades.
	followerIDs, followingIDs, blockMutePeerIDs, err := deleteAllFlockEdgesTx(ctx, tx, targetID)
	if err != nil {
		return deleteUserCommitResult{}, false, fmt.Errorf("delete flock edges before delete: %w", err)
	}

	// Reconcile surviving users' following_count, follower_count, and post_count in one ascending-ID batch.
	// Every surviving user in this update is already locked FOR UPDATE in id ASC order.
	type userCounterDelta struct {
		followingDec int
		followerDec  int
		postDec      int
	}
	userDeltas := make(map[int64]*userCounterDelta, len(followerIDs)+len(followingIDs)+len(reposterCounts))
	getUserDelta := func(uid int64) *userCounterDelta {
		d, ok := userDeltas[uid]
		if !ok {
			d = &userCounterDelta{}
			userDeltas[uid] = d
		}
		return d
	}
	for _, fid := range followerIDs {
		if fid > 0 && fid != targetID {
			getUserDelta(fid).followingDec++
		}
	}
	for _, gid := range followingIDs {
		if gid > 0 && gid != targetID {
			getUserDelta(gid).followerDec++
		}
	}
	for uid, cnt := range reposterCounts {
		if uid > 0 && uid != targetID && cnt > 0 {
			getUserDelta(uid).postDec += cnt
		}
	}
	if len(userDeltas) > 0 {
		survUIDs := make([]int64, 0, len(userDeltas))
		for uid := range userDeltas {
			survUIDs = append(survUIDs, uid)
		}
		slices.Sort(survUIDs)

		followingDecs := make([]int, len(survUIDs))
		followerDecs := make([]int, len(survUIDs))
		postDecs := make([]int, len(survUIDs))
		for i, uid := range survUIDs {
			d := userDeltas[uid]
			followingDecs[i] = d.followingDec
			followerDecs[i] = d.followerDec
			postDecs[i] = d.postDec
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users u
			SET following_count = GREATEST(u.following_count - v.following_dec, 0),
			    follower_count  = GREATEST(u.follower_count  - v.follower_dec,  0),
			    post_count      = GREATEST(u.post_count      - v.post_dec,      0)
			FROM unnest($1::bigint[], $2::int[], $3::int[], $4::int[]) AS v(uid, following_dec, follower_dec, post_dec)
			WHERE u.id = v.uid
		`, survUIDs, followingDecs, followerDecs, postDecs); err != nil {
			return deleteUserCommitResult{}, false, fmt.Errorf("reconcile surviving users counters before delete: %w", err)
		}
	}

	// Tier 6b-6e: Lock and clean all remaining multi-FK Tier 6 tables in fixed global table order
	// and deterministic PK ASC order before deferred post deletion and DELETE FROM users.
	if err := cleanFollowRequestsTx(ctx, tx, targetID); err != nil {
		return deleteUserCommitResult{}, false, err
	}
	if err := cleanDMConversationsTx(ctx, tx, targetID); err != nil {
		return deleteUserCommitResult{}, false, err
	}
	if err := cleanNotificationsTx(ctx, tx, targetID, deletedPostIDs); err != nil {
		return deleteUserCommitResult{}, false, err
	}
	if err := cleanReportsTx(ctx, tx, targetID, deletedPostIDs); err != nil {
		return deleteUserCommitResult{}, false, err
	}

	// Deferred Tier 6 hard-delete of other users' cascaded bare reposts (already locked FOR UPDATE
	// in Tier 1 and soft-deleted, with all notifications/reports already cleaned above).
	if len(allRepostIDs) > 0 && len(deletedPostIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM posts
			WHERE id = ANY($1::bigint[])
			  AND author_id <> $2
			  AND repost_of_id = ANY($3::bigint[])
		`, allRepostIDs, targetID, deletedPostIDs); err != nil {
			return deleteUserCommitResult{}, false, fmt.Errorf("delete cascaded bare reposts: %w", err)
		}
	}

	sessionHashes, err := deleteUserSessionsTx(ctx, tx, targetID)
	if err != nil {
		return deleteUserCommitResult{}, false, fmt.Errorf("revoke sessions before delete: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, targetID); err != nil {
		return deleteUserCommitResult{}, false, fmt.Errorf("delete user account: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return deleteUserCommitResult{}, false, fmt.Errorf("commit delete user tx: %w", err)
	}

	return deleteUserCommitResult{
		handleLower:      handleLower,
		sessionHashes:    sessionHashes,
		postIDs:          ownedPostIDs,
		followerIDs:      followerIDs,
		followingIDs:     followingIDs,
		blockMutePeerIDs: blockMutePeerIDs,
		affectedPostIDs:  affectedPostIDs,
		cascadedReposts:  cascadedReposts,
	}, false, nil
}

// PruneExpiredSessions removes all expired rows from the sessions table and returns the deleted count.
// Rows are pre-locked in deterministic PK order (token_hash ASC) before deletion so concurrent
// per-user session revocations (deleteUserSessionsTx) never deadlock (40P01).
func (s *Service) PruneExpiredSessions(ctx context.Context) (int64, error) {
	tag, err := s.db.Exec(ctx, `
		WITH locked AS MATERIALIZED (
			SELECT token_hash
			FROM sessions
			WHERE expires_at <= NOW()
			ORDER BY token_hash ASC
			FOR UPDATE
		)
		DELETE FROM sessions s
		USING locked l
		WHERE s.token_hash = l.token_hash
	`)
	if err != nil {
		return 0, fmt.Errorf("prune expired sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

func listActiveFollowPeersTx(ctx context.Context, tx pgx.Tx, userID int64) ([]int64, error) {
	return queryInt64ListTx(ctx, tx, `
		SELECT DISTINCT CASE WHEN source_id = $1 THEN destination_id ELSE source_id END
		FROM flock_edges
		WHERE (source_id = $1 OR destination_id = $1)
		  AND edge_type = 'FOLLOW'
		  AND state = 1
	`, userID)
}

func deleteAllFlockEdgesTx(
	ctx context.Context,
	tx pgx.Tx,
	targetID int64,
) (followerIDs, followingIDs, blockMutePeerIDs []int64, err error) {
	rows, err := tx.Query(ctx, `
		SELECT source_id, edge_type, destination_id, state
		FROM flock_edges
		WHERE source_id = $1 OR destination_id = $1
		ORDER BY source_id ASC, edge_type ASC, destination_id ASC
		FOR UPDATE
	`, targetID)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()

	var (
		edgeCount     int
		blockMuteSeen map[int64]struct{}
	)
	for rows.Next() {
		var (
			srcID    int64
			edgeType string
			dstID    int64
			state    int16
		)
		if scanErr := rows.Scan(&srcID, &edgeType, &dstID, &state); scanErr != nil {
			return nil, nil, nil, scanErr
		}
		edgeCount++
		if state != 1 {
			continue
		}
		switch edgeType {
		case "FOLLOW":
			if dstID == targetID {
				followerIDs = append(followerIDs, srcID)
			} else if srcID == targetID {
				followingIDs = append(followingIDs, dstID)
			}
		case "BLOCK", "MUTE":
			peerID := srcID
			if srcID == targetID {
				peerID = dstID
			}
			if peerID > 0 && peerID != targetID {
				if blockMuteSeen == nil {
					blockMuteSeen = make(map[int64]struct{})
				}
				if _, ok := blockMuteSeen[peerID]; !ok {
					blockMuteSeen[peerID] = struct{}{}
					blockMutePeerIDs = append(blockMutePeerIDs, peerID)
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}
	rows.Close()

	if edgeCount > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM flock_edges
			WHERE source_id = $1 OR destination_id = $1
		`, targetID); err != nil {
			return nil, nil, nil, err
		}
	}
	return followerIDs, followingIDs, blockMutePeerIDs, nil
}

func cleanFollowRequestsTx(ctx context.Context, tx pgx.Tx, targetID int64) error {
	tag, err := tx.Exec(ctx, `
		SELECT requester_id, target_id
		FROM follow_requests
		WHERE requester_id = $1 OR target_id = $1
		ORDER BY requester_id ASC, target_id ASC
		FOR UPDATE
	`, targetID)
	if err != nil {
		return fmt.Errorf("lock follow_requests before delete: %w", err)
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM follow_requests
			WHERE requester_id = $1 OR target_id = $1
		`, targetID); err != nil {
			return fmt.Errorf("delete follow_requests before delete: %w", err)
		}
	}
	return nil
}

func cleanDMConversationsTx(ctx context.Context, tx pgx.Tx, targetID int64) error {
	tag, err := tx.Exec(ctx, `
		SELECT id
		FROM dm_conversations
		WHERE user_a_id = $1 OR user_b_id = $1
		ORDER BY id ASC
		FOR UPDATE
	`, targetID)
	if err != nil {
		return fmt.Errorf("lock dm_conversations before delete: %w", err)
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM dm_conversations
			WHERE user_a_id = $1 OR user_b_id = $1
		`, targetID); err != nil {
			return fmt.Errorf("delete dm_conversations before delete: %w", err)
		}
	}
	return nil
}

func cleanNotificationsTx(ctx context.Context, tx pgx.Tx, targetID int64, deletedPostIDs []int64) error {
	if len(deletedPostIDs) > 0 {
		tag, err := tx.Exec(ctx, `
			SELECT id
			FROM notifications
			WHERE recipient_id = $1
			   OR actor_id = $1
			   OR post_id = ANY($2::bigint[])
			ORDER BY id ASC
			FOR UPDATE
		`, targetID, deletedPostIDs)
		if err != nil {
			return fmt.Errorf("lock notifications before delete: %w", err)
		}
		if tag.RowsAffected() > 0 {
			if _, err := tx.Exec(ctx, `
				DELETE FROM notifications
				WHERE recipient_id = $1
				   OR actor_id = $1
				   OR post_id = ANY($2::bigint[])
			`, targetID, deletedPostIDs); err != nil {
				return fmt.Errorf("delete notifications before delete: %w", err)
			}
		}
		return nil
	}

	tag, err := tx.Exec(ctx, `
		SELECT id
		FROM notifications
		WHERE recipient_id = $1
		   OR actor_id = $1
		ORDER BY id ASC
		FOR UPDATE
	`, targetID)
	if err != nil {
		return fmt.Errorf("lock notifications before delete: %w", err)
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM notifications
			WHERE recipient_id = $1
			   OR actor_id = $1
		`, targetID); err != nil {
			return fmt.Errorf("delete notifications before delete: %w", err)
		}
	}
	return nil
}

func cleanReportsTx(ctx context.Context, tx pgx.Tx, targetID int64, deletedPostIDs []int64) error {
	if len(deletedPostIDs) > 0 {
		tag, err := tx.Exec(ctx, `
			SELECT id
			FROM reports
			WHERE reporter_id = $1
			   OR target_user_id = $1
			   OR resolved_by = $1
			   OR target_post_id = ANY($2::bigint[])
			ORDER BY id ASC
			FOR UPDATE
		`, targetID, deletedPostIDs)
		if err != nil {
			return fmt.Errorf("lock reports before delete: %w", err)
		}
		if tag.RowsAffected() > 0 {
			if _, err := tx.Exec(ctx, `
				DELETE FROM reports
				WHERE reporter_id = $1
				   OR target_user_id = $1
			`, targetID); err != nil {
				return fmt.Errorf("delete reports before delete: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE reports
				SET resolved_by    = CASE WHEN resolved_by = $1 THEN NULL ELSE resolved_by END,
				    target_post_id = CASE WHEN target_post_id = ANY($2::bigint[]) THEN NULL ELSE target_post_id END
				WHERE resolved_by = $1
				   OR target_post_id = ANY($2::bigint[])
			`, targetID, deletedPostIDs); err != nil {
				return fmt.Errorf("clear report references before delete: %w", err)
			}
		}
		return nil
	}

	tag, err := tx.Exec(ctx, `
		SELECT id
		FROM reports
		WHERE reporter_id = $1
		   OR target_user_id = $1
		   OR resolved_by = $1
		ORDER BY id ASC
		FOR UPDATE
	`, targetID)
	if err != nil {
		return fmt.Errorf("lock reports before delete: %w", err)
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM reports
			WHERE reporter_id = $1
			   OR target_user_id = $1
		`, targetID); err != nil {
			return fmt.Errorf("delete reports before delete: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE reports
			SET resolved_by = NULL
			WHERE resolved_by = $1
		`, targetID); err != nil {
			return fmt.Errorf("clear report resolver references before delete: %w", err)
		}
	}
	return nil
}

type ownedPostRow struct {
	id       int64
	replyTo  *int64
	repostOf *int64
	quoteOf  *int64
	isLive   bool
}

func listOwnedPostRowsTx(ctx context.Context, tx pgx.Tx, targetID int64) ([]ownedPostRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, in_reply_to_post_id, repost_of_id, quote_of_id, deleted_at IS NULL
		FROM posts
		WHERE author_id = $1
	`, targetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ownedPostRow
	for rows.Next() {
		var r ownedPostRow
		if scanErr := rows.Scan(&r.id, &r.replyTo, &r.repostOf, &r.quoteOf, &r.isLive); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

type cascadedRepostRow struct {
	id     int64
	isLive bool
}

// listCascadedRepostRowsTx returns all other users' bare reposts targeting ownedIDs
// (including transitive repost-of-repost chains) that are locked and soft-deleted in Tier 1
// and hard-deleted in Tier 6 after notifications/reports cleanup.
func listCascadedRepostRowsTx(ctx context.Context, tx pgx.Tx, targetID int64, ownedIDs []int64) ([]cascadedRepostRow, error) {
	if len(ownedIDs) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		WITH RECURSIVE cascaded_reposts AS (
			SELECT id, deleted_at IS NULL AS is_live
			FROM posts
			WHERE author_id <> $1
			  AND repost_of_id = ANY($2::bigint[])
			UNION
			SELECT p.id, p.deleted_at IS NULL AS is_live
			FROM posts p
			JOIN cascaded_reposts cr ON p.repost_of_id = cr.id
			WHERE p.author_id <> $1
		)
		SELECT id, is_live FROM cascaded_reposts
	`, targetID, ownedIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []cascadedRepostRow
	for rows.Next() {
		var r cascadedRepostRow
		if scanErr := rows.Scan(&r.id, &r.isLive); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// listReferencingPostIDsTx returns all other users' posts (live and soft-deleted) that
// reference targetID via in_reply_to_user_id or reference any post in deletedPostIDs
// (ownedIDs ∪ cascadedRepostIDs) via in_reply_to_post_id, quote_of_id, or repost_of_id.
func listReferencingPostIDsTx(ctx context.Context, tx pgx.Tx, targetID int64, deletedPostIDs []int64) ([]int64, error) {
	if len(deletedPostIDs) > 0 {
		return queryInt64ListTx(ctx, tx, `
			SELECT id
			FROM posts
			WHERE author_id <> $1
			  AND (
				  in_reply_to_user_id = $1
				  OR in_reply_to_post_id = ANY($2::bigint[])
				  OR quote_of_id = ANY($2::bigint[])
				  OR repost_of_id = ANY($2::bigint[])
			  )
		`, targetID, deletedPostIDs)
	}
	return queryInt64ListTx(ctx, tx, `
		SELECT id
		FROM posts
		WHERE author_id <> $1
		  AND in_reply_to_user_id = $1
	`, targetID)
}

// reconcileAndCascadePostsTx implements Tier 1 (posts id ASC FOR UPDATE) -> Tier 2 (likes/bookmarks):
// it acquires ALL posts row locks needed by DeleteUserAccount in ONE SINGLE strictly-ascending
// ORDER BY id ASC FOR UPDATE pass (with a savepoint retry if any concurrent row appears in the
// micro-window before locking), then deletes targetID's outgoing likes/bookmarks/post_mentions,
// clears other users' likes/bookmarks/post_mentions on targetID's posts and cascaded bare reposts,
// soft-deletes owned live posts, reconciles surviving live post counters, soft-deletes other users'
// bare reposts targeting owned posts, and explicitly NULLs out ON DELETE SET NULL FK columns on all
// surviving posts referencing owned posts or cascaded bare reposts. It returns allRepostIDs so the
// caller defers their hard-deletion until Tier 6 (after Tier 5 users locks and Tier 6 notifications/
// reports cleanup), preventing post deletion from locking Tier 6 tables before Tier 5.
func reconcileAndCascadePostsTx(
	ctx context.Context,
	tx pgx.Tx,
	targetID int64,
) ([]int64, []cascadedRepost, []int64, []int64, error) {
	const maxPostLockAttempts = 16
	var (
		ownedAllIDs      []int64
		liveOwnedIDs     []int64
		allRepostIDs     []int64
		liveRepostIDs    []int64
		lockedAllPostIDs []int64
		lockedAll        bool
	)

	for attempt := 0; attempt < maxPostLockAttempts; attempt++ {
		if _, err := tx.Exec(ctx, `SAVEPOINT before_post_locks`); err != nil {
			return nil, nil, nil, nil, fmt.Errorf("create post-lock savepoint: %w", err)
		}

		// Read-only pre-scan (zero row locks) of ALL posts that will be read-locked or mutated:
		//  a. ALL targetID's own posts (both live AND already soft-deleted)
		//  b. in_reply_to_post_id, repost_of_id, and quote_of_id of targetID's live owned posts
		//  c. targetID's outgoing likes, outgoing bookmarks, and incoming post_mentions post IDs
		//  d. ALL other users' cascaded bare reposts targeting owned posts (transitively)
		//  e. ALL other users' posts referencing targetID, targetID's owned posts, or cascaded bare reposts
		ownedRows, err := listOwnedPostRowsTx(ctx, tx, targetID)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("pre-scan owned posts: %w", err)
		}

		scanLikePostIDs, err := queryInt64ListTx(ctx, tx, `SELECT post_id FROM likes WHERE user_id = $1`, targetID)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("pre-scan liked posts: %w", err)
		}
		scanBookmarkPostIDs, err := queryInt64ListTx(ctx, tx, `SELECT post_id FROM bookmarks WHERE user_id = $1`, targetID)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("pre-scan bookmarked posts: %w", err)
		}
		scanMentionPostIDs, err := queryInt64ListTx(ctx, tx, `SELECT post_id FROM post_mentions WHERE mentioned_user_id = $1`, targetID)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("pre-scan mentioned posts: %w", err)
		}

		lockSet := make(map[int64]struct{}, len(ownedRows)*2+len(scanLikePostIDs)+len(scanBookmarkPostIDs)+len(scanMentionPostIDs))
		scanOwnedIDs := make([]int64, 0, len(ownedRows))
		for _, r := range ownedRows {
			if r.id > 0 {
				lockSet[r.id] = struct{}{}
				scanOwnedIDs = append(scanOwnedIDs, r.id)
			}
			if r.isLive {
				if r.replyTo != nil && *r.replyTo > 0 {
					lockSet[*r.replyTo] = struct{}{}
				}
				if r.repostOf != nil && *r.repostOf > 0 {
					lockSet[*r.repostOf] = struct{}{}
				}
				if r.quoteOf != nil && *r.quoteOf > 0 {
					lockSet[*r.quoteOf] = struct{}{}
				}
			}
		}
		for _, pid := range scanLikePostIDs {
			if pid > 0 {
				lockSet[pid] = struct{}{}
			}
		}
		for _, pid := range scanBookmarkPostIDs {
			if pid > 0 {
				lockSet[pid] = struct{}{}
			}
		}
		for _, pid := range scanMentionPostIDs {
			if pid > 0 {
				lockSet[pid] = struct{}{}
			}
		}

		scanCascadedReposts, err := listCascadedRepostRowsTx(ctx, tx, targetID, scanOwnedIDs)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("pre-scan cascaded reposts: %w", err)
		}
		scanDeletedPostIDs := make([]int64, 0, len(scanOwnedIDs)+len(scanCascadedReposts))
		scanDeletedPostIDs = append(scanDeletedPostIDs, scanOwnedIDs...)
		for _, r := range scanCascadedReposts {
			if r.id > 0 {
				lockSet[r.id] = struct{}{}
				scanDeletedPostIDs = append(scanDeletedPostIDs, r.id)
			}
		}

		scanRefPostIDs, err := listReferencingPostIDsTx(ctx, tx, targetID, scanDeletedPostIDs)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("pre-scan referencing posts: %w", err)
		}
		for _, pid := range scanRefPostIDs {
			if pid > 0 {
				lockSet[pid] = struct{}{}
			}
		}

		// Acquire ALL posts row locks in ONE SINGLE strictly-ascending pass before any likes/bookmarks/posts DML.
		var lockedPostIDs []int64
		lockedMap := make(map[int64]struct{}, len(lockSet))
		if len(lockSet) > 0 {
			lockIDs := make([]int64, 0, len(lockSet))
			for pid := range lockSet {
				lockIDs = append(lockIDs, pid)
			}
			slices.Sort(lockIDs)

			lockedPostIDs, err = queryInt64ListTx(ctx, tx, `
				SELECT id
				FROM posts
				WHERE id = ANY($1::bigint[])
				ORDER BY id ASC
				FOR UPDATE
			`, lockIDs)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("lock touched posts in ascending order: %w", err)
			}
			for _, pid := range lockedPostIDs {
				lockedMap[pid] = struct{}{}
			}
		}

		// Re-check under the held FOR UPDATE locks that ALL of (a)-(e) are covered with zero missing IDs.
		curOwnedRows, err := listOwnedPostRowsTx(ctx, tx, targetID)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("re-check owned posts under lock: %w", err)
		}

		missing := false
		curOwnedAll := make([]int64, 0, len(curOwnedRows))
		curLiveOwned := make([]int64, 0, len(curOwnedRows))
		for _, r := range curOwnedRows {
			if r.id > 0 {
				if _, ok := lockedMap[r.id]; !ok {
					missing = true
					break
				}
				curOwnedAll = append(curOwnedAll, r.id)
			}
			if r.isLive {
				if r.replyTo != nil && *r.replyTo > 0 {
					if _, ok := lockedMap[*r.replyTo]; !ok {
						missing = true
						break
					}
				}
				if r.repostOf != nil && *r.repostOf > 0 {
					if _, ok := lockedMap[*r.repostOf]; !ok {
						missing = true
						break
					}
				}
				if r.quoteOf != nil && *r.quoteOf > 0 {
					if _, ok := lockedMap[*r.quoteOf]; !ok {
						missing = true
						break
					}
				}
				if r.id > 0 {
					curLiveOwned = append(curLiveOwned, r.id)
				}
			}
		}

		if !missing {
			curLikePostIDs, err := queryInt64ListTx(ctx, tx, `SELECT post_id FROM likes WHERE user_id = $1`, targetID)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("re-check liked posts under lock: %w", err)
			}
			for _, pid := range curLikePostIDs {
				if pid > 0 {
					if _, ok := lockedMap[pid]; !ok {
						missing = true
						break
					}
				}
			}
		}

		if !missing {
			curBookmarkPostIDs, err := queryInt64ListTx(ctx, tx, `SELECT post_id FROM bookmarks WHERE user_id = $1`, targetID)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("re-check bookmarked posts under lock: %w", err)
			}
			for _, pid := range curBookmarkPostIDs {
				if pid > 0 {
					if _, ok := lockedMap[pid]; !ok {
						missing = true
						break
					}
				}
			}
		}

		if !missing {
			curMentionPostIDs, err := queryInt64ListTx(ctx, tx, `SELECT post_id FROM post_mentions WHERE mentioned_user_id = $1`, targetID)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("re-check mentioned posts under lock: %w", err)
			}
			for _, pid := range curMentionPostIDs {
				if pid > 0 {
					if _, ok := lockedMap[pid]; !ok {
						missing = true
						break
					}
				}
			}
		}

		var (
			curAllReposts  []int64
			curLiveReposts []int64
		)
		if !missing {
			curCascadedReposts, err := listCascadedRepostRowsTx(ctx, tx, targetID, curOwnedAll)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("re-check cascaded reposts under lock: %w", err)
			}
			for _, r := range curCascadedReposts {
				if r.id > 0 {
					if _, ok := lockedMap[r.id]; !ok {
						missing = true
						break
					}
					curAllReposts = append(curAllReposts, r.id)
					if r.isLive {
						curLiveReposts = append(curLiveReposts, r.id)
					}
				}
			}
		}

		if !missing {
			curDeletedPostIDs := make([]int64, 0, len(curOwnedAll)+len(curAllReposts))
			curDeletedPostIDs = append(curDeletedPostIDs, curOwnedAll...)
			curDeletedPostIDs = append(curDeletedPostIDs, curAllReposts...)
			curRefPostIDs, err := listReferencingPostIDsTx(ctx, tx, targetID, curDeletedPostIDs)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("re-check referencing posts under lock: %w", err)
			}
			for _, pid := range curRefPostIDs {
				if pid > 0 {
					if _, ok := lockedMap[pid]; !ok {
						missing = true
						break
					}
				}
			}
		}

		if missing {
			if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_post_locks`); err != nil {
				return nil, nil, nil, nil, fmt.Errorf("rollback to post-lock savepoint: %w", err)
			}
			continue
		}

		if _, err := tx.Exec(ctx, `RELEASE SAVEPOINT before_post_locks`); err != nil {
			return nil, nil, nil, nil, fmt.Errorf("release post-lock savepoint: %w", err)
		}
		ownedAllIDs = curOwnedAll
		liveOwnedIDs = curLiveOwned
		allRepostIDs = curAllReposts
		liveRepostIDs = curLiveReposts
		lockedAllPostIDs = lockedPostIDs
		lockedAll = true
		break
	}
	if !lockedAll {
		return nil, nil, nil, nil, fmt.Errorf("lock touched posts: exceeded %d retries due to concurrent post updates", maxPostLockAttempts)
	}

	type postDelta struct {
		likeDec     int
		bookmarkDec int
		replyDec    int
		repostDec   int
		quoteDec    int
	}
	deltas := make(map[int64]*postDelta, len(lockedAllPostIDs))
	getDelta := func(pid int64) *postDelta {
		d, ok := deltas[pid]
		if !ok {
			d = &postDelta{}
			deltas[pid] = d
		}
		return d
	}

	// Tier 2: Delete targetID's outgoing likes, bookmarks, and incoming post_mentions ONLY for
	// already-locked posts (strictly enforcing Tier 1 posts -> Tier 2 likes/bookmarks/post_mentions).
	if len(lockedAllPostIDs) > 0 {
		likedPostIDs, err := queryInt64ListTx(ctx, tx, `
			DELETE FROM likes
			WHERE user_id = $1
			  AND post_id = ANY($2::bigint[])
			RETURNING post_id
		`, targetID, lockedAllPostIDs)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("delete likes before user delete: %w", err)
		}
		for _, pid := range likedPostIDs {
			if pid > 0 {
				getDelta(pid).likeDec++
			}
		}

		bookmarkedPostIDs, err := queryInt64ListTx(ctx, tx, `
			DELETE FROM bookmarks
			WHERE user_id = $1
			  AND post_id = ANY($2::bigint[])
			RETURNING post_id
		`, targetID, lockedAllPostIDs)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("delete bookmarks before user delete: %w", err)
		}
		for _, pid := range bookmarkedPostIDs {
			if pid > 0 {
				getDelta(pid).bookmarkDec++
			}
		}

		if _, err := tx.Exec(ctx, `
			DELETE FROM post_mentions
			WHERE mentioned_user_id = $1
			  AND post_id = ANY($2::bigint[])
		`, targetID, lockedAllPostIDs); err != nil {
			return nil, nil, nil, nil, fmt.Errorf("delete incoming post_mentions before user delete: %w", err)
		}
	}

	// Clear ALL other users' likes, bookmarks, and post_mentions on targetID's owned posts and
	// cascaded bare reposts while holding posts FOR UPDATE so DELETE FROM users never acquires
	// unlocked engagement/mention row locks in Tier 5.
	deletedPostIDs := make([]int64, 0, len(ownedAllIDs)+len(allRepostIDs))
	deletedPostIDs = append(deletedPostIDs, ownedAllIDs...)
	deletedPostIDs = append(deletedPostIDs, allRepostIDs...)
	if len(deletedPostIDs) > 0 {
		slices.Sort(deletedPostIDs)
		if _, err := tx.Exec(ctx, `DELETE FROM likes WHERE post_id = ANY($1::bigint[])`, deletedPostIDs); err != nil {
			return nil, nil, nil, nil, fmt.Errorf("clear likes on owned posts before user delete: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM bookmarks WHERE post_id = ANY($1::bigint[])`, deletedPostIDs); err != nil {
			return nil, nil, nil, nil, fmt.Errorf("clear bookmarks on owned posts before user delete: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM post_mentions WHERE post_id = ANY($1::bigint[])`, deletedPostIDs); err != nil {
			return nil, nil, nil, nil, fmt.Errorf("clear post_mentions on owned posts before user delete: %w", err)
		}
	}

	// Soft-delete targetID's still-live posts (all already locked FOR UPDATE above),
	// re-checking deleted_at IS NULL so concurrently soft-deleted posts never double-decrement.
	if len(liveOwnedIDs) > 0 {
		slices.Sort(liveOwnedIDs)
		rows, err := tx.Query(ctx, `
			UPDATE posts
			SET deleted_at = NOW()
			WHERE id = ANY($1::bigint[])
			  AND author_id = $2
			  AND deleted_at IS NULL
			RETURNING in_reply_to_post_id, repost_of_id, quote_of_id
		`, liveOwnedIDs, targetID)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("soft-delete owned posts: %w", err)
		}
		for rows.Next() {
			var replyTo, repostOf, quoteOf *int64
			if scanErr := rows.Scan(&replyTo, &repostOf, &quoteOf); scanErr != nil {
				rows.Close()
				return nil, nil, nil, nil, scanErr
			}
			if replyTo != nil && *replyTo > 0 {
				getDelta(*replyTo).replyDec++
			}
			if repostOf != nil && *repostOf > 0 {
				getDelta(*repostOf).repostDec++
			}
			if quoteOf != nil && *quoteOf > 0 {
				getDelta(*quoteOf).quoteDec++
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, nil, nil, err
		}
		rows.Close()
	}

	// Reconcile surviving live posts' denormalized counters (every surviving post in deltas
	// is already locked FOR UPDATE in id ASC order above).
	var affectedPostIDs []int64
	if len(deltas) > 0 {
		postIDs := make([]int64, 0, len(deltas))
		for pid := range deltas {
			postIDs = append(postIDs, pid)
		}
		slices.Sort(postIDs)

		likeDecs := make([]int, len(postIDs))
		bookmarkDecs := make([]int, len(postIDs))
		replyDecs := make([]int, len(postIDs))
		repostDecs := make([]int, len(postIDs))
		quoteDecs := make([]int, len(postIDs))
		for i, pid := range postIDs {
			d := deltas[pid]
			likeDecs[i] = d.likeDec
			bookmarkDecs[i] = d.bookmarkDec
			replyDecs[i] = d.replyDec
			repostDecs[i] = d.repostDec
			quoteDecs[i] = d.quoteDec
		}

		var err error
		affectedPostIDs, err = queryInt64ListTx(ctx, tx, `
			UPDATE posts p
			SET like_count     = GREATEST(p.like_count     - v.l_cnt,  0),
			    bookmark_count = GREATEST(p.bookmark_count - v.bm_cnt, 0),
			    reply_count    = GREATEST(p.reply_count    - v.r_cnt,  0),
			    repost_count   = GREATEST(p.repost_count   - v.rp_cnt, 0),
			    quote_count    = GREATEST(p.quote_count    - v.q_cnt,  0)
			FROM unnest($1::bigint[], $2::int[], $3::int[], $4::int[], $5::int[], $6::int[])
			AS v(pid, l_cnt, bm_cnt, r_cnt, rp_cnt, q_cnt)
			WHERE p.id = v.pid
			  AND p.author_id <> $7
			  AND p.deleted_at IS NULL
			RETURNING p.id
		`, postIDs, likeDecs, bookmarkDecs, replyDecs, repostDecs, quoteDecs, targetID)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("decrement surviving posts counters: %w", err)
		}
	}

	// Soft-delete other users' live bare reposts targeting targetID's posts BEFORE removing them,
	// tracking exact reposter post_count decrements for Tier 5 and Redis cache eviction.
	var cascadedReposts []cascadedRepost
	if len(liveRepostIDs) > 0 {
		slices.Sort(liveRepostIDs)
		rows, err := tx.Query(ctx, `
			UPDATE posts
			SET deleted_at = NOW()
			WHERE id = ANY($1::bigint[])
			  AND author_id <> $2
			  AND deleted_at IS NULL
			RETURNING id, author_id
		`, liveRepostIDs, targetID)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("soft-delete cascaded bare reposts: %w", err)
		}
		for rows.Next() {
			var cr cascadedRepost
			if scanErr := rows.Scan(&cr.PostID, &cr.ReposterID); scanErr != nil {
				rows.Close()
				return nil, nil, nil, nil, scanErr
			}
			cascadedReposts = append(cascadedReposts, cr)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, nil, nil, err
		}
		rows.Close()
	}

	// Explicitly NULL out ON DELETE SET NULL FK columns on surviving locked posts (both live and
	// soft-deleted, including 2nd-hop replies/quotes targeting cascaded bare reposts) BEFORE
	// Tier 6 hard-deletes allRepostIDs and users so neither DELETE ever triggers unlocked
	// ON DELETE SET NULL updates and every modified surviving post is evicted from Redis.
	if len(lockedAllPostIDs) > 0 {
		var (
			nulledPostIDs []int64
			err           error
		)
		if len(deletedPostIDs) > 0 {
			nulledPostIDs, err = queryInt64ListTx(ctx, tx, `
				UPDATE posts
				SET in_reply_to_post_id = CASE WHEN in_reply_to_post_id = ANY($3::bigint[]) THEN NULL ELSE in_reply_to_post_id END,
				    in_reply_to_user_id = CASE WHEN in_reply_to_user_id = $2 THEN NULL ELSE in_reply_to_user_id END,
				    quote_of_id         = CASE WHEN quote_of_id = ANY($3::bigint[]) THEN NULL ELSE quote_of_id END
				WHERE id = ANY($1::bigint[])
				  AND author_id <> $2
				  AND NOT (id = ANY($4::bigint[]))
				  AND (
					  in_reply_to_user_id = $2
					  OR in_reply_to_post_id = ANY($3::bigint[])
					  OR quote_of_id = ANY($3::bigint[])
				  )
				RETURNING id
			`, lockedAllPostIDs, targetID, deletedPostIDs, nonNilInt64Slice(allRepostIDs))
		} else {
			nulledPostIDs, err = queryInt64ListTx(ctx, tx, `
				UPDATE posts
				SET in_reply_to_user_id = NULL
				WHERE id = ANY($1::bigint[])
				  AND author_id <> $2
				  AND in_reply_to_user_id = $2
				RETURNING id
			`, lockedAllPostIDs, targetID)
		}
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("clear fk references on surviving posts: %w", err)
		}
		if len(nulledPostIDs) > 0 {
			affectedPostIDs = appendUniqueInt64(affectedPostIDs, nulledPostIDs...)
		}
	}

	if len(allRepostIDs) > 0 {
		slices.Sort(allRepostIDs)
	}

	return affectedPostIDs, cascadedReposts, ownedAllIDs, allRepostIDs, nil
}

// reconcilePollsTx implements Tier 3 (poll_options id ASC FOR UPDATE -> poll_votes):
// locks all poll_options referenced by targetID's votes OR owned by targetID's posts in ONE
// ascending id ASC pass, deletes targetID's votes and decrements surviving poll_options.vote_count,
// and clears all votes on targetID's own polls while holding poll_options FOR UPDATE.
func reconcilePollsTx(
	ctx context.Context,
	tx pgx.Tx,
	targetID int64,
	ownedPostIDs []int64,
) ([]int64, []int64, error) {
	const maxPollLockAttempts = 8
	var (
		lockedPollOptionIDs []int64
		lockedAll           bool
	)

	discoverPollOptions := func() ([]int64, error) {
		votedOpts, err := queryInt64ListTx(ctx, tx, `
			SELECT po.id
			FROM poll_options po
			JOIN poll_votes pv
			  ON po.poll_id = pv.poll_id
			 AND po.position = pv.option_position
			WHERE pv.user_id = $1
		`, targetID)
		if err != nil {
			return nil, err
		}
		var ownedOpts []int64
		if len(ownedPostIDs) > 0 {
			ownedOpts, err = queryInt64ListTx(ctx, tx, `
				SELECT id
				FROM poll_options
				WHERE poll_id = ANY($1::bigint[])
			`, ownedPostIDs)
			if err != nil {
				return nil, err
			}
		}
		optSet := make(map[int64]struct{}, len(votedOpts)+len(ownedOpts))
		for _, id := range votedOpts {
			if id > 0 {
				optSet[id] = struct{}{}
			}
		}
		for _, id := range ownedOpts {
			if id > 0 {
				optSet[id] = struct{}{}
			}
		}
		ids := make([]int64, 0, len(optSet))
		for id := range optSet {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		return ids, nil
	}

	for attempt := 0; attempt < maxPollLockAttempts; attempt++ {
		if _, err := tx.Exec(ctx, `SAVEPOINT before_poll_locks`); err != nil {
			return nil, nil, fmt.Errorf("create poll-lock savepoint: %w", err)
		}

		candIDs, err := discoverPollOptions()
		if err != nil {
			return nil, nil, fmt.Errorf("pre-scan poll options: %w", err)
		}

		var lockedIDs []int64
		lockedMap := make(map[int64]struct{}, len(candIDs))
		if len(candIDs) > 0 {
			lockedIDs, err = queryInt64ListTx(ctx, tx, `
				SELECT id
				FROM poll_options
				WHERE id = ANY($1::bigint[])
				ORDER BY id ASC
				FOR UPDATE
			`, candIDs)
			if err != nil {
				return nil, nil, fmt.Errorf("lock poll options in ascending order: %w", err)
			}
			for _, id := range lockedIDs {
				lockedMap[id] = struct{}{}
			}
		}

		curIDs, err := discoverPollOptions()
		if err != nil {
			return nil, nil, fmt.Errorf("re-check poll options under lock: %w", err)
		}
		missing := false
		for _, id := range curIDs {
			if _, ok := lockedMap[id]; !ok {
				missing = true
				break
			}
		}
		if missing {
			if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_poll_locks`); err != nil {
				return nil, nil, fmt.Errorf("rollback to poll-lock savepoint: %w", err)
			}
			continue
		}

		if _, err := tx.Exec(ctx, `RELEASE SAVEPOINT before_poll_locks`); err != nil {
			return nil, nil, fmt.Errorf("release poll-lock savepoint: %w", err)
		}
		lockedPollOptionIDs = lockedIDs
		lockedAll = true
		break
	}
	if !lockedAll {
		return nil, nil, fmt.Errorf("lock poll options: exceeded %d retries due to concurrent poll votes", maxPollLockAttempts)
	}

	var affectedPollPostIDs []int64
	if len(lockedPollOptionIDs) > 0 {
		var err error
		affectedPollPostIDs, err = queryInt64ListTx(ctx, tx, `
			WITH locked_opts AS (
				SELECT id, poll_id, position
				FROM poll_options
				WHERE id = ANY($2::bigint[])
			),
			del AS (
				DELETE FROM poll_votes pv
				USING locked_opts lo
				WHERE pv.user_id = $1
				  AND pv.poll_id = lo.poll_id
				  AND pv.option_position = lo.position
				RETURNING lo.id AS option_id, lo.poll_id
			)
			UPDATE poll_options po
			SET vote_count = GREATEST(po.vote_count - 1, 0)
			FROM del
			WHERE po.id = del.option_id
			  AND NOT (del.poll_id = ANY($3::bigint[]))
			RETURNING po.poll_id
		`, targetID, lockedPollOptionIDs, nonNilInt64Slice(ownedPostIDs))
		if err != nil {
			return nil, nil, err
		}
	}

	if len(ownedPostIDs) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM poll_votes WHERE poll_id = ANY($1::bigint[])`, ownedPostIDs); err != nil {
			return nil, nil, fmt.Errorf("clear poll_votes on owned polls: %w", err)
		}
	}

	return lockedPollOptionIDs, affectedPollPostIDs, nil
}

// reconcileListsTx implements Tier 4 for lists: locks ALL lists owned by targetID, containing
// targetID as a member, OR pinned by targetID in ONE ascending id ASC FOR UPDATE pass, deletes
// targetID's user_pinned_lists rows, reconciles surviving lists' member_count, and explicitly
// deletes targetID's own lists right here (cascading list_members and other users'
// user_pinned_lists while holding lists FOR UPDATE, before locking users in Tier 5).
func reconcileListsTx(ctx context.Context, tx pgx.Tx, targetID int64) error {
	const maxListLockAttempts = 8
	var (
		lockedOwnedListIDs     []int64
		lockedSurvivingListIDs []int64
		lockedAll              bool
	)

	discoverListIDs := func() ([]int64, error) {
		ids, err := queryInt64ListTx(ctx, tx, `
			SELECT id FROM lists WHERE owner_id = $1
			UNION
			SELECT list_id FROM list_members WHERE user_id = $1
			UNION
			SELECT list_id FROM user_pinned_lists WHERE user_id = $1
		`, targetID)
		if err != nil {
			return nil, err
		}
		slices.Sort(ids)
		return ids, nil
	}

	for attempt := 0; attempt < maxListLockAttempts; attempt++ {
		if _, err := tx.Exec(ctx, `SAVEPOINT before_list_locks`); err != nil {
			return fmt.Errorf("create list-lock savepoint: %w", err)
		}

		candIDs, err := discoverListIDs()
		if err != nil {
			return fmt.Errorf("pre-scan lists: %w", err)
		}

		var ownedIDs, survivingIDs []int64
		lockedMap := make(map[int64]struct{}, len(candIDs))
		if len(candIDs) > 0 {
			rows, err := tx.Query(ctx, `
				SELECT id, owner_id
				FROM lists
				WHERE id = ANY($1::bigint[])
				ORDER BY id ASC
				FOR UPDATE
			`, candIDs)
			if err != nil {
				return fmt.Errorf("lock lists in ascending order: %w", err)
			}
			for rows.Next() {
				var lid, ownerID int64
				if scanErr := rows.Scan(&lid, &ownerID); scanErr != nil {
					rows.Close()
					return scanErr
				}
				lockedMap[lid] = struct{}{}
				if ownerID == targetID {
					ownedIDs = append(ownedIDs, lid)
				} else {
					survivingIDs = append(survivingIDs, lid)
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		curIDs, err := discoverListIDs()
		if err != nil {
			return fmt.Errorf("re-check lists under lock: %w", err)
		}
		missing := false
		for _, id := range curIDs {
			if _, ok := lockedMap[id]; !ok {
				missing = true
				break
			}
		}
		if missing {
			if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_list_locks`); err != nil {
				return fmt.Errorf("rollback to list-lock savepoint: %w", err)
			}
			continue
		}

		if _, err := tx.Exec(ctx, `RELEASE SAVEPOINT before_list_locks`); err != nil {
			return fmt.Errorf("release list-lock savepoint: %w", err)
		}
		lockedOwnedListIDs = ownedIDs
		lockedSurvivingListIDs = survivingIDs
		lockedAll = true
		break
	}
	if !lockedAll {
		return fmt.Errorf("lock lists: exceeded %d retries due to concurrent list updates", maxListLockAttempts)
	}

	allLockedListIDs := make([]int64, 0, len(lockedOwnedListIDs)+len(lockedSurvivingListIDs))
	allLockedListIDs = append(allLockedListIDs, lockedOwnedListIDs...)
	allLockedListIDs = append(allLockedListIDs, lockedSurvivingListIDs...)
	if len(allLockedListIDs) > 0 {
		slices.Sort(allLockedListIDs)
		if _, err := tx.Exec(ctx, `
			DELETE FROM user_pinned_lists
			WHERE user_id = $1
			  AND list_id = ANY($2::bigint[])
		`, targetID, allLockedListIDs); err != nil {
			return fmt.Errorf("delete pinned lists: %w", err)
		}
	}

	if len(lockedSurvivingListIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			WITH del AS (
				DELETE FROM list_members
				WHERE user_id = $1
				  AND list_id = ANY($2::bigint[])
				RETURNING list_id
			)
			UPDATE lists l
			SET member_count = GREATEST(l.member_count - 1, 0)
			FROM del
			WHERE l.id = del.list_id
			  AND l.owner_id <> $1
		`, targetID, lockedSurvivingListIDs); err != nil {
			return fmt.Errorf("reconcile lists member_count: %w", err)
		}
	}

	if len(lockedOwnedListIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM lists
			WHERE owner_id = $1
			  AND id = ANY($2::bigint[])
		`, targetID, lockedOwnedListIDs); err != nil {
			return fmt.Errorf("delete owned lists: %w", err)
		}
	}

	return nil
}

// reconcileStarterPacksTx implements Tier 4 for starter packs: locks ALL starter_packs owned by
// targetID OR containing targetID as a member in ONE ascending id ASC FOR UPDATE pass, reconciles
// surviving starter packs' member_count, and explicitly deletes targetID's own starter packs right
// here (cascading starter_pack_members while holding starter_packs FOR UPDATE, before Tier 5).
func reconcileStarterPacksTx(ctx context.Context, tx pgx.Tx, targetID int64) error {
	const maxPackLockAttempts = 8
	var (
		lockedOwnedPackIDs     []int64
		lockedSurvivingPackIDs []int64
		lockedAll              bool
	)

	discoverPackIDs := func() ([]int64, error) {
		ids, err := queryInt64ListTx(ctx, tx, `
			SELECT id FROM starter_packs WHERE owner_id = $1
			UNION
			SELECT pack_id FROM starter_pack_members WHERE user_id = $1
		`, targetID)
		if err != nil {
			return nil, err
		}
		slices.Sort(ids)
		return ids, nil
	}

	for attempt := 0; attempt < maxPackLockAttempts; attempt++ {
		if _, err := tx.Exec(ctx, `SAVEPOINT before_pack_locks`); err != nil {
			return fmt.Errorf("create starter-pack-lock savepoint: %w", err)
		}

		candIDs, err := discoverPackIDs()
		if err != nil {
			return fmt.Errorf("pre-scan starter packs: %w", err)
		}

		var ownedIDs, survivingIDs []int64
		lockedMap := make(map[int64]struct{}, len(candIDs))
		if len(candIDs) > 0 {
			rows, err := tx.Query(ctx, `
				SELECT id, owner_id
				FROM starter_packs
				WHERE id = ANY($1::bigint[])
				ORDER BY id ASC
				FOR UPDATE
			`, candIDs)
			if err != nil {
				return fmt.Errorf("lock starter packs in ascending order: %w", err)
			}
			for rows.Next() {
				var pid, ownerID int64
				if scanErr := rows.Scan(&pid, &ownerID); scanErr != nil {
					rows.Close()
					return scanErr
				}
				lockedMap[pid] = struct{}{}
				if ownerID == targetID {
					ownedIDs = append(ownedIDs, pid)
				} else {
					survivingIDs = append(survivingIDs, pid)
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		curIDs, err := discoverPackIDs()
		if err != nil {
			return fmt.Errorf("re-check starter packs under lock: %w", err)
		}
		missing := false
		for _, id := range curIDs {
			if _, ok := lockedMap[id]; !ok {
				missing = true
				break
			}
		}
		if missing {
			if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_pack_locks`); err != nil {
				return fmt.Errorf("rollback to starter-pack-lock savepoint: %w", err)
			}
			continue
		}

		if _, err := tx.Exec(ctx, `RELEASE SAVEPOINT before_pack_locks`); err != nil {
			return fmt.Errorf("release starter-pack-lock savepoint: %w", err)
		}
		lockedOwnedPackIDs = ownedIDs
		lockedSurvivingPackIDs = survivingIDs
		lockedAll = true
		break
	}
	if !lockedAll {
		return fmt.Errorf("lock starter packs: exceeded %d retries due to concurrent starter pack updates", maxPackLockAttempts)
	}

	if len(lockedSurvivingPackIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			WITH del AS (
				DELETE FROM starter_pack_members
				WHERE user_id = $1
				  AND pack_id = ANY($2::bigint[])
				RETURNING pack_id
			)
			UPDATE starter_packs sp
			SET member_count = GREATEST(sp.member_count - 1, 0)
			FROM del
			WHERE sp.id = del.pack_id
			  AND sp.owner_id <> $1
		`, targetID, lockedSurvivingPackIDs); err != nil {
			return fmt.Errorf("reconcile starter_packs member_count: %w", err)
		}
	}

	if len(lockedOwnedPackIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM starter_packs
			WHERE owner_id = $1
			  AND id = ANY($2::bigint[])
		`, targetID, lockedOwnedPackIDs); err != nil {
			return fmt.Errorf("delete owned starter packs: %w", err)
		}
	}

	return nil
}

// hasUnreconciledUserRowsTx runs after users(targetID) is locked FOR UPDATE in Tier 5 and
// returns true if any unreconciled post, like, bookmark, post_mention, poll vote/option,
// list/member/pinned-list, or starter pack/member snuck into the Tier 1..4 -> Tier 5 micro-window.
func hasUnreconciledUserRowsTx(
	ctx context.Context,
	tx pgx.Tx,
	targetID int64,
	ownedPostIDs []int64,
	allRepostIDs []int64,
	lockedPollOptionIDs []int64,
) (bool, error) {
	owned := nonNilInt64Slice(ownedPostIDs)
	reposts := nonNilInt64Slice(allRepostIDs)
	deletedPosts := make([]int64, 0, len(owned)+len(reposts))
	deletedPosts = append(deletedPosts, owned...)
	deletedPosts = append(deletedPosts, reposts...)
	lockedOpts := nonNilInt64Slice(lockedPollOptionIDs)
	var dirty bool
	err := tx.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM likes WHERE user_id = $1 OR post_id = ANY($4::bigint[]))
			OR EXISTS (SELECT 1 FROM bookmarks WHERE user_id = $1 OR post_id = ANY($4::bigint[]))
			OR EXISTS (SELECT 1 FROM post_mentions WHERE mentioned_user_id = $1 OR post_id = ANY($4::bigint[]))
			OR EXISTS (SELECT 1 FROM posts WHERE author_id = $1 AND (deleted_at IS NULL OR NOT (id = ANY($2::bigint[]))))
			OR EXISTS (SELECT 1 FROM posts WHERE id = ANY($3::bigint[]) AND deleted_at IS NULL)
			OR EXISTS (
				SELECT 1 FROM posts
				WHERE author_id <> $1
				  AND NOT (id = ANY($3::bigint[]))
				  AND (
					  in_reply_to_user_id = $1
					  OR in_reply_to_post_id = ANY($4::bigint[])
					  OR quote_of_id = ANY($4::bigint[])
					  OR repost_of_id = ANY($4::bigint[])
				  )
			)
			OR EXISTS (SELECT 1 FROM poll_votes WHERE user_id = $1 OR poll_id = ANY($4::bigint[]))
			OR EXISTS (SELECT 1 FROM poll_options WHERE poll_id = ANY($4::bigint[]) AND NOT (id = ANY($5::bigint[])))
			OR EXISTS (SELECT 1 FROM list_members WHERE user_id = $1)
			OR EXISTS (SELECT 1 FROM user_pinned_lists WHERE user_id = $1)
			OR EXISTS (SELECT 1 FROM lists WHERE owner_id = $1)
			OR EXISTS (SELECT 1 FROM starter_pack_members WHERE user_id = $1)
			OR EXISTS (SELECT 1 FROM starter_packs WHERE owner_id = $1)
	`, targetID, owned, reposts, deletedPosts, lockedOpts).Scan(&dirty)
	return dirty, err
}

func nonNilInt64Slice(in []int64) []int64 {
	if in == nil {
		return []int64{}
	}
	return in
}

func appendUniqueInt64(dst []int64, vals ...int64) []int64 {
	seen := make(map[int64]struct{}, len(dst)+len(vals))
	for _, v := range dst {
		seen[v] = struct{}{}
	}
	for _, v := range vals {
		if v <= 0 {
			continue
		}
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			dst = append(dst, v)
		}
	}
	return dst
}

func queryInt64ListTx(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]int64, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func deleteUserSessionsTx(ctx context.Context, tx pgx.Tx, userID int64) ([][]byte, error) {
	rows, err := tx.Query(ctx, `
		WITH locked AS MATERIALIZED (
			SELECT token_hash
			FROM sessions
			WHERE user_id = $1
			ORDER BY token_hash ASC
			FOR UPDATE
		)
		DELETE FROM sessions s
		USING locked l
		WHERE s.token_hash = l.token_hash
		RETURNING s.token_hash
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hashes [][]byte
	for rows.Next() {
		var h []byte
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		hashes = append(hashes, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return hashes, nil
}

func (s *Service) loadOrCreateSettings(ctx context.Context) (model.InstanceSettings, error) {
	if _, err := s.db.Exec(ctx, `
		INSERT INTO instance_settings (id, max_post_chars, trust_proxy)
		VALUES (1, $1, $2)
		ON CONFLICT (id) DO NOTHING
	`, s.defaultMaxChars, s.defaultTrustProxy); err != nil {
		return model.InstanceSettings{}, fmt.Errorf("ensure default instance_settings row: %w", err)
	}

	var st model.InstanceSettings
	var rawConfigJSON []byte
	err := s.db.QueryRow(ctx, `
		SELECT setup_completed, instance_name, public_url, public_domain,
		       max_post_chars, registration_mode, trust_proxy, auto_tls,
		       config_json, setup_completed_at, updated_at
		FROM instance_settings
		WHERE id = 1
	`).Scan(
		&st.SetupCompleted, &st.InstanceName, &st.PublicURL, &st.PublicDomain,
		&st.MaxPostChars, &st.RegistrationMode, &st.TrustProxy, &st.AutoTLS,
		&rawConfigJSON, &st.SetupCompletedAt, &st.UpdatedAt,
	)
	if err != nil {
		return model.InstanceSettings{}, fmt.Errorf("load instance_settings: %w", err)
	}
	st.Policies = parsePoliciesJSON(rawConfigJSON)

	// Before setup completes, respect explicit non-default startup flags/env if DB still has schema defaults.
	if !st.SetupCompleted {
		changed := false
		if s.defaultMaxChars != defaultPostChars && st.MaxPostChars == defaultPostChars {
			st.MaxPostChars = s.defaultMaxChars
			changed = true
		}
		if s.defaultTrustProxy && !st.TrustProxy {
			st.TrustProxy = true
			changed = true
		}
		if changed {
			updated, err := s.updateSettingsRow(ctx, st, false)
			if err != nil {
				return model.InstanceSettings{}, err
			}
			st = updated
		}
	}

	return st, nil
}

func (s *Service) updateSettingsRow(ctx context.Context, st model.InstanceSettings, markComplete bool) (model.InstanceSettings, error) {
	configBytes, err := json.Marshal(normalizePoliciesSlices(st.Policies))
	if err != nil {
		return model.InstanceSettings{}, fmt.Errorf("marshal instance policies: %w", err)
	}

	var out model.InstanceSettings
	var rawConfigJSON []byte
	var query string
	if markComplete {
		query = `
			UPDATE instance_settings
			SET instance_name = $1,
			    public_url = $2,
			    public_domain = $3,
			    max_post_chars = $4,
			    registration_mode = $5,
			    trust_proxy = $6,
			    auto_tls = $7,
			    config_json = $8,
			    setup_completed = TRUE,
			    setup_completed_at = NOW(),
			    updated_at = NOW()
			WHERE id = 1 AND setup_completed = FALSE
			RETURNING setup_completed, instance_name, public_url, public_domain,
			          max_post_chars, registration_mode, trust_proxy, auto_tls,
			          config_json, setup_completed_at, updated_at
		`
	} else {
		query = `
			UPDATE instance_settings
			SET instance_name = $1,
			    public_url = $2,
			    public_domain = $3,
			    max_post_chars = $4,
			    registration_mode = $5,
			    trust_proxy = $6,
			    auto_tls = $7,
			    config_json = $8,
			    updated_at = NOW()
			WHERE id = 1
			RETURNING setup_completed, instance_name, public_url, public_domain,
			          max_post_chars, registration_mode, trust_proxy, auto_tls,
			          config_json, setup_completed_at, updated_at
		`
	}

	err = s.db.QueryRow(ctx, query,
		st.InstanceName, st.PublicURL, st.PublicDomain,
		st.MaxPostChars, st.RegistrationMode, st.TrustProxy, st.AutoTLS,
		configBytes,
	).Scan(
		&out.SetupCompleted, &out.InstanceName, &out.PublicURL, &out.PublicDomain,
		&out.MaxPostChars, &out.RegistrationMode, &out.TrustProxy, &out.AutoTLS,
		&rawConfigJSON, &out.SetupCompletedAt, &out.UpdatedAt,
	)
	if err != nil {
		if markComplete && errors.Is(err, pgx.ErrNoRows) {
			return model.InstanceSettings{}, model.ErrSetupCompleted()
		}
		return model.InstanceSettings{}, fmt.Errorf("update instance_settings: %w", err)
	}
	out.Policies = parsePoliciesJSON(rawConfigJSON)
	return out, nil
}

func (s *Service) markSetupCompletedLocked(ctx context.Context) (model.InstanceSettings, error) {
	var out model.InstanceSettings
	var rawConfigJSON []byte
	err := s.db.QueryRow(ctx, `
		UPDATE instance_settings
		SET setup_completed = TRUE,
		    setup_completed_at = COALESCE(setup_completed_at, NOW()),
		    updated_at = NOW()
		WHERE id = 1
		RETURNING setup_completed, instance_name, public_url, public_domain,
		          max_post_chars, registration_mode, trust_proxy, auto_tls,
		          config_json, setup_completed_at, updated_at
	`).Scan(
		&out.SetupCompleted, &out.InstanceName, &out.PublicURL, &out.PublicDomain,
		&out.MaxPostChars, &out.RegistrationMode, &out.TrustProxy, &out.AutoTLS,
		&rawConfigJSON, &out.SetupCompletedAt, &out.UpdatedAt,
	)
	if err != nil {
		return model.InstanceSettings{}, fmt.Errorf("mark setup completed: %w", err)
	}
	out.Policies = parsePoliciesJSON(rawConfigJSON)
	return out, nil
}

func (s *Service) initSetupToken(envToken string) (string, error) {
	tokenPath := s.SetupTokenPath()

	if envToken != "" {
		if tokenPath != "" {
			if err := writeTokenFile(tokenPath, envToken); err != nil {
				return "", err
			}
		}
		return envToken, nil
	}

	if tokenPath != "" {
		if raw, err := os.ReadFile(tokenPath); err == nil {
			if existing := strings.TrimSpace(string(raw)); existing != "" {
				return existing, nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("read setup token file: %w", err)
		}
	}

	tok, err := generateSetupToken()
	if err != nil {
		return "", err
	}

	if tokenPath != "" {
		if err := writeTokenFile(tokenPath, tok); err != nil {
			return "", err
		}
	}

	return tok, nil
}

func (s *Service) removeSetupTokenFile() {
	tokenPath := s.SetupTokenPath()
	if tokenPath == "" {
		return
	}
	_ = os.Remove(tokenPath)
}

func (s *Service) invalidateUserCache(ctx context.Context, userID int64) {
	s.mu.RLock()
	rdb := s.rdb
	s.mu.RUnlock()
	if rdb == nil || userID <= 0 {
		return
	}
	_ = rdb.Del(ctx, "user:"+strconv.FormatInt(userID, 10)).Err()
}

func (s *Service) invalidateUserAndHandleCache(ctx context.Context, userID int64, handleLower string) {
	s.mu.RLock()
	rdb := s.rdb
	s.mu.RUnlock()
	if rdb == nil {
		return
	}
	keys := make([]string, 0, 2)
	if userID > 0 {
		keys = append(keys, "user:"+strconv.FormatInt(userID, 10))
	}
	if handleLower != "" {
		keys = append(keys, "user:handle:"+handleLower)
	}
	if len(keys) > 0 {
		_ = rdb.Del(ctx, keys...).Err()
	}
}

func (s *Service) invalidateSessionCaches(ctx context.Context, hashes [][]byte) {
	if len(hashes) == 0 {
		return
	}
	s.mu.RLock()
	rdb := s.rdb
	s.mu.RUnlock()
	if rdb == nil {
		return
	}
	keys := make([]string, 0, len(hashes))
	for _, h := range hashes {
		if len(h) > 0 {
			keys = append(keys, "sess:"+hex.EncodeToString(h))
		}
	}
	if len(keys) > 0 {
		_ = rdb.Del(ctx, keys...).Err()
	}
}

func (s *Service) invalidateSuspendedUserTimelineCaches(ctx context.Context, targetID int64) {
	s.mu.RLock()
	rdb := s.rdb
	s.mu.RUnlock()
	if rdb == nil || targetID <= 0 {
		return
	}

	if rows, err := s.db.Query(ctx, `SELECT id FROM posts WHERE author_id = $1`, targetID); err == nil {
		var members []any
		for rows.Next() {
			var pid int64
			if scanErr := rows.Scan(&pid); scanErr == nil && pid > 0 {
				members = append(members, strconv.FormatInt(pid, 10))
			}
		}
		rows.Close()

		const chunkSize = 500
		for start := 0; start < len(members); start += chunkSize {
			end := start + chunkSize
			if end > len(members) {
				end = len(members)
			}
			_ = rdb.ZRem(ctx, "timeline:global", members[start:end]...).Err()
		}
	}

	uid := strconv.FormatInt(targetID, 10)
	_ = rdb.Del(ctx,
		"timeline:global:warm",
		"timeline:user:"+uid,
		"timeline:user:warm:"+uid,
		"explore:active_tags",
	).Err()
}

func (s *Service) invalidateRestoredUserTimelineCaches(ctx context.Context, targetID int64) {
	s.mu.RLock()
	rdb := s.rdb
	s.mu.RUnlock()
	if rdb == nil || targetID <= 0 {
		return
	}

	uid := strconv.FormatInt(targetID, 10)
	_ = rdb.Del(ctx,
		"timeline:global:warm",
		"timeline:user:warm:"+uid,
		"explore:active_tags",
	).Err()
}

func (s *Service) invalidateDeletedUserCaches(ctx context.Context, st deletedUserCacheState) {
	s.mu.RLock()
	rdb := s.rdb
	s.mu.RUnlock()
	if rdb == nil {
		return
	}

	keySet := make(map[string]struct{}, 16+len(st.postIDs)+len(st.affectedPostIDs)+len(st.followerIDs)*4+len(st.followingIDs)*2+len(st.blockMutePeerIDs)+len(st.cascadedReposts)*2)
	addKey := func(k string) {
		keySet[k] = struct{}{}
	}

	if st.targetID > 0 {
		uid := strconv.FormatInt(st.targetID, 10)
		addKey("user:" + uid)
		addKey("timeline:user:" + uid)
		addKey("timeline:user:warm:" + uid)
		addKey("timeline:home:" + uid)
		addKey("timeline:home:warm:" + uid)
		addKey("flock:following:" + uid)
		addKey("flock:followers:" + uid)
		addKey("flock:excluded:" + uid)
	}

	for _, fid := range st.followerIDs {
		if fid <= 0 {
			continue
		}
		fStr := strconv.FormatInt(fid, 10)
		addKey("user:" + fStr)
		addKey("flock:following:" + fStr)
		addKey("timeline:home:" + fStr)
		addKey("timeline:home:warm:" + fStr)
	}

	for _, gid := range st.followingIDs {
		if gid <= 0 {
			continue
		}
		gStr := strconv.FormatInt(gid, 10)
		addKey("user:" + gStr)
		addKey("flock:followers:" + gStr)
	}

	for _, pid := range st.blockMutePeerIDs {
		if pid <= 0 {
			continue
		}
		addKey("flock:excluded:" + strconv.FormatInt(pid, 10))
	}

	globalZRemMembers := make([]any, 0, len(st.postIDs)+len(st.cascadedReposts))
	for _, pid := range st.postIDs {
		if pid <= 0 {
			continue
		}
		pidStr := strconv.FormatInt(pid, 10)
		addKey("post:" + pidStr)
		globalZRemMembers = append(globalZRemMembers, pidStr)
	}

	for _, pid := range st.affectedPostIDs {
		if pid <= 0 {
			continue
		}
		addKey("post:" + strconv.FormatInt(pid, 10))
	}

	reposterPostMembers := make(map[int64][]any)
	for _, cr := range st.cascadedReposts {
		if cr.ReposterID > 0 {
			addKey("user:" + strconv.FormatInt(cr.ReposterID, 10))
		}
		if cr.PostID <= 0 {
			continue
		}
		pidStr := strconv.FormatInt(cr.PostID, 10)
		addKey("post:" + pidStr)
		globalZRemMembers = append(globalZRemMembers, pidStr)
		if cr.ReposterID > 0 {
			reposterPostMembers[cr.ReposterID] = append(reposterPostMembers[cr.ReposterID], pidStr)
		}
	}

	const chunkSize = 500

	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	for start := 0; start < len(keys); start += chunkSize {
		end := start + chunkSize
		if end > len(keys) {
			end = len(keys)
		}
		_ = rdb.Del(ctx, keys[start:end]...).Err()
	}

	for start := 0; start < len(globalZRemMembers); start += chunkSize {
		end := start + chunkSize
		if end > len(globalZRemMembers) {
			end = len(globalZRemMembers)
		}
		_ = rdb.ZRem(ctx, "timeline:global", globalZRemMembers[start:end]...).Err()
	}

	for reposterID, members := range reposterPostMembers {
		rStr := strconv.FormatInt(reposterID, 10)
		userKey := "timeline:user:" + rStr
		homeKey := "timeline:home:" + rStr
		for start := 0; start < len(members); start += chunkSize {
			end := start + chunkSize
			if end > len(members) {
				end = len(members)
			}
			pipe := rdb.Pipeline()
			pipe.ZRem(ctx, userKey, members[start:end]...)
			pipe.ZRem(ctx, homeKey, members[start:end]...)
			_, _ = pipe.Exec(ctx)
		}
	}
}

func (s *Service) measureMediaStorage(ctx context.Context) (int64, int64, error) {
	if s.mediaDir != "" {
		var files int64
		var totalBytes int64
		err := filepath.WalkDir(s.mediaDir, func(_ string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if errors.Is(walkErr, os.ErrNotExist) {
					return nil
				}
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
			if info.Mode().IsRegular() {
				files++
				totalBytes += info.Size()
			}
			return nil
		})
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, 0, fmt.Errorf("walk media dir: %w", err)
		}
		return files, totalBytes, nil
	}

	var files, totalBytes int64
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM media`).Scan(&files, &totalBytes); err != nil {
		return 0, 0, fmt.Errorf("measure media table: %w", err)
	}
	return files, totalBytes, nil
}

func applySettingsPatch(cur model.InstanceSettings, patch model.AdminSettingsPatch) (model.InstanceSettings, error) {
	next := cur

	if patch.InstanceName != nil {
		name := norm.NFC.String(strings.TrimSpace(*patch.InstanceName))
		n := utf8.RuneCountInString(name)
		if n < 1 || n > maxInstanceName {
			return model.InstanceSettings{}, model.ErrValidation(fmt.Sprintf("Instance name must be 1-%d characters", maxInstanceName))
		}
		next.InstanceName = name
	}

	if patch.MaxPostChars != nil {
		v := *patch.MaxPostChars
		if v < minPostChars || v > maxPostChars {
			return model.InstanceSettings{}, model.ErrValidation(fmt.Sprintf("max_post_chars must be between %d and %d", minPostChars, maxPostChars))
		}
		next.MaxPostChars = v
	}

	if patch.RegistrationMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*patch.RegistrationMode))
		switch mode {
		case model.RegistrationOpen, model.RegistrationInviteOnly, model.RegistrationClosed:
			next.RegistrationMode = mode
		default:
			return model.InstanceSettings{}, model.ErrValidation("registration_mode must be 'open', 'invite_only', or 'closed'")
		}
	}

	if patch.PublicURL != nil {
		cleanedURL, err := validatePublicURL(*patch.PublicURL)
		if err != nil {
			return model.InstanceSettings{}, err
		}
		next.PublicURL = cleanedURL
	}

	if patch.PublicDomain != nil {
		cleanedDomain, err := validatePublicDomain(*patch.PublicDomain)
		if err != nil {
			return model.InstanceSettings{}, err
		}
		next.PublicDomain = cleanedDomain
	}

	if patch.TrustProxy != nil {
		next.TrustProxy = *patch.TrustProxy
	}

	if patch.AutoTLS != nil {
		next.AutoTLS = *patch.AutoTLS
	}

	if patch.Policies != nil {
		updatedPolicies, err := applyPoliciesPatch(next.Policies, patch.Policies)
		if err != nil {
			return model.InstanceSettings{}, err
		}
		next.Policies = updatedPolicies
	}

	if next.AutoTLS {
		if next.PublicDomain == "" {
			return model.InstanceSettings{}, model.ErrValidation("Public domain is required when Auto TLS is enabled")
		}
		if next.PublicDomain == "localhost" {
			return model.InstanceSettings{}, model.ErrValidation("Auto TLS requires a public domain name, not localhost")
		}
	}

	return next, nil
}

func validatePublicURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", nil
	}
	if len(u) > maxPublicURLLen || strings.ContainsAny(u, " \t\r\n") {
		return "", model.ErrValidation("Invalid public URL")
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return "", model.ErrValidation("Invalid public URL")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", model.ErrValidation("Public URL must start with http:// or https://")
	}
	if parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", model.ErrValidation("Public URL must be a clean origin or base path without credentials, query, or fragment")
	}
	parsed.Scheme = scheme
	parsed.Host = strings.ToLower(parsed.Host)
	cleaned := strings.TrimRight(parsed.String(), "/")
	return cleaned, nil
}

func validatePublicDomain(raw string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(raw))
	d = strings.TrimSuffix(d, ".")
	if d == "" {
		return "", nil
	}
	if len(d) > maxPublicDomain {
		return "", model.ErrValidation("Public domain is too long")
	}
	if strings.Contains(d, "://") || strings.ContainsAny(d, "/?#@ \t\r\n:") {
		return "", model.ErrValidation("Public domain must be a bare hostname (e.g. wire.example.com)")
	}
	labels := strings.Split(d, ".")
	for _, label := range labels {
		if !reDomainLabel.MatchString(label) {
			return "", model.ErrValidation("Public domain contains invalid hostname characters")
		}
	}
	return d, nil
}

func generateSetupToken() (string, error) {
	buf := make([]byte, setupTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate setup token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func writeTokenFile(path, token string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create data dir for setup token: %w", err)
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(token+"\n"), 0o600); err != nil {
		return fmt.Errorf("write setup token file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod setup token file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename setup token file: %w", err)
	}
	return nil
}

func generateInviteCode() (string, error) {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	var b strings.Builder
	b.Grow(17)
	b.WriteString("TW-")
	for i, v := range raw {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(inviteAlphabet[int(v)%len(inviteAlphabet)])
	}
	return b.String(), nil
}

func normalizeInviteCode(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}
