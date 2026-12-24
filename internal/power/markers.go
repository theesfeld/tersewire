package power

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/theesfeld/tersewire/internal/model"
)

const maxFeedKeyLen = 32

// GetMarker returns the user's saved timeline read-position marker for feedKey,
// or (nil, nil) when no marker has been recorded yet.
func (s *Service) GetMarker(ctx context.Context, userID int64, feedKey string) (*model.TimelineMarker, error) {
	normKey, err := validateFeedKey(feedKey)
	if err != nil {
		return nil, err
	}

	var m model.TimelineMarker
	err = s.db.QueryRow(ctx, `
		SELECT feed_key, last_read_post_id, updated_at
		FROM user_timeline_markers
		WHERE user_id = $1 AND feed_key = $2
	`, userID, normKey).Scan(&m.FeedKey, &m.LastReadPostID, &m.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get timeline marker: %w", err)
	}
	return &m, nil
}

// UpsertMarker creates or updates the user's timeline read-position marker for feedKey.
// Valid feed keys are "following", "latest", "notifications", or "list:<positive_id>".
func (s *Service) UpsertMarker(ctx context.Context, userID int64, feedKey string, postID int64) (*model.TimelineMarker, error) {
	normKey, err := validateFeedKey(feedKey)
	if err != nil {
		return nil, err
	}
	if postID <= 0 {
		return nil, model.ErrValidation("last_read_post_id must be a positive post ID")
	}

	var m model.TimelineMarker
	err = s.db.QueryRow(ctx, `
		INSERT INTO user_timeline_markers (user_id, feed_key, last_read_post_id, updated_at)
		VALUES ($1, $2, $3, NOW())
		ON CONFLICT (user_id, feed_key)
		DO UPDATE SET
			last_read_post_id = EXCLUDED.last_read_post_id,
			updated_at        = NOW()
		RETURNING feed_key, last_read_post_id, updated_at
	`, userID, normKey, postID).Scan(&m.FeedKey, &m.LastReadPostID, &m.UpdatedAt)
	if err != nil {
		if isPgErrCode(err, pgForeignKeyViolation) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("upsert timeline marker: %w", err)
	}
	return &m, nil
}

func validateFeedKey(feedKey string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(feedKey))
	if k == "" || len(k) > maxFeedKeyLen {
		return "", model.ErrValidation("feed_key must be following, latest, notifications, or list:<id>")
	}
	switch k {
	case "following", "latest", "notifications":
		return k, nil
	}
	if strings.HasPrefix(k, "list:") {
		idStr := strings.TrimPrefix(k, "list:")
		if idStr == "" || strings.HasPrefix(idStr, "+") || strings.HasPrefix(idStr, "-") || strings.HasPrefix(idStr, "0") {
			return "", model.ErrValidation("list feed_key must specify a positive numeric list ID")
		}
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || id <= 0 {
			return "", model.ErrValidation("list feed_key must specify a positive numeric list ID")
		}
		return "list:" + strconv.FormatInt(id, 10), nil
	}
	return "", model.ErrValidation("feed_key must be following, latest, notifications, or list:<id>")
}
