package model

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestUserPublicCopyV2PrivacyBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	const wantPinnedID int64 = 1871520193847193999
	pinnedID := wantPinnedID
	u := &User{
		ID:                   101,
		Handle:               "alice",
		DisplayName:          "Alice",
		CreatedAt:            now,
		OriginCountry:        "US",
		IsProtected:          true,
		FollowRequestPending: true,
		PinnedPostID:         &pinnedID,
		DMPolicy:             DMPolicyFollowing,
		AutoDeleteDays:       90,
		TOTPEnabled:          true,
		Role:                 RoleSuperadmin,
		SuspendedAt:          &now,
	}

	pub := u.PublicCopy()
	if pub == nil {
		t.Fatal("expected non-nil PublicCopy")
	}
	if !pub.IsProtected || !pub.FollowRequestPending || pub.OriginCountry != "US" {
		t.Fatalf("PublicCopy must keep IsProtected, FollowRequestPending, OriginCountry; got %+v", pub)
	}
	if pub.PinnedPostID == nil || *pub.PinnedPostID != wantPinnedID {
		t.Fatalf("PublicCopy must keep PinnedPostID=%d, got %v", wantPinnedID, pub.PinnedPostID)
	}
	// Mutating original pointer must not mutate PublicCopy.
	*u.PinnedPostID = 42
	if *pub.PinnedPostID != wantPinnedID {
		t.Fatalf("PublicCopy PinnedPostID aliased original pointer: got %d want %d", *pub.PinnedPostID, wantPinnedID)
	}

	if pub.DMPolicy != "" || pub.AutoDeleteDays != 0 || pub.TOTPEnabled || pub.Role != "" || pub.SuspendedAt != nil {
		t.Fatalf("PublicCopy must strip private/internal fields, got %+v", pub)
	}

	raw, err := json.Marshal(pub)
	if err != nil {
		t.Fatalf("marshal PublicCopy: %v", err)
	}
	s := string(raw)
	for _, want := range []string{
		`"is_protected":true`,
		`"follow_request_pending":true`,
		`"origin_country":"US"`,
		`"pinned_post_id":"1871520193847193999"`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected PublicCopy JSON to contain %s, got %s", want, s)
		}
	}
	for _, forbidden := range []string{`"dm_policy"`, `"auto_delete_days"`, `"totp_enabled"`, `"role"`, `"suspended_at"`} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("PublicCopy JSON must omit %s, got %s", forbidden, s)
		}
	}
}

func TestDefaultInstancePoliciesV2AndMaskedCopy(t *testing.T) {
	def := DefaultInstancePolicies()
	if def.GeoBlockEnabled || def.GeoBlockTrustHeader || def.ShowAccountCountryTag || def.RequireStaff2FA {
		t.Fatalf("GeoIP, country tag, and RequireStaff2FA must default OFF, got %+v", def)
	}
	if def.GeoBlockMode != GeoBlockModeBlocklist || def.GeoBlockScope != GeoBlockScopeAll {
		t.Fatalf("unexpected default geo mode/scope: %q / %q", def.GeoBlockMode, def.GeoBlockScope)
	}
	if def.GeoBlockCountries == nil || len(def.GeoBlockCountries) != 0 {
		t.Fatalf("expected non-nil empty GeoBlockCountries slice, got %#v", def.GeoBlockCountries)
	}
	if !def.EnablePostEditing || def.PostEditWindowMin != 15 || !def.EnablePolls || !def.Enable2FA || !def.EnableProtectedAccounts || !def.EnableRSS || !def.EnableDMs {
		t.Fatalf("unexpected v2 feature toggle defaults: %+v", def)
	}

	def.GeoBlockCountries = []string{"US", "DE"}
	masked := def.MaskedCopy()
	def.GeoBlockCountries[0] = "FR"
	if masked.GeoBlockCountries[0] != "US" {
		t.Fatalf("MaskedCopy must deep-copy GeoBlockCountries")
	}
}

func TestV2ModelsJSONAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	vote := int16(1)
	post := Post{
		ID:             1871520193847193610,
		AuthorID:       1871520193847193600,
		ConversationID: 1871520193847193610,
		Body:           "edited post",
		EditedAt:       &now,
		EditCount:      2,
		IsPinned:       true,
		Poll: &Poll{
			PostID:     1871520193847193610,
			TotalVotes: 10,
			ViewerVote: &vote,
			ExpiresAt:  now.Add(time.Hour),
			Options: []PollOption{
				{Position: 0, Label: "Go", VoteCount: 6, Percent: 60},
				{Position: 1, Label: "Rust", VoteCount: 4, Percent: 40},
			},
			CreatedAt: now,
		},
		CreatedAt: now,
	}
	raw, err := json.Marshal(post)
	if err != nil {
		t.Fatalf("marshal v2 post: %v", err)
	}
	s := string(raw)
	for _, want := range []string{`"edit_count":2`, `"is_pinned":true`, `"poll":{`, `"viewer_vote":1`, `"post_id":"1871520193847193610"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected JSON to contain %s, got %s", want, s)
		}
	}

	draft := PostDraft{
		ID:       1871520193847193700,
		AuthorID: 1871520193847193600,
		Body:     "draft body",
		MediaIDs: []string{"1871520193847193701"},
	}
	rawDraft, err := json.Marshal(draft)
	if err != nil {
		t.Fatalf("marshal PostDraft: %v", err)
	}
	if !strings.Contains(string(rawDraft), `"media_ids":["1871520193847193701"]`) {
		t.Fatalf("expected string media_ids in PostDraft JSON, got %s", string(rawDraft))
	}

	cases := []struct {
		err    *AppError
		status int
		code   ErrorCode
	}{
		{ErrGeoBlocked(""), http.StatusForbidden, ErrCodeGeoBlocked},
		{ErrEditWindowExpired(""), http.StatusForbidden, ErrCodeEditWindowExpired},
		{ErrPollClosed(""), http.StatusUnprocessableEntity, ErrCodePollClosed},
		{ErrDMDisabled(""), http.StatusForbidden, ErrCodeDMDisabled},
		{ErrInvalidTOTP(""), http.StatusUnauthorized, ErrCodeInvalidTOTP},
	}
	for _, tc := range cases {
		if tc.err.Status != tc.status || tc.err.Code != tc.code || tc.err.Message == "" {
			t.Fatalf("unexpected AppError: got %+v, want status=%d code=%s", tc.err, tc.status, tc.code)
		}
	}
}
