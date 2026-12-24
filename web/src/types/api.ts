/**
 * Tersewire API TypeScript Contract
 *
 * Matches backend JSON serialization in internal/model/model.go.
 * All 64-bit Snowflake IDs are serialized as strings to preserve precision in JS.
 * Zero verification badges, zero website/bio-link fields, zero algorithmic ranking fields.
 */

export type RegistrationMode = 'open' | 'invite_only' | 'closed';

/** Strictly internal authorization role; NEVER rendered as a public badge. */
export type UserRole = 'user' | 'moderator' | 'superadmin';

/** Display Preferences */
export type ThemeMode = 'lights-out' | 'dim' | 'light';
export type AccentColor = 'blue' | 'yellow' | 'pink' | 'purple' | 'orange' | 'green';
export type FontSizeMode = 'compact' | 'default' | 'large';

/** v2 Policy & Privacy Enums */
export type DMPolicy = 'everyone' | 'following' | 'nobody';
export type GeoBlockMode = 'blocklist' | 'allowlist';
export type GeoBlockScope = 'all' | 'register' | 'write';
export type MutedWordMatchMode = 'contains' | 'whole_word' | 'hashtag';
export type MutedWordScope = 'timelines' | 'notifications' | 'both';

export interface User {
  id: string;
  handle: string;
  display_name: string;
  bio: string;
  location: string;
  avatar_url: string;
  banner_url: string;
  follower_count: number;
  following_count: number;
  post_count: number;
  created_at: string;
  /** Plain muted monochrome metadata; populated ONLY when superadmin enables show_account_country_tag. */
  origin_country?: string;
  is_protected?: boolean;
  follow_request_pending?: boolean;
  pinned_post_id?: string | null;
  dm_policy?: DMPolicy | string;
  auto_delete_days?: number;
  totp_enabled?: boolean;
  /** Strictly internal authorization role; NEVER rendered as a public badge. */
  role?: 'moderator' | 'superadmin';
  suspended_at?: string | null;
  is_following?: boolean;
  is_followed_by?: boolean;
  is_blocking?: boolean;
  is_muting?: boolean;
}

export interface Media {
  id: string;
  url: string;
  mime_type: string;
  width: number;
  height: number;
  alt_text: string;
}

export interface PostEntities {
  mentions: string[];
  hashtags: string[];
  urls: string[];
}

export interface PostEdit {
  id: string;
  post_id: string;
  previous_body: string;
  edited_at: string;
}

export interface PollOption {
  position: number;
  label: string;
  vote_count: number;
  percent?: number;
}

export interface Poll {
  post_id: string;
  options: PollOption[];
  total_votes: number;
  viewer_vote?: number | null;
  expires_at: string;
  expired: boolean;
  created_at: string;
}

export interface CreatePollInput {
  options: string[];
  duration_min: number;
}

export interface Post {
  id: string;
  author_id: string;
  author: User;
  body: string;
  entities: PostEntities;
  in_reply_to_post_id?: string;
  in_reply_to_user_id?: string;
  in_reply_to_handle?: string;
  conversation_id: string;
  repost_of_id?: string;
  repost_of?: Post;
  quote_of_id?: string;
  quote_of?: Post;
  media: Media[];
  reply_count: number;
  repost_count: number;
  quote_count: number;
  like_count: number;
  bookmark_count: number;
  view_count: number;
  liked: boolean;
  reposted: boolean;
  bookmarked: boolean;
  bookmark_folder_id?: string | null;
  edited_at?: string | null;
  edit_count?: number;
  poll?: Poll | null;
  is_pinned?: boolean;
  created_at: string;
}

export type NotificationType =
  | 'LIKE'
  | 'REPOST'
  | 'REPLY'
  | 'QUOTE'
  | 'MENTION'
  | 'FOLLOW'
  | 'FOLLOW_REQUEST';

export interface Notification {
  id: string;
  type: NotificationType;
  actor: User;
  post?: Post;
  read: boolean;
  created_at: string;
}

export interface ActiveTag {
  tag: string;
  post_count: number;
}

export interface InstancePolicies {
  // Welcome / Identity
  welcome_headline: string;
  welcome_subheadline: string;
  instance_description: string;
  default_theme: ThemeMode | string;
  default_accent: AccentColor | string;
  allow_guest_browsing: boolean;
  contact_email: string;
  rules_markdown: string;

  // Networking
  allowed_cors_origins: string[];
  cookie_same_site: string;
  force_https_cookies: boolean;

  // Content / Media
  max_bio_chars: number;
  allow_post_links: boolean;
  max_media_per_post: number;
  max_media_size_mb: number;
  allow_jpeg: boolean;
  allow_png: boolean;
  allow_webp: boolean;
  allow_gif: boolean;
  strip_exif: boolean;
  max_alt_text_chars: number;
  max_hashtags_per_post: number;
  max_mentions_per_post: number;
  blocked_keywords: string[];
  blocked_post_domains: string[];

  // Registration / Onboarding
  min_handle_length: number;
  min_password_length: number;
  reserved_handles: string[];
  allowed_email_domains: string[];
  blocked_email_domains: string[];
  default_follow_handles: string[];

  // Timeline / Cache
  fanout_celebrity_threshold: number;
  home_timeline_cache_depth: number;
  global_timeline_cache_depth: number;
  enable_global_latest_tab: boolean;
  enable_view_counters: boolean;
  view_dedup_window_hours: number;
  view_flush_interval_sec: number;

  // Security / Rate Limits
  rate_limit_rps: number;
  posts_per_hour_limit: number;
  replies_per_hour_limit: number;
  follows_per_hour_limit: number;
  login_attempts_per_15m: number;
  session_ttl_hours: number;
  max_sessions_per_user: number;
  new_account_cooldown_min: number;
  blocked_ips: string[];
  allowed_ips: string[];

  // Self-Hosted SMTP (operator's own mail server only)
  smtp_enabled: boolean;
  smtp_host: string;
  smtp_port: number;
  smtp_username: string;
  smtp_password: string;
  smtp_from: string;
  smtp_tls: boolean;

  // Offline GeoIP & Country-of-Origin Metadata (default OFF, zero external services)
  geo_block_enabled: boolean;
  geo_block_mode: GeoBlockMode | string;
  geo_block_scope: GeoBlockScope | string;
  geo_block_countries: string[];
  geo_block_trust_header: boolean;
  show_account_country_tag: boolean;

  // v2 Feature Toggles
  enable_post_editing: boolean;
  post_edit_window_min: number;
  enable_polls: boolean;
  enable_2fa: boolean;
  require_staff_2fa: boolean;
  enable_protected_accounts: boolean;
  enable_rss: boolean;
  enable_dms: boolean;
}

export type InstancePoliciesPatch = Partial<InstancePolicies>;

export interface ServerConfig {
  name: string;
  max_post_chars: number;
  max_media_per_post: number;
  bio_links_allowed: boolean;
  feed_order: 'reverse_chronological' | string;
  setup_completed: boolean;
  public_url: string;
  public_domain: string;
  base_path: string;
  registration_mode: RegistrationMode;
  db_mode: string;
  cache_mode: string;
  trust_proxy: boolean;
  auto_tls: boolean;
  welcome_headline: string;
  welcome_subheadline: string;
  instance_description: string;
  default_theme: ThemeMode | string;
  default_accent: AccentColor | string;
  allow_guest_browsing: boolean;
  enable_global_latest_tab: boolean;
  enable_view_counters: boolean;
  max_bio_chars: number;
  allow_post_links: boolean;
  contact_email: string;
  has_rules: boolean;
  bootstrap_mode: boolean;
  show_account_country_tag: boolean;
  enable_post_editing: boolean;
  post_edit_window_min: number;
  enable_polls: boolean;
  enable_2fa: boolean;
  enable_protected_accounts: boolean;
  enable_rss: boolean;
  enable_dms: boolean;
}

export interface RulesResponse {
  rules_markdown: string;
  contact_email: string;
}

export interface InstanceSettings {
  setup_completed: boolean;
  instance_name: string;
  public_url: string;
  public_domain: string;
  max_post_chars: number;
  registration_mode: RegistrationMode;
  trust_proxy: boolean;
  auto_tls: boolean;
  policies: InstancePolicies;
  setup_completed_at?: string | null;
  updated_at: string;
}

export interface SetupStatus {
  setup_completed: boolean;
  setup_token_required: boolean;
  detected_origin: string;
  detected_host: string;
  instance_name: string;
  public_url: string;
  public_domain: string;
  max_post_chars: number;
  registration_mode: RegistrationMode;
  trust_proxy: boolean;
  auto_tls: boolean;
  db_mode: string;
  cache_mode: string;
  local_postgres_available: boolean;
  bootstrap_mode: boolean;
  data_dir?: string;
}

export interface SetupCompleteDTO {
  setup_token: string;
  handle: string;
  email: string;
  password: string;
  display_name: string;
  instance_name: string;
  public_url: string;
  public_domain: string;
  max_post_chars: number;
  registration_mode: RegistrationMode;
  trust_proxy: boolean;
  auto_tls: boolean;
  seed_demo: boolean;
  db_mode?: 'embedded' | 'external' | string;
  database_url?: string;
  cache_mode?: 'embedded' | 'external' | string;
  redis_url?: string;
  welcome_headline?: string;
  allow_guest_browsing?: boolean;
}

export interface SeedSummary {
  skipped?: boolean;
  users_created?: number;
  follows_added?: number;
  posts_created?: number;
  views_flushed?: number;
  demo_password?: string;
}

export interface SetupCompleteResponse {
  user: User;
  token: string;
  config: ServerConfig;
  seeded?: SeedSummary | null;
}

export interface AdminSettingsPatch {
  instance_name?: string;
  public_url?: string;
  public_domain?: string;
  max_post_chars?: number;
  registration_mode?: RegistrationMode;
  trust_proxy?: boolean;
  auto_tls?: boolean;
  policies?: InstancePoliciesPatch;
}

export interface CreateInviteDTO {
  note?: string;
  max_uses?: number;
  ttl_hours?: number;
}

export interface InviteCode {
  code: string;
  created_by: string;
  note: string;
  max_uses: number;
  use_count: number;
  expires_at?: string | null;
  revoked_at?: string | null;
  created_at: string;
}

/** Strictly operational PostgreSQL connection pool metrics. */
export interface PoolStats {
  acquired_conns: number;
  idle_conns: number;
  total_conns: number;
  max_conns: number;
}

/** Strictly operational telemetry (zero user reach or engagement analytics). */
export interface AdminOverview {
  total_users: number;
  active_posts: number;
  media_file_count: number;
  media_disk_bytes: number;
  open_reports_count: number;
  pool_acquired_conns: number;
  pool_idle_conns: number;
  pool_total_conns: number;
  pool_max_conns: number;
  pool: PoolStats;
  db_mode: string;
  cache_mode: string;
  uptime_seconds: number;
  go_version: string;
}

export type ReportReason = 'spam' | 'harassment' | 'impersonation' | 'illegal' | 'other';
export type ReportStatus = 'open' | 'resolved' | 'dismissed';
export type ResolveReportAction =
  | 'dismiss'
  | 'delete_post'
  | 'suspend_user'
  | 'delete_and_suspend';

export interface Report {
  id: string;
  reporter_id: string;
  reporter_handle?: string;
  target_user_id?: string | null;
  target_user_handle?: string;
  target_post_id?: string | null;
  target_post_body?: string;
  reason: ReportReason | string;
  details: string;
  status: ReportStatus | string;
  resolved_by?: string | null;
  resolved_by_handle?: string;
  resolution_note?: string;
  resolved_at?: string | null;
  created_at: string;
}

export interface CreateReportDTO {
  target_user_handle?: string;
  target_user_id?: string;
  target_post_id?: string;
  reason: ReportReason;
  details: string;
}

export interface ResolveReportDTO {
  action: ResolveReportAction;
  resolution_note: string;
}

export interface AuditLogEntry {
  id: string;
  actor_id: string;
  actor_handle: string;
  action: string;
  target_type: string;
  target_id: string;
  summary: string;
  details: Record<string, unknown>;
  ip_address: string;
  created_at: string;
}

export interface DBTestResponse {
  ok: boolean;
  version?: string;
  latency_ms: number;
  error?: string;
}

export interface CacheTestResponse {
  ok: boolean;
  latency_ms: number;
  error?: string;
}

export interface SMTPTestRequest {
  host?: string;
  port?: number;
  username?: string;
  password?: string;
  tls: boolean;
}

export interface SMTPTestResponse {
  ok: boolean;
  latency_ms: number;
  message?: string;
  error?: string;
}

export type MaintenanceAction = 'flush-views' | 'rebuild-timelines' | 'prune-sessions';

export interface MaintenanceResult {
  action: string;
  affected: number;
  message: string;
}

export interface AdminConfigExport {
  exported_at: string;
  settings: InstanceSettings;
  config: ServerConfig;
}

export interface CursorPage<T> {
  items: T[];
  next_cursor?: string;
  has_more: boolean;
}

export interface NotificationPage extends CursorPage<Notification> {
  unread_count?: number;
}

export interface ThreadResponse {
  ancestors: Post[];
  post: Post;
  replies: Post[];
  next_cursor?: string;
  has_more: boolean;
}

export type APIErrorCode =
  | 'BIO_LINKS_FORBIDDEN'
  | 'POST_TOO_LONG'
  | 'POST_EMPTY'
  | 'UNAUTHORIZED'
  | 'FORBIDDEN'
  | 'NOT_FOUND'
  | 'CONFLICT'
  | 'RATE_LIMITED'
  | 'VALIDATION_ERROR'
  | 'BLOCKED'
  | 'INTERNAL_ERROR'
  | 'REGISTRATION_CLOSED'
  | 'INVALID_INVITE'
  | 'SETUP_COMPLETED'
  | 'INVALID_SETUP_TOKEN'
  | 'ACCOUNT_SUSPENDED'
  | 'GEO_BLOCKED'
  | 'EDIT_WINDOW_EXPIRED'
  | 'POLL_CLOSED'
  | 'DM_DISABLED'
  | 'INVALID_TOTP'
  | string;

export interface APIError {
  error: {
    code: APIErrorCode;
    message: string;
  };
}

export interface TimelineEvent {
  type: 'new_post' | 'notification' | 'post_deleted' | 'dm_message' | string;
  post_id?: string;
  author_id?: string;
  notification_id?: string;
}

/* ============================================================================
 * Tersewire v2 Domain Models (Matches internal/model/v2.go & internal/geoip)
 * ============================================================================ */

export interface FollowRequest {
  requester_id: string;
  target_id: string;
  requester?: User;
  created_at: string;
}

export interface MutedWord {
  id: string;
  user_id: string;
  phrase: string;
  match_mode: MutedWordMatchMode | string;
  scope: MutedWordScope | string;
  expires_at?: string | null;
  created_at: string;
}

export interface BookmarkFolder {
  id: string;
  user_id: string;
  name: string;
  item_count?: number;
  created_at: string;
}

export interface PostDraft {
  id: string;
  author_id: string;
  body: string;
  media_ids: string[];
  in_reply_to_post_id?: string | null;
  quote_of_id?: string | null;
  poll_options: string[];
  poll_duration_min: number;
  scheduled_at?: string | null;
  published_post_id?: string | null;
  updated_at: string;
  created_at: string;
}

export interface UserList {
  id: string;
  owner_id: string;
  owner?: User;
  name: string;
  description: string;
  is_private: boolean;
  member_count: number;
  is_pinned?: boolean;
  created_at: string;
}

export interface StarterPack {
  id: string;
  slug: string;
  owner_id: string;
  owner?: User;
  name: string;
  description: string;
  member_count: number;
  members?: User[];
  created_at: string;
}

export interface DMConversation {
  id: string;
  user_a_id: string;
  user_b_id: string;
  other_user?: User;
  last_message_id?: string | null;
  last_message?: DMMessage | null;
  last_message_at: string;
  unread_count: number;
  created_at: string;
}

export interface DMMessage {
  id: string;
  conversation_id: string;
  sender_id: string;
  sender?: User;
  body: string;
  created_at: string;
}

export interface TimelineMarker {
  feed_key: string;
  last_read_post_id: string;
  updated_at: string;
}

export interface TOTPSetupResponse {
  secret: string;
  provisioning_uri: string;
  qr_data_uri?: string;
}

export interface CountryInfo {
  code: string;
  name: string;
}

export interface GeoIPStatus {
  loaded: boolean;
  path?: string;
  size_bytes?: number;
  build_epoch?: number;
  db_type?: string;
  enabled: boolean;
  mode: GeoBlockMode | string;
  scope: GeoBlockScope | string;
  countries_count: number;
  trust_header: boolean;
}

export interface GeoIPTestResponse {
  ip: string;
  country_code: string;
  country_name?: string;
  source: string;
  blocked: boolean;
  reason?: string;
}

export interface LoginResponse {
  user?: User;
  token?: string;
  requires_2fa?: boolean;
  challenge_token?: string;
}

/* Request DTOs */

export interface CreatePostRequest {
  body: string;
  media_ids?: string[];
  in_reply_to_post_id?: string;
  quote_of_id?: string;
  poll?: CreatePollInput;
}

export interface UpdateProfileRequest {
  display_name?: string;
  bio?: string;
  location?: string;
  avatar_url?: string;
  banner_url?: string;
}

export interface AccountSettingsPatch {
  is_protected?: boolean;
  dm_policy?: DMPolicy;
  auto_delete_days?: number;
}

export interface AddMutedWordDTO {
  phrase: string;
  match_mode?: MutedWordMatchMode;
  scope?: MutedWordScope;
  duration_hours?: number;
}

export interface DraftDTO {
  body: string;
  media_ids?: string[];
  in_reply_to_post_id?: string | null;
  quote_of_id?: string | null;
  poll_options?: string[];
  poll_duration_min?: number;
  scheduled_at?: string | null;
}

export interface CreateListDTO {
  name: string;
  description?: string;
  is_private?: boolean;
}

export interface UpdateListDTO {
  name?: string;
  description?: string;
  is_private?: boolean;
}

export interface CreateStarterPackDTO {
  name: string;
  description?: string;
  member_handles?: string[];
}

export interface LoginRequest {
  identifier: string;
  password: string;
}

export interface RegisterDTO {
  handle: string;
  display_name: string;
  email: string;
  password: string;
  invite_code?: string;
}

export type SignupRequest = RegisterDTO;
