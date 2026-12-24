package instance

import (
	"context"
	"io/fs"
	"net/http"
	"testing"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/migrations"
)

func TestV2PoliciesValidationPersistenceAndServerConfig(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	svc, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Defaults: GeoIP and country tag OFF; v2 features ON; edit window 15m.
	def := svc.Policies()
	if def.GeoBlockEnabled || def.GeoBlockTrustHeader || def.ShowAccountCountryTag || def.RequireStaff2FA {
		t.Fatalf("expected GeoIP/country tag/RequireStaff2FA OFF by default: %+v", def)
	}
	if def.GeoBlockMode != model.GeoBlockModeBlocklist || def.GeoBlockScope != model.GeoBlockScopeAll || def.PostEditWindowMin != 15 {
		t.Fatalf("unexpected v2 policy defaults: %+v", def)
	}
	if !def.EnablePostEditing || !def.EnablePolls || !def.Enable2FA || !def.EnableProtectedAccounts || !def.EnableRSS || !def.EnableDMs {
		t.Fatalf("expected v2 feature toggles ON by default: %+v", def)
	}

	// Validation errors.
	if _, err := svc.SaveSettings(ctx, model.AdminSettingsPatch{
		Policies: &model.InstancePoliciesPatch{GeoBlockMode: strPtr("invalid")},
	}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for invalid geo_block_mode, got %v", err)
	}
	if _, err := svc.SaveSettings(ctx, model.AdminSettingsPatch{
		Policies: &model.InstancePoliciesPatch{GeoBlockScope: strPtr("posts")},
	}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for invalid geo_block_scope, got %v", err)
	}
	for _, badCode := range []string{"USA", "U", "12", "U1", "de!"} {
		if _, err := svc.SaveSettings(ctx, model.AdminSettingsPatch{
			Policies: &model.InstancePoliciesPatch{GeoBlockCountries: strSlicePtr([]string{badCode})},
		}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
			t.Fatalf("expected validation error for invalid country code %q, got %v", badCode, err)
		}
	}
	for _, badMin := range []int{0, -5, 61} {
		if _, err := svc.SaveSettings(ctx, model.AdminSettingsPatch{
			Policies: &model.InstancePoliciesPatch{PostEditWindowMin: intPtr(badMin)},
		}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
			t.Fatalf("expected validation error for post_edit_window_min=%d, got %v", badMin, err)
		}
	}

	// Valid PATCH normalizes ISO-3166 alpha-2 country codes and persists across reload.
	_, err = svc.SaveSettings(ctx, model.AdminSettingsPatch{
		Policies: &model.InstancePoliciesPatch{
			GeoBlockEnabled:         boolPtr(true),
			GeoBlockMode:            strPtr("ALLOWLIST"),
			GeoBlockScope:           strPtr("REGISTER"),
			GeoBlockCountries:       strSlicePtr([]string{" us ", "de", "US", "", "gb"}),
			GeoBlockTrustHeader:     boolPtr(true),
			ShowAccountCountryTag:   boolPtr(true),
			EnablePostEditing:       boolPtr(false),
			PostEditWindowMin:       intPtr(30),
			EnablePolls:             boolPtr(false),
			Enable2FA:               boolPtr(false),
			RequireStaff2FA:         boolPtr(true),
			EnableProtectedAccounts: boolPtr(false),
			EnableRSS:               boolPtr(false),
			EnableDMs:               boolPtr(false),
		},
	})
	if err != nil {
		t.Fatalf("SaveSettings v2 policies: %v", err)
	}

	reloaded, err := New(ctx, iso.pool, t.TempDir(), "", "external", "external", "", 256, false)
	if err != nil {
		t.Fatalf("reload New: %v", err)
	}
	p := reloaded.Policies()
	if !p.GeoBlockEnabled || p.GeoBlockMode != "allowlist" || p.GeoBlockScope != "register" || !p.GeoBlockTrustHeader || !p.ShowAccountCountryTag {
		t.Fatalf("reloaded GeoIP policies mismatch: %+v", p)
	}
	if len(p.GeoBlockCountries) != 3 || p.GeoBlockCountries[0] != "US" || p.GeoBlockCountries[1] != "DE" || p.GeoBlockCountries[2] != "GB" {
		t.Fatalf("expected normalized [US DE GB], got %#v", p.GeoBlockCountries)
	}
	if p.EnablePostEditing || p.PostEditWindowMin != 30 || p.EnablePolls || p.Enable2FA || !p.RequireStaff2FA || p.EnableProtectedAccounts || p.EnableRSS || p.EnableDMs {
		t.Fatalf("reloaded v2 toggle policies mismatch: %+v", p)
	}
	if reloaded.PostEditWindowMin() != 30 {
		t.Fatalf("expected PostEditWindowMin()=30, got %d", reloaded.PostEditWindowMin())
	}

	sc := reloaded.ServerConfig("")
	if !sc.ShowAccountCountryTag || sc.EnablePostEditing || sc.PostEditWindowMin != 30 || sc.EnablePolls || sc.Enable2FA || sc.EnableProtectedAccounts || sc.EnableRSS || sc.EnableDMs {
		t.Fatalf("unexpected v2 ServerConfig flags: %+v", sc)
	}
}

func TestMigration004IdempotencyAndConstraints(t *testing.T) {
	iso := setupIsolatedDB(t)
	ctx := context.Background()

	// Re-execute 004_v2_enhancements.sql directly to verify raw SQL idempotency.
	sqlBytes, err := fs.ReadFile(migrations.FS, "004_v2_enhancements.sql")
	if err != nil {
		t.Fatalf("read 004_v2_enhancements.sql: %v", err)
	}
	if _, err := iso.pool.Exec(ctx, string(sqlBytes)); err != nil {
		t.Fatalf("re-execute 004_v2_enhancements.sql: %v", err)
	}

	expectedTables := []string{
		"post_edits", "polls", "poll_options", "poll_votes",
		"follow_requests", "user_muted_words", "bookmark_folders",
		"post_drafts", "lists", "list_members", "user_pinned_lists",
		"starter_packs", "starter_pack_members",
		"dm_conversations", "dm_messages", "user_timeline_markers",
	}
	for _, tbl := range expectedTables {
		var exists bool
		err := iso.pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = $1
			)
		`, tbl).Scan(&exists)
		if err != nil || !exists {
			t.Fatalf("expected v2 table %q to exist (exists=%v, err=%v)", tbl, exists, err)
		}
	}

	// Verify users v2 columns & constraints + notifications FOLLOW_REQUEST constraint.
	_, err = iso.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, origin_country, is_protected, dm_policy, auto_delete_days)
		VALUES
			(200, 'u1', 'u1', 'u1@test.local', 'h', 'U1', 'US', TRUE, 'following', 90),
			(201, 'u2', 'u2', 'u2@test.local', 'h', 'U2', NULL, FALSE, 'everyone', 0)
	`)
	if err != nil {
		t.Fatalf("insert v2 users: %v", err)
	}

	if _, err := iso.pool.Exec(ctx, `
		INSERT INTO notifications (id, recipient_id, actor_id, type)
		VALUES (9001, 200, 201, 'FOLLOW_REQUEST')
	`); err != nil {
		t.Fatalf("insert FOLLOW_REQUEST notification: %v", err)
	}

	// Invalid dm_policy must fail CHECK constraint.
	if _, err := iso.pool.Exec(ctx, `UPDATE users SET dm_policy = 'invalid' WHERE id = 200`); err == nil {
		t.Fatal("expected invalid dm_policy to fail CHECK constraint")
	}
	// Invalid auto_delete_days must fail CHECK constraint.
	if _, err := iso.pool.Exec(ctx, `UPDATE users SET auto_delete_days = 45 WHERE id = 200`); err == nil {
		t.Fatal("expected invalid auto_delete_days to fail CHECK constraint")
	}
	// dm_conversations requires user_a_id < user_b_id.
	if _, err := iso.pool.Exec(ctx, `INSERT INTO dm_conversations (id, user_a_id, user_b_id) VALUES (1, 201, 200)`); err == nil {
		t.Fatal("expected dm_conversations with user_a_id > user_b_id to fail CHECK constraint")
	}
}
