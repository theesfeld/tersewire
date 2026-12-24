package instance

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	maxReportDetailsLen = 500
	maxResolutionLen    = 300
	defaultReportsLimit = 30
	maxReportsLimit     = 100
)

var validReportReasons = map[string]struct{}{
	"spam":          {},
	"harassment":    {},
	"impersonation": {},
	"illegal":       {},
	"other":         {},
}

// CreateReport validates and inserts a new moderation report against a post and/or user.
func (s *Service) CreateReport(ctx context.Context, reporterID int64, req model.CreateReportRequest) (*model.Report, error) {
	if reporterID <= 0 {
		return nil, model.ErrUnauthorized("Authentication required")
	}

	reason := strings.ToLower(strings.TrimSpace(req.Reason))
	if _, ok := validReportReasons[reason]; !ok {
		return nil, model.ErrValidation("reason must be one of: spam, harassment, impersonation, illegal, other")
	}

	details := norm.NFC.String(strings.TrimSpace(req.Details))
	if utf8.RuneCountInString(details) > maxReportDetailsLen {
		return nil, model.ErrValidation(fmt.Sprintf("details must be at most %d characters", maxReportDetailsLen))
	}

	var targetUserID *int64
	if req.TargetUserID != nil && *req.TargetUserID > 0 {
		id := *req.TargetUserID
		targetUserID = &id
	}
	var targetPostID *int64
	if req.TargetPostID != nil && *req.TargetPostID > 0 {
		id := *req.TargetPostID
		targetPostID = &id
	}

	handleLookup := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(req.TargetUserHandle), "@"))

	reportID, err := s.nextID()
	if err != nil {
		return nil, fmt.Errorf("generate report id: %w", err)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create report tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if targetUserID == nil && handleLookup != "" {
		var uid int64
		err := tx.QueryRow(ctx, `SELECT id FROM users WHERE handle_lower = $1`, handleLookup).Scan(&uid)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, model.ErrNotFound("Reported user not found")
			}
			return nil, fmt.Errorf("lookup reported user by handle: %w", err)
		}
		targetUserID = &uid
	}

	// Global lock DAG: acquire Tier 1 posts(targetPostID) FOR KEY SHARE BEFORE Tier 5 users
	// (ORDER BY id ASC FOR KEY SHARE) so INSERT INTO reports FK triggers never invert lock order.
	if targetPostID != nil {
		var postAuthorID int64
		err := tx.QueryRow(ctx, `
			SELECT author_id
			FROM posts
			WHERE id = $1 AND deleted_at IS NULL
			FOR KEY SHARE
		`, *targetPostID).Scan(&postAuthorID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, model.ErrNotFound("Post not found")
			}
			return nil, fmt.Errorf("lock reported post: %w", err)
		}

		var (
			authorIsProtected bool
			authorSuspendedAt *time.Time
		)
		err = tx.QueryRow(ctx, `
			SELECT is_protected, suspended_at
			FROM users
			WHERE id = $1
		`, postAuthorID).Scan(&authorIsProtected, &authorSuspendedAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, model.ErrNotFound("Post not found")
			}
			return nil, fmt.Errorf("lookup reported post author: %w", err)
		}
		if authorSuspendedAt != nil {
			return nil, model.ErrNotFound("Post not found")
		}
		if reporterID != postAuthorID {
			var blocked bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1
					FROM flock_edges
					WHERE edge_type = 'BLOCK'
					  AND state = 1
					  AND ((source_id = $1 AND destination_id = $2)
					    OR (source_id = $2 AND destination_id = $1))
				)
			`, reporterID, postAuthorID).Scan(&blocked); err != nil {
				return nil, fmt.Errorf("check block before report: %w", err)
			}
			if blocked {
				return nil, model.ErrNotFound("Post not found")
			}

			if authorIsProtected {
				var following bool
				if err := tx.QueryRow(ctx, `
					SELECT EXISTS (
						SELECT 1
						FROM flock_edges
						WHERE source_id = $1
						  AND destination_id = $2
						  AND edge_type = 'FOLLOW'
						  AND state = 1
					)
				`, reporterID, postAuthorID).Scan(&following); err != nil {
					return nil, fmt.Errorf("check follow before report: %w", err)
				}
				if !following {
					return nil, model.ErrNotFound("Post not found")
				}
			}
		}
		if targetUserID != nil && *targetUserID != postAuthorID {
			return nil, model.ErrValidation("target_user does not match the author of target_post")
		}
		if targetUserID == nil {
			targetUserID = &postAuthorID
		}
	}

	if targetUserID == nil && targetPostID == nil {
		return nil, model.ErrValidation("Must specify target_post_id, target_user_id, or target_user_handle")
	}

	// Tier 5: lock unique non-nil {reporterID, targetUserID} in strictly ascending id ASC order
	// BEFORE INSERT INTO reports so FK triggers on reporter_id / target_user_id never invert against
	// DeleteUserAccount or Flock.
	userLockIDs := make([]int64, 0, 2)
	userLockIDs = append(userLockIDs, reporterID)
	if targetUserID != nil && *targetUserID != reporterID {
		userLockIDs = append(userLockIDs, *targetUserID)
	}
	slices.Sort(userLockIDs)

	lockedUserIDs, err := queryInt64ListTx(ctx, tx, `
		SELECT id
		FROM users
		WHERE id = ANY($1::bigint[])
		ORDER BY id ASC
		FOR KEY SHARE
	`, userLockIDs)
	if err != nil {
		return nil, fmt.Errorf("lock report users: %w", err)
	}
	lockedUsers := make(map[int64]struct{}, len(lockedUserIDs))
	for _, uid := range lockedUserIDs {
		lockedUsers[uid] = struct{}{}
	}
	if targetUserID != nil {
		if _, ok := lockedUsers[*targetUserID]; !ok {
			return nil, model.ErrNotFound("Reported user not found")
		}
	}
	if _, ok := lockedUsers[reporterID]; !ok {
		return nil, model.ErrUnauthorized("Authentication required")
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO reports (id, reporter_id, target_user_id, target_post_id, reason, details)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, reportID, reporterID, targetUserID, targetPostID, reason, details); err != nil {
		return nil, fmt.Errorf("insert report: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create report tx: %w", err)
	}

	return s.GetReport(ctx, reportID)
}

// GetReport fetches a single hydrated report by Snowflake ID.
func (s *Service) GetReport(ctx context.Context, reportID int64) (*model.Report, error) {
	if reportID <= 0 {
		return nil, model.ErrNotFound("Report not found")
	}

	var r model.Report
	err := s.db.QueryRow(ctx, `
		SELECT rep.id, rep.reporter_id, COALESCE(ru.handle, ''),
		       rep.target_user_id, COALESCE(tu.handle, ''),
		       rep.target_post_id, COALESCE(p.body, ''),
		       rep.reason, rep.details, rep.status,
		       rep.resolved_by, COALESCE(au.handle, ''),
		       rep.resolution_note, rep.resolved_at, rep.created_at
		FROM reports rep
		LEFT JOIN users ru ON ru.id = rep.reporter_id
		LEFT JOIN users tu ON tu.id = rep.target_user_id
		LEFT JOIN users au ON au.id = rep.resolved_by
		LEFT JOIN posts p ON p.id = rep.target_post_id
		WHERE rep.id = $1
	`, reportID).Scan(
		&r.ID, &r.ReporterID, &r.ReporterHandle,
		&r.TargetUserID, &r.TargetUserHandle,
		&r.TargetPostID, &r.TargetPostBody,
		&r.Reason, &r.Details, &r.Status,
		&r.ResolvedBy, &r.ResolvedByHandle,
		&r.ResolutionNote, &r.ResolvedAt, &r.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("Report not found")
		}
		return nil, fmt.Errorf("get report: %w", err)
	}
	return &r, nil
}

// ListReports returns cursor-paginated moderation reports filtered optionally by status ('open', 'resolved', 'dismissed', or ''/'all').
func (s *Service) ListReports(ctx context.Context, status string, cursor int64, limit int) (*model.CursorPage[model.Report], error) {
	if limit <= 0 {
		limit = defaultReportsLimit
	}
	if limit > maxReportsLimit {
		limit = maxReportsLimit
	}

	st := strings.ToLower(strings.TrimSpace(status))
	if st == "all" {
		st = ""
	}
	if st != "" && st != "open" && st != "resolved" && st != "dismissed" {
		return nil, model.ErrValidation("status must be 'open', 'resolved', 'dismissed', or 'all'")
	}

	args := make([]any, 0, 3)
	where := make([]string, 0, 2)
	pos := 1

	if st != "" {
		where = append(where, fmt.Sprintf("rep.status = $%d", pos))
		args = append(args, st)
		pos++
	}
	if cursor > 0 {
		where = append(where, fmt.Sprintf("rep.id < $%d", pos))
		args = append(args, cursor)
		pos++
	}

	whereSQL := ""
	if len(where) > 0 {
		whereSQL = "WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, limit+1)

	query := fmt.Sprintf(`
		SELECT rep.id, rep.reporter_id, COALESCE(ru.handle, ''),
		       rep.target_user_id, COALESCE(tu.handle, ''),
		       rep.target_post_id, COALESCE(p.body, ''),
		       rep.reason, rep.details, rep.status,
		       rep.resolved_by, COALESCE(au.handle, ''),
		       rep.resolution_note, rep.resolved_at, rep.created_at
		FROM reports rep
		LEFT JOIN users ru ON ru.id = rep.reporter_id
		LEFT JOIN users tu ON tu.id = rep.target_user_id
		LEFT JOIN users au ON au.id = rep.resolved_by
		LEFT JOIN posts p ON p.id = rep.target_post_id
		%s
		ORDER BY rep.id DESC
		LIMIT $%d
	`, whereSQL, pos)

	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list reports: %w", err)
	}
	defer rows.Close()

	items := make([]model.Report, 0, limit)
	for rows.Next() {
		var r model.Report
		if err := rows.Scan(
			&r.ID, &r.ReporterID, &r.ReporterHandle,
			&r.TargetUserID, &r.TargetUserHandle,
			&r.TargetPostID, &r.TargetPostBody,
			&r.Reason, &r.Details, &r.Status,
			&r.ResolvedBy, &r.ResolvedByHandle,
			&r.ResolutionNote, &r.ResolvedAt, &r.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan report: %w", err)
		}
		items = append(items, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate reports: %w", err)
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}

	page := &model.CursorPage[model.Report]{
		Items:   items,
		HasMore: hasMore,
	}
	if hasMore && len(items) > 0 {
		page.NextCursor = strconv.FormatInt(items[len(items)-1].ID, 10)
	}
	return page, nil
}

// ResolveReport resolves or dismisses a report and optionally executes post deletion and/or user suspension.
func (s *Service) ResolveReport(
	ctx context.Context,
	reportID, actorID int64,
	req model.ResolveReportRequest,
	deletePostFn func(ctx context.Context, postID int64) error,
) (*model.Report, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "dismiss", "delete_post", "suspend_user", "delete_and_suspend":
	default:
		return nil, model.ErrValidation("action must be one of: dismiss, delete_post, suspend_user, delete_and_suspend")
	}

	note := norm.NFC.String(strings.TrimSpace(req.ResolutionNote))
	if utf8.RuneCountInString(note) > maxResolutionLen {
		return nil, model.ErrValidation(fmt.Sprintf("resolution_note must be at most %d characters", maxResolutionLen))
	}

	rep, err := s.GetReport(ctx, reportID)
	if err != nil {
		return nil, err
	}

	// Execute moderation side-effects requested by the resolution action.
	if (action == "delete_post" || action == "delete_and_suspend") && rep.TargetPostID != nil {
		if deletePostFn != nil {
			if err := deletePostFn(ctx, *rep.TargetPostID); err != nil {
				var appErr *model.AppError
				if !(errors.As(err, &appErr) && appErr.Code == model.ErrCodeNotFound) {
					return nil, err
				}
			}
		}
	}
	if (action == "suspend_user" || action == "delete_and_suspend") && rep.TargetUserID != nil {
		if err := s.SuspendUser(ctx, actorID, *rep.TargetUserID); err != nil {
			return nil, err
		}
	}

	newStatus := "resolved"
	if action == "dismiss" {
		newStatus = "dismissed"
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin resolve report tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Global lock DAG: acquire Tier 5 users(actorID) FOR KEY SHARE BEFORE updating reports
	// so reports_resolved_by_fkey never locks reports -> users in reverse order.
	var lockedActorID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR KEY SHARE`, actorID).Scan(&lockedActorID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrUnauthorized("Authentication required")
		}
		return nil, fmt.Errorf("lock resolving actor: %w", err)
	}

	tag, err := tx.Exec(ctx, `
		UPDATE reports
		SET status = $1,
		    resolved_by = $2,
		    resolution_note = $3,
		    resolved_at = NOW()
		WHERE id = $4
	`, newStatus, actorID, note, reportID)
	if err != nil {
		return nil, fmt.Errorf("update report resolution: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, model.ErrNotFound("Report not found")
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit resolve report tx: %w", err)
	}

	return s.GetReport(ctx, reportID)
}
