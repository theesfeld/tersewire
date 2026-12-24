package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultPeriodSeconds is the RFC 6238 time-step duration (30 seconds).
	DefaultPeriodSeconds int64 = 30

	// DefaultDigits is the standard 6-digit OTP code length.
	DefaultDigits = 6

	// DefaultSkewSteps is the ±1 time-step tolerance window (±30 seconds).
	DefaultSkewSteps = 1

	// DefaultSecretBytes is 20 bytes (160 bits), matching RFC 4226 / RFC 6238 SHA-1.
	DefaultSecretBytes = 20

	// DefaultRecoveryCount is the default number of one-time recovery codes generated.
	DefaultRecoveryCount = 8
)

// recoveryAlphabet is a 32-character unambiguous uppercase alphabet (no 0/O or 1/I/L).
// Because len == 32 (a power of two), masking random bytes with 0x1f has zero modulo bias.
const recoveryAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"

var (
	// ErrInvalidSecret is returned when a Base32 TOTP secret is empty or malformed.
	ErrInvalidSecret = errors.New("invalid base32 totp secret")

	// ErrInvalidTime is returned when a negative Unix timestamp is passed to GenerateCode.
	ErrInvalidTime = errors.New("timestamp must not be before unix epoch")

	base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

	codeSanitizer = strings.NewReplacer(
		" ", "",
		"-", "",
		"\t", "",
		"\r", "",
		"\n", "",
	)
)

// GenerateSecret generates a cryptographically random 20-byte (160-bit) secret
// encoded as unpadded uppercase RFC 4648 Base32 (32 characters).
func GenerateSecret() (string, error) {
	buf := make([]byte, DefaultSecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base32NoPad.EncodeToString(buf), nil
}

// ProvisioningURI formats an RFC/Key-URI-compatible otpauth:// provisioning URI
// suitable for local QR rendering and manual entry in authenticator apps:
//
//	otpauth://totp/<issuer>:<account>?secret=...&issuer=...&algorithm=SHA1&digits=6&period=30
func ProvisioningURI(issuer, account, secret string) string {
	cleanIssuer := strings.TrimSpace(issuer)
	cleanAccount := strings.TrimSpace(account)
	cleanSecret := normalizeSecret(secret)

	label := url.PathEscape(cleanAccount)
	if cleanIssuer != "" {
		label = url.PathEscape(cleanIssuer) + ":" + url.PathEscape(cleanAccount)
	}

	escapedIssuer := strings.ReplaceAll(url.QueryEscape(cleanIssuer), "+", "%20")
	return fmt.Sprintf(
		"otpauth://totp/%s?secret=%s&issuer=%s&algorithm=SHA1&digits=%d&period=%d",
		label,
		url.QueryEscape(cleanSecret),
		escapedIssuer,
		DefaultDigits,
		DefaultPeriodSeconds,
	)
}

// GenerateCode computes the 6-digit RFC 6238 HMAC-SHA1 TOTP code for secret at time t.
func GenerateCode(secret string, t time.Time) (string, error) {
	if t.Unix() < 0 {
		return "", ErrInvalidTime
	}
	key, err := decodeSecret(secret)
	if err != nil {
		return "", err
	}
	counter := uint64(t.Unix() / DefaultPeriodSeconds)
	return generateHOTP(key, counter, DefaultDigits, sha1.New), nil
}

// VerifyCodeStep validates a user-supplied 6-digit TOTP code against secret at time now
// across the [-1, 0, +1] 30-second time-step window using constant-time comparison,
// returning the matched 30-second Unix time-step counter when valid.
// Spaces and hyphens in code are stripped cleanly before validation.
func VerifyCodeStep(secret, code string, now time.Time) (int64, bool) {
	if now.Unix() < 0 {
		return 0, false
	}

	clean := codeSanitizer.Replace(code)
	if len(clean) != DefaultDigits {
		return 0, false
	}
	for i := 0; i < len(clean); i++ {
		if clean[i] < '0' || clean[i] > '9' {
			return 0, false
		}
	}

	key, err := decodeSecret(secret)
	if err != nil {
		return 0, false
	}

	baseCounter := uint64(now.Unix() / DefaultPeriodSeconds)
	cleanBytes := []byte(clean)

	// Always evaluate every step in [-1, 0, +1] without short-circuiting so timing
	// does not leak which step matched.
	matched := 0
	var matchedStep int64
	for delta := -int64(DefaultSkewSteps); delta <= int64(DefaultSkewSteps); delta++ {
		if delta < 0 && baseCounter < uint64(-delta) {
			continue
		}
		stepCounter := uint64(int64(baseCounter) + delta)
		expected := generateHOTP(key, stepCounter, DefaultDigits, sha1.New)
		eq := subtle.ConstantTimeCompare([]byte(expected), cleanBytes)
		mask := -int64(eq)
		matchedStep = (int64(stepCounter) & mask) | (matchedStep & ^mask)
		matched |= eq
	}

	if matched != 1 {
		return 0, false
	}
	return matchedStep, true
}

// VerifyCode validates a user-supplied 6-digit TOTP code against secret at time now
// across the [-1, 0, +1] 30-second time-step window using constant-time comparison.
// Spaces and hyphens in code are stripped cleanly before validation.
func VerifyCode(secret, code string, now time.Time) bool {
	_, ok := VerifyCodeStep(secret, code, now)
	return ok
}

// GenerateRecoveryCodes generates n (defaults to 8 when n <= 0) one-time recovery
// codes formatted as XXXX-XXXX along with their lowercase SHA-256 hex hashes.
func GenerateRecoveryCodes(n int) (plain []string, hashes []string, err error) {
	if n <= 0 {
		n = DefaultRecoveryCount
	}

	plain = make([]string, 0, n)
	hashes = make([]string, 0, n)
	seen := make(map[string]struct{}, n)

	var raw [8]byte
	var chars [8]byte

	for len(plain) < n {
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, nil, fmt.Errorf("read random bytes for recovery code: %w", err)
		}
		for i := 0; i < 8; i++ {
			chars[i] = recoveryAlphabet[raw[i]&0x1f]
		}
		formatted := string(chars[:4]) + "-" + string(chars[4:])
		if _, dup := seen[formatted]; dup {
			continue
		}
		seen[formatted] = struct{}{}
		plain = append(plain, formatted)
		hashes = append(hashes, hashRecoveryCode(formatted))
	}

	return plain, hashes, nil
}

// ConsumeRecoveryCode checks candidate against hashes in constant time.
// Formatting spaces and hyphens in candidate are ignored and matching is
// case-insensitive. When matched, the consumed hash is removed and a new slice
// of remaining hashes is returned without mutating the input slice.
func ConsumeRecoveryCode(hashes []string, candidate string) (remaining []string, matched bool) {
	canonical := canonicalRecoveryCode(candidate)
	if canonical == "" || len(hashes) == 0 {
		return hashes, false
	}

	candDigest := sha256.Sum256([]byte(canonical))
	candHex := []byte(hex.EncodeToString(candDigest[:]))

	matchIdx := -1
	for i, stored := range hashes {
		normStored := []byte(strings.ToLower(strings.TrimSpace(stored)))
		if subtle.ConstantTimeCompare(candHex, normStored) == 1 && matchIdx == -1 {
			matchIdx = i
		}
	}

	if matchIdx == -1 {
		return hashes, false
	}

	out := make([]string, 0, len(hashes)-1)
	out = append(out, hashes[:matchIdx]...)
	out = append(out, hashes[matchIdx+1:]...)
	return out, true
}

func generateHOTP(key []byte, counter uint64, digits int, hashFn func() hash.Hash) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)

	mac := hmac.New(hashFn, key)
	_, _ = mac.Write(msg[:])
	sum := mac.Sum(nil)

	offset := sum[len(sum)-1] & 0x0f
	binaryCode := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])

	mod := uint32(1)
	for i := 0; i < digits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, binaryCode%mod)
}

func normalizeSecret(secret string) string {
	clean := strings.ToUpper(codeSanitizer.Replace(secret))
	return strings.TrimRight(clean, "=")
}

func decodeSecret(secret string) ([]byte, error) {
	norm := normalizeSecret(secret)
	if norm == "" {
		return nil, ErrInvalidSecret
	}
	key, err := base32NoPad.DecodeString(norm)
	if err != nil || len(key) == 0 {
		return nil, fmt.Errorf("%w: %v", ErrInvalidSecret, err)
	}
	return key, nil
}

func canonicalRecoveryCode(code string) string {
	return strings.ToUpper(codeSanitizer.Replace(code))
}

func hashRecoveryCode(code string) string {
	canonical := canonicalRecoveryCode(code)
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])
}
