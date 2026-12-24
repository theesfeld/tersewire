package model

import (
	"fmt"
	"net/http"
	"time"
)

// FlockEdgeType identifies directed social graph edge types.
type FlockEdgeType string

const (
	EdgeFollow FlockEdgeType = "FOLLOW"
	EdgeBlock  FlockEdgeType = "BLOCK"
	EdgeMute   FlockEdgeType = "MUTE"
)

// FlockEdgeState represents whether an edge is active or removed.
const (
	EdgeStateRemoved int16 = 0
	EdgeStateNormal  int16 = 1
)

// User is the public profile representation returned by API endpoints.
// Intentionally omits website/URL, verified, badge, and premium fields.
type User struct {
	ID             int64     `json:"id,string"`
	Handle         string    `json:"handle"`
	DisplayName    string    `json:"display_name"`
	Bio            string    `json:"bio"`
	Location       string    `json:"location"`
	AvatarURL      string    `json:"avatar_url"`
	BannerURL      string    `json:"banner_url"`
	FollowerCount  int       `json:"follower_count"`
	FollowingCount int       `json:"following_count"`
	PostCount      int       `json:"post_count"`
	CreatedAt      time.Time `json:"created_at"`
	IsFollowing    *bool     `json:"is_following,omitempty"`
	IsFollowedBy   *bool     `json:"is_followed_by,omitempty"`
	IsBlocking     *bool     `json:"is_blocking,omitempty"`
	IsMuting       *bool     `json:"is_muting,omitempty"`
}

// PostEntities holds structured entities parsed from a post body.
type PostEntities struct {
	Mentions []string `json:"mentions"`
	Hashtags []string `json:"hashtags"`
	URLs     []string `json:"urls"`
}

// Media represents an uploaded local media attachment.
type Media struct {
	ID       int64  `json:"id,string"`
	URL      string `json:"url"`
	MimeType string `json:"mime_type"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	AltText  string `json:"alt_text"`
}

// Post is the hydrated post payload shared across REST, GraphQL, and timelines.
// All 64-bit Snowflake IDs serialize as JSON strings to preserve precision in JS.
type Post struct {
	ID              int64        `json:"id,string"`
	AuthorID        int64        `json:"author_id,string"`
	Author          *User        `json:"author"`
	Body            string       `json:"body"`
	Entities        PostEntities `json:"entities"`
	InReplyToPostID *int64       `json:"in_reply_to_post_id,omitempty,string"`
	InReplyToUserID *int64       `json:"in_reply_to_user_id,omitempty,string"`
	InReplyToHandle string       `json:"in_reply_to_handle,omitempty"`
	ConversationID  int64        `json:"conversation_id,string"`
	RepostOfID      *int64       `json:"repost_of_id,omitempty,string"`
	RepostOf        *Post        `json:"repost_of,omitempty"`
	QuoteOfID       *int64       `json:"quote_of_id,omitempty,string"`
	QuoteOf         *Post        `json:"quote_of,omitempty"`
	Media           []Media      `json:"media"`
	ReplyCount      int          `json:"reply_count"`
	RepostCount     int          `json:"repost_count"`
	QuoteCount      int          `json:"quote_count"`
	LikeCount       int          `json:"like_count"`
	BookmarkCount   int          `json:"bookmark_count"`
	ViewCount       int64        `json:"view_count"`
	Liked           bool         `json:"liked"`
	Reposted        bool         `json:"reposted"`
	Bookmarked      bool         `json:"bookmarked"`
	CreatedAt       time.Time    `json:"created_at"`
}

// NotificationType classifies chronological inbox events.
type NotificationType string

const (
	NotificationReply   NotificationType = "REPLY"
	NotificationRepost  NotificationType = "REPOST"
	NotificationQuote   NotificationType = "QUOTE"
	NotificationLike    NotificationType = "LIKE"
	NotificationMention NotificationType = "MENTION"
	NotificationFollow  NotificationType = "FOLLOW"
)

// Notification represents a single hydrated inbox notification.
type Notification struct {
	ID        int64            `json:"id,string"`
	Type      NotificationType `json:"type"`
	Actor     *User            `json:"actor"`
	Post      *Post            `json:"post,omitempty"`
	Read      bool             `json:"read"`
	CreatedAt time.Time        `json:"created_at"`
}

// ActiveTag is a raw 24-hour chronological hashtag count (no editorial/promoted trends).
type ActiveTag struct {
	Tag       string `json:"tag"`
	PostCount int    `json:"post_count"`
}

// ServerConfig exposes runtime capabilities and invariants to clients.
type ServerConfig struct {
	Name            string `json:"name"`
	MaxPostChars    int    `json:"max_post_chars"`
	MaxMediaPerPost int    `json:"max_media_per_post"`
	BioLinksAllowed bool   `json:"bio_links_allowed"`
	FeedOrder       string `json:"feed_order"`
}

// ErrorCode is a standardized machine-readable API error identifier.
type ErrorCode string

const (
	ErrCodeBioLinksForbidden ErrorCode = "BIO_LINKS_FORBIDDEN"
	ErrCodePostTooLong       ErrorCode = "POST_TOO_LONG"
	ErrCodePostEmpty         ErrorCode = "POST_EMPTY"
	ErrCodeUnauthorized      ErrorCode = "UNAUTHORIZED"
	ErrCodeForbidden         ErrorCode = "FORBIDDEN"
	ErrCodeNotFound          ErrorCode = "NOT_FOUND"
	ErrCodeConflict          ErrorCode = "CONFLICT"
	ErrCodeRateLimited       ErrorCode = "RATE_LIMITED"
	ErrCodeValidationError   ErrorCode = "VALIDATION_ERROR"
	ErrCodeBlocked           ErrorCode = "BLOCKED"
	ErrCodeInternal          ErrorCode = "INTERNAL_ERROR"
)

// APIErrorBody is the inner error object inside APIError.
type APIErrorBody struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
}

// APIError is the standardized JSON error envelope returned by all endpoints.
type APIError struct {
	Error APIErrorBody `json:"error"`
}

// NewAPIError constructs a standardized APIError envelope.
func NewAPIError(code ErrorCode, message string) APIError {
	return APIError{
		Error: APIErrorBody{
			Code:    code,
			Message: message,
		},
	}
}

// AppError is a domain error with an HTTP status code and standardized ErrorCode.
type AppError struct {
	Status  int
	Code    ErrorCode
	Message string
}

func (e *AppError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// ToAPIError converts an AppError to its JSON response envelope.
func (e *AppError) ToAPIError() APIError {
	return NewAPIError(e.Code, e.Message)
}

// NewAppError builds an AppError with the given HTTP status, code, and message.
func NewAppError(status int, code ErrorCode, message string) *AppError {
	return &AppError{Status: status, Code: code, Message: message}
}

// Common AppError constructors for internal services.
func ErrUnauthorized(msg string) *AppError {
	return NewAppError(http.StatusUnauthorized, ErrCodeUnauthorized, msg)
}

func ErrForbidden(msg string) *AppError {
	return NewAppError(http.StatusForbidden, ErrCodeForbidden, msg)
}

func ErrNotFound(msg string) *AppError {
	return NewAppError(http.StatusNotFound, ErrCodeNotFound, msg)
}

func ErrConflict(msg string) *AppError {
	return NewAppError(http.StatusConflict, ErrCodeConflict, msg)
}

func ErrValidation(msg string) *AppError {
	return NewAppError(http.StatusUnprocessableEntity, ErrCodeValidationError, msg)
}

func ErrBioLinksForbidden() *AppError {
	return NewAppError(http.StatusUnprocessableEntity, ErrCodeBioLinksForbidden, "Links are not allowed in bios")
}

func ErrPostTooLong(maxChars int) *AppError {
	return NewAppError(http.StatusUnprocessableEntity, ErrCodePostTooLong, fmt.Sprintf("Post exceeds maximum length of %d characters", maxChars))
}

func ErrPostEmpty() *AppError {
	return NewAppError(http.StatusUnprocessableEntity, ErrCodePostEmpty, "Post must contain text, media, or a quoted post")
}

func ErrBlocked(msg string) *AppError {
	return NewAppError(http.StatusForbidden, ErrCodeBlocked, msg)
}

func ErrRateLimited() *AppError {
	return NewAppError(http.StatusTooManyRequests, ErrCodeRateLimited, "Rate limit exceeded")
}

// CursorPage wraps cursor-paginated reverse-chronological collections.
type CursorPage[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
	HasMore    bool   `json:"has_more"`
}

// ThreadResponse returns a focal post, its chronological ancestor chain, and paginated replies.
type ThreadResponse struct {
	Ancestors  []*Post `json:"ancestors"`
	Post       *Post   `json:"post"`
	Replies    []*Post `json:"replies"`
	NextCursor string  `json:"next_cursor,omitempty"`
	HasMore    bool    `json:"has_more"`
}

// TimelineEventType identifies live SSE event kinds on /api/v1/stream.
type TimelineEventType string

const (
	EventNewPost      TimelineEventType = "new_post"
	EventNotification TimelineEventType = "notification"
	EventPostDeleted  TimelineEventType = "post_deleted"
)

// TimelineEvent is the JSON payload pushed over Server-Sent Events (/api/v1/stream).
type TimelineEvent struct {
	Type           TimelineEventType `json:"type"`
	PostID         *int64            `json:"post_id,omitempty,string"`
	AuthorID       *int64            `json:"author_id,omitempty,string"`
	NotificationID *int64            `json:"notification_id,omitempty,string"`
}

// BoolPtr returns a pointer to b (convenience helper for optional viewer flags).
func BoolPtr(b bool) *bool {
	return &b
}

// Int64Ptr returns a pointer to v (convenience helper for optional Snowflake IDs).
func Int64Ptr(v int64) *int64 {
	return &v
}
