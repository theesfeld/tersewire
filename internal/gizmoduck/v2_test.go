package gizmoduck

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/totp"
)

func TestGizmoduckV2OriginCountryAndCountryTagOptIn(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	suf := uniqueSuffix()
	u, _, err := env.svc.Register(ctx, "geo_"+suf, "geo_"+suf+"@tersewire.local", "password1234", "Geo User")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	cleanupUsers(t, env.pool, env.rdb, []int64{u.ID}, []string{u.Handle})

	// Reject invalid country codes.
	for _, bad := range []string{"U", "USA", "12", "U1"} {
		if err := env.svc.SetOriginCountry(ctx, u.ID, bad); !isAppErr(err, model.ErrCodeValidationError) {
			t.Fatalf("SetOriginCountry(%q) expected validation error, got %v", bad, err)
		}
	}

	// Store lowercase -> normalized uppercase "US".
	if err := env.svc.SetOriginCountry(ctx, u.ID, " us "); err != nil {
		t.Fatalf("SetOriginCountry: %v", err)
	}

	// Internal GetByID sees stored origin_country.
	full, err := env.svc.GetByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if full.OriginCountry != "US" {
		t.Fatalf("GetByID OriginCountry = %q, want US", full.OriginCountry)
	}

	// Default ShowCountryTag is false -> PublicCopy, GetByHandle, BatchGetByIDs, BatchGetByHandles all strip OriginCountry.
	if env.svc.ShowCountryTag() {
		t.Fatalf("expected ShowCountryTag default false")
	}
	if pub := env.svc.PublicCopy(full); pub.OriginCountry != "" {
		t.Fatalf("PublicCopy leaked OriginCountry %q when ShowCountryTag is false", pub.OriginCountry)
	}
	byHandle, err := env.svc.GetByHandle(ctx, u.Handle)
	if err != nil {
		t.Fatalf("GetByHandle: %v", err)
	}
	if byHandle.OriginCountry != "" {
		t.Fatalf("GetByHandle leaked OriginCountry %q when ShowCountryTag is false", byHandle.OriginCountry)
	}
	batchIDs, err := env.svc.BatchGetByIDs(ctx, []int64{u.ID})
	if err != nil {
		t.Fatalf("BatchGetByIDs: %v", err)
	}
	if batchIDs[u.ID].OriginCountry != "" {
		t.Fatalf("BatchGetByIDs leaked OriginCountry %q when ShowCountryTag is false", batchIDs[u.ID].OriginCountry)
	}
	batchHandles, err := env.svc.BatchGetByHandles(ctx, []string{u.Handle})
	if err != nil {
		t.Fatalf("BatchGetByHandles: %v", err)
	}
	if batchHandles[strings.ToLower(u.Handle)].OriginCountry != "" {
		t.Fatalf("BatchGetByHandles leaked OriginCountry %q when ShowCountryTag is false", batchHandles[strings.ToLower(u.Handle)].OriginCountry)
	}

	// Flip superadmin toggle ON -> immediate exposure even from warm Redis cache!
	var enabled atomic.Bool
	enabled.Store(true)
	env.svc.SetShowCountryTagFunc(enabled.Load)

	if pub := env.svc.PublicCopy(full); pub.OriginCountry != "US" {
		t.Fatalf("PublicCopy OriginCountry = %q, want US when enabled", pub.OriginCountry)
	}
	byHandle, err = env.svc.GetByHandle(ctx, u.Handle)
	if err != nil {
		t.Fatalf("GetByHandle enabled: %v", err)
	}
	if byHandle.OriginCountry != "US" {
		t.Fatalf("GetByHandle OriginCountry = %q, want US when enabled", byHandle.OriginCountry)
	}
	batchIDs, err = env.svc.BatchGetByIDs(ctx, []int64{u.ID})
	if err != nil {
		t.Fatalf("BatchGetByIDs enabled: %v", err)
	}
	if batchIDs[u.ID].OriginCountry != "US" {
		t.Fatalf("BatchGetByIDs OriginCountry = %q, want US when enabled", batchIDs[u.ID].OriginCountry)
	}

	// Clearing origin country works cleanly.
	if err := env.svc.SetOriginCountry(ctx, u.ID, ""); err != nil {
		t.Fatalf("SetOriginCountry empty: %v", err)
	}
	cleared, err := env.svc.GetByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetByID after clear: %v", err)
	}
	if cleared.OriginCountry != "" {
		t.Fatalf("expected cleared OriginCountry, got %q", cleared.OriginCountry)
	}
}

func TestGizmoduckV2AccountSettingsAndPinPost(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	suf := uniqueSuffix()
	alice, _, err := env.svc.Register(ctx, "set_a_"+suf, "set_a_"+suf+"@tersewire.local", "password1234", "Alice")
	if err != nil {
		t.Fatalf("Register alice: %v", err)
	}
	bob, _, err := env.svc.Register(ctx, "set_b_"+suf, "set_b_"+suf+"@tersewire.local", "password1234", "Bob")
	if err != nil {
		t.Fatalf("Register bob: %v", err)
	}
	cleanupUsers(t, env.pool, env.rdb, []int64{alice.ID, bob.ID}, []string{alice.Handle, bob.Handle})

	// Defaults on new account.
	if alice.IsProtected || alice.DMPolicy != model.DMPolicyEveryone || alice.AutoDeleteDays != 0 || alice.TOTPEnabled || alice.PinnedPostID != nil {
		t.Fatalf("unexpected v2 defaults on new user: %+v", alice)
	}

	// Reject invalid dm_policy & auto_delete_days.
	badDM := "friends_only"
	if _, err := env.svc.UpdateAccountSettings(ctx, alice.ID, AccountSettingsPatch{DMPolicy: &badDM}); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for bad dm_policy, got %v", err)
	}
	badDays := 45
	if _, err := env.svc.UpdateAccountSettings(ctx, alice.ID, AccountSettingsPatch{AutoDeleteDays: &badDays}); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for bad auto_delete_days, got %v", err)
	}

	// Apply valid settings.
	prot := true
	dmFollowing := model.DMPolicyFollowing
	days90 := 90
	updated, err := env.svc.UpdateAccountSettings(ctx, alice.ID, AccountSettingsPatch{
		IsProtected:    &prot,
		DMPolicy:       &dmFollowing,
		AutoDeleteDays: &days90,
	})
	if err != nil {
		t.Fatalf("UpdateAccountSettings: %v", err)
	}
	if !updated.IsProtected || updated.DMPolicy != model.DMPolicyFollowing || updated.AutoDeleteDays != 90 {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}

	// Cached GetByID reflects updated settings, while PublicCopy hides private settings and keeps IsProtected.
	fetched, err := env.svc.GetByID(ctx, alice.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if !fetched.IsProtected || fetched.DMPolicy != model.DMPolicyFollowing || fetched.AutoDeleteDays != 90 {
		t.Fatalf("GetByID mismatch: %+v", fetched)
	}
	pub := env.svc.PublicCopy(fetched)
	if !pub.IsProtected || pub.DMPolicy != "" || pub.AutoDeleteDays != 0 {
		t.Fatalf("PublicCopy mismatch: %+v", pub)
	}

	// Create posts directly in DB for pin testing: alice's original, bob's original, alice's bare repost, alice's deleted post.
	alicePostID, _ := env.sf.NextID()
	bobPostID, _ := env.sf.NextID()
	repostID, _ := env.sf.NextID()
	deletedPostID, _ := env.sf.NextID()
	emptyEntities := []byte(`{"mentions":[],"hashtags":[],"urls":[]}`)

	if _, err := env.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id)
		VALUES ($1, $2, 'Alice original', $3, $1),
		       ($4, $5, 'Bob original', $3, $4)
	`, alicePostID, alice.ID, emptyEntities, bobPostID, bob.ID); err != nil {
		t.Fatalf("insert test posts: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id, repost_of_id)
		VALUES ($1, $2, '', $3, $1, $4)
	`, repostID, alice.ID, emptyEntities, bobPostID); err != nil {
		t.Fatalf("insert test repost: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id, deleted_at)
		VALUES ($1, $2, 'Gone', $3, $1, NOW())
	`, deletedPostID, alice.ID, emptyEntities); err != nil {
		t.Fatalf("insert deleted post: %v", err)
	}

	// Cannot pin another user's post.
	if err := env.svc.PinPost(ctx, alice.ID, bobPostID); !isAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected forbidden pinning bob's post, got %v", err)
	}
	// Cannot pin a bare repost.
	if err := env.svc.PinPost(ctx, alice.ID, repostID); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error pinning repost, got %v", err)
	}
	// Cannot pin a deleted post.
	if err := env.svc.PinPost(ctx, alice.ID, deletedPostID); !isAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected not found pinning deleted post, got %v", err)
	}

	// Pin own post succeeds and invalidates cache.
	if err := env.svc.PinPost(ctx, alice.ID, alicePostID); err != nil {
		t.Fatalf("PinPost: %v", err)
	}
	afterPin, err := env.svc.GetByID(ctx, alice.ID)
	if err != nil {
		t.Fatalf("GetByID after pin: %v", err)
	}
	if afterPin.PinnedPostID == nil || *afterPin.PinnedPostID != alicePostID {
		t.Fatalf("expected PinnedPostID=%d, got %v", alicePostID, afterPin.PinnedPostID)
	}

	// Unpin clears PinnedPostID.
	if err := env.svc.UnpinPost(ctx, alice.ID); err != nil {
		t.Fatalf("UnpinPost: %v", err)
	}
	afterUnpin, err := env.svc.GetByID(ctx, alice.ID)
	if err != nil {
		t.Fatalf("GetByID after unpin: %v", err)
	}
	if afterUnpin.PinnedPostID != nil {
		t.Fatalf("expected nil PinnedPostID after unpin, got %v", *afterUnpin.PinnedPostID)
	}
}

func TestGizmoduckV2TOTPLifecycleAndLoginChallenge(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	suf := uniqueSuffix()
	password := "totp-password-9876"
	u, _, err := env.svc.Register(ctx, "totp_"+suf, "totp_"+suf+"@tersewire.local", password, "TOTP User")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	cleanupUsers(t, env.pool, env.rdb, []int64{u.ID}, []string{u.Handle})

	// Before enabling 2FA, LoginWithChallenge issues a session directly.
	loggedUser, sessTok, chalTok, req2FA, err := env.svc.LoginWithChallenge(ctx, u.Handle, password)
	if err != nil {
		t.Fatalf("LoginWithChallenge before 2FA: %v", err)
	}
	if req2FA || chalTok != "" || sessTok == "" || loggedUser.ID != u.ID {
		t.Fatalf("expected direct session before 2FA, got req2FA=%v chal=%q sessLen=%d", req2FA, chalTok, len(sessTok))
	}

	// BeginTOTPSetup returns secret, otpauth URI, and offline PNG QR data URI.
	setupResp, err := env.svc.BeginTOTPSetup(ctx, u.ID, "TersewireTest")
	if err != nil {
		t.Fatalf("BeginTOTPSetup: %v", err)
	}
	if setupResp.Secret == "" || !strings.HasPrefix(setupResp.ProvisioningURI, "otpauth://totp/") {
		t.Fatalf("unexpected setupResp: %+v", setupResp)
	}
	if !strings.HasPrefix(setupResp.QRDataURI, "data:image/png;base64,") {
		t.Fatalf("expected offline PNG QRDataURI, got prefix %q", setupResp.QRDataURI[:min(30, len(setupResp.QRDataURI))])
	}

	// ConfirmTOTPSetup rejects invalid code.
	if _, err := env.svc.ConfirmTOTPSetup(ctx, u.ID, "000000"); !isAppErr(err, model.ErrCodeInvalidTOTP) {
		t.Fatalf("expected INVALID_TOTP for bad code, got %v", err)
	}

	// ConfirmTOTPSetup succeeds with valid code from -30s step and returns 8 recovery codes once.
	now := time.Now().UTC()
	prevStepCode, err := totp.GenerateCode(setupResp.Secret, now.Add(-30*time.Second))
	if err != nil {
		t.Fatalf("GenerateCode(-30s): %v", err)
	}
	recoveryCodes, err := env.svc.ConfirmTOTPSetup(ctx, u.ID, prevStepCode)
	if err != nil {
		t.Fatalf("ConfirmTOTPSetup: %v", err)
	}
	if len(recoveryCodes) != 8 {
		t.Fatalf("expected 8 recovery codes, got %d", len(recoveryCodes))
	}

	// Second BeginTOTPSetup / ConfirmTOTPSetup rejected as conflict.
	if _, err := env.svc.BeginTOTPSetup(ctx, u.ID, "TersewireTest"); !isAppErr(err, model.ErrCodeConflict) {
		t.Fatalf("expected conflict on duplicate BeginTOTPSetup, got %v", err)
	}

	// User cache reflects TOTPEnabled=true, while PublicCopy hides it.
	freshUser, err := env.svc.GetByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if !freshUser.TOTPEnabled {
		t.Fatalf("expected TOTPEnabled=true")
	}
	if env.svc.PublicCopy(freshUser).TOTPEnabled {
		t.Fatalf("expected PublicCopy TOTPEnabled=false")
	}

	// LoginWithChallenge now requires 2FA and returns challenge token without session.
	_, sessTok, chalTok, req2FA, err = env.svc.LoginWithChallenge(ctx, u.Handle, password)
	if err != nil {
		t.Fatalf("LoginWithChallenge with 2FA: %v", err)
	}
	if !req2FA || chalTok == "" || sessTok != "" {
		t.Fatalf("expected 2FA challenge, got req2FA=%v chal=%q sess=%q", req2FA, chalTok, sessTok)
	}

	// Wrong code fails without burning challenge on first attempt.
	if _, _, err := env.svc.Verify2FAChallenge(ctx, chalTok, "000000"); !isAppErr(err, model.ErrCodeInvalidTOTP) {
		t.Fatalf("expected INVALID_TOTP for bad challenge code, got %v", err)
	}

	// Replaying the exact same step already used in ConfirmTOTPSetup MUST fail.
	if _, _, err := env.svc.Verify2FAChallenge(ctx, chalTok, prevStepCode); !isAppErr(err, model.ErrCodeInvalidTOTP) {
		t.Fatalf("expected INVALID_TOTP for replayed TOTP step, got %v", err)
	}

	// Valid TOTP code for the newer current step completes login and consumes challenge (replay fails).
	validCode, _ := totp.GenerateCode(setupResp.Secret, now)
	authUser, realSession, err := env.svc.Verify2FAChallenge(ctx, chalTok, validCode)
	if err != nil {
		t.Fatalf("Verify2FAChallenge valid TOTP: %v", err)
	}
	if authUser.ID != u.ID || realSession == "" {
		t.Fatalf("unexpected verify result: user=%+v sessLen=%d", authUser, len(realSession))
	}
	if _, err := env.svc.AuthenticateToken(ctx, realSession); err != nil {
		t.Fatalf("AuthenticateToken on 2FA session: %v", err)
	}
	if _, _, err := env.svc.Verify2FAChallenge(ctx, chalTok, validCode); !isAppErr(err, model.ErrCodeUnauthorized) {
		t.Fatalf("expected unauthorized on replayed challenge token, got %v", err)
	}
	// Attempts key must be cleaned up on success.
	if exists, _ := env.rdb.Exists(ctx, totpChallengeAttemptsKey(chalTok)).Result(); exists != 0 {
		t.Fatalf("expected attempts key deleted on success")
	}

	// Verify recovery code works once and cannot be reused.
	_, _, chalTok2, req2FA, err := env.svc.LoginWithChallenge(ctx, u.Handle, password)
	if err != nil || !req2FA {
		t.Fatalf("second LoginWithChallenge: req2FA=%v err=%v", req2FA, err)
	}
	_, recSession, err := env.svc.Verify2FAChallenge(ctx, chalTok2, recoveryCodes[0])
	if err != nil || recSession == "" {
		t.Fatalf("Verify2FAChallenge with recovery code: err=%v", err)
	}

	_, _, chalTok3, _, err := env.svc.LoginWithChallenge(ctx, u.Handle, password)
	if err != nil {
		t.Fatalf("third LoginWithChallenge: %v", err)
	}
	if _, _, err := env.svc.Verify2FAChallenge(ctx, chalTok3, recoveryCodes[0]); !isAppErr(err, model.ErrCodeInvalidTOTP) {
		t.Fatalf("expected INVALID_TOTP on consumed recovery code, got %v", err)
	}

	// Verify in-memory fallback works when Redis is nil.
	noRedisSvc := New(env.pool, nil, env.sf, &config.Config{SessionTTL: time.Hour})
	_, _, memChal, memReq, err := noRedisSvc.LoginWithChallenge(ctx, u.Handle, password)
	if err != nil || !memReq || memChal == "" {
		t.Fatalf("no-redis LoginWithChallenge failed: req=%v chal=%q err=%v", memReq, memChal, err)
	}
	_, memSess, err := noRedisSvc.Verify2FAChallenge(ctx, memChal, recoveryCodes[1])
	if err != nil || memSess == "" {
		t.Fatalf("no-redis Verify2FAChallenge failed: err=%v", err)
	}

	// DisableTOTP rejects wrong password, wrong code, and replayed TOTP step; succeeds with recovery code.
	if err := env.svc.DisableTOTP(ctx, u.ID, "wrong-password", recoveryCodes[2]); !isAppErr(err, model.ErrCodeUnauthorized) {
		t.Fatalf("expected unauthorized for wrong password on DisableTOTP, got %v", err)
	}
	if err := env.svc.DisableTOTP(ctx, u.ID, password, "000000"); !isAppErr(err, model.ErrCodeInvalidTOTP) {
		t.Fatalf("expected INVALID_TOTP for wrong code on DisableTOTP, got %v", err)
	}
	if err := env.svc.DisableTOTP(ctx, u.ID, password, validCode); !isAppErr(err, model.ErrCodeInvalidTOTP) {
		t.Fatalf("expected INVALID_TOTP for replayed TOTP step on DisableTOTP, got %v", err)
	}
	if err := env.svc.DisableTOTP(ctx, u.ID, password, recoveryCodes[2]); err != nil {
		t.Fatalf("DisableTOTP: %v", err)
	}

	afterDisable, err := env.svc.GetByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetByID after disable: %v", err)
	}
	if afterDisable.TOTPEnabled {
		t.Fatalf("expected TOTPEnabled=false after DisableTOTP")
	}

	_, directSess, _, req2FA, err := env.svc.LoginWithChallenge(ctx, u.Handle, password)
	if err != nil || req2FA || directSess == "" {
		t.Fatalf("expected direct login after DisableTOTP, got req2FA=%v err=%v", req2FA, err)
	}
}

func TestGizmoduckV2TOTPChallengeMaxAttemptsAndReplay(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	suf := uniqueSuffix()
	password := "totp-cap-password-1234"
	u, _, err := env.svc.Register(ctx, "totpcap_"+suf, "totpcap_"+suf+"@tersewire.local", password, "TOTP Cap")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	cleanupUsers(t, env.pool, env.rdb, []int64{u.ID}, []string{u.Handle})

	setupResp, err := env.svc.BeginTOTPSetup(ctx, u.ID, "TersewireTest")
	if err != nil {
		t.Fatalf("BeginTOTPSetup: %v", err)
	}

	baseNow := time.Now().UTC()
	stepPrev, _ := totp.GenerateCode(setupResp.Secret, baseNow.Add(-30*time.Second))
	stepCurr, _ := totp.GenerateCode(setupResp.Secret, baseNow)
	stepNext, _ := totp.GenerateCode(setupResp.Secret, baseNow.Add(30*time.Second))

	recoveryCodes, err := env.svc.ConfirmTOTPSetup(ctx, u.ID, stepPrev)
	if err != nil {
		t.Fatalf("ConfirmTOTPSetup: %v", err)
	}

	// 1. Redis-backed 5-attempt cap burns challenge & attempts keys on 5th failure.
	_, _, chalTok, req2FA, err := env.svc.LoginWithChallenge(ctx, u.Handle, password)
	if err != nil || !req2FA || chalTok == "" {
		t.Fatalf("LoginWithChallenge: req2FA=%v err=%v", req2FA, err)
	}
	for i := 1; i <= 5; i++ {
		if _, _, err := env.svc.Verify2FAChallenge(ctx, chalTok, "000000"); !isAppErr(err, model.ErrCodeInvalidTOTP) {
			t.Fatalf("attempt %d: expected INVALID_TOTP, got %v", i, err)
		}
	}
	if exists, _ := env.rdb.Exists(ctx, totpChallengeKey(chalTok)).Result(); exists != 0 {
		t.Fatalf("expected challenge key deleted after 5th failed attempt")
	}
	if exists, _ := env.rdb.Exists(ctx, totpChallengeAttemptsKey(chalTok)).Result(); exists != 0 {
		t.Fatalf("expected attempts key deleted after 5th failed attempt")
	}
	// 6th attempt even with a valid code must fail with UNAUTHORIZED (burned challenge).
	if _, _, err := env.svc.Verify2FAChallenge(ctx, chalTok, recoveryCodes[0]); !isAppErr(err, model.ErrCodeUnauthorized) {
		t.Fatalf("expected UNAUTHORIZED after challenge burned, got %v", err)
	}

	// 2. In-memory fallback also enforces 5-attempt cap.
	noRedisSvc := New(env.pool, nil, env.sf, &config.Config{SessionTTL: time.Hour})
	_, _, memChal, _, err := noRedisSvc.LoginWithChallenge(ctx, u.Handle, password)
	if err != nil {
		t.Fatalf("noRedis LoginWithChallenge: %v", err)
	}
	for i := 1; i <= 5; i++ {
		if _, _, err := noRedisSvc.Verify2FAChallenge(ctx, memChal, "000000"); !isAppErr(err, model.ErrCodeInvalidTOTP) {
			t.Fatalf("mem attempt %d: expected INVALID_TOTP, got %v", i, err)
		}
	}
	if _, _, err := noRedisSvc.Verify2FAChallenge(ctx, memChal, recoveryCodes[0]); !isAppErr(err, model.ErrCodeUnauthorized) {
		t.Fatalf("expected mem UNAUTHORIZED after 5 failures, got %v", err)
	}

	// 3. Monotonic step replay protection across Verify2FAChallenge and DisableTOTP.
	_, _, chal2, _, err := env.svc.LoginWithChallenge(ctx, u.Handle, password)
	if err != nil {
		t.Fatalf("LoginWithChallenge 2: %v", err)
	}
	if _, _, err := env.svc.Verify2FAChallenge(ctx, chal2, stepCurr); err != nil {
		t.Fatalf("Verify2FAChallenge stepCurr: %v", err)
	}
	// New challenge attempting to replay stepCurr MUST fail.
	_, _, chal3, _, err := env.svc.LoginWithChallenge(ctx, u.Handle, password)
	if err != nil {
		t.Fatalf("LoginWithChallenge 3: %v", err)
	}
	if _, _, err := env.svc.Verify2FAChallenge(ctx, chal3, stepCurr); !isAppErr(err, model.ErrCodeInvalidTOTP) {
		t.Fatalf("expected replay of stepCurr to fail with INVALID_TOTP, got %v", err)
	}
	// DisableTOTP with newer stepNext (+30s) MUST succeed.
	if err := env.svc.DisableTOTP(ctx, u.ID, password, stepNext); err != nil {
		t.Fatalf("DisableTOTP with newer stepNext: %v", err)
	}
}
