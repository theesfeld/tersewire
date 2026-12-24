package gizmoduck

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/totp"
)

const (
	totpChallengeBytes       = 32
	totpChallengeTTL         = 5 * time.Minute
	totpChallengeMaxAttempts = 5
	defaultTOTPIssuer        = "Tersewire"
)

type totpChallengeEntry struct {
	userID    int64
	expiresAt time.Time
	attempts  int
}

func totpChallengeKey(token string) string {
	return "2fa:challenge:" + token
}

func totpChallengeAttemptsKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "2fa:attempts:" + hex.EncodeToString(sum[:])
}

func generateChallengeToken() (string, error) {
	buf := make([]byte, totpChallengeBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate 2fa challenge token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// BeginTOTPSetup generates a fresh RFC 6238 TOTP secret, persists it as pending
// (totp_enabled = FALSE), and returns the secret, otpauth:// URI, and offline QR PNG data URI.
func (s *Service) BeginTOTPSetup(ctx context.Context, userID int64, issuer string) (*model.TOTPSetupResponse, error) {
	if userID <= 0 {
		return nil, model.ErrNotFound("User not found")
	}

	secret, err := totp.GenerateSecret()
	if err != nil {
		return nil, fmt.Errorf("generate totp secret: %w", err)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin totp setup tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var handle string
	var totpEnabled bool
	err = tx.QueryRow(ctx, `
		SELECT handle, totp_enabled
		FROM users
		WHERE id = $1
		FOR UPDATE
	`, userID).Scan(&handle, &totpEnabled)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("lookup user for totp setup: %w", err)
	}
	if totpEnabled {
		return nil, model.ErrConflict("Two-factor authentication is already enabled")
	}

	tag, err := tx.Exec(ctx, `
		UPDATE users
		SET totp_secret = $1, totp_enabled = FALSE, totp_last_used_step = 0
		WHERE id = $2 AND totp_enabled = FALSE
	`, secret, userID)
	if err != nil {
		return nil, fmt.Errorf("store pending totp secret: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, model.ErrConflict("Two-factor authentication is already enabled")
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit totp setup tx: %w", err)
	}

	cleanIssuer := strings.TrimSpace(issuer)
	if cleanIssuer == "" {
		cleanIssuer = defaultTOTPIssuer
	}

	uri := totp.ProvisioningURI(cleanIssuer, handle, secret)
	qrDataURI, err := totp.QRCodeDataURI(uri, totp.DefaultQRSize)
	if err != nil {
		return nil, fmt.Errorf("generate offline totp qr: %w", err)
	}

	return &model.TOTPSetupResponse{
		Secret:          secret,
		ProvisioningURI: uri,
		QRDataURI:       qrDataURI,
	}, nil
}

// ConfirmTOTPSetup verifies a 6-digit TOTP code against the user's pending secret,
// activates 2FA, stores 8 SHA-256 hashed recovery codes, invalidates the user cache,
// and returns the plaintext recovery codes exactly once.
func (s *Service) ConfirmTOTPSetup(ctx context.Context, userID int64, code string) ([]string, error) {
	if userID <= 0 {
		return nil, model.ErrNotFound("User not found")
	}
	if strings.TrimSpace(code) == "" {
		return nil, model.ErrInvalidTOTP("Invalid two-factor authentication code")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin confirm totp tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		secret       *string
		totpEnabled  bool
		lastUsedStep int64
	)
	err = tx.QueryRow(ctx, `
		SELECT totp_secret, totp_enabled, totp_last_used_step
		FROM users
		WHERE id = $1
		FOR UPDATE
	`, userID).Scan(&secret, &totpEnabled, &lastUsedStep)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("lookup pending totp secret: %w", err)
	}
	if totpEnabled {
		return nil, model.ErrConflict("Two-factor authentication is already enabled")
	}
	if secret == nil || strings.TrimSpace(*secret) == "" {
		return nil, model.ErrValidation("Two-factor authentication setup has not been started")
	}

	step, ok := totp.VerifyCodeStep(*secret, code, time.Now().UTC())
	if !ok || step <= lastUsedStep {
		return nil, model.ErrInvalidTOTP("Invalid two-factor authentication code")
	}

	plainCodes, hashes, err := totp.GenerateRecoveryCodes(totp.DefaultRecoveryCount)
	if err != nil {
		return nil, fmt.Errorf("generate recovery codes: %w", err)
	}
	hashesJSON, err := json.Marshal(hashes)
	if err != nil {
		return nil, fmt.Errorf("marshal recovery hashes: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE users
		SET totp_enabled = TRUE, totp_recovery_hashes = $1, totp_last_used_step = $2
		WHERE id = $3
	`, hashesJSON, step, userID); err != nil {
		return nil, fmt.Errorf("enable totp: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit confirm totp tx: %w", err)
	}

	s.InvalidateUserCache(ctx, userID)
	return plainCodes, nil
}

// DisableTOTP verifies both the user's password and a valid TOTP or recovery code,
// then disables 2FA and clears the stored secret and recovery hashes.
func (s *Service) DisableTOTP(ctx context.Context, userID int64, password, code string) error {
	if userID <= 0 {
		return model.ErrNotFound("User not found")
	}
	if password == "" {
		return model.ErrUnauthorized("Invalid password")
	}
	if strings.TrimSpace(code) == "" {
		return model.ErrInvalidTOTP("Invalid two-factor authentication code")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin disable totp tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		passwordHash string
		secret       *string
		totpEnabled  bool
		hashesRaw    []byte
		lastUsedStep int64
	)
	err = tx.QueryRow(ctx, `
		SELECT password_hash, totp_secret, totp_enabled, totp_recovery_hashes, totp_last_used_step
		FROM users
		WHERE id = $1
		FOR UPDATE
	`, userID).Scan(&passwordHash, &secret, &totpEnabled, &hashesRaw, &lastUsedStep)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("User not found")
		}
		return fmt.Errorf("lookup user for disable totp: %w", err)
	}

	passOK, err := VerifyPassword(password, passwordHash)
	if err != nil || !passOK {
		return model.ErrUnauthorized("Invalid password")
	}
	if !totpEnabled {
		return model.ErrValidation("Two-factor authentication is not enabled")
	}

	valid := false
	newLastUsedStep := lastUsedStep
	if secret != nil && *secret != "" {
		if step, ok := totp.VerifyCodeStep(*secret, code, time.Now().UTC()); ok {
			if step <= lastUsedStep {
				return model.ErrInvalidTOTP("Invalid two-factor authentication code")
			}
			valid = true
			newLastUsedStep = step
		}
	}
	if !valid {
		var hashes []string
		if len(hashesRaw) > 0 {
			_ = json.Unmarshal(hashesRaw, &hashes)
		}
		if _, matched := totp.ConsumeRecoveryCode(hashes, code); matched {
			valid = true
		}
	}
	if !valid {
		return model.ErrInvalidTOTP("Invalid two-factor authentication code")
	}

	if _, err := tx.Exec(ctx, `
		UPDATE users
		SET totp_enabled = FALSE, totp_secret = NULL, totp_recovery_hashes = '[]'::jsonb, totp_last_used_step = $1
		WHERE id = $2
	`, newLastUsedStep, userID); err != nil {
		return fmt.Errorf("disable totp: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit disable totp tx: %w", err)
	}

	s.InvalidateUserCache(ctx, userID)
	return nil
}

// LoginWithChallenge authenticates a user's handle/email and password.
// When TOTP 2FA is enabled on the account, it stores a 5-minute 2FA challenge token
// and returns requires2FA=true with no session token. Otherwise it creates and returns
// a full session token immediately.
func (s *Service) LoginWithChallenge(ctx context.Context, identifier, password string) (user *model.User, sessionToken string, challengeToken string, requires2FA bool, err error) {
	user, err = s.verifyLoginCredentials(ctx, identifier, password)
	if err != nil {
		return nil, "", "", false, err
	}

	if user.TOTPEnabled {
		challengeToken, err = generateChallengeToken()
		if err != nil {
			return nil, "", "", false, err
		}
		s.storeChallenge(ctx, challengeToken, user.ID)
		return user, "", challengeToken, true, nil
	}

	sessionToken, err = s.CreateSession(ctx, user.ID)
	if err != nil {
		return nil, "", "", false, err
	}

	s.cacheUser(ctx, user)
	return user, sessionToken, "", false, nil
}

// Verify2FAChallenge validates a pending 2FA login challenge token and a 6-digit TOTP
// or one-time recovery code. On success it consumes the challenge (and recovery code if
// used) and issues a real session token.
func (s *Service) Verify2FAChallenge(ctx context.Context, challengeToken, code string) (*model.User, string, error) {
	challengeToken = strings.TrimSpace(challengeToken)
	if challengeToken == "" {
		return nil, "", model.ErrUnauthorized("Invalid or expired two-factor challenge")
	}
	if strings.TrimSpace(code) == "" {
		return nil, "", model.ErrInvalidTOTP("Invalid two-factor authentication code")
	}

	userID, ok := s.peekChallenge(ctx, challengeToken)
	if !ok || userID <= 0 {
		return nil, "", model.ErrUnauthorized("Invalid or expired two-factor challenge")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("begin verify 2fa tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	u := &model.User{}
	var (
		dbRole        string
		originCountry *string
		secret        *string
		hashesRaw     []byte
		lastUsedStep  int64
	)
	err = tx.QueryRow(ctx, `
		SELECT `+userSelectColumns+`, totp_secret, totp_recovery_hashes, totp_last_used_step
		FROM users
		WHERE id = $1
		FOR UPDATE
	`, userID).Scan(
		&u.ID, &u.Handle, &u.DisplayName, &u.Bio, &u.Location,
		&u.AvatarURL, &u.BannerURL, &u.FollowerCount, &u.FollowingCount,
		&u.PostCount, &u.CreatedAt, &dbRole, &u.SuspendedAt,
		&originCountry, &u.IsProtected, &u.PinnedPostID, &u.DMPolicy, &u.AutoDeleteDays, &u.TOTPEnabled,
		&secret, &hashesRaw, &lastUsedStep,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", model.ErrUnauthorized("Invalid or expired two-factor challenge")
		}
		return nil, "", fmt.Errorf("lookup user for 2fa verify: %w", err)
	}
	u.Role = normalizeRole(dbRole)
	if originCountry != nil {
		u.OriginCountry = normalizeCountryValue(*originCountry)
	}

	if u.SuspendedAt != nil {
		s.consumeChallenge(ctx, challengeToken)
		return nil, "", model.ErrAccountSuspended()
	}
	if !u.TOTPEnabled {
		s.consumeChallenge(ctx, challengeToken)
		return nil, "", model.ErrUnauthorized("Two-factor authentication is not enabled")
	}

	usedRecovery := false
	totpMatched := false
	var usedTOTPStep int64
	var remainingHashes []string

	if secret != nil && *secret != "" {
		if step, verified := totp.VerifyCodeStep(*secret, code, time.Now().UTC()); verified && step > lastUsedStep {
			totpMatched = true
			usedTOTPStep = step
		}
	}
	if !totpMatched {
		var hashes []string
		if len(hashesRaw) > 0 {
			_ = json.Unmarshal(hashesRaw, &hashes)
		}
		rem, matched := totp.ConsumeRecoveryCode(hashes, code)
		if !matched {
			s.recordChallengeFailure(ctx, challengeToken)
			return nil, "", model.ErrInvalidTOTP("Invalid two-factor authentication code")
		}
		usedRecovery = true
		remainingHashes = rem
	}

	if usedRecovery {
		updatedJSON, err := json.Marshal(remainingHashes)
		if err != nil {
			return nil, "", fmt.Errorf("marshal remaining recovery hashes: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET totp_recovery_hashes = $1 WHERE id = $2
		`, updatedJSON, u.ID); err != nil {
			return nil, "", fmt.Errorf("update recovery hashes: %w", err)
		}
	} else {
		if _, err := tx.Exec(ctx, `
			UPDATE users SET totp_last_used_step = $1 WHERE id = $2
		`, usedTOTPStep, u.ID); err != nil {
			return nil, "", fmt.Errorf("update totp_last_used_step: %w", err)
		}
	}

	// Atomically consume the challenge token before committing so concurrent replays fail cleanly.
	if !s.consumeChallenge(ctx, challengeToken) {
		return nil, "", model.ErrUnauthorized("Invalid or expired two-factor challenge")
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, "", fmt.Errorf("commit verify 2fa tx: %w", err)
	}

	sessionToken, err := s.CreateSession(ctx, u.ID)
	if err != nil {
		return nil, "", err
	}

	s.cacheUser(ctx, u)
	return u, sessionToken, nil
}

func (s *Service) storeChallenge(ctx context.Context, token string, userID int64) {
	if s.rdb != nil {
		if err := s.rdb.Set(ctx, totpChallengeKey(token), strconv.FormatInt(userID, 10), totpChallengeTTL).Err(); err == nil {
			return
		}
	}
	now := time.Now().UTC()
	s.challengeMu.Lock()
	if s.challenges == nil {
		s.challenges = make(map[string]totpChallengeEntry)
	}
	for k, v := range s.challenges {
		if !now.Before(v.expiresAt) {
			delete(s.challenges, k)
		}
	}
	s.challenges[token] = totpChallengeEntry{
		userID:    userID,
		expiresAt: now.Add(totpChallengeTTL),
	}
	s.challengeMu.Unlock()
}

func (s *Service) peekChallenge(ctx context.Context, token string) (int64, bool) {
	if s.rdb != nil {
		val, err := s.rdb.Get(ctx, totpChallengeKey(token)).Result()
		if err == nil && val != "" {
			if uid, parseErr := strconv.ParseInt(val, 10, 64); parseErr == nil && uid > 0 {
				return uid, true
			}
		} else if err != nil && !errors.Is(err, redis.Nil) {
			// Fall through to in-memory map on Redis error.
		}
	}

	now := time.Now().UTC()
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	entry, exists := s.challenges[token]
	if !exists {
		return 0, false
	}
	if !now.Before(entry.expiresAt) {
		delete(s.challenges, token)
		return 0, false
	}
	return entry.userID, true
}

func (s *Service) recordChallengeFailure(ctx context.Context, token string) {
	if s.rdb != nil {
		attKey := totpChallengeAttemptsKey(token)
		pipe := s.rdb.Pipeline()
		incrCmd := pipe.Incr(ctx, attKey)
		pipe.Expire(ctx, attKey, totpChallengeTTL)
		if _, err := pipe.Exec(ctx); err == nil {
			if incrCmd.Val() >= totpChallengeMaxAttempts {
				_ = s.rdb.Del(ctx, totpChallengeKey(token), attKey).Err()
			}
			return
		}
	}

	s.challengeMu.Lock()
	if entry, exists := s.challenges[token]; exists {
		entry.attempts++
		if entry.attempts >= totpChallengeMaxAttempts {
			delete(s.challenges, token)
		} else {
			s.challenges[token] = entry
		}
	}
	s.challengeMu.Unlock()
}

func (s *Service) consumeChallenge(ctx context.Context, token string) bool {
	if s.rdb != nil {
		n, err := s.rdb.Del(ctx, totpChallengeKey(token)).Result()
		_ = s.rdb.Del(ctx, totpChallengeAttemptsKey(token)).Err()
		if err == nil && n > 0 {
			return true
		}
	}

	now := time.Now().UTC()
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	entry, exists := s.challenges[token]
	if !exists {
		return false
	}
	delete(s.challenges, token)
	return now.Before(entry.expiresAt)
}
