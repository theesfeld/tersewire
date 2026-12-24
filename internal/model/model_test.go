package model

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSnowflakeIDStringJSONSerialization(t *testing.T) {
	now := time.Date(2026, 12, 23, 23, 59, 0, 0, time.UTC)
	replyID := int64(1871520193847193500)
	post := Post{
		ID:              1871520193847193610,
		AuthorID:        1871520193847193600,
		Author:          &User{ID: 1871520193847193600, Handle: "ada", DisplayName: "Ada", CreatedAt: now, IsFollowing: BoolPtr(false)},
		Body:            "hello tersewire",
		Entities:        PostEntities{Mentions: []string{}, Hashtags: []string{}, URLs: []string{}},
		InReplyToPostID: &replyID,
		ConversationID:  replyID,
		Media:           []Media{{ID: 1871520193847193605, URL: "/media/1871520193847193605", MimeType: "image/png"}},
		CreatedAt:       now,
	}

	raw, err := json.Marshal(post)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	s := string(raw)

	for _, want := range []string{
		`"id":"1871520193847193610"`,
		`"author_id":"1871520193847193600"`,
		`"in_reply_to_post_id":"1871520193847193500"`,
		`"conversation_id":"1871520193847193500"`,
		`"is_following":false`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected JSON to contain %s, got: %s", want, s)
		}
	}
	for _, forbidden := range []string{`"repost_of_id"`, `"quote_of_id"`, `"website"`, `"verified"`, `"badge"`} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("JSON must not contain %s, got: %s", forbidden, s)
		}
	}

	var decoded Post
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if decoded.ID != post.ID || decoded.InReplyToPostID == nil || *decoded.InReplyToPostID != replyID {
		t.Fatalf("roundtrip mismatch: %+v", decoded)
	}
}

func TestUserRoleAndInviteCodeSerialization(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)

	normalUser := &User{ID: 101, Handle: "alice", DisplayName: "Alice", CreatedAt: now}
	rawNormal, err := json.Marshal(normalUser)
	if err != nil {
		t.Fatalf("marshal normal user: %v", err)
	}
	if strings.Contains(string(rawNormal), `"role"`) || strings.Contains(string(rawNormal), `"suspended_at"`) {
		t.Fatalf("normal user JSON must omit role and suspended_at, got: %s", string(rawNormal))
	}

	adminUser := &User{
		ID:          102,
		Handle:      "rootadmin",
		DisplayName: "Root Admin",
		CreatedAt:   now,
		Role:        RoleSuperadmin,
		SuspendedAt: &now,
	}
	if !adminUser.IsSuperadmin() || !adminUser.IsSuspended() {
		t.Fatalf("expected IsSuperadmin and IsSuspended true for %+v", adminUser)
	}
	pub := adminUser.PublicCopy()
	if pub.IsSuperadmin() || pub.IsSuspended() {
		t.Fatalf("PublicCopy must strip role and suspended_at, got %+v", pub)
	}
	rawPub, err := json.Marshal(pub)
	if err != nil {
		t.Fatalf("marshal public copy: %v", err)
	}
	if strings.Contains(string(rawPub), `"role"`) || strings.Contains(string(rawPub), `"suspended_at"`) {
		t.Fatalf("PublicCopy JSON must omit role and suspended_at, got: %s", string(rawPub))
	}

	inv := InviteCode{
		Code:      "TW-ABCD-EFGH",
		CreatedBy: 1871520193847193600,
		Note:      "Early beta",
		MaxUses:   5,
		UseCount:  1,
		CreatedAt: now,
	}
	rawInv, err := json.Marshal(inv)
	if err != nil {
		t.Fatalf("marshal invite: %v", err)
	}
	if !strings.Contains(string(rawInv), `"created_by":"1871520193847193600"`) {
		t.Fatalf("expected created_by as JSON string, got: %s", string(rawInv))
	}
}

