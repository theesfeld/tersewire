package model

import (
	"net/http"
	"time"
)

// Direct message privacy policies for users.dm_policy.
const (
	DMPolicyEveryone  = "everyone"
	DMPolicyFollowing = "following"
	DMPolicyNobody    = "nobody"
)

// GeoIP blocking modes and scopes for instance_settings policies.
const (
	GeoBlockModeBlocklist = "blocklist"
	GeoBlockModeAllowlist = "allowlist"

	GeoBlockScopeAll      = "all"
	GeoBlockScopeRegister = "register"
	GeoBlockScopeWrite    = "write"
)

// Muted word matching modes and target scopes.
const (
	MutedWordMatchContains  = "contains"
	MutedWordMatchWholeWord = "whole_word"
	MutedWordMatchHashtag   = "hashtag"

	MutedWordScopeTimelines     = "timelines"
	MutedWordScopeNotifications = "notifications"
	MutedWordScopeBoth          = "both"
)

// v2 standardized machine-readable API error codes.
const (
	ErrCodeGeoBlocked        ErrorCode = "GEO_BLOCKED"
	ErrCodeEditWindowExpired ErrorCode = "EDIT_WINDOW_EXPIRED"
	ErrCodePollClosed        ErrorCode = "POLL_CLOSED"
	ErrCodeDMDisabled        ErrorCode = "DM_DISABLED"
	ErrCodeInvalidTOTP       ErrorCode = "INVALID_TOTP"
)

// ErrGeoBlocked returns a 403 error when a request is blocked by the instance GeoIP policy.
func ErrGeoBlocked(msg string) *AppError {
	if msg == "" {
		msg = "Access from your region is not permitted on this instance"
	}
	return NewAppError(http.StatusForbidden, ErrCodeGeoBlocked, msg)
}

// ErrEditWindowExpired returns a 403 error when a post's allowed edit window has elapsed.
func ErrEditWindowExpired(msg string) *AppError {
	if msg == "" {
		msg = "Post edit window has expired"
	}
	return NewAppError(http.StatusForbidden, ErrCodeEditWindowExpired, msg)
}

// ErrPollClosed returns a 422 error when attempting to vote on an expired poll.
func ErrPollClosed(msg string) *AppError {
	if msg == "" {
		msg = "This poll has closed"
	}
	return NewAppError(http.StatusUnprocessableEntity, ErrCodePollClosed, msg)
}

// ErrDMDisabled returns a 403 error when direct messaging is disallowed by instance or recipient policy.
func ErrDMDisabled(msg string) *AppError {
	if msg == "" {
		msg = "Direct messages are disabled"
	}
	return NewAppError(http.StatusForbidden, ErrCodeDMDisabled, msg)
}

// ErrInvalidTOTP returns a 401 error when a submitted TOTP or recovery code is invalid.
func ErrInvalidTOTP(msg string) *AppError {
	if msg == "" {
		msg = "Invalid two-factor authentication code"
	}
	return NewAppError(http.StatusUnauthorized, ErrCodeInvalidTOTP, msg)
}

// PostEdit records a single prior revision of an edited post.
type PostEdit struct {
	ID           int64     `json:"id,string"`
	PostID       int64     `json:"post_id,string"`
	PreviousBody string    `json:"previous_body"`
	EditedAt     time.Time `json:"edited_at"`
}

// PollOption represents a single selectable option inside a native Poll.
type PollOption struct {
	Position  int16   `json:"position"`
	Label     string  `json:"label"`
	VoteCount int     `json:"vote_count"`
	Percent   float64 `json:"percent,omitempty"`
}

// Poll represents an interactive 2-to-4-option poll attached to a Post.
type Poll struct {
	PostID     int64        `json:"post_id,string"`
	Options    []PollOption `json:"options"`
	TotalVotes int          `json:"total_votes"`
	ViewerVote *int16       `json:"viewer_vote,omitempty"`
	ExpiresAt  time.Time    `json:"expires_at"`
	Expired    bool         `json:"expired"`
	CreatedAt  time.Time    `json:"created_at"`
}

// CreatePollInput holds validated poll creation parameters submitted with a new post.
type CreatePollInput struct {
	Options     []string `json:"options"`
	DurationMin int      `json:"duration_min"`
}

// FollowRequest represents a pending follow request targeting a protected account.
type FollowRequest struct {
	RequesterID int64     `json:"requester_id,string"`
	TargetID    int64     `json:"target_id,string"`
	Requester   *User     `json:"requester,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// MutedWord represents a user-defined content filter rule for timelines and/or notifications.
type MutedWord struct {
	ID        int64      `json:"id,string"`
	UserID    int64      `json:"user_id,string"`
	Phrase    string     `json:"phrase"`
	MatchMode string     `json:"match_mode"`
	Scope     string     `json:"scope"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// BookmarkFolder represents a user-created folder for organizing saved bookmarks.
type BookmarkFolder struct {
	ID        int64     `json:"id,string"`
	UserID    int64     `json:"user_id,string"`
	Name      string    `json:"name"`
	ItemCount int       `json:"item_count,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// PostDraft represents an unpublished draft or future-scheduled post.
// MediaIDs are serialized as decimal Snowflake strings to preserve 64-bit precision in JS.
type PostDraft struct {
	ID              int64      `json:"id,string"`
	AuthorID        int64      `json:"author_id,string"`
	Body            string     `json:"body"`
	MediaIDs        []string   `json:"media_ids"`
	InReplyToPostID *int64     `json:"in_reply_to_post_id,omitempty,string"`
	QuoteOfID       *int64     `json:"quote_of_id,omitempty,string"`
	PollOptions     []string   `json:"poll_options"`
	PollDurationMin int        `json:"poll_duration_min"`
	ScheduledAt     *time.Time `json:"scheduled_at,omitempty"`
	PublishedPostID *int64     `json:"published_post_id,omitempty,string"`
	UpdatedAt       time.Time  `json:"updated_at"`
	CreatedAt       time.Time  `json:"created_at"`
}

// UserList represents a curated reverse-chronological account list.
type UserList struct {
	ID          int64     `json:"id,string"`
	OwnerID     int64     `json:"owner_id,string"`
	Owner       *User     `json:"owner,omitempty"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	IsPrivate   bool      `json:"is_private"`
	MemberCount int       `json:"member_count"`
	IsPinned    bool      `json:"is_pinned,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// StarterPack represents a shareable curated bundle of accounts for one-click follow-all onboarding.
type StarterPack struct {
	ID          int64     `json:"id,string"`
	Slug        string    `json:"slug"`
	OwnerID     int64     `json:"owner_id,string"`
	Owner       *User     `json:"owner,omitempty"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	MemberCount int       `json:"member_count"`
	Members     []*User   `json:"members,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// DMConversation represents a 1:1 direct message thread between two accounts.
type DMConversation struct {
	ID            int64      `json:"id,string"`
	UserAID       int64      `json:"user_a_id,string"`
	UserBID       int64      `json:"user_b_id,string"`
	OtherUser     *User      `json:"other_user,omitempty"`
	LastMessageID *int64     `json:"last_message_id,omitempty,string"`
	LastMessage   *DMMessage `json:"last_message,omitempty"`
	LastMessageAt time.Time  `json:"last_message_at"`
	UnreadCount   int        `json:"unread_count"`
	CreatedAt     time.Time  `json:"created_at"`
}

// DMMessage represents a single message in a 1:1 direct message conversation.
type DMMessage struct {
	ID             int64     `json:"id,string"`
	ConversationID int64     `json:"conversation_id,string"`
	SenderID       int64     `json:"sender_id,string"`
	Sender         *User     `json:"sender,omitempty"`
	Body           string    `json:"body"`
	CreatedAt      time.Time `json:"created_at"`
}

// TimelineMarker records a user's last-read Snowflake post ID for a named feed.
type TimelineMarker struct {
	FeedKey        string    `json:"feed_key"`
	LastReadPostID int64     `json:"last_read_post_id,string"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// AccountExport is the self-service portable JSON archive exported for an authenticated user.
type AccountExport struct {
	ExportedAt      time.Time        `json:"exported_at"`
	Instance        string           `json:"instance"`
	User            *User            `json:"user"`
	Posts           []*Post          `json:"posts"`
	Following       []string         `json:"following"`
	Followers       []string         `json:"followers"`
	Bookmarks       []*Post          `json:"bookmarks"`
	BookmarkFolders []BookmarkFolder `json:"bookmark_folders,omitempty"`
	Lists           []UserList       `json:"lists,omitempty"`
	MutedWords      []MutedWord      `json:"muted_words,omitempty"`
}

// TOTPSetupResponse returns the newly generated offline TOTP enrollment material.
type TOTPSetupResponse struct {
	Secret          string `json:"secret"`
	ProvisioningURI string `json:"provisioning_uri"`
	QRDataURI       string `json:"qr_data_uri,omitempty"`
}

// GeoIPStatus summarizes the offline GeoIP database state and live geo-fencing configuration.
type GeoIPStatus struct {
	Loaded         bool   `json:"loaded"`
	Path           string `json:"path,omitempty"`
	SizeBytes      int64  `json:"size_bytes,omitempty"`
	BuildEpoch     int64  `json:"build_epoch,omitempty"`
	DBType         string `json:"db_type,omitempty"`
	Enabled        bool   `json:"enabled"`
	Mode           string `json:"mode"`
	Scope          string `json:"scope"`
	CountriesCount int    `json:"countries_count"`
	TrustHeader    bool   `json:"trust_header"`
}

// GeoIPTestResponse reports the resolved country and block decision for an operator test lookup.
type GeoIPTestResponse struct {
	IP          string `json:"ip"`
	CountryCode string `json:"country_code"`
	CountryName string `json:"country_name,omitempty"`
	Source      string `json:"source"`
	Blocked     bool   `json:"blocked"`
	Reason      string `json:"reason,omitempty"`
}
