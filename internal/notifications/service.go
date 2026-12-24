package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

const (
	defaultListLimit = 20
	maxListLimit     = 50
)

// UserBatcher resolves user profiles in bulk without circular imports with gizmoduck.
type UserBatcher interface {
	BatchGetByIDs(ctx context.Context, ids []int64) (map[int64]*model.User, error)
}

// PostHydrator hydrates post snapshots in bulk without circular imports with tweetypie.
type PostHydrator interface {
	HydratePosts(ctx context.Context, postIDs []int64, viewerID *int64) (map[int64]*model.Post, error)
}

// BlockMuteChecker returns the set of blocked/muted user IDs for a viewer without circular imports with flock.
type BlockMuteChecker interface {
	GetExcludedAuthorIDs(ctx context.Context, viewerID int64) (map[int64]struct{}, error)
}

// Service manages strictly chronological user notifications and live Redis Pub/Sub SSE delivery.
type Service struct {
	db  *pgxpool.Pool
	rdb *redis.Client
	sf  *snowflake.Generator

	mu      sync.RWMutex
	users   UserBatcher
	posts   PostHydrator
	blocker BlockMuteChecker
}

// New creates a notifications Service backed by PostgreSQL, Redis Pub/Sub, and Snowflake IDs.
func New(db *pgxpool.Pool, rdb *redis.Client, sf *snowflake.Generator) *Service {
	return &Service{
		db:  db,
		rdb: rdb,
		sf:  sf,
	}
}

// SetDependencies wires optional hydration and block/mute filtering collaborators.
func (s *Service) SetDependencies(users UserBatcher, posts PostHydrator, blocker BlockMuteChecker) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users = users
	s.posts = posts
	s.blocker = blocker
}

// SetUserBatcher sets the UserBatcher used to hydrate notification actors.
func (s *Service) SetUserBatcher(u UserBatcher) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users = u
}

// SetPostHydrator sets the PostHydrator used to hydrate notification target posts.
func (s *Service) SetPostHydrator(p PostHydrator) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.posts = p
}

// SetBlockMuteChecker sets the BlockMuteChecker used to suppress blocked/muted actors.
func (s *Service) SetBlockMuteChecker(b BlockMuteChecker) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blocker = b
}

func (s *Service) deps() (UserBatcher, PostHydrator, BlockMuteChecker) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.users, s.posts, s.blocker
}

// Notify persists a chronological notification and publishes a real-time SSE event to
// Redis Pub/Sub channel sse:user:{recipientID}. Self-notifications and notifications
// from blocked or muted actors are skipped cleanly.
func (s *Service) Notify(ctx context.Context, recipientID, actorID int64, notifType string, postID *int64) error {
	if recipientID == actorID {
		return nil
	}
	if !isValidNotificationType(notifType) {
		return model.ErrValidation(fmt.Sprintf("invalid notification type %q", notifType))
	}

	_, _, blocker := s.deps()
	if blocker != nil {
		excluded, err := blocker.GetExcludedAuthorIDs(ctx, recipientID)
		if err != nil {
			return fmt.Errorf("check excluded authors: %w", err)
		}
		if _, skip := excluded[actorID]; skip {
			return nil
		}
	}

	id, err := s.sf.NextID()
	if err != nil {
		return fmt.Errorf("generate notification snowflake id: %w", err)
	}

	// Enforce global PostgreSQL lock DAG: Tier 1 (posts) -> Tier 5 (users id ASC) -> Tier 6 (notifications).
	// Without explicit pre-locking, PG16 FK triggers on notifications acquire users(recipient_id) ->
	// users(actor_id) -> posts(post_id), inverting both posts->users and users(id ASC).
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin notify tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if postID != nil {
		var lockedPostID int64
		err = tx.QueryRow(ctx, `
			SELECT id FROM posts
			WHERE id = $1
			FOR KEY SHARE
		`, *postID).Scan(&lockedPostID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("lock notification post: %w", err)
		}
	}

	userIDs := sortedUniqueIDs(recipientID, actorID)
	rows, err := tx.Query(ctx, `
		SELECT id FROM users
		WHERE id = ANY($1::bigint[])
		ORDER BY id ASC
		FOR KEY SHARE
	`, userIDs)
	if err != nil {
		return fmt.Errorf("lock notification users: %w", err)
	}
	lockedUsers := 0
	for rows.Next() {
		var uid int64
		if scanErr := rows.Scan(&uid); scanErr != nil {
			rows.Close()
			return fmt.Errorf("scan locked notification user: %w", scanErr)
		}
		lockedUsers++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate locked notification users: %w", err)
	}
	if lockedUsers < len(userIDs) {
		return nil
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO notifications (id, recipient_id, actor_id, type, post_id)
		VALUES ($1, $2, $3, $4, $5)
	`, id, recipientID, actorID, notifType, postID)
	if err != nil {
		return fmt.Errorf("insert notification: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit notify tx: %w", err)
	}

	if s.rdb != nil {
		ev := model.TimelineEvent{
			Type:           model.EventNotification,
			NotificationID: model.Int64Ptr(id),
			AuthorID:       model.Int64Ptr(actorID),
			PostID:         postID,
		}
		if payload, marshalErr := json.Marshal(ev); marshalErr == nil {
			channel := fmt.Sprintf("sse:user:%d", recipientID)
			_ = s.rdb.Publish(ctx, channel, payload).Err()
		}
	}

	return nil
}

type rawNotificationRow struct {
	id        int64
	actorID   int64
	notifType string
	postID    *int64
	readAt    *time.Time
	createdAt time.Time
}

// List returns reverse-chronological notifications for recipientID using Snowflake cursor pagination.
// filter may be "" / "all" or "mentions" (MENTION + REPLY). Blocked/muted actors are excluded and
// actors/posts are batch-hydrated with zero N+1 queries.
func (s *Service) List(ctx context.Context, recipientID int64, filter string, cursor int64, limit int) (*model.CursorPage[model.Notification], error) {
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}

	mentionsOnly := false
	switch filter {
	case "", "all":
	case "mentions":
		mentionsOnly = true
	default:
		return nil, model.ErrValidation(fmt.Sprintf("invalid notification filter %q", filter))
	}

	users, posts, blocker := s.deps()

	var excludedIDs []int64
	if blocker != nil {
		excluded, err := blocker.GetExcludedAuthorIDs(ctx, recipientID)
		if err != nil {
			return nil, fmt.Errorf("get excluded authors: %w", err)
		}
		if len(excluded) > 0 {
			excludedIDs = make([]int64, 0, len(excluded))
			for id := range excluded {
				excludedIDs = append(excludedIDs, id)
			}
		}
	}

	query := `
		SELECT id, actor_id, type, post_id, read_at, created_at
		FROM notifications
		WHERE recipient_id = $1
	`
	args := []any{recipientID}
	argIdx := 2

	if mentionsOnly {
		query += ` AND type IN ('MENTION', 'REPLY')`
	}
	if cursor > 0 {
		query += fmt.Sprintf(` AND id < $%d`, argIdx)
		args = append(args, cursor)
		argIdx++
	}
	if len(excludedIDs) > 0 {
		query += fmt.Sprintf(` AND NOT (actor_id = ANY($%d::bigint[]))`, argIdx)
		args = append(args, excludedIDs)
		argIdx++
	}

	query += fmt.Sprintf(` ORDER BY id DESC LIMIT $%d`, argIdx)
	args = append(args, limit+1)

	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()

	rawRows, err := scanNotificationRows(rows, limit+1)
	if err != nil {
		return nil, err
	}

	hasMore := len(rawRows) > limit
	if hasMore {
		rawRows = rawRows[:limit]
	}

	var nextCursor string
	if hasMore && len(rawRows) > 0 {
		nextCursor = snowflake.FormatID(rawRows[len(rawRows)-1].id)
	}

	if len(rawRows) == 0 {
		return &model.CursorPage[model.Notification]{
			Items:   []model.Notification{},
			HasMore: false,
		}, nil
	}

	actorIDSet := make(map[int64]struct{}, len(rawRows))
	actorIDs := make([]int64, 0, len(rawRows))
	postIDSet := make(map[int64]struct{}, len(rawRows))
	postIDs := make([]int64, 0, len(rawRows))

	for _, r := range rawRows {
		if _, ok := actorIDSet[r.actorID]; !ok {
			actorIDSet[r.actorID] = struct{}{}
			actorIDs = append(actorIDs, r.actorID)
		}
		if r.postID != nil {
			pid := *r.postID
			if _, ok := postIDSet[pid]; !ok {
				postIDSet[pid] = struct{}{}
				postIDs = append(postIDs, pid)
			}
		}
	}

	var actorMap map[int64]*model.User
	if users != nil && len(actorIDs) > 0 {
		actorMap, err = users.BatchGetByIDs(ctx, actorIDs)
		if err != nil {
			return nil, fmt.Errorf("batch hydrate notification actors: %w", err)
		}
	}

	var postMap map[int64]*model.Post
	if posts != nil && len(postIDs) > 0 {
		viewerID := recipientID
		postMap, err = posts.HydratePosts(ctx, postIDs, &viewerID)
		if err != nil {
			return nil, fmt.Errorf("batch hydrate notification posts: %w", err)
		}
	}

	items := make([]model.Notification, 0, len(rawRows))
	for _, r := range rawRows {
		n := model.Notification{
			ID:        r.id,
			Type:      model.NotificationType(r.notifType),
			Read:      r.readAt != nil,
			CreatedAt: r.createdAt,
		}
		if actorMap != nil {
			n.Actor = actorMap[r.actorID]
		}
		if r.postID != nil && postMap != nil {
			n.Post = postMap[*r.postID]
		}
		items = append(items, n)
	}

	return &model.CursorPage[model.Notification]{
		Items:      items,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

// UnreadCount returns the number of unread notifications for recipientID,
// excluding any currently blocked or muted actors.
func (s *Service) UnreadCount(ctx context.Context, recipientID int64) (int64, error) {
	_, _, blocker := s.deps()

	var excludedIDs []int64
	if blocker != nil {
		excluded, err := blocker.GetExcludedAuthorIDs(ctx, recipientID)
		if err != nil {
			return 0, fmt.Errorf("get excluded authors for unread count: %w", err)
		}
		if len(excluded) > 0 {
			excludedIDs = make([]int64, 0, len(excluded))
			for id := range excluded {
				excludedIDs = append(excludedIDs, id)
			}
		}
	}

	var count int64
	if len(excludedIDs) > 0 {
		err := s.db.QueryRow(ctx, `
			SELECT COUNT(*)
			FROM notifications
			WHERE recipient_id = $1
			  AND read_at IS NULL
			  AND NOT (actor_id = ANY($2::bigint[]))
		`, recipientID, excludedIDs).Scan(&count)
		if err != nil {
			return 0, fmt.Errorf("count unread notifications: %w", err)
		}
		return count, nil
	}

	err := s.db.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM notifications
		WHERE recipient_id = $1
		  AND read_at IS NULL
	`, recipientID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count unread notifications: %w", err)
	}
	return count, nil
}

// MarkAllRead marks every unread notification for recipientID as read.
// Pre-locks unread rows in strict id ASC order to match concurrent cleanup
// transactions (cleanNotificationsTx) and avoid 40P01 deadlocks from descending
// index scans on idx_notifications_recipient_unread.
func (s *Service) MarkAllRead(ctx context.Context, recipientID int64) error {
	_, err := s.db.Exec(ctx, `
		WITH locked AS (
			SELECT id
			FROM notifications
			WHERE recipient_id = $1
			  AND read_at IS NULL
			ORDER BY id ASC
			FOR NO KEY UPDATE
		)
		UPDATE notifications n
		SET read_at = NOW()
		FROM locked l
		WHERE n.id = l.id
	`, recipientID)
	if err != nil {
		return fmt.Errorf("mark all notifications read: %w", err)
	}
	return nil
}

// MarkReadUpTo marks all unread notifications for recipientID with id <= maxID as read.
// Pre-locks unread rows in strict id ASC order to match concurrent cleanup
// transactions (cleanNotificationsTx) and avoid 40P01 deadlocks from descending
// index scans on idx_notifications_recipient_unread.
func (s *Service) MarkReadUpTo(ctx context.Context, recipientID, maxID int64) error {
	if maxID <= 0 {
		return model.ErrValidation("up_to_id must be a positive snowflake ID")
	}
	_, err := s.db.Exec(ctx, `
		WITH locked AS (
			SELECT id
			FROM notifications
			WHERE recipient_id = $1
			  AND read_at IS NULL
			  AND id <= $2
			ORDER BY id ASC
			FOR NO KEY UPDATE
		)
		UPDATE notifications n
		SET read_at = NOW()
		FROM locked l
		WHERE n.id = l.id
	`, recipientID, maxID)
	if err != nil {
		return fmt.Errorf("mark notifications read up to %d: %w", maxID, err)
	}
	return nil
}

func scanNotificationRows(rows pgx.Rows, capHint int) ([]rawNotificationRow, error) {
	out := make([]rawNotificationRow, 0, capHint)
	for rows.Next() {
		var r rawNotificationRow
		if err := rows.Scan(&r.id, &r.actorID, &r.notifType, &r.postID, &r.readAt, &r.createdAt); err != nil {
			return nil, fmt.Errorf("scan notification row: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate notification rows: %w", err)
	}
	return out, nil
}

func isValidNotificationType(t string) bool {
	switch model.NotificationType(t) {
	case model.NotificationReply,
		model.NotificationRepost,
		model.NotificationQuote,
		model.NotificationLike,
		model.NotificationMention,
		model.NotificationFollow,
		model.NotificationFollowRequest:
		return true
	default:
		return false
	}
}

func sortedUniqueIDs(a, b int64) []int64 {
	if a == b {
		return []int64{a}
	}
	if a < b {
		return []int64{a, b}
	}
	return []int64{b, a}
}
