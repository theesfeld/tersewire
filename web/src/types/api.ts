/**
 * Tersewire API TypeScript Contract
 *
 * Matches backend JSON serialization in internal/model/model.go.
 * All 64-bit Snowflake IDs are serialized as strings to preserve precision in JS.
 * Zero verification badges, zero website/bio-link fields, zero algorithmic ranking fields.
 */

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
  created_at: string;
}

export type NotificationType =
  | 'LIKE'
  | 'REPOST'
  | 'REPLY'
  | 'QUOTE'
  | 'MENTION'
  | 'FOLLOW';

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

export interface ServerConfig {
  name: string;
  max_post_chars: number;
  max_media_per_post: number;
  bio_links_allowed: boolean;
  feed_order: 'reverse_chronological' | string;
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
  | string;

export interface APIError {
  error: {
    code: APIErrorCode;
    message: string;
  };
}

export interface TimelineEvent {
  type: 'new_post' | 'notification' | 'post_deleted' | string;
  post_id?: string;
  author_id?: string;
  notification_id?: string;
}

/* Request DTOs */

export interface CreatePostRequest {
  body: string;
  media_ids?: string[];
  in_reply_to_post_id?: string;
  quote_of_id?: string;
}

export interface UpdateProfileRequest {
  display_name?: string;
  bio?: string;
  location?: string;
  avatar_url?: string;
  banner_url?: string;
}

export interface LoginRequest {
  identifier: string;
  password: string;
}

export interface SignupRequest {
  handle: string;
  display_name: string;
  email: string;
  password: string;
}

/* Display Preferences */

export type ThemeMode = 'lights-out' | 'dim' | 'light';
export type AccentColor = 'blue' | 'yellow' | 'pink' | 'purple' | 'orange' | 'green';
export type FontSizeMode = 'compact' | 'default' | 'large';
