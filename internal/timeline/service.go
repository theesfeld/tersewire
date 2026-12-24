package timeline

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
)

const (
	defaultTimelineLimit = 20
	maxTimelineLimit     = 50
)

type blockChecker interface {
	IsBlockedEitherWay(ctx context.Context, userA, userB int64) (bool, error)
}

// Service implements Tersewire's strictly reverse-chronological Timeline Service (TLS).
// All timelines are ordered strictly by Snowflake ID DESC with zero ranking or scoring.
type Service struct {
	db                 *pgxpool.Pool
	rdb                *redis.Client
	graph              GraphStore
	hydrator           PostHydrator
	celebrityThreshold int
	fanout             *Fanout
}

// New creates a Timeline Service backed by PostgreSQL, Redis, GraphStore, and PostHydrator.
func New(db *pgxpool.Pool, rdb *redis.Client, graph GraphStore, hydrator PostHydrator, cfg *config.Config) *Service {
	threshold := DefaultCelebrityThreshold
	if cfg != nil && cfg.FanoutCelebrityThreshold > 0 {
		threshold = cfg.FanoutCelebrityThreshold
	}
	f := NewFanout(db, rdb, graph, threshold)
	return &Service{
		db:                 db,
		rdb:                rdb,
		graph:              graph,
		hydrator:           hydrator,
		celebrityThreshold: threshold,
		fanout:             f,
	}
}

// Fanout returns the underlying hybrid fan-out engine.
func (s *Service) Fanout() *Fanout {
	return s.fanout
}

// Close shuts down the fan-out worker pool and drains pending jobs cleanly.
func (s *Service) Close() {
	if s.fanout != nil {
		s.fanout.Close()
	}
}

// EnqueuePostCreated delegates to the hybrid fan-out engine.
func (s *Service) EnqueuePostCreated(postID, authorID int64, isReply bool) {
	s.fanout.EnqueuePostCreated(postID, authorID, isReply)
}

// EnqueuePostDeleted delegates to the hybrid fan-out engine.
func (s *Service) EnqueuePostDeleted(postID, authorID int64) {
	s.fanout.EnqueuePostDeleted(postID, authorID)
}

// OnFollow backfills recent posts of a newly followed non-celebrity account.
func (s *Service) OnFollow(ctx context.Context, followerID, targetID int64) error {
	return s.fanout.OnFollow(ctx, followerID, targetID)
}

// OnUnfollow evicts the viewer's cached home timeline so unfollowed posts vanish cleanly.
func (s *Service) OnUnfollow(ctx context.Context, followerID, targetID int64) error {
	return s.fanout.OnUnfollow(ctx, followerID, targetID)
}

// RebuildGlobalTimeline rebuilds the Redis timeline:global ZSET directly from PostgreSQL's
// latest live non-reply posts and returns the number of posts indexed.
func (s *Service) RebuildGlobalTimeline(ctx context.Context) (int64, error) {
	if s.db == nil {
		return 0, errors.New("timeline rebuild requires database pool")
	}

	rows, err := s.db.Query(ctx, `
		SELECT p.id
		FROM posts p
		JOIN users u ON u.id = p.author_id
		WHERE p.deleted_at IS NULL
		  AND p.in_reply_to_post_id IS NULL
		  AND u.is_protected = FALSE
		  AND u.suspended_at IS NULL
		ORDER BY p.id DESC
		LIMIT $1
	`, GlobalTimelineLimit)
	if err != nil {
		return 0, fmt.Errorf("query posts for global timeline rebuild: %w", err)
	}
	defer rows.Close()

	members := make([]redis.Z, 0, 256)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return 0, fmt.Errorf("scan post id for global timeline rebuild: %w", err)
		}
		members = append(members, redis.Z{
			Score:  float64(id),
			Member: strconv.FormatInt(id, 10),
		})
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate global timeline rebuild: %w", err)
	}

	if s.rdb != nil {
		pipe := s.rdb.Pipeline()
		pipe.Del(ctx, globalTimelineKey)
		if len(members) > 0 {
			pipe.ZAdd(ctx, globalTimelineKey, members...)
		}
		pipe.Set(ctx, globalTimelineWarm, "1", timelineWarmTTL)
		if _, err := pipe.Exec(ctx); err != nil {
			return 0, fmt.Errorf("write rebuilt global timeline to redis: %w", err)
		}
	}

	return int64(len(members)), nil
}

// GetFollowingTimeline returns the viewer's strictly reverse-chronological Following feed.
// It reads timeline:home:{viewerID}, pull-merges followed celebrity accounts from
// timeline:user:{cid} via k-way descending merge, and falls back seamlessly to PostgreSQL
// on cold caches or deep pagination beyond the 800-item Redis window.
func (s *Service) GetFollowingTimeline(ctx context.Context, viewerID int64, cursor int64, limit int) (*model.CursorPage[model.Post], error) {
	limit = clampLimit(limit)
	if viewerID <= 0 {
		return emptyPostPage(), nil
	}

	var followingIDs []int64
	if s.graph != nil {
		var err error
		followingIDs, err = s.graph.GetFollowingIDs(ctx, viewerID)
		if err != nil {
			return nil, fmt.Errorf("following timeline graph lookup: %w", err)
		}
	}

	var excluded map[int64]struct{}
	if s.graph != nil {
		var err error
		excluded, err = s.graph.GetExcludedAuthorIDs(ctx, viewerID)
		if err != nil {
			return nil, fmt.Errorf("following timeline excluded authors: %w", err)
		}
	}

	// Build active followee set (excluding muted/blocked accounts, always including self).
	activeFollowees := make([]int64, 0, len(followingIDs))
	seen := make(map[int64]struct{}, len(followingIDs)+1)
	seen[viewerID] = struct{}{}
	for _, id := range followingIDs {
		if _, dup := seen[id]; dup {
			continue
		}
		if _, skip := excluded[id]; skip {
			continue
		}
		seen[id] = struct{}{}
		activeFollowees = append(activeFollowees, id)
	}

	// Partition active followees into celebrities (>= threshold) and regular accounts.
	celebSet, err := s.identifyCelebrities(ctx, activeFollowees)
	if err != nil {
		return nil, fmt.Errorf("following timeline celebrity lookup: %w", err)
	}

	celebrityIDs := make([]int64, 0, len(celebSet))
	regularAuthorIDs := make([]int64, 0, len(activeFollowees)+1)
	regularAuthorIDs = append(regularAuthorIDs, viewerID)
	allAuthorIDs := make([]int64, 0, len(activeFollowees)+1)
	allAuthorIDs = append(allAuthorIDs, viewerID)

	for _, id := range activeFollowees {
		allAuthorIDs = append(allAuthorIDs, id)
		if _, isCeleb := celebSet[id]; isCeleb {
			celebrityIDs = append(celebrityIDs, id)
		} else {
			regularAuthorIDs = append(regularAuthorIDs, id)
		}
	}

	viewerPtr := model.Int64Ptr(viewerID)

	if s.rdb != nil {
		page, ok, err := s.readFollowingFromRedis(ctx, viewerID, regularAuthorIDs, celebrityIDs, allAuthorIDs, cursor, limit)
		if err != nil {
			return nil, err
		}
		if ok {
			return page, nil
		}
	}

	// Seamless PostgreSQL fallback (cold Redis unavailable or deep cursor beyond Redis cap).
	return s.readFollowingFromPostgres(ctx, allAuthorIDs, viewerPtr, cursor, limit)
}

func parseOldestZSetID(members []string) int64 {
	if len(members) == 0 {
		return 0
	}
	id, err := strconv.ParseInt(members[0], 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func (s *Service) readFollowingFromRedis(
	ctx context.Context,
	viewerID int64,
	regularAuthorIDs []int64,
	celebrityIDs []int64,
	allAuthorIDs []int64,
	cursor int64,
	limit int,
) (*model.CursorPage[model.Post], bool, error) {
	homeKey := homeTimelineKey(viewerID)
	homeWarmKey := homeTimelineWarmKey(viewerID)

	// Check warm state, ZSET cardinalities, and oldest member IDs in one Redis round-trip.
	pipe := s.rdb.Pipeline()
	homeWarmCmd := pipe.Exists(ctx, homeWarmKey)
	homeCardCmd := pipe.ZCard(ctx, homeKey)
	homeOldestCmd := pipe.ZRange(ctx, homeKey, 0, 0)
	celebWarmCmds := make([]*redis.IntCmd, len(celebrityIDs))
	celebCardCmds := make([]*redis.IntCmd, len(celebrityIDs))
	celebOldestCmds := make([]*redis.StringSliceCmd, len(celebrityIDs))
	for i, cid := range celebrityIDs {
		ckey := userTimelineKey(cid)
		celebWarmCmds[i] = pipe.Exists(ctx, userTimelineWarmKey(cid))
		celebCardCmds[i] = pipe.ZCard(ctx, ckey)
		celebOldestCmds[i] = pipe.ZRange(ctx, ckey, 0, 0)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		// Redis unreachable; let caller fall back to PostgreSQL cleanly.
		return nil, false, nil
	}

	homeCard := homeCardCmd.Val()
	homeOldest := parseOldestZSetID(homeOldestCmd.Val())
	if homeWarmCmd.Val() == 0 {
		warmedCount, err := s.warmHomeTimeline(ctx, viewerID, regularAuthorIDs)
		if err == nil {
			if warmedCount > homeCard {
				homeCard = warmedCount
			}
			if homeCard >= HomeTimelineLimit {
				if members, rerr := s.rdb.ZRange(ctx, homeKey, 0, 0).Result(); rerr == nil {
					homeOldest = parseOldestZSetID(members)
				}
			}
		}
	}

	celebCards := make([]int64, len(celebrityIDs))
	celebOldests := make([]int64, len(celebrityIDs))
	for i, cid := range celebrityIDs {
		celebCards[i] = celebCardCmds[i].Val()
		celebOldests[i] = parseOldestZSetID(celebOldestCmds[i].Val())
		if celebWarmCmds[i].Val() == 0 {
			warmedCount, err := s.warmUserTimeline(ctx, cid)
			if err == nil {
				if warmedCount > celebCards[i] {
					celebCards[i] = warmedCount
				}
				if celebCards[i] >= UserTimelineLimit {
					if members, rerr := s.rdb.ZRange(ctx, userTimelineKey(cid), 0, 0).Result(); rerr == nil {
						celebOldests[i] = parseOldestZSetID(members)
					}
				}
			}
		}
	}

	// Compute capBoundary = max(oldestID of every ZSET whose card >= its limit).
	// Any ID <= capBoundary may be missing older posts evicted from a capped ZSET,
	// so Redis may only emit IDs strictly > capBoundary before delegating to PostgreSQL.
	var capBoundary int64
	anyAtCap := false
	if homeCard >= HomeTimelineLimit {
		anyAtCap = true
		if homeOldest > capBoundary {
			capBoundary = homeOldest
		}
	}
	for i, c := range celebCards {
		if c >= UserTimelineLimit {
			anyAtCap = true
			if celebOldests[i] > capBoundary {
				capBoundary = celebOldests[i]
			}
		}
	}

	viewerPtr := model.Int64Ptr(viewerID)
	collected := make([]model.Post, 0, limit+1)
	scanCursor := cursor
	fetchPerSource := max((limit+1)*2, 40)

	for pass := 0; pass < 4 && len(collected) < limit+1; pass++ {
		if anyAtCap && capBoundary > 0 && scanCursor > 0 && scanCursor <= capBoundary {
			if s.db != nil {
				return s.completeFollowingFromPostgres(ctx, collected, allAuthorIDs, viewerPtr, scanCursor, limit)
			}
			break
		}

		lists := make([][]int64, 0, 1+len(celebrityIDs))

		homeIDs, err := readZSetBelowCursor(ctx, s.rdb, homeKey, scanCursor, fetchPerSource)
		if err != nil {
			return nil, false, nil
		}
		if len(homeIDs) > 0 {
			lists = append(lists, homeIDs)
		}

		for _, cid := range celebrityIDs {
			cIDs, err := readZSetBelowCursor(ctx, s.rdb, userTimelineKey(cid), scanCursor, fetchPerSource)
			if err != nil {
				return nil, false, nil
			}
			if len(cIDs) > 0 {
				lists = append(lists, cIDs)
			}
		}

		merged := kWayMergeDesc(lists, fetchPerSource)
		if len(merged) == 0 {
			if anyAtCap && s.db != nil {
				// Scrolled past the cached 800-item Redis window; seamlessly complete from PG.
				return s.completeFollowingFromPostgres(ctx, collected, allAuthorIDs, viewerPtr, scanCursor, limit)
			}
			break
		}

		crossedBoundary := false
		if anyAtCap && capBoundary > 0 {
			cut := len(merged)
			for i, id := range merged {
				if id <= capBoundary {
					cut = i
					crossedBoundary = true
					break
				}
			}
			merged = merged[:cut]
		}

		if len(merged) == 0 {
			if s.db != nil {
				return s.completeFollowingFromPostgres(ctx, collected, allAuthorIDs, viewerPtr, scanCursor, limit)
			}
			break
		}

		hydrated, err := s.hydrator.HydrateOrdered(ctx, merged, viewerPtr)
		if err != nil {
			return nil, false, fmt.Errorf("following timeline hydrate: %w", err)
		}
		for _, p := range hydrated {
			if p.InReplyToPostID != nil {
				continue
			}
			collected = append(collected, p)
			if len(collected) >= limit+1 {
				break
			}
		}

		scanCursor = merged[len(merged)-1]
		if crossedBoundary {
			if len(collected) < limit+1 && s.db != nil {
				return s.completeFollowingFromPostgres(ctx, collected, allAuthorIDs, viewerPtr, scanCursor, limit)
			}
			break
		}
		if len(merged) < fetchPerSource {
			// Reached the end of all Redis ZSETs.
			if len(collected) < limit+1 && anyAtCap && s.db != nil {
				return s.completeFollowingFromPostgres(ctx, collected, allAuthorIDs, viewerPtr, scanCursor, limit)
			}
			break
		}
	}

	return buildPostCursorPage(collected, limit), true, nil
}

func (s *Service) completeFollowingFromPostgres(
	ctx context.Context,
	existing []model.Post,
	authorIDs []int64,
	viewerID *int64,
	cursor int64,
	limit int,
) (*model.CursorPage[model.Post], bool, error) {
	need := (limit + 1) - len(existing)
	if need <= 0 {
		return buildPostCursorPage(existing, limit), true, nil
	}

	pgPage, err := s.readFollowingFromPostgres(ctx, authorIDs, viewerID, cursor, need)
	if err != nil {
		return nil, false, err
	}

	seen := make(map[int64]struct{}, len(existing))
	for _, p := range existing {
		seen[p.ID] = struct{}{}
	}
	for _, p := range pgPage.Items {
		if _, dup := seen[p.ID]; dup {
			continue
		}
		seen[p.ID] = struct{}{}
		existing = append(existing, p)
		if len(existing) >= limit+1 {
			break
		}
	}

	// If pgPage itself had more beyond what we took, preserve HasMore.
	if len(existing) <= limit && pgPage.HasMore {
		// Re-fetch one extra to confirm HasMore cleanly, or set HasMore directly.
		items := existing
		if items == nil {
			items = []model.Post{}
		}
		nextCursor := ""
		if len(items) > 0 {
			nextCursor = strconv.FormatInt(items[len(items)-1].ID, 10)
		}
		return &model.CursorPage[model.Post]{
			Items:      items,
			NextCursor: nextCursor,
			HasMore:    true,
		}, true, nil
	}

	return buildPostCursorPage(existing, limit), true, nil
}

func (s *Service) readFollowingFromPostgres(
	ctx context.Context,
	authorIDs []int64,
	viewerID *int64,
	cursor int64,
	limit int,
) (*model.CursorPage[model.Post], error) {
	if s.db == nil || len(authorIDs) == 0 {
		return emptyPostPage(), nil
	}

	collected := make([]model.Post, 0, limit+1)
	scanCursor := cursor
	fetchBatch := max((limit+1)*2, 40)

	for pass := 0; pass < 4 && len(collected) < limit+1; pass++ {
		rows, err := s.db.Query(ctx, `
			SELECT id
			FROM posts
			WHERE author_id = ANY($1::bigint[])
			  AND in_reply_to_post_id IS NULL
			  AND deleted_at IS NULL
			  AND ($2::bigint = 0 OR id < $2::bigint)
			ORDER BY id DESC
			LIMIT $3
		`, authorIDs, scanCursor, fetchBatch)
		if err != nil {
			return nil, fmt.Errorf("following timeline pg query: %w", err)
		}

		ids := make([]int64, 0, fetchBatch)
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("following timeline pg scan: %w", err)
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("following timeline pg rows: %w", err)
		}
		if len(ids) == 0 {
			break
		}

		hydrated, err := s.hydrator.HydrateOrdered(ctx, ids, viewerID)
		if err != nil {
			return nil, fmt.Errorf("following timeline hydrate: %w", err)
		}
		for _, p := range hydrated {
			collected = append(collected, p)
			if len(collected) >= limit+1 {
				break
			}
		}

		scanCursor = ids[len(ids)-1]
		if len(ids) < fetchBatch {
			break
		}
	}

	return buildPostCursorPage(collected, limit), nil
}

// GetLatestTimeline returns the global strictly reverse-chronological timeline
// (all non-reply posts ordered by Snowflake ID DESC).
func (s *Service) GetLatestTimeline(ctx context.Context, viewerID *int64, cursor int64, limit int) (*model.CursorPage[model.Post], error) {
	limit = clampLimit(limit)

	if s.rdb != nil {
		page, ok, err := s.readLatestFromRedis(ctx, viewerID, cursor, limit)
		if err != nil {
			return nil, err
		}
		if ok {
			return page, nil
		}
	}

	return s.readLatestFromPostgres(ctx, viewerID, cursor, limit)
}

func (s *Service) readLatestFromRedis(ctx context.Context, viewerID *int64, cursor int64, limit int) (*model.CursorPage[model.Post], bool, error) {
	pipe := s.rdb.Pipeline()
	warmCmd := pipe.Exists(ctx, globalTimelineWarm)
	cardCmd := pipe.ZCard(ctx, globalTimelineKey)
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, false, nil
	}

	card := cardCmd.Val()
	if warmCmd.Val() == 0 {
		warmed, err := s.warmGlobalTimeline(ctx)
		if err == nil && warmed > card {
			card = warmed
		}
	}

	atCap := card >= GlobalTimelineLimit
	collected := make([]model.Post, 0, limit+1)
	scanCursor := cursor
	fetchBatch := max((limit+1)*2, 40)

	for pass := 0; pass < 4 && len(collected) < limit+1; pass++ {
		ids, err := readZSetBelowCursor(ctx, s.rdb, globalTimelineKey, scanCursor, fetchBatch)
		if err != nil {
			return nil, false, nil
		}
		if len(ids) == 0 {
			if atCap && s.db != nil {
				return s.completeLatestFromPostgres(ctx, collected, viewerID, scanCursor, limit)
			}
			break
		}

		hydrated, err := s.hydrator.HydrateOrdered(ctx, ids, viewerID)
		if err != nil {
			return nil, false, fmt.Errorf("latest timeline hydrate: %w", err)
		}
		for _, p := range hydrated {
			if p.InReplyToPostID != nil {
				continue
			}
			collected = append(collected, p)
			if len(collected) >= limit+1 {
				break
			}
		}

		scanCursor = ids[len(ids)-1]
		if len(ids) < fetchBatch {
			if len(collected) < limit+1 && atCap && s.db != nil {
				return s.completeLatestFromPostgres(ctx, collected, viewerID, scanCursor, limit)
			}
			break
		}
	}

	return buildPostCursorPage(collected, limit), true, nil
}

func (s *Service) completeLatestFromPostgres(
	ctx context.Context,
	existing []model.Post,
	viewerID *int64,
	cursor int64,
	limit int,
) (*model.CursorPage[model.Post], bool, error) {
	need := (limit + 1) - len(existing)
	if need <= 0 {
		return buildPostCursorPage(existing, limit), true, nil
	}

	pgPage, err := s.readLatestFromPostgres(ctx, viewerID, cursor, need)
	if err != nil {
		return nil, false, err
	}

	seen := make(map[int64]struct{}, len(existing))
	for _, p := range existing {
		seen[p.ID] = struct{}{}
	}
	for _, p := range pgPage.Items {
		if _, dup := seen[p.ID]; dup {
			continue
		}
		seen[p.ID] = struct{}{}
		existing = append(existing, p)
		if len(existing) >= limit+1 {
			break
		}
	}

	if len(existing) <= limit && pgPage.HasMore {
		items := existing
		if items == nil {
			items = []model.Post{}
		}
		nextCursor := ""
		if len(items) > 0 {
			nextCursor = strconv.FormatInt(items[len(items)-1].ID, 10)
		}
		return &model.CursorPage[model.Post]{
			Items:      items,
			NextCursor: nextCursor,
			HasMore:    true,
		}, true, nil
	}

	return buildPostCursorPage(existing, limit), true, nil
}

func (s *Service) readLatestFromPostgres(ctx context.Context, viewerID *int64, cursor int64, limit int) (*model.CursorPage[model.Post], error) {
	if s.db == nil {
		return emptyPostPage(), nil
	}

	var excludedSlice []int64
	if viewerID != nil && s.graph != nil {
		excludedMap, err := s.graph.GetExcludedAuthorIDs(ctx, *viewerID)
		if err != nil {
			return nil, fmt.Errorf("latest timeline excluded authors: %w", err)
		}
		if len(excludedMap) > 0 {
			excludedSlice = make([]int64, 0, len(excludedMap))
			for id := range excludedMap {
				excludedSlice = append(excludedSlice, id)
			}
		}
	}

	collected := make([]model.Post, 0, limit+1)
	scanCursor := cursor
	fetchBatch := max((limit+1)*2, 40)

	for pass := 0; pass < 4 && len(collected) < limit+1; pass++ {
		var (
			ids []int64
			err error
		)
		if len(excludedSlice) > 0 {
			ids, err = s.queryLatestIDsExcluding(ctx, excludedSlice, scanCursor, fetchBatch)
		} else {
			ids, err = s.queryLatestIDs(ctx, scanCursor, fetchBatch)
		}
		if err != nil {
			return nil, fmt.Errorf("latest timeline pg query: %w", err)
		}
		if len(ids) == 0 {
			break
		}

		hydrated, err := s.hydrator.HydrateOrdered(ctx, ids, viewerID)
		if err != nil {
			return nil, fmt.Errorf("latest timeline hydrate: %w", err)
		}
		for _, p := range hydrated {
			collected = append(collected, p)
			if len(collected) >= limit+1 {
				break
			}
		}

		scanCursor = ids[len(ids)-1]
		if len(ids) < fetchBatch {
			break
		}
	}

	return buildPostCursorPage(collected, limit), nil
}

func (s *Service) queryLatestIDs(ctx context.Context, cursor int64, limit int) ([]int64, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.id
		FROM posts p
		JOIN users u ON u.id = p.author_id
		WHERE p.in_reply_to_post_id IS NULL
		  AND p.deleted_at IS NULL
		  AND u.is_protected = FALSE
		  AND u.suspended_at IS NULL
		  AND ($1::bigint = 0 OR p.id < $1::bigint)
		ORDER BY p.id DESC
		LIMIT $2
	`, cursor, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Service) queryLatestIDsExcluding(ctx context.Context, excluded []int64, cursor int64, limit int) ([]int64, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.id
		FROM posts p
		JOIN users u ON u.id = p.author_id
		WHERE p.in_reply_to_post_id IS NULL
		  AND p.deleted_at IS NULL
		  AND u.is_protected = FALSE
		  AND u.suspended_at IS NULL
		  AND NOT (p.author_id = ANY($1::bigint[]))
		  AND ($2::bigint = 0 OR p.id < $2::bigint)
		ORDER BY p.id DESC
		LIMIT $3
	`, excluded, cursor, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// GetUserTimeline returns a user's profile timeline for the requested tab:
// "posts" (non-reply posts & reposts, id DESC), "replies" (id DESC),
// "media" (posts with attachments, id DESC), or "likes" (likes.created_at DESC, likes.post_id DESC).
// If a bidirectional block exists between viewerID and targetUserID, returns an empty page cleanly.
func (s *Service) GetUserTimeline(ctx context.Context, targetUserID int64, viewerID *int64, tab string, cursor int64, limit int) (*model.CursorPage[model.Post], error) {
	limit = clampLimit(limit)
	if tab == "" {
		tab = "posts"
	}
	switch tab {
	case "posts", "replies", "media", "likes":
	default:
		return nil, model.ErrValidation(fmt.Sprintf("invalid timeline tab %q: must be posts, replies, media, or likes", tab))
	}

	if targetUserID <= 0 {
		return emptyPostPage(), nil
	}

	if viewerID != nil && *viewerID != targetUserID {
		blocked, err := s.isBlockedEitherWay(ctx, *viewerID, targetUserID)
		if err != nil {
			return nil, fmt.Errorf("user timeline block check: %w", err)
		}
		if blocked {
			return emptyPostPage(), nil
		}
	}

	if s.db == nil {
		return emptyPostPage(), nil
	}

	collected := make([]model.Post, 0, limit+1)
	scanCursor := cursor
	fetchBatch := max((limit+1)*2, 40)

	for pass := 0; pass < 4 && len(collected) < limit+1; pass++ {
		ids, err := s.queryUserTabPostIDs(ctx, targetUserID, tab, scanCursor, fetchBatch)
		if err != nil {
			return nil, fmt.Errorf("user timeline %s query: %w", tab, err)
		}
		if len(ids) == 0 {
			break
		}

		hydrated, err := s.hydrator.HydrateOrdered(ctx, ids, viewerID)
		if err != nil {
			return nil, fmt.Errorf("user timeline hydrate: %w", err)
		}
		for _, p := range hydrated {
			collected = append(collected, p)
			if len(collected) >= limit+1 {
				break
			}
		}

		scanCursor = ids[len(ids)-1]
		if len(ids) < fetchBatch {
			break
		}
	}

	return buildPostCursorPage(collected, limit), nil
}

func (s *Service) queryUserTabPostIDs(ctx context.Context, targetUserID int64, tab string, cursor int64, limit int) ([]int64, error) {
	var (
		query string
		args  []any
	)

	switch tab {
	case "posts":
		query = `
			SELECT id
			FROM posts
			WHERE author_id = $1
			  AND in_reply_to_post_id IS NULL
			  AND deleted_at IS NULL
			  AND ($2::bigint = 0 OR id < $2::bigint)
			ORDER BY id DESC
			LIMIT $3
		`
		args = []any{targetUserID, cursor, limit}

	case "replies":
		query = `
			SELECT id
			FROM posts
			WHERE author_id = $1
			  AND in_reply_to_post_id IS NOT NULL
			  AND deleted_at IS NULL
			  AND ($2::bigint = 0 OR id < $2::bigint)
			ORDER BY id DESC
			LIMIT $3
		`
		args = []any{targetUserID, cursor, limit}

	case "media":
		query = `
			SELECT p.id
			FROM posts p
			WHERE p.author_id = $1
			  AND p.deleted_at IS NULL
			  AND EXISTS (SELECT 1 FROM post_media pm WHERE pm.post_id = p.id)
			  AND ($2::bigint = 0 OR p.id < $2::bigint)
			ORDER BY p.id DESC
			LIMIT $3
		`
		args = []any{targetUserID, cursor, limit}

	case "likes":
		if cursor == 0 {
			query = `
				SELECT l.post_id
				FROM likes l
				JOIN posts p ON p.id = l.post_id
				WHERE l.user_id = $1
				  AND p.deleted_at IS NULL
				ORDER BY l.created_at DESC, l.post_id DESC
				LIMIT $2
			`
			args = []any{targetUserID, limit}
		} else {
			query = `
				WITH cur AS (
					SELECT created_at, post_id
					FROM likes
					WHERE user_id = $1 AND post_id = $2
				)
				SELECT l.post_id
				FROM likes l
				JOIN posts p ON p.id = l.post_id
				LEFT JOIN cur ON TRUE
				WHERE l.user_id = $1
				  AND p.deleted_at IS NULL
				  AND (
					(cur.post_id IS NOT NULL AND (l.created_at, l.post_id) < (cur.created_at, cur.post_id))
					OR (cur.post_id IS NULL AND l.post_id < $2)
				  )
				ORDER BY l.created_at DESC, l.post_id DESC
				LIMIT $3
			`
			args = []any{targetUserID, cursor, limit}
		}
	default:
		return nil, errors.New("unsupported tab")
	}

	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Service) identifyCelebrities(ctx context.Context, userIDs []int64) (map[int64]struct{}, error) {
	celebs := make(map[int64]struct{})
	if s.db == nil || len(userIDs) == 0 {
		return celebs, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT id
		FROM users
		WHERE id = ANY($1::bigint[])
		  AND follower_count >= $2
	`, userIDs, s.celebrityThreshold)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		celebs[id] = struct{}{}
	}
	return celebs, rows.Err()
}

func (s *Service) warmHomeTimeline(ctx context.Context, viewerID int64, regularAuthorIDs []int64) (int64, error) {
	if s.db == nil || s.rdb == nil {
		return 0, nil
	}

	var ids []int64
	if len(regularAuthorIDs) > 0 {
		rows, err := s.db.Query(ctx, `
			SELECT id
			FROM posts
			WHERE author_id = ANY($1::bigint[])
			  AND in_reply_to_post_id IS NULL
			  AND deleted_at IS NULL
			ORDER BY id DESC
			LIMIT $2
		`, regularAuthorIDs, HomeTimelineLimit)
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return 0, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
	}

	homeKey := homeTimelineKey(viewerID)
	pipe := s.rdb.Pipeline()
	if len(ids) > 0 {
		members := make([]redis.Z, len(ids))
		for i, id := range ids {
			members[i] = redis.Z{Score: float64(id), Member: strconv.FormatInt(id, 10)}
		}
		pipe.ZAdd(ctx, homeKey, members...)
		pipe.ZRemRangeByRank(ctx, homeKey, 0, -(HomeTimelineLimit + 1))
	}
	pipe.Set(ctx, homeTimelineWarmKey(viewerID), "1", timelineWarmTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, err
	}
	return int64(len(ids)), nil
}

func (s *Service) warmUserTimeline(ctx context.Context, userID int64) (int64, error) {
	if s.db == nil || s.rdb == nil {
		return 0, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT id
		FROM posts
		WHERE author_id = $1
		  AND in_reply_to_post_id IS NULL
		  AND deleted_at IS NULL
		ORDER BY id DESC
		LIMIT $2
	`, userID, UserTimelineLimit)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	userKey := userTimelineKey(userID)
	pipe := s.rdb.Pipeline()
	if len(ids) > 0 {
		members := make([]redis.Z, len(ids))
		for i, id := range ids {
			members[i] = redis.Z{Score: float64(id), Member: strconv.FormatInt(id, 10)}
		}
		pipe.ZAdd(ctx, userKey, members...)
		pipe.ZRemRangeByRank(ctx, userKey, 0, -(UserTimelineLimit + 1))
	}
	pipe.Set(ctx, userTimelineWarmKey(userID), "1", timelineWarmTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, err
	}
	return int64(len(ids)), nil
}

func (s *Service) warmGlobalTimeline(ctx context.Context) (int64, error) {
	if s.db == nil || s.rdb == nil {
		return 0, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT p.id
		FROM posts p
		JOIN users u ON u.id = p.author_id
		WHERE p.in_reply_to_post_id IS NULL
		  AND p.deleted_at IS NULL
		  AND u.is_protected = FALSE
		  AND u.suspended_at IS NULL
		ORDER BY p.id DESC
		LIMIT $1
	`, GlobalTimelineLimit)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	pipe := s.rdb.Pipeline()
	if len(ids) > 0 {
		members := make([]redis.Z, len(ids))
		for i, id := range ids {
			members[i] = redis.Z{Score: float64(id), Member: strconv.FormatInt(id, 10)}
		}
		pipe.ZAdd(ctx, globalTimelineKey, members...)
		pipe.ZRemRangeByRank(ctx, globalTimelineKey, 0, -(GlobalTimelineLimit + 1))
	}
	pipe.Set(ctx, globalTimelineWarm, "1", timelineWarmTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, err
	}
	return int64(len(ids)), nil
}

func (s *Service) isBlockedEitherWay(ctx context.Context, userA, userB int64) (bool, error) {
	if checker, ok := s.graph.(blockChecker); ok {
		return checker.IsBlockedEitherWay(ctx, userA, userB)
	}
	if s.db == nil {
		return false, nil
	}
	var blocked bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM flock_edges
			WHERE edge_type = 'BLOCK'
			  AND state = 1
			  AND (
				(source_id = $1 AND destination_id = $2)
				OR (source_id = $2 AND destination_id = $1)
			  )
		)
	`, userA, userB).Scan(&blocked)
	return blocked, err
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultTimelineLimit
	}
	if limit > maxTimelineLimit {
		return maxTimelineLimit
	}
	return limit
}

func emptyPostPage() *model.CursorPage[model.Post] {
	return &model.CursorPage[model.Post]{
		Items:   []model.Post{},
		HasMore: false,
	}
}

func buildPostCursorPage(items []model.Post, limit int) *model.CursorPage[model.Post] {
	if len(items) == 0 {
		return emptyPostPage()
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	nextCursor := ""
	if hasMore && len(items) > 0 {
		nextCursor = strconv.FormatInt(items[len(items)-1].ID, 10)
	}
	return &model.CursorPage[model.Post]{
		Items:      items,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}
}

// kWayMergeDesc merges k descending int64 slices into a single strictly descending,
// deduplicated slice of up to maxCount IDs in O(maxCount log k) time.
func kWayMergeDesc(lists [][]int64, maxCount int) []int64 {
	if len(lists) == 0 || maxCount <= 0 {
		return nil
	}
	if len(lists) == 1 {
		src := lists[0]
		out := make([]int64, 0, min(len(src), maxCount))
		var prev int64
		for _, id := range src {
			if len(out) > 0 && id == prev {
				continue
			}
			out = append(out, id)
			prev = id
			if len(out) >= maxCount {
				break
			}
		}
		return out
	}

	h := make(mergeMaxHeap, 0, len(lists))
	for i, l := range lists {
		if len(l) > 0 {
			h = append(h, mergeItem{val: l[0], listIdx: i, elemIdx: 0})
		}
	}
	if len(h) == 0 {
		return nil
	}
	heap.Init(&h)

	out := make([]int64, 0, maxCount)
	var lastEmitted int64
	hasLast := false

	for h.Len() > 0 && len(out) < maxCount {
		top := heap.Pop(&h).(mergeItem)
		if !hasLast || top.val != lastEmitted {
			out = append(out, top.val)
			lastEmitted = top.val
			hasLast = true
		}
		nextIdx := top.elemIdx + 1
		if nextIdx < len(lists[top.listIdx]) {
			heap.Push(&h, mergeItem{
				val:     lists[top.listIdx][nextIdx],
				listIdx: top.listIdx,
				elemIdx: nextIdx,
			})
		}
	}
	return out
}

type mergeItem struct {
	val     int64
	listIdx int
	elemIdx int
}

type mergeMaxHeap []mergeItem

func (h mergeMaxHeap) Len() int           { return len(h) }
func (h mergeMaxHeap) Less(i, j int) bool { return h[i].val > h[j].val }
func (h mergeMaxHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *mergeMaxHeap) Push(x any)        { *h = append(*h, x.(mergeItem)) }
func (h *mergeMaxHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

func sortInt64DescUnique(ids []int64) []int64 {
	if len(ids) <= 1 {
		return ids
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	w := 1
	for i := 1; i < len(ids); i++ {
		if ids[i] != ids[w-1] {
			ids[w] = ids[i]
			w++
		}
	}
	return ids[:w]
}
