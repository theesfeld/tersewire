package power

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/theesfeld/tersewire/internal/model"
)

const defaultAutoDeleteInterval = 1 * time.Hour

// ExportAccountData builds a complete, self-service portable JSON account archive for userID,
// including profile, authored posts, bookmarked posts, bookmark folders, following/follower handles,
// lists, and active muted words. Secrets (password hashes, TOTP secrets, recovery hashes) are never exported.
func (s *Service) ExportAccountData(ctx context.Context, userID int64) (*model.AccountExport, error) {
	user, err := s.loadExportUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	instanceName := s.loadInstanceName(ctx)

	likedSet, err := s.loadLikedPostSet(ctx, userID)
	if err != nil {
		return nil, err
	}

	bookmarkedSet, err := s.loadBookmarkedPostSet(ctx, userID)
	if err != nil {
		return nil, err
	}

	posts, err := s.loadExportAuthoredPosts(ctx, user, likedSet, bookmarkedSet)
	if err != nil {
		return nil, err
	}

	bookmarks, err := s.loadExportBookmarkedPosts(ctx, userID, likedSet)
	if err != nil {
		return nil, err
	}

	following, err := s.loadFollowHandles(ctx, userID, true)
	if err != nil {
		return nil, err
	}

	followers, err := s.loadFollowHandles(ctx, userID, false)
	if err != nil {
		return nil, err
	}

	folders, err := s.ListBookmarkFolders(ctx, userID)
	if err != nil {
		return nil, err
	}

	lists, err := s.ListUserLists(ctx, userID, &userID)
	if err != nil {
		return nil, err
	}

	mutedWords, err := s.ListMutedWords(ctx, userID)
	if err != nil {
		return nil, err
	}

	return &model.AccountExport{
		ExportedAt:      time.Now().UTC(),
		Instance:        instanceName,
		User:            user,
		Posts:           posts,
		Following:       following,
		Followers:       followers,
		Bookmarks:       bookmarks,
		BookmarkFolders: folders,
		Lists:           lists,
		MutedWords:      mutedWords,
	}, nil
}

// RunAutoDelete soft-deletes live posts older than each author's configured users.auto_delete_days
// (when auto_delete_days > 0), strictly preserving each user's pinned_post_id, cascades soft-deletion
// to any live bare reposts targeting those doomed posts, and atomically decrements referenced
// parent/target post counters (sorted posts id ASC) followed by users.post_count (sorted users id ASC).
// After committing, invokes the registered AutoDeleteHook (if any) with a bounded shutdown-safe
// context for each deleted post (including cascaded bare reposts) and its related post IDs.
// Returns the total count of soft-deleted posts.
func (s *Service) RunAutoDelete(ctx context.Context) (int64, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin auto-delete tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 1. Identify candidate doomed posts and their immutable parent/target IDs so we can
	// lock all involved post rows in strict global posts.id ASC order before any UPDATE.
	candRows, err := tx.Query(ctx, `
		SELECT p.id, p.in_reply_to_post_id, p.repost_of_id, p.quote_of_id
		FROM posts p
		JOIN users u ON u.id = p.author_id
		WHERE u.auto_delete_days > 0
		  AND p.deleted_at IS NULL
		  AND p.id IS DISTINCT FROM u.pinned_post_id
		  AND p.created_at < NOW() - make_interval(days => u.auto_delete_days)
	`)
	if err != nil {
		return 0, fmt.Errorf("select auto-delete candidates: %w", err)
	}

	candidateIDs := make([]int64, 0)
	lockPostSet := make(map[int64]struct{})
	for candRows.Next() {
		var (
			pid         int64
			inReplyToID *int64
			repostOfID  *int64
			quoteOfID   *int64
		)
		if scanErr := candRows.Scan(&pid, &inReplyToID, &repostOfID, &quoteOfID); scanErr != nil {
			candRows.Close()
			return 0, fmt.Errorf("scan auto-delete candidate: %w", scanErr)
		}
		candidateIDs = append(candidateIDs, pid)
		lockPostSet[pid] = struct{}{}
		if inReplyToID != nil && *inReplyToID > 0 {
			lockPostSet[*inReplyToID] = struct{}{}
		}
		if repostOfID != nil && *repostOfID > 0 {
			lockPostSet[*repostOfID] = struct{}{}
		}
		if quoteOfID != nil && *quoteOfID > 0 {
			lockPostSet[*quoteOfID] = struct{}{}
		}
	}
	if err := candRows.Err(); err != nil {
		candRows.Close()
		return 0, fmt.Errorf("iterate auto-delete candidates: %w", err)
	}
	candRows.Close()

	if len(candidateIDs) == 0 {
		if err := tx.Commit(ctx); err != nil {
			return 0, fmt.Errorf("commit empty auto-delete tx: %w", err)
		}
		return 0, nil
	}

	// 2. Discover live bare reposts targeting candidateIDs and acquire ALL post row locks
	// (candidates + referenced parent/target posts + live cascaded bare reposts) in ONE
	// strictly ascending posts.id ASC FOR UPDATE pass so RunAutoDelete can never invert
	// posts.id ordering against concurrent FlushViews, ClearBookmarks, or DeleteUserAccount.
	const maxAutoDeleteLockAttempts = 8
	var repostCandidateIDs []int64
	lockedAllPosts := false
	for attempt := 0; attempt < maxAutoDeleteLockAttempts; attempt++ {
		if _, err := tx.Exec(ctx, `SAVEPOINT before_auto_delete_post_locks`); err != nil {
			return 0, fmt.Errorf("create auto-delete post-lock savepoint: %w", err)
		}

		repostCandRows, err := tx.Query(ctx, `
			SELECT id
			FROM posts
			WHERE repost_of_id = ANY($1::bigint[])
			  AND deleted_at IS NULL
		`, candidateIDs)
		if err != nil {
			return 0, fmt.Errorf("select auto-delete bare repost candidates: %w", err)
		}
		repostCandidateIDs = repostCandidateIDs[:0]
		for repostCandRows.Next() {
			var rid int64
			if scanErr := repostCandRows.Scan(&rid); scanErr != nil {
				repostCandRows.Close()
				return 0, fmt.Errorf("scan auto-delete bare repost candidate: %w", scanErr)
			}
			repostCandidateIDs = append(repostCandidateIDs, rid)
			lockPostSet[rid] = struct{}{}
		}
		if err := repostCandRows.Err(); err != nil {
			repostCandRows.Close()
			return 0, fmt.Errorf("iterate auto-delete bare repost candidates: %w", err)
		}
		repostCandRows.Close()

		lockPostIDs := make([]int64, 0, len(lockPostSet))
		for pid := range lockPostSet {
			lockPostIDs = append(lockPostIDs, pid)
		}
		slices.Sort(lockPostIDs)

		if _, err := tx.Exec(ctx, `
			SELECT id
			FROM posts
			WHERE id = ANY($1::bigint[])
			ORDER BY id ASC
			FOR UPDATE
		`, lockPostIDs); err != nil {
			return 0, fmt.Errorf("lock posts for auto-delete: %w", err)
		}

		// With all candidate posts now locked FOR UPDATE, no new bare repost targeting them
		// can commit. Verify no concurrent bare repost slipped in between the snapshot read
		// and FOR UPDATE; if one did, release locks via savepoint and re-lock in ascending order.
		recheckRows, err := tx.Query(ctx, `
			SELECT id
			FROM posts
			WHERE repost_of_id = ANY($1::bigint[])
			  AND deleted_at IS NULL
		`, candidateIDs)
		if err != nil {
			return 0, fmt.Errorf("recheck auto-delete bare repost candidates: %w", err)
		}
		missingRepost := false
		for recheckRows.Next() {
			var rid int64
			if scanErr := recheckRows.Scan(&rid); scanErr != nil {
				recheckRows.Close()
				return 0, fmt.Errorf("scan rechecked bare repost candidate: %w", scanErr)
			}
			if _, ok := lockPostSet[rid]; !ok {
				lockPostSet[rid] = struct{}{}
				missingRepost = true
			}
		}
		if err := recheckRows.Err(); err != nil {
			recheckRows.Close()
			return 0, fmt.Errorf("iterate rechecked bare repost candidates: %w", err)
		}
		recheckRows.Close()

		if missingRepost {
			if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_auto_delete_post_locks`); err != nil {
				return 0, fmt.Errorf("rollback auto-delete post-lock savepoint: %w", err)
			}
			continue
		}

		if _, err := tx.Exec(ctx, `RELEASE SAVEPOINT before_auto_delete_post_locks`); err != nil {
			return 0, fmt.Errorf("release auto-delete post-lock savepoint: %w", err)
		}
		lockedAllPosts = true
		break
	}
	if !lockedAllPosts {
		return 0, fmt.Errorf("lock posts for auto-delete: exceeded %d retries due to concurrent reposts", maxAutoDeleteLockAttempts)
	}

	// 3. Soft-delete all still-eligible candidate posts (re-checking deleted_at and pinned_post_id).
	rows, err := tx.Query(ctx, `
		UPDATE posts p
		SET deleted_at = NOW()
		FROM users u
		WHERE p.id = ANY($1::bigint[])
		  AND p.author_id = u.id
		  AND u.auto_delete_days > 0
		  AND p.deleted_at IS NULL
		  AND p.id IS DISTINCT FROM u.pinned_post_id
		  AND p.created_at < NOW() - make_interval(days => u.auto_delete_days)
		RETURNING p.id, p.author_id, p.in_reply_to_post_id, p.repost_of_id, p.quote_of_id
	`, candidateIDs)
	if err != nil {
		return 0, fmt.Errorf("run auto-delete posts: %w", err)
	}

	type deletedPost struct {
		postID         int64
		authorID       int64
		relatedPostIDs []int64
	}
	deleted := make([]deletedPost, 0, len(candidateIDs))
	doomedPostIDs := make([]int64, 0, len(candidateIDs))
	replyDeltas := make(map[int64]int32)
	repostDeltas := make(map[int64]int32)
	quoteDeltas := make(map[int64]int32)
	affectedTargets := make(map[int64]struct{})
	userDecs := make(map[int64]int32)

	for rows.Next() {
		var (
			postID      int64
			authorID    int64
			inReplyToID *int64
			repostOfID  *int64
			quoteOfID   *int64
		)
		if scanErr := rows.Scan(&postID, &authorID, &inReplyToID, &repostOfID, &quoteOfID); scanErr != nil {
			rows.Close()
			return 0, fmt.Errorf("scan auto-deleted post: %w", scanErr)
		}

		doomedPostIDs = append(doomedPostIDs, postID)
		userDecs[authorID]++

		var related []int64
		appendUnique := func(id int64) {
			for _, existing := range related {
				if existing == id {
					return
				}
			}
			related = append(related, id)
		}
		if inReplyToID != nil && *inReplyToID > 0 {
			replyDeltas[*inReplyToID]++
			affectedTargets[*inReplyToID] = struct{}{}
			appendUnique(*inReplyToID)
		}
		if repostOfID != nil && *repostOfID > 0 {
			repostDeltas[*repostOfID]++
			affectedTargets[*repostOfID] = struct{}{}
			appendUnique(*repostOfID)
		}
		if quoteOfID != nil && *quoteOfID > 0 {
			quoteDeltas[*quoteOfID]++
			affectedTargets[*quoteOfID] = struct{}{}
			appendUnique(*quoteOfID)
		}

		deleted = append(deleted, deletedPost{
			postID:         postID,
			authorID:       authorID,
			relatedPostIDs: related,
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("iterate auto-deleted posts: %w", err)
	}
	rows.Close()

	// 4. Cascade soft-delete any still-live pre-locked bare reposts targeting the doomed posts.
	// Every row in repostCandidateIDs was already locked in Step 2's single posts.id ASC pass.
	if len(doomedPostIDs) > 0 && len(repostCandidateIDs) > 0 {
		repostRows, err := tx.Query(ctx, `
			UPDATE posts
			SET deleted_at = NOW()
			WHERE id = ANY($1::bigint[])
			  AND repost_of_id = ANY($2::bigint[])
			  AND deleted_at IS NULL
			RETURNING id, author_id, repost_of_id
		`, repostCandidateIDs, doomedPostIDs)
		if err != nil {
			return 0, fmt.Errorf("cascade auto-delete bare reposts: %w", err)
		}
		for repostRows.Next() {
			var (
				repostID   int64
				reposterID int64
				targetID   *int64
			)
			if scanErr := repostRows.Scan(&repostID, &reposterID, &targetID); scanErr != nil {
				repostRows.Close()
				return 0, fmt.Errorf("scan cascaded auto-delete bare repost: %w", scanErr)
			}
			userDecs[reposterID]++
			var related []int64
			if targetID != nil && *targetID > 0 {
				related = []int64{*targetID}
			}
			deleted = append(deleted, deletedPost{
				postID:         repostID,
				authorID:       reposterID,
				relatedPostIDs: related,
			})
		}
		if err := repostRows.Err(); err != nil {
			repostRows.Close()
			return 0, fmt.Errorf("iterate cascaded auto-delete bare reposts: %w", err)
		}
		repostRows.Close()
	}

	// 5. Decrement parent/target post counters sorted by posts.id ASC FIRST (before updating users).
	if len(affectedTargets) > 0 {
		targetIDs := make([]int64, 0, len(affectedTargets))
		for tid := range affectedTargets {
			targetIDs = append(targetIDs, tid)
		}
		slices.Sort(targetIDs)

		for _, tid := range targetIDs {
			if _, err := tx.Exec(ctx, `
				UPDATE posts
				SET reply_count  = GREATEST(reply_count - $2, 0),
				    repost_count = GREATEST(repost_count - $3, 0),
				    quote_count  = GREATEST(quote_count - $4, 0)
				WHERE id = $1
			`, tid, replyDeltas[tid], repostDeltas[tid], quoteDeltas[tid]); err != nil {
				return 0, fmt.Errorf("decrement auto-delete parent counters: %w", err)
			}
		}
	}

	// 6. Decrement users.post_count (doomed authors + cascaded bare reposters) sorted by users.id ASC.
	if len(userDecs) > 0 {
		userIDs := make([]int64, 0, len(userDecs))
		for uid := range userDecs {
			userIDs = append(userIDs, uid)
		}
		slices.Sort(userIDs)

		for _, uid := range userIDs {
			if _, err := tx.Exec(ctx, `
				UPDATE users
				SET post_count = GREATEST(post_count - $2, 0)
				WHERE id = $1
			`, uid, userDecs[uid]); err != nil {
				return 0, fmt.Errorf("decrement auto-delete user post_count: %w", err)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit auto-delete tx: %w", err)
	}

	s.hookMu.RLock()
	hook := s.autoDeleteHook
	s.hookMu.RUnlock()
	if hook != nil && len(deleted) > 0 {
		hookCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for _, item := range deleted {
			hook(hookCtx, item.postID, item.authorID, item.relatedPostIDs)
		}
	}

	return int64(len(deleted)), nil
}

// StartAutoDeleteWorker launches a background goroutine that periodically runs RunAutoDelete
// until ctx is canceled. The returned channel closes once the goroutine terminates cleanly.
func (s *Service) StartAutoDeleteWorker(ctx context.Context, interval time.Duration) <-chan struct{} {
	if interval <= 0 {
		interval = defaultAutoDeleteInterval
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
				_, _ = s.RunAutoDelete(ctx)
			}
		}
	}()
	return done
}

func (s *Service) loadInstanceName(ctx context.Context) string {
	var name string
	err := s.db.QueryRow(ctx, `SELECT instance_name FROM instance_settings WHERE id = 1`).Scan(&name)
	if err != nil || strings.TrimSpace(name) == "" {
		return "Tersewire"
	}
	return name
}

func (s *Service) loadExportUser(ctx context.Context, userID int64) (*model.User, error) {
	var (
		u             model.User
		originCountry *string
	)
	err := s.db.QueryRow(ctx, `
		SELECT id, handle, display_name, bio, location, avatar_url, banner_url,
		       follower_count, following_count, post_count, created_at,
		       origin_country, is_protected, pinned_post_id, dm_policy,
		       auto_delete_days, totp_enabled
		FROM users
		WHERE id = $1
	`, userID).Scan(
		&u.ID, &u.Handle, &u.DisplayName, &u.Bio, &u.Location, &u.AvatarURL, &u.BannerURL,
		&u.FollowerCount, &u.FollowingCount, &u.PostCount, &u.CreatedAt,
		&originCountry, &u.IsProtected, &u.PinnedPostID, &u.DMPolicy,
		&u.AutoDeleteDays, &u.TOTPEnabled,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("load export user: %w", err)
	}
	if originCountry != nil {
		u.OriginCountry = strings.TrimSpace(*originCountry)
	}
	return &u, nil
}

func (s *Service) loadLikedPostSet(ctx context.Context, userID int64) (map[int64]struct{}, error) {
	rows, err := s.db.Query(ctx, `SELECT post_id FROM likes WHERE user_id = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("load export liked posts: %w", err)
	}
	defer rows.Close()

	set := make(map[int64]struct{})
	for rows.Next() {
		var pid int64
		if err := rows.Scan(&pid); err != nil {
			return nil, fmt.Errorf("scan liked post id: %w", err)
		}
		set[pid] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate liked post ids: %w", err)
	}
	return set, nil
}

func (s *Service) loadBookmarkedPostSet(ctx context.Context, userID int64) (map[int64]struct{}, error) {
	rows, err := s.db.Query(ctx, `SELECT post_id FROM bookmarks WHERE user_id = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("load export bookmarked posts: %w", err)
	}
	defer rows.Close()

	set := make(map[int64]struct{})
	for rows.Next() {
		var pid int64
		if err := rows.Scan(&pid); err != nil {
			return nil, fmt.Errorf("scan bookmarked post id: %w", err)
		}
		set[pid] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bookmarked post ids: %w", err)
	}
	return set, nil
}

func (s *Service) loadExportAuthoredPosts(ctx context.Context, author *model.User, likedSet, bookmarkedSet map[int64]struct{}) ([]*model.Post, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.id, p.author_id, p.body, p.entities,
		       p.in_reply_to_post_id, p.in_reply_to_user_id, p.conversation_id,
		       p.repost_of_id, p.quote_of_id,
		       p.reply_count, p.repost_count, p.quote_count, p.like_count,
		       p.bookmark_count, p.view_count, p.edited_at, p.edit_count, p.created_at
		FROM posts p
		WHERE p.author_id = $1
		  AND p.deleted_at IS NULL
		ORDER BY p.id DESC
	`, author.ID)
	if err != nil {
		return nil, fmt.Errorf("load export authored posts: %w", err)
	}
	defer rows.Close()

	authorPub := author.PublicCopy()
	posts := make([]*model.Post, 0)
	postIDs := make([]int64, 0)
	for rows.Next() {
		p, err := scanExportPost(rows)
		if err != nil {
			return nil, err
		}
		p.Author = authorPub
		_, p.Liked = likedSet[p.ID]
		_, p.Bookmarked = bookmarkedSet[p.ID]
		if author.PinnedPostID != nil && *author.PinnedPostID == p.ID {
			p.IsPinned = true
		}
		posts = append(posts, p)
		postIDs = append(postIDs, p.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate export authored posts: %w", err)
	}

	if err := s.attachMediaToExportPosts(ctx, posts, postIDs); err != nil {
		return nil, err
	}
	return posts, nil
}

func (s *Service) loadExportBookmarkedPosts(ctx context.Context, userID int64, likedSet map[int64]struct{}) ([]*model.Post, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.id, p.author_id, p.body, p.entities,
		       p.in_reply_to_post_id, p.in_reply_to_user_id, p.conversation_id,
		       p.repost_of_id, p.quote_of_id,
		       p.reply_count, p.repost_count, p.quote_count, p.like_count,
		       p.bookmark_count, p.view_count, p.edited_at, p.edit_count, p.created_at,
		       u.id, u.handle, u.display_name, u.bio, u.location, u.avatar_url, u.banner_url,
		       u.follower_count, u.following_count, u.post_count, u.created_at, u.is_protected
		FROM bookmarks b
		JOIN posts p ON p.id = b.post_id AND p.deleted_at IS NULL
		JOIN users u ON u.id = p.author_id
		WHERE b.user_id = $1
		  AND u.suspended_at IS NULL
		  AND NOT EXISTS (
			  SELECT 1 FROM flock_edges blk
			  WHERE blk.edge_type = 'BLOCK'
			    AND blk.state = 1
			    AND (
					(blk.source_id = $1 AND blk.destination_id = p.author_id)
					OR (blk.source_id = p.author_id AND blk.destination_id = $1)
			    )
		  )
		  AND (
			  u.is_protected = FALSE
			  OR p.author_id = $1
			  OR EXISTS (
				  SELECT 1 FROM flock_edges flw
				  WHERE flw.source_id = $1
				    AND flw.destination_id = p.author_id
				    AND flw.edge_type = 'FOLLOW'
				    AND flw.state = 1
			  )
		  )
		ORDER BY b.created_at DESC, b.post_id DESC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("load export bookmarks: %w", err)
	}
	defer rows.Close()

	posts := make([]*model.Post, 0)
	postIDs := make([]int64, 0)
	for rows.Next() {
		var (
			p           model.Post
			entitiesRaw []byte
			au          model.User
		)
		if err := rows.Scan(
			&p.ID, &p.AuthorID, &p.Body, &entitiesRaw,
			&p.InReplyToPostID, &p.InReplyToUserID, &p.ConversationID,
			&p.RepostOfID, &p.QuoteOfID,
			&p.ReplyCount, &p.RepostCount, &p.QuoteCount, &p.LikeCount,
			&p.BookmarkCount, &p.ViewCount, &p.EditedAt, &p.EditCount, &p.CreatedAt,
			&au.ID, &au.Handle, &au.DisplayName, &au.Bio, &au.Location, &au.AvatarURL, &au.BannerURL,
			&au.FollowerCount, &au.FollowingCount, &au.PostCount, &au.CreatedAt, &au.IsProtected,
		); err != nil {
			return nil, fmt.Errorf("scan export bookmarked post: %w", err)
		}
		p.Entities = decodePostEntities(entitiesRaw)
		p.Media = []model.Media{}
		p.Author = &au
		p.Bookmarked = true
		_, p.Liked = likedSet[p.ID]
		posts = append(posts, &p)
		postIDs = append(postIDs, p.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate export bookmarks: %w", err)
	}

	if err := s.attachMediaToExportPosts(ctx, posts, postIDs); err != nil {
		return nil, err
	}
	return posts, nil
}

func (s *Service) attachMediaToExportPosts(ctx context.Context, posts []*model.Post, postIDs []int64) error {
	if len(postIDs) == 0 {
		return nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT pm.post_id, m.id, m.storage_key, m.mime_type, m.width, m.height, m.alt_text
		FROM post_media pm
		JOIN media m ON m.id = pm.media_id
		WHERE pm.post_id = ANY($1::bigint[])
		ORDER BY pm.post_id, pm.position ASC
	`, postIDs)
	if err != nil {
		return fmt.Errorf("load export post media: %w", err)
	}
	defer rows.Close()

	byPost := make(map[int64][]model.Media, len(postIDs))
	for rows.Next() {
		var (
			pid        int64
			m          model.Media
			storageKey string
		)
		if err := rows.Scan(&pid, &m.ID, &storageKey, &m.MimeType, &m.Width, &m.Height, &m.AltText); err != nil {
			return fmt.Errorf("scan export post media: %w", err)
		}
		m.URL = "/media/" + storageKey
		byPost[pid] = append(byPost[pid], m)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate export post media: %w", err)
	}

	for _, p := range posts {
		if items, ok := byPost[p.ID]; ok {
			p.Media = items
		}
	}
	return nil
}

func (s *Service) loadFollowHandles(ctx context.Context, userID int64, following bool) ([]string, error) {
	var query string
	if following {
		query = `
			SELECT u.handle
			FROM flock_edges fe
			JOIN users u ON u.id = fe.destination_id
			WHERE fe.source_id = $1
			  AND fe.edge_type = 'FOLLOW'
			  AND fe.state = 1
			ORDER BY fe.position DESC
		`
	} else {
		query = `
			SELECT u.handle
			FROM flock_edges fe
			JOIN users u ON u.id = fe.source_id
			WHERE fe.destination_id = $1
			  AND fe.edge_type = 'FOLLOW'
			  AND fe.state = 1
			ORDER BY fe.position DESC
		`
	}

	rows, err := s.db.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("load export follow handles: %w", err)
	}
	defer rows.Close()

	handles := make([]string, 0)
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, fmt.Errorf("scan follow handle: %w", err)
		}
		handles = append(handles, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate follow handles: %w", err)
	}
	return handles, nil
}

func scanExportPost(row pgx.Row) (*model.Post, error) {
	var (
		p           model.Post
		entitiesRaw []byte
	)
	if err := row.Scan(
		&p.ID, &p.AuthorID, &p.Body, &entitiesRaw,
		&p.InReplyToPostID, &p.InReplyToUserID, &p.ConversationID,
		&p.RepostOfID, &p.QuoteOfID,
		&p.ReplyCount, &p.RepostCount, &p.QuoteCount, &p.LikeCount,
		&p.BookmarkCount, &p.ViewCount, &p.EditedAt, &p.EditCount, &p.CreatedAt,
	); err != nil {
		return nil, fmt.Errorf("scan export post: %w", err)
	}
	p.Entities = decodePostEntities(entitiesRaw)
	p.Media = []model.Media{}
	return &p, nil
}

func decodePostEntities(raw []byte) model.PostEntities {
	var ent model.PostEntities
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &ent)
	}
	if ent.Mentions == nil {
		ent.Mentions = []string{}
	}
	if ent.Hashtags == nil {
		ent.Hashtags = []string{}
	}
	if ent.URLs == nil {
		ent.URLs = []string{}
	}
	return ent
}
