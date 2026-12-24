package tweetypie

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/theesfeld/tersewire/internal/model"
)

// suspendedBatchChecker is optionally implemented by UserStore (e.g. *gizmoduck.Service)
// so HydratePosts can identify suspended authors from cached user JSON or PostgreSQL
// even after BatchGetByIDs strips SuspendedAt via PublicCopy.
type suspendedBatchChecker interface {
	BatchGetSuspendedIDs(ctx context.Context, ids []int64) (map[int64]bool, error)
}

// cachedPost is the lean raw post row stored in Redis under post:{id}.
type cachedPost struct {
	ID              int64              `json:"id"`
	AuthorID        int64              `json:"author_id"`
	Body            string             `json:"body"`
	Entities        model.PostEntities `json:"entities"`
	InReplyToPostID *int64             `json:"in_reply_to_post_id,omitempty"`
	InReplyToUserID *int64             `json:"in_reply_to_user_id,omitempty"`
	ConversationID  int64              `json:"conversation_id"`
	RepostOfID      *int64             `json:"repost_of_id,omitempty"`
	QuoteOfID       *int64             `json:"quote_of_id,omitempty"`
	ReplyCount      int                `json:"reply_count"`
	RepostCount     int                `json:"repost_count"`
	QuoteCount      int                `json:"quote_count"`
	LikeCount       int                `json:"like_count"`
	BookmarkCount   int                `json:"bookmark_count"`
	ViewCount       int64              `json:"view_count"`
	EditedAt        *time.Time         `json:"edited_at,omitempty"`
	EditCount       int                `json:"edit_count,omitempty"`
	CreatedAt       time.Time          `json:"created_at"`
}

func (c *cachedPost) toModelPost() *model.Post {
	mentions := c.Entities.Mentions
	if mentions == nil {
		mentions = []string{}
	}
	hashtags := c.Entities.Hashtags
	if hashtags == nil {
		hashtags = []string{}
	}
	urls := c.Entities.URLs
	if urls == nil {
		urls = []string{}
	}
	var editedAt *time.Time
	if c.EditedAt != nil {
		t := *c.EditedAt
		editedAt = &t
	}
	return &model.Post{
		ID:       c.ID,
		AuthorID: c.AuthorID,
		Body:     c.Body,
		Entities: model.PostEntities{
			Mentions: mentions,
			Hashtags: hashtags,
			URLs:     urls,
		},
		InReplyToPostID: c.InReplyToPostID,
		InReplyToUserID: c.InReplyToUserID,
		ConversationID:  c.ConversationID,
		RepostOfID:      c.RepostOfID,
		QuoteOfID:       c.QuoteOfID,
		Media:           []model.Media{},
		ReplyCount:      c.ReplyCount,
		RepostCount:     c.RepostCount,
		QuoteCount:      c.QuoteCount,
		LikeCount:       c.LikeCount,
		BookmarkCount:   c.BookmarkCount,
		ViewCount:       c.ViewCount,
		EditedAt:        editedAt,
		EditCount:       c.EditCount,
		CreatedAt:       c.CreatedAt,
	}
}

// HydratePosts batch-hydrates the given post IDs in O(1) round-trips (zero N+1):
// Redis MGET -> PG ANY fallback -> cache misses -> filter deleted & blocked/muted authors ->
// overlay pending Redis views:dirty deltas -> batch Authors, Media, Viewer flags,
// in_reply_to_handle, and depth-1 repost_of / quote_of targets.
func (s *Service) HydratePosts(ctx context.Context, postIDs []int64, viewerID *int64) (map[int64]*model.Post, error) {
	result := make(map[int64]*model.Post)
	if len(postIDs) == 0 {
		return result, nil
	}

	uniqueIDs := dedupeInt64(postIDs)

	var excluded map[int64]struct{}
	if viewerID != nil && s.graph != nil {
		var err error
		excluded, err = s.graph.GetExcludedAuthorIDs(ctx, *viewerID)
		if err != nil {
			return nil, fmt.Errorf("get excluded authors: %w", err)
		}
	}

	topRaw, err := s.fetchRawPosts(ctx, uniqueIDs)
	if err != nil {
		return nil, err
	}

	// Filter out posts from blocked/muted authors.
	for id, raw := range topRaw {
		if _, blocked := excluded[raw.AuthorID]; blocked {
			delete(topRaw, id)
		}
	}
	if len(topRaw) == 0 {
		return result, nil
	}

	// Collect depth-1 repost_of and quote_of references not already fetched.
	refSet := make(map[int64]struct{})
	var missingRefIDs []int64
	for _, raw := range topRaw {
		if raw.RepostOfID != nil {
			rid := *raw.RepostOfID
			if _, ok := topRaw[rid]; !ok {
				if _, seen := refSet[rid]; !seen {
					refSet[rid] = struct{}{}
					missingRefIDs = append(missingRefIDs, rid)
				}
			}
		}
		if raw.QuoteOfID != nil {
			qid := *raw.QuoteOfID
			if _, ok := topRaw[qid]; !ok {
				if _, seen := refSet[qid]; !seen {
					refSet[qid] = struct{}{}
					missingRefIDs = append(missingRefIDs, qid)
				}
			}
		}
	}

	var refRaw map[int64]*cachedPost
	if len(missingRefIDs) > 0 {
		refRaw, err = s.fetchRawPosts(ctx, missingRefIDs)
		if err != nil {
			return nil, err
		}
		for id, raw := range refRaw {
			if _, blocked := excluded[raw.AuthorID]; blocked {
				delete(refRaw, id)
			}
		}
	}

	lookupRaw := func(id int64) *cachedPost {
		if r, ok := topRaw[id]; ok {
			return r
		}
		if refRaw != nil {
			return refRaw[id]
		}
		return nil
	}

	// Bare reposts whose underlying post is deleted or authored by a blocked/muted user are dropped.
	for id, raw := range topRaw {
		if raw.RepostOfID != nil && lookupRaw(*raw.RepostOfID) == nil {
			delete(topRaw, id)
		}
	}
	if len(topRaw) == 0 {
		return result, nil
	}

	// Build unified map of all posts (surviving top-level + depth-1 targets) for single-pass hydration.
	allPosts := make(map[int64]*model.Post, len(topRaw)+len(refRaw))
	for id, raw := range topRaw {
		allPosts[id] = raw.toModelPost()
		if raw.RepostOfID != nil {
			if target := lookupRaw(*raw.RepostOfID); target != nil {
				if _, exists := allPosts[target.ID]; !exists {
					allPosts[target.ID] = target.toModelPost()
				}
			}
		}
		if raw.QuoteOfID != nil {
			if target := lookupRaw(*raw.QuoteOfID); target != nil {
				if _, exists := allPosts[target.ID]; !exists {
					allPosts[target.ID] = target.toModelPost()
				}
			}
		}
	}

	allPostIDs := make([]int64, 0, len(allPosts))
	userIDSet := make(map[int64]struct{}, len(allPosts)*2)
	allUserIDs := make([]int64, 0, len(allPosts)*2)

	for id, p := range allPosts {
		allPostIDs = append(allPostIDs, id)
		if _, seen := userIDSet[p.AuthorID]; !seen {
			userIDSet[p.AuthorID] = struct{}{}
			allUserIDs = append(allUserIDs, p.AuthorID)
		}
		if p.InReplyToUserID != nil {
			uid := *p.InReplyToUserID
			if _, seen := userIDSet[uid]; !seen {
				userIDSet[uid] = struct{}{}
				allUserIDs = append(allUserIDs, uid)
			}
		}
	}

	// 1. Overlay pending Redis views:dirty deltas so view counters reflect live writes immediately.
	if s.rdb != nil && len(allPostIDs) > 0 {
		fields := make([]string, len(allPostIDs))
		for i, id := range allPostIDs {
			fields[i] = strconv.FormatInt(id, 10)
		}
		deltas, err := s.rdb.HMGet(ctx, ViewsDirtyKey, fields...).Result()
		if err == nil {
			for i, val := range deltas {
				if val == nil {
					continue
				}
				var delta int64
				switch v := val.(type) {
				case string:
					delta, _ = strconv.ParseInt(v, 10, 64)
				case int64:
					delta = v
				}
				if delta > 0 {
					allPosts[allPostIDs[i]].ViewCount += delta
				}
			}
		}
	}

	// 2. Batch hydrate Authors and in_reply_to_handle, enforce suspended- and
	//    protected-account visibility, and apply ShowCountryTag policy to hydrated authors.
	if len(allUserIDs) > 0 {
		hiddenAuthors := make(map[int64]struct{})
		var userMap map[int64]*model.User

		if s.users != nil {
			var err error
			userMap, err = s.users.BatchGetByIDs(ctx, allUserIDs)
			if err != nil {
				return nil, fmt.Errorf("batch hydrate authors: %w", err)
			}

			// Collect deleted/missing, suspended (stub stores), and protected authors other than the viewer.
			var protectedAuthorIDs []int64
			for _, uid := range allUserIDs {
				u := userMap[uid]
				if u == nil {
					hiddenAuthors[uid] = struct{}{}
					continue
				}
				if u.SuspendedAt != nil {
					hiddenAuthors[uid] = struct{}{}
					continue
				}
				if u.IsProtected {
					if viewerID == nil || *viewerID != uid {
						protectedAuthorIDs = append(protectedAuthorIDs, uid)
					}
				}
			}

			if sc, ok := s.users.(suspendedBatchChecker); ok {
				suspMap, err := sc.BatchGetSuspendedIDs(ctx, allUserIDs)
				if err != nil {
					return nil, fmt.Errorf("check suspended authors: %w", err)
				}
				for uid, suspended := range suspMap {
					if suspended {
						hiddenAuthors[uid] = struct{}{}
					}
				}
			} else if s.db != nil {
				suspMap, err := s.querySuspendedUserIDs(ctx, allUserIDs)
				if err != nil {
					return nil, fmt.Errorf("check suspended authors fallback: %w", err)
				}
				for uid, suspended := range suspMap {
					if suspended {
						hiddenAuthors[uid] = struct{}{}
					}
				}
			}

			if len(protectedAuthorIDs) > 0 {
				allowed := make(map[int64]bool)
				if viewerID != nil && s.graph != nil {
					if fc, ok := s.graph.(followingMapChecker); ok {
						allowed, err = fc.GetFollowingMap(ctx, *viewerID, protectedAuthorIDs)
						if err != nil {
							return nil, fmt.Errorf("check protected author follows: %w", err)
						}
					}
				}
				for _, uid := range protectedAuthorIDs {
					if !allowed[uid] {
						hiddenAuthors[uid] = struct{}{}
					}
				}
			}
		} else if s.db != nil {
			suspMap, err := s.querySuspendedUserIDs(ctx, allUserIDs)
			if err != nil {
				return nil, fmt.Errorf("check suspended authors fallback: %w", err)
			}
			for uid, suspended := range suspMap {
				if suspended {
					hiddenAuthors[uid] = struct{}{}
				}
			}
		}

		if len(hiddenAuthors) > 0 {
			for id, p := range allPosts {
				if _, hidden := hiddenAuthors[p.AuthorID]; hidden {
					delete(allPosts, id)
					delete(topRaw, id)
				}
			}
			// Drop bare reposts whose underlying target was deleted or hidden.
			for id, raw := range topRaw {
				if raw.RepostOfID != nil {
					if _, ok := allPosts[*raw.RepostOfID]; !ok {
						delete(topRaw, id)
						delete(allPosts, id)
					}
				}
			}
			if len(topRaw) == 0 {
				return result, nil
			}
			allPostIDs = allPostIDs[:0]
			for id := range allPosts {
				allPostIDs = append(allPostIDs, id)
			}
		}

		if userMap != nil {
			showCountry := s.showCountryTag()
			for _, p := range allPosts {
				if u, ok := userMap[p.AuthorID]; ok && u != nil {
					if !showCountry && u.OriginCountry != "" {
						cp := *u
						cp.OriginCountry = ""
						p.Author = &cp
					} else {
						p.Author = u
					}
				}
				if p.InReplyToUserID != nil {
					if u, ok := userMap[*p.InReplyToUserID]; ok && u != nil {
						p.InReplyToHandle = u.Handle
					}
				}
			}
		}
	}

	// 3. Batch hydrate Media attachments.
	if s.media != nil && len(allPostIDs) > 0 {
		mediaMap, err := s.media.BatchGetByPostIDs(ctx, allPostIDs)
		if err != nil {
			return nil, fmt.Errorf("batch hydrate media: %w", err)
		}
		for id, p := range allPosts {
			if m, ok := mediaMap[id]; ok && len(m) > 0 {
				p.Media = m
			} else {
				p.Media = []model.Media{}
			}
		}
	}

	// 4. Batch hydrate native Polls (options + total_votes + viewer_vote + expired) in ONE SQL query.
	if len(allPostIDs) > 0 {
		pollMap, err := s.fetchPolls(ctx, allPostIDs, viewerID)
		if err != nil {
			return nil, err
		}
		for id, poll := range pollMap {
			if p, ok := allPosts[id]; ok {
				p.Poll = poll
			}
		}
	}

	// 5. Batch hydrate viewer engagement flags (liked, reposted, bookmarked) in one pgx.Batch.
	if viewerID != nil && len(allPostIDs) > 0 {
		if err := s.overlayViewerFlags(ctx, *viewerID, allPostIDs, allPosts); err != nil {
			return nil, err
		}
	}

	// 6. Assemble final top-level results with depth-1 embedded repost_of / quote_of copies.
	for id := range topRaw {
		base := allPosts[id]
		if base == nil {
			continue
		}
		cp := *base
		cp.RepostOf = nil
		cp.QuoteOf = nil

		if cp.RepostOfID != nil {
			if target := allPosts[*cp.RepostOfID]; target != nil {
				embedded := *target
				embedded.RepostOf = nil
				embedded.QuoteOf = nil
				cp.RepostOf = &embedded
			}
		}
		if cp.QuoteOfID != nil {
			if target := allPosts[*cp.QuoteOfID]; target != nil {
				embedded := *target
				embedded.RepostOf = nil
				embedded.QuoteOf = nil
				cp.QuoteOf = &embedded
			}
		}
		result[id] = &cp
	}

	return result, nil
}

// HydrateOrdered hydrates postIDs and returns them in exact input order,
// omitting any deleted or viewer-excluded posts.
func (s *Service) HydrateOrdered(ctx context.Context, postIDs []int64, viewerID *int64) ([]model.Post, error) {
	if len(postIDs) == 0 {
		return []model.Post{}, nil
	}
	hydrated, err := s.HydratePosts(ctx, postIDs, viewerID)
	if err != nil {
		return nil, err
	}
	out := make([]model.Post, 0, len(hydrated))
	for _, id := range postIDs {
		if p, ok := hydrated[id]; ok && p != nil {
			out = append(out, *p)
		}
	}
	return out, nil
}

// fetchRawPosts checks Redis MGET first and falls back to a single PostgreSQL
// ANY($1::bigint[]) query for misses, then caches misses back into Redis.
func (s *Service) fetchRawPosts(ctx context.Context, ids []int64) (map[int64]*cachedPost, error) {
	out := make(map[int64]*cachedPost, len(ids))
	if len(ids) == 0 {
		return out, nil
	}

	var missIDs []int64
	if s.rdb != nil {
		keys := make([]string, len(ids))
		for i, id := range ids {
			keys[i] = PostCacheKey(id)
		}
		vals, err := s.rdb.MGet(ctx, keys...).Result()
		if err != nil {
			// Graceful degradation: fall back to PostgreSQL on Redis error.
			missIDs = ids
		} else {
			for i, val := range vals {
				if val == nil {
					missIDs = append(missIDs, ids[i])
					continue
				}
				var rawStr string
				switch v := val.(type) {
				case string:
					rawStr = v
				case []byte:
					rawStr = string(v)
				default:
					missIDs = append(missIDs, ids[i])
					continue
				}
				var cp cachedPost
				if err := json.Unmarshal([]byte(rawStr), &cp); err != nil {
					missIDs = append(missIDs, ids[i])
					continue
				}
				out[cp.ID] = &cp
			}
		}
	} else {
		missIDs = ids
	}

	if len(missIDs) == 0 {
		return out, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT id, author_id, body, entities,
		       in_reply_to_post_id, in_reply_to_user_id, conversation_id,
		       repost_of_id, quote_of_id,
		       reply_count, repost_count, quote_count, like_count, bookmark_count, view_count,
		       edited_at, edit_count,
		       created_at
		FROM posts
		WHERE id = ANY($1::bigint[]) AND deleted_at IS NULL
	`, missIDs)
	if err != nil {
		return nil, fmt.Errorf("query posts fallback: %w", err)
	}
	defer rows.Close()

	var newlyFetched []*cachedPost
	for rows.Next() {
		var cp cachedPost
		var entitiesRaw []byte
		if err := rows.Scan(
			&cp.ID, &cp.AuthorID, &cp.Body, &entitiesRaw,
			&cp.InReplyToPostID, &cp.InReplyToUserID, &cp.ConversationID,
			&cp.RepostOfID, &cp.QuoteOfID,
			&cp.ReplyCount, &cp.RepostCount, &cp.QuoteCount, &cp.LikeCount, &cp.BookmarkCount, &cp.ViewCount,
			&cp.EditedAt, &cp.EditCount,
			&cp.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan post row: %w", err)
		}
		if len(entitiesRaw) > 0 {
			_ = json.Unmarshal(entitiesRaw, &cp.Entities)
		}
		out[cp.ID] = &cp
		newlyFetched = append(newlyFetched, &cp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate post rows: %w", err)
	}

	// Populate Redis cache for misses in one pipeline.
	if s.rdb != nil && len(newlyFetched) > 0 {
		pipe := s.rdb.Pipeline()
		for _, cp := range newlyFetched {
			if payload, err := json.Marshal(cp); err == nil {
				pipe.Set(ctx, PostCacheKey(cp.ID), payload, postCacheTTL)
			}
		}
		_, _ = pipe.Exec(ctx)
	}

	return out, nil
}

// overlayViewerFlags populates Liked, Bookmarked, and Reposted for viewerID across
// allPostIDs in a single pgx.Batch round-trip.
func (s *Service) overlayViewerFlags(ctx context.Context, viewerID int64, allPostIDs []int64, allPosts map[int64]*model.Post) error {
	batch := &pgx.Batch{}
	batch.Queue(`SELECT post_id FROM likes WHERE user_id = $1 AND post_id = ANY($2::bigint[])`, viewerID, allPostIDs)
	batch.Queue(`SELECT post_id FROM bookmarks WHERE user_id = $1 AND post_id = ANY($2::bigint[])`, viewerID, allPostIDs)
	batch.Queue(`SELECT repost_of_id FROM posts WHERE author_id = $1 AND repost_of_id = ANY($2::bigint[]) AND deleted_at IS NULL`, viewerID, allPostIDs)

	br := s.db.SendBatch(ctx, batch)
	defer func() { _ = br.Close() }()

	// 1. Likes
	likeRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("batch query viewer likes: %w", err)
	}
	for likeRows.Next() {
		var pid int64
		if err := likeRows.Scan(&pid); err != nil {
			likeRows.Close()
			return fmt.Errorf("scan viewer like: %w", err)
		}
		if p, ok := allPosts[pid]; ok {
			p.Liked = true
		}
	}
	if err := likeRows.Err(); err != nil {
		likeRows.Close()
		return fmt.Errorf("iterate viewer likes: %w", err)
	}
	likeRows.Close()

	// 2. Bookmarks
	bmRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("batch query viewer bookmarks: %w", err)
	}
	for bmRows.Next() {
		var pid int64
		if err := bmRows.Scan(&pid); err != nil {
			bmRows.Close()
			return fmt.Errorf("scan viewer bookmark: %w", err)
		}
		if p, ok := allPosts[pid]; ok {
			p.Bookmarked = true
		}
	}
	if err := bmRows.Err(); err != nil {
		bmRows.Close()
		return fmt.Errorf("iterate viewer bookmarks: %w", err)
	}
	bmRows.Close()

	// 3. Reposts
	rpRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("batch query viewer reposts: %w", err)
	}
	for rpRows.Next() {
		var pid int64
		if err := rpRows.Scan(&pid); err != nil {
			rpRows.Close()
			return fmt.Errorf("scan viewer repost: %w", err)
		}
		if p, ok := allPosts[pid]; ok {
			p.Reposted = true
		}
	}
	if err := rpRows.Err(); err != nil {
		rpRows.Close()
		return fmt.Errorf("iterate viewer reposts: %w", err)
	}
	rpRows.Close()

	return nil
}

func dedupeInt64(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

func (s *Service) querySuspendedUserIDs(ctx context.Context, ids []int64) (map[int64]bool, error) {
	out := make(map[int64]bool)
	if s.db == nil || len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT id
		FROM users
		WHERE id = ANY($1::bigint[])
		  AND suspended_at IS NOT NULL
	`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

