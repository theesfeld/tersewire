package flock

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	defaultListLimit = 20
	maxListLimit     = 50

	graphSetTTL      = 10 * time.Minute
	excludedSetTTL   = 5 * time.Minute
	emptySetSentinel = "0"

	pgForeignKeyViolation = "23503"
)

// Service implements Flock: directed social graph adjacency edges (FOLLOW, BLOCK, MUTE)
// with FlockDB state semantics (state=1 NORMAL, state=0 REMOVED, position=epoch_ms),
// deadlock-free transactional counter maintenance, and Redis set caching.
type Service struct {
	db      *pgxpool.Pool
	rdb     *redis.Client
	lastPos atomic.Int64
}

// New constructs a Flock social graph Service.
func New(db *pgxpool.Pool, rdb *redis.Client) *Service {
	return &Service{
		db:  db,
		rdb: rdb,
	}
}

func followingSetKey(uid int64) string {
	return "flock:following:" + strconv.FormatInt(uid, 10)
}

func followersSetKey(uid int64) string {
	return "flock:followers:" + strconv.FormatInt(uid, 10)
}

func excludedSetKey(uid int64) string {
	return "flock:excluded:" + strconv.FormatInt(uid, 10)
}

func userCacheKey(uid int64) string {
	return "user:" + strconv.FormatInt(uid, 10)
}

// nextPosition returns a monotonically increasing epoch_ms timestamp so edges created
// within the same millisecond still have strictly ordered cursor positions.
func (s *Service) nextPosition() int64 {
	for {
		old := s.lastPos.Load()
		next := time.Now().UnixMilli()
		if next <= old {
			next = old + 1
		}
		if s.lastPos.CompareAndSwap(old, next) {
			return next
		}
	}
}

// lockUserPair locks both user rows in deterministic ID ascending order to prevent
// deadlocks under concurrent Follow/Unfollow/Block operations and verify both exist.
func lockUserPair(ctx context.Context, tx pgx.Tx, userA, userB int64) error {
	rows, err := tx.Query(ctx, `
		SELECT id FROM users
		WHERE id = ANY($1)
		ORDER BY id ASC
		FOR UPDATE
	`, []int64{userA, userB})
	if err != nil {
		return fmt.Errorf("lock users: %w", err)
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			return fmt.Errorf("scan locked user: %w", scanErr)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate locked users: %w", err)
	}
	if count < 2 {
		return model.ErrNotFound("User not found")
	}
	return nil
}

// lockUserPairKeyShare locks both user rows in deterministic ID ascending order with
// FOR KEY SHARE so FK triggers on flock_edges never acquire user locks in descending order.
func lockUserPairKeyShare(ctx context.Context, tx pgx.Tx, userA, userB int64) error {
	lo, hi := userA, userB
	if lo > hi {
		lo, hi = hi, lo
	}
	rows, err := tx.Query(ctx, `
		SELECT id FROM users
		WHERE id = ANY($1::bigint[])
		ORDER BY id ASC
		FOR KEY SHARE
	`, []int64{lo, hi})
	if err != nil {
		return fmt.Errorf("lock users for key share: %w", err)
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			return fmt.Errorf("scan locked user: %w", scanErr)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate locked users: %w", err)
	}
	if count < 2 {
		return model.ErrNotFound("User not found")
	}
	return nil
}

// followLockedTx performs the transactional follow edge upsert and counter maintenance
// after lockUserPair has already locked both users. It verifies targetID exists and is not
// suspended, rejects bidirectional blocks, upserts the FOLLOW edge, updates counters,
// and clears any stale pending follow_requests row.
func (s *Service) followLockedTx(ctx context.Context, tx pgx.Tx, sourceID, targetID int64) (bool, error) {
	var targetSuspendedAt *time.Time
	err := tx.QueryRow(ctx, `
		SELECT suspended_at
		FROM users
		WHERE id = $1
	`, targetID).Scan(&targetSuspendedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, model.ErrNotFound("User not found")
		}
		return false, fmt.Errorf("lookup target user before follow: %w", err)
	}
	if targetSuspendedAt != nil {
		return false, model.ErrNotFound("User not found")
	}

	var blocked bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM flock_edges
			WHERE edge_type = $1 AND state = $2
			  AND ((source_id = $3 AND destination_id = $4)
			    OR (source_id = $4 AND destination_id = $3))
		)
	`, string(model.EdgeBlock), model.EdgeStateNormal, sourceID, targetID).Scan(&blocked)
	if err != nil {
		return false, fmt.Errorf("check block before follow: %w", err)
	}
	if blocked {
		return false, model.ErrBlocked("Cannot follow due to an active block")
	}

	pos := s.nextPosition()
	var inserted int
	err = tx.QueryRow(ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (source_id, edge_type, destination_id)
		DO UPDATE SET state = $4, position = EXCLUDED.position, updated_at = NOW()
		WHERE flock_edges.state <> $4
		RETURNING 1
	`, sourceID, targetID, string(model.EdgeFollow), model.EdgeStateNormal, pos).Scan(&inserted)

	created := false
	if err == nil {
		created = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("upsert follow edge: %w", err)
	}

	if created {
		if _, err := tx.Exec(ctx, `
			UPDATE users SET following_count = following_count + 1 WHERE id = $1
		`, sourceID); err != nil {
			return false, fmt.Errorf("increment following_count: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET follower_count = follower_count + 1 WHERE id = $1
		`, targetID); err != nil {
			return false, fmt.Errorf("increment follower_count: %w", err)
		}
	}

	if _, err := tx.Exec(ctx, `
		DELETE FROM follow_requests WHERE requester_id = $1 AND target_id = $2
	`, sourceID, targetID); err != nil {
		return false, fmt.Errorf("clear pending follow request on follow: %w", err)
	}

	return created, nil
}

// Follow creates or reactivates a FOLLOW edge from sourceID to targetID.
// Rejects self-follows, protected targets, suspended targets, and bidirectional blocks,
// atomically updates user counters, and invalidates Redis graph/user caches. Returns
// created=true only when the edge transitioned from absent/removed to active.
func (s *Service) Follow(ctx context.Context, sourceID, targetID int64) (bool, error) {
	if sourceID == targetID {
		return false, model.ErrValidation("Cannot follow yourself")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin follow tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockUserPair(ctx, tx, sourceID, targetID); err != nil {
		return false, err
	}

	var (
		targetProtected   bool
		targetSuspendedAt *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT is_protected, suspended_at
		FROM users
		WHERE id = $1
	`, targetID).Scan(&targetProtected, &targetSuspendedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, model.ErrNotFound("User not found")
		}
		return false, fmt.Errorf("check target user protection before follow: %w", err)
	}
	if targetSuspendedAt != nil {
		return false, model.ErrNotFound("User not found")
	}
	if targetProtected && sourceID != targetID {
		return false, model.ErrForbidden("This account is protected; submit a follow request")
	}

	created, err := s.followLockedTx(ctx, tx, sourceID, targetID)
	if err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit follow tx: %w", err)
	}

	if created {
		s.invalidateKeys(ctx,
			followingSetKey(sourceID),
			followersSetKey(targetID),
			userCacheKey(sourceID),
			userCacheKey(targetID),
		)
	}

	return created, nil
}

// Unfollow transitions an active FOLLOW edge from sourceID to targetID to REMOVED (state=0),
// atomically decrements user counters, and invalidates Redis caches.
func (s *Service) Unfollow(ctx context.Context, sourceID, targetID int64) (bool, error) {
	if sourceID == targetID {
		return false, model.ErrValidation("Cannot unfollow yourself")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin unfollow tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockUserPair(ctx, tx, sourceID, targetID); err != nil {
		return false, err
	}

	tag, err := tx.Exec(ctx, `
		UPDATE flock_edges
		SET state = $1, updated_at = NOW()
		WHERE source_id = $2 AND edge_type = $3 AND destination_id = $4 AND state = $5
	`, model.EdgeStateRemoved, sourceID, string(model.EdgeFollow), targetID, model.EdgeStateNormal)
	if err != nil {
		return false, fmt.Errorf("remove follow edge: %w", err)
	}

	removed := tag.RowsAffected() > 0
	if removed {
		if _, err := tx.Exec(ctx, `
			UPDATE users SET following_count = GREATEST(following_count - 1, 0) WHERE id = $1
		`, sourceID); err != nil {
			return false, fmt.Errorf("decrement following_count: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET follower_count = GREATEST(follower_count - 1, 0) WHERE id = $1
		`, targetID); err != nil {
			return false, fmt.Errorf("decrement follower_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit unfollow tx: %w", err)
	}

	if removed {
		s.invalidateKeys(ctx,
			followingSetKey(sourceID),
			followersSetKey(targetID),
			userCacheKey(sourceID),
			userCacheKey(targetID),
		)
	}

	return removed, nil
}

// Block creates or reactivates a BLOCK edge from sourceID to targetID and atomically
// removes FOLLOW edges in BOTH directions, accurately adjusting follower/following counters
// and invalidating all affected Redis caches.
func (s *Service) Block(ctx context.Context, sourceID, targetID int64) error {
	if sourceID == targetID {
		return model.ErrValidation("Cannot block yourself")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin block tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockUserPair(ctx, tx, sourceID, targetID); err != nil {
		return err
	}

	// Remove source -> target FOLLOW if active.
	tagFwd, err := tx.Exec(ctx, `
		UPDATE flock_edges
		SET state = $1, updated_at = NOW()
		WHERE source_id = $2 AND edge_type = $3 AND destination_id = $4 AND state = $5
	`, model.EdgeStateRemoved, sourceID, string(model.EdgeFollow), targetID, model.EdgeStateNormal)
	if err != nil {
		return fmt.Errorf("remove forward follow on block: %w", err)
	}
	if tagFwd.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE users SET following_count = GREATEST(following_count - 1, 0) WHERE id = $1
		`, sourceID); err != nil {
			return fmt.Errorf("decrement source following_count on block: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET follower_count = GREATEST(follower_count - 1, 0) WHERE id = $1
		`, targetID); err != nil {
			return fmt.Errorf("decrement target follower_count on block: %w", err)
		}
	}

	// Remove target -> source FOLLOW if active.
	tagRev, err := tx.Exec(ctx, `
		UPDATE flock_edges
		SET state = $1, updated_at = NOW()
		WHERE source_id = $2 AND edge_type = $3 AND destination_id = $4 AND state = $5
	`, model.EdgeStateRemoved, targetID, string(model.EdgeFollow), sourceID, model.EdgeStateNormal)
	if err != nil {
		return fmt.Errorf("remove reverse follow on block: %w", err)
	}
	if tagRev.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE users SET following_count = GREATEST(following_count - 1, 0) WHERE id = $1
		`, targetID); err != nil {
			return fmt.Errorf("decrement target following_count on block: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET follower_count = GREATEST(follower_count - 1, 0) WHERE id = $1
		`, sourceID); err != nil {
			return fmt.Errorf("decrement source follower_count on block: %w", err)
		}
	}

	// Remove pending follow requests in both directions.
	if _, err := tx.Exec(ctx, `
		DELETE FROM follow_requests
		WHERE (requester_id = $1 AND target_id = $2)
		   OR (requester_id = $2 AND target_id = $1)
	`, sourceID, targetID); err != nil {
		return fmt.Errorf("remove follow requests on block: %w", err)
	}

	// Upsert BLOCK edge source -> target.
	pos := s.nextPosition()
	if _, err := tx.Exec(ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (source_id, edge_type, destination_id)
		DO UPDATE SET state = $4, position = EXCLUDED.position, updated_at = NOW()
	`, sourceID, targetID, string(model.EdgeBlock), model.EdgeStateNormal, pos); err != nil {
		return fmt.Errorf("upsert block edge: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit block tx: %w", err)
	}

	s.invalidateKeys(ctx,
		excludedSetKey(sourceID),
		excludedSetKey(targetID),
		followingSetKey(sourceID),
		followersSetKey(sourceID),
		followingSetKey(targetID),
		followersSetKey(targetID),
		userCacheKey(sourceID),
		userCacheKey(targetID),
	)

	return nil
}

// Unblock transitions an active BLOCK edge from sourceID to targetID to REMOVED (state=0).
func (s *Service) Unblock(ctx context.Context, sourceID, targetID int64) error {
	if sourceID == targetID {
		return model.ErrValidation("Cannot unblock yourself")
	}

	_, err := s.db.Exec(ctx, `
		UPDATE flock_edges
		SET state = $1, updated_at = NOW()
		WHERE source_id = $2 AND edge_type = $3 AND destination_id = $4 AND state = $5
	`, model.EdgeStateRemoved, sourceID, string(model.EdgeBlock), targetID, model.EdgeStateNormal)
	if err != nil {
		return fmt.Errorf("remove block edge: %w", err)
	}

	s.invalidateKeys(ctx, excludedSetKey(sourceID), excludedSetKey(targetID))
	return nil
}

// Mute creates or reactivates a MUTE edge from sourceID to targetID.
func (s *Service) Mute(ctx context.Context, sourceID, targetID int64) error {
	if sourceID == targetID {
		return model.ErrValidation("Cannot mute yourself")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin mute tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Enforce global PostgreSQL lock DAG: Tier 5 (users id ASC) -> Tier 6 (flock_edges).
	// Without pre-locking users in ascending ID order, Mute(highID, lowID) fires PG FK triggers
	// in source_id -> destination_id order (descending), deadlocking against Follow/Block/DeleteUserAccount.
	if err := lockUserPairKeyShare(ctx, tx, sourceID, targetID); err != nil {
		return err
	}

	pos := s.nextPosition()
	_, err = tx.Exec(ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (source_id, edge_type, destination_id)
		DO UPDATE SET state = $4, position = EXCLUDED.position, updated_at = NOW()
	`, sourceID, targetID, string(model.EdgeMute), model.EdgeStateNormal, pos)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgForeignKeyViolation {
			return model.ErrNotFound("User not found")
		}
		return fmt.Errorf("upsert mute edge: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit mute tx: %w", err)
	}

	s.invalidateKeys(ctx, excludedSetKey(sourceID))
	return nil
}

// Unmute transitions an active MUTE edge from sourceID to targetID to REMOVED (state=0).
func (s *Service) Unmute(ctx context.Context, sourceID, targetID int64) error {
	if sourceID == targetID {
		return model.ErrValidation("Cannot unmute yourself")
	}

	_, err := s.db.Exec(ctx, `
		UPDATE flock_edges
		SET state = $1, updated_at = NOW()
		WHERE source_id = $2 AND edge_type = $3 AND destination_id = $4 AND state = $5
	`, model.EdgeStateRemoved, sourceID, string(model.EdgeMute), targetID, model.EdgeStateNormal)
	if err != nil {
		return fmt.Errorf("remove mute edge: %w", err)
	}

	s.invalidateKeys(ctx, excludedSetKey(sourceID))
	return nil
}

// IsBlockedEitherWay returns true if userA blocks userB or userB blocks userA.
func (s *Service) IsBlockedEitherWay(ctx context.Context, userA, userB int64) (bool, error) {
	if userA <= 0 || userB <= 0 || userA == userB {
		return false, nil
	}

	var blocked bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM flock_edges
			WHERE edge_type = $1 AND state = $2
			  AND ((source_id = $3 AND destination_id = $4)
			    OR (source_id = $4 AND destination_id = $3))
		)
	`, string(model.EdgeBlock), model.EdgeStateNormal, userA, userB).Scan(&blocked)
	if err != nil {
		return false, fmt.Errorf("check bidirectional block: %w", err)
	}
	return blocked, nil
}

// GetExcludedAuthorIDs returns the set of user IDs whose content viewerID must not see:
// users viewerID blocked, users who blocked viewerID, and users viewerID muted.
// Results are cached in Redis (flock:excluded:{uid}).
func (s *Service) GetExcludedAuthorIDs(ctx context.Context, viewerID int64) (map[int64]struct{}, error) {
	result := make(map[int64]struct{})
	if viewerID <= 0 {
		return result, nil
	}

	cacheKey := excludedSetKey(viewerID)
	if ids, ok := s.getCachedIDSet(ctx, cacheKey); ok {
		for _, id := range ids {
			result[id] = struct{}{}
		}
		return result, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT destination_id AS uid
		FROM flock_edges
		WHERE source_id = $1 AND edge_type IN ($2, $3) AND state = $4
		UNION
		SELECT source_id AS uid
		FROM flock_edges
		WHERE destination_id = $1 AND edge_type = $2 AND state = $4
	`, viewerID, string(model.EdgeBlock), string(model.EdgeMute), model.EdgeStateNormal)
	if err != nil {
		return nil, fmt.Errorf("get excluded author ids: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0)
	for rows.Next() {
		var uid int64
		if scanErr := rows.Scan(&uid); scanErr != nil {
			return nil, fmt.Errorf("scan excluded author id: %w", scanErr)
		}
		result[uid] = struct{}{}
		ids = append(ids, uid)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate excluded author ids: %w", err)
	}

	s.setCachedIDSet(ctx, cacheKey, ids, excludedSetTTL)
	return result, nil
}

// GetFollowingIDs returns all user IDs followed by userID, served from Redis set
// flock:following:{uid} with PostgreSQL fallback.
func (s *Service) GetFollowingIDs(ctx context.Context, userID int64) ([]int64, error) {
	if userID <= 0 {
		return []int64{}, nil
	}

	cacheKey := followingSetKey(userID)
	if ids, ok := s.getCachedIDSet(ctx, cacheKey); ok {
		return ids, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT destination_id
		FROM flock_edges
		WHERE source_id = $1 AND edge_type = $2 AND state = $3
		ORDER BY position DESC
	`, userID, string(model.EdgeFollow), model.EdgeStateNormal)
	if err != nil {
		return nil, fmt.Errorf("get following ids: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			return nil, fmt.Errorf("scan following id: %w", scanErr)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate following ids: %w", err)
	}

	s.setCachedIDSet(ctx, cacheKey, ids, graphSetTTL)
	return ids, nil
}

// GetFollowerIDs returns all follower IDs of userID, served from Redis set
// flock:followers:{uid} with PostgreSQL fallback.
func (s *Service) GetFollowerIDs(ctx context.Context, userID int64) ([]int64, error) {
	if userID <= 0 {
		return []int64{}, nil
	}

	cacheKey := followersSetKey(userID)
	if ids, ok := s.getCachedIDSet(ctx, cacheKey); ok {
		return ids, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT source_id
		FROM flock_edges
		WHERE destination_id = $1 AND edge_type = $2 AND state = $3
		ORDER BY position DESC
	`, userID, string(model.EdgeFollow), model.EdgeStateNormal)
	if err != nil {
		return nil, fmt.Errorf("get follower ids: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			return nil, fmt.Errorf("scan follower id: %w", scanErr)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate follower ids: %w", err)
	}

	s.setCachedIDSet(ctx, cacheKey, ids, graphSetTTL)
	return ids, nil
}

// ListFollowerIDs returns a cursor-paginated reverse-chronological slice of follower IDs.
func (s *Service) ListFollowerIDs(ctx context.Context, userID int64, cursor int64, limit int) (ids []int64, nextCursor int64, hasMore bool, err error) {
	limit = clampLimit(limit)
	fetchLimit := limit + 1

	var rows pgx.Rows
	if cursor > 0 {
		rows, err = s.db.Query(ctx, `
			SELECT source_id, position
			FROM flock_edges
			WHERE destination_id = $1 AND edge_type = $2 AND state = $3 AND position < $4
			ORDER BY position DESC
			LIMIT $5
		`, userID, string(model.EdgeFollow), model.EdgeStateNormal, cursor, fetchLimit)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT source_id, position
			FROM flock_edges
			WHERE destination_id = $1 AND edge_type = $2 AND state = $3
			ORDER BY position DESC
			LIMIT $4
		`, userID, string(model.EdgeFollow), model.EdgeStateNormal, fetchLimit)
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("list follower ids: %w", err)
	}
	defer rows.Close()

	return collectPaginatedEdges(rows, limit)
}

// ListFollowingIDs returns a cursor-paginated reverse-chronological slice of followed user IDs.
func (s *Service) ListFollowingIDs(ctx context.Context, userID int64, cursor int64, limit int) (ids []int64, nextCursor int64, hasMore bool, err error) {
	limit = clampLimit(limit)
	fetchLimit := limit + 1

	var rows pgx.Rows
	if cursor > 0 {
		rows, err = s.db.Query(ctx, `
			SELECT destination_id, position
			FROM flock_edges
			WHERE source_id = $1 AND edge_type = $2 AND state = $3 AND position < $4
			ORDER BY position DESC
			LIMIT $5
		`, userID, string(model.EdgeFollow), model.EdgeStateNormal, cursor, fetchLimit)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT destination_id, position
			FROM flock_edges
			WHERE source_id = $1 AND edge_type = $2 AND state = $3
			ORDER BY position DESC
			LIMIT $4
		`, userID, string(model.EdgeFollow), model.EdgeStateNormal, fetchLimit)
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("list following ids: %w", err)
	}
	defer rows.Close()

	return collectPaginatedEdges(rows, limit)
}

// ListMutedIDs returns all user IDs muted by userID in reverse-chronological order.
func (s *Service) ListMutedIDs(ctx context.Context, userID int64) ([]int64, error) {
	return s.listForwardEdgeIDs(ctx, userID, model.EdgeMute)
}

// ListBlockedIDs returns all user IDs blocked by userID in reverse-chronological order.
func (s *Service) ListBlockedIDs(ctx context.Context, userID int64) ([]int64, error) {
	return s.listForwardEdgeIDs(ctx, userID, model.EdgeBlock)
}

func (s *Service) listForwardEdgeIDs(ctx context.Context, userID int64, edgeType model.FlockEdgeType) ([]int64, error) {
	if userID <= 0 {
		return []int64{}, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT destination_id
		FROM flock_edges
		WHERE source_id = $1 AND edge_type = $2 AND state = $3
		ORDER BY position DESC
	`, userID, string(edgeType), model.EdgeStateNormal)
	if err != nil {
		return nil, fmt.Errorf("list %s ids: %w", edgeType, err)
	}
	defer rows.Close()

	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			return nil, fmt.Errorf("scan %s id: %w", edgeType, scanErr)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s ids: %w", edgeType, err)
	}
	return ids, nil
}

// AnnotateUsers bulk-populates viewer-relative relationship flags (IsFollowing,
// IsFollowedBy, IsBlocking, IsMuting, FollowRequestPending) on all non-self users
// in a single SQL query. Leaves pointer flags nil when viewerID is nil or when viewing self.
func (s *Service) AnnotateUsers(ctx context.Context, viewerID *int64, users []*model.User) error {
	if viewerID == nil || *viewerID <= 0 || len(users) == 0 {
		return nil
	}

	vid := *viewerID
	seen := make(map[int64]struct{}, len(users))
	targetIDs := make([]int64, 0, len(users))
	for _, u := range users {
		if u == nil || u.ID <= 0 || u.ID == vid {
			continue
		}
		if _, dup := seen[u.ID]; !dup {
			seen[u.ID] = struct{}{}
			targetIDs = append(targetIDs, u.ID)
		}
	}
	if len(targetIDs) == 0 {
		return nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT edge_type, destination_id AS other_id, TRUE AS is_forward
		FROM flock_edges
		WHERE source_id = $1
		  AND destination_id = ANY($2)
		  AND edge_type IN ($3, $4, $5)
		  AND state = $6
		UNION ALL
		SELECT edge_type, source_id AS other_id, FALSE AS is_forward
		FROM flock_edges
		WHERE destination_id = $1
		  AND source_id = ANY($2)
		  AND edge_type = $3
		  AND state = $6
		UNION ALL
		SELECT 'FOLLOW_REQUEST' AS edge_type, target_id AS other_id, TRUE AS is_forward
		FROM follow_requests
		WHERE requester_id = $1
		  AND target_id = ANY($2)
	`, vid, targetIDs, string(model.EdgeFollow), string(model.EdgeBlock), string(model.EdgeMute), model.EdgeStateNormal)
	if err != nil {
		return fmt.Errorf("annotate users query: %w", err)
	}
	defer rows.Close()

	following := make(map[int64]bool, len(targetIDs))
	followedBy := make(map[int64]bool, len(targetIDs))
	blocking := make(map[int64]bool, len(targetIDs))
	muting := make(map[int64]bool, len(targetIDs))
	pendingReq := make(map[int64]bool, len(targetIDs))

	for rows.Next() {
		var edgeType string
		var otherID int64
		var isForward bool
		if scanErr := rows.Scan(&edgeType, &otherID, &isForward); scanErr != nil {
			return fmt.Errorf("scan annotate edge: %w", scanErr)
		}
		if !isForward {
			followedBy[otherID] = true
			continue
		}
		if edgeType == "FOLLOW_REQUEST" {
			pendingReq[otherID] = true
			continue
		}
		switch model.FlockEdgeType(edgeType) {
		case model.EdgeFollow:
			following[otherID] = true
		case model.EdgeBlock:
			blocking[otherID] = true
		case model.EdgeMute:
			muting[otherID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate annotate edges: %w", err)
	}

	for _, u := range users {
		if u == nil || u.ID <= 0 || u.ID == vid {
			continue
		}
		u.IsFollowing = model.BoolPtr(following[u.ID])
		u.IsFollowedBy = model.BoolPtr(followedBy[u.ID])
		u.IsBlocking = model.BoolPtr(blocking[u.ID])
		u.IsMuting = model.BoolPtr(muting[u.ID])
		u.FollowRequestPending = pendingReq[u.ID]
	}

	return nil
}

func collectPaginatedEdges(rows pgx.Rows, limit int) (ids []int64, nextCursor int64, hasMore bool, err error) {
	ids = make([]int64, 0, limit)
	positions := make([]int64, 0, limit+1)

	for rows.Next() {
		var id, pos int64
		if scanErr := rows.Scan(&id, &pos); scanErr != nil {
			return nil, 0, false, fmt.Errorf("scan paginated edge: %w", scanErr)
		}
		if len(ids) == limit {
			hasMore = true
			break
		}
		ids = append(ids, id)
		positions = append(positions, pos)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, fmt.Errorf("iterate paginated edges: %w", err)
	}

	if hasMore && len(positions) > 0 {
		nextCursor = positions[len(positions)-1]
	}
	return ids, nextCursor, hasMore, nil
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultListLimit
	}
	if limit > maxListLimit {
		return maxListLimit
	}
	return limit
}

func (s *Service) getCachedIDSet(ctx context.Context, key string) ([]int64, bool) {
	if s.rdb == nil {
		return nil, false
	}
	members, err := s.rdb.SMembers(ctx, key).Result()
	if err != nil || len(members) == 0 {
		return nil, false
	}
	ids := make([]int64, 0, len(members))
	for _, m := range members {
		if m == emptySetSentinel {
			continue
		}
		id, parseErr := strconv.ParseInt(m, 10, 64)
		if parseErr != nil || id <= 0 {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, true
}

func (s *Service) setCachedIDSet(ctx context.Context, key string, ids []int64, ttl time.Duration) {
	if s.rdb == nil {
		return
	}
	members := make([]any, 0, len(ids)+1)
	members = append(members, emptySetSentinel)
	for _, id := range ids {
		members = append(members, strconv.FormatInt(id, 10))
	}
	pipe := s.rdb.Pipeline()
	pipe.Del(ctx, key)
	pipe.SAdd(ctx, key, members...)
	pipe.Expire(ctx, key, ttl)
	_, _ = pipe.Exec(ctx)
}

func (s *Service) invalidateKeys(ctx context.Context, keys ...string) {
	if s.rdb == nil || len(keys) == 0 {
		return
	}
	_ = s.rdb.Del(ctx, keys...).Err()
}
