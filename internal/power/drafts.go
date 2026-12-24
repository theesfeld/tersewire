package power

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/rivo/uniseg"
	"golang.org/x/text/unicode/norm"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	defaultSchedulerInterval = 15 * time.Second
	maxScheduledBatchPerRun  = 100
	maxDraftBodyGraphemes    = 4096
	maxDraftPollOptionLen    = 50
	maxDraftPublishAttempts  = 3
	maxDraftLastErrorLen     = 1000
	draftSchedulePastGrace   = 1 * time.Minute
	draftClaimTimeout        = 10 * time.Second
	draftPublishTimeout      = 30 * time.Second
	draftFinalizeTimeout     = 10 * time.Second
	draftClaimLeaseDuration  = 5 * time.Minute
)

// DraftInput holds the payload for creating or updating a post draft or scheduled post.
type DraftInput struct {
	Body            string     `json:"body"`
	MediaIDs        []string   `json:"media_ids"`
	InReplyToPostID *int64     `json:"in_reply_to_post_id,omitempty,string"`
	QuoteOfID       *int64     `json:"quote_of_id,omitempty,string"`
	PollOptions     []string   `json:"poll_options"`
	PollDurationMin int        `json:"poll_duration_min"`
	ScheduledAt     *time.Time `json:"scheduled_at,omitempty"`
}

func validateAndMarshalDraftInput(in DraftInput) (mediaJSON, pollJSON []byte, scheduledAt *time.Time, err error) {
	if len(in.Body) > maxDraftBodyGraphemes*32 {
		return nil, nil, nil, model.ErrValidation(fmt.Sprintf("Draft body cannot exceed %d characters", maxDraftBodyGraphemes))
	}
	bodyNFC := norm.NFC.String(in.Body)
	if uniseg.GraphemeClusterCount(bodyNFC) > maxDraftBodyGraphemes || utf8.RuneCountInString(bodyNFC) > maxDraftBodyGraphemes*8 {
		return nil, nil, nil, model.ErrValidation(fmt.Sprintf("Draft body cannot exceed %d characters", maxDraftBodyGraphemes))
	}

	if len(in.MediaIDs) > 4 {
		return nil, nil, nil, model.ErrValidation("Draft cannot attach more than 4 media items")
	}
	mediaIDs := make([]string, 0, len(in.MediaIDs))
	for _, raw := range in.MediaIDs {
		trimmed := strings.TrimSpace(raw)
		id, parseErr := strconv.ParseInt(trimmed, 10, 64)
		if parseErr != nil || id <= 0 {
			return nil, nil, nil, model.ErrValidation("Each media_id must be a positive integer Snowflake ID")
		}
		mediaIDs = append(mediaIDs, strconv.FormatInt(id, 10))
	}

	pollOpts := make([]string, 0, len(in.PollOptions))
	for _, opt := range in.PollOptions {
		t := norm.NFC.String(strings.TrimSpace(opt))
		if t != "" {
			if uniseg.GraphemeClusterCount(t) > maxDraftPollOptionLen {
				return nil, nil, nil, model.ErrValidation(fmt.Sprintf("Each poll option cannot exceed %d characters", maxDraftPollOptionLen))
			}
			pollOpts = append(pollOpts, t)
		}
	}
	if len(pollOpts) != 0 && (len(pollOpts) < 2 || len(pollOpts) > 4) {
		return nil, nil, nil, model.ErrValidation("Poll must have between 2 and 4 non-empty options")
	}
	if in.PollDurationMin < 0 {
		return nil, nil, nil, model.ErrValidation("poll_duration_min cannot be negative")
	}

	if strings.TrimSpace(bodyNFC) == "" && len(mediaIDs) == 0 && in.QuoteOfID == nil {
		return nil, nil, nil, model.ErrValidation("Draft must contain text, media, or a quote")
	}

	if in.ScheduledAt != nil {
		if in.ScheduledAt.IsZero() {
			return nil, nil, nil, model.ErrValidation("scheduled_at must be a valid timestamp")
		}
		t := in.ScheduledAt.UTC()
		if t.Before(time.Now().UTC().Add(-draftSchedulePastGrace)) {
			return nil, nil, nil, model.ErrValidation("scheduled_at must be in the future")
		}
		scheduledAt = &t
	}

	mediaJSON, err = json.Marshal(mediaIDs)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("marshal draft media_ids: %w", err)
	}
	pollJSON, err = json.Marshal(pollOpts)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("marshal draft poll_options: %w", err)
	}
	return mediaJSON, pollJSON, scheduledAt, nil
}

func scanDraft(row pgx.Row) (*model.PostDraft, error) {
	var (
		d        model.PostDraft
		mediaRaw []byte
		pollRaw  []byte
	)
	if err := row.Scan(
		&d.ID,
		&d.AuthorID,
		&d.Body,
		&mediaRaw,
		&d.InReplyToPostID,
		&d.QuoteOfID,
		&pollRaw,
		&d.PollDurationMin,
		&d.ScheduledAt,
		&d.PublishedPostID,
		&d.UpdatedAt,
		&d.CreatedAt,
	); err != nil {
		return nil, err
	}
	if len(mediaRaw) > 0 {
		if err := json.Unmarshal(mediaRaw, &d.MediaIDs); err != nil {
			return nil, fmt.Errorf("unmarshal draft media_ids: %w", err)
		}
	}
	if d.MediaIDs == nil {
		d.MediaIDs = []string{}
	}
	if len(pollRaw) > 0 {
		if err := json.Unmarshal(pollRaw, &d.PollOptions); err != nil {
			return nil, fmt.Errorf("unmarshal draft poll_options: %w", err)
		}
	}
	if d.PollOptions == nil {
		d.PollOptions = []string{}
	}
	return &d, nil
}

// CreateDraft persists a new unpublished draft or future-scheduled post for authorID.
func (s *Service) CreateDraft(ctx context.Context, authorID int64, in DraftInput) (*model.PostDraft, error) {
	mediaJSON, pollJSON, scheduledAt, err := validateAndMarshalDraftInput(in)
	if err != nil {
		return nil, err
	}

	id, err := s.nextID()
	if err != nil {
		return nil, fmt.Errorf("generate draft id: %w", err)
	}

	row := s.db.QueryRow(ctx, `
		INSERT INTO post_drafts (
			id, author_id, body, media_ids, in_reply_to_post_id, quote_of_id,
			poll_options, poll_duration_min, scheduled_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id, author_id, body, media_ids, in_reply_to_post_id, quote_of_id,
		          poll_options, poll_duration_min, scheduled_at, published_post_id,
		          updated_at, created_at
	`, id, authorID, in.Body, mediaJSON, in.InReplyToPostID, in.QuoteOfID, pollJSON, in.PollDurationMin, scheduledAt)

	d, err := scanDraft(row)
	if err != nil {
		if isPgErrCode(err, pgForeignKeyViolation) {
			return nil, model.ErrNotFound("Author not found")
		}
		return nil, fmt.Errorf("create draft: %w", err)
	}
	return d, nil
}

func (s *Service) inspectDraftMutationError(ctx context.Context, authorID, draftID int64) error {
	var (
		publishedPostID *int64
		claimedAt       *time.Time
		dbNow           time.Time
	)
	err := s.db.QueryRow(ctx, `
		SELECT published_post_id, claimed_at, NOW()
		FROM post_drafts
		WHERE id = $1 AND author_id = $2
	`, draftID, authorID).Scan(&publishedPostID, &claimedAt, &dbNow)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Draft not found")
		}
		return fmt.Errorf("inspect draft state: %w", err)
	}
	if publishedPostID != nil {
		return model.ErrConflict("Scheduled post has already been published")
	}
	if claimedAt != nil && !claimedAt.Before(dbNow.Add(-draftClaimLeaseDuration)) {
		return model.ErrConflict("Scheduled post is currently being published")
	}
	// Draft exists and is still unpublished, meaning the mutation lost a tight race against an active lease.
	return model.ErrConflict("Scheduled post is currently being published")
}

// UpdateDraft updates an unpublished draft owned by authorID.
// Editing a previously failed scheduled draft resets its failure state so it can be retried.
func (s *Service) UpdateDraft(ctx context.Context, authorID, draftID int64, in DraftInput) (*model.PostDraft, error) {
	mediaJSON, pollJSON, scheduledAt, err := validateAndMarshalDraftInput(in)
	if err != nil {
		return nil, err
	}

	row := s.db.QueryRow(ctx, `
		UPDATE post_drafts
		SET body                = $1,
		    media_ids           = $2,
		    in_reply_to_post_id = $3,
		    quote_of_id         = $4,
		    poll_options        = $5,
		    poll_duration_min   = $6,
		    scheduled_at        = $7,
		    publish_attempts    = 0,
		    last_error          = '',
		    failed_at           = NULL,
		    claimed_at          = NULL,
		    updated_at          = NOW()
		WHERE id = $8
		  AND author_id = $9
		  AND published_post_id IS NULL
		  AND (claimed_at IS NULL OR claimed_at < NOW() - make_interval(secs => $10))
		RETURNING id, author_id, body, media_ids, in_reply_to_post_id, quote_of_id,
		          poll_options, poll_duration_min, scheduled_at, published_post_id,
		          updated_at, created_at
	`, in.Body, mediaJSON, in.InReplyToPostID, in.QuoteOfID, pollJSON, in.PollDurationMin, scheduledAt, draftID, authorID, draftClaimLeaseDuration.Seconds())

	d, err := scanDraft(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, s.inspectDraftMutationError(ctx, authorID, draftID)
		}
		return nil, fmt.Errorf("update draft: %w", err)
	}
	return d, nil
}

// DeleteDraft deletes an unpublished draft owned by authorID.
func (s *Service) DeleteDraft(ctx context.Context, authorID, draftID int64) error {
	tag, err := s.db.Exec(ctx, `
		DELETE FROM post_drafts
		WHERE id = $1
		  AND author_id = $2
		  AND published_post_id IS NULL
		  AND (claimed_at IS NULL OR claimed_at < NOW() - make_interval(secs => $3))
	`, draftID, authorID, draftClaimLeaseDuration.Seconds())
	if err != nil {
		return fmt.Errorf("delete draft: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return s.inspectDraftMutationError(ctx, authorID, draftID)
	}
	return nil
}

// ListDrafts returns all unpublished drafts and pending scheduled posts for authorID,
// ordered by most recently updated first.
func (s *Service) ListDrafts(ctx context.Context, authorID int64) ([]model.PostDraft, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, author_id, body, media_ids, in_reply_to_post_id, quote_of_id,
		       poll_options, poll_duration_min, scheduled_at, published_post_id,
		       updated_at, created_at
		FROM post_drafts
		WHERE author_id = $1
		  AND published_post_id IS NULL
		ORDER BY updated_at DESC, id DESC
	`, authorID)
	if err != nil {
		return nil, fmt.Errorf("list drafts: %w", err)
	}
	defer rows.Close()

	drafts := make([]model.PostDraft, 0)
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			return nil, fmt.Errorf("scan draft: %w", err)
		}
		drafts = append(drafts, *d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate drafts: %w", err)
	}
	return drafts, nil
}

// PublishDueScheduled safely claims due scheduled drafts (scheduled_at <= NOW() AND published_post_id IS NULL AND failed_at IS NULL)
// via a short-lived FOR UPDATE SKIP LOCKED claim-lease transaction so concurrent callers never
// double-publish and no PostgreSQL transaction or lock is ever held across publishFn.
// Repeatedly failing or permanently invalid drafts are quarantined with failed_at so they can
// never starve other scheduled posts.
func (s *Service) PublishDueScheduled(ctx context.Context, publishFn func(ctx context.Context, d model.PostDraft) (int64, error)) (int, error) {
	if publishFn == nil {
		return 0, model.ErrValidation("publishFn is required")
	}

	published := 0
	var errs []error
	skippedIDs := make([]int64, 0)

	for i := 0; i < maxScheduledBatchPerRun; i++ {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}

		claimed, ok, err := s.claimAndPublishOne(ctx, skippedIDs, publishFn)
		if !ok {
			if err != nil {
				errs = append(errs, err)
			}
			break
		}
		if err != nil {
			skippedIDs = append(skippedIDs, claimed)
			errs = append(errs, err)
			continue
		}
		published++
	}

	return published, errors.Join(errs...)
}

func isPermanentPublishError(err error) bool {
	var appErr *model.AppError
	if !errors.As(err, &appErr) {
		return false
	}
	switch appErr.Status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

func truncateDraftError(msg string) string {
	if len(msg) <= maxDraftLastErrorLen {
		return msg
	}
	runes := []rune(msg)
	if len(runes) <= maxDraftLastErrorLen {
		return msg
	}
	return string(runes[:maxDraftLastErrorLen])
}

// claimNextDueDraft runs Short Tx 1: selects 1 due unleased draft with FOR UPDATE SKIP LOCKED,
// verifies author suspension (quarantining suspended/missing authors immediately), stamps a
// 5-minute claimed_at lease token, and commits so zero DB locks or connections are held across publishFn.
func (s *Service) claimNextDueDraft(ctx context.Context, skippedIDs []int64) (draft *model.PostDraft, leaseToken time.Time, found bool, err error) {
	claimCtx, claimCancel := context.WithTimeout(ctx, draftClaimTimeout)
	defer claimCancel()

	tx, err := s.db.Begin(claimCtx)
	if err != nil {
		return nil, time.Time{}, false, fmt.Errorf("begin scheduled publish claim tx: %w", err)
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer rbCancel()
		_ = tx.Rollback(rbCtx)
	}()

	var row pgx.Row
	if len(skippedIDs) == 0 {
		row = tx.QueryRow(claimCtx, `
			SELECT id, author_id, body, media_ids, in_reply_to_post_id, quote_of_id,
			       poll_options, poll_duration_min, scheduled_at, published_post_id,
			       updated_at, created_at
			FROM post_drafts
			WHERE published_post_id IS NULL
			  AND failed_at IS NULL
			  AND scheduled_at IS NOT NULL
			  AND scheduled_at <= NOW()
			  AND (claimed_at IS NULL OR claimed_at < NOW() - make_interval(secs => $1))
			ORDER BY scheduled_at ASC, id ASC
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		`, draftClaimLeaseDuration.Seconds())
	} else {
		row = tx.QueryRow(claimCtx, `
			SELECT id, author_id, body, media_ids, in_reply_to_post_id, quote_of_id,
			       poll_options, poll_duration_min, scheduled_at, published_post_id,
			       updated_at, created_at
			FROM post_drafts
			WHERE published_post_id IS NULL
			  AND failed_at IS NULL
			  AND scheduled_at IS NOT NULL
			  AND scheduled_at <= NOW()
			  AND (claimed_at IS NULL OR claimed_at < NOW() - make_interval(secs => $2))
			  AND NOT (id = ANY($1::bigint[]))
			ORDER BY scheduled_at ASC, id ASC
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		`, skippedIDs, draftClaimLeaseDuration.Seconds())
	}

	draft, err = scanDraft(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, time.Time{}, false, nil
		}
		return nil, time.Time{}, false, fmt.Errorf("claim due scheduled draft: %w", err)
	}

	var (
		suspendedAt *time.Time
		preErr      error
	)
	if suspErr := tx.QueryRow(claimCtx, `SELECT suspended_at FROM users WHERE id = $1`, draft.AuthorID).Scan(&suspendedAt); suspErr != nil {
		if errors.Is(suspErr, pgx.ErrNoRows) {
			preErr = model.ErrNotFound("Author not found")
		} else {
			preErr = fmt.Errorf("check scheduled draft author suspension: %w", suspErr)
		}
	} else if suspendedAt != nil {
		preErr = model.ErrAccountSuspended()
	}

	if preErr != nil {
		commitCtx, commitCancel := context.WithTimeout(context.WithoutCancel(ctx), draftFinalizeTimeout)
		defer commitCancel()

		permanent := isPermanentPublishError(preErr)
		errMsg := truncateDraftError(preErr.Error())
		if _, updErr := tx.Exec(commitCtx, `
			UPDATE post_drafts
			SET publish_attempts = publish_attempts + 1,
			    last_error       = $2,
			    failed_at        = CASE
			        WHEN $3::boolean OR publish_attempts + 1 >= $4 THEN NOW()
			        ELSE failed_at
			    END,
			    claimed_at       = NULL,
			    updated_at       = NOW()
			WHERE id = $1
		`, draft.ID, errMsg, permanent, maxDraftPublishAttempts); updErr != nil {
			return draft, time.Time{}, true, fmt.Errorf("record scheduled draft %d pre-check failure (%v): %w", draft.ID, preErr, updErr)
		}
		if commitErr := tx.Commit(commitCtx); commitErr != nil {
			return draft, time.Time{}, true, fmt.Errorf("commit scheduled draft %d pre-check failure (%v): %w", draft.ID, preErr, commitErr)
		}
		committed = true
		return draft, time.Time{}, true, fmt.Errorf("publish scheduled draft %d: %w", draft.ID, preErr)
	}

	if err := tx.QueryRow(claimCtx, `
		UPDATE post_drafts
		SET claimed_at = NOW(),
		    updated_at = NOW()
		WHERE id = $1
		RETURNING claimed_at
	`, draft.ID).Scan(&leaseToken); err != nil {
		return draft, time.Time{}, true, fmt.Errorf("lease scheduled draft %d: %w", draft.ID, err)
	}

	if err := tx.Commit(claimCtx); err != nil {
		return draft, time.Time{}, true, fmt.Errorf("commit scheduled draft %d lease: %w", draft.ID, err)
	}
	committed = true

	return draft, leaseToken, true, nil
}

func (s *Service) claimAndPublishOne(ctx context.Context, skippedIDs []int64, publishFn func(ctx context.Context, d model.PostDraft) (int64, error)) (draftID int64, found bool, err error) {
	// 1. Short Tx 1: acquire a durable claimed_at lease and commit immediately.
	draft, leaseToken, ok, err := s.claimNextDueDraft(ctx, skippedIDs)
	if !ok {
		return 0, false, err
	}
	if err != nil {
		return draft.ID, true, err
	}

	// 2. Publish completely outside any DB transaction with a bounded per-draft timeout
	// so concurrent DeleteUserAccount or MaxConns=1 pools can never deadlock.
	pubCtx, pubCancel := context.WithTimeout(ctx, draftPublishTimeout)
	postID, pubErr := publishFn(pubCtx, *draft)
	pubCancel()
	if pubErr == nil && postID <= 0 {
		pubErr = fmt.Errorf("publishFn returned invalid post ID %d", postID)
	}

	// 3. Short Tx 2 (finalize): use a shutdown-safe context so graceful cancellation right
	// after publishFn succeeds still records published_post_id (or failure state) cleanly.
	finalizeCtx, finalizeCancel := context.WithTimeout(context.WithoutCancel(ctx), draftFinalizeTimeout)
	defer finalizeCancel()

	if pubErr != nil {
		permanent := isPermanentPublishError(pubErr)
		errMsg := truncateDraftError(pubErr.Error())
		if _, updErr := s.db.Exec(finalizeCtx, `
			UPDATE post_drafts
			SET publish_attempts = publish_attempts + 1,
			    last_error       = $2,
			    failed_at        = CASE
			        WHEN $3::boolean OR publish_attempts + 1 >= $4 THEN NOW()
			        ELSE failed_at
			    END,
			    claimed_at       = NULL,
			    updated_at       = NOW()
			WHERE id = $1
			  AND published_post_id IS NULL
			  AND claimed_at = $5
		`, draft.ID, errMsg, permanent, maxDraftPublishAttempts, leaseToken); updErr != nil {
			return draft.ID, true, fmt.Errorf("record scheduled draft %d failure (%v): %w", draft.ID, pubErr, updErr)
		}
		return draft.ID, true, fmt.Errorf("publish scheduled draft %d: %w", draft.ID, pubErr)
	}

	tag, err := s.db.Exec(finalizeCtx, `
		UPDATE post_drafts
		SET published_post_id = $1,
		    claimed_at        = NULL,
		    updated_at        = NOW()
		WHERE id = $2
		  AND published_post_id IS NULL
		  AND claimed_at = $3
	`, postID, draft.ID, leaseToken)
	if err != nil {
		return draft.ID, true, fmt.Errorf("mark scheduled draft %d published: %w", draft.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return draft.ID, true, fmt.Errorf("scheduled draft %d publish lease lost before finalization", draft.ID)
	}

	return draft.ID, true, nil
}

// StartScheduler starts a background goroutine that periodically calls PublishDueScheduled
// until ctx is canceled. The returned channel is closed once the worker exits cleanly.
func (s *Service) StartScheduler(ctx context.Context, interval time.Duration, publishFn func(ctx context.Context, d model.PostDraft) (int64, error)) <-chan struct{} {
	if interval <= 0 {
		interval = defaultSchedulerInterval
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = s.PublishDueScheduled(ctx, publishFn)
			}
		}
	}()
	return done
}
