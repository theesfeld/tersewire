package engagement

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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
// if and only if views:dirty exists.
var renameDirtyViewsScript = redis.NewScript(`
if redis.call("EXISTS", KEYS[1]) == 0 then
	return 0
end
redis.call("RENAME", KEYS[1], KEYS[2])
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
// PostgreSQL UPDATE via unnest, deletes the flushed Redis hash, and invalidates affected
// post:{id} cache entries. Returns total view increments flushed to PostgreSQL.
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
		return 0, fmt.Errorf("read flushing views hash: %w", err)
	}
	if len(entries) == 0 {
		_ = s.rdb.Del(ctx, flushingKey).Err()
		return 0, nil
	}

	ids := make([]int64, 0, len(entries))
	deltas := make([]int64, 0, len(entries))
	var totalDelta int64

	for rawID, rawDelta := range entries {
		pid, err1 := strconv.ParseInt(rawID, 10, 64)
		delta, err2 := strconv.ParseInt(rawDelta, 10, 64)
		if err1 != nil || err2 != nil || pid <= 0 || delta <= 0 {
			continue
		}
		ids = append(ids, pid)
		deltas = append(deltas, delta)
		totalDelta += delta
	}

	if len(ids) == 0 {
		_ = s.rdb.Del(ctx, flushingKey).Err()
		return 0, nil
	}

	_, err = s.db.Exec(ctx, `
		UPDATE posts
		SET view_count = view_count + v.delta
		FROM unnest($1::bigint[], $2::bigint[]) AS v(id, delta)
		WHERE posts.id = v.id
	`, ids, deltas)
	if err != nil {
		// Restore unflushed deltas back into views:dirty so transient DB errors lose zero views.
		pipe := s.rdb.Pipeline()
		for i := range ids {
			pipe.HIncrBy(context.Background(), ViewsDirtyKey, strconv.FormatInt(ids[i], 10), deltas[i])
		}
		pipe.Del(context.Background(), flushingKey)
		_, _ = pipe.Exec(context.Background())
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
