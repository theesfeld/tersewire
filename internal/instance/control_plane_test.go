package instance

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/engagement"
	"github.com/theesfeld/tersewire/internal/gizmoduck"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/power"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

func strSlicePtr(v []string) *[]string { return &v }

func TestPoliciesPersistenceMaskingAndLiveEnforcement(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	// Verify sensible defaults.
	def := svc.Policies()
	if def.WelcomeHeadline != "Happening now." || def.MaxBioChars != 160 || !def.AllowPostLinks || def.SMTPPort != 587 {
		t.Fatalf("unexpected default policies: %+v", def)
	}

	// Partial PATCH updates policies and preserves SMTP password on subsequent blank/masked PATCHes.
	_, err = svc.SaveSettings(ctx, model.AdminSettingsPatch{
		Policies: &model.InstancePoliciesPatch{
			WelcomeHeadline:     strPtr("Signal over noise."),
			DefaultTheme:        strPtr("dim"),
			DefaultAccent:       strPtr("emerald"),
			MaxBioChars:         intPtr(120),
			AllowPostLinks:      boolPtr(false),
			MaxHashtagsPerPost:  intPtr(2),
			MaxMentionsPerPost:  intPtr(2),
			BlockedKeywords:     strSlicePtr([]string{"forbiddenword"}),
			BlockedPostDomains:  strSlicePtr([]string{"spam.example"}),
			MinHandleLength:     intPtr(4),
			MinPasswordLength:   intPtr(10),
			ReservedHandles:     strSlicePtr([]string{"founder", "press"}),
			AllowedEmailDomains: strSlicePtr([]string{"acme.org"}),
			BlockedEmailDomains: strSlicePtr([]string{"blocked.acme.org"}),
			BlockedIPs:          strSlicePtr([]string{"203.0.113.5", "198.51.100.0/24"}),
			SMTPEnabled:         boolPtr(true),
			SMTPHost:            strPtr("mail.internal.local"),
			SMTPPort:            intPtr(587),
			SMTPUsername:        strPtr("noreply@acme.org"),
			SMTPPassword:        strPtr("super-secret-smtp-pass"),
			SMTPFrom:            strPtr("noreply@acme.org"),
			RulesMarkdown:       strPtr("# Rules\nBe kind."),
			ContactEmail:        strPtr("ops@acme.org"),
		},
	})
	if err != nil {
		t.Fatalf("SaveSettings policies: %v", err)
	}

	// Masked copy masks SMTPPassword.
	masked := svc.SettingsMasked()
	if masked.Policies.SMTPPassword != model.MaskedSecretSentinel {
		t.Fatalf("expected masked SMTP password %q, got %q", model.MaskedSecretSentinel, masked.Policies.SMTPPassword)
	}
	if svc.Policies().SMTPPassword != "super-secret-smtp-pass" {
		t.Fatalf("expected unmasked internal SMTP password preserved, got %q", svc.Policies().SMTPPassword)
	}

	// Partial PATCH with masked sentinel or blank keeps stored SMTP password intact and keeps other booleans.
	_, err = svc.SaveSettings(ctx, model.AdminSettingsPatch{
		Policies: &model.InstancePoliciesPatch{
			WelcomeSubheadline: strPtr("Strict chronological feed."),
			SMTPPassword:       strPtr(model.MaskedSecretSentinel),
		},
	})
	if err != nil {
		t.Fatalf("second SaveSettings: %v", err)
	}
	if svc.Policies().SMTPPassword != "super-secret-smtp-pass" {
		t.Fatalf("expected SMTP password preserved across masked PATCH, got %q", svc.Policies().SMTPPassword)
	}
	if svc.Policies().AllowPostLinks {
		t.Fatal("expected AllowPostLinks=false to remain untouched on partial PATCH")
	}

	// Reload from DB in a fresh service instance to verify config_json persistence.
	svc2, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("reload New: %v", err)
	}
	if svc2.Policies().WelcomeHeadline != "Signal over noise." || svc2.Policies().SMTPPassword != "super-secret-smtp-pass" {
		t.Fatalf("reloaded policies mismatch: %+v", svc2.Policies())
	}

	// Public ServerConfig exposes public subset.
	sc := svc2.ServerConfig("")
	if sc.WelcomeHeadline != "Signal over noise." || sc.DefaultTheme != "dim" || sc.MaxBioChars != 120 || sc.AllowPostLinks || !sc.HasRules || sc.ContactEmail != "ops@acme.org" {
		t.Fatalf("unexpected ServerConfig: %+v", sc)
	}

	// Live enforcement helpers.
	if !svc2.IsIPBlocked("203.0.113.5:54321") || !svc2.IsIPBlocked("198.51.100.42") || svc2.IsIPBlocked("192.0.2.9") {
		t.Fatal("IP block policy mismatch")
	}
	if err := svc2.CheckHandleAllowed("abc"); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected short handle rejected, got %v", err)
	}
	if err := svc2.CheckHandleAllowed("FOUNDER"); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected reserved handle rejected, got %v", err)
	}
	if err := svc2.CheckHandleAllowed("validuser"); err != nil {
		t.Fatalf("expected validuser allowed, got %v", err)
	}
	if err := svc2.CheckRegistrationEmail("a@other.com"); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected non-allowed email domain rejected, got %v", err)
	}
	if err := svc2.CheckRegistrationEmail("a@blocked.acme.org"); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected blocked email subdomain rejected, got %v", err)
	}
	if err := svc2.CheckRegistrationEmail("a@acme.org"); err != nil {
		t.Fatalf("expected allowed email domain accepted, got %v", err)
	}

	// Post content checks.
	if err := svc2.CheckPostContent("check https://good.org", nil, nil, []string{"https://good.org"}); err == nil {
		t.Fatal("expected AllowPostLinks=false to reject URLs")
	}
	_, _ = svc2.SaveSettings(ctx, model.AdminSettingsPatch{
		Policies: &model.InstancePoliciesPatch{AllowPostLinks: boolPtr(true)},
	})
	if err := svc2.CheckPostContent("visit https://sub.spam.example/x", nil, nil, []string{"https://sub.spam.example/x"}); err == nil {
		t.Fatal("expected BlockedPostDomains to reject subdomain link")
	}
	if err := svc2.CheckPostContent("Contains FORBIDDENWORD here", nil, nil, nil); err == nil {
		t.Fatal("expected BlockedKeywords to reject keyword")
	}
	if err := svc2.CheckPostContent("tags", []string{"a", "b", "c"}, nil, nil); err == nil {
		t.Fatal("expected MaxHashtagsPerPost to reject 3 hashtags")
	}
	if err := svc2.CheckPostContent("mentions", nil, []string{"a", "b", "c"}, nil); err == nil {
		t.Fatal("expected MaxMentionsPerPost to reject 3 mentions")
	}
	if err := svc2.CheckPostContent("Clean post", []string{"go"}, []string{"ada"}, []string{"https://good.org"}); err != nil {
		t.Fatalf("expected clean post allowed, got %v", err)
	}
}

func TestReportsAuditRolesForceLogoutDeleteAndOverview(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	// Seed users: 1 superadmin (id=100), 1 member (id=101), 1 reporter (id=102).
	_, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES
			(100, 'admin', 'admin', 'admin@local.test', 'h', 'Admin', 'superadmin'),
			(101, 'alice', 'alice', 'alice@local.test', 'h', 'Alice', 'user'),
			(102, 'bob',   'bob',   'bob@local.test',   'h', 'Bob',   'user')
	`)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id)
		VALUES (5001, 101, 'spammy post content', 5001)
	`)
	if err != nil {
		t.Fatalf("seed post: %v", err)
	}

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	// 1. Protect last superadmin from demotion.
	if err := svc.SetUserRole(ctx, 100, 100, model.RoleModerator); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected error demoting last superadmin, got %v", err)
	}

	// Promote alice -> moderator -> superadmin, then verify demoting admin succeeds now that 2 superadmins exist.
	if err := svc.SetUserRole(ctx, 100, 101, model.RoleModerator); err != nil {
		t.Fatalf("promote alice to moderator: %v", err)
	}
	users, err := svc.ListUsers(ctx, "alice", 10)
	if err != nil || len(users) != 1 || users[0].Role != model.RoleModerator {
		t.Fatalf("expected alice to have role=moderator in ListUsers, got %+v err=%v", users, err)
	}
	if err := svc.SetUserRole(ctx, 100, 101, model.RoleUser); err != nil {
		t.Fatalf("demote alice back to user: %v", err)
	}

	// 2. Reports CRUD + Overview open_reports_count + pgxpool stats.
	postID := int64(5001)
	innocentBobID := int64(102)
	// Reject spoofing an innocent user via target_user_id or target_user_handle when reporting another user's post.
	if _, err := svc.CreateReport(ctx, 102, model.CreateReportRequest{
		TargetPostID: &postID,
		TargetUserID: &innocentBobID,
		Reason:       "spam",
		Details:      "Attempt to frame bob with alice's post",
	}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected 422 rejecting mismatched target_user_id for post report, got %v", err)
	}
	if _, err := svc.CreateReport(ctx, 102, model.CreateReportRequest{
		TargetPostID:     &postID,
		TargetUserHandle: "bob",
		Reason:           "harassment",
		Details:          "Attempt to frame bob by handle with alice's post",
	}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected 422 rejecting mismatched target_user_handle for post report, got %v", err)
	}

	rep, err := svc.CreateReport(ctx, 102, model.CreateReportRequest{
		TargetPostID: &postID,
		Reason:       "spam",
		Details:      "Automated spam link",
	})
	if err != nil {
		t.Fatalf("CreateReport: %v", err)
	}
	if rep.Status != "open" || rep.TargetUserID == nil || *rep.TargetUserID != 101 || rep.TargetUserHandle != "alice" {
		t.Fatalf("unexpected report: %+v", rep)
	}

	ov, err := svc.GetOverview(ctx)
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if ov.OpenReportsCount != 1 || ov.PoolMaxConns <= 0 || ov.Pool.MaxConns != ov.PoolMaxConns {
		t.Fatalf("unexpected overview stats: %+v", ov)
	}

	list, err := svc.ListReports(ctx, "open", 0, 20)
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("ListReports open: len=%d err=%v", len(list.Items), err)
	}

	var deletedPostID int64
	resolved, err := svc.ResolveReport(ctx, rep.ID, 100, model.ResolveReportRequest{
		Action:         "delete_and_suspend",
		ResolutionNote: "Confirmed spam",
	}, func(_ context.Context, pid int64) error {
		deletedPostID = pid
		return nil
	})
	if err != nil {
		t.Fatalf("ResolveReport: %v", err)
	}
	if resolved.Status != "resolved" || deletedPostID != 5001 || resolved.ResolvedByHandle != "admin" {
		t.Fatalf("unexpected resolved report: %+v deletedPostID=%d", resolved, deletedPostID)
	}

	// 3. ForceLogoutUser clears both PG sessions and Redis sess:<hex>.
	tokHash := sha256.Sum256([]byte("bob-session-token"))
	redisSessKey := "sess:" + hex.EncodeToString(tokHash[:])
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at)
		VALUES ($1, 102, NOW() + INTERVAL '1 hour')
	`, tokHash[:])
	if err != nil {
		t.Fatalf("insert active session: %v", err)
	}
	iso.rdb.Set(ctx, redisSessKey, "102", 5*time.Minute)

	revoked, err := svc.ForceLogoutUser(ctx, 102)
	if err != nil || revoked != 1 {
		t.Fatalf("ForceLogoutUser: revoked=%d err=%v", revoked, err)
	}
	if exists := iso.rdb.Exists(ctx, redisSessKey).Val(); exists != 0 {
		t.Fatalf("expected Redis session key %s deleted on ForceLogoutUser", redisSessKey)
	}

	// 4. PruneExpiredSessions deletes expired rows only.
	expHash := sha256.Sum256([]byte("expired-token"))
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at)
		VALUES ($1, 100, NOW() - INTERVAL '1 hour')
	`, expHash[:])
	if err != nil {
		t.Fatalf("insert expired session: %v", err)
	}
	pruned, err := svc.PruneExpiredSessions(ctx)
	if err != nil || pruned != 1 {
		t.Fatalf("PruneExpiredSessions: pruned=%d err=%v", pruned, err)
	}

	// 5. DeleteUserAccount protects self and superadmin, deletes regular user.
	if err := svc.DeleteUserAccount(ctx, 100, 100); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected error deleting self, got %v", err)
	}
	if err := svc.DeleteUserAccount(ctx, 101, 100); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 deleting superadmin, got %v", err)
	}
	if err := svc.DeleteUserAccount(ctx, 100, 102); err != nil {
		t.Fatalf("DeleteUserAccount bob: %v", err)
	}

	// 6. Audit logs recording & filtered cursor pagination.
	if err := svc.LogAudit(ctx, 100, "admin", "user.delete", "user", "bob", "Deleted @bob", map[string]any{"reason": "test"}, "127.0.0.1"); err != nil {
		t.Fatalf("LogAudit 1: %v", err)
	}
	if err := svc.LogAudit(ctx, 100, "admin", "settings.update", "instance", "1", "Updated settings", nil, "127.0.0.1"); err != nil {
		t.Fatalf("LogAudit 2: %v", err)
	}
	allLogs, err := svc.ListAuditLogs(ctx, "", 0, 1)
	if err != nil || len(allLogs.Items) != 1 || !allLogs.HasMore || allLogs.NextCursor == "" {
		t.Fatalf("ListAuditLogs page 1: %+v err=%v", allLogs, err)
	}
	filteredLogs, err := svc.ListAuditLogs(ctx, "user.delete", 0, 10)
	if err != nil || len(filteredLogs.Items) != 1 || filteredLogs.Items[0].TargetID != "bob" {
		t.Fatalf("ListAuditLogs filtered: %+v err=%v", filteredLogs, err)
	}
}

func TestSelfHostedSMTPProbe(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Spin up a minimal loopback-only mock SMTP server (zero external calls).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock smtp: %v", err)
	}
	defer func() { _ = ln.Close() }()

	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("220 localhost ESMTP tersewire-test\r\n"))
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			line := strings.ToUpper(strings.TrimSpace(sc.Text()))
			switch {
			case strings.HasPrefix(line, "EHLO"), strings.HasPrefix(line, "HELO"):
				_, _ = conn.Write([]byte("250-localhost\r\n250 OK\r\n"))
			case strings.HasPrefix(line, "QUIT"):
				_, _ = conn.Write([]byte("221 Bye\r\n"))
				return
			default:
				_, _ = conn.Write([]byte("250 OK\r\n"))
			}
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	latMs, err := svc.TestSMTP(ctx, model.SMTPTestRequest{
		Host: host,
		Port: port,
		TLS:  false,
	})
	if err != nil {
		t.Fatalf("TestSMTP loopback: %v", err)
	}
	if latMs < 0 {
		t.Fatalf("expected non-negative latency, got %d", latMs)
	}
}

func TestDeleteUserAccountEvictsRedisCaches(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	_, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES
			(200, 'superadm', 'superadm', 'superadm@local.test', 'h', 'Superadmin', 'superadmin'),
			(201, 'doomed',   'doomed',   'doomed@local.test',   'h', 'Doomed',     'user'),
			(202, 'keeper',   'keeper',   'keeper@local.test',   'h', 'Keeper',     'user')
	`)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}

	// Insert 505 posts for user 201 (crossing the 500-item batch chunk boundary) and 1 post for user 202.
	const doomedPostCount = 505
	const basePostID int64 = 90000
	const keeperPostID int64 = 99999
	for i := 0; i < doomedPostCount; i++ {
		pid := basePostID + int64(i)
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id)
			VALUES ($1, 201, 'doomed post', $1)
		`, pid); err != nil {
			t.Fatalf("insert doomed post %d: %v", pid, err)
		}
	}
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id)
		VALUES ($1, 202, 'keeper post', $1)
	`, keeperPostID); err != nil {
		t.Fatalf("insert keeper post: %v", err)
	}

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	// Populate Redis keys for user 201 and user 202.
	pipe := iso.rdb.Pipeline()
	pipe.Set(ctx, "user:201", `{"id":201}`, time.Minute)
	pipe.Set(ctx, "user:handle:doomed", "201", time.Minute)
	userKeys := []string{
		"timeline:user:201",
		"timeline:user:warm:201",
		"timeline:home:201",
		"timeline:home:warm:201",
		"flock:following:201",
		"flock:followers:201",
		"flock:excluded:201",
	}
	for _, k := range userKeys {
		pipe.Set(ctx, k, "1", time.Minute)
	}
	for i := 0; i < doomedPostCount; i++ {
		pid := basePostID + int64(i)
		pidStr := strconv.FormatInt(pid, 10)
		pipe.Set(ctx, "post:"+pidStr, `{"id":`+pidStr+`}`, time.Minute)
		pipe.ZAdd(ctx, "timeline:global", redis.Z{Score: float64(pid), Member: pidStr})
	}
	keeperStr := strconv.FormatInt(keeperPostID, 10)
	pipe.Set(ctx, "post:"+keeperStr, `{"id":`+keeperStr+`}`, time.Minute)
	pipe.ZAdd(ctx, "timeline:global", redis.Z{Score: float64(keeperPostID), Member: keeperStr})
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatalf("seed redis keys: %v", err)
	}

	if err := svc.DeleteUserAccount(ctx, 200, 201); err != nil {
		t.Fatalf("DeleteUserAccount: %v", err)
	}

	// Verify all user 201 keys are evicted.
	for _, k := range append([]string{"user:201", "user:handle:doomed"}, userKeys...) {
		if exists := iso.rdb.Exists(ctx, k).Val(); exists != 0 {
			t.Fatalf("expected Redis key %s to be deleted after DeleteUserAccount", k)
		}
	}

	// Verify all 505 doomed post:{id} keys and timeline:global members are evicted.
	for i := 0; i < doomedPostCount; i++ {
		pidStr := strconv.FormatInt(basePostID+int64(i), 10)
		if exists := iso.rdb.Exists(ctx, "post:"+pidStr).Val(); exists != 0 {
			t.Fatalf("expected post:%s to be deleted after DeleteUserAccount", pidStr)
		}
		if _, err := iso.rdb.ZScore(ctx, "timeline:global", pidStr).Result(); err != redis.Nil {
			t.Fatalf("expected post %s removed from timeline:global, got err=%v", pidStr, err)
		}
	}

	// Verify keeper's cached post and timeline:global entry remain untouched.
	if exists := iso.rdb.Exists(ctx, "post:"+keeperStr).Val(); exists != 1 {
		t.Fatalf("expected keeper post:%s to remain cached", keeperStr)
	}
	if _, err := iso.rdb.ZScore(ctx, "timeline:global", keeperStr).Result(); err != nil {
		t.Fatalf("expected keeper post %s to remain in timeline:global, got err=%v", keeperStr, err)
	}
}

func TestDeleteUserAccountReconcilesCountersAndCaches(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	// Seed:
	// - 300: superadmin
	// - 301: doomed account
	// - 302: follower of 301 & bare-reposter of 301's posts (following_count=2, post_count=5)
	// - 303: followed by 301 & author of surviving target post (follower_count=2)
	// - 304: peer with active BLOCK edge against 301
	_, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, follower_count, following_count, post_count)
		VALUES
			(300, 'sa300',     'sa300',     'sa300@local.test',     'h', 'SA',      'superadmin', 0, 0, 0),
			(301, 'doomed301', 'doomed301', 'doomed301@local.test', 'h', 'Doomed',  'user',       1, 1, 8),
			(302, 'foll302',   'foll302',   'foll302@local.test',   'h', 'Foll302', 'user',       0, 2, 5),
			(303, 'targ303',   'targ303',   'targ303@local.test',   'h', 'Targ303', 'user',       2, 0, 1),
			(304, 'peer304',   'peer304',   'peer304@local.test',   'h', 'Peer304', 'user',       0, 0, 0)
	`)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}

	// Flock edges: 302 follows 301, 301 follows 303, 304 blocks 301.
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
		VALUES
			(302, 301, 'FOLLOW', 1, 1),
			(301, 303, 'FOLLOW', 1, 2),
			(304, 301, 'BLOCK',  1, 3)
	`)
	if err != nil {
		t.Fatalf("seed flock_edges: %v", err)
	}

	const (
		survPostID        int64 = 500001
		doomedPost1ID     int64 = 500011
		doomedPost2ID     int64 = 500012
		doomedReply1ID    int64 = 500021
		doomedReply2ID    int64 = 500022
		doomedDelReplyID  int64 = 500023
		doomedRepostID    int64 = 500024
		doomedQuote1ID    int64 = 500025
		doomedQuote2ID    int64 = 500026
		cascRepost1ID     int64 = 500031
		cascRepost2ID     int64 = 500032
		cascDelRepostID   int64 = 500033
		keeperReposterPID int64 = 500040
	)

	// Surviving post by 303 with pre-existing denormalized counters:
	// like_count=2, bookmark_count=1, reply_count=3 (2 live from 301 + 1 from someone else), repost_count=1, quote_count=2.
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id, like_count, bookmark_count, reply_count, repost_count, quote_count)
		VALUES ($1, 303, 'surviving post', $1, 2, 1, 3, 1, 2)
	`, survPostID)
	if err != nil {
		t.Fatalf("insert surviving post: %v", err)
	}

	// Doomed user's own posts + live replies, soft-deleted reply, bare repost, and quotes targeting survPostID.
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id, in_reply_to_post_id, repost_of_id, quote_of_id, deleted_at)
		VALUES
			($1, 301, 'doomed post 1',  $1, NULL, NULL, NULL, NULL),
			($2, 301, 'doomed post 2',  $2, NULL, NULL, NULL, NULL),
			($3, 301, 'reply 1',        $9, $9,   NULL, NULL, NULL),
			($4, 301, 'reply 2',        $9, $9,   NULL, NULL, NULL),
			($5, 301, 'deleted reply',  $9, $9,   NULL, NULL, NOW()),
			($6, 301, '',               $6, NULL, $9,   NULL, NULL),
			($7, 301, 'quote 1',        $7, NULL, NULL, $9,   NULL),
			($8, 301, 'quote 2',        $8, NULL, NULL, $9,   NULL)
	`, doomedPost1ID, doomedPost2ID, doomedReply1ID, doomedReply2ID, doomedDelReplyID, doomedRepostID, doomedQuote1ID, doomedQuote2ID, survPostID)
	if err != nil {
		t.Fatalf("insert doomed posts: %v", err)
	}

	// 301 liked and bookmarked survPostID.
	if _, err := iso.pool.Exec(ctx, `INSERT INTO likes (user_id, post_id) VALUES (301, $1)`, survPostID); err != nil {
		t.Fatalf("insert like: %v", err)
	}
	if _, err := iso.pool.Exec(ctx, `INSERT INTO bookmarks (user_id, post_id) VALUES (301, $1)`, survPostID); err != nil {
		t.Fatalf("insert bookmark: %v", err)
	}

	// 302 has 2 live bare reposts targeting 301's posts (cascaded on delete), 1 already-soft-deleted bare repost, and 1 normal post.
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id, repost_of_id, deleted_at)
		VALUES
			($1, 302, '',            $1, $5,   NULL),
			($2, 302, '',            $2, $6,   NULL),
			($3, 302, '',            $3, $5,   NOW()),
			($4, 302, '302 own post', $4, NULL, NULL)
	`, cascRepost1ID, cascRepost2ID, cascDelRepostID, keeperReposterPID, doomedPost1ID, doomedPost2ID)
	if err != nil {
		t.Fatalf("insert reposter posts: %v", err)
	}

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	// Populate Redis caches for all affected users, posts, graph sets, and timelines.
	pipe := iso.rdb.Pipeline()
	evictKeys := []string{
		"user:301", "user:302", "user:303", "user:handle:doomed301",
		"post:" + strconv.FormatInt(survPostID, 10),
		"post:" + strconv.FormatInt(doomedPost1ID, 10),
		"post:" + strconv.FormatInt(doomedPost2ID, 10),
		"post:" + strconv.FormatInt(cascRepost1ID, 10),
		"post:" + strconv.FormatInt(cascRepost2ID, 10),
		"flock:following:301", "flock:following:302",
		"flock:followers:301", "flock:followers:303",
		"flock:excluded:301", "flock:excluded:304",
		"timeline:home:302", "timeline:home:warm:302",
		"timeline:user:301", "timeline:user:warm:301",
	}
	for _, k := range evictKeys {
		pipe.Set(ctx, k, "cached", time.Minute)
	}
	for _, pid := range []int64{doomedPost1ID, doomedPost2ID, cascRepost1ID, cascRepost2ID, survPostID} {
		pipe.ZAdd(ctx, "timeline:global", redis.Z{Score: float64(pid), Member: strconv.FormatInt(pid, 10)})
	}
	for _, pid := range []int64{cascRepost1ID, cascRepost2ID, keeperReposterPID} {
		pipe.ZAdd(ctx, "timeline:user:302", redis.Z{Score: float64(pid), Member: strconv.FormatInt(pid, 10)})
	}
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatalf("seed redis caches: %v", err)
	}

	if err := svc.DeleteUserAccount(ctx, 300, 301); err != nil {
		t.Fatalf("DeleteUserAccount: %v", err)
	}

	// Verify surviving users' counters reconciled accurately.
	var foll302Following, foll302Posts int
	if err := iso.pool.QueryRow(ctx, `SELECT following_count, post_count FROM users WHERE id = 302`).Scan(&foll302Following, &foll302Posts); err != nil {
		t.Fatalf("query user 302: %v", err)
	}
	if foll302Following != 1 {
		t.Fatalf("expected user 302 following_count=1, got %d", foll302Following)
	}
	if foll302Posts != 3 {
		t.Fatalf("expected user 302 post_count=3 (decremented by 2 live cascaded reposts), got %d", foll302Posts)
	}

	var targ303Followers int
	if err := iso.pool.QueryRow(ctx, `SELECT follower_count FROM users WHERE id = 303`).Scan(&targ303Followers); err != nil {
		t.Fatalf("query user 303: %v", err)
	}
	if targ303Followers != 1 {
		t.Fatalf("expected user 303 follower_count=1, got %d", targ303Followers)
	}

	// Verify surviving post counters reconciled accurately.
	var likeCnt, bmCnt, replyCnt, repostCnt, quoteCnt int
	if err := iso.pool.QueryRow(ctx, `
		SELECT like_count, bookmark_count, reply_count, repost_count, quote_count
		FROM posts WHERE id = $1
	`, survPostID).Scan(&likeCnt, &bmCnt, &replyCnt, &repostCnt, &quoteCnt); err != nil {
		t.Fatalf("query surviving post: %v", err)
	}
	if likeCnt != 1 || bmCnt != 0 || replyCnt != 1 || repostCnt != 0 || quoteCnt != 0 {
		t.Fatalf("surviving post counters mismatch: got like=%d bm=%d reply=%d repost=%d quote=%d, want 1,0,1,0,0",
			likeCnt, bmCnt, replyCnt, repostCnt, quoteCnt)
	}

	// Verify all affected Redis cache keys were evicted.
	for _, k := range evictKeys {
		if exists := iso.rdb.Exists(ctx, k).Val(); exists != 0 {
			t.Fatalf("expected Redis key %s to be evicted after DeleteUserAccount", k)
		}
	}

	// Verify doomed posts and cascaded bare reposts were removed from timeline:global while survPostID remains.
	for _, pid := range []int64{doomedPost1ID, doomedPost2ID, cascRepost1ID, cascRepost2ID} {
		if _, err := iso.rdb.ZScore(ctx, "timeline:global", strconv.FormatInt(pid, 10)).Result(); err != redis.Nil {
			t.Fatalf("expected post %d removed from timeline:global, got err=%v", pid, err)
		}
	}
	if _, err := iso.rdb.ZScore(ctx, "timeline:global", strconv.FormatInt(survPostID, 10)).Result(); err != nil {
		t.Fatalf("expected surviving post %d to remain in timeline:global, got err=%v", survPostID, err)
	}

	// Verify cascaded bare reposts were removed from timeline:user:302 while 302's own post remains.
	for _, pid := range []int64{cascRepost1ID, cascRepost2ID} {
		if _, err := iso.rdb.ZScore(ctx, "timeline:user:302", strconv.FormatInt(pid, 10)).Result(); err != redis.Nil {
			t.Fatalf("expected cascaded repost %d removed from timeline:user:302, got err=%v", pid, err)
		}
	}
	if _, err := iso.rdb.ZScore(ctx, "timeline:user:302", strconv.FormatInt(keeperReposterPID, 10)).Result(); err != nil {
		t.Fatalf("expected 302's own post %d to remain in timeline:user:302, got err=%v", keeperReposterPID, err)
	}
}

func TestDeleteUserAccountReconcilesV2CascadeCounters(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	_, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES
			(400, 'sa400',     'sa400',     'sa400@local.test',     'h', 'SA',      'superadmin'),
			(401, 'doomed401', 'doomed401', 'doomed401@local.test', 'h', 'Doomed',  'user'),
			(402, 'owner402',  'owner402',  'owner402@local.test',  'h', 'Owner',   'user')
	`)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}

	const (
		pollPostID   int64 = 600001
		survListID   int64 = 600010
		doomedListID int64 = 600011
		survPackID   int64 = 600020
		doomedPackID int64 = 600021
	)

	// Surviving poll owned by 402 with 2 options; doomed user 401 voted on option 0 (vote_count=1).
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id)
		VALUES ($1, 402, 'Poll question?', $1)
	`, pollPostID)
	if err != nil {
		t.Fatalf("insert poll post: %v", err)
	}
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO polls (post_id, expires_at)
		VALUES ($1, NOW() + INTERVAL '2 hours')
	`, pollPostID)
	if err != nil {
		t.Fatalf("insert poll: %v", err)
	}
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO poll_options (poll_id, position, label, vote_count)
		VALUES
			($1, 0, 'Yes', 1),
			($1, 1, 'No',  0)
	`, pollPostID)
	if err != nil {
		t.Fatalf("insert poll_options: %v", err)
	}
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO poll_votes (poll_id, user_id, option_position)
		VALUES ($1, 401, 0)
	`, pollPostID)
	if err != nil {
		t.Fatalf("insert poll_vote: %v", err)
	}

	// Surviving list owned by 402 (member_count=1 with 401 as member) and doomed list owned by 401.
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO lists (id, owner_id, name, member_count)
		VALUES
			($1, 402, 'Surviving List', 1),
			($2, 401, 'Doomed List',    1)
	`, survListID, doomedListID)
	if err != nil {
		t.Fatalf("insert lists: %v", err)
	}
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO list_members (list_id, user_id)
		VALUES
			($1, 401),
			($2, 401)
	`, survListID, doomedListID)
	if err != nil {
		t.Fatalf("insert list_members: %v", err)
	}

	// Surviving starter pack owned by 402 (member_count=1 with 401 as member) and doomed pack owned by 401.
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO starter_packs (id, slug, owner_id, name, member_count)
		VALUES
			($1, 'surv-pack-402',   402, 'Surviving Pack', 1),
			($2, 'doomed-pack-401', 401, 'Doomed Pack',    1)
	`, survPackID, doomedPackID)
	if err != nil {
		t.Fatalf("insert starter_packs: %v", err)
	}
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO starter_pack_members (pack_id, user_id)
		VALUES
			($1, 401),
			($2, 401)
	`, survPackID, doomedPackID)
	if err != nil {
		t.Fatalf("insert starter_pack_members: %v", err)
	}

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	if err := svc.DeleteUserAccount(ctx, 400, 401); err != nil {
		t.Fatalf("DeleteUserAccount: %v", err)
	}

	var opt0Votes, opt1Votes int
	if err := iso.pool.QueryRow(ctx, `
		SELECT vote_count FROM poll_options WHERE poll_id = $1 AND position = 0
	`, pollPostID).Scan(&opt0Votes); err != nil {
		t.Fatalf("query poll option 0: %v", err)
	}
	if err := iso.pool.QueryRow(ctx, `
		SELECT vote_count FROM poll_options WHERE poll_id = $1 AND position = 1
	`, pollPostID).Scan(&opt1Votes); err != nil {
		t.Fatalf("query poll option 1: %v", err)
	}
	if opt0Votes != 0 || opt1Votes != 0 {
		t.Fatalf("expected poll option vote counts (0, 0) after deleting voter, got (%d, %d)", opt0Votes, opt1Votes)
	}

	var listMembers int
	if err := iso.pool.QueryRow(ctx, `SELECT member_count FROM lists WHERE id = $1`, survListID).Scan(&listMembers); err != nil {
		t.Fatalf("query surviving list: %v", err)
	}
	if listMembers != 0 {
		t.Fatalf("expected surviving list member_count=0 after deleting member, got %d", listMembers)
	}

	var packMembers int
	if err := iso.pool.QueryRow(ctx, `SELECT member_count FROM starter_packs WHERE id = $1`, survPackID).Scan(&packMembers); err != nil {
		t.Fatalf("query surviving starter pack: %v", err)
	}
	if packMembers != 0 {
		t.Fatalf("expected surviving starter_pack member_count=0 after deleting member, got %d", packMembers)
	}
}

func TestSuspendAndRestoreUserEvictTimelineAndExploreCaches(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	_, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES
			(450, 'sa450',   'sa450',   'sa450@local.test',   'h', 'SA',     'superadmin'),
			(451, 'susp451', 'susp451', 'susp451@local.test', 'h', 'Susp',   'user'),
			(452, 'keep452', 'keep452', 'keep452@local.test', 'h', 'Keeper', 'user')
	`)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}

	const (
		suspPostCount       = 505
		baseSuspPID   int64 = 700000
		keeperPID     int64 = 799999
	)
	for i := 0; i < suspPostCount; i++ {
		pid := baseSuspPID + int64(i)
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id)
			VALUES ($1, 451, 'suspended author post', $1)
		`, pid); err != nil {
			t.Fatalf("insert susp post %d: %v", pid, err)
		}
	}
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id)
		VALUES ($1, 452, 'keeper post', $1)
	`, keeperPID); err != nil {
		t.Fatalf("insert keeper post: %v", err)
	}

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	// Warm Redis caches prior to suspension.
	pipe := iso.rdb.Pipeline()
	pipe.Set(ctx, "user:451", `{"id":451}`, time.Minute)
	pipe.Set(ctx, "timeline:global:warm", "1", time.Minute)
	pipe.Set(ctx, "timeline:user:451", "cached", time.Minute)
	pipe.Set(ctx, "timeline:user:warm:451", "1", time.Minute)
	pipe.Set(ctx, "explore:active_tags", `[{"tag":"go","post_count":1}]`, time.Minute)
	for i := 0; i < suspPostCount; i++ {
		pid := baseSuspPID + int64(i)
		pipe.ZAdd(ctx, "timeline:global", redis.Z{Score: float64(pid), Member: strconv.FormatInt(pid, 10)})
	}
	keeperStr := strconv.FormatInt(keeperPID, 10)
	pipe.ZAdd(ctx, "timeline:global", redis.Z{Score: float64(keeperPID), Member: keeperStr})
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatalf("seed redis caches: %v", err)
	}

	if err := svc.SuspendUser(ctx, 450, 451); err != nil {
		t.Fatalf("SuspendUser: %v", err)
	}

	// Verify all 505 suspended posts removed from timeline:global while keeper post remains.
	for i := 0; i < suspPostCount; i++ {
		pidStr := strconv.FormatInt(baseSuspPID+int64(i), 10)
		if _, err := iso.rdb.ZScore(ctx, "timeline:global", pidStr).Result(); err != redis.Nil {
			t.Fatalf("expected suspended post %s removed from timeline:global, got err=%v", pidStr, err)
		}
	}
	if _, err := iso.rdb.ZScore(ctx, "timeline:global", keeperStr).Result(); err != nil {
		t.Fatalf("expected keeper post %s to remain in timeline:global, got err=%v", keeperStr, err)
	}

	for _, k := range []string{"user:451", "timeline:global:warm", "timeline:user:451", "timeline:user:warm:451", "explore:active_tags"} {
		if exists := iso.rdb.Exists(ctx, k).Val(); exists != 0 {
			t.Fatalf("expected Redis key %s deleted on SuspendUser", k)
		}
	}

	// Re-warm keys, then restore user and verify warm + active_tags + user caches are invalidated.
	pipe = iso.rdb.Pipeline()
	pipe.Set(ctx, "user:451", `{"id":451,"suspended_at":"2026-01-01T00:00:00Z"}`, time.Minute)
	pipe.Set(ctx, "timeline:global:warm", "1", time.Minute)
	pipe.Set(ctx, "timeline:user:warm:451", "1", time.Minute)
	pipe.Set(ctx, "explore:active_tags", `[]`, time.Minute)
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatalf("re-seed redis caches before restore: %v", err)
	}

	if err := svc.RestoreUser(ctx, 451); err != nil {
		t.Fatalf("RestoreUser: %v", err)
	}

	for _, k := range []string{"user:451", "timeline:global:warm", "timeline:user:warm:451", "explore:active_tags"} {
		if exists := iso.rdb.Exists(ctx, k).Val(); exists != 0 {
			t.Fatalf("expected Redis key %s deleted on RestoreUser", k)
		}
	}
}

func TestCreateReportEnforcesPrivatePostVisibility(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	// Seed users:
	// - 600: protected author (is_protected=true)
	// - 601: unapproved outsider
	// - 602: approved follower of 600
	// - 603: public author who blocks 604
	// - 604: blocked user
	// - 605: user who blocks 603 (reverse block)
	// - 606: suspended author
	_, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, is_protected, suspended_at)
		VALUES
			(600, 'prot600', 'prot600', 'prot600@local.test', 'h', 'Protected', 'user', TRUE,  NULL),
			(601, 'out601',  'out601',  'out601@local.test',  'h', 'Outsider',  'user', FALSE, NULL),
			(602, 'foll602', 'foll602', 'foll602@local.test', 'h', 'Follower',  'user', FALSE, NULL),
			(603, 'pub603',  'pub603',  'pub603@local.test',  'h', 'Public',    'user', FALSE, NULL),
			(604, 'blk604',  'blk604',  'blk604@local.test',  'h', 'Blocked',   'user', FALSE, NULL),
			(605, 'rblk605', 'rblk605', 'rblk605@local.test', 'h', 'RevBlock',  'user', FALSE, NULL),
			(606, 'susp606', 'susp606', 'susp606@local.test', 'h', 'Suspended', 'user', FALSE, NOW())
	`)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}

	const (
		protPostID int64 = 800001
		pubPostID  int64 = 800002
		suspPostID int64 = 800003
	)
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id)
		VALUES
			($1, 600, 'TOP_SECRET_PROTECTED_BODY', $1),
			($2, 603, 'PUBLIC_AUTHOR_BODY',        $2),
			($3, 606, 'SUSPENDED_AUTHOR_BODY',     $3)
	`, protPostID, pubPostID, suspPostID)
	if err != nil {
		t.Fatalf("seed posts: %v", err)
	}

	// Graph edges:
	// - 602 actively follows 600 (state=1)
	// - 601 has a removed follow edge to 600 (state=0) — must still be denied!
	// - 603 blocks 604 (state=1)
	// - 605 blocks 603 (state=1)
	// - 602 actively follows suspended user 606 (state=1) — suspended must still be denied!
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
		VALUES
			(602, 600, 'FOLLOW', 1, 1),
			(601, 600, 'FOLLOW', 0, 2),
			(603, 604, 'BLOCK',  1, 3),
			(605, 603, 'BLOCK',  1, 4),
			(602, 606, 'FOLLOW', 1, 5)
	`)
	if err != nil {
		t.Fatalf("seed flock_edges: %v", err)
	}

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 1. Unapproved outsider (even with state=0 follow) CANNOT report protected post or read its target_post_body.
	protPID := protPostID
	if rep, err := svc.CreateReport(ctx, 601, model.CreateReportRequest{
		TargetPostID: &protPID,
		Reason:       "other",
		Details:      "probe protected post",
	}); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) || rep != nil {
		t.Fatalf("expected 404 NOT_FOUND for unapproved outsider on protected post, got rep=%+v err=%v", rep, err)
	}
	// Also verify mismatched target_user_handle still yields uniform 404 (no author-existence oracle).
	if rep, err := svc.CreateReport(ctx, 601, model.CreateReportRequest{
		TargetPostID:     &protPID,
		TargetUserHandle: "pub603",
		Reason:           "other",
	}); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) || rep != nil {
		t.Fatalf("expected uniform 404 NOT_FOUND on protected post with wrong handle, got rep=%+v err=%v", rep, err)
	}

	// 2. Approved follower CAN report protected post and receives the hydrated report.
	rep, err := svc.CreateReport(ctx, 602, model.CreateReportRequest{
		TargetPostID: &protPID,
		Reason:       "harassment",
		Details:      "approved follower report",
	})
	if err != nil {
		t.Fatalf("approved follower CreateReport failed: %v", err)
	}
	if rep.TargetPostBody != "TOP_SECRET_PROTECTED_BODY" {
		t.Fatalf("expected approved follower report body hydrated, got %q", rep.TargetPostBody)
	}

	// 3. Protected author CAN report their own post.
	if _, err := svc.CreateReport(ctx, 600, model.CreateReportRequest{
		TargetPostID: &protPID,
		Reason:       "other",
	}); err != nil {
		t.Fatalf("author self-report failed: %v", err)
	}

	// 4. Bidirectional BLOCK: neither author-blocks-reporter (603->604) nor reporter-blocks-author (605->603) can report.
	pubPID := pubPostID
	for _, blockedReporter := range []int64{604, 605} {
		if r, err := svc.CreateReport(ctx, blockedReporter, model.CreateReportRequest{
			TargetPostID: &pubPID,
			Reason:       "spam",
		}); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) || r != nil {
			t.Fatalf("expected 404 NOT_FOUND for blocked reporter %d, got rep=%+v err=%v", blockedReporter, r, err)
		}
	}

	// 5. Suspended author's post CANNOT be reported, even by a follower.
	suspPID := suspPostID
	if r, err := svc.CreateReport(ctx, 602, model.CreateReportRequest{
		TargetPostID: &suspPID,
		Reason:       "spam",
	}); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) || r != nil {
		t.Fatalf("expected 404 NOT_FOUND for suspended author post, got rep=%+v err=%v", r, err)
	}
}

func TestDeleteUserAccountConcurrentEPQAndLockOrdering(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	// Superadmin (id=700).
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES (700, 'sa700', 'sa700', 'sa700@local.test', 'h', 'SA', 'superadmin')
	`); err != nil {
		t.Fatalf("seed superadmin: %v", err)
	}

	// Run multiple rounds racing DeleteUserAccount against concurrent Flock Unfollow
	// (with followerID < targetID, which previously AB-BA deadlocked on users locks)
	// AND concurrent Unlike, Unbookmark, and bare-repost Unrepost (which previously
	// double-decremented surviving counters under Read Committed EPQ).
	const rounds = 10
	for round := 0; round < rounds; round++ {
		base := int64(710 + round*10)
		// Deliberately place followerID & followeeID & reposterID < doomedID to stress AB-BA user lock order!
		followeeID := base + 1
		followerID := base + 2
		reposterID := base + 3
		doomedID := base + 5

		survPostID := int64(900000 + round*100 + 1)
		doomedPostID := int64(900000 + round*100 + 2)
		cascRepostID := int64(900000 + round*100 + 3)

		hFe := "u_fe_" + strconv.Itoa(round)
		hFl := "u_fl_" + strconv.Itoa(round)
		hRp := "u_rp_" + strconv.Itoa(round)
		hDm := "u_dm_" + strconv.Itoa(round)

		_, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, follower_count, following_count, post_count)
			VALUES
				($1, $5, $5, $9,  'h', 'Followee', 'user', 2, 0, 1),
				($2, $6, $6, $10, 'h', 'Follower', 'user', 0, 2, 0),
				($3, $7, $7, $11, 'h', 'Reposter', 'user', 0, 0, 3),
				($4, $8, $8, $12, 'h', 'Doomed',   'user', 1, 1, 1)
		`,
			followeeID, followerID, reposterID, doomedID,
			hFe, hFl, hRp, hDm,
			hFe+"@local.test", hFl+"@local.test", hRp+"@local.test", hDm+"@local.test",
		)
		if err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		_, err = iso.pool.Exec(ctx, `
			INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
			VALUES
				($1, $2, 'FOLLOW', 1, 1),
				($2, $3, 'FOLLOW', 1, 2)
		`, followerID, doomedID, followeeID)
		if err != nil {
			t.Fatalf("round %d seed flock_edges: %v", round, err)
		}

		// Surviving post starts with like_count=2, bookmark_count=2 (1 from doomedID + 1 from someone else).
		_, err = iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, like_count, bookmark_count)
			VALUES ($1, $2, 'surviving post', $1, 2, 2)
		`, survPostID, followeeID)
		if err != nil {
			t.Fatalf("round %d seed surviving post: %v", round, err)
		}
		_, err = iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id)
			VALUES ($1, $2, 'doomed post', $1)
		`, doomedPostID, doomedID)
		if err != nil {
			t.Fatalf("round %d seed doomed post: %v", round, err)
		}
		_, err = iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, repost_of_id)
			VALUES ($1, $2, '', $1, $3)
		`, cascRepostID, reposterID, doomedPostID)
		if err != nil {
			t.Fatalf("round %d seed cascaded repost: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `INSERT INTO likes (user_id, post_id) VALUES ($1, $2)`, doomedID, survPostID); err != nil {
			t.Fatalf("round %d seed like: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `INSERT INTO bookmarks (user_id, post_id) VALUES ($1, $2)`, doomedID, survPostID); err != nil {
			t.Fatalf("round %d seed bookmark: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 5)

		// Goroutine 1: DeleteUserAccount
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if delErr := svc.DeleteUserAccount(ctx, 700, doomedID); delErr != nil {
				errCh <- delErr
			}
		}()

		// Goroutine 2: Concurrent Flock.Unfollow(followerID, doomedID) locking users in id ASC order
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			tx, txErr := iso.pool.Begin(ctx)
			if txErr != nil {
				errCh <- txErr
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			rows, qErr := tx.Query(ctx, `SELECT id FROM users WHERE id = ANY($1::bigint[]) ORDER BY id ASC FOR UPDATE`, []int64{followerID, doomedID})
			if qErr != nil {
				errCh <- qErr
				return
			}
			locked := 0
			for rows.Next() {
				var id int64
				_ = rows.Scan(&id)
				locked++
			}
			rows.Close()
			if locked < 2 {
				return // doomedID already deleted cleanly
			}
			tag, uErr := tx.Exec(ctx, `
				UPDATE flock_edges SET state = 0, updated_at = NOW()
				WHERE source_id = $1 AND edge_type = 'FOLLOW' AND destination_id = $2 AND state = 1
			`, followerID, doomedID)
			if uErr != nil {
				errCh <- uErr
				return
			}
			if tag.RowsAffected() > 0 {
				if _, uErr := tx.Exec(ctx, `UPDATE users SET following_count = GREATEST(following_count - 1, 0) WHERE id = $1`, followerID); uErr != nil {
					errCh <- uErr
					return
				}
				if _, uErr := tx.Exec(ctx, `UPDATE users SET follower_count = GREATEST(follower_count - 1, 0) WHERE id = $1`, doomedID); uErr != nil {
					errCh <- uErr
					return
				}
			}
			if cErr := tx.Commit(ctx); cErr != nil {
				errCh <- cErr
			}
		}()

		// Goroutine 3: Concurrent Unlike(doomedID, survPostID) obeying Tier 1 posts -> Tier 2 likes
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			tx, txErr := iso.pool.Begin(ctx)
			if txErr != nil {
				errCh <- txErr
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var lockedPID int64
			if lErr := tx.QueryRow(ctx, `SELECT id FROM posts WHERE id = $1 FOR NO KEY UPDATE`, survPostID).Scan(&lockedPID); lErr != nil {
				errCh <- lErr
				return
			}
			tag, dErr := tx.Exec(ctx, `DELETE FROM likes WHERE user_id = $1 AND post_id = $2`, doomedID, survPostID)
			if dErr != nil {
				errCh <- dErr
				return
			}
			if tag.RowsAffected() > 0 {
				if _, uErr := tx.Exec(ctx, `UPDATE posts SET like_count = GREATEST(like_count - 1, 0) WHERE id = $1`, survPostID); uErr != nil {
					errCh <- uErr
					return
				}
			}
			if cErr := tx.Commit(ctx); cErr != nil {
				errCh <- cErr
			}
		}()

		// Goroutine 4: Concurrent Unbookmark(doomedID, survPostID) obeying Tier 1 posts -> Tier 2 bookmarks
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			tx, txErr := iso.pool.Begin(ctx)
			if txErr != nil {
				errCh <- txErr
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var lockedPID int64
			if lErr := tx.QueryRow(ctx, `SELECT id FROM posts WHERE id = $1 FOR NO KEY UPDATE`, survPostID).Scan(&lockedPID); lErr != nil {
				errCh <- lErr
				return
			}
			tag, dErr := tx.Exec(ctx, `DELETE FROM bookmarks WHERE user_id = $1 AND post_id = $2`, doomedID, survPostID)
			if dErr != nil {
				errCh <- dErr
				return
			}
			if tag.RowsAffected() > 0 {
				if _, uErr := tx.Exec(ctx, `UPDATE posts SET bookmark_count = GREATEST(bookmark_count - 1, 0) WHERE id = $1`, survPostID); uErr != nil {
					errCh <- uErr
					return
				}
			}
			if cErr := tx.Commit(ctx); cErr != nil {
				errCh <- cErr
			}
		}()

		// Goroutine 5: Concurrent Unrepost(reposterID, cascRepostID) locking posts -> users
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			tx, txErr := iso.pool.Begin(ctx)
			if txErr != nil {
				errCh <- txErr
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			tag, uErr := tx.Exec(ctx, `UPDATE posts SET deleted_at = NOW() WHERE id = $1 AND deleted_at IS NULL`, cascRepostID)
			if uErr != nil {
				errCh <- uErr
				return
			}
			if tag.RowsAffected() > 0 {
				if _, uErr := tx.Exec(ctx, `UPDATE users SET post_count = GREATEST(post_count - 1, 0) WHERE id = $1`, reposterID); uErr != nil {
					errCh <- uErr
					return
				}
			}
			if cErr := tx.Commit(ctx); cErr != nil {
				errCh <- cErr
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error (deadlock or failure): %v", round, gErr)
		}

		// Verify EVERY surviving counter was decremented EXACTLY ONCE (never double-decremented!).
		var follFollowing, followeeFollowers, reposterPosts int
		if err := iso.pool.QueryRow(ctx, `SELECT following_count FROM users WHERE id = $1`, followerID).Scan(&follFollowing); err != nil {
			t.Fatalf("round %d query follower: %v", round, err)
		}
		if err := iso.pool.QueryRow(ctx, `SELECT follower_count FROM users WHERE id = $1`, followeeID).Scan(&followeeFollowers); err != nil {
			t.Fatalf("round %d query followee: %v", round, err)
		}
		if err := iso.pool.QueryRow(ctx, `SELECT post_count FROM users WHERE id = $1`, reposterID).Scan(&reposterPosts); err != nil {
			t.Fatalf("round %d query reposter: %v", round, err)
		}
		var likeCnt, bmCnt int
		if err := iso.pool.QueryRow(ctx, `SELECT like_count, bookmark_count FROM posts WHERE id = $1`, survPostID).Scan(&likeCnt, &bmCnt); err != nil {
			t.Fatalf("round %d query surviving post: %v", round, err)
		}

		if follFollowing != 1 {
			t.Fatalf("round %d follower following_count = %d, want 1 (EPQ double-decrement!)", round, follFollowing)
		}
		if followeeFollowers != 1 {
			t.Fatalf("round %d followee follower_count = %d, want 1", round, followeeFollowers)
		}
		if reposterPosts != 2 {
			t.Fatalf("round %d reposter post_count = %d, want 2 (EPQ double-decrement!)", round, reposterPosts)
		}
		if likeCnt != 1 {
			t.Fatalf("round %d surviving post like_count = %d, want 1 (EPQ double-decrement!)", round, likeCnt)
		}
		if bmCnt != 1 {
			t.Fatalf("round %d surviving post bookmark_count = %d, want 1 (EPQ double-decrement!)", round, bmCnt)
		}
	}
}

func TestDeleteUserAccountConcurrentPostsGlobalLockOrder(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	// Use an isolated Redis DB index for views:dirty so FlushViews never collides
	// with parallel tests in other packages sharing Redis DB 0.
	rdbOpts := *iso.rdb.Options()
	rdbOpts.DB = 14
	testRDB := redis.NewClient(&rdbOpts)
	if err := testRDB.FlushDB(ctx).Err(); err != nil {
		t.Fatalf("flush isolated test redis db: %v", err)
	}
	t.Cleanup(func() {
		_ = testRDB.FlushDB(context.Background()).Err()
		_ = testRDB.Close()
	})

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(testRDB)

	sf, err := snowflake.New(2, 22)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}
	tpSvc := tweetypie.New(
		iso.pool,
		testRDB,
		sf,
		&config.Config{PostMaxChars: 256, MaxMediaPerPost: 4},
		nil,
		nil,
		nil,
		nil,
		nil,
	)
	engSvc := engagement.New(iso.pool, testRDB, nil, nil)

	// Superadmin (id=800).
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES (800, 'sa800', 'sa800', 'sa800@local.test', 'h', 'SA', 'superadmin')
	`); err != nil {
		t.Fatalf("seed superadmin: %v", err)
	}

	// Each round sets up the exact overlapping post ID layout that previously caused
	// posts.id ASC inversions in DeleteUserAccount AND posts<->users inversions in CreatePost:
	//   survLowID    (base+100) — surviving post replied-to & quoted by doomedChildID (500) and liked by doomed
	//   doomedRootID (base+200) — doomed's root post reposted by cascRepostID (300) and targeted by concurrent CreatePost
	//   cascRepostID (base+300) — reposter's bare repost of doomedRootID (200), ID < survHighID (700)
	//   doomedChildID(base+500) — doomed's reply+quote targeting survLowID (100), ID > survLowID (100)
	//   survHighID   (base+700) — surviving post liked & bookmarked by doomed, ID > cascRepostID (300)
	const rounds = 12
	for round := 0; round < rounds; round++ {
		baseUID := int64(810 + round*10)
		// Surviving users have IDs < doomedID to stress users.id ASC ordering as well.
		survivorID := baseUID + 1
		reposterID := baseUID + 2
		writerID := baseUID + 3
		doomedID := baseUID + 5

		basePID := int64(1100000 + round*1000)
		survLowID := basePID + 100
		doomedRootID := basePID + 200
		cascRepostID := basePID + 300
		doomedChildID := basePID + 500
		survHighID := basePID + 700

		hSurv := fmt.Sprintf("gl_sv_%d", round)
		hRep := fmt.Sprintf("gl_rp_%d", round)
		hWrt := fmt.Sprintf("gl_wr_%d", round)
		hDoom := fmt.Sprintf("gl_dm_%d", round)

		_, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, follower_count, following_count, post_count)
			VALUES
				($1, $5, $5, $9,  'h', 'Survivor', 'user', 0, 0, 2),
				($2, $6, $6, $10, 'h', 'Reposter', 'user', 0, 1, 3),
				($3, $7, $7, $11, 'h', 'Writer',   'user', 0, 1, 0),
				($4, $8, $8, $12, 'h', 'Doomed',   'user', 2, 0, 2)
		`,
			survivorID, reposterID, writerID, doomedID,
			hSurv, hRep, hWrt, hDoom,
			hSurv+"@local.test", hRep+"@local.test", hWrt+"@local.test", hDoom+"@local.test",
		)
		if err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		// Both reposter and writer follow doomed so DeleteUserAccount locks users {reposter, writer, doomed}.
		_, err = iso.pool.Exec(ctx, `
			INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
			VALUES
				($1, $3, 'FOLLOW', 1, 1),
				($2, $3, 'FOLLOW', 1, 2)
		`, reposterID, writerID, doomedID)
		if err != nil {
			t.Fatalf("round %d seed flock_edges: %v", round, err)
		}

		// Seed overlapping posts with exact initial denormalized counters.
		// survLowID: like_count=1 (doomed), reply_count=2 (doomedChildID + 1 other), quote_count=2 (doomedChildID + 1 other).
		// survHighID: like_count=2 (doomed + 1 other), bookmark_count=2 (doomed + 1 other).
		_, err = iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, like_count, bookmark_count, reply_count, repost_count, quote_count)
			VALUES
				($1, $3, 'surviving low',  $1, 1, 0, 2, 0, 2),
				($2, $3, 'surviving high', $2, 2, 2, 0, 0, 0)
		`, survLowID, survHighID, survivorID)
		if err != nil {
			t.Fatalf("round %d seed surviving posts: %v", round, err)
		}
		_, err = iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, repost_count)
			VALUES ($1, $2, 'doomed root', $1, 1)
		`, doomedRootID, doomedID)
		if err != nil {
			t.Fatalf("round %d seed doomed root: %v", round, err)
		}
		_, err = iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, in_reply_to_post_id, in_reply_to_user_id, quote_of_id)
			VALUES ($1, $2, 'doomed child reply+quote', $3, $3, $4, $3)
		`, doomedChildID, doomedID, survLowID, survivorID)
		if err != nil {
			t.Fatalf("round %d seed doomed child: %v", round, err)
		}
		_, err = iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, repost_of_id)
			VALUES ($1, $2, '', $1, $3)
		`, cascRepostID, reposterID, doomedRootID)
		if err != nil {
			t.Fatalf("round %d seed cascaded repost: %v", round, err)
		}

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO likes (user_id, post_id) VALUES ($1, $2), ($1, $3)
		`, doomedID, survLowID, survHighID); err != nil {
			t.Fatalf("round %d seed likes: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO bookmarks (user_id, post_id) VALUES ($1, $2)
		`, doomedID, survHighID); err != nil {
			t.Fatalf("round %d seed bookmark: %v", round, err)
		}

		// Queue pending view deltas for all 5 overlapping posts so FlushViews locks [100,200,300,500,700] in id ASC order.
		pipe := testRDB.Pipeline()
		for _, pid := range []int64{survLowID, doomedRootID, cascRepostID, doomedChildID, survHighID} {
			pipe.HIncrBy(ctx, tweetypie.ViewsDirtyKey, strconv.FormatInt(pid, 10), 5)
		}
		if _, err := pipe.Exec(ctx); err != nil {
			t.Fatalf("round %d seed views:dirty: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 6)
		var writerCreated atomic.Bool

		// 1. DeleteUserAccount(doomedID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if delErr := svc.DeleteUserAccount(ctx, 800, doomedID); delErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount: %w", delErr)
			}
		}()

		// 2. Concurrent DeletePost(doomedID, doomedChildID) — locks survLowID (100) -> doomedChildID (500) -> users(doomed)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := tpSvc.DeletePost(ctx, doomedID, doomedChildID); dErr != nil && !isAppErr(dErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("DeletePost: %w", dErr)
			}
		}()

		// 3. Concurrent Unrepost(reposterID, doomedRootID) — locks doomedRootID (200) -> cascRepostID (300) -> users(reposter)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if uErr := tpSvc.Unrepost(ctx, reposterID, doomedRootID); uErr != nil {
				errCh <- fmt.Errorf("Unrepost: %w", uErr)
			}
		}()

		// 4. Concurrent CreatePost(writerID, reply to doomedRootID (200) + quote survLowID (100))
		//    Locks survLowID (100) -> doomedRootID (200) FOR NO KEY UPDATE BEFORE INSERT INTO posts!
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			replyTarget := doomedRootID
			quoteTarget := survLowID
			_, cErr := tpSvc.CreatePost(ctx, writerID, tweetypie.CreatePostInput{
				Body:            fmt.Sprintf("concurrent reply+quote round %d", round),
				InReplyToPostID: &replyTarget,
				QuoteOfID:       &quoteTarget,
			})
			if cErr == nil {
				writerCreated.Store(true)
			} else if !isAppErr(cErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("CreatePost: %w", cErr)
			}
		}()

		// 5. Concurrent FlushViews locking [100, 200, 300, 500, 700] in id ASC order.
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, fErr := engSvc.FlushViews(ctx); fErr != nil {
				errCh <- fmt.Errorf("FlushViews: %w", fErr)
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error (deadlock or failure): %v", round, gErr)
		}

		// Verify doomed user and all doomed/cascaded posts are gone.
		var remainingDoomed int
		if err := iso.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM posts WHERE id = ANY($1::bigint[])
		`, []int64{doomedRootID, doomedChildID, cascRepostID}).Scan(&remainingDoomed); err != nil {
			t.Fatalf("round %d query doomed posts: %v", round, err)
		}
		if remainingDoomed != 0 {
			t.Fatalf("round %d expected 0 doomed/cascaded posts remaining, got %d", round, remainingDoomed)
		}

		// Verify exact counter integrity on survLowID.
		var lowLikes, lowReplies, lowQuotes int
		var lowViews int64
		if err := iso.pool.QueryRow(ctx, `
			SELECT like_count, reply_count, quote_count, view_count FROM posts WHERE id = $1
		`, survLowID).Scan(&lowLikes, &lowReplies, &lowQuotes, &lowViews); err != nil {
			t.Fatalf("round %d query survLowID: %v", round, err)
		}
		wantLowQuotes := 1
		if writerCreated.Load() {
			wantLowQuotes = 2
		}
		if lowLikes != 0 || lowReplies != 1 || lowQuotes != wantLowQuotes || lowViews != 5 {
			t.Fatalf("round %d survLowID counters = (like=%d reply=%d quote=%d view=%d), want (0, 1, %d, 5)",
				round, lowLikes, lowReplies, lowQuotes, lowViews, wantLowQuotes)
		}

		// Verify exact counter integrity on survHighID.
		var highLikes, highBMs int
		var highViews int64
		if err := iso.pool.QueryRow(ctx, `
			SELECT like_count, bookmark_count, view_count FROM posts WHERE id = $1
		`, survHighID).Scan(&highLikes, &highBMs, &highViews); err != nil {
			t.Fatalf("round %d query survHighID: %v", round, err)
		}
		if highLikes != 1 || highBMs != 1 || highViews != 5 {
			t.Fatalf("round %d survHighID counters = (like=%d bm=%d view=%d), want (1, 1, 5)",
				round, highLikes, highBMs, highViews)
		}

		// Verify exact counter integrity on reposter and writer.
		var repFollowing, repPosts int
		if err := iso.pool.QueryRow(ctx, `SELECT following_count, post_count FROM users WHERE id = $1`, reposterID).Scan(&repFollowing, &repPosts); err != nil {
			t.Fatalf("round %d query reposter: %v", round, err)
		}
		if repFollowing != 0 || repPosts != 2 {
			t.Fatalf("round %d reposter counters = (following=%d post=%d), want (0, 2)", round, repFollowing, repPosts)
		}

		var wrtFollowing, wrtPosts int
		if err := iso.pool.QueryRow(ctx, `SELECT following_count, post_count FROM users WHERE id = $1`, writerID).Scan(&wrtFollowing, &wrtPosts); err != nil {
			t.Fatalf("round %d query writer: %v", round, err)
		}
		wantWrtPosts := 0
		if writerCreated.Load() {
			wantWrtPosts = 1
		}
		if wrtFollowing != 0 || wrtPosts != wantWrtPosts {
			t.Fatalf("round %d writer counters = (following=%d post=%d), want (0, %d)", round, wrtFollowing, wrtPosts, wantWrtPosts)
		}
	}
}

func isPGCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

// TestDeleteUserAccountConcurrentEngagementOnOwnedPosts is a regression test for Pass 3 Finding 1:
// racing DeleteUserAccount against Unlike, Unbookmark, and ClearBookmarks on targetID's own posts
// must never AB-BA deadlock (40P01) on posts <-> likes/bookmarks and must keep surviving counters exact.
func TestDeleteUserAccountConcurrentEngagementOnOwnedPosts(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)
	engSvc := engagement.New(iso.pool, iso.rdb, nil, nil)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES (900, 'sa900', 'sa900', 'sa900@local.test', 'h', 'SA', 'superadmin')
	`); err != nil {
		t.Fatalf("seed superadmin: %v", err)
	}

	const rounds = 12
	for round := 0; round < rounds; round++ {
		baseUID := int64(910 + round*10)
		bobID := baseUID + 1
		carolID := baseUID + 2
		doomedID := baseUID + 5

		basePID := int64(2100000 + round*100)
		doomedPost1 := basePID + 10
		survPost := basePID + 20
		doomedPost2 := basePID + 30

		hBob := fmt.Sprintf("f1_bob_%d", round)
		hCarol := fmt.Sprintf("f1_carol_%d", round)
		hDoomed := fmt.Sprintf("f1_doomed_%d", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
			VALUES
				($1, $4, $4, $7, 'h', 'Bob',    'user'),
				($2, $5, $5, $8, 'h', 'Carol',  'user'),
				($3, $6, $6, $9, 'h', 'Doomed', 'user')
		`, bobID, carolID, doomedID, hBob, hCarol, hDoomed,
			hBob+"@local.test", hCarol+"@local.test", hDoomed+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		// Interleave post IDs (doomed1 < surv < doomed2) so ClearBookmarks spans both doomed and surviving posts.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, like_count, bookmark_count)
			VALUES
				($1, $4, 'doomed post 1',  $1, 1, 2),
				($2, $5, 'surviving post', $2, 0, 2),
				($3, $4, 'doomed post 2',  $3, 1, 2)
		`, doomedPost1, survPost, doomedPost2, doomedID, bobID); err != nil {
			t.Fatalf("round %d seed posts: %v", round, err)
		}

		// Bob liked & bookmarked doomed posts; Carol bookmarked doomedPost1, survPost, and doomedPost2.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO likes (user_id, post_id)
			VALUES ($1, $2), ($1, $3)
		`, bobID, doomedPost1, doomedPost2); err != nil {
			t.Fatalf("round %d seed likes: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO bookmarks (user_id, post_id)
			VALUES ($1, $3), ($1, $5), ($2, $3), ($2, $4), ($2, $5)
		`, bobID, carolID, doomedPost1, survPost, doomedPost2); err != nil {
			t.Fatalf("round %d seed bookmarks: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 5)

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 900, doomedID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount: %w", dErr)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, _, uErr := engSvc.Unlike(ctx, bobID, doomedPost1); uErr != nil && !isAppErr(uErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("Unlike: %w", uErr)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, _, uErr := engSvc.Unbookmark(ctx, bobID, doomedPost2); uErr != nil && !isAppErr(uErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("Unbookmark: %w", uErr)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if cErr := engSvc.ClearBookmarks(ctx, carolID); cErr != nil {
				errCh <- fmt.Errorf("ClearBookmarks: %w", cErr)
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error: %v", round, gErr)
		}

		// Verify surviving post bookmark_count decremented exactly once (2 -> 1) by Carol's ClearBookmarks.
		var survBMCount int
		if err := iso.pool.QueryRow(ctx, `SELECT bookmark_count FROM posts WHERE id = $1`, survPost).Scan(&survBMCount); err != nil {
			t.Fatalf("round %d query survPost: %v", round, err)
		}
		if survBMCount != 1 {
			t.Fatalf("round %d survPost bookmark_count = %d, want 1", round, survBMCount)
		}

		var remaining int
		if err := iso.pool.QueryRow(ctx, `
			SELECT
				(SELECT COUNT(*) FROM likes WHERE post_id = ANY($1::bigint[]) OR user_id = $2)
				+ (SELECT COUNT(*) FROM bookmarks WHERE post_id = ANY($1::bigint[]) OR user_id = $2)
				+ (SELECT COUNT(*) FROM posts WHERE author_id = $2)
		`, []int64{doomedPost1, doomedPost2}, doomedID).Scan(&remaining); err != nil {
			t.Fatalf("round %d check cleanup: %v", round, err)
		}
		if remaining != 0 {
			t.Fatalf("round %d expected 0 leftover doomed likes/bookmarks/posts, got %d", round, remaining)
		}
	}
}

// TestDeleteUserAccountConcurrentReferencingPostMutations is a regression test for Pass 3 Finding 2:
// racing DeleteUserAccount against CreatePost, EditPost (mentioning targetID), and Repost on other
// users' posts that reference targetID or targetID's live/soft-deleted posts must never AB-BA deadlock
// (40P01) on users <-> posts and must cleanly NULL out ON DELETE SET NULL FKs.
func TestDeleteUserAccountConcurrentReferencingPostMutations(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	sf, err := snowflake.New(3, 23)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}
	cfg := &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}
	userSvc := gizmoduck.New(iso.pool, iso.rdb, sf, cfg)
	tpSvc := tweetypie.New(iso.pool, iso.rdb, sf, cfg, userSvc, nil, nil, nil, nil)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES (1100, 'sa1100', 'sa1100', 'sa1100@local.test', 'h', 'SA', 'superadmin')
	`); err != nil {
		t.Fatalf("seed superadmin: %v", err)
	}

	const rounds = 12
	for round := 0; round < rounds; round++ {
		baseUID := int64(1110 + round*10)
		// Place bobID < doomedID to stress users(id ASC) alongside referencing posts.
		bobID := baseUID + 1
		doomedID := baseUID + 5

		basePID := int64(2200000 + round*100)
		doomedLivePID := basePID + 10
		doomedSoftDelPID := basePID + 20
		bobReplyPID := basePID + 30
		bobQuotePID := basePID + 40
		bobSoftRefPID := basePID + 50
		bobSoftRepostPID := basePID + 60

		hBob := fmt.Sprintf("f2_bob_%d", round)
		hDoomed := fmt.Sprintf("f2_doomed_%d", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, follower_count, following_count, post_count)
			VALUES
				($1, $3, $3, $5, 'h', 'Bob',    'user', 0, 1, 2),
				($2, $4, $4, $6, 'h', 'Doomed', 'user', 1, 0, 1)
		`, bobID, doomedID, hBob, hDoomed, hBob+"@local.test", hDoomed+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		// Bob follows Doomed so DeleteUserAccount locks both users(bob) and users(doomed) in Tier 5.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
			VALUES ($1, $2, 'FOLLOW', 1, 1)
		`, bobID, doomedID); err != nil {
			t.Fatalf("round %d seed follow: %v", round, err)
		}

		// Doomed has 1 live post and 1 already-soft-deleted post.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, deleted_at)
			VALUES
				($1, $3, 'doomed live post',    $1, NULL),
				($2, $3, 'doomed deleted post', $2, NOW())
		`, doomedLivePID, doomedSoftDelPID, doomedID); err != nil {
			t.Fatalf("round %d seed doomed posts: %v", round, err)
		}

		// Bob has live reply + live quote + soft-deleted reply + soft-deleted bare repost referencing Doomed/Doomed's posts.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, in_reply_to_post_id, in_reply_to_user_id, quote_of_id, repost_of_id, deleted_at)
			VALUES
				($1, $5, 'bob reply to doomed',        $7, $7,   $6,   NULL, NULL, NULL),
				($2, $5, 'bob quote of doomed',        $2, NULL, NULL, $7,   NULL, NULL),
				($3, $5, 'bob soft-deleted reply ref', $8, $8,   $6,   NULL, NULL, NOW()),
				($4, $5, '',                           $4, NULL, NULL, NULL, $7,   NOW())
		`, bobReplyPID, bobQuotePID, bobSoftRefPID, bobSoftRepostPID, bobID, doomedID, doomedLivePID, doomedSoftDelPID); err != nil {
			t.Fatalf("round %d seed bob referencing posts: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO post_mentions (mentioned_user_id, post_id) VALUES ($1, $2)
		`, doomedID, bobReplyPID); err != nil {
			t.Fatalf("round %d seed post_mentions: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 5)
		var bobCreated atomic.Int32

		// 1. DeleteUserAccount(doomedID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 1100, doomedID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount: %w", dErr)
			}
		}()

		// 2. Concurrent CreatePost(bob, reply to bobReplyPID) — Trigger A1
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			parent := bobReplyPID
			if _, cErr := tpSvc.CreatePost(ctx, bobID, tweetypie.CreatePostInput{
				Body:            fmt.Sprintf("follow-up reply round %d", round),
				InReplyToPostID: &parent,
			}); cErr == nil {
				bobCreated.Add(1)
			} else {
				errCh <- fmt.Errorf("CreatePost: %w", cErr)
			}
		}()

		// 3. Concurrent Repost(bob, bobQuotePID) — Trigger A2
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, rErr := tpSvc.Repost(ctx, bobID, bobQuotePID); rErr == nil {
				bobCreated.Add(1)
			} else {
				errCh <- fmt.Errorf("Repost: %w", rErr)
			}
		}()

		// 4. Concurrent EditPost(bob, bobReplyPID, "edited cc @doomed") — Trigger B
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, eErr := tpSvc.EditPost(ctx, bobID, bobReplyPID, fmt.Sprintf("edited reply round %d cc @%s", round, hDoomed), 15); eErr != nil {
				// FK 23503 is acceptable only if @doomed vanished mid-edit before users lock; 40P01 is NEVER acceptable.
				if !isPGCode(eErr, "23503") {
					errCh <- fmt.Errorf("EditPost: %w", eErr)
				}
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error: %v", round, gErr)
		}

		// Verify doomed posts & bob's soft-deleted bare repost are gone, while bob's surviving posts have NULLed FKs.
		var goneCount int
		if err := iso.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM posts WHERE id = ANY($1::bigint[])
		`, []int64{doomedLivePID, doomedSoftDelPID, bobSoftRepostPID}).Scan(&goneCount); err != nil {
			t.Fatalf("round %d query deleted posts: %v", round, err)
		}
		if goneCount != 0 {
			t.Fatalf("round %d expected 0 doomed/repost posts remaining, got %d", round, goneCount)
		}

		var nonNullRefs int
		if err := iso.pool.QueryRow(ctx, `
			SELECT COUNT(*)
			FROM posts
			WHERE id = ANY($1::bigint[])
			  AND (in_reply_to_post_id IS NOT NULL OR in_reply_to_user_id IS NOT NULL OR quote_of_id IS NOT NULL)
		`, []int64{bobReplyPID, bobQuotePID, bobSoftRefPID}).Scan(&nonNullRefs); err != nil {
			t.Fatalf("round %d check nulled FKs: %v", round, err)
		}
		if nonNullRefs != 0 {
			t.Fatalf("round %d expected all surviving FK refs nulled, got %d non-null", round, nonNullRefs)
		}

		var bobFollowing, bobPosts int
		if err := iso.pool.QueryRow(ctx, `SELECT following_count, post_count FROM users WHERE id = $1`, bobID).Scan(&bobFollowing, &bobPosts); err != nil {
			t.Fatalf("round %d query bob: %v", round, err)
		}
		wantBobPosts := 2 + int(bobCreated.Load())
		if bobFollowing != 0 || bobPosts != wantBobPosts {
			t.Fatalf("round %d bob counters = (following=%d post=%d), want (0, %d)", round, bobFollowing, bobPosts, wantBobPosts)
		}
	}
}

// TestDeleteUserAccountConcurrentOwnedListsPacksAndPolls is a regression test for Pass 3 Finding 3
// (and Tier 3 poll_options -> poll_votes): racing DeleteUserAccount against PinList, AddListMember,
// AddStarterPackMember, and VotePoll on targetID's own lists, starter packs, and polls must never
// AB-BA deadlock (40P01) and must accurately reconcile surviving lists, starter packs, and polls.
func TestDeleteUserAccountConcurrentOwnedListsPacksAndPolls(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	sf, err := snowflake.New(4, 24)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}
	powerSvc := power.New(iso.pool, sf)
	tpSvc := tweetypie.New(iso.pool, iso.rdb, sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, nil, nil, nil, nil, nil)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES (1300, 'sa1300', 'sa1300', 'sa1300@local.test', 'h', 'SA', 'superadmin')
	`); err != nil {
		t.Fatalf("seed superadmin: %v", err)
	}

	const rounds = 12
	for round := 0; round < rounds; round++ {
		baseUID := int64(1310 + round*10)
		bobID := baseUID + 1
		doomedID := baseUID + 5

		baseID := int64(2300000 + round*100)
		doomedListID := baseID + 1
		bobListID := baseID + 2
		doomedPackID := baseID + 3
		bobPackID := baseID + 4
		doomedPollPID := baseID + 5
		bobPollPID := baseID + 6

		hBob := fmt.Sprintf("f3_bob_%d", round)
		hDoomed := fmt.Sprintf("f3_doomed_%d", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, follower_count, following_count)
			VALUES
				($1, $3, $3, $5, 'h', 'Bob',    'user', 0, 1),
				($2, $4, $4, $6, 'h', 'Doomed', 'user', 1, 0)
		`, bobID, doomedID, hBob, hDoomed, hBob+"@local.test", hDoomed+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		// Bob follows Doomed so Tier 5 locks both users(bob) and users(doomed).
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
			VALUES ($1, $2, 'FOLLOW', 1, 1)
		`, bobID, doomedID); err != nil {
			t.Fatalf("round %d seed follow: %v", round, err)
		}

		// Lists: doomedList owned by doomed (public), bobList owned by bob with doomed as member.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO lists (id, owner_id, name, is_private, member_count)
			VALUES
				($1, $3, 'Doomed Public List', FALSE, 0),
				($2, $4, 'Bob Surviving List', FALSE, 1)
		`, doomedListID, bobListID, doomedID, bobID); err != nil {
			t.Fatalf("round %d seed lists: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `INSERT INTO list_members (list_id, user_id) VALUES ($1, $2)`, bobListID, doomedID); err != nil {
			t.Fatalf("round %d seed list_members: %v", round, err)
		}

		// Starter packs: doomedPack owned by doomed, bobPack owned by bob with doomed as member.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO starter_packs (id, slug, owner_id, name, member_count)
			VALUES
				($1, $5, $3, 'Doomed Pack', 0),
				($2, $6, $4, 'Bob Pack',    1)
		`, doomedPackID, bobPackID, doomedID, bobID, fmt.Sprintf("f3-dp-%d", round), fmt.Sprintf("f3-bp-%d", round)); err != nil {
			t.Fatalf("round %d seed starter_packs: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `INSERT INTO starter_pack_members (pack_id, user_id) VALUES ($1, $2)`, bobPackID, doomedID); err != nil {
			t.Fatalf("round %d seed starter_pack_members: %v", round, err)
		}

		// Polls: doomedPoll owned by doomed; bobPoll owned by bob with doomed having voted on option 0.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id)
			VALUES
				($1, $3, 'doomed poll?', $1),
				($2, $4, 'bob poll?',    $2)
		`, doomedPollPID, bobPollPID, doomedID, bobID); err != nil {
			t.Fatalf("round %d seed poll posts: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO polls (post_id, expires_at)
			VALUES
				($1, NOW() + INTERVAL '2 hours'),
				($2, NOW() + INTERVAL '2 hours')
		`, doomedPollPID, bobPollPID); err != nil {
			t.Fatalf("round %d seed polls: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO poll_options (poll_id, position, label, vote_count)
			VALUES
				($1, 0, 'A', 0), ($1, 1, 'B', 0),
				($2, 0, 'X', 1), ($2, 1, 'Y', 0)
		`, doomedPollPID, bobPollPID); err != nil {
			t.Fatalf("round %d seed poll_options: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO poll_votes (poll_id, user_id, option_position) VALUES ($1, $2, 0)
		`, bobPollPID, doomedID); err != nil {
			t.Fatalf("round %d seed poll_votes: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 6)

		// 1. DeleteUserAccount(doomedID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 1300, doomedID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount: %w", dErr)
			}
		}()

		// 2. Concurrent PinList(bob, doomedListID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if pErr := powerSvc.PinList(ctx, bobID, doomedListID); pErr != nil && !isAppErr(pErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("PinList(bob): %w", pErr)
			}
		}()

		// 3. Concurrent PinList(doomed, doomedListID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if pErr := powerSvc.PinList(ctx, doomedID, doomedListID); pErr != nil && !isAppErr(pErr, http.StatusNotFound, model.ErrCodeNotFound) && !isPGCode(pErr, "23503") {
				errCh <- fmt.Errorf("PinList(doomed): %w", pErr)
			}
		}()

		// 4. Concurrent AddListMember(doomed, doomedListID, bob)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if aErr := powerSvc.AddListMember(ctx, doomedID, doomedListID, bobID); aErr != nil && !isAppErr(aErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("AddListMember: %w", aErr)
			}
		}()

		// 5. Concurrent AddStarterPackMember(doomed, doomedPackID, bob)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if aErr := powerSvc.AddStarterPackMember(ctx, doomedID, doomedPackID, bobID); aErr != nil && !isAppErr(aErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("AddStarterPackMember: %w", aErr)
			}
		}()

		// 6. Concurrent VotePoll(bob, doomedPollPID, 0)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, vErr := tpSvc.VotePoll(ctx, bobID, doomedPollPID, 0); vErr != nil && !isAppErr(vErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("VotePoll: %w", vErr)
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error: %v", round, gErr)
		}

		// Verify surviving list, starter pack, and poll counters reconciled to 0, and owned entities deleted.
		var bobListMembers, bobPackMembers, bobPollOpt0Votes int
		if err := iso.pool.QueryRow(ctx, `SELECT member_count FROM lists WHERE id = $1`, bobListID).Scan(&bobListMembers); err != nil {
			t.Fatalf("round %d query bobList: %v", round, err)
		}
		if err := iso.pool.QueryRow(ctx, `SELECT member_count FROM starter_packs WHERE id = $1`, bobPackID).Scan(&bobPackMembers); err != nil {
			t.Fatalf("round %d query bobPack: %v", round, err)
		}
		if err := iso.pool.QueryRow(ctx, `SELECT vote_count FROM poll_options WHERE poll_id = $1 AND position = 0`, bobPollPID).Scan(&bobPollOpt0Votes); err != nil {
			t.Fatalf("round %d query bobPoll: %v", round, err)
		}
		if bobListMembers != 0 || bobPackMembers != 0 || bobPollOpt0Votes != 0 {
			t.Fatalf("round %d surviving counters = (list=%d pack=%d poll=%d), want (0, 0, 0)", round, bobListMembers, bobPackMembers, bobPollOpt0Votes)
		}

		var leftoverOwned int
		if err := iso.pool.QueryRow(ctx, `
			SELECT
				(SELECT COUNT(*) FROM lists WHERE id = $1)
				+ (SELECT COUNT(*) FROM user_pinned_lists WHERE list_id = $1)
				+ (SELECT COUNT(*) FROM starter_packs WHERE id = $2)
				+ (SELECT COUNT(*) FROM polls WHERE post_id = $3)
		`, doomedListID, doomedPackID, doomedPollPID).Scan(&leftoverOwned); err != nil {
			t.Fatalf("round %d check owned cleanup: %v", round, err)
		}
		if leftoverOwned != 0 {
			t.Fatalf("round %d expected 0 leftover owned lists/pins/packs/polls, got %d", round, leftoverOwned)
		}
	}
}

// TestDeleteUserAccountConcurrentTargetActivityZeroDrift is a regression test for Pass 3 Finding 4:
// racing Like, Bookmark, and CreatePost (reply + quote) by targetID concurrently with DeleteUserAccount
// must experience zero deadlocks and guarantee zero surviving-post counter drift via the Tier 5
// completeness check and outer retry loop.
func TestDeleteUserAccountConcurrentTargetActivityZeroDrift(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	sf, err := snowflake.New(5, 25)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}
	tpSvc := tweetypie.New(iso.pool, iso.rdb, sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, nil, nil, nil, nil, nil)
	engSvc := engagement.New(iso.pool, iso.rdb, nil, nil)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES (1500, 'sa1500', 'sa1500', 'sa1500@local.test', 'h', 'SA', 'superadmin')
	`); err != nil {
		t.Fatalf("seed superadmin: %v", err)
	}

	const rounds = 20
	for round := 0; round < rounds; round++ {
		baseUID := int64(1510 + round*10)
		bobID := baseUID + 1
		doomedID := baseUID + 5
		survPostID := int64(2400000 + round*100)

		hBob := fmt.Sprintf("f4_bob_%d", round)
		hDoomed := fmt.Sprintf("f4_doomed_%d", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
			VALUES
				($1, $3, $3, $5, 'h', 'Bob',    'user'),
				($2, $4, $4, $6, 'h', 'Doomed', 'user')
		`, bobID, doomedID, hBob, hDoomed, hBob+"@local.test", hDoomed+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		// Surviving post starts with baseline counters (1, 1, 1, 1) from another user; doomed has NOT interacted yet.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, like_count, bookmark_count, reply_count, quote_count)
			VALUES ($1, $2, 'surviving baseline post', $1, 1, 1, 1, 1)
		`, survPostID, bobID); err != nil {
			t.Fatalf("round %d seed survPost: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 5)

		// 1. DeleteUserAccount(doomedID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 1500, doomedID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount: %w", dErr)
			}
		}()

		// 2. Concurrent Like(doomedID, survPostID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, _, lErr := engSvc.Like(ctx, doomedID, survPostID); lErr != nil && !isPGCode(lErr, "23503") {
				errCh <- fmt.Errorf("Like: %w", lErr)
			}
		}()

		// 3. Concurrent Bookmark(doomedID, survPostID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, _, bErr := engSvc.Bookmark(ctx, doomedID, survPostID); bErr != nil && !isPGCode(bErr, "23503") {
				errCh <- fmt.Errorf("Bookmark: %w", bErr)
			}
		}()

		// 4. Concurrent CreatePost(doomedID, reply + quote survPostID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			target := survPostID
			if _, cErr := tpSvc.CreatePost(ctx, doomedID, tweetypie.CreatePostInput{
				Body:            fmt.Sprintf("last-second reply+quote round %d", round),
				InReplyToPostID: &target,
				QuoteOfID:       &target,
			}); cErr != nil && !isPGCode(cErr, "23503") && !isAppErr(cErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("CreatePost: %w", cErr)
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error: %v", round, gErr)
		}

		// Verify EXACT zero counter drift on survPostID: must remain (1, 1, 1, 1) regardless of race order!
		var likeCnt, bmCnt, replyCnt, quoteCnt int
		if err := iso.pool.QueryRow(ctx, `
			SELECT like_count, bookmark_count, reply_count, quote_count
			FROM posts WHERE id = $1
		`, survPostID).Scan(&likeCnt, &bmCnt, &replyCnt, &quoteCnt); err != nil {
			t.Fatalf("round %d query survPost: %v", round, err)
		}
		if likeCnt != 1 || bmCnt != 1 || replyCnt != 1 || quoteCnt != 1 {
			t.Fatalf("round %d survPost counter drift! got (like=%d bm=%d reply=%d quote=%d), want (1, 1, 1, 1)",
				round, likeCnt, bmCnt, replyCnt, quoteCnt)
		}

		var leftover int
		if err := iso.pool.QueryRow(ctx, `
			SELECT
				(SELECT COUNT(*) FROM users WHERE id = $1)
				+ (SELECT COUNT(*) FROM posts WHERE author_id = $1)
				+ (SELECT COUNT(*) FROM likes WHERE user_id = $1)
				+ (SELECT COUNT(*) FROM bookmarks WHERE user_id = $1)
		`, doomedID).Scan(&leftover); err != nil {
			t.Fatalf("round %d check leftover: %v", round, err)
		}
		if leftover != 0 {
			t.Fatalf("round %d expected 0 leftover rows for doomed user, got %d", round, leftover)
		}
	}
}

// TestDeleteUserAccountPostMentionsCompletenessAndEditRace is a regression test for Pass 4 Finding 1:
// 1. hasUnreconciledUserRowsTx must detect lingering post_mentions rows (both mentions OF targetID
//    and mentions ON targetID's owned posts) so no Tier 1 -> Tier 5 micro-window exists.
// 2. reconcileAndCascadePostsTx clears post_mentions on owned posts as well as mentions of targetID,
//    so DeleteUserAccount succeeds without false-positive retries.
// 3. Concurrent EditPost adding @targetID vs DeleteUserAccount(targetID) never deadlocks (40P01).
func TestDeleteUserAccountPostMentionsCompletenessAndEditRace(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	sf, err := snowflake.New(6, 26)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}
	cfg := &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}
	userSvc := gizmoduck.New(iso.pool, iso.rdb, sf, cfg)
	tpSvc := tweetypie.New(iso.pool, iso.rdb, sf, cfg, userSvc, nil, nil, nil, nil)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES
			(1700, 'sa1700',  'sa1700',  'sa1700@local.test',  'h', 'SA',      'superadmin'),
			(1701, 'u_bob',   'u_bob',   'u_bob@local.test',   'h', 'Bob',     'user'),
			(1702, 'u_carol', 'u_carol', 'u_carol@local.test', 'h', 'Carol',   'user'),
			(1703, 'u_targ',  'u_targ',  'u_targ@local.test',  'h', 'Target',  'user')
	`); err != nil {
		t.Fatalf("seed unit users: %v", err)
	}

	const (
		bobPostID    int64 = 2500001
		targetPostID int64 = 2500002
	)
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id, deleted_at)
		VALUES
			($1, 1701, 'bob post',            $1, NULL),
			($2, 1703, 'target mentions bob', $2, NOW())
	`, bobPostID, targetPostID); err != nil {
		t.Fatalf("seed unit posts: %v", err)
	}

	// Unit check A: incoming post_mentions(targetID, bobPostID) must mark hasUnreconciledUserRowsTx dirty.
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO post_mentions (mentioned_user_id, post_id) VALUES (1703, $1)
	`, bobPostID); err != nil {
		t.Fatalf("seed incoming mention: %v", err)
	}
	txA, err := iso.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txA: %v", err)
	}
	dirty, err := hasUnreconciledUserRowsTx(ctx, txA, 1703, []int64{targetPostID}, nil, nil)
	_ = txA.Rollback(ctx)
	if err != nil {
		t.Fatalf("hasUnreconciledUserRowsTx incoming mention: %v", err)
	}
	if !dirty {
		t.Fatal("expected hasUnreconciledUserRowsTx=true when post_mentions(mentioned_user_id=targetID) exists")
	}

	// Clear incoming mention and insert outgoing mention on target's owned post.
	if _, err := iso.pool.Exec(ctx, `DELETE FROM post_mentions WHERE mentioned_user_id = 1703`); err != nil {
		t.Fatalf("clear incoming mention: %v", err)
	}
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO post_mentions (mentioned_user_id, post_id) VALUES (1701, $1)
	`, targetPostID); err != nil {
		t.Fatalf("seed owned-post mention: %v", err)
	}

	// Unit check B: post_mentions(otherUser, ownedPostID) must also mark hasUnreconciledUserRowsTx dirty.
	txB, err := iso.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txB: %v", err)
	}
	dirty, err = hasUnreconciledUserRowsTx(ctx, txB, 1703, []int64{targetPostID}, nil, nil)
	_ = txB.Rollback(ctx)
	if err != nil {
		t.Fatalf("hasUnreconciledUserRowsTx owned-post mention: %v", err)
	}
	if !dirty {
		t.Fatal("expected hasUnreconciledUserRowsTx=true when post_mentions(post_id=ownedPostID) exists")
	}

	// Unit check C: full DeleteUserAccount succeeds cleanly when target has BOTH incoming and owned-post mentions.
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO post_mentions (mentioned_user_id, post_id) VALUES (1703, $1)
	`, bobPostID); err != nil {
		t.Fatalf("re-seed incoming mention: %v", err)
	}
	if err := svc.DeleteUserAccount(ctx, 1700, 1703); err != nil {
		t.Fatalf("DeleteUserAccount with incoming + owned-post mentions failed: %v", err)
	}

	// Concurrent stress test: EditPost adding @targetID (from a post that previously did NOT mention targetID)
	// raced against DeleteUserAccount(targetID) and a second EditPost on the same post.
	const rounds = 15
	for round := 0; round < rounds; round++ {
		baseUID := int64(1710 + round*10)
		bobID := baseUID + 1
		doomedID := baseUID + 5

		basePID := int64(2510000 + round*100)
		bobPost := basePID + 10
		doomedPost := basePID + 20

		hBob := fmt.Sprintf("p4f1_bob_%d", round)
		hDoomed := fmt.Sprintf("p4f1_dm_%d", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, post_count)
			VALUES
				($1, $3, $3, $5, 'h', 'Bob',    'user', 1),
				($2, $4, $4, $6, 'h', 'Doomed', 'user', 1)
		`, bobID, doomedID, hBob, hDoomed, hBob+"@local.test", hDoomed+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id)
			VALUES
				($1, $3, 'plain post without mention yet', $1),
				($2, $4, 'doomed post mentioning bob',     $2)
		`, bobPost, doomedPost, bobID, doomedID); err != nil {
			t.Fatalf("round %d seed posts: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO post_mentions (mentioned_user_id, post_id) VALUES ($1, $2)
		`, bobID, doomedPost); err != nil {
			t.Fatalf("round %d seed doomed post mention: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 4)

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 1700, doomedID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount: %w", dErr)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, eErr := tpSvc.EditPost(ctx, bobID, bobPost, fmt.Sprintf("pinging @%s round %d", hDoomed, round), 15); eErr != nil {
				if !isPGCode(eErr, "23503") {
					errCh <- fmt.Errorf("EditPost #1: %w", eErr)
				}
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, eErr := tpSvc.EditPost(ctx, bobID, bobPost, fmt.Sprintf("followup @%s round %d", hDoomed, round), 15); eErr != nil {
				if !isPGCode(eErr, "23503") {
					errCh <- fmt.Errorf("EditPost #2: %w", eErr)
				}
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error: %v", round, gErr)
		}

		var leftoverMentions int
		if err := iso.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM post_mentions WHERE mentioned_user_id = $1 OR post_id = $2
		`, doomedID, doomedPost).Scan(&leftoverMentions); err != nil {
			t.Fatalf("round %d query leftover mentions: %v", round, err)
		}
		if leftoverMentions != 0 {
			t.Fatalf("round %d expected 0 leftover post_mentions, got %d", round, leftoverMentions)
		}
	}
}

// TestDeleteUserAccountSecondHopBareRepostReferencesAndCacheEviction is a regression test for Pass 4 Finding 2:
// When surviving posts C_reply / C_quote reference another user's bare repost R of doomed user's post P
// with ordering P < R < C_reply < C_quote < P_later, DeleteUserAccount must:
// 1. Lock C_reply and C_quote in Tier 1 ascending order alongside P, R, and P_later (never deadlocking
//    against concurrent FlushViews locking [C_reply, C_quote, P_later] in id ASC order).
// 2. Explicitly NULL out C_reply.in_reply_to_post_id and C_quote.quote_of_id BEFORE deleting R, preserving
//    C_reply.in_reply_to_user_id (the surviving reposter) and evicting post:{C_reply} and post:{C_quote} from Redis.
func TestDeleteUserAccountSecondHopBareRepostReferencesAndCacheEviction(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	// Dedicated Redis DB index so views:dirty never collides with other tests.
	rdbOpts := *iso.rdb.Options()
	rdbOpts.DB = 15
	testRDB := redis.NewClient(&rdbOpts)
	if err := testRDB.FlushDB(ctx).Err(); err != nil {
		t.Fatalf("flush isolated test redis db: %v", err)
	}
	t.Cleanup(func() {
		_ = testRDB.FlushDB(context.Background()).Err()
		_ = testRDB.Close()
	})

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(testRDB)
	engSvc := engagement.New(iso.pool, testRDB, nil, nil)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES (1900, 'sa1900', 'sa1900', 'sa1900@local.test', 'h', 'SA', 'superadmin')
	`); err != nil {
		t.Fatalf("seed superadmin: %v", err)
	}

	const rounds = 12
	for round := 0; round < rounds; round++ {
		baseUID := int64(1910 + round*10)
		reposterID := baseUID + 1
		replierID := baseUID + 2
		doomedID := baseUID + 5

		// Strict ID ordering: P < R < C_reply < C_quote < R2 < C_reply2 < P_later
		basePID := int64(2600000 + round*1000)
		doomedRootPID := basePID + 100  // P
		bareRepostPID := basePID + 200  // R (repost of P)
		replyToRPID := basePID + 300    // C_reply (in_reply_to_post_id = R, in_reply_to_user_id = reposterID)
		quoteOfRPID := basePID + 400    // C_quote (quote_of_id = R)
		nestedRepostID := basePID + 500 // R2 (transitive bare repost of R)
		replyToR2PID := basePID + 600   // C_reply2 (in_reply_to_post_id = R2)
		doomedLaterPID := basePID + 800 // P_later (doomed's higher-ID post)

		hRep := fmt.Sprintf("p4f2_rp_%d", round)
		hC := fmt.Sprintf("p4f2_c_%d", round)
		hDoom := fmt.Sprintf("p4f2_dm_%d", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, post_count)
			VALUES
				($1, $4, $4, $7, 'h', 'Reposter', 'user', 2),
				($2, $5, $5, $8, 'h', 'Replier',  'user', 4),
				($3, $6, $6, $9, 'h', 'Doomed',   'user', 2)
		`, reposterID, replierID, doomedID, hRep, hC, hDoom,
			hRep+"@local.test", hC+"@local.test", hDoom+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, in_reply_to_post_id, in_reply_to_user_id, repost_of_id, quote_of_id)
			VALUES
				($1, $8,  'doomed root P',     $1, NULL, NULL, NULL, NULL),
				($2, $9,  '',                  $2, NULL, NULL, $1,   NULL),
				($3, $10, 'reply to repost R', $2, $2,   $9,   NULL, NULL),
				($4, $10, 'quote of repost R', $4, NULL, NULL, NULL, $2),
				($5, $10, '',                  $5, NULL, NULL, $2,   NULL),
				($6, $9,  'reply to R2',       $5, $5,   $10,  NULL, NULL),
				($7, $8,  'doomed later post', $7, NULL, NULL, NULL, NULL)
		`, doomedRootPID, bareRepostPID, replyToRPID, quoteOfRPID, nestedRepostID, replyToR2PID, doomedLaterPID,
			doomedID, reposterID, replierID); err != nil {
			t.Fatalf("round %d seed posts: %v", round, err)
		}

		// Populate Redis caches for surviving 2nd-hop posts and deleted posts, plus views:dirty for [C_reply, C_quote, C_reply2, P_later].
		pipe := testRDB.Pipeline()
		for _, pid := range []int64{doomedRootPID, bareRepostPID, replyToRPID, quoteOfRPID, nestedRepostID, replyToR2PID, doomedLaterPID} {
			pipe.Set(ctx, "post:"+strconv.FormatInt(pid, 10), `{"cached":true}`, time.Minute)
		}
		for _, pid := range []int64{replyToRPID, quoteOfRPID, replyToR2PID, doomedLaterPID} {
			pipe.HIncrBy(ctx, tweetypie.ViewsDirtyKey, strconv.FormatInt(pid, 10), 7)
		}
		if _, err := pipe.Exec(ctx); err != nil {
			t.Fatalf("round %d seed redis: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 3)

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 1900, doomedID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount: %w", dErr)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, fErr := engSvc.FlushViews(ctx); fErr != nil {
				errCh <- fmt.Errorf("FlushViews: %w", fErr)
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error (deadlock or failure): %v", round, gErr)
		}

		// Verify P, R, R2, and P_later are all hard-deleted.
		var deletedRemain int
		if err := iso.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM posts WHERE id = ANY($1::bigint[])
		`, []int64{doomedRootPID, bareRepostPID, nestedRepostID, doomedLaterPID}).Scan(&deletedRemain); err != nil {
			t.Fatalf("round %d query deleted posts: %v", round, err)
		}
		if deletedRemain != 0 {
			t.Fatalf("round %d expected 0 doomed/cascaded posts remaining, got %d", round, deletedRemain)
		}

		// Verify C_reply has in_reply_to_post_id = NULL, in_reply_to_user_id preserved as reposterID, and view_count = 7.
		var replyToPost *int64
		var replyToUser *int64
		var replyViews int64
		if err := iso.pool.QueryRow(ctx, `
			SELECT in_reply_to_post_id, in_reply_to_user_id, view_count FROM posts WHERE id = $1
		`, replyToRPID).Scan(&replyToPost, &replyToUser, &replyViews); err != nil {
			t.Fatalf("round %d query C_reply: %v", round, err)
		}
		if replyToPost != nil {
			t.Fatalf("round %d expected C_reply.in_reply_to_post_id=NULL, got %d", round, *replyToPost)
		}
		if replyToUser == nil || *replyToUser != reposterID {
			t.Fatalf("round %d expected C_reply.in_reply_to_user_id=%d preserved, got %v", round, reposterID, replyToUser)
		}
		if replyViews != 7 {
			t.Fatalf("round %d expected C_reply.view_count=7, got %d", round, replyViews)
		}

		// Verify C_quote has quote_of_id = NULL and view_count = 7.
		var quoteOf *int64
		var quoteViews int64
		if err := iso.pool.QueryRow(ctx, `
			SELECT quote_of_id, view_count FROM posts WHERE id = $1
		`, quoteOfRPID).Scan(&quoteOf, &quoteViews); err != nil {
			t.Fatalf("round %d query C_quote: %v", round, err)
		}
		if quoteOf != nil {
			t.Fatalf("round %d expected C_quote.quote_of_id=NULL, got %d", round, *quoteOf)
		}
		if quoteViews != 7 {
			t.Fatalf("round %d expected C_quote.view_count=7, got %d", round, quoteViews)
		}

		// Verify C_reply2 (replying to transitive repost R2) has in_reply_to_post_id = NULL and view_count = 7.
		var reply2ToPost *int64
		var reply2Views int64
		if err := iso.pool.QueryRow(ctx, `
			SELECT in_reply_to_post_id, view_count FROM posts WHERE id = $1
		`, replyToR2PID).Scan(&reply2ToPost, &reply2Views); err != nil {
			t.Fatalf("round %d query C_reply2: %v", round, err)
		}
		if reply2ToPost != nil || reply2Views != 7 {
			t.Fatalf("round %d C_reply2 mismatch: in_reply_to_post_id=%v view_count=%d", round, reply2ToPost, reply2Views)
		}

		// Verify Redis post:{id} caches for ALL surviving 2nd-hop posts were evicted!
		for _, pid := range []int64{replyToRPID, quoteOfRPID, replyToR2PID} {
			key := "post:" + strconv.FormatInt(pid, 10)
			if exists := testRDB.Exists(ctx, key).Val(); exists != 0 {
				t.Fatalf("round %d expected surviving 2nd-hop Redis cache key %s to be evicted", round, key)
			}
		}

		// Verify reposterID and replierID post_counts decremented by 1 each (for live cascaded R and R2).
		var repPosts, replierPosts int
		if err := iso.pool.QueryRow(ctx, `SELECT post_count FROM users WHERE id = $1`, reposterID).Scan(&repPosts); err != nil {
			t.Fatalf("round %d query reposter post_count: %v", round, err)
		}
		if err := iso.pool.QueryRow(ctx, `SELECT post_count FROM users WHERE id = $1`, replierID).Scan(&replierPosts); err != nil {
			t.Fatalf("round %d query replier post_count: %v", round, err)
		}
		if repPosts != 1 || replierPosts != 3 {
			t.Fatalf("round %d post_counts = (reposter=%d replier=%d), want (1, 3)", round, repPosts, replierPosts)
		}
	}
}

// TestCreateAndResolveReportGlobalLockOrder is a regression test for Pass 4 Finding 4b:
// 1. CreateReport locks Tier 1 posts(targetPostID) FOR KEY SHARE -> Tier 5 users(ORDER BY id ASC) FOR KEY SHARE
//    BEFORE INSERT INTO reports so racing against DeleteUserAccount and Flock-style ascending user locks
//    (with reporterID > targetUserID!) never AB-BA deadlocks (40P01).
// 2. ResolveReport locks Tier 5 users(actorID) FOR KEY SHARE BEFORE UPDATE reports SET resolved_by = actorID
//    so racing against DeleteUserAccount(actorID) never AB-BA deadlocks (40P01).
func TestCreateAndResolveReportGlobalLockOrder(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)
	sf, err := snowflake.New(7, 27)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}
	svc.SetSnowflake(sf)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES (2100, 'sa2100', 'sa2100', 'sa2100@local.test', 'h', 'SA', 'superadmin')
	`); err != nil {
		t.Fatalf("seed superadmin: %v", err)
	}

	const rounds = 15
	for round := 0; round < rounds; round++ {
		baseUID := int64(2110 + round*10)
		// Deliberately place doomedID < reporterID so reporter_id > target_user_id!
		// Previously INSERT INTO reports locked users(reporterID) -> users(doomedID) -> posts(postID),
		// inverting BOTH Tier 1 -> Tier 5 AND users(id ASC)!
		doomedID := baseUID + 1
		moderatorID := baseUID + 2
		reporterID := baseUID + 5

		doomedPostID := int64(2700000 + round*100 + 1)
		existingReportID := int64(2700000 + round*100 + 50)

		hDoom := fmt.Sprintf("p4f4_dm_%d", round)
		hMod := fmt.Sprintf("p4f4_md_%d", round)
		hRep := fmt.Sprintf("p4f4_rp_%d", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, follower_count, following_count, post_count)
			VALUES
				($1, $4, $4, $7, 'h', 'Doomed',    'user',      1, 0, 1),
				($2, $5, $5, $8, 'h', 'Moderator', 'moderator', 0, 0, 0),
				($3, $6, $6, $9, 'h', 'Reporter',  'user',      0, 1, 0)
		`, doomedID, moderatorID, reporterID, hDoom, hMod, hRep,
			hDoom+"@local.test", hMod+"@local.test", hRep+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		// Reporter follows Doomed so DeleteUserAccount(doomedID) locks BOTH users(doomedID) and users(reporterID) in id ASC order.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
			VALUES ($1, $2, 'FOLLOW', 1, 1)
		`, reporterID, doomedID); err != nil {
			t.Fatalf("round %d seed follow: %v", round, err)
		}

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id)
			VALUES ($1, $2, 'reportable post', $1)
		`, doomedPostID, doomedID); err != nil {
			t.Fatalf("round %d seed post: %v", round, err)
		}

		// Seed an existing report targeting reporterID (surviving) so ResolveReport vs DeleteUserAccount(moderatorID)
		// stresses users(actorID) -> reports lock order directly.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO reports (id, reporter_id, target_user_id, reason, details)
			VALUES ($1, 2100, $2, 'spam', 'existing report for resolve race')
		`, existingReportID, reporterID); err != nil {
			t.Fatalf("round %d seed existing report: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 6)

		// 1. DeleteUserAccount(doomedID): Tier 1 posts(doomedPostID) -> Tier 5 users(doomedID, reporterID) ASC
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 2100, doomedID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount(doomed): %w", dErr)
			}
		}()

		// 2. CreateReport on doomedPostID (with reporterID > doomedID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			pid := doomedPostID
			if _, cErr := svc.CreateReport(ctx, reporterID, model.CreateReportRequest{
				TargetPostID: &pid,
				Reason:       "spam",
				Details:      "concurrent post report",
			}); cErr != nil && !isAppErr(cErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("CreateReport(post): %w", cErr)
			}
		}()

		// 3. CreateReport on doomedID (user-only report, with reporterID > doomedID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			uid := doomedID
			if _, cErr := svc.CreateReport(ctx, reporterID, model.CreateReportRequest{
				TargetUserID: &uid,
				Reason:       "harassment",
				Details:      "concurrent user report",
			}); cErr != nil && !isAppErr(cErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("CreateReport(user): %w", cErr)
			}
		}()

		// 4. Flock-style ascending user lock holder on {doomedID, reporterID}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			tx, txErr := iso.pool.Begin(ctx)
			if txErr != nil {
				errCh <- fmt.Errorf("flock begin: %w", txErr)
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, qErr := queryInt64ListTx(ctx, tx, `
				SELECT id FROM users WHERE id = ANY($1::bigint[]) ORDER BY id ASC FOR UPDATE
			`, []int64{doomedID, reporterID}); qErr != nil {
				errCh <- fmt.Errorf("flock lock users: %w", qErr)
				return
			}
			time.Sleep(time.Millisecond)
			if cErr := tx.Commit(ctx); cErr != nil {
				errCh <- fmt.Errorf("flock commit: %w", cErr)
			}
		}()

		// 5. DeleteUserAccount(moderatorID) racing with ResolveReport(existingReportID, moderatorID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 2100, moderatorID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount(moderator): %w", dErr)
			}
		}()

		// 6. ResolveReport(existingReportID, moderatorID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, rErr := svc.ResolveReport(ctx, existingReportID, moderatorID, model.ResolveReportRequest{
				Action:         "dismiss",
				ResolutionNote: "concurrent dismiss",
			}, nil); rErr != nil && !isAppErr(rErr, http.StatusUnauthorized, model.ErrCodeUnauthorized) && !isAppErr(rErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("ResolveReport: %w", rErr)
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error (deadlock or FK violation): %v", round, gErr)
		}
	}
}

// TestDeleteUserAccountDeferredRepostDeleteReportAndNotifRace is a regression test for Pass 5 Finding 1:
// 1. Unit checks verify hasUnreconciledUserRowsTx does NOT false-positive on soft-deleted allRepostIDs
//    awaiting Tier 6 hard-delete, while still catching newly inserted bare reposts outside allRepostIDs
//    and surviving posts still referencing ownedPostIDs ∪ allRepostIDs.
// 2. Concurrent DeleteUserAccount(u1) (whose post p1 has bare repost r2 with open reports & notifications)
//    racing ResolveReport(rep, mod) AND DeleteUserAccount(u3) across 20 rounds (both user ID orderings)
//    must experience zero 40P01 deadlocks and leave surviving reports cleanly resolved with target_post_id=NULL.
func TestDeleteUserAccountDeferredRepostDeleteReportAndNotifRace(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES
			(3000, 'sa3000',     'sa3000',     'sa3000@local.test',     'h', 'SA',     'superadmin'),
			(3001, 'p5f1_u1',    'p5f1_u1',    'p5f1_u1@local.test',    'h', 'U1',     'user'),
			(3002, 'p5f1_u2',    'p5f1_u2',    'p5f1_u2@local.test',    'h', 'U2',     'user'),
			(3003, 'p5f1_u3',    'p5f1_u3',    'p5f1_u3@local.test',    'h', 'U3',     'user')
	`); err != nil {
		t.Fatalf("seed unit users: %v", err)
	}

	const (
		unitOwnedPID    int64 = 3000001
		unitRepostPID   int64 = 3000002
		unitNewRepostID int64 = 3000003
		unitQuoteOfR2ID int64 = 3000004
	)
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id, repost_of_id, deleted_at)
		VALUES
			($1, 3001, 'u1 owned post', $1, NULL, NOW()),
			($2, 3002, '',              $2, $1,   NOW())
	`, unitOwnedPID, unitRepostPID); err != nil {
		t.Fatalf("seed unit posts: %v", err)
	}

	// Unit check A: already-soft-deleted r2 in allRepostIDs waiting for Tier 6 deletion must NOT trigger dirty=true.
	txA, err := iso.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txA: %v", err)
	}
	dirty, err := hasUnreconciledUserRowsTx(ctx, txA, 3001, []int64{unitOwnedPID}, []int64{unitRepostPID}, nil)
	_ = txA.Rollback(ctx)
	if err != nil {
		t.Fatalf("hasUnreconciledUserRowsTx clean deferred repost: %v", err)
	}
	if dirty {
		t.Fatal("expected hasUnreconciledUserRowsTx=false for soft-deleted allRepostIDs awaiting Tier 6 hard-delete")
	}

	// Unit check B: a newly inserted bare repost targeting ownedPost outside allRepostIDs MUST trigger dirty=true.
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id, repost_of_id)
		VALUES ($1, 3003, '', $1, $2)
	`, unitNewRepostID, unitOwnedPID); err != nil {
		t.Fatalf("seed new repost: %v", err)
	}
	txB, err := iso.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txB: %v", err)
	}
	dirty, err = hasUnreconciledUserRowsTx(ctx, txB, 3001, []int64{unitOwnedPID}, []int64{unitRepostPID}, nil)
	_ = txB.Rollback(ctx)
	if err != nil {
		t.Fatalf("hasUnreconciledUserRowsTx new repost: %v", err)
	}
	if !dirty {
		t.Fatal("expected hasUnreconciledUserRowsTx=true when a newly inserted bare repost outside allRepostIDs exists")
	}
	if _, err := iso.pool.Exec(ctx, `DELETE FROM posts WHERE id = $1`, unitNewRepostID); err != nil {
		t.Fatalf("cleanup new repost: %v", err)
	}

	// Unit check C: a surviving post outside allRepostIDs still referencing r2 via quote_of_id MUST trigger dirty=true.
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id, quote_of_id)
		VALUES ($1, 3003, 'quoting r2', $1, $2)
	`, unitQuoteOfR2ID, unitRepostPID); err != nil {
		t.Fatalf("seed quote of r2: %v", err)
	}
	txC, err := iso.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txC: %v", err)
	}
	dirty, err = hasUnreconciledUserRowsTx(ctx, txC, 3001, []int64{unitOwnedPID}, []int64{unitRepostPID}, nil)
	_ = txC.Rollback(ctx)
	if err != nil {
		t.Fatalf("hasUnreconciledUserRowsTx quote of r2: %v", err)
	}
	if !dirty {
		t.Fatal("expected hasUnreconciledUserRowsTx=true when surviving post still references allRepostIDs")
	}

	// Concurrent stress test: 20 rounds racing DeleteUserAccount(u1) vs ResolveReport(rep, mod),
	// ResolveReport(rep2, mod), and DeleteUserAccount(u3).
	const rounds = 20
	for round := 0; round < rounds; round++ {
		baseUID := int64(3100 + round*10)
		var u1ID, u2ID, u3ID, modID int64
		if round%2 == 0 {
			u1ID = baseUID + 1
			u2ID = baseUID + 2
			u3ID = baseUID + 3
			modID = baseUID + 4
		} else {
			modID = baseUID + 1
			u3ID = baseUID + 2
			u1ID = baseUID + 3
			u2ID = baseUID + 4
		}

		basePID := int64(3100000 + round*100)
		p1ID := basePID + 1
		r2ID := basePID + 2
		repID := basePID + 10
		rep2ID := basePID + 11
		notifID := basePID + 20

		hU1 := fmt.Sprintf("p5f1_r%d_u1", round)
		hU2 := fmt.Sprintf("p5f1_r%d_u2", round)
		hU3 := fmt.Sprintf("p5f1_r%d_u3", round)
		hMod := fmt.Sprintf("p5f1_r%d_mod", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, follower_count, following_count, post_count)
			VALUES
				($1, $5, $5, $9,  'h', 'U1',  'user',      2, 0, 1),
				($2, $6, $6, $10, 'h', 'U2',  'user',      0, 0, 1),
				($3, $7, $7, $11, 'h', 'U3',  'user',      0, 1, 0),
				($4, $8, $8, $12, 'h', 'Mod', 'moderator', 0, 1, 0)
		`, u1ID, u2ID, u3ID, modID, hU1, hU2, hU3, hMod,
			hU1+"@local.test", hU2+"@local.test", hU3+"@local.test", hMod+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		// Both u3 and mod follow u1 so DeleteUserAccount(u1) MUST lock users(u3) and users(mod) in Tier 5.
		// Before the fix, deleting r2 in Tier 1 locked reports(rep, rep2) and notifications(notif) BEFORE
		// Tier 5 users(u3, mod), directly AB-BA deadlocking against ResolveReport(rep, mod) and DeleteUserAccount(u3).
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
			VALUES
				($1, $3, 'FOLLOW', 1, 1),
				($2, $3, 'FOLLOW', 1, 2)
		`, u3ID, modID, u1ID); err != nil {
			t.Fatalf("round %d seed follows: %v", round, err)
		}

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id, repost_of_id)
			VALUES
				($1, $3, 'u1 original post', $1, NULL),
				($2, $4, '',                 $2, $1)
		`, p1ID, r2ID, u1ID, u2ID); err != nil {
			t.Fatalf("round %d seed posts: %v", round, err)
		}

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO reports (id, reporter_id, target_user_id, target_post_id, reason, details)
			VALUES
				($1, $3, $5, $6, 'spam',       'u3 reported bare repost r2'),
				($2, $4, $5, $6, 'harassment', 'mod reported bare repost r2')
		`, repID, rep2ID, u3ID, modID, u2ID, r2ID); err != nil {
			t.Fatalf("round %d seed reports: %v", round, err)
		}

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO notifications (id, recipient_id, actor_id, type, post_id)
			VALUES ($1, $2, $3, 'REPOST', $4)
		`, notifID, u3ID, u2ID, r2ID); err != nil {
			t.Fatalf("round %d seed notification: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 4)

		// 1. DeleteUserAccount(u1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 3000, u1ID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount(u1): %w", dErr)
			}
		}()

		// 2. ResolveReport(rep, mod) racing DeleteUserAccount(u1) and DeleteUserAccount(u3)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, rErr := svc.ResolveReport(ctx, repID, modID, model.ResolveReportRequest{
				Action:         "dismiss",
				ResolutionNote: "dismissed during race",
			}, nil); rErr != nil && !isAppErr(rErr, http.StatusNotFound, model.ErrCodeNotFound) {
				errCh <- fmt.Errorf("ResolveReport(rep): %w", rErr)
			}
		}()

		// 3. ResolveReport(rep2, mod) on surviving report targeting r2
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, rErr := svc.ResolveReport(ctx, rep2ID, modID, model.ResolveReportRequest{
				Action:         "dismiss",
				ResolutionNote: "dismissed surviving report",
			}, nil); rErr != nil {
				errCh <- fmt.Errorf("ResolveReport(rep2): %w", rErr)
			}
		}()

		// 4. DeleteUserAccount(u3)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 3000, u3ID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount(u3): %w", dErr)
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error (deadlock or failure): %v", round, gErr)
		}

		// Verify u1, u3, p1, r2, rep, notif are all deleted.
		var leftover int
		if err := iso.pool.QueryRow(ctx, `
			SELECT
				(SELECT COUNT(*) FROM users WHERE id IN ($1, $2))
				+ (SELECT COUNT(*) FROM posts WHERE id IN ($3, $4))
				+ (SELECT COUNT(*) FROM reports WHERE id = $5)
				+ (SELECT COUNT(*) FROM notifications WHERE id = $6)
		`, u1ID, u3ID, p1ID, r2ID, repID, notifID).Scan(&leftover); err != nil {
			t.Fatalf("round %d check leftover: %v", round, err)
		}
		if leftover != 0 {
			t.Fatalf("round %d expected 0 leftover rows, got %d", round, leftover)
		}

		// Verify surviving rep2 is dismissed, resolved_by=modID, and target_post_id=NULL.
		var rep2Status string
		var rep2ResolvedBy, rep2TargetPost *int64
		if err := iso.pool.QueryRow(ctx, `
			SELECT status, resolved_by, target_post_id FROM reports WHERE id = $1
		`, rep2ID).Scan(&rep2Status, &rep2ResolvedBy, &rep2TargetPost); err != nil {
			t.Fatalf("round %d query rep2: %v", round, err)
		}
		if rep2Status != "dismissed" || rep2ResolvedBy == nil || *rep2ResolvedBy != modID || rep2TargetPost != nil {
			t.Fatalf("round %d rep2 mismatch: status=%q resolved_by=%v target_post_id=%v",
				round, rep2Status, rep2ResolvedBy, rep2TargetPost)
		}

		// Verify u2.post_count == 0 and mod.following_count == 0.
		var u2Posts, modFollowing int
		if err := iso.pool.QueryRow(ctx, `SELECT post_count FROM users WHERE id = $1`, u2ID).Scan(&u2Posts); err != nil {
			t.Fatalf("round %d query u2: %v", round, err)
		}
		if err := iso.pool.QueryRow(ctx, `SELECT following_count FROM users WHERE id = $1`, modID).Scan(&modFollowing); err != nil {
			t.Fatalf("round %d query mod: %v", round, err)
		}
		if u2Posts != 0 || modFollowing != 0 {
			t.Fatalf("round %d counter drift: u2.post_count=%d mod.following_count=%d, want 0, 0", round, u2Posts, modFollowing)
		}
	}
}

// TestDeleteUserAccountPinnedListConcurrentDeleteRace is a regression test for Pass 5 Finding 3:
// 1. Unit check verifies hasUnreconciledUserRowsTx detects lingering user_pinned_lists rows.
// 2. Concurrent DeleteUserAccount(owner) racing DeleteUserAccount(pinner) where pinner pinned
//    owner's public list L and follows owner must acquire Tier 4 lists(L) FOR UPDATE in both
//    transactions before Tier 5 users locks, resulting in zero 40P01 deadlocks across 20 rounds.
func TestDeleteUserAccountPinnedListConcurrentDeleteRace(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES
			(4000, 'sa4000',      'sa4000',      'sa4000@local.test',      'h', 'SA',     'superadmin'),
			(4001, 'p5f3_owner',  'p5f3_owner',  'p5f3_owner@local.test',  'h', 'Owner',  'user'),
			(4002, 'p5f3_pinner', 'p5f3_pinner', 'p5f3_pinner@local.test', 'h', 'Pinner', 'user')
	`); err != nil {
		t.Fatalf("seed unit users: %v", err)
	}

	const unitListID int64 = 4000001
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO lists (id, owner_id, name, is_private)
		VALUES ($1, 4001, 'Public Unit List', FALSE)
	`, unitListID); err != nil {
		t.Fatalf("seed unit list: %v", err)
	}
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO user_pinned_lists (user_id, list_id, position)
		VALUES (4002, $1, 0)
	`, unitListID); err != nil {
		t.Fatalf("seed unit pinned list: %v", err)
	}

	// Unit check: user_pinned_lists(user_id=4002) must mark hasUnreconciledUserRowsTx dirty.
	txU, err := iso.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin txU: %v", err)
	}
	dirty, err := hasUnreconciledUserRowsTx(ctx, txU, 4002, nil, nil, nil)
	_ = txU.Rollback(ctx)
	if err != nil {
		t.Fatalf("hasUnreconciledUserRowsTx pinned list: %v", err)
	}
	if !dirty {
		t.Fatal("expected hasUnreconciledUserRowsTx=true when user_pinned_lists(user_id=targetID) exists")
	}

	// Concurrent stress test: 20 rounds racing DeleteUserAccount(owner) vs DeleteUserAccount(pinner).
	const rounds = 20
	for round := 0; round < rounds; round++ {
		baseUID := int64(4100 + round*10)
		var ownerID, pinnerID int64
		if round%2 == 0 {
			ownerID = baseUID + 1
			pinnerID = baseUID + 2
		} else {
			pinnerID = baseUID + 1
			ownerID = baseUID + 2
		}

		listID := int64(4100000 + round*10 + 1)
		list2ID := int64(4100000 + round*10 + 2)
		hOwner := fmt.Sprintf("p5f3_r%d_own", round)
		hPinner := fmt.Sprintf("p5f3_r%d_pin", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, follower_count, following_count)
			VALUES
				($1, $3, $3, $5, 'h', 'Owner',  'user', 1, 0),
				($2, $4, $4, $6, 'h', 'Pinner', 'user', 0, 1)
		`, ownerID, pinnerID, hOwner, hPinner, hOwner+"@local.test", hPinner+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
			VALUES ($1, $2, 'FOLLOW', 1, 1)
		`, pinnerID, ownerID); err != nil {
			t.Fatalf("round %d seed follow: %v", round, err)
		}

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO lists (id, owner_id, name, is_private)
			VALUES ($1, $2, 'Public List', FALSE)
		`, listID, ownerID); err != nil {
			t.Fatalf("round %d seed list: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO user_pinned_lists (user_id, list_id, position)
			VALUES ($1, $2, 0)
		`, pinnerID, listID); err != nil {
			t.Fatalf("round %d seed pinned list: %v", round, err)
		}

		// On odd rounds add a second cross-pinned list in the reverse direction so both users own and pin lists.
		if round%2 == 1 {
			if _, err := iso.pool.Exec(ctx, `
				INSERT INTO lists (id, owner_id, name, is_private)
				VALUES ($1, $2, 'Pinner Public List', FALSE)
			`, list2ID, pinnerID); err != nil {
				t.Fatalf("round %d seed list2: %v", round, err)
			}
			if _, err := iso.pool.Exec(ctx, `
				INSERT INTO user_pinned_lists (user_id, list_id, position)
				VALUES ($1, $2, 0)
			`, ownerID, list2ID); err != nil {
				t.Fatalf("round %d seed pinned list2: %v", round, err)
			}
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 2)

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 4000, ownerID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount(owner): %w", dErr)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 4000, pinnerID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount(pinner): %w", dErr)
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error (deadlock or failure): %v", round, gErr)
		}

		var leftover int
		if err := iso.pool.QueryRow(ctx, `
			SELECT
				(SELECT COUNT(*) FROM users WHERE id IN ($1, $2))
				+ (SELECT COUNT(*) FROM lists WHERE owner_id IN ($1, $2))
				+ (SELECT COUNT(*) FROM user_pinned_lists WHERE user_id IN ($1, $2) OR list_id IN ($3, $4))
				+ (SELECT COUNT(*) FROM flock_edges WHERE source_id IN ($1, $2) OR destination_id IN ($1, $2))
		`, ownerID, pinnerID, listID, list2ID).Scan(&leftover); err != nil {
			t.Fatalf("round %d check leftover: %v", round, err)
		}
		if leftover != 0 {
			t.Fatalf("round %d expected 0 leftover rows, got %d", round, leftover)
		}
	}
}

// TestDeleteUserAccountConcurrentMutualTier6TablesZeroDeadlock is a regression test for Pass 5 Finding 4:
// 20 rounds of concurrent DeleteUserAccount(u1) vs DeleteUserAccount(u2) (with NO active FOLLOW edge
// between them so both enter Tier 6 simultaneously) sharing mutual BLOCK/MUTE/inactive flock_edges,
// follow_requests, dm_conversations (+ dm_messages), notifications, and reports must experience
// zero 40P01 deadlocks, leave zero leftover rows, preserve surviving reports with resolved_by=NULL,
// and still evict surviving peers' flock:excluded Redis caches.
func TestDeleteUserAccountConcurrentMutualTier6TablesZeroDeadlock(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES
			(5000, 'sa5000',     'sa5000',     'sa5000@local.test',     'h', 'SA',   'superadmin'),
			(5001, 'p5f4_peer',  'p5f4_peer',  'p5f4_peer@local.test',  'h', 'Peer', 'user')
	`); err != nil {
		t.Fatalf("seed superadmin and peer: %v", err)
	}

	const rounds = 20
	for round := 0; round < rounds; round++ {
		baseUID := int64(5100 + round*10)
		u1ID := baseUID + 1
		u2ID := baseUID + 2
		h1 := fmt.Sprintf("p5f4_r%d_u1", round)
		h2 := fmt.Sprintf("p5f4_r%d_u2", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
			VALUES
				($1, $3, $3, $5, 'h', 'U1', 'user'),
				($2, $4, $4, $6, 'h', 'U2', 'user')
		`, u1ID, u2ID, h1, h2, h1+"@local.test", h2+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		// 1. Mutual BLOCK, MUTE, and inactive FOLLOW flock_edges between u1 and u2, plus surviving peer 5001 blocking u1.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
			VALUES
				($1, $2, 'BLOCK',  1, 1),
				($2, $1, 'BLOCK',  1, 2),
				($1, $2, 'MUTE',   1, 3),
				($2, $1, 'MUTE',   1, 4),
				($1, $2, 'FOLLOW', 0, 5),
				($2, $1, 'FOLLOW', 0, 6),
				(5001, $1, 'BLOCK', 1, 7)
		`, u1ID, u2ID); err != nil {
			t.Fatalf("round %d seed flock_edges: %v", round, err)
		}

		// 2. Mutual follow_requests in both directions.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO follow_requests (requester_id, target_id)
			VALUES
				($1, $2),
				($2, $1)
		`, u1ID, u2ID); err != nil {
			t.Fatalf("round %d seed follow_requests: %v", round, err)
		}

		// 3. Shared dm_conversation (u1 < u2) plus separate conversations with peer 5001, with messages from both users.
		baseID := int64(5100000 + round*100)
		convShared := baseID + 10
		convPeer1 := baseID + 11
		convPeer2 := baseID + 12
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO dm_conversations (id, user_a_id, user_b_id)
			VALUES
				($1, $4, $5),
				($2, 5001, $4),
				($3, 5001, $5)
		`, convShared, convPeer1, convPeer2, u1ID, u2ID); err != nil {
			t.Fatalf("round %d seed dm_conversations: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO dm_messages (id, conversation_id, sender_id, body)
			VALUES
				($1, $5, $7, 'u1 to u2'),
				($2, $5, $8, 'u2 to u1'),
				($3, $6, $7, 'u1 to peer'),
				($4, $6, 5001, 'peer to u1')
		`, baseID+20, baseID+21, baseID+22, baseID+23, convShared, convPeer1, u1ID, u2ID); err != nil {
			t.Fatalf("round %d seed dm_messages: %v", round, err)
		}

		// 4. Interleaved notifications in both directions between u1 and u2.
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO notifications (id, recipient_id, actor_id, type)
			VALUES
				($1, $5, $6, 'FOLLOW'),
				($2, $6, $5, 'FOLLOW'),
				($3, $5, $6, 'FOLLOW_REQUEST'),
				($4, $6, $5, 'FOLLOW_REQUEST')
		`, baseID+30, baseID+31, baseID+32, baseID+33, u1ID, u2ID); err != nil {
			t.Fatalf("round %d seed notifications: %v", round, err)
		}

		// 5. Interleaved reports in both directions between u1 and u2, plus surviving reports resolved by u1 and u2.
		survRep1 := baseID + 44
		survRep2 := baseID + 45
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO reports (id, reporter_id, target_user_id, reason, details, status, resolved_by)
			VALUES
				($1, $7, $8, 'spam',       'u1 reports u2', 'open',     NULL),
				($2, $8, $7, 'harassment', 'u2 reports u1', 'open',     NULL),
				($3, $7, $8, 'other',      'u1 reports u2 #2', 'resolved', $8),
				($4, $8, $7, 'other',      'u2 reports u1 #2', 'resolved', $7),
				($5, 5000, 5001, 'spam',   'surviving rep resolved by u1', 'resolved', $7),
				($6, 5000, 5001, 'spam',   'surviving rep resolved by u2', 'resolved', $8)
		`, baseID+40, baseID+41, baseID+42, baseID+43, survRep1, survRep2, u1ID, u2ID); err != nil {
			t.Fatalf("round %d seed reports: %v", round, err)
		}

		// Seed Redis flock:excluded cache for surviving peer 5001 to verify block/mute cache eviction.
		iso.rdb.Set(ctx, "flock:excluded:5001", "cached", time.Minute)

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 2)

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 5000, u1ID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount(u1): %w", dErr)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 5000, u2ID); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount(u2): %w", dErr)
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			t.Fatalf("round %d unexpected concurrent error (40P01 deadlock or failure): %v", round, gErr)
		}

		// Verify zero leftover rows across all Tier 6 tables for u1 and u2.
		var leftover int
		if err := iso.pool.QueryRow(ctx, `
			SELECT
				(SELECT COUNT(*) FROM users WHERE id IN ($1, $2))
				+ (SELECT COUNT(*) FROM flock_edges WHERE source_id IN ($1, $2) OR destination_id IN ($1, $2))
				+ (SELECT COUNT(*) FROM follow_requests WHERE requester_id IN ($1, $2) OR target_id IN ($1, $2))
				+ (SELECT COUNT(*) FROM dm_conversations WHERE user_a_id IN ($1, $2) OR user_b_id IN ($1, $2))
				+ (SELECT COUNT(*) FROM dm_messages WHERE sender_id IN ($1, $2))
				+ (SELECT COUNT(*) FROM notifications WHERE recipient_id IN ($1, $2) OR actor_id IN ($1, $2))
				+ (SELECT COUNT(*) FROM reports WHERE reporter_id IN ($1, $2) OR target_user_id IN ($1, $2) OR resolved_by IN ($1, $2))
		`, u1ID, u2ID).Scan(&leftover); err != nil {
			t.Fatalf("round %d check leftover: %v", round, err)
		}
		if leftover != 0 {
			t.Fatalf("round %d expected 0 leftover rows across all Tier 6 tables, got %d", round, leftover)
		}

		// Verify surviving reports still exist with resolved_by = NULL.
		var survCount int
		if err := iso.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM reports WHERE id IN ($1, $2) AND resolved_by IS NULL
		`, survRep1, survRep2).Scan(&survCount); err != nil {
			t.Fatalf("round %d query surviving reports: %v", round, err)
		}
		if survCount != 2 {
			t.Fatalf("round %d expected 2 surviving reports with resolved_by=NULL, got %d", round, survCount)
		}

		// Verify surviving peer 5001's flock:excluded Redis cache was evicted.
		if exists := iso.rdb.Exists(ctx, "flock:excluded:5001").Val(); exists != 0 {
			t.Fatalf("round %d expected flock:excluded:5001 to be evicted from Redis", round)
		}
	}
}

// TestPruneExpiredSessionsConcurrentRevocationZeroDeadlock is a regression test for Pass 6 Finding 3:
// Inserting expired sessions whose expires_at order strictly opposes heap/PK (token_hash) order and
// racing PruneExpiredSessions against ForceLogoutUser, SuspendUser, and DeleteUserAccount must lock
// matching session rows in deterministic token_hash ASC order and suffer zero 40P01 deadlocks.
func TestPruneExpiredSessionsConcurrentRevocationZeroDeadlock(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES
			(6000, 'sa6000',     'sa6000',     'sa6000@local.test',     'h', 'SA',     'superadmin'),
			(6001, 'p6f3_keep',  'p6f3_keep',  'p6f3_keep@local.test',  'h', 'Keeper', 'user')
	`); err != nil {
		t.Fatalf("seed superadmin and keeper: %v", err)
	}

	// Insert one active session for keeper that must survive every prune round.
	keeperHash := make([]byte, 32)
	keeperHash[0] = 0x80
	keeperHash[31] = 0xff
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at)
		VALUES ($1, 6001, NOW() + INTERVAL '2 hours')
	`, keeperHash); err != nil {
		t.Fatalf("seed keeper active session: %v", err)
	}

	const rounds = 20
	const sessionsPerUser = 24
	for round := 0; round < rounds; round++ {
		baseUID := int64(6100 + round*10)
		uLogout := baseUID + 1
		uSuspend := baseUID + 2
		uDelete := baseUID + 3
		h1 := fmt.Sprintf("p6f3_r%d_lo", round)
		h2 := fmt.Sprintf("p6f3_r%d_su", round)
		h3 := fmt.Sprintf("p6f3_r%d_de", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
			VALUES
				($1, $4, $4, $7, 'h', 'Logout',  'user'),
				($2, $5, $5, $8, 'h', 'Suspend', 'user'),
				($3, $6, $6, $9, 'h', 'Delete',  'user')
		`, uLogout, uSuspend, uDelete, h1, h2, h3, h1+"@local.test", h2+"@local.test", h3+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}

		// Insert expired sessions whose expires_at order opposes heap/PK (token_hash) order,
		// interleaved with active sessions for each target user.
		activeKeys := make([]string, 0, 3*4)
		for uIdx, uid := range []int64{uLogout, uSuspend, uDelete} {
			for i := 0; i < sessionsPerUser; i++ {
				// Alternate heap insertion direction across rounds so both heap-vs-expires_at
				// and heap-vs-PK inversions are exercised.
				idx := i
				if round%2 == 1 {
					idx = sessionsPerUser - 1 - i
				}
				hash := make([]byte, 32)
				hash[0] = byte(idx)
				hash[1] = byte(uIdx)
				hash[2] = byte(round)
				hash[31] = byte(idx ^ 0x5a)

				var expiresAt time.Time
				if idx%6 == 3 {
					// Active session interleaved in token_hash order.
					expiresAt = time.Now().UTC().Add(time.Hour)
					key := "sess:" + hex.EncodeToString(hash)
					iso.rdb.Set(ctx, key, strconv.FormatInt(uid, 10), 5*time.Minute)
					activeKeys = append(activeKeys, key)
				} else {
					// Strictly descending expires_at for ascending token_hash (so idx_sessions_expires_at
					// scans in the exact reverse order of token_hash ASC / heap order).
					expiresAt = time.Now().UTC().Add(-time.Duration(idx+1) * time.Minute)
				}
				if _, err := iso.pool.Exec(ctx, `
					INSERT INTO sessions (token_hash, user_id, expires_at)
					VALUES ($1, $2, $3)
				`, hash, uid, expiresAt); err != nil {
					t.Fatalf("round %d insert session u=%d i=%d: %v", round, uid, i, err)
				}
			}
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 5)

		// Two concurrent PruneExpiredSessions callers racing ForceLogoutUser, SuspendUser, and DeleteUserAccount.
		for p := 0; p < 2; p++ {
			pIdx := p
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-startCh
				if _, pErr := svc.PruneExpiredSessions(ctx); pErr != nil {
					errCh <- fmt.Errorf("PruneExpiredSessions#%d: %w", pIdx, pErr)
				}
			}()
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if _, fErr := svc.ForceLogoutUser(ctx, uLogout); fErr != nil {
				errCh <- fmt.Errorf("ForceLogoutUser: %w", fErr)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if sErr := svc.SuspendUser(ctx, 6000, uSuspend); sErr != nil {
				errCh <- fmt.Errorf("SuspendUser: %w", sErr)
			}
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			if dErr := svc.DeleteUserAccount(ctx, 6000, uDelete); dErr != nil {
				errCh <- fmt.Errorf("DeleteUserAccount: %w", dErr)
			}
		}()

		close(startCh)
		wg.Wait()
		close(errCh)

		for gErr := range errCh {
			var pgErr *pgconn.PgError
			if errors.As(gErr, &pgErr) && pgErr.Code == "40P01" {
				t.Fatalf("round %d hit PostgreSQL 40P01 deadlock: %v", round, gErr)
			}
			t.Fatalf("round %d unexpected concurrent session error: %v", round, gErr)
		}

		// Verify 0 sessions remain for the 3 target users and 0 expired sessions remain globally.
		var remaining int
		if err := iso.pool.QueryRow(ctx, `
			SELECT COUNT(*)
			FROM sessions
			WHERE user_id IN ($1, $2, $3) OR expires_at <= NOW()
		`, uLogout, uSuspend, uDelete).Scan(&remaining); err != nil {
			t.Fatalf("round %d check remaining sessions: %v", round, err)
		}
		if remaining != 0 {
			t.Fatalf("round %d expected 0 remaining target/expired sessions, got %d", round, remaining)
		}

		// Verify keeper's active session is untouched.
		var keeperSessions int
		if err := iso.pool.QueryRow(ctx, `SELECT COUNT(*) FROM sessions WHERE user_id = 6001`).Scan(&keeperSessions); err != nil {
			t.Fatalf("round %d check keeper session: %v", round, err)
		}
		if keeperSessions != 1 {
			t.Fatalf("round %d expected keeper active session preserved, got %d", round, keeperSessions)
		}

		// Verify active sessions for the 3 revoked users were evicted from Redis.
		for _, key := range activeKeys {
			if exists := iso.rdb.Exists(ctx, key).Val(); exists != 0 {
				t.Fatalf("round %d expected active Redis session key %s evicted", round, key)
			}
		}
	}
}

// TestSetUserRoleLastSuperadminConcurrentDemotionWriteSkew is a regression test for Pass 6 Finding 4:
// Concurrent SetUserRole calls attempting to demote the last 2 (or 3) superadmins simultaneously must
// serialize via ORDER BY id ASC FOR UPDATE on superadmin rows so at least 1 superadmin always remains
// (never 0) with zero 40P01 deadlocks.
func TestSetUserRoleLastSuperadminConcurrentDemotionWriteSkew(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	const (
		sa1ID int64 = 7001
		sa2ID int64 = 7002
		sa3ID int64 = 7003
	)
	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role)
		VALUES
			($1, 'p6f4_sa1', 'p6f4_sa1', 'p6f4_sa1@local.test', 'h', 'SA1', 'superadmin'),
			($2, 'p6f4_sa2', 'p6f4_sa2', 'p6f4_sa2@local.test', 'h', 'SA2', 'superadmin'),
			($3, 'p6f4_sa3', 'p6f4_sa3', 'p6f4_sa3@local.test', 'h', 'SA3', 'user')
	`, sa1ID, sa2ID, sa3ID); err != nil {
		t.Fatalf("seed superadmins: %v", err)
	}

	// Phase 1: 15 rounds racing 2 concurrent SetUserRole calls demoting the last 2 superadmins (U1 < U2).
	const rounds = 15
	for round := 0; round < rounds; round++ {
		if _, err := iso.pool.Exec(ctx, `
			UPDATE users
			SET role = CASE WHEN id IN ($1, $2) THEN 'superadmin' ELSE 'user' END
		`, sa1ID, sa2ID); err != nil {
			t.Fatalf("round %d reset roles: %v", round, err)
		}

		targetRole := model.RoleUser
		if round%2 == 1 {
			targetRole = model.RoleModerator
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		results := make([]error, 2)

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			results[0] = svc.SetUserRole(ctx, sa2ID, sa1ID, targetRole)
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			results[1] = svc.SetUserRole(ctx, sa1ID, sa2ID, targetRole)
		}()

		close(startCh)
		wg.Wait()

		var succeeded, rejected int
		for idx, rErr := range results {
			switch {
			case rErr == nil:
				succeeded++
			case isAppErr(rErr, http.StatusUnprocessableEntity, model.ErrCodeValidationError):
				rejected++
			default:
				t.Fatalf("round %d worker %d unexpected error (deadlock or wrong code): %v", round, idx, rErr)
			}
		}
		if succeeded != 1 || rejected != 1 {
			t.Fatalf("round %d expected exactly 1 success and 1 last-superadmin rejection, got succeeded=%d rejected=%d (errs=%v)",
				round, succeeded, rejected, results)
		}

		var remainingSuperadmins int
		if err := iso.pool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE role = 'superadmin'`).Scan(&remainingSuperadmins); err != nil {
			t.Fatalf("round %d count superadmins: %v", round, err)
		}
		if remainingSuperadmins != 1 {
			t.Fatalf("round %d write-skew detected: expected remaining superadmins=1, got %d", round, remainingSuperadmins)
		}
	}

	// Phase 2: 5 rounds racing 3 concurrent SetUserRole calls demoting all 3 superadmins simultaneously.
	for round := 0; round < 5; round++ {
		if _, err := iso.pool.Exec(ctx, `
			UPDATE users SET role = 'superadmin' WHERE id IN ($1, $2, $3)
		`, sa1ID, sa2ID, sa3ID); err != nil {
			t.Fatalf("3-way round %d reset roles: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		results := make([]error, 3)
		ids := []int64{sa1ID, sa2ID, sa3ID}
		for i, uid := range ids {
			idx, target := i, uid
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-startCh
				results[idx] = svc.SetUserRole(ctx, sa1ID, target, model.RoleUser)
			}()
		}
		close(startCh)
		wg.Wait()

		var succeeded, rejected int
		for idx, rErr := range results {
			switch {
			case rErr == nil:
				succeeded++
			case isAppErr(rErr, http.StatusUnprocessableEntity, model.ErrCodeValidationError):
				rejected++
			default:
				t.Fatalf("3-way round %d worker %d unexpected error: %v", round, idx, rErr)
			}
		}
		if succeeded != 2 || rejected != 1 {
			t.Fatalf("3-way round %d expected 2 successes and 1 rejection, got succeeded=%d rejected=%d (errs=%v)",
				round, succeeded, rejected, results)
		}

		var remainingSuperadmins int
		if err := iso.pool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE role = 'superadmin'`).Scan(&remainingSuperadmins); err != nil {
			t.Fatalf("3-way round %d count superadmins: %v", round, err)
		}
		if remainingSuperadmins != 1 {
			t.Fatalf("3-way round %d expected remaining superadmins=1, got %d", round, remainingSuperadmins)
		}
	}
}

// TestSetUserRoleConcurrentWithDeleteUserAccountZeroDeadlock is a regression test for Pass 6 Finding 4:
// Racing SetUserRole(U1, "user") against DeleteUserAccount(U2) (with only 2 superadmins U1, U2)
// and against DeleteUserAccount of a regular user who follows both U1 and U2 must suffer zero 40P01
// deadlocks and always preserve remaining superadmins == 1.
func TestSetUserRoleConcurrentWithDeleteUserAccountZeroDeadlock(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.SetRedis(iso.rdb)

	const rounds = 12
	for round := 0; round < rounds; round++ {
		// Clean prior round's users so only this round's 2 superadmins exist.
		if _, err := iso.pool.Exec(ctx, `DELETE FROM users`); err != nil {
			t.Fatalf("round %d clean users: %v", round, err)
		}

		baseUID := int64(7500 + round*10)
		u1ID := baseUID + 1
		u2ID := baseUID + 2
		followerID := baseUID + 3
		h1 := fmt.Sprintf("p6f4d_r%d_u1", round)
		h2 := fmt.Sprintf("p6f4d_r%d_u2", round)
		h3 := fmt.Sprintf("p6f4d_r%d_fl", round)

		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, role, follower_count, following_count)
			VALUES
				($1, $4, $4, $7, 'h', 'SA1',      'superadmin', 1, 0),
				($2, $5, $5, $8, 'h', 'SA2',      'superadmin', 1, 0),
				($3, $6, $6, $9, 'h', 'Follower', 'user',       0, 2)
		`, u1ID, u2ID, followerID, h1, h2, h3, h1+"@local.test", h2+"@local.test", h3+"@local.test"); err != nil {
			t.Fatalf("round %d seed users: %v", round, err)
		}
		if _, err := iso.pool.Exec(ctx, `
			INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
			VALUES
				($1, $2, 'FOLLOW', 1, 1),
				($1, $3, 'FOLLOW', 1, 2)
		`, followerID, u1ID, u2ID); err != nil {
			t.Fatalf("round %d seed follow edges: %v", round, err)
		}

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		var (
			demoteU1Err error
			deleteU2Err error
			deleteFlErr error
		)

		// 1. Demote U1 to 'user' (locks Tier 5 {U1, U2} in id ASC order).
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			demoteU1Err = svc.SetUserRole(ctx, u2ID, u1ID, model.RoleUser)
		}()

		// 2. Attempt DeleteUserAccount(U2) (must reject with 403 FORBIDDEN because U2 is superadmin).
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			deleteU2Err = svc.DeleteUserAccount(ctx, u1ID, u2ID)
		}()

		// 3. Delete followerID (locks Tier 5 {U1, U2, followerID} in id ASC order simultaneously with SetUserRole).
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			deleteFlErr = svc.DeleteUserAccount(ctx, u2ID, followerID)
		}()

		close(startCh)
		wg.Wait()

		if demoteU1Err != nil {
			t.Fatalf("round %d SetUserRole(U1, user) unexpected error: %v", round, demoteU1Err)
		}
		if !isAppErr(deleteU2Err, http.StatusForbidden, model.ErrCodeForbidden) {
			t.Fatalf("round %d expected 403 FORBIDDEN on DeleteUserAccount(U2), got %v", round, deleteU2Err)
		}
		if deleteFlErr != nil {
			t.Fatalf("round %d DeleteUserAccount(follower) unexpected error (deadlock or failure): %v", round, deleteFlErr)
		}

		var remainingSuperadmins int
		if err := iso.pool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE role = 'superadmin'`).Scan(&remainingSuperadmins); err != nil {
			t.Fatalf("round %d count superadmins: %v", round, err)
		}
		if remainingSuperadmins != 1 {
			t.Fatalf("round %d expected remaining superadmins=1, got %d", round, remainingSuperadmins)
		}
	}
}

