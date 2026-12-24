package tweetypie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	minPollOptions       = 2
	maxPollOptions       = 4
	maxPollOptionChars   = 50
	minPollDurationMin   = 60
	maxPollDurationMin   = 10080
	defaultEditWindowMin = 15
)

// followingMapChecker is optionally implemented by GraphStore (e.g. *flock.Service)
// to batch-check follow relationships for protected-account visibility without breaking
// minimal GraphStore implementations.
type followingMapChecker interface {
	GetFollowingMap(ctx context.Context, sourceID int64, targetIDs []int64) (map[int64]bool, error)
}

func validateCreatePollInput(in *model.CreatePollInput) ([]string, error) {
	if in == nil {
		return nil, nil
	}
	if len(in.Options) < minPollOptions || len(in.Options) > maxPollOptions {
		return nil, model.ErrValidation("Poll must have between 2 and 4 options")
	}
	if in.DurationMin < minPollDurationMin || in.DurationMin > maxPollDurationMin {
		return nil, model.ErrValidation("Poll duration must be between 60 and 10080 minutes")
	}

	cleaned := make([]string, len(in.Options))
	for i, raw := range in.Options {
		opt := norm.NFC.String(strings.TrimSpace(raw))
		if opt == "" {
			return nil, model.ErrValidation("Poll options must not be empty")
		}
		if CountGraphemes(opt) > maxPollOptionChars || utf8.RuneCountInString(opt) > maxPollOptionChars {
			return nil, model.ErrValidation(fmt.Sprintf("Each poll option must be at most %d characters", maxPollOptionChars))
		}
		cleaned[i] = opt
	}
	return cleaned, nil
}

// VotePoll records a single vote by userID on the poll attached to postID,
// atomically incrementing poll_options.vote_count, invalidating the post cache,
// and returning the freshly hydrated *model.Poll.
func (s *Service) VotePoll(ctx context.Context, userID, postID int64, optionPosition int) (*model.Poll, error) {
	if userID <= 0 {
		return nil, model.ErrUnauthorized("Authentication required")
	}
	if postID <= 0 {
		return nil, model.ErrNotFound("Poll not found")
	}
	if optionPosition < 0 || optionPosition >= maxPollOptions {
		return nil, model.ErrValidation("Invalid poll option")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin vote poll tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		authorID  int64
		expiresAt time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT p.author_id, pl.expires_at
		FROM polls pl
		JOIN posts p ON p.id = pl.post_id
		WHERE pl.post_id = $1 AND p.deleted_at IS NULL
		FOR KEY SHARE OF p, pl
	`, postID).Scan(&authorID, &expiresAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("Poll not found")
		}
		return nil, fmt.Errorf("lookup poll: %w", err)
	}

	viewerID := userID
	if err := s.checkAuthorVisibilityTx(ctx, tx, authorID, &viewerID); err != nil {
		return nil, err
	}

	if !time.Now().UTC().Before(expiresAt) {
		return nil, model.ErrPollClosed("This poll has closed")
	}

	// Lock the target poll_options row (Tier 3) BEFORE INSERT INTO poll_votes (which
	// acquires FK FOR KEY SHARE on users(user_id), Tier 5) so VotePoll strictly obeys
	// global posts -> poll_options -> users lock ordering against DeleteUserAccount.
	var pollOptionID int64
	err = tx.QueryRow(ctx, `
		SELECT id
		FROM poll_options
		WHERE poll_id = $1 AND position = $2
		FOR NO KEY UPDATE
	`, postID, int16(optionPosition)).Scan(&pollOptionID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrValidation("Poll option does not exist")
		}
		return nil, fmt.Errorf("lock poll option: %w", err)
	}

	var recordedPos int16
	err = tx.QueryRow(ctx, `
		INSERT INTO poll_votes (poll_id, user_id, option_position)
		VALUES ($1, $2, $3)
		ON CONFLICT (poll_id, user_id) DO NOTHING
		RETURNING option_position
	`, postID, userID, int16(optionPosition)).Scan(&recordedPos)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrConflict("You have already voted on this poll")
		}
		return nil, fmt.Errorf("insert poll vote: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE poll_options
		SET vote_count = vote_count + 1
		WHERE id = $1
	`, pollOptionID); err != nil {
		return nil, fmt.Errorf("increment poll option vote_count: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit vote poll tx: %w", err)
	}

	s.InvalidatePostCache(ctx, postID)

	polls, err := s.fetchPolls(ctx, []int64{postID}, &viewerID)
	if err != nil {
		return nil, err
	}
	poll := polls[postID]
	if poll == nil {
		return nil, model.ErrNotFound("Poll not found")
	}
	return poll, nil
}

// fetchPolls batch-hydrates all polls (options, total_votes, viewer_vote, expired, percentages)
// for postIDs in ONE SQL query — strictly zero N+1.
func (s *Service) fetchPolls(ctx context.Context, postIDs []int64, viewerID *int64) (map[int64]*model.Poll, error) {
	result := make(map[int64]*model.Poll)
	if len(postIDs) == 0 {
		return result, nil
	}

	var vid int64
	if viewerID != nil && *viewerID > 0 {
		vid = *viewerID
	}

	rows, err := s.db.Query(ctx, `
		SELECT
			pl.post_id,
			pl.expires_at,
			pl.created_at,
			po.position,
			po.label,
			po.vote_count,
			pv.option_position
		FROM polls pl
		JOIN poll_options po ON po.poll_id = pl.post_id
		LEFT JOIN poll_votes pv ON pv.poll_id = pl.post_id AND pv.user_id = $2
		WHERE pl.post_id = ANY($1::bigint[])
		ORDER BY pl.post_id ASC, po.position ASC
	`, postIDs, vid)
	if err != nil {
		return nil, fmt.Errorf("batch query polls: %w", err)
	}
	defer rows.Close()

	now := time.Now().UTC()
	for rows.Next() {
		var (
			postID     int64
			expiresAt  time.Time
			createdAt  time.Time
			position   int16
			label      string
			voteCount  int
			viewerVote *int16
		)
		if scanErr := rows.Scan(
			&postID, &expiresAt, &createdAt,
			&position, &label, &voteCount, &viewerVote,
		); scanErr != nil {
			return nil, fmt.Errorf("scan poll row: %w", scanErr)
		}

		poll, ok := result[postID]
		if !ok {
			var vv *int16
			if viewerVote != nil {
				v := *viewerVote
				vv = &v
			}
			poll = &model.Poll{
				PostID:     postID,
				Options:    make([]model.PollOption, 0, maxPollOptions),
				ViewerVote: vv,
				ExpiresAt:  expiresAt,
				Expired:    !now.Before(expiresAt),
				CreatedAt:  createdAt,
			}
			result[postID] = poll
		}

		poll.Options = append(poll.Options, model.PollOption{
			Position:  position,
			Label:     label,
			VoteCount: voteCount,
		})
		poll.TotalVotes += voteCount
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate poll rows: %w", err)
	}

	for _, poll := range result {
		if poll.TotalVotes <= 0 {
			continue
		}
		for i := range poll.Options {
			pct := float64(poll.Options[i].VoteCount) * 100.0 / float64(poll.TotalVotes)
			poll.Options[i].Percent = math.Round(pct*10.0) / 10.0
		}
	}

	return result, nil
}

// EditPost updates an existing post's body within the allowed edit window,
// recording the previous body snapshot in post_edits, refreshing hashtags/mentions,
// incrementing edit_count, and invalidating Redis cache.
func (s *Service) EditPost(ctx context.Context, userID, postID int64, newBody string, editWindowMin int) (*model.Post, error) {
	if userID <= 0 {
		return nil, model.ErrUnauthorized("Authentication required")
	}
	if postID <= 0 {
		return nil, model.ErrNotFound("Post not found")
	}
	if editWindowMin <= 0 {
		editWindowMin = defaultEditWindowMin
	}

	maxChars := s.maxPostChars()
	if len(newBody) > maxChars*32 {
		return nil, model.ErrPostTooLong(maxChars)
	}
	body := norm.NFC.String(newBody)
	if CountGraphemes(body) > maxChars || utf8.RuneCountInString(body) > maxChars*8 || len(body) > maxChars*32 {
		return nil, model.ErrPostTooLong(maxChars)
	}

	entities := ExtractEntities(body)
	if pc := s.getPolicyChecker(); pc != nil {
		if err := pc.CheckPostContent(body, entities.Hashtags, entities.Mentions, entities.URLs); err != nil {
			return nil, err
		}
	}
	entitiesJSON, err := json.Marshal(entities)
	if err != nil {
		return nil, fmt.Errorf("marshal edited entities: %w", err)
	}

	editID, err := s.sf.NextID()
	if err != nil {
		return nil, fmt.Errorf("generate post_edit snowflake: %w", err)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin edit post tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		authorID   int64
		prevBody   string
		repostOfID *int64
		quoteOfID  *int64
		createdAt  time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT author_id, body, repost_of_id, quote_of_id, created_at
		FROM posts
		WHERE id = $1 AND deleted_at IS NULL
		FOR UPDATE
	`, postID).Scan(&authorID, &prevBody, &repostOfID, &quoteOfID, &createdAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("Post not found")
		}
		return nil, fmt.Errorf("lookup post for edit: %w", err)
	}

	if authorID != userID {
		return nil, model.ErrForbidden("You can only edit your own posts")
	}
	if repostOfID != nil {
		return nil, model.ErrValidation("Cannot edit a repost")
	}
	if time.Since(createdAt) > time.Duration(editWindowMin)*time.Minute {
		return nil, model.ErrEditWindowExpired("")
	}

	if strings.TrimSpace(body) == "" && quoteOfID == nil {
		var hasMedia bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM post_media WHERE post_id = $1)
		`, postID).Scan(&hasMedia); err != nil {
			return nil, fmt.Errorf("check post media on edit: %w", err)
		}
		if !hasMedia {
			return nil, model.ErrPostEmpty()
		}
	}

	if body == prevBody {
		return nil, model.ErrValidation("Edited post body must be different from the current body")
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO post_edits (id, post_id, previous_body, edited_at)
		VALUES ($1, $2, $3, NOW())
	`, editID, postID, prevBody); err != nil {
		return nil, fmt.Errorf("insert post edit history: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE posts
		SET body = $1,
		    entities = $2,
		    edited_at = NOW(),
		    edit_count = edit_count + 1
		WHERE id = $3
	`, body, entitiesJSON, postID); err != nil {
		return nil, fmt.Errorf("update edited post: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM post_hashtags WHERE post_id = $1`, postID); err != nil {
		return nil, fmt.Errorf("clear post_hashtags on edit: %w", err)
	}
	if len(entities.Hashtags) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO post_hashtags (tag, post_id, created_at)
			SELECT t, $2, $3 FROM unnest($1::text[]) AS t
			ON CONFLICT (tag, post_id) DO NOTHING
		`, entities.Hashtags, postID, createdAt); err != nil {
			return nil, fmt.Errorf("reinsert post_hashtags on edit: %w", err)
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM post_mentions WHERE post_id = $1`, postID); err != nil {
		return nil, fmt.Errorf("clear post_mentions on edit: %w", err)
	}
	if len(entities.Mentions) > 0 {
		lowerHandles := make([]string, len(entities.Mentions))
		for i, h := range entities.Mentions {
			lowerHandles[i] = strings.ToLower(h)
		}
		mRows, err := tx.Query(ctx, `
			SELECT id
			FROM users
			WHERE handle_lower = ANY($1::text[])
		`, lowerHandles)
		if err != nil {
			return nil, fmt.Errorf("resolve edited mentions: %w", err)
		}
		var candidateMentionIDs []int64
		for mRows.Next() {
			var uid int64
			if scanErr := mRows.Scan(&uid); scanErr != nil {
				mRows.Close()
				return nil, fmt.Errorf("scan edited mention user id: %w", scanErr)
			}
			candidateMentionIDs = append(candidateMentionIDs, uid)
		}
		if err := mRows.Err(); err != nil {
			mRows.Close()
			return nil, fmt.Errorf("iterate edited mention user ids: %w", err)
		}
		mRows.Close()

		if len(candidateMentionIDs) > 0 {
			slices.Sort(candidateMentionIDs)
			candidateMentionIDs = slices.Compact(candidateMentionIDs)

			// Lock mentioned users in strict global users.id ASC FOR KEY SHARE order
			// AFTER posts(postID) FOR UPDATE and BEFORE INSERT INTO post_mentions.
			lockRows, err := tx.Query(ctx, `
				SELECT id
				FROM users
				WHERE id = ANY($1::bigint[])
				ORDER BY id ASC
				FOR KEY SHARE
			`, candidateMentionIDs)
			if err != nil {
				return nil, fmt.Errorf("lock edited mention users: %w", err)
			}
			mentionedUserIDs := make([]int64, 0, len(candidateMentionIDs))
			for lockRows.Next() {
				var uid int64
				if scanErr := lockRows.Scan(&uid); scanErr != nil {
					lockRows.Close()
					return nil, fmt.Errorf("scan locked edited mention user id: %w", scanErr)
				}
				mentionedUserIDs = append(mentionedUserIDs, uid)
			}
			if err := lockRows.Err(); err != nil {
				lockRows.Close()
				return nil, fmt.Errorf("iterate locked edited mention user ids: %w", err)
			}
			lockRows.Close()

			if len(mentionedUserIDs) > 0 {
				if _, err := tx.Exec(ctx, `
					INSERT INTO post_mentions (mentioned_user_id, post_id)
					SELECT uid, $2 FROM unnest($1::bigint[]) AS uid
					ON CONFLICT (mentioned_user_id, post_id) DO NOTHING
				`, mentionedUserIDs, postID); err != nil {
					return nil, fmt.Errorf("reinsert post_mentions on edit: %w", err)
				}
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit edit post tx: %w", err)
	}

	s.InvalidatePostCache(ctx, postID)

	hydrated, err := s.HydratePosts(ctx, []int64{postID}, &userID)
	if err != nil {
		return nil, fmt.Errorf("hydrate edited post: %w", err)
	}
	post := hydrated[postID]
	if post == nil {
		return nil, model.ErrNotFound("Post not found")
	}
	return post, nil
}

// GetEditHistory returns chronological snapshots of prior revisions for postID,
// enforcing block and protected-account visibility for viewerID.
func (s *Service) GetEditHistory(ctx context.Context, postID int64, viewerID *int64) ([]model.PostEdit, error) {
	if postID <= 0 {
		return nil, model.ErrNotFound("Post not found")
	}

	var authorID int64
	err := s.db.QueryRow(ctx, `
		SELECT author_id
		FROM posts
		WHERE id = $1 AND deleted_at IS NULL
	`, postID).Scan(&authorID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("Post not found")
		}
		return nil, fmt.Errorf("lookup post for edit history: %w", err)
	}

	if err := s.checkAuthorVisibility(ctx, authorID, viewerID); err != nil {
		return nil, err
	}

	rows, err := s.db.Query(ctx, `
		SELECT id, post_id, previous_body, edited_at
		FROM post_edits
		WHERE post_id = $1
		ORDER BY edited_at ASC, id ASC
	`, postID)
	if err != nil {
		return nil, fmt.Errorf("query post edit history: %w", err)
	}
	defer rows.Close()

	edits := make([]model.PostEdit, 0)
	for rows.Next() {
		var e model.PostEdit
		if scanErr := rows.Scan(&e.ID, &e.PostID, &e.PreviousBody, &e.EditedAt); scanErr != nil {
			return nil, fmt.Errorf("scan post edit: %w", scanErr)
		}
		edits = append(edits, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate post edits: %w", err)
	}
	return edits, nil
}

// checkAuthorVisibility verifies that viewerID is allowed to view content by authorID
// (not blocked either way, and if authorID is protected, viewerID is the author or follows them).
// Always fails closed on user-store, database, or graph errors.
func (s *Service) checkAuthorVisibility(ctx context.Context, authorID int64, viewerID *int64) error {
	if viewerID != nil && *viewerID == authorID {
		return nil
	}

	if viewerID != nil && s.graph != nil {
		blocked, err := s.graph.IsBlockedEitherWay(ctx, *viewerID, authorID)
		if err != nil {
			return fmt.Errorf("check author visibility block: %w", err)
		}
		if blocked {
			return model.ErrBlocked("Cannot view this post due to a block")
		}
	}

	var isProtected bool
	if s.users != nil {
		u, err := s.users.GetByID(ctx, authorID)
		if err != nil {
			return fmt.Errorf("lookup author visibility: %w", err)
		}
		if u == nil {
			return model.ErrNotFound("Author not found")
		}
		if u.SuspendedAt != nil {
			return model.ErrNotFound("Post not found")
		}
		isProtected = u.IsProtected
	} else {
		var suspendedAt *time.Time
		if err := s.db.QueryRow(ctx, `SELECT is_protected, suspended_at FROM users WHERE id = $1`, authorID).Scan(&isProtected, &suspendedAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return model.ErrNotFound("Author not found")
			}
			return fmt.Errorf("lookup author protection: %w", err)
		}
		if suspendedAt != nil {
			return model.ErrNotFound("Post not found")
		}
	}

	if !isProtected {
		return nil
	}

	if viewerID == nil || *viewerID <= 0 {
		return model.ErrForbidden("This account's posts are protected")
	}

	if s.graph != nil {
		if fc, ok := s.graph.(followingMapChecker); ok {
			followingMap, err := fc.GetFollowingMap(ctx, *viewerID, []int64{authorID})
			if err != nil {
				return fmt.Errorf("check protected author follow: %w", err)
			}
			if followingMap[authorID] {
				return nil
			}
			return model.ErrForbidden("This account's posts are protected")
		}
	}

	if s.db != nil {
		var following bool
		if err := s.db.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM flock_edges
				WHERE source_id = $1
				  AND edge_type = $2
				  AND destination_id = $3
				  AND state = $4
			)
		`, *viewerID, string(model.EdgeFollow), authorID, model.EdgeStateNormal).Scan(&following); err != nil {
			return fmt.Errorf("check protected author follow db: %w", err)
		}
		if following {
			return nil
		}
	}

	return model.ErrForbidden("This account's posts are protected")
}

// isBlockedEitherWayTx checks bidirectional BLOCK edges directly on an open pgx.Tx
// so transactional write paths never acquire a second connection from s.db.
func (s *Service) isBlockedEitherWayTx(ctx context.Context, tx pgx.Tx, a, b int64) (bool, error) {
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

// checkAuthorVisibilityTx verifies viewerID may view content by authorID directly on tx
// (checking users.is_protected, users.suspended_at, and flock_edges BLOCK/FOLLOW on tx
// with zero secondary s.db pool acquisitions). Always fails closed on DB errors.
func (s *Service) checkAuthorVisibilityTx(ctx context.Context, tx pgx.Tx, authorID int64, viewerID *int64) error {
	if viewerID != nil && *viewerID == authorID {
		return nil
	}

	if viewerID != nil && *viewerID > 0 {
		blocked, err := s.isBlockedEitherWayTx(ctx, tx, *viewerID, authorID)
		if err != nil {
			return fmt.Errorf("check author visibility block: %w", err)
		}
		if blocked {
			return model.ErrBlocked("Cannot view this post due to a block")
		}
	}

	var (
		isProtected bool
		suspendedAt *time.Time
	)
	if err := tx.QueryRow(ctx, `
		SELECT is_protected, suspended_at
		FROM users
		WHERE id = $1
	`, authorID).Scan(&isProtected, &suspendedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Author not found")
		}
		return fmt.Errorf("lookup author visibility: %w", err)
	}
	if suspendedAt != nil {
		return model.ErrNotFound("Post not found")
	}

	if !isProtected {
		return nil
	}
	if viewerID == nil || *viewerID <= 0 {
		return model.ErrForbidden("This account's posts are protected")
	}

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
	`, *viewerID, string(model.EdgeFollow), authorID, model.EdgeStateNormal).Scan(&following); err != nil {
		return fmt.Errorf("check protected author follow: %w", err)
	}
	if following {
		return nil
	}
	return model.ErrForbidden("This account's posts are protected")
}

