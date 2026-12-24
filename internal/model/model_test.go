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
