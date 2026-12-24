package flock

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/theesfeld/tersewire/internal/model"
)

// IsFollowing reports whether sourceID currently has an active FOLLOW edge to targetID.
func (s *Service) IsFollowing(ctx context.Context, sourceID, targetID int64) (bool, error) {
	if sourceID <= 0 || targetID <= 0 || sourceID == targetID {
		return false, nil
	}

	var following bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM flock_edges
			WHERE source_id = $1
			  AND edge_type = $2
			  AND destination_id = $3
			  AND state = $4
		)
	`, sourceID, string(model.EdgeFollow), targetID, model.EdgeStateNormal).Scan(&following)
	if err != nil {
		return false, fmt.Errorf("check is following: %w", err)
	}
	return following, nil
}

// GetFollowingMap batch-checks which targetIDs are actively followed by sourceID
// in a single SQL query (zero N+1), returning targetID -> true for active follows.
func (s *Service) GetFollowingMap(ctx context.Context, sourceID int64, targetIDs []int64) (map[int64]bool, error) {
	result := make(map[int64]bool, len(targetIDs))
	if sourceID <= 0 || len(targetIDs) == 0 {
		return result, nil
	}

	seen := make(map[int64]struct{}, len(targetIDs))
	unique := make([]int64, 0, len(targetIDs))
	for _, id := range targetIDs {
		if id <= 0 || id == sourceID {
			continue
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return result, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT destination_id
		FROM flock_edges
		WHERE source_id = $1
		  AND edge_type = $2
		  AND destination_id = ANY($3::bigint[])
		  AND state = $4
	`, sourceID, string(model.EdgeFollow), unique, model.EdgeStateNormal)
	if err != nil {
		return nil, fmt.Errorf("get following map: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var dstID int64
		if scanErr := rows.Scan(&dstID); scanErr != nil {
			return nil, fmt.Errorf("scan following map id: %w", scanErr)
		}
		result[dstID] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate following map: %w", err)
	}

	return result, nil
}

// RequestFollow creates an idempotent pending follow request from requesterID to targetID.
// Rejects self-requests, suspended targets, and bidirectional blocks, and is a no-op if already following or pending.
func (s *Service) RequestFollow(ctx context.Context, requesterID, targetID int64) (bool, error) {
	if requesterID == targetID {
		return false, model.ErrValidation("Cannot follow yourself")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin follow request tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockUserPair(ctx, tx, requesterID, targetID); err != nil {
		return false, err
	}

	var targetSuspendedAt *time.Time
	err = tx.QueryRow(ctx, `SELECT suspended_at FROM users WHERE id = $1`, targetID).Scan(&targetSuspendedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, model.ErrNotFound("User not found")
		}
		return false, fmt.Errorf("lookup target user before follow request: %w", err)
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
	`, string(model.EdgeBlock), model.EdgeStateNormal, requesterID, targetID).Scan(&blocked)
	if err != nil {
		return false, fmt.Errorf("check block before follow request: %w", err)
	}
	if blocked {
		return false, model.ErrBlocked("Cannot request follow due to an active block")
	}

	var alreadyFollowing bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM flock_edges
			WHERE source_id = $1 AND edge_type = $2 AND destination_id = $3 AND state = $4
		)
	`, requesterID, string(model.EdgeFollow), targetID, model.EdgeStateNormal).Scan(&alreadyFollowing)
	if err != nil {
		return false, fmt.Errorf("check existing follow before request: %w", err)
	}
	if alreadyFollowing {
		return false, nil
	}

	var inserted int
	err = tx.QueryRow(ctx, `
		INSERT INTO follow_requests (requester_id, target_id, created_at)
		VALUES ($1, $2, NOW())
		ON CONFLICT (requester_id, target_id) DO NOTHING
		RETURNING 1
	`, requesterID, targetID).Scan(&inserted)

	created := false
	if err == nil {
		created = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("insert follow request: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit follow request tx: %w", err)
	}

	return created, nil
}

// CancelFollowRequest removes a pending follow request submitted by requesterID for targetID.
func (s *Service) CancelFollowRequest(ctx context.Context, requesterID, targetID int64) error {
	if requesterID == targetID {
		return model.ErrValidation("Cannot cancel follow request to yourself")
	}

	_, err := s.db.Exec(ctx, `
		DELETE FROM follow_requests
		WHERE requester_id = $1 AND target_id = $2
	`, requesterID, targetID)
	if err != nil {
		return fmt.Errorf("cancel follow request: %w", err)
	}
	return nil
}

// ApproveFollowRequest approves a pending follow request from requesterID to targetID
// atomically inside a single transaction (locking both users, deleting the follow_requests
// row, and establishing the FOLLOW edge via followLockedTx so the request is never lost
// if establishing the follow fails).
func (s *Service) ApproveFollowRequest(ctx context.Context, targetID, requesterID int64) (bool, error) {
	if targetID == requesterID {
		return false, model.ErrValidation("Invalid follow request")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin approve follow request tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockUserPair(ctx, tx, requesterID, targetID); err != nil {
		return false, err
	}

	tag, err := tx.Exec(ctx, `
		DELETE FROM follow_requests
		WHERE requester_id = $1 AND target_id = $2
	`, requesterID, targetID)
	if err != nil {
		return false, fmt.Errorf("delete follow request for approval: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}

	created, err := s.followLockedTx(ctx, tx, requesterID, targetID)
	if err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit approve follow request tx: %w", err)
	}

	if created {
		s.invalidateKeys(ctx,
			followingSetKey(requesterID),
			followersSetKey(targetID),
			userCacheKey(requesterID),
			userCacheKey(targetID),
		)
	}

	return true, nil
}

// DeclineFollowRequest rejects and removes a pending follow request from requesterID to targetID.
func (s *Service) DeclineFollowRequest(ctx context.Context, targetID, requesterID int64) error {
	if targetID == requesterID {
		return model.ErrValidation("Invalid follow request")
	}

	_, err := s.db.Exec(ctx, `
		DELETE FROM follow_requests
		WHERE requester_id = $1 AND target_id = $2
	`, requesterID, targetID)
	if err != nil {
		return fmt.Errorf("decline follow request: %w", err)
	}
	return nil
}

// ListFollowRequests returns pending incoming follow requests for targetID ordered newest-first.
// Callers may batch-hydrate FollowRequest.Requester via Gizmoduck.
func (s *Service) ListFollowRequests(ctx context.Context, targetID int64, limit int) ([]model.FollowRequest, error) {
	if targetID <= 0 {
		return []model.FollowRequest{}, nil
	}
	limit = clampLimit(limit)

	rows, err := s.db.Query(ctx, `
		SELECT requester_id, target_id, created_at
		FROM follow_requests
		WHERE target_id = $1
		ORDER BY created_at DESC, requester_id DESC
		LIMIT $2
	`, targetID, limit)
	if err != nil {
		return nil, fmt.Errorf("list follow requests: %w", err)
	}
	defer rows.Close()

	reqs := make([]model.FollowRequest, 0)
	for rows.Next() {
		var fr model.FollowRequest
		if scanErr := rows.Scan(&fr.RequesterID, &fr.TargetID, &fr.CreatedAt); scanErr != nil {
			return nil, fmt.Errorf("scan follow request: %w", scanErr)
		}
		reqs = append(reqs, fr)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate follow requests: %w", err)
	}
	return reqs, nil
}
