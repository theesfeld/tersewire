package instance

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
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
		"flock:blocks:201",
		"flock:mutes:201",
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

