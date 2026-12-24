package timeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	// HomeTimelineLimit caps per-user home timeline ZSETs to the newest 800 posts.
	HomeTimelineLimit int64 = 800
	// UserTimelineLimit caps per-user authored timeline ZSETs to the newest 800 posts.
	UserTimelineLimit int64 = 800
	// GlobalTimelineLimit caps the global latest timeline ZSET to the newest 2000 posts.
	GlobalTimelineLimit int64 = 2000

	// DefaultCelebrityThreshold is the default follower count at or above which
	// an author switches from fan-out-on-write to fan-out-on-read (pull-merge).
	DefaultCelebrityThreshold = 500

	// FanoutWorkers is the bounded worker pool size for async follower fan-out.
	FanoutWorkers = 16
	// FanoutQueueSize is the bounded buffered channel capacity for pending fan-out jobs.
	FanoutQueueSize = 10000
	// FanoutChunkSize is the number of followers pipelined per Redis round-trip.
	FanoutChunkSize = 500

	timelineWarmTTL       = 24 * time.Hour
	immediateWriteTimeout = 3 * time.Second
	workerJobTimeout      = 15 * time.Second
	globalTimelineKey     = "timeline:global"
	globalTimelineWarm    = "timeline:global:warm"
	globalTimelineCapped  = "timeline:global:capped"
	globalSSEChannel      = "sse:global"
)

// GraphStore is the minimal social-graph consumer interface required by Timeline Service.
type GraphStore interface {
	GetFollowingIDs(ctx context.Context, userID int64) ([]int64, error)
	GetFollowerIDs(ctx context.Context, userID int64) ([]int64, error)
	GetExcludedAuthorIDs(ctx context.Context, viewerID int64) (map[int64]struct{}, error)
}

// PostHydrator is the minimal post-hydration consumer interface required by Timeline Service.
type PostHydrator interface {
	HydrateOrdered(ctx context.Context, postIDs []int64, viewerID *int64) ([]model.Post, error)
}

type fanoutJobKind uint8

const (
	jobPostCreated fanoutJobKind = iota + 1
	jobPostDeleted
)

type fanoutJob struct {
	kind     fanoutJobKind
	postID   int64
	authorID int64
	isReply  bool
}

// Fanout implements Tersewire's hybrid push/pull timeline fan-out engine.
// Normal accounts fan out asynchronously on write via a bounded worker pool
// using chunked Redis pipelines; celebrity accounts skip follower push and
// are k-way merged on read from timeline:user:{authorID}.
type Fanout struct {
	db                 *pgxpool.Pool
	rdb                *redis.Client
	graph              GraphStore
	celebrityThreshold int

	mu     sync.RWMutex
	closed bool
	jobs   chan fanoutJob
	wg     sync.WaitGroup
}

// NewFanout constructs and starts a hybrid fan-out engine with 16 bounded workers.
func NewFanout(db *pgxpool.Pool, rdb *redis.Client, graph GraphStore, celebrityThreshold int) *Fanout {
	if celebrityThreshold < 1 {
		celebrityThreshold = DefaultCelebrityThreshold
	}
	f := &Fanout{
		db:                 db,
		rdb:                rdb,
		graph:              graph,
		celebrityThreshold: celebrityThreshold,
		jobs:               make(chan fanoutJob, FanoutQueueSize),
	}
	f.wg.Add(FanoutWorkers)
	for range FanoutWorkers {
		go f.worker()
	}
	return f
}

// Close stops accepting new fan-out jobs and drains all queued jobs cleanly.
func (f *Fanout) Close() {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	close(f.jobs)
	f.mu.Unlock()

	f.wg.Wait()
}

// EnqueuePostCreated updates immediate timeline caches (author user ZSET, and for
// non-replies global ZSET, author home ZSET, and global SSE channel) and dispatches
// follower push fan-out to the bounded worker pool.
func (f *Fanout) EnqueuePostCreated(postID, authorID int64, isReply bool) {
	if postID <= 0 || authorID <= 0 || isReply {
		return
	}

	if f.rdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), immediateWriteTimeout)
		f.applyImmediatePostCreated(ctx, postID, authorID)
		cancel()
	}

	f.submit(fanoutJob{
		kind:     jobPostCreated,
		postID:   postID,
		authorID: authorID,
		isReply:  isReply,
	})
}

// EnqueuePostDeleted immediately evicts a deleted post from global, author user,
// and author home ZSETs, publishes a post_deleted SSE event on sse:global, and
// asynchronously removes the post from non-celebrity followers' home ZSETs.
func (f *Fanout) EnqueuePostDeleted(postID, authorID int64) {
	if postID <= 0 || authorID <= 0 {
		return
	}

	if f.rdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), immediateWriteTimeout)
		f.applyImmediatePostDeleted(ctx, postID, authorID)
		cancel()
	}

	f.submit(fanoutJob{
		kind:     jobPostDeleted,
		postID:   postID,
		authorID: authorID,
	})
}

// OnFollow backfills targetID's recent non-reply posts into timeline:home:{followerID}
// (capped at 800 entries) when targetID is below the celebrity threshold.
// Celebrity accounts are pull-merged on read and require no backfill.
func (f *Fanout) OnFollow(ctx context.Context, followerID, targetID int64) error {
	if f.rdb == nil || followerID <= 0 || targetID <= 0 || followerID == targetID {
		return nil
	}

	followerCount, err := f.getFollowerCount(ctx, targetID)
	if err != nil {
		return fmt.Errorf("timeline on-follow follower count: %w", err)
	}
	if followerCount >= f.celebrityThreshold {
		// Celebrity accounts are merged on read from timeline:user:{targetID}.
		return nil
	}

	postIDs, err := f.recentAuthorPostIDs(ctx, targetID, HomeTimelineLimit)
	if err != nil {
		return fmt.Errorf("timeline on-follow recent posts: %w", err)
	}
	if len(postIDs) == 0 {
		return nil
	}

	members := make([]redis.Z, len(postIDs))
	for i, pid := range postIDs {
		members[i] = redis.Z{
			Score:  float64(pid),
			Member: strconv.FormatInt(pid, 10),
		}
	}

	homeKey := homeTimelineKey(followerID)
	pipe := f.rdb.Pipeline()
	pipe.ZAdd(ctx, homeKey, members...)
	trimCmd := pipe.ZRemRangeByRank(ctx, homeKey, 0, -(HomeTimelineLimit + 1))
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("timeline on-follow backfill: %w", err)
	}
	if trimCmd.Val() > 0 {
		_ = f.rdb.Set(ctx, homeTimelineCappedKey(followerID), "1", timelineWarmTTL).Err()
	}
	return nil
}

// OnUnfollow invalidates timeline:home:{followerID} so posts from the unfollowed
// account vanish cleanly and the cache rebuilds from PostgreSQL on the next read.
func (f *Fanout) OnUnfollow(ctx context.Context, followerID, targetID int64) error {
	if f.rdb == nil || followerID <= 0 {
		return nil
	}
	if err := f.rdb.Del(ctx, homeTimelineKey(followerID), homeTimelineWarmKey(followerID), homeTimelineCappedKey(followerID)).Err(); err != nil {
		return fmt.Errorf("timeline on-unfollow invalidate: %w", err)
	}
	return nil
}

func (f *Fanout) submit(job fanoutJob) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.closed {
		return
	}
	select {
	case f.jobs <- job:
	default:
		// Bounded queue safeguard: never block the request path under extreme load.
		// Cold/missed entries are seamlessly covered by PG fallback on read.
	}
}

func (f *Fanout) worker() {
	defer f.wg.Done()
	for job := range f.jobs {
		ctx, cancel := context.WithTimeout(context.Background(), workerJobTimeout)
		switch job.kind {
		case jobPostCreated:
			f.processPostCreated(ctx, job)
		case jobPostDeleted:
			f.processPostDeleted(ctx, job)
		}
		cancel()
	}
}

func (f *Fanout) isAuthorProtected(ctx context.Context, authorID int64) bool {
	if f.db == nil || authorID <= 0 {
		return false
	}
	var isProtected bool
	err := f.db.QueryRow(ctx, `SELECT is_protected FROM users WHERE id = $1`, authorID).Scan(&isProtected)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		// Fail closed so transient DB errors never leak protected posts publicly.
		return true
	}
	return isProtected
}

func (f *Fanout) applyImmediatePostCreated(ctx context.Context, postID, authorID int64) {
	member := strconv.FormatInt(postID, 10)
	z := redis.Z{Score: float64(postID), Member: member}

	payload, _ := json.Marshal(model.TimelineEvent{
		Type:     model.EventNewPost,
		PostID:   model.Int64Ptr(postID),
		AuthorID: model.Int64Ptr(authorID),
	})

	protected := f.isAuthorProtected(ctx, authorID)

	userKey := userTimelineKey(authorID)
	homeKey := homeTimelineKey(authorID)

	pipe := f.rdb.Pipeline()
	pipe.ZAdd(ctx, userKey, z)
	userTrimCmd := pipe.ZRemRangeByRank(ctx, userKey, 0, -(UserTimelineLimit + 1))

	var globalTrimCmd *redis.IntCmd
	if !protected {
		pipe.ZAdd(ctx, globalTimelineKey, z)
		globalTrimCmd = pipe.ZRemRangeByRank(ctx, globalTimelineKey, 0, -(GlobalTimelineLimit + 1))
	}

	// Always include the author's own non-reply posts in their Following timeline.
	pipe.ZAdd(ctx, homeKey, z)
	homeTrimCmd := pipe.ZRemRangeByRank(ctx, homeKey, 0, -(HomeTimelineLimit + 1))

	if !protected {
		pipe.Publish(ctx, globalSSEChannel, payload)
	}
	pipe.Publish(ctx, userSSEChannel(authorID), payload)
	_, _ = pipe.Exec(ctx)

	var cappedKeys []string
	if userTrimCmd.Val() > 0 {
		cappedKeys = append(cappedKeys, userTimelineCappedKey(authorID))
	}
	if globalTrimCmd != nil && globalTrimCmd.Val() > 0 {
		cappedKeys = append(cappedKeys, globalTimelineCapped)
	}
	if homeTrimCmd.Val() > 0 {
		cappedKeys = append(cappedKeys, homeTimelineCappedKey(authorID))
	}
	if len(cappedKeys) > 0 {
		cpipe := f.rdb.Pipeline()
		for _, ck := range cappedKeys {
			cpipe.Set(ctx, ck, "1", timelineWarmTTL)
		}
		_, _ = cpipe.Exec(ctx)
	}
}

func (f *Fanout) applyImmediatePostDeleted(ctx context.Context, postID, authorID int64) {
	member := strconv.FormatInt(postID, 10)
	payload, _ := json.Marshal(model.TimelineEvent{
		Type:     model.EventPostDeleted,
		PostID:   model.Int64Ptr(postID),
		AuthorID: model.Int64Ptr(authorID),
	})

	protected := f.isAuthorProtected(ctx, authorID)

	pipe := f.rdb.Pipeline()
	pipe.ZRem(ctx, globalTimelineKey, member)
	pipe.ZRem(ctx, userTimelineKey(authorID), member)
	pipe.ZRem(ctx, homeTimelineKey(authorID), member)
	if !protected {
		pipe.Publish(ctx, globalSSEChannel, payload)
	}
	pipe.Publish(ctx, userSSEChannel(authorID), payload)
	_, _ = pipe.Exec(ctx)
}

func (f *Fanout) processPostCreated(ctx context.Context, job fanoutJob) {
	if f.rdb == nil || f.graph == nil || job.isReply {
		return
	}

	followerCount, err := f.getFollowerCount(ctx, job.authorID)
	if err != nil {
		return
	}
	if followerCount >= f.celebrityThreshold {
		// Fan-Out-on-Read (Celebrity): skip follower push; post remains in
		// timeline:user:{authorID} and is k-way merged on read.
		return
	}

	followerIDs, err := f.graph.GetFollowerIDs(ctx, job.authorID)
	if err != nil || len(followerIDs) == 0 {
		return
	}

	member := strconv.FormatInt(job.postID, 10)
	z := redis.Z{Score: float64(job.postID), Member: member}
	payload, _ := json.Marshal(model.TimelineEvent{
		Type:     model.EventNewPost,
		PostID:   model.Int64Ptr(job.postID),
		AuthorID: model.Int64Ptr(job.authorID),
	})

	type trimTrack struct {
		fid int64
		cmd *redis.IntCmd
	}

	for start := 0; start < len(followerIDs); start += FanoutChunkSize {
		end := start + FanoutChunkSize
		if end > len(followerIDs) {
			end = len(followerIDs)
		}
		chunk := followerIDs[start:end]

		tracked := make([]trimTrack, 0, len(chunk))
		pipe := f.rdb.Pipeline()
		for _, fid := range chunk {
			if fid == job.authorID {
				continue
			}
			hk := homeTimelineKey(fid)
			pipe.ZAdd(ctx, hk, z)
			cmd := pipe.ZRemRangeByRank(ctx, hk, 0, -(HomeTimelineLimit + 1))
			tracked = append(tracked, trimTrack{fid: fid, cmd: cmd})
			pipe.Publish(ctx, userSSEChannel(fid), payload)
		}
		_, _ = pipe.Exec(ctx)

		var capped []int64
		for _, tr := range tracked {
			if tr.cmd.Val() > 0 {
				capped = append(capped, tr.fid)
			}
		}
		if len(capped) > 0 {
			cpipe := f.rdb.Pipeline()
			for _, fid := range capped {
				cpipe.Set(ctx, homeTimelineCappedKey(fid), "1", timelineWarmTTL)
			}
			_, _ = cpipe.Exec(ctx)
		}
	}
}

func (f *Fanout) processPostDeleted(ctx context.Context, job fanoutJob) {
	if f.rdb == nil || f.graph == nil {
		return
	}

	followerCount, err := f.getFollowerCount(ctx, job.authorID)
	if err != nil || followerCount >= f.celebrityThreshold {
		return
	}

	followerIDs, err := f.graph.GetFollowerIDs(ctx, job.authorID)
	if err != nil || len(followerIDs) == 0 {
		return
	}

	member := strconv.FormatInt(job.postID, 10)
	payload, _ := json.Marshal(model.TimelineEvent{
		Type:     model.EventPostDeleted,
		PostID:   model.Int64Ptr(job.postID),
		AuthorID: model.Int64Ptr(job.authorID),
	})

	for start := 0; start < len(followerIDs); start += FanoutChunkSize {
		end := start + FanoutChunkSize
		if end > len(followerIDs) {
			end = len(followerIDs)
		}
		chunk := followerIDs[start:end]

		pipe := f.rdb.Pipeline()
		for _, fid := range chunk {
			if fid == job.authorID {
				continue
			}
			pipe.ZRem(ctx, homeTimelineKey(fid), member)
			pipe.Publish(ctx, userSSEChannel(fid), payload)
		}
		_, _ = pipe.Exec(ctx)
	}
}

func (f *Fanout) getFollowerCount(ctx context.Context, userID int64) (int, error) {
	if f.db == nil {
		return 0, nil
	}
	var count int
	err := f.db.QueryRow(ctx, `SELECT follower_count FROM users WHERE id = $1`, userID).Scan(&count)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return count, nil
}

func (f *Fanout) recentAuthorPostIDs(ctx context.Context, authorID int64, limit int64) ([]int64, error) {
	if f.rdb != nil {
		warm, err := f.rdb.Exists(ctx, userTimelineWarmKey(authorID)).Result()
		if err == nil && warm > 0 {
			ids, err := readZSetBelowCursor(ctx, f.rdb, userTimelineKey(authorID), 0, int(limit))
			if err == nil {
				return ids, nil
			}
		}
	}

	if f.db == nil {
		return nil, nil
	}

	rows, err := f.db.Query(ctx, `
		SELECT id
		FROM posts
		WHERE author_id = $1
		  AND in_reply_to_post_id IS NULL
		  AND deleted_at IS NULL
		ORDER BY id DESC
		LIMIT $2
	`, authorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ids := make([]int64, 0, min(int(limit), 64))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func homeTimelineKey(userID int64) string {
	return "timeline:home:" + strconv.FormatInt(userID, 10)
}

func homeTimelineWarmKey(userID int64) string {
	return "timeline:home:warm:" + strconv.FormatInt(userID, 10)
}

func homeTimelineCappedKey(userID int64) string {
	return "timeline:home:capped:" + strconv.FormatInt(userID, 10)
}

func userTimelineKey(userID int64) string {
	return "timeline:user:" + strconv.FormatInt(userID, 10)
}

func userTimelineWarmKey(userID int64) string {
	return "timeline:user:warm:" + strconv.FormatInt(userID, 10)
}

func userTimelineCappedKey(userID int64) string {
	return "timeline:user:capped:" + strconv.FormatInt(userID, 10)
}

func userSSEChannel(userID int64) string {
	return "sse:user:" + strconv.FormatInt(userID, 10)
}

// readZSetBelowCursor reads up to count Snowflake IDs strictly less than cursor
// (or the newest count IDs when cursor == 0) from a Redis ZSET, returning them
// strictly ordered descending by exact int64 value.
//
// Because 64-bit Snowflake IDs (~2^61) exceed IEEE-754 float64's 53-bit mantissa,
// multiple IDs created within the same millisecond can share an identical float64
// score. We therefore query inclusively at float64(cursor) and filter exact int64
// values in Go, guaranteeing zero skipped items and zero duplicates.
func readZSetBelowCursor(ctx context.Context, rdb *redis.Client, key string, cursor int64, count int) ([]int64, error) {
	if count <= 0 {
		return nil, nil
	}

	maxScore := "+inf"
	if cursor > 0 {
		// Round up by 1 ULP? No: float64 conversion is monotonic so every id < cursor
		// has float64(id) <= float64(cursor). Using Nextafter guards against any decimal
		// formatting rounding truncation in Redis string parsing.
		maxScore = strconv.FormatFloat(math.Nextafter(float64(cursor), math.Inf(1)), 'g', 17, 64)
	}

	out := make([]int64, 0, count)
	batchSize := count + 32
	if batchSize < 64 {
		batchSize = 64
	}
	var offset int64

	for len(out) < count {
		members, err := rdb.ZRevRangeByScore(ctx, key, &redis.ZRangeBy{
			Min:    "-inf",
			Max:    maxScore,
			Offset: offset,
			Count:  int64(batchSize),
		}).Result()
		if err != nil {
			return nil, err
		}
		if len(members) == 0 {
			break
		}

		for _, m := range members {
			id, err := strconv.ParseInt(m, 10, 64)
			if err != nil || id <= 0 {
				continue
			}
			if cursor > 0 && id >= cursor {
				continue
			}
			out = append(out, id)
			if len(out) >= count {
				break
			}
		}

		if len(members) < batchSize {
			break
		}
		offset += int64(len(members))
	}

	// Ensure strict exact int64 descending order even within a shared float64 bucket.
	out = sortInt64DescUnique(out)
	return out, nil
}
