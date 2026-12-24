package engagement

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	defaultBookmarkLimit = 20
	maxBookmarkLimit     = 50
	redisDelChunkSize    = 500
)

// GraphStore checks bidirectional blocks between users without circular imports.
type GraphStore interface {
	IsBlockedEitherWay(ctx context.Context, a, b int64) (bool, error)
}

// NotifyHook delivers chronological notifications (e.g. LIKE).
type NotifyHook interface {
	Notify(ctx context.Context, recipientID, actorID int64, notifType string, postID *int64) error
}

// Service manages likes, bookmarks, and high-throughput write-behind plain view counters.
type Service struct {
	db    *pgxpool.Pool
	rdb   *redis.Client
	graph GraphStore

	hookMu   sync.RWMutex
	notify   NotifyHook
	flushSeq atomic.Uint64
}

// New constructs an Engagement Service. graph, notify, and rdb may be nil where optional.
func New(db *pgxpool.Pool, rdb *redis.Client, graph GraphStore, notify NotifyHook) *Service {
	return &Service{
		db:     db,
		rdb:    rdb,
		graph:  graph,
		notify: notify,
	}
}

// SetNotifyHook wires or replaces the NotifyHook after construction.
func (s *Service) SetNotifyHook(h NotifyHook) {
	s.hookMu.Lock()
	s.notify = h
	s.hookMu.Unlock()
}

func (s *Service) getNotifyHook() NotifyHook {
	s.hookMu.RLock()
	h := s.notify
	s.hookMu.RUnlock()
	return h
}

func postCacheKey(id int64) string {
	return "post:" + strconv.FormatInt(id, 10)
}

func (s *Service) invalidatePostCaches(ctx context.Context, postIDs ...int64) {
	if s.rdb == nil || len(postIDs) == 0 {
		return
	}
	if len(postIDs) <= redisDelChunkSize {
		keys := make([]string, 0, len(postIDs))
		for _, id := range postIDs {
			if id > 0 {
				keys = append(keys, postCacheKey(id))
			}
		}
		if len(keys) > 0 {
			_ = s.rdb.Del(ctx, keys...).Err()
		}
		return
	}

	pipe := s.rdb.Pipeline()
	for i := 0; i < len(postIDs); i += redisDelChunkSize {
		end := i + redisDelChunkSize
		if end > len(postIDs) {
			end = len(postIDs)
		}
		keys := make([]string, 0, end-i)
		for _, id := range postIDs[i:end] {
			if id > 0 {
				keys = append(keys, postCacheKey(id))
			}
		}
		if len(keys) > 0 {
			pipe.Del(ctx, keys...)
		}
	}
	_, _ = pipe.Exec(ctx)
}

// isBlockedEitherWayTx checks bidirectional BLOCK edges directly on an open pgx.Tx
// so transactional write paths never acquire a second connection from s.db.
func isBlockedEitherWayTx(ctx context.Context, tx pgx.Tx, a, b int64) (bool, error) {
	if a == b || a <= 0 || b <= 0 {
		return false, nil
	}
	var blocked bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM flock_edges
			WHERE edge_type = $3
			  AND state = $4
			  AND (
				(source_id = $1 AND destination_id = $2)
				OR (source_id = $2 AND destination_id = $1)
			  )
		)
	`, a, b, string(model.EdgeBlock), model.EdgeStateNormal).Scan(&blocked)
	return blocked, err
}

// Like idempotently records a like for (userID, postID), increments posts.like_count,
// invalidates the post Redis cache, and fires a LIKE notification on new likes.
func (s *Service) Like(ctx context.Context, userID, postID int64) (liked bool, count int, err error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("begin like tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		authorID     int64
		currentCount int
		isProtected  bool
	)
	err = tx.QueryRow(ctx, `
		SELECT p.author_id, p.like_count, u.is_protected
		FROM posts p
		JOIN users u ON u.id = p.author_id
		WHERE p.id = $1
		  AND p.deleted_at IS NULL
		  AND u.suspended_at IS NULL
	`, postID).Scan(&authorID, &currentCount, &isProtected)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, 0, model.ErrNotFound("Post not found")
		}
		return false, 0, fmt.Errorf("lookup post for like: %w", err)
	}

	if authorID != userID {
		blocked, err := isBlockedEitherWayTx(ctx, tx, userID, authorID)
		if err != nil {
			return false, 0, fmt.Errorf("check like block: %w", err)
		}
		if blocked {
			return false, 0, model.ErrBlocked("Cannot like this post due to a block")
		}
	}

	if isProtected && authorID != userID {
		var following bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM flock_edges
				WHERE source_id = $1
				  AND edge_type = $2
				  AND destination_id = $3
				  AND state = $4
			)
		`, userID, string(model.EdgeFollow), authorID, model.EdgeStateNormal).Scan(&following); err != nil {
			return false, 0, fmt.Errorf("check like protected follow: %w", err)
		}
		if !following {
			return false, 0, model.ErrForbidden("Cannot like posts from a protected account")
		}
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO likes (user_id, post_id)
		VALUES ($1, $2)
		ON CONFLICT (user_id, post_id) DO NOTHING
	`, userID, postID)
	if err != nil {
		return false, 0, fmt.Errorf("insert like: %w", err)
	}

	inserted := tag.RowsAffected() > 0
	finalCount := currentCount
	if inserted {
		err = tx.QueryRow(ctx, `
			UPDATE posts
			SET like_count = like_count + 1
			WHERE id = $1
			RETURNING like_count
		`, postID).Scan(&finalCount)
		if err != nil {
			return false, 0, fmt.Errorf("increment like_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, 0, fmt.Errorf("commit like tx: %w", err)
	}

	if inserted {
		s.invalidatePostCaches(ctx, postID)
		if notify := s.getNotifyHook(); notify != nil && authorID != userID {
			pid := postID
			_ = notify.Notify(ctx, authorID, userID, string(model.NotificationLike), &pid)
		}
	}

	return true, finalCount, nil
}

// Unlike idempotently removes a like for (userID, postID), decrements posts.like_count,
// and invalidates the post Redis cache.
func (s *Service) Unlike(ctx context.Context, userID, postID int64) (liked bool, count int, err error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("begin unlike tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var currentCount int
	err = tx.QueryRow(ctx, `
		SELECT like_count
		FROM posts
		WHERE id = $1 AND deleted_at IS NULL
	`, postID).Scan(&currentCount)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, 0, model.ErrNotFound("Post not found")
		}
		return false, 0, fmt.Errorf("lookup post for unlike: %w", err)
	}

	tag, err := tx.Exec(ctx, `
		DELETE FROM likes
		WHERE user_id = $1 AND post_id = $2
	`, userID, postID)
	if err != nil {
		return false, 0, fmt.Errorf("delete like: %w", err)
	}

	removed := tag.RowsAffected() > 0
	finalCount := currentCount
	if removed {
		err = tx.QueryRow(ctx, `
			UPDATE posts
			SET like_count = GREATEST(like_count - 1, 0)
			WHERE id = $1
			RETURNING like_count
		`, postID).Scan(&finalCount)
		if err != nil {
			return false, 0, fmt.Errorf("decrement like_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, 0, fmt.Errorf("commit unlike tx: %w", err)
	}

	if removed {
		s.invalidatePostCaches(ctx, postID)
	}

	return false, finalCount, nil
}

// Bookmark idempotently bookmarks postID for userID, increments posts.bookmark_count,
// and invalidates the post Redis cache.
func (s *Service) Bookmark(ctx context.Context, userID, postID int64) (bookmarked bool, count int, err error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("begin bookmark tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		authorID     int64
		currentCount int
		isProtected  bool
	)
	err = tx.QueryRow(ctx, `
		SELECT p.author_id, p.bookmark_count, u.is_protected
		FROM posts p
		JOIN users u ON u.id = p.author_id
		WHERE p.id = $1
		  AND p.deleted_at IS NULL
		  AND u.suspended_at IS NULL
	`, postID).Scan(&authorID, &currentCount, &isProtected)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, 0, model.ErrNotFound("Post not found")
		}
		return false, 0, fmt.Errorf("lookup post for bookmark: %w", err)
	}

	if authorID != userID {
		blocked, err := isBlockedEitherWayTx(ctx, tx, userID, authorID)
		if err != nil {
			return false, 0, fmt.Errorf("check bookmark block: %w", err)
		}
		if blocked {
			return false, 0, model.ErrBlocked("Cannot bookmark this post due to a block")
		}
	}

	if isProtected && authorID != userID {
		var following bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM flock_edges
				WHERE source_id = $1
				  AND edge_type = $2
				  AND destination_id = $3
				  AND state = $4
			)
		`, userID, string(model.EdgeFollow), authorID, model.EdgeStateNormal).Scan(&following); err != nil {
			return false, 0, fmt.Errorf("check bookmark protected follow: %w", err)
		}
		if !following {
			return false, 0, model.ErrForbidden("Cannot bookmark posts from a protected account")
		}
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO bookmarks (user_id, post_id)
		VALUES ($1, $2)
		ON CONFLICT (user_id, post_id) DO NOTHING
	`, userID, postID)
	if err != nil {
		return false, 0, fmt.Errorf("insert bookmark: %w", err)
	}

	inserted := tag.RowsAffected() > 0
	finalCount := currentCount
	if inserted {
		err = tx.QueryRow(ctx, `
			UPDATE posts
			SET bookmark_count = bookmark_count + 1
			WHERE id = $1
			RETURNING bookmark_count
		`, postID).Scan(&finalCount)
		if err != nil {
			return false, 0, fmt.Errorf("increment bookmark_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, 0, fmt.Errorf("commit bookmark tx: %w", err)
	}

	if inserted {
		s.invalidatePostCaches(ctx, postID)
	}

	return true, finalCount, nil
}

// Unbookmark idempotently removes a bookmark for (userID, postID), decrements
// posts.bookmark_count, and invalidates the post Redis cache.
func (s *Service) Unbookmark(ctx context.Context, userID, postID int64) (bookmarked bool, count int, err error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("begin unbookmark tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var currentCount int
	err = tx.QueryRow(ctx, `
		SELECT bookmark_count
		FROM posts
		WHERE id = $1 AND deleted_at IS NULL
	`, postID).Scan(&currentCount)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, 0, model.ErrNotFound("Post not found")
		}
		return false, 0, fmt.Errorf("lookup post for unbookmark: %w", err)
	}

	tag, err := tx.Exec(ctx, `
		DELETE FROM bookmarks
		WHERE user_id = $1 AND post_id = $2
	`, userID, postID)
	if err != nil {
		return false, 0, fmt.Errorf("delete bookmark: %w", err)
	}

	removed := tag.RowsAffected() > 0
	finalCount := currentCount
	if removed {
		err = tx.QueryRow(ctx, `
			UPDATE posts
			SET bookmark_count = GREATEST(bookmark_count - 1, 0)
			WHERE id = $1
			RETURNING bookmark_count
		`, postID).Scan(&finalCount)
		if err != nil {
			return false, 0, fmt.Errorf("decrement bookmark_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, 0, fmt.Errorf("commit unbookmark tx: %w", err)
	}

	if removed {
		s.invalidatePostCaches(ctx, postID)
	}

	return false, finalCount, nil
}

// ClearBookmarks atomically deletes all bookmarks for userID, decrements
// bookmark_count on all affected posts in strict post_id ASC lock order,
// and invalidates Redis caches.
func (s *Service) ClearBookmarks(ctx context.Context, userID int64) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin clear bookmarks tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		DELETE FROM bookmarks
		WHERE user_id = $1
		RETURNING post_id
	`, userID)
	if err != nil {
		return fmt.Errorf("clear bookmarks: %w", err)
	}

	var affectedIDs []int64
	for rows.Next() {
		var pid int64
		if err := rows.Scan(&pid); err != nil {
			rows.Close()
			return fmt.Errorf("scan cleared bookmark post id: %w", err)
		}
		affectedIDs = append(affectedIDs, pid)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate cleared bookmark post ids: %w", err)
	}
	rows.Close()

	if len(affectedIDs) > 0 {
		// Sort post IDs strictly ASC so posts row locks follow global id ASC order.
		slices.Sort(affectedIDs)
		if _, err := tx.Exec(ctx, `
			WITH locked AS (
				SELECT id
				FROM posts
				WHERE id = ANY($1::bigint[])
				ORDER BY id ASC
				FOR NO KEY UPDATE
			)
			UPDATE posts p
			SET bookmark_count = GREATEST(p.bookmark_count - 1, 0)
			FROM locked l
			WHERE p.id = l.id
		`, affectedIDs); err != nil {
			return fmt.Errorf("decrement cleared bookmark counts: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit clear bookmarks tx: %w", err)
	}

	s.invalidatePostCaches(ctx, affectedIDs...)
	return nil
}

// ListBookmarkPostIDs returns bookmarked post IDs for userID ordered by most recently
// bookmarked (created_at DESC, post_id DESC) with cursor pagination.
func (s *Service) ListBookmarkPostIDs(ctx context.Context, userID int64, cursor int64, limit int) ([]int64, int64, bool, error) {
	if limit <= 0 {
		limit = defaultBookmarkLimit
	}
	if limit > maxBookmarkLimit {
		limit = maxBookmarkLimit
	}

	rows, err := s.db.Query(ctx, `
		WITH cursor_row AS (
			SELECT created_at, post_id
			FROM bookmarks
			WHERE user_id = $1 AND post_id = $2::bigint
		)
		SELECT b.post_id
		FROM bookmarks b
		JOIN posts p ON p.id = b.post_id AND p.deleted_at IS NULL
		WHERE b.user_id = $1
		  AND (
			  $2::bigint = 0
			  OR (
				  EXISTS (SELECT 1 FROM cursor_row)
				  AND (b.created_at, b.post_id) < (SELECT created_at, post_id FROM cursor_row)
			  )
			  OR (
				  NOT EXISTS (SELECT 1 FROM cursor_row)
				  AND b.post_id < $2::bigint
			  )
		  )
		ORDER BY b.created_at DESC, b.post_id DESC
		LIMIT $3
	`, userID, cursor, limit+1)
	if err != nil {
		return nil, 0, false, fmt.Errorf("list bookmark post ids: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0, limit+1)
	for rows.Next() {
		var pid int64
		if err := rows.Scan(&pid); err != nil {
			return nil, 0, false, fmt.Errorf("scan bookmark post id: %w", err)
		}
		ids = append(ids, pid)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, fmt.Errorf("iterate bookmark post ids: %w", err)
	}

	hasMore := len(ids) > limit
	if hasMore {
		ids = ids[:limit]
	}

	var nextCursor int64
	if hasMore && len(ids) > 0 {
		nextCursor = ids[len(ids)-1]
	}

	return ids, nextCursor, hasMore, nil
}
