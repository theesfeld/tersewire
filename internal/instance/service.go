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

	var currentRole string
	err = tx.QueryRow(ctx, `SELECT role FROM users WHERE id = $1 FOR UPDATE`, targetID).Scan(&currentRole)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("User not found")
		}
		return fmt.Errorf("lookup user for role change: %w", err)
	}

	if currentRole == model.RoleSuperadmin && role != model.RoleSuperadmin {
		var superadminCount int64
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE role = 'superadmin'`).Scan(&superadminCount); err != nil {
			return fmt.Errorf("count superadmins: %w", err)
		}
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

// DeleteUserAccount permanently deletes targetID (protecting oneself and all superadmin accounts),
// reconciles surviving users' and posts' denormalized counters atomically, and purges all affected
// user, post, graph, timeline, and session cache entries from Redis.
func (s *Service) DeleteUserAccount(ctx context.Context, actorID, targetID int64) error {
	if targetID <= 0 {
		return model.ErrNotFound("User not found")
	}
	if actorID == targetID {
		return model.ErrValidation("You cannot delete your own account from the admin console")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete user tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var targetRole, handleLower string
	err = tx.QueryRow(ctx, `SELECT role, handle_lower FROM users WHERE id = $1 FOR UPDATE`, targetID).Scan(&targetRole, &handleLower)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("User not found")
		}
		return fmt.Errorf("lookup user for delete: %w", err)
	}
	if targetRole == model.RoleSuperadmin {
		return model.ErrForbidden("Cannot delete a superadmin account")
	}

	postIDs, err := listUserPostIDsTx(ctx, tx, targetID)
	if err != nil {
		return fmt.Errorf("list user posts before delete: %w", err)
	}

	// 1. Collect active followers (users following targetID) and decrement their following_count.
	followerIDs, err := queryInt64ListTx(ctx, tx, `
		SELECT source_id
		FROM flock_edges
		WHERE destination_id = $1 AND edge_type = 'FOLLOW' AND state = 1
	`, targetID)
	if err != nil {
		return fmt.Errorf("list followers before delete: %w", err)
	}
	if len(followerIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE users
			SET following_count = GREATEST(following_count - 1, 0)
			WHERE id = ANY($1::bigint[])
		`, followerIDs); err != nil {
			return fmt.Errorf("decrement followers following_count: %w", err)
		}
	}

	// 2. Collect active following (users targetID follows) and decrement their follower_count.
	followingIDs, err := queryInt64ListTx(ctx, tx, `
		SELECT destination_id
		FROM flock_edges
		WHERE source_id = $1 AND edge_type = 'FOLLOW' AND state = 1
	`, targetID)
	if err != nil {
		return fmt.Errorf("list following before delete: %w", err)
	}
	if len(followingIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE users
			SET follower_count = GREATEST(follower_count - 1, 0)
			WHERE id = ANY($1::bigint[])
		`, followingIDs); err != nil {
			return fmt.Errorf("decrement following follower_count: %w", err)
		}
	}

	// 3. Collect all peers sharing an active BLOCK or MUTE edge with targetID so their flock:excluded cache is evicted.
	blockMutePeerIDs, err := queryInt64ListTx(ctx, tx, `
		SELECT DISTINCT CASE WHEN source_id = $1 THEN destination_id ELSE source_id END
		FROM flock_edges
		WHERE (source_id = $1 OR destination_id = $1)
		  AND edge_type IN ('BLOCK', 'MUTE')
		  AND state = 1
	`, targetID)
	if err != nil {
		return fmt.Errorf("list block/mute peers before delete: %w", err)
	}

	// 4. Reconcile surviving posts' engagement & thread counters affected by targetID's likes, bookmarks, and live posts.
	var affectedPostIDs []int64

	likedPostIDs, err := queryInt64ListTx(ctx, tx, `
		UPDATE posts p
		SET like_count = GREATEST(p.like_count - 1, 0)
		FROM likes l
		WHERE l.user_id = $1
		  AND p.id = l.post_id
		  AND p.author_id <> $1
		RETURNING p.id
	`, targetID)
	if err != nil {
		return fmt.Errorf("reconcile like_count before delete: %w", err)
	}
	affectedPostIDs = append(affectedPostIDs, likedPostIDs...)

	bookmarkedPostIDs, err := queryInt64ListTx(ctx, tx, `
		UPDATE posts p
		SET bookmark_count = GREATEST(p.bookmark_count - 1, 0)
		FROM bookmarks b
		WHERE b.user_id = $1
		  AND p.id = b.post_id
		  AND p.author_id <> $1
		RETURNING p.id
	`, targetID)
	if err != nil {
		return fmt.Errorf("reconcile bookmark_count before delete: %w", err)
	}
	affectedPostIDs = append(affectedPostIDs, bookmarkedPostIDs...)

	repliedPostIDs, err := queryInt64ListTx(ctx, tx, `
		UPDATE posts p
		SET reply_count = GREATEST(p.reply_count - agg.cnt, 0)
		FROM (
			SELECT in_reply_to_post_id AS target_post_id, COUNT(*)::int AS cnt
			FROM posts
			WHERE author_id = $1
			  AND deleted_at IS NULL
			  AND in_reply_to_post_id IS NOT NULL
			GROUP BY in_reply_to_post_id
		) agg
		WHERE p.id = agg.target_post_id
		  AND p.author_id <> $1
		RETURNING p.id
	`, targetID)
	if err != nil {
		return fmt.Errorf("reconcile reply_count before delete: %w", err)
	}
	affectedPostIDs = append(affectedPostIDs, repliedPostIDs...)

	repostedPostIDs, err := queryInt64ListTx(ctx, tx, `
		UPDATE posts p
		SET repost_count = GREATEST(p.repost_count - agg.cnt, 0)
		FROM (
			SELECT repost_of_id AS target_post_id, COUNT(*)::int AS cnt
			FROM posts
			WHERE author_id = $1
			  AND deleted_at IS NULL
			  AND repost_of_id IS NOT NULL
			GROUP BY repost_of_id
		) agg
		WHERE p.id = agg.target_post_id
		  AND p.author_id <> $1
		RETURNING p.id
	`, targetID)
	if err != nil {
		return fmt.Errorf("reconcile repost_count before delete: %w", err)
	}
	affectedPostIDs = append(affectedPostIDs, repostedPostIDs...)

	quotedPostIDs, err := queryInt64ListTx(ctx, tx, `
		UPDATE posts p
		SET quote_count = GREATEST(p.quote_count - agg.cnt, 0)
		FROM (
			SELECT quote_of_id AS target_post_id, COUNT(*)::int AS cnt
			FROM posts
			WHERE author_id = $1
			  AND deleted_at IS NULL
			  AND quote_of_id IS NOT NULL
			GROUP BY quote_of_id
		) agg
		WHERE p.id = agg.target_post_id
		  AND p.author_id <> $1
		RETURNING p.id
	`, targetID)
	if err != nil {
		return fmt.Errorf("reconcile quote_count before delete: %w", err)
	}
	affectedPostIDs = append(affectedPostIDs, quotedPostIDs...)

	// 5. Collect other users' live bare reposts targeting targetID's posts (which ON DELETE CASCADE removes)
	//    and decrement those surviving reposters' users.post_count.
	cascadedReposts, err := listCascadedRepostsTx(ctx, tx, targetID)
	if err != nil {
		return fmt.Errorf("list cascaded bare reposts before delete: %w", err)
	}
	if len(cascadedReposts) > 0 {
		reposterCounts := make(map[int64]int, len(cascadedReposts))
		for _, cr := range cascadedReposts {
			reposterCounts[cr.ReposterID]++
		}
		reposterIDs := make([]int64, 0, len(reposterCounts))
		counts := make([]int, 0, len(reposterCounts))
		for uid, cnt := range reposterCounts {
			reposterIDs = append(reposterIDs, uid)
			counts = append(counts, cnt)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users u
			SET post_count = GREATEST(u.post_count - v.cnt, 0)
			FROM unnest($1::bigint[], $2::int[]) AS v(uid, cnt)
			WHERE u.id = v.uid
		`, reposterIDs, counts); err != nil {
			return fmt.Errorf("decrement reposters post_count before delete: %w", err)
		}
	}

	// 6. Reconcile v2 ON DELETE CASCADE counters for polls, surviving lists, and surviving starter packs.
	if _, err := tx.Exec(ctx, `
		UPDATE poll_options po
		SET vote_count = GREATEST(po.vote_count - 1, 0)
		FROM poll_votes pv
		WHERE pv.user_id = $1
		  AND po.poll_id = pv.poll_id
		  AND po.position = pv.option_position
	`, targetID); err != nil {
		return fmt.Errorf("reconcile poll_options vote_count before delete: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE lists l
		SET member_count = GREATEST(l.member_count - 1, 0)
		FROM list_members lm
		WHERE lm.user_id = $1
		  AND l.id = lm.list_id
		  AND l.owner_id <> $1
	`, targetID); err != nil {
		return fmt.Errorf("reconcile lists member_count before delete: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE starter_packs sp
		SET member_count = GREATEST(sp.member_count - 1, 0)
		FROM starter_pack_members spm
		WHERE spm.user_id = $1
		  AND sp.id = spm.pack_id
		  AND sp.owner_id <> $1
	`, targetID); err != nil {
		return fmt.Errorf("reconcile starter_packs member_count before delete: %w", err)
	}

	sessionHashes, err := deleteUserSessionsTx(ctx, tx, targetID)
	if err != nil {
		return fmt.Errorf("revoke sessions before delete: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, targetID); err != nil {
		return fmt.Errorf("delete user account: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete user tx: %w", err)
	}

	s.invalidateUserAndHandleCache(ctx, targetID, handleLower)
	s.invalidateSessionCaches(ctx, sessionHashes)
	s.invalidateDeletedUserCaches(ctx, deletedUserCacheState{
		targetID:         targetID,
		postIDs:          postIDs,
		followerIDs:      followerIDs,
		followingIDs:     followingIDs,
		blockMutePeerIDs: blockMutePeerIDs,
		affectedPostIDs:  affectedPostIDs,
		cascadedReposts:  cascadedReposts,
	})
	return nil
}

// PruneExpiredSessions removes all expired rows from the sessions table and returns the deleted count.
func (s *Service) PruneExpiredSessions(ctx context.Context) (int64, error) {
	tag, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= NOW()`)
	if err != nil {
		return 0, fmt.Errorf("prune expired sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

func listUserPostIDsTx(ctx context.Context, tx pgx.Tx, userID int64) ([]int64, error) {
	return queryInt64ListTx(ctx, tx, `SELECT id FROM posts WHERE author_id = $1`, userID)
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

func listCascadedRepostsTx(ctx context.Context, tx pgx.Tx, userID int64) ([]cascadedRepost, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, author_id
		FROM posts
		WHERE repost_of_id IN (SELECT id FROM posts WHERE author_id = $1)
		  AND author_id <> $1
		  AND deleted_at IS NULL
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []cascadedRepost
	for rows.Next() {
		var cr cascadedRepost
		if err := rows.Scan(&cr.PostID, &cr.ReposterID); err != nil {
			return nil, err
		}
		out = append(out, cr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func deleteUserSessionsTx(ctx context.Context, tx pgx.Tx, userID int64) ([][]byte, error) {
	rows, err := tx.Query(ctx, `DELETE FROM sessions WHERE user_id = $1 RETURNING token_hash`, userID)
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
