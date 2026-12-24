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

// Internal authorization roles. Strictly backend/admin authorization — NEVER rendered as public badges.
const (
	RoleUser       = "user"
	RoleModerator  = "moderator"
	RoleSuperadmin = "superadmin"
)

// Instance registration policy modes.
const (
	RegistrationOpen       = "open"
	RegistrationInviteOnly = "invite_only"
	RegistrationClosed     = "closed"
)

// MaskedSecretSentinel is returned in place of persisted secrets (such as SMTPPassword)
// on admin read endpoints and ignored when submitted unchanged on PATCH.
const MaskedSecretSentinel = "********"

// User is the profile representation returned by API endpoints.
// Intentionally omits website/URL, verified, badge, and premium fields.
// Role is strictly internal authorization (omitted for normal users; never a public badge).
type User struct {
	ID                   int64      `json:"id,string"`
	Handle               string     `json:"handle"`
	DisplayName          string     `json:"display_name"`
	Bio                  string     `json:"bio"`
	Location             string     `json:"location"`
	AvatarURL            string     `json:"avatar_url"`
	BannerURL            string     `json:"banner_url"`
	FollowerCount        int        `json:"follower_count"`
	FollowingCount       int        `json:"following_count"`
	PostCount            int        `json:"post_count"`
	CreatedAt            time.Time  `json:"created_at"`
	OriginCountry        string     `json:"origin_country,omitempty"`
	IsProtected          bool       `json:"is_protected"`
	FollowRequestPending bool       `json:"follow_request_pending,omitempty"`
	PinnedPostID         *int64     `json:"pinned_post_id,omitempty,string"`
	DMPolicy             string     `json:"dm_policy,omitempty"`
	AutoDeleteDays       int        `json:"auto_delete_days,omitempty"`
	TOTPEnabled          bool       `json:"totp_enabled,omitempty"`
	Role                 string     `json:"role,omitempty"`
	SuspendedAt          *time.Time `json:"suspended_at,omitempty"`
	IsFollowing          *bool      `json:"is_following,omitempty"`
	IsFollowedBy         *bool      `json:"is_followed_by,omitempty"`
	IsBlocking           *bool      `json:"is_blocking,omitempty"`
	IsMuting             *bool      `json:"is_muting,omitempty"`
}

// IsSuperadmin reports whether the user holds the internal superadmin role.
func (u *User) IsSuperadmin() bool {
	return u != nil && u.Role == RoleSuperadmin
}

// IsModerator reports whether the user holds the internal moderator role.
func (u *User) IsModerator() bool {
	return u != nil && u.Role == RoleModerator
}

// IsStaff reports whether the user holds either the superadmin or moderator internal role.
func (u *User) IsStaff() bool {
	return u != nil && (u.Role == RoleSuperadmin || u.Role == RoleModerator)
}

// IsSuspended reports whether the user account is currently suspended.
func (u *User) IsSuspended() bool {
	return u != nil && u.SuspendedAt != nil
}

// PublicCopy returns a shallow copy of u with internal role, suspension, and private
// account settings cleared for public timeline and profile responses.
// Keeps IsProtected, PinnedPostID, and OriginCountry (populated only when enabled by superadmin).
func (u *User) PublicCopy() *User {
	if u == nil {
		return nil
	}
	cp := *u
	if u.PinnedPostID != nil {
		id := *u.PinnedPostID
		cp.PinnedPostID = &id
	}
	cp.Role = ""
	cp.SuspendedAt = nil
	cp.DMPolicy = ""
	cp.AutoDeleteDays = 0
	cp.TOTPEnabled = false
	return &cp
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
	Liked            bool         `json:"liked"`
	Reposted         bool         `json:"reposted"`
	Bookmarked       bool         `json:"bookmarked"`
	BookmarkFolderID *int64       `json:"bookmark_folder_id,omitempty,string"`
	EditedAt         *time.Time   `json:"edited_at,omitempty"`
	EditCount        int          `json:"edit_count,omitempty"`
	Poll             *Poll        `json:"poll,omitempty"`
	IsPinned         bool         `json:"is_pinned,omitempty"`
	CreatedAt        time.Time    `json:"created_at"`
}

// NotificationType classifies chronological inbox events.
type NotificationType string

const (
	NotificationReply         NotificationType = "REPLY"
	NotificationRepost        NotificationType = "REPOST"
	NotificationQuote         NotificationType = "QUOTE"
	NotificationLike          NotificationType = "LIKE"
	NotificationMention       NotificationType = "MENTION"
	NotificationFollow        NotificationType = "FOLLOW"
	NotificationFollowRequest NotificationType = "FOLLOW_REQUEST"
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

// InstancePolicies holds live operator-configurable policies persisted in instance_settings.config_json.
type InstancePolicies struct {
	// Welcome / Identity
	WelcomeHeadline     string `json:"welcome_headline"`
	WelcomeSubheadline  string `json:"welcome_subheadline"`
	InstanceDescription string `json:"instance_description"`
	DefaultTheme        string `json:"default_theme"`
	DefaultAccent       string `json:"default_accent"`
	AllowGuestBrowsing  bool   `json:"allow_guest_browsing"`
	ContactEmail        string `json:"contact_email"`
	RulesMarkdown       string `json:"rules_markdown"`

	// Networking
	AllowedCORSOrigins []string `json:"allowed_cors_origins"`
	CookieSameSite     string   `json:"cookie_same_site"`
	ForceHTTPSCookies  bool     `json:"force_https_cookies"`

	// Content / Media
	MaxBioChars        int      `json:"max_bio_chars"`
	AllowPostLinks     bool     `json:"allow_post_links"`
	MaxMediaPerPost    int      `json:"max_media_per_post"`
	MaxMediaSizeMB     int      `json:"max_media_size_mb"`
	AllowJPEG          bool     `json:"allow_jpeg"`
	AllowPNG           bool     `json:"allow_png"`
	AllowWebP          bool     `json:"allow_webp"`
	AllowGIF           bool     `json:"allow_gif"`
	StripEXIF          bool     `json:"strip_exif"`
	MaxAltTextChars    int      `json:"max_alt_text_chars"`
	MaxHashtagsPerPost int      `json:"max_hashtags_per_post"`
	MaxMentionsPerPost int      `json:"max_mentions_per_post"`
	BlockedKeywords    []string `json:"blocked_keywords"`
	BlockedPostDomains []string `json:"blocked_post_domains"`

	// Registration / Onboarding
	MinHandleLength      int      `json:"min_handle_length"`
	MinPasswordLength    int      `json:"min_password_length"`
	ReservedHandles      []string `json:"reserved_handles"`
	AllowedEmailDomains  []string `json:"allowed_email_domains"`
	BlockedEmailDomains  []string `json:"blocked_email_domains"`
	DefaultFollowHandles []string `json:"default_follow_handles"`

	// Timeline / Cache
	FanoutCelebrityThreshold int  `json:"fanout_celebrity_threshold"`
	HomeTimelineCacheDepth   int  `json:"home_timeline_cache_depth"`
	GlobalTimelineCacheDepth int  `json:"global_timeline_cache_depth"`
	EnableGlobalLatestTab    bool `json:"enable_global_latest_tab"`
	EnableViewCounters       bool `json:"enable_view_counters"`
	ViewDedupWindowHours     int  `json:"view_dedup_window_hours"`
	ViewFlushIntervalSec     int  `json:"view_flush_interval_sec"`

	// Security / Rate Limits
	RateLimitRPS          int      `json:"rate_limit_rps"`
	PostsPerHourLimit     int      `json:"posts_per_hour_limit"`
	RepliesPerHourLimit   int      `json:"replies_per_hour_limit"`
	FollowsPerHourLimit   int      `json:"follows_per_hour_limit"`
	LoginAttemptsPer15m   int      `json:"login_attempts_per_15m"`
	SessionTTLHours       int      `json:"session_ttl_hours"`
	MaxSessionsPerUser    int      `json:"max_sessions_per_user"`
	NewAccountCooldownMin int      `json:"new_account_cooldown_min"`
	BlockedIPs            []string `json:"blocked_ips"`
	AllowedIPs            []string `json:"allowed_ips"`

	// Self-Hosted SMTP (operator's own mail server only)
	SMTPEnabled  bool   `json:"smtp_enabled"`
	SMTPHost     string `json:"smtp_host"`
	SMTPPort     int    `json:"smtp_port"`
	SMTPUsername string `json:"smtp_username"`
	SMTPPassword string `json:"smtp_password"`
	SMTPFrom     string `json:"smtp_from"`
	SMTPTLS      bool   `json:"smtp_tls"`

	// Offline GeoIP & Country-of-Origin Metadata (default OFF, zero external services)
	GeoBlockEnabled       bool     `json:"geo_block_enabled"`
	GeoBlockMode          string   `json:"geo_block_mode"`
	GeoBlockScope         string   `json:"geo_block_scope"`
	GeoBlockCountries     []string `json:"geo_block_countries"`
	GeoBlockTrustHeader   bool     `json:"geo_block_trust_header"`
	ShowAccountCountryTag bool     `json:"show_account_country_tag"`

	// v2 Feature Toggles
	EnablePostEditing       bool `json:"enable_post_editing"`
	PostEditWindowMin       int  `json:"post_edit_window_min"`
	EnablePolls             bool `json:"enable_polls"`
	Enable2FA               bool `json:"enable_2fa"`
	RequireStaff2FA         bool `json:"require_staff_2fa"`
	EnableProtectedAccounts bool `json:"enable_protected_accounts"`
	EnableRSS               bool `json:"enable_rss"`
	EnableDMs               bool `json:"enable_dms"`
}

// DefaultInstancePolicies returns the canonical defaults for InstancePolicies.
func DefaultInstancePolicies() InstancePolicies {
	return InstancePolicies{
		WelcomeHeadline:          "Happening now.",
		WelcomeSubheadline:       "Join today. Reverse-chronological posts, zero algorithms, zero bio links.",
		InstanceDescription:      "",
		DefaultTheme:             "lights-out",
		DefaultAccent:            "blue",
		AllowGuestBrowsing:       true,
		ContactEmail:             "",
		RulesMarkdown:            "",
		AllowedCORSOrigins:       []string{},
		CookieSameSite:           "lax",
		ForceHTTPSCookies:        false,
		MaxBioChars:              160,
		AllowPostLinks:           true,
		MaxMediaPerPost:          4,
		MaxMediaSizeMB:           10,
		AllowJPEG:                true,
		AllowPNG:                 true,
		AllowWebP:                true,
		AllowGIF:                 true,
		StripEXIF:                true,
		MaxAltTextChars:          1000,
		MaxHashtagsPerPost:       10,
		MaxMentionsPerPost:       10,
		BlockedKeywords:          []string{},
		BlockedPostDomains:       []string{},
		MinHandleLength:          3,
		MinPasswordLength:        8,
		ReservedHandles:          []string{},
		AllowedEmailDomains:      []string{},
		BlockedEmailDomains:      []string{},
		DefaultFollowHandles:     []string{},
		FanoutCelebrityThreshold: 500,
		HomeTimelineCacheDepth:   800,
		GlobalTimelineCacheDepth: 2000,
		EnableGlobalLatestTab:    true,
		EnableViewCounters:       true,
		ViewDedupWindowHours:     24,
		ViewFlushIntervalSec:     2,
		RateLimitRPS:             100,
		PostsPerHourLimit:        120,
		RepliesPerHourLimit:      240,
		FollowsPerHourLimit:      150,
		LoginAttemptsPer15m:      15,
		SessionTTLHours:          720,
		MaxSessionsPerUser:       10,
		NewAccountCooldownMin:    0,
		BlockedIPs:               []string{},
		AllowedIPs:               []string{},
		SMTPEnabled:              false,
		SMTPHost:                 "",
		SMTPPort:                 587,
		SMTPUsername:             "",
		SMTPPassword:             "",
		SMTPFrom:                 "",
		SMTPTLS:                  true,
		GeoBlockEnabled:          false,
		GeoBlockMode:             GeoBlockModeBlocklist,
		GeoBlockScope:            GeoBlockScopeAll,
		GeoBlockCountries:        []string{},
		GeoBlockTrustHeader:      false,
		ShowAccountCountryTag:    false,
		EnablePostEditing:        true,
		PostEditWindowMin:        15,
		EnablePolls:              true,
		Enable2FA:                true,
		RequireStaff2FA:          false,
		EnableProtectedAccounts:  true,
		EnableRSS:                true,
		EnableDMs:                true,
	}
}

// MaskedCopy returns a deep-sliced copy of p with SMTPPassword replaced by MaskedSecretSentinel when set.
func (p InstancePolicies) MaskedCopy() InstancePolicies {
	cp := p
	cp.AllowedCORSOrigins = cloneStringsNonNil(p.AllowedCORSOrigins)
	cp.BlockedKeywords = cloneStringsNonNil(p.BlockedKeywords)
	cp.BlockedPostDomains = cloneStringsNonNil(p.BlockedPostDomains)
	cp.ReservedHandles = cloneStringsNonNil(p.ReservedHandles)
	cp.AllowedEmailDomains = cloneStringsNonNil(p.AllowedEmailDomains)
	cp.BlockedEmailDomains = cloneStringsNonNil(p.BlockedEmailDomains)
	cp.DefaultFollowHandles = cloneStringsNonNil(p.DefaultFollowHandles)
	cp.BlockedIPs = cloneStringsNonNil(p.BlockedIPs)
	cp.AllowedIPs = cloneStringsNonNil(p.AllowedIPs)
	cp.GeoBlockCountries = cloneStringsNonNil(p.GeoBlockCountries)
	if cp.SMTPPassword != "" {
		cp.SMTPPassword = MaskedSecretSentinel
	}
	return cp
}

func cloneStringsNonNil(src []string) []string {
	if len(src) == 0 {
		return []string{}
	}
	dst := make([]string, len(src))
	copy(dst, src)
	return dst
}

// InstancePoliciesPatch supports partial updates to InstancePolicies without overwriting omitted fields.
type InstancePoliciesPatch struct {
	WelcomeHeadline          *string   `json:"welcome_headline,omitempty"`
	WelcomeSubheadline       *string   `json:"welcome_subheadline,omitempty"`
	InstanceDescription      *string   `json:"instance_description,omitempty"`
	DefaultTheme             *string   `json:"default_theme,omitempty"`
	DefaultAccent            *string   `json:"default_accent,omitempty"`
	AllowGuestBrowsing       *bool     `json:"allow_guest_browsing,omitempty"`
	ContactEmail             *string   `json:"contact_email,omitempty"`
	RulesMarkdown            *string   `json:"rules_markdown,omitempty"`
	AllowedCORSOrigins       *[]string `json:"allowed_cors_origins,omitempty"`
	CookieSameSite           *string   `json:"cookie_same_site,omitempty"`
	ForceHTTPSCookies        *bool     `json:"force_https_cookies,omitempty"`
	MaxBioChars              *int      `json:"max_bio_chars,omitempty"`
	AllowPostLinks           *bool     `json:"allow_post_links,omitempty"`
	MaxMediaPerPost          *int      `json:"max_media_per_post,omitempty"`
	MaxMediaSizeMB           *int      `json:"max_media_size_mb,omitempty"`
	AllowJPEG                *bool     `json:"allow_jpeg,omitempty"`
	AllowPNG                 *bool     `json:"allow_png,omitempty"`
	AllowWebP                *bool     `json:"allow_webp,omitempty"`
	AllowGIF                 *bool     `json:"allow_gif,omitempty"`
	StripEXIF                *bool     `json:"strip_exif,omitempty"`
	MaxAltTextChars          *int      `json:"max_alt_text_chars,omitempty"`
	MaxHashtagsPerPost       *int      `json:"max_hashtags_per_post,omitempty"`
	MaxMentionsPerPost       *int      `json:"max_mentions_per_post,omitempty"`
	BlockedKeywords          *[]string `json:"blocked_keywords,omitempty"`
	BlockedPostDomains       *[]string `json:"blocked_post_domains,omitempty"`
	MinHandleLength          *int      `json:"min_handle_length,omitempty"`
	MinPasswordLength        *int      `json:"min_password_length,omitempty"`
	ReservedHandles          *[]string `json:"reserved_handles,omitempty"`
	AllowedEmailDomains      *[]string `json:"allowed_email_domains,omitempty"`
	BlockedEmailDomains      *[]string `json:"blocked_email_domains,omitempty"`
	DefaultFollowHandles     *[]string `json:"default_follow_handles,omitempty"`
	FanoutCelebrityThreshold *int      `json:"fanout_celebrity_threshold,omitempty"`
	HomeTimelineCacheDepth   *int      `json:"home_timeline_cache_depth,omitempty"`
	GlobalTimelineCacheDepth *int      `json:"global_timeline_cache_depth,omitempty"`
	EnableGlobalLatestTab    *bool     `json:"enable_global_latest_tab,omitempty"`
	EnableViewCounters       *bool     `json:"enable_view_counters,omitempty"`
	ViewDedupWindowHours     *int      `json:"view_dedup_window_hours,omitempty"`
	ViewFlushIntervalSec     *int      `json:"view_flush_interval_sec,omitempty"`
	RateLimitRPS             *int      `json:"rate_limit_rps,omitempty"`
	PostsPerHourLimit        *int      `json:"posts_per_hour_limit,omitempty"`
	RepliesPerHourLimit      *int      `json:"replies_per_hour_limit,omitempty"`
	FollowsPerHourLimit      *int      `json:"follows_per_hour_limit,omitempty"`
	LoginAttemptsPer15m      *int      `json:"login_attempts_per_15m,omitempty"`
	SessionTTLHours          *int      `json:"session_ttl_hours,omitempty"`
	MaxSessionsPerUser       *int      `json:"max_sessions_per_user,omitempty"`
	NewAccountCooldownMin    *int      `json:"new_account_cooldown_min,omitempty"`
	BlockedIPs               *[]string `json:"blocked_ips,omitempty"`
	AllowedIPs               *[]string `json:"allowed_ips,omitempty"`
	SMTPEnabled              *bool     `json:"smtp_enabled,omitempty"`
	SMTPHost                 *string   `json:"smtp_host,omitempty"`
	SMTPPort                 *int      `json:"smtp_port,omitempty"`
	SMTPUsername             *string   `json:"smtp_username,omitempty"`
	SMTPPassword             *string   `json:"smtp_password,omitempty"`
	SMTPFrom                 *string   `json:"smtp_from,omitempty"`
	SMTPTLS                  *bool     `json:"smtp_tls,omitempty"`
	GeoBlockEnabled          *bool     `json:"geo_block_enabled,omitempty"`
	GeoBlockMode             *string   `json:"geo_block_mode,omitempty"`
	GeoBlockScope            *string   `json:"geo_block_scope,omitempty"`
	GeoBlockCountries        *[]string `json:"geo_block_countries,omitempty"`
	GeoBlockTrustHeader      *bool     `json:"geo_block_trust_header,omitempty"`
	ShowAccountCountryTag    *bool     `json:"show_account_country_tag,omitempty"`
	EnablePostEditing        *bool     `json:"enable_post_editing,omitempty"`
	PostEditWindowMin        *int      `json:"post_edit_window_min,omitempty"`
	EnablePolls              *bool     `json:"enable_polls,omitempty"`
	Enable2FA                *bool     `json:"enable_2fa,omitempty"`
	RequireStaff2FA          *bool     `json:"require_staff_2fa,omitempty"`
	EnableProtectedAccounts  *bool     `json:"enable_protected_accounts,omitempty"`
	EnableRSS                *bool     `json:"enable_rss,omitempty"`
	EnableDMs                *bool     `json:"enable_dms,omitempty"`
}

// ServerConfig exposes runtime capabilities and public policy invariants to clients.
type ServerConfig struct {
	Name                    string `json:"name"`
	MaxPostChars            int    `json:"max_post_chars"`
	MaxMediaPerPost         int    `json:"max_media_per_post"`
	BioLinksAllowed         bool   `json:"bio_links_allowed"`
	FeedOrder               string `json:"feed_order"`
	SetupCompleted          bool   `json:"setup_completed"`
	PublicURL               string `json:"public_url"`
	PublicDomain            string `json:"public_domain"`
	BasePath                string `json:"base_path"`
	RegistrationMode        string `json:"registration_mode"`
	DBMode                  string `json:"db_mode"`
	CacheMode               string `json:"cache_mode"`
	TrustProxy              bool   `json:"trust_proxy"`
	AutoTLS                 bool   `json:"auto_tls"`
	WelcomeHeadline         string `json:"welcome_headline"`
	WelcomeSubheadline      string `json:"welcome_subheadline"`
	InstanceDescription     string `json:"instance_description"`
	DefaultTheme            string `json:"default_theme"`
	DefaultAccent           string `json:"default_accent"`
	AllowGuestBrowsing      bool   `json:"allow_guest_browsing"`
	EnableGlobalLatestTab   bool   `json:"enable_global_latest_tab"`
	EnableViewCounters      bool   `json:"enable_view_counters"`
	MaxBioChars             int    `json:"max_bio_chars"`
	AllowPostLinks          bool   `json:"allow_post_links"`
	ContactEmail            string `json:"contact_email"`
	HasRules                bool   `json:"has_rules"`
	BootstrapMode           bool   `json:"bootstrap_mode"`
	ShowAccountCountryTag   bool   `json:"show_account_country_tag"`
	EnablePostEditing       bool   `json:"enable_post_editing"`
	PostEditWindowMin       int    `json:"post_edit_window_min"`
	EnablePolls             bool   `json:"enable_polls"`
	Enable2FA               bool   `json:"enable_2fa"`
	EnableProtectedAccounts bool   `json:"enable_protected_accounts"`
	EnableRSS               bool   `json:"enable_rss"`
	EnableDMs               bool   `json:"enable_dms"`
}

// InstanceSettings represents the singleton live runtime configuration persisted in PostgreSQL.
type InstanceSettings struct {
	SetupCompleted   bool             `json:"setup_completed"`
	InstanceName     string           `json:"instance_name"`
	PublicURL        string           `json:"public_url"`
	PublicDomain     string           `json:"public_domain"`
	MaxPostChars     int              `json:"max_post_chars"`
	RegistrationMode string           `json:"registration_mode"`
	TrustProxy       bool             `json:"trust_proxy"`
	AutoTLS          bool             `json:"auto_tls"`
	Policies         InstancePolicies `json:"policies"`
	SetupCompletedAt *time.Time       `json:"setup_completed_at,omitempty"`
	UpdatedAt        time.Time        `json:"updated_at"`
}

// SetupStatus summarizes first-run wizard state and detected host/origin metadata.
type SetupStatus struct {
	SetupCompleted         bool   `json:"setup_completed"`
	SetupTokenRequired     bool   `json:"setup_token_required"`
	DetectedOrigin         string `json:"detected_origin"`
	DetectedHost           string `json:"detected_host"`
	InstanceName           string `json:"instance_name"`
	PublicURL              string `json:"public_url"`
	PublicDomain           string `json:"public_domain"`
	MaxPostChars           int    `json:"max_post_chars"`
	RegistrationMode       string `json:"registration_mode"`
	TrustProxy             bool   `json:"trust_proxy"`
	AutoTLS                bool   `json:"auto_tls"`
	DBMode                 string `json:"db_mode"`
	CacheMode              string `json:"cache_mode"`
	LocalPostgresAvailable bool   `json:"local_postgres_available"`
	BootstrapMode          bool   `json:"bootstrap_mode"`
}

// SetupCompleteRequest is the payload submitted by the one-time /setup wizard.
type SetupCompleteRequest struct {
	SetupToken       string `json:"setup_token"`
	Handle           string `json:"handle"`
	Email            string `json:"email"`
	Password         string `json:"password"`
	DisplayName      string `json:"display_name"`
	InstanceName     string `json:"instance_name"`
	PublicURL        string `json:"public_url"`
	PublicDomain     string `json:"public_domain"`
	MaxPostChars     int    `json:"max_post_chars"`
	RegistrationMode string `json:"registration_mode"`
	TrustProxy       bool   `json:"trust_proxy"`
	AutoTLS          bool   `json:"auto_tls"`
	SeedDemo         bool   `json:"seed_demo"`
	DBMode           string `json:"db_mode,omitempty"`
	DatabaseURL      string `json:"database_url,omitempty"`
	CacheMode        string `json:"cache_mode,omitempty"`
	RedisURL         string `json:"redis_url,omitempty"`
}

// AdminSettingsPatch holds partial runtime configuration updates applied via /admin or /setup.
type AdminSettingsPatch struct {
	InstanceName     *string                `json:"instance_name,omitempty"`
	PublicURL        *string                `json:"public_url,omitempty"`
	PublicDomain     *string                `json:"public_domain,omitempty"`
	MaxPostChars     *int                   `json:"max_post_chars,omitempty"`
	RegistrationMode *string                `json:"registration_mode,omitempty"`
	TrustProxy       *bool                  `json:"trust_proxy,omitempty"`
	AutoTLS          *bool                  `json:"auto_tls,omitempty"`
	Policies         *InstancePoliciesPatch `json:"policies,omitempty"`
}

// InviteCode represents a single-use or multi-use registration invite issued by a superadmin.
type InviteCode struct {
	Code      string     `json:"code"`
	CreatedBy int64      `json:"created_by,string"`
	Note      string     `json:"note"`
	MaxUses   int        `json:"max_uses"`
	UseCount  int        `json:"use_count"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// PoolStats exposes strictly operational PostgreSQL connection pool metrics.
type PoolStats struct {
	AcquiredConns int32 `json:"acquired_conns"`
	IdleConns     int32 `json:"idle_conns"`
	TotalConns    int32 `json:"total_conns"`
	MaxConns      int32 `json:"max_conns"`
}

// AdminOverview exposes strictly operational instance telemetry (zero user reach or engagement analytics).
type AdminOverview struct {
	TotalUsers        int64     `json:"total_users"`
	ActivePosts       int64     `json:"active_posts"`
	MediaFileCount    int64     `json:"media_file_count"`
	MediaDiskBytes    int64     `json:"media_disk_bytes"`
	OpenReportsCount  int64     `json:"open_reports_count"`
	PoolAcquiredConns int32     `json:"pool_acquired_conns"`
	PoolIdleConns     int32     `json:"pool_idle_conns"`
	PoolTotalConns    int32     `json:"pool_total_conns"`
	PoolMaxConns      int32     `json:"pool_max_conns"`
	Pool              PoolStats `json:"pool"`
	DBMode            string    `json:"db_mode"`
	CacheMode         string    `json:"cache_mode"`
	UptimeSeconds     int64     `json:"uptime_seconds"`
	GoVersion         string    `json:"go_version"`
}

// Report represents a user-submitted moderation report against a post or account.
type Report struct {
	ID               int64      `json:"id,string"`
	ReporterID       int64      `json:"reporter_id,string"`
	ReporterHandle   string     `json:"reporter_handle,omitempty"`
	TargetUserID     *int64     `json:"target_user_id,omitempty,string"`
	TargetUserHandle string     `json:"target_user_handle,omitempty"`
	TargetPostID     *int64     `json:"target_post_id,omitempty,string"`
	TargetPostBody   string     `json:"target_post_body,omitempty"`
	Reason           string     `json:"reason"`
	Details          string     `json:"details"`
	Status           string     `json:"status"`
	ResolvedBy       *int64     `json:"resolved_by,omitempty,string"`
	ResolvedByHandle string     `json:"resolved_by_handle,omitempty"`
	ResolutionNote   string     `json:"resolution_note,omitempty"`
	ResolvedAt       *time.Time `json:"resolved_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
}

// CreateReportRequest is submitted by an authenticated user to report a post or account.
type CreateReportRequest struct {
	TargetUserHandle string `json:"target_user_handle,omitempty"`
	TargetUserID     *int64 `json:"target_user_id,omitempty,string"`
	TargetPostID     *int64 `json:"target_post_id,omitempty,string"`
	Reason           string `json:"reason"`
	Details          string `json:"details"`
}

// ResolveReportRequest is submitted by staff to dismiss or take action on a report.
type ResolveReportRequest struct {
	Action         string `json:"action"` // dismiss | delete_post | suspend_user | delete_and_suspend
	ResolutionNote string `json:"resolution_note"`
}

// AuditLogEntry records a superadmin or moderation control plane action.
type AuditLogEntry struct {
	ID          int64          `json:"id,string"`
	ActorID     int64          `json:"actor_id,string"`
	ActorHandle string         `json:"actor_handle"`
	Action      string         `json:"action"`
	TargetType  string         `json:"target_type"`
	TargetID    string         `json:"target_id"`
	Summary     string         `json:"summary"`
	Details     map[string]any `json:"details"`
	IPAddress   string         `json:"ip_address"`
	CreatedAt   time.Time      `json:"created_at"`
}

// BootstrapConfig persists storage backend choices made during pre-boot /setup in {dataDir}/bootstrap.json.
type BootstrapConfig struct {
	DBMode      string `json:"db_mode"`
	DatabaseURL string `json:"database_url,omitempty"`
	CacheMode   string `json:"cache_mode"`
	RedisURL    string `json:"redis_url,omitempty"`
}

// DBTestRequest tests connectivity to a PostgreSQL DSN before committing setup.
type DBTestRequest struct {
	DatabaseURL string `json:"database_url"`
	SetupToken  string `json:"setup_token,omitempty"`
}

// DBTestResponse reports PostgreSQL connection probe results.
type DBTestResponse struct {
	OK        bool   `json:"ok"`
	Version   string `json:"version,omitempty"`
	LatencyMs int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// CacheTestRequest tests connectivity to a Redis URL before committing setup.
type CacheTestRequest struct {
	RedisURL   string `json:"redis_url"`
	SetupToken string `json:"setup_token,omitempty"`
}

// CacheTestResponse reports Redis connection probe results.
type CacheTestResponse struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// SMTPTestRequest tests connectivity to the operator's self-hosted SMTP server.
type SMTPTestRequest struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	TLS      bool   `json:"tls"`
}

// SMTPTestResponse reports SMTP connection probe results.
type SMTPTestResponse struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms"`
	Message   string `json:"message,omitempty"`
	Error     string `json:"error,omitempty"`
}

// MaintenanceResult summarizes a superadmin maintenance operation.
type MaintenanceResult struct {
	Action   string `json:"action"`
	Affected int64  `json:"affected"`
	Message  string `json:"message"`
}

// ErrorCode is a standardized machine-readable API error identifier.
type ErrorCode string

const (
	ErrCodeBioLinksForbidden  ErrorCode = "BIO_LINKS_FORBIDDEN"
	ErrCodePostTooLong        ErrorCode = "POST_TOO_LONG"
	ErrCodePostEmpty          ErrorCode = "POST_EMPTY"
	ErrCodeUnauthorized       ErrorCode = "UNAUTHORIZED"
	ErrCodeForbidden          ErrorCode = "FORBIDDEN"
	ErrCodeNotFound           ErrorCode = "NOT_FOUND"
	ErrCodeConflict           ErrorCode = "CONFLICT"
	ErrCodeRateLimited        ErrorCode = "RATE_LIMITED"
	ErrCodeValidationError    ErrorCode = "VALIDATION_ERROR"
	ErrCodeBlocked            ErrorCode = "BLOCKED"
	ErrCodeInternal           ErrorCode = "INTERNAL_ERROR"
	ErrCodeRegistrationClosed ErrorCode = "REGISTRATION_CLOSED"
	ErrCodeInvalidInvite      ErrorCode = "INVALID_INVITE"
	ErrCodeSetupCompleted     ErrorCode = "SETUP_COMPLETED"
	ErrCodeInvalidSetupToken  ErrorCode = "INVALID_SETUP_TOKEN"
	ErrCodeAccountSuspended   ErrorCode = "ACCOUNT_SUSPENDED"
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

func ErrRegistrationClosed(msg string) *AppError {
	if msg == "" {
		msg = "New account registrations are currently closed"
	}
	return NewAppError(http.StatusForbidden, ErrCodeRegistrationClosed, msg)
}

func ErrInvalidInvite(msg string) *AppError {
	if msg == "" {
		msg = "Invite code is invalid, expired, or has already been used"
	}
	return NewAppError(http.StatusUnprocessableEntity, ErrCodeInvalidInvite, msg)
}

func ErrSetupCompleted() *AppError {
	return NewAppError(http.StatusConflict, ErrCodeSetupCompleted, "Instance setup has already been completed")
}

func ErrInvalidSetupToken() *AppError {
	return NewAppError(http.StatusForbidden, ErrCodeInvalidSetupToken, "Invalid or expired setup token")
}

func ErrAccountSuspended() *AppError {
	return NewAppError(http.StatusForbidden, ErrCodeAccountSuspended, "Account has been suspended")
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
