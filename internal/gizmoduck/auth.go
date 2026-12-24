package gizmoduck

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/argon2"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	// OWASP-recommended Argon2id parameters: balanced security and concurrency.
	argonMemory  uint32 = 19 * 1024 // 19 MiB
	argonTime    uint32 = 2
	argonThreads uint8  = 1
	argonSaltLen        = 16
	argonKeyLen  uint32 = 32

	sessionTokenBytes   = 32
	sessionCacheMaxTTL  = 10 * time.Minute
	defaultSessionTTL   = 720 * time.Hour

	// dummyArgon2Hash matches production OWASP Argon2id parameters (19 MiB, t=2, p=1)
	// and is verified when a login targets an unknown handle/email to mitigate timing-based account enumeration.
	dummyArgon2Hash = "$argon2id$v=19$m=19456,t=2,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

// HashPassword hashes a plaintext password with Argon2id and returns a PHC-encoded string.
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate argon2 salt: %w", err)
	}

	hash := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)

	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)

	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64Salt, b64Hash), nil
}

// VerifyPassword compares a plaintext password against a PHC-encoded Argon2id hash
// in constant time.
func VerifyPassword(password, encodedHash string) (bool, error) {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, errors.New("invalid argon2id PHC hash format")
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errors.New("unsupported argon2id version")
	}

	var memory, iterations uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &threads); err != nil {
		return false, errors.New("invalid argon2id parameters")
	}
	if memory == 0 || iterations == 0 || threads == 0 {
		return false, errors.New("invalid zero argon2id parameter")
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, fmt.Errorf("decode argon2id salt: %w", err)
	}

	expectedHash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expectedHash) == 0 {
		return false, errors.New("decode argon2id digest failed")
	}

	derived := argon2.IDKey([]byte(password), salt, iterations, memory, threads, uint32(len(expectedHash)))
	return subtle.ConstantTimeCompare(derived, expectedHash) == 1, nil
}

func hashSessionToken(rawToken string) (sum []byte, hexDigest string) {
	digest := sha256.Sum256([]byte(rawToken))
	return digest[:], hex.EncodeToString(digest[:])
}

func sessionCacheKey(hexDigest string) string {
	return "sess:" + hexDigest
}

func (s *Service) sessionTTL() time.Duration {
	if policy := s.getPolicy(); policy != nil {
		if h := policy.SessionTTLHours(); h > 0 {
			return time.Duration(h) * time.Hour
		}
	}
	if s.cfg != nil && s.cfg.SessionTTL > 0 {
		return s.cfg.SessionTTL
	}
	return defaultSessionTTL
}

type sessionExecer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

func (s *Service) createSessionTx(ctx context.Context, q sessionExecer, userID int64) (rawToken string, hexDigest string, ttl time.Duration, err error) {
	rawBytes := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(rawBytes); err != nil {
		return "", "", 0, fmt.Errorf("generate session token: %w", err)
	}
	rawToken = base64.RawURLEncoding.EncodeToString(rawBytes)
	tokenHash, hexDigest := hashSessionToken(rawToken)

	ttl = s.sessionTTL()
	expiresAt := time.Now().UTC().Add(ttl)

	_, err = q.Exec(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at)
		VALUES ($1, $2, $3)
	`, tokenHash, userID, expiresAt)
	if err != nil {
		return "", "", 0, fmt.Errorf("insert session: %w", err)
	}

	return rawToken, hexDigest, ttl, nil
}

func (s *Service) cacheSessionToken(ctx context.Context, hexDigest string, userID int64, ttl time.Duration) {
	if s.rdb == nil {
		return
	}
	cacheTTL := ttl
	if cacheTTL > sessionCacheMaxTTL {
		cacheTTL = sessionCacheMaxTTL
	}
	_ = s.rdb.Set(ctx, sessionCacheKey(hexDigest), strconv.FormatInt(userID, 10), cacheTTL).Err()
}

// CreateSession issues a cryptographically random 32-byte opaque session token,
// persists its SHA-256 hash in PostgreSQL, and warms the Redis session cache.
func (s *Service) CreateSession(ctx context.Context, userID int64) (string, error) {
	rawToken, hexDigest, ttl, err := s.createSessionTx(ctx, s.db, userID)
	if err != nil {
		return "", err
	}
	s.cacheSessionToken(ctx, hexDigest, userID, ttl)
	return rawToken, nil
}

// AuthenticateToken validates an opaque session token via Redis cache with
// PostgreSQL fallback, returning the authenticated user or 401 UNAUTHORIZED.
func (s *Service) AuthenticateToken(ctx context.Context, rawToken string) (*model.User, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, model.ErrUnauthorized("Missing session token")
	}

	tokenHash, hexDigest := hashSessionToken(rawToken)
	cacheKey := sessionCacheKey(hexDigest)

	if s.rdb != nil {
		cached, err := s.rdb.Get(ctx, cacheKey).Result()
		if err == nil && cached != "" {
			if userID, parseErr := strconv.ParseInt(cached, 10, 64); parseErr == nil && userID > 0 {
				user, getErr := s.GetByID(ctx, userID)
				if getErr == nil {
					if user.SuspendedAt != nil {
						_ = s.rdb.Del(ctx, cacheKey).Err()
						return nil, model.ErrAccountSuspended()
					}
					return user, nil
				}
				var appErr *model.AppError
				if errors.As(getErr, &appErr) && appErr.Code == model.ErrCodeNotFound {
					_ = s.rdb.Del(ctx, cacheKey).Err()
					return nil, model.ErrUnauthorized("Invalid or expired session")
				}
				return nil, getErr
			}
		} else if err != nil && !errors.Is(err, redis.Nil) {
			// Fall through to PostgreSQL on transient Redis error.
		}
	}

	var userID int64
	var expiresAt time.Time
	err := s.db.QueryRow(ctx, `
		SELECT user_id, expires_at
		FROM sessions
		WHERE token_hash = $1
	`, tokenHash).Scan(&userID, &expiresAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrUnauthorized("Invalid or expired session")
		}
		return nil, fmt.Errorf("query session: %w", err)
	}

	remaining := time.Until(expiresAt)
	if remaining <= 0 {
		_, _ = s.db.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
		if s.rdb != nil {
			_ = s.rdb.Del(ctx, cacheKey).Err()
		}
		return nil, model.ErrUnauthorized("Session expired")
	}

	user, err := s.GetByID(ctx, userID)
	if err != nil {
		var appErr *model.AppError
		if errors.As(err, &appErr) && appErr.Code == model.ErrCodeNotFound {
			return nil, model.ErrUnauthorized("Invalid or expired session")
		}
		return nil, err
	}
	if user.SuspendedAt != nil {
		if s.rdb != nil {
			_ = s.rdb.Del(ctx, cacheKey).Err()
		}
		return nil, model.ErrAccountSuspended()
	}

	if s.rdb != nil {
		cacheTTL := remaining
		if cacheTTL > sessionCacheMaxTTL {
			cacheTTL = sessionCacheMaxTTL
		}
		_ = s.rdb.Set(ctx, cacheKey, strconv.FormatInt(userID, 10), cacheTTL).Err()
	}

	return user, nil
}

// DeleteSession revokes a session token in both PostgreSQL and Redis.
func (s *Service) DeleteSession(ctx context.Context, rawToken string) error {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil
	}

	tokenHash, hexDigest := hashSessionToken(rawToken)

	if _, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}

	if s.rdb != nil {
		_ = s.rdb.Del(ctx, sessionCacheKey(hexDigest)).Err()
	}

	return nil
}
