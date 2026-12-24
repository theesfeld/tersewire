package engagement

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	// ViewsDirtyKey is the Redis hash accumulating buffered view count deltas before PG flush.
	ViewsDirtyKey = "views:dirty"

	// MaxViewsBatch caps post IDs accepted per RecordViews request.
	MaxViewsBatch = 50

	// ViewDedupTTLSeconds deduplicates repeated views per (post_id, viewerKey) for 24 hours.
	ViewDedupTTLSeconds = 86400

	// DefaultFlushInterval is the default background write-behind flush cadence.
	DefaultFlushInterval = 2 * time.Second
)

// recordViewScript atomically deduplicates each post_id for viewerKey and increments
// views:dirty in a single Redis round-trip.
var recordViewScript = redis.NewScript(`
local dirtyKey = KEYS[1]
local viewer = ARGV[1]
local ttl = tonumber(ARGV[2])
local accepted = 0
for i = 3, #ARGV do
	local pid = ARGV[i]
	local dedupKey = "view:dedup:" .. pid .. ":" .. viewer
	if redis.call("SET", dedupKey, "1", "NX", "EX", ttl) then
		redis.call("HINCRBY", dirtyKey, pid, 1)
		accepted = accepted + 1
	end
end
return accepted
`)

// renameDirtyViewsScript atomically swaps views:dirty to a unique flushing key
// if and only if views:dirty exists, attaching a safety TTL to prevent immortal key leaks.
var renameDirtyViewsScript = redis.NewScript(`
if redis.call("EXISTS", KEYS[1]) == 0 then
	return 0
end
redis.call("RENAME", KEYS[1], KEYS[2])
redis.call("EXPIRE", KEYS[2], 3600)
return 1
`)

// restoreFlushingViewsScript atomically merges all hash deltas from a transient
// flushing key (KEYS[1]) back into views:dirty (KEYS[2]) and deletes KEYS[1].
var restoreFlushingViewsScript = redis.NewScript(`
local entries = redis.call("HGETALL", KEYS[1])
for i = 1, #entries, 2 do
	local delta = tonumber(entries[i + 1])
	if delta and delta > 0 then
		redis.call("HINCRBY", KEYS[2], entries[i], delta)
	end
end
redis.call("DEL", KEYS[1])
return 1
`)

// ViewerKeyForUser returns the canonical deduplication key for an authenticated viewer.
func ViewerKeyForUser(userID int64) string {
	return "u:" + strconv.FormatInt(userID, 10)
}

// ViewerKeyForAnon returns a privacy-preserving hashed deduplication key for an anonymous viewer.
func ViewerKeyForAnon(ip, userAgent string) string {
	sum := sha256.Sum256([]byte(ip + "|" + userAgent))
	return "a:" + hex.EncodeToString(sum[:12])
}

// RecordViews deduplicates and buffers plain view increments in Redis in a single
// atomic Lua script round-trip. Up to 50 unique positive post IDs are processed per call.
// Returns the number of newly accepted (non-duplicate) views.
func (s *Service) RecordViews(ctx context.Context, postIDs []int64, viewerKey string) (int, error) {
	if viewerKey == "" {
		return 0, model.ErrValidation("viewer key is required")
	}
	if len(postIDs) == 0 {
		return 0, nil
	}
	if s.rdb == nil {
		return 0, fmt.Errorf("redis client is required for view buffering")
	}

	// Cap at MaxViewsBatch and deduplicate within the request slice.
	limit := len(postIDs)
	if limit > MaxViewsBatch {
		limit = MaxViewsBatch
	}
	seen := make(map[int64]struct{}, limit)
	args := make([]any, 0, 2+limit)
	args = append(args, viewerKey, ViewDedupTTLSeconds)

	for _, pid := range postIDs[:limit] {
		if pid <= 0 {
			continue
		}
		if _, dup := seen[pid]; dup {
			continue
		}
		seen[pid] = struct{}{}
		args = append(args, strconv.FormatInt(pid, 10))
	}
	if len(args) <= 2 {
		return 0, nil
	}

	accepted, err := recordViewScript.Run(ctx, s.rdb, []string{ViewsDirtyKey}, args...).Int()
	if err != nil {
		return 0, fmt.Errorf("record views script: %w", err)
	}
	return accepted, nil
}

// FlushViews atomically rotates views:dirty to a transient flushing hash, applies ONE bulk
// PostgreSQL UPDATE via unnest in strict post_id ASC lock order, deletes the flushed Redis
// hash, and invalidates affected post:{id} cache entries. Returns total view increments flushed.
func (s *Service) FlushViews(ctx context.Context) (int64, error) {
	if s.rdb == nil {
		return 0, nil
	}

	seq := s.flushSeq.Add(1)
	flushingKey := fmt.Sprintf("views:flushing:%d:%d", time.Now().UnixNano(), seq)

	renamed, err := renameDirtyViewsScript.Run(ctx, s.rdb, []string{ViewsDirtyKey, flushingKey}).Int()
	if err != nil {
		return 0, fmt.Errorf("rotate views:dirty: %w", err)
	}
	if renamed == 0 {
		return 0, nil
	}

	entries, err := s.rdb.HGetAll(ctx, flushingKey).Result()
	if err != nil {
		// Best-effort merge-back into views:dirty on a non-canceled context; the
		// 3600s safety TTL on flushingKey prevents any immortal Redis key leak.
		restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_ = restoreFlushingViewsScript.Run(restoreCtx, s.rdb, []string{flushingKey, ViewsDirtyKey}).Err()
		cancel()
		return 0, fmt.Errorf("read flushing views hash: %w", err)
	}
	if len(entries) == 0 {
		_ = s.rdb.Del(ctx, flushingKey).Err()
		return 0, nil
	}

	type viewDelta struct {
		postID int64
		delta  int64
	}
	pairs := make([]viewDelta, 0, len(entries))
	var totalDelta int64

	for rawID, rawDelta := range entries {
		pid, err1 := strconv.ParseInt(rawID, 10, 64)
		delta, err2 := strconv.ParseInt(rawDelta, 10, 64)
		if err1 != nil || err2 != nil || pid <= 0 || delta <= 0 {
			continue
		}
		pairs = append(pairs, viewDelta{postID: pid, delta: delta})
		totalDelta += delta
	}

	if len(pairs) == 0 {
		_ = s.rdb.Del(ctx, flushingKey).Err()
		return 0, nil
	}

	// Sort pairs strictly by post_id ASC so row locks follow the global posts id ASC order.
	slices.SortFunc(pairs, func(a, b viewDelta) int {
		return cmp.Compare(a.postID, b.postID)
	})
	ids := make([]int64, len(pairs))
	deltas := make([]int64, len(pairs))
	for i, p := range pairs {
		ids[i] = p.postID
		deltas[i] = p.delta
	}

	_, err = s.db.Exec(ctx, `
		WITH input AS (
			SELECT id, delta
			FROM unnest($1::bigint[], $2::bigint[]) AS v(id, delta)
		),
		locked AS (
			SELECT p.id
			FROM posts p
			JOIN input i ON i.id = p.id
			ORDER BY p.id ASC
			FOR NO KEY UPDATE OF p
		)
		UPDATE posts p
		SET view_count = p.view_count + i.delta
		FROM locked l
		JOIN input i ON i.id = l.id
		WHERE p.id = l.id
	`, ids, deltas)
	if err != nil {
		// Restore unflushed deltas back into views:dirty so transient DB errors lose zero views.
		restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		pipe := s.rdb.Pipeline()
		for i := range ids {
			pipe.HIncrBy(restoreCtx, ViewsDirtyKey, strconv.FormatInt(ids[i], 10), deltas[i])
		}
		pipe.Del(restoreCtx, flushingKey)
		_, _ = pipe.Exec(restoreCtx)
		cancel()
		return 0, fmt.Errorf("bulk update post view_count: %w", err)
	}

	// Delete the flushing key and invalidate updated post:{id} cache entries in Redis.
	_ = s.rdb.Del(ctx, flushingKey).Err()
	s.invalidatePostCaches(ctx, ids...)

	return totalDelta, nil
}

// StartFlusher launches the background write-behind view flusher goroutine at the given
// interval (defaulting to 2s) and returns a channel that closes after the final graceful
// flush completes when ctx is canceled.
func (s *Service) StartFlusher(ctx context.Context, interval time.Duration) <-chan struct{} {
	if interval <= 0 {
		interval = DefaultFlushInterval
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, _ = s.FlushViews(flushCtx)
				cancel()
				return
			case <-ticker.C:
				tickCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, _ = s.FlushViews(tickCtx)
				cancel()
			}
		}
	}()
	return done
}
