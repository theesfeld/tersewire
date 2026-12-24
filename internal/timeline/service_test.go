package timeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
)

type mockGraphStore struct {
	mu        sync.RWMutex
	following map[int64][]int64
	followers map[int64][]int64
	excluded  map[int64]map[int64]struct{}
	blocked   map[[2]int64]bool
}

func newMockGraphStore() *mockGraphStore {
	return &mockGraphStore{
		following: make(map[int64][]int64),
		followers: make(map[int64][]int64),
		excluded:  make(map[int64]map[int64]struct{}),
		blocked:   make(map[[2]int64]bool),
	}
}

func (m *mockGraphStore) addFollow(src, dst int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.following[src] = appendUnique(m.following[src], dst)
	m.followers[dst] = appendUnique(m.followers[dst], src)
}

func (m *mockGraphStore) removeFollow(src, dst int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.following[src] = removeVal(m.following[src], dst)
	m.followers[dst] = removeVal(m.followers[dst], src)
}

func (m *mockGraphStore) addExcluded(viewer, author int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.excluded[viewer] == nil {
		m.excluded[viewer] = make(map[int64]struct{})
	}
	m.excluded[viewer][author] = struct{}{}
}

func (m *mockGraphStore) addBlock(a, b int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.blocked[[2]int64{a, b}] = true
	m.blocked[[2]int64{b, a}] = true
}

func (m *mockGraphStore) GetFollowingIDs(_ context.Context, userID int64) ([]int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	src := m.following[userID]
	out := make([]int64, len(src))
	copy(out, src)
	return out, nil
}

func (m *mockGraphStore) GetFollowerIDs(_ context.Context, userID int64) ([]int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	src := m.followers[userID]
	out := make([]int64, len(src))
	copy(out, src)
	return out, nil
}

func (m *mockGraphStore) GetExcludedAuthorIDs(_ context.Context, viewerID int64) (map[int64]struct{}, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[int64]struct{}, len(m.excluded[viewerID]))
	for k := range m.excluded[viewerID] {
		out[k] = struct{}{}
	}
	return out, nil
}

func (m *mockGraphStore) IsBlockedEitherWay(_ context.Context, userA, userB int64) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.blocked[[2]int64{userA, userB}], nil
}

func appendUnique(s []int64, v int64) []int64 {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

func removeVal(s []int64, v int64) []int64 {
	out := s[:0]
	for _, x := range s {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

// pgTestHydrator hydrates live (non-deleted) posts from PostgreSQL in exact requested ID order,
// filtering out authors excluded by viewerID.
type pgTestHydrator struct {
	db    *pgxpool.Pool
	graph GraphStore
}

func (h *pgTestHydrator) HydrateOrdered(ctx context.Context, postIDs []int64, viewerID *int64) ([]model.Post, error) {
	if len(postIDs) == 0 {
		return []model.Post{}, nil
	}
	var excluded map[int64]struct{}
	if viewerID != nil && h.graph != nil {
		var err error
		excluded, err = h.graph.GetExcludedAuthorIDs(ctx, *viewerID)
		if err != nil {
			return nil, err
		}
	}

	rows, err := h.db.Query(ctx, `
		SELECT id, author_id, body, in_reply_to_post_id, conversation_id, repost_of_id, created_at
		FROM posts
		WHERE id = ANY($1::bigint[])
		  AND deleted_at IS NULL
	`, postIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byID := make(map[int64]model.Post, len(postIDs))
	for rows.Next() {
		var p model.Post
		if err := rows.Scan(&p.ID, &p.AuthorID, &p.Body, &p.InReplyToPostID, &p.ConversationID, &p.RepostOfID, &p.CreatedAt); err != nil {
			return nil, err
		}
		if _, skip := excluded[p.AuthorID]; skip {
			continue
		}
		p.Media = []model.Media{}
		byID[p.ID] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]model.Post, 0, len(byID))
	for _, id := range postIDs {
		if p, ok := byID[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

type testEnv struct {
	pool    *pgxpool.Pool
	rdb     *redis.Client
	sf      *snowflake.Generator
	userIDs []int64
	postIDs []int64
	keys    []string
}

func setupTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	}
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379/0"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := storage.NewPostgresPool(ctx, dbURL)
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	rdb, err := storage.NewRedisClient(ctx, redisURL)
	if err != nil {
		pool.Close()
		t.Fatalf("NewRedisClient: %v", err)
	}
	if err := storage.RunMigrations(ctx, pool); err != nil {
		_ = rdb.Close()
		pool.Close()
		t.Fatalf("RunMigrations: %v", err)
	}

	// Dedicated datacenter/worker pair (3, 11) so IDs never collide with sibling tests.
	sf, err := snowflake.New(3, 11)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}

	env := &testEnv{pool: pool, rdb: rdb, sf: sf}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		if len(env.postIDs) > 0 {
			members := make([]any, len(env.postIDs))
			for i, id := range env.postIDs {
				members[i] = strconv.FormatInt(id, 10)
			}
			_ = rdb.ZRem(cleanCtx, globalTimelineKey, members...).Err()
		}
		for _, uid := range env.userIDs {
			env.keys = append(env.keys,
				homeTimelineKey(uid),
				homeTimelineWarmKey(uid),
				userTimelineKey(uid),
				userTimelineWarmKey(uid),
			)
		}
		if len(env.keys) > 0 {
			_ = rdb.Del(cleanCtx, env.keys...).Err()
		}
		if len(env.userIDs) > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1::bigint[])`, env.userIDs)
		}
		_ = rdb.Close()
		pool.Close()
	})
	return env
}

func (e *testEnv) createUser(t *testing.T, prefix string, followerCount int) int64 {
	t.Helper()
	id := e.sf.MustNextID()
	handle := fmt.Sprintf("tl_%s_%d", prefix, id%1_000_000_000)
	_, err := e.pool.Exec(context.Background(), `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, follower_count)
		VALUES ($1, $2, $3, $4, 'test-hash', $5, $6)
	`, id, handle, handle, handle+"@tersewire.local", "User "+prefix, followerCount)
	if err != nil {
		t.Fatalf("createUser %s: %v", prefix, err)
	}
	e.userIDs = append(e.userIDs, id)
	return id
}

func (e *testEnv) createPost(t *testing.T, authorID int64, body string, replyTo *int64) int64 {
	t.Helper()
	id := e.sf.MustNextID()
	return e.createPostWithID(t, id, authorID, body, replyTo, nil)
}

func (e *testEnv) createPostWithID(t *testing.T, id, authorID int64, body string, replyTo, repostOf *int64) int64 {
	t.Helper()
	convID := id
	if replyTo != nil {
		convID = *replyTo
	}
	_, err := e.pool.Exec(context.Background(), `
		INSERT INTO posts (id, author_id, body, in_reply_to_post_id, conversation_id, repost_of_id)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, id, authorID, body, replyTo, convID, repostOf)
	if err != nil {
		t.Fatalf("createPost %d: %v", id, err)
	}
	e.postIDs = append(e.postIDs, id)
	return id
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", msg)
}

func TestKWayMergeDesc(t *testing.T) {
	got := kWayMergeDesc([][]int64{
		{100, 80, 60, 40},
		{95, 80, 70, 50},
		{110, 60, 20},
	}, 7)
	want := []int64{110, 100, 95, 80, 70, 60, 50}
	if len(got) != len(want) {
		t.Fatalf("kWayMergeDesc len=%d, want %d (got=%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("kWayMergeDesc[%d]=%d, want %d (got=%v)", i, got[i], want[i], got)
		}
	}
}

func TestFanoutOnWriteNormalUserAndSSE(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	alice := env.createUser(t, "alice", 0)
	bob := env.createUser(t, "bob", 1) // < threshold (2) -> fan-out-on-write

	graph := newMockGraphStore()
	graph.addFollow(alice, bob)
	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 2})
	defer svc.Close()

	// Subscribe to SSE channels before posting.
	sub := env.rdb.Subscribe(ctx, globalSSEChannel, userSSEChannel(alice))
	defer func() { _ = sub.Close() }()
	if _, err := sub.Receive(ctx); err != nil {
		t.Fatalf("subscribe receive: %v", err)
	}

	p1 := env.createPost(t, bob, "first post", nil)
	svc.EnqueuePostCreated(p1, bob, false)
	time.Sleep(2 * time.Millisecond)
	p2 := env.createPost(t, bob, "second post", nil)
	svc.EnqueuePostCreated(p2, bob, false)
	time.Sleep(2 * time.Millisecond)
	reply := env.createPost(t, bob, "reply to first", &p1)
	svc.EnqueuePostCreated(reply, bob, true)

	// Wait for async worker fan-out to populate alice's home ZSET.
	waitUntil(t, 3*time.Second, func() bool {
		n, err := env.rdb.ZCard(ctx, homeTimelineKey(alice)).Result()
		return err == nil && n >= 2
	}, "fan-out-on-write into alice home timeline")

	// Verify reply was NOT fanned out to home or global ZSETs.
	if _, err := env.rdb.ZScore(ctx, homeTimelineKey(alice), strconv.FormatInt(reply, 10)).Result(); !errors.Is(err, redis.Nil) {
		t.Fatalf("expected reply %d not in alice home ZSET, got err=%v", reply, err)
	}
	if _, err := env.rdb.ZScore(ctx, globalTimelineKey, strconv.FormatInt(reply, 10)).Result(); !errors.Is(err, redis.Nil) {
		t.Fatalf("expected reply %d not in global ZSET, got err=%v", reply, err)
	}

	// Verify SSE events arrived on both sse:global and sse:user:{alice}.
	var sawGlobal, sawAlice bool
	msgCh := sub.Channel()
	deadline := time.After(2 * time.Second)
	for !(sawGlobal && sawAlice) {
		select {
		case m := <-msgCh:
			var ev model.TimelineEvent
			if err := json.Unmarshal([]byte(m.Payload), &ev); err != nil {
				t.Fatalf("unmarshal SSE payload: %v", err)
			}
			if ev.Type == model.EventNewPost && ev.PostID != nil && (*ev.PostID == p1 || *ev.PostID == p2) {
				if m.Channel == globalSSEChannel {
					sawGlobal = true
				}
				if m.Channel == userSSEChannel(alice) {
					sawAlice = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for SSE events (sawGlobal=%v, sawAlice=%v)", sawGlobal, sawAlice)
		}
	}

	// Verify alice's Following timeline returns [p2, p1] in strict id DESC order.
	page, err := svc.GetFollowingTimeline(ctx, alice, 0, 20)
	if err != nil {
		t.Fatalf("GetFollowingTimeline(alice): %v", err)
	}
	if len(page.Items) != 2 || page.Items[0].ID != p2 || page.Items[1].ID != p1 {
		t.Fatalf("alice following items=%v, want [%d, %d]", extractIDs(page.Items), p2, p1)
	}

	// Verify bob's own Following timeline includes bob's own non-reply posts.
	bobPage, err := svc.GetFollowingTimeline(ctx, bob, 0, 20)
	if err != nil {
		t.Fatalf("GetFollowingTimeline(bob): %v", err)
	}
	if len(bobPage.Items) != 2 || bobPage.Items[0].ID != p2 || bobPage.Items[1].ID != p1 {
		t.Fatalf("bob following items=%v, want [%d, %d]", extractIDs(bobPage.Items), p2, p1)
	}
}

func TestCelebrityPullMergeAndStrictOrdering(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	// Threshold = 2: celeb has follower_count=2 (pull-merge), norm has follower_count=1 (push).
	alice := env.createUser(t, "alice", 0)
	charlie := env.createUser(t, "charlie", 0)
	norm := env.createUser(t, "norm", 1)
	celeb := env.createUser(t, "celeb", 2)

	graph := newMockGraphStore()
	graph.addFollow(alice, norm)
	graph.addFollow(alice, celeb)
	graph.addFollow(charlie, celeb)

	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 2})

	// Interleave posts strictly increasing in Snowflake ID.
	norm1 := env.createPost(t, norm, "norm1", nil)
	svc.EnqueuePostCreated(norm1, norm, false)
	time.Sleep(2 * time.Millisecond)

	celeb1 := env.createPost(t, celeb, "celeb1", nil)
	svc.EnqueuePostCreated(celeb1, celeb, false)
	time.Sleep(2 * time.Millisecond)

	norm2 := env.createPost(t, norm, "norm2", nil)
	svc.EnqueuePostCreated(norm2, norm, false)
	time.Sleep(2 * time.Millisecond)

	celeb2 := env.createPost(t, celeb, "celeb2", nil)
	svc.EnqueuePostCreated(celeb2, celeb, false)
	time.Sleep(2 * time.Millisecond)

	alice1 := env.createPost(t, alice, "alice1", nil)
	svc.EnqueuePostCreated(alice1, alice, false)
	time.Sleep(2 * time.Millisecond)

	celeb3 := env.createPost(t, celeb, "celeb3", nil)
	svc.EnqueuePostCreated(celeb3, celeb, false)

	// Drain all worker jobs cleanly before inspecting Redis ZSETs.
	svc.Close()

	// Celebrity posts MUST NOT be pushed into timeline:home:{alice}.
	for _, cid := range []int64{celeb1, celeb2, celeb3} {
		if _, err := env.rdb.ZScore(ctx, homeTimelineKey(alice), strconv.FormatInt(cid, 10)).Result(); !errors.Is(err, redis.Nil) {
			t.Fatalf("celebrity post %d must NOT be pushed to alice home ZSET (err=%v)", cid, err)
		}
		if _, err := env.rdb.ZScore(ctx, userTimelineKey(celeb), strconv.FormatInt(cid, 10)).Result(); err != nil {
			t.Fatalf("celebrity post %d must exist in celeb user ZSET: %v", cid, err)
		}
	}
	// Normal user posts + self post MUST be in timeline:home:{alice}.
	for _, nid := range []int64{norm1, norm2, alice1} {
		if _, err := env.rdb.ZScore(ctx, homeTimelineKey(alice), strconv.FormatInt(nid, 10)).Result(); err != nil {
			t.Fatalf("expected post %d in alice home ZSET: %v", nid, err)
		}
	}

	// Read alice's Following timeline: k-way pull-merge MUST interleave strictly id DESC.
	wantOrder := []int64{celeb3, alice1, celeb2, norm2, celeb1, norm1}
	page, err := svc.GetFollowingTimeline(ctx, alice, 0, 20)
	if err != nil {
		t.Fatalf("GetFollowingTimeline: %v", err)
	}
	got := extractIDs(page.Items)
	if len(got) != len(wantOrder) {
		t.Fatalf("got %d items %v, want %v", len(got), got, wantOrder)
	}
	for i := range wantOrder {
		if got[i] != wantOrder[i] {
			t.Fatalf("item[%d]=%d, want %d (got=%v)", i, got[i], wantOrder[i], got)
		}
	}
}

func TestCursorPaginationNoDuplicatesOrGapsSameMillisecond(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	alice := env.createUser(t, "alice", 0)
	norm := env.createUser(t, "norm", 1)
	celeb := env.createUser(t, "celeb", 3)

	graph := newMockGraphStore()
	graph.addFollow(alice, norm)
	graph.addFollow(alice, celeb)

	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 2})

	// Construct 15 posts with consecutive Snowflake IDs in the EXACT same millisecond
	// (differing only by sequence 0..14 -> identical IEEE-754 float64 score!).
	baseID := (env.sf.MustNextID() >> snowflake.TimestampLeftShift) << snowflake.TimestampLeftShift
	baseID += (3 << snowflake.DatacenterIDShift) | (12 << snowflake.WorkerIDShift)

	expectedDesc := make([]int64, 0, 15)
	for seq := int64(0); seq < 15; seq++ {
		pid := baseID + seq
		author := norm
		if seq%2 == 1 {
			author = celeb
		}
		env.createPostWithID(t, pid, author, fmt.Sprintf("same-ms-%d", seq), nil, nil)
		svc.EnqueuePostCreated(pid, author, false)
		expectedDesc = append(expectedDesc, pid)
	}
	svc.Close()
	// Reverse expectedDesc so it is strictly descending.
	for i, j := 0, len(expectedDesc)-1; i < j; i, j = i+1, j-1 {
		expectedDesc[i], expectedDesc[j] = expectedDesc[j], expectedDesc[i]
	}

	var allGot []int64
	var cursor int64
	pages := 0
	for {
		page, err := svc.GetFollowingTimeline(ctx, alice, cursor, 4)
		if err != nil {
			t.Fatalf("page %d error: %v", pages, err)
		}
		pages++
		for _, item := range page.Items {
			allGot = append(allGot, item.ID)
		}
		if !page.HasMore {
			if page.NextCursor != "" {
				t.Fatalf("expected empty next_cursor when has_more=false, got %q", page.NextCursor)
			}
			break
		}
		next, err := strconv.ParseInt(page.NextCursor, 10, 64)
		if err != nil {
			t.Fatalf("invalid next_cursor %q: %v", page.NextCursor, err)
		}
		cursor = next
		if pages > 10 {
			t.Fatalf("pagination loop did not terminate")
		}
	}

	if len(allGot) != len(expectedDesc) {
		t.Fatalf("paginated total=%d (%v), want %d (%v)", len(allGot), allGot, len(expectedDesc), expectedDesc)
	}
	for i := range expectedDesc {
		if allGot[i] != expectedDesc[i] {
			t.Fatalf("paginated[%d]=%d, want %d", i, allGot[i], expectedDesc[i])
		}
	}
}

func TestOnFollowBackfillAndOnUnfollowEviction(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	alice := env.createUser(t, "alice", 0)
	bob := env.createUser(t, "bob", 1)
	carol := env.createUser(t, "carol", 1)

	b1 := env.createPost(t, bob, "bob1", nil)
	time.Sleep(2 * time.Millisecond)
	c1 := env.createPost(t, carol, "carol1", nil)
	time.Sleep(2 * time.Millisecond)
	b2 := env.createPost(t, bob, "bob2", nil)

	graph := newMockGraphStore()
	graph.addFollow(alice, bob)
	graph.addFollow(alice, carol)

	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 5})
	defer svc.Close()

	// Backfill bob's recent posts into alice's home ZSET on follow.
	if err := svc.OnFollow(ctx, alice, bob); err != nil {
		t.Fatalf("OnFollow: %v", err)
	}
	if _, err := env.rdb.ZScore(ctx, homeTimelineKey(alice), strconv.FormatInt(b1, 10)).Result(); err != nil {
		t.Fatalf("expected backfilled post %d in alice home ZSET: %v", b1, err)
	}
	if _, err := env.rdb.ZScore(ctx, homeTimelineKey(alice), strconv.FormatInt(b2, 10)).Result(); err != nil {
		t.Fatalf("expected backfilled post %d in alice home ZSET: %v", b2, err)
	}

	// Read Following timeline -> warms cache and returns [b2, c1, b1].
	page1, err := svc.GetFollowingTimeline(ctx, alice, 0, 20)
	if err != nil {
		t.Fatalf("GetFollowingTimeline before unfollow: %v", err)
	}
	if got := extractIDs(page1.Items); len(got) != 3 || got[0] != b2 || got[1] != c1 || got[2] != b1 {
		t.Fatalf("before unfollow got=%v, want [%d, %d, %d]", got, b2, c1, b1)
	}

	// Unfollow bob -> evicts alice's home cache; next read cleanly rebuilds from PG without bob.
	graph.removeFollow(alice, bob)
	if err := svc.OnUnfollow(ctx, alice, bob); err != nil {
		t.Fatalf("OnUnfollow: %v", err)
	}
	if exists, _ := env.rdb.Exists(ctx, homeTimelineKey(alice)).Result(); exists != 0 {
		t.Fatalf("expected home timeline key deleted on unfollow")
	}

	page2, err := svc.GetFollowingTimeline(ctx, alice, 0, 20)
	if err != nil {
		t.Fatalf("GetFollowingTimeline after unfollow: %v", err)
	}
	if got := extractIDs(page2.Items); len(got) != 1 || got[0] != c1 {
		t.Fatalf("after unfollow got=%v, want [%d]", got, c1)
	}
}

func TestPostDeletionAndPostgresFallback(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	alice := env.createUser(t, "alice", 0)
	bob := env.createUser(t, "bob", 1)

	graph := newMockGraphStore()
	graph.addFollow(alice, bob)
	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 5})

	p1 := env.createPost(t, bob, "keep me", nil)
	svc.EnqueuePostCreated(p1, bob, false)
	time.Sleep(2 * time.Millisecond)
	p2 := env.createPost(t, bob, "delete me", nil)
	svc.EnqueuePostCreated(p2, bob, false)

	waitUntil(t, 3*time.Second, func() bool {
		n, err := env.rdb.ZCard(ctx, homeTimelineKey(alice)).Result()
		return err == nil && n >= 2
	}, "fan-out before deletion")

	// Soft-delete p2 in PG and evict via fan-out.
	if _, err := env.pool.Exec(ctx, `UPDATE posts SET deleted_at = NOW() WHERE id = $1`, p2); err != nil {
		t.Fatalf("soft-delete p2: %v", err)
	}
	svc.EnqueuePostDeleted(p2, bob)
	svc.Close()

	if _, err := env.rdb.ZScore(ctx, homeTimelineKey(alice), strconv.FormatInt(p2, 10)).Result(); !errors.Is(err, redis.Nil) {
		t.Fatalf("expected deleted post %d removed from alice home ZSET, err=%v", p2, err)
	}
	if _, err := env.rdb.ZScore(ctx, globalTimelineKey, strconv.FormatInt(p2, 10)).Result(); !errors.Is(err, redis.Nil) {
		t.Fatalf("expected deleted post %d removed from global ZSET, err=%v", p2, err)
	}

	// Cold Redis cache fallback: wipe alice's Redis keys and verify PG rebuild + warm.
	_ = env.rdb.Del(ctx, homeTimelineKey(alice), homeTimelineWarmKey(alice)).Err()
	page, err := svc.GetFollowingTimeline(ctx, alice, 0, 20)
	if err != nil {
		t.Fatalf("GetFollowingTimeline cold fallback: %v", err)
	}
	if got := extractIDs(page.Items); len(got) != 1 || got[0] != p1 {
		t.Fatalf("cold fallback got=%v, want [%d]", got, p1)
	}

	// Nil-Redis pure PostgreSQL fallback for both Following and Latest timelines.
	pgOnlySvc := New(env.pool, nil, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 5})
	defer pgOnlySvc.Close()

	pgPage, err := pgOnlySvc.GetFollowingTimeline(ctx, alice, 0, 20)
	if err != nil {
		t.Fatalf("pgOnly GetFollowingTimeline: %v", err)
	}
	if got := extractIDs(pgPage.Items); len(got) != 1 || got[0] != p1 {
		t.Fatalf("pgOnly following got=%v, want [%d]", got, p1)
	}

	latestPage, err := pgOnlySvc.GetLatestTimeline(ctx, nil, 0, 50)
	if err != nil {
		t.Fatalf("pgOnly GetLatestTimeline: %v", err)
	}
	assertStrictlyDesc(t, latestPage.Items)
	foundP1 := false
	for _, p := range latestPage.Items {
		if p.ID == p1 {
			foundP1 = true
		}
		if p.ID == p2 {
			t.Fatalf("deleted post %d must not appear in latest timeline", p2)
		}
	}
	if !foundP1 {
		t.Fatalf("expected live post %d in latest timeline", p1)
	}
}

func TestUserTimelineTabsAndBidirectionalBlock(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	target := env.createUser(t, "target", 0)
	viewer := env.createUser(t, "viewer", 0)
	other := env.createUser(t, "other", 0)

	p1 := env.createPost(t, target, "regular post 1", nil)
	time.Sleep(2 * time.Millisecond)
	pMedia := env.createPost(t, target, "post with 2 images", nil)
	time.Sleep(2 * time.Millisecond)
	otherPost := env.createPost(t, other, "other user post", nil)
	time.Sleep(2 * time.Millisecond)
	repost := env.createPostWithID(t, env.sf.MustNextID(), target, "", nil, &otherPost)
	time.Sleep(2 * time.Millisecond)
	reply := env.createPost(t, target, "a reply", &otherPost)

	// Attach 2 media items to pMedia to verify EXISTS deduplication.
	for pos := 0; pos < 2; pos++ {
		mid := env.sf.MustNextID()
		_, err := env.pool.Exec(ctx, `
			INSERT INTO media (id, owner_id, storage_key, mime_type, width, height, size_bytes)
			VALUES ($1, $2, $3, 'image/png', 100, 100, 1234)
		`, mid, target, fmt.Sprintf("%d.png", mid))
		if err != nil {
			t.Fatalf("insert media: %v", err)
		}
		_, err = env.pool.Exec(ctx, `
			INSERT INTO post_media (post_id, media_id, position) VALUES ($1, $2, $3)
		`, pMedia, mid, pos)
		if err != nil {
			t.Fatalf("insert post_media: %v", err)
		}
	}

	// Target likes 3 posts in a non-Snowflake-ID order to verify likes.created_at DESC ordering.
	t0 := time.Now().UTC().Add(-3 * time.Minute)
	t1 := time.Now().UTC().Add(-2 * time.Minute)
	t2 := time.Now().UTC().Add(-1 * time.Minute)
	_, err := env.pool.Exec(ctx, `
		INSERT INTO likes (user_id, post_id, created_at) VALUES
			($1, $2, $3),
			($1, $4, $5),
			($1, $6, $7)
	`, target, otherPost, t0, p1, t1, pMedia, t2)
	if err != nil {
		t.Fatalf("insert likes: %v", err)
	}

	graph := newMockGraphStore()
	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 5})
	defer svc.Close()

	// Tab: posts -> [repost, pMedia, p1] (excludes reply)
	postsPage, err := svc.GetUserTimeline(ctx, target, &viewer, "posts", 0, 20)
	if err != nil {
		t.Fatalf("tab posts: %v", err)
	}
	if got := extractIDs(postsPage.Items); len(got) != 3 || got[0] != repost || got[1] != pMedia || got[2] != p1 {
		t.Fatalf("tab posts got=%v, want [%d, %d, %d]", got, repost, pMedia, p1)
	}

	// Tab: replies -> [reply]
	repliesPage, err := svc.GetUserTimeline(ctx, target, &viewer, "replies", 0, 20)
	if err != nil {
		t.Fatalf("tab replies: %v", err)
	}
	if got := extractIDs(repliesPage.Items); len(got) != 1 || got[0] != reply {
		t.Fatalf("tab replies got=%v, want [%d]", got, reply)
	}

	// Tab: media -> [pMedia] (exactly 1 row despite 2 media attachments)
	mediaPage, err := svc.GetUserTimeline(ctx, target, &viewer, "media", 0, 20)
	if err != nil {
		t.Fatalf("tab media: %v", err)
	}
	if got := extractIDs(mediaPage.Items); len(got) != 1 || got[0] != pMedia {
		t.Fatalf("tab media got=%v, want [%d]", got, pMedia)
	}

	// Tab: likes -> ordered by likes.created_at DESC: [pMedia, p1, otherPost] with cursor pagination!
	likesP1, err := svc.GetUserTimeline(ctx, target, &viewer, "likes", 0, 2)
	if err != nil {
		t.Fatalf("tab likes page 1: %v", err)
	}
	if got := extractIDs(likesP1.Items); len(got) != 2 || got[0] != pMedia || got[1] != p1 || !likesP1.HasMore {
		t.Fatalf("tab likes page 1 got=%v hasMore=%v, want [%d, %d] true", got, likesP1.HasMore, pMedia, p1)
	}
	nextCur, _ := strconv.ParseInt(likesP1.NextCursor, 10, 64)
	likesP2, err := svc.GetUserTimeline(ctx, target, &viewer, "likes", nextCur, 2)
	if err != nil {
		t.Fatalf("tab likes page 2: %v", err)
	}
	if got := extractIDs(likesP2.Items); len(got) != 1 || got[0] != otherPost || likesP2.HasMore {
		t.Fatalf("tab likes page 2 got=%v hasMore=%v, want [%d] false", got, likesP2.HasMore, otherPost)
	}

	// Invalid tab -> AppError validation error.
	if _, err := svc.GetUserTimeline(ctx, target, &viewer, "bogus", 0, 20); err == nil {
		t.Fatalf("expected error for invalid tab")
	}

	// Bidirectional block -> returns empty page cleanly.
	graph.addBlock(target, viewer)
	blockedPage, err := svc.GetUserTimeline(ctx, target, &viewer, "posts", 0, 20)
	if err != nil {
		t.Fatalf("blocked GetUserTimeline returned unexpected err: %v", err)
	}
	if len(blockedPage.Items) != 0 || blockedPage.HasMore {
		t.Fatalf("expected empty page on bidirectional block, got %d items", len(blockedPage.Items))
	}
}

func TestLatestTimelineRedisAndExclusions(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	viewer := env.createUser(t, "lat_view", 0)
	author := env.createUser(t, "lat_auth", 0)
	muted := env.createUser(t, "lat_muted", 0)

	graph := newMockGraphStore()
	graph.addExcluded(viewer, muted)
	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 10})
	defer svc.Close()

	p1 := env.createPost(t, author, "latest 1", nil)
	svc.EnqueuePostCreated(p1, author, false)
	time.Sleep(2 * time.Millisecond)
	pMuted := env.createPost(t, muted, "latest muted", nil)
	svc.EnqueuePostCreated(pMuted, muted, false)
	time.Sleep(2 * time.Millisecond)
	p2 := env.createPost(t, author, "latest 2", nil)
	svc.EnqueuePostCreated(p2, author, false)

	page, err := svc.GetLatestTimeline(ctx, &viewer, 0, 50)
	if err != nil {
		t.Fatalf("GetLatestTimeline: %v", err)
	}
	assertStrictlyDesc(t, page.Items)

	var foundP1, foundP2 bool
	for _, p := range page.Items {
		if p.ID == pMuted {
			t.Fatalf("muted post %d must be excluded from viewer's latest timeline", pMuted)
		}
		if p.ID == p1 {
			foundP1 = true
		}
		if p.ID == p2 {
			foundP2 = true
		}
	}
	if !foundP1 || !foundP2 {
		t.Fatalf("expected p1=%d (found=%v) and p2=%d (found=%v) in latest timeline", p1, foundP1, p2, foundP2)
	}
}

func TestChunkedConcurrentFanout(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	author := env.createUser(t, "chunk_auth", 520)
	graph := newMockGraphStore()

	// Register 520 follower IDs (> FanoutChunkSize of 500) to exercise multi-chunk pipelining.
	followerIDs := make([]int64, 520)
	for i := range followerIDs {
		fid := int64(9_000_000_000 + i)
		followerIDs[i] = fid
		graph.addFollow(fid, author)
		env.keys = append(env.keys, homeTimelineKey(fid))
	}

	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 600})

	// Concurrently enqueue 5 posts from multiple goroutines, then drain cleanly with Close().
	postIDs := make([]int64, 5)
	for i := range postIDs {
		postIDs[i] = env.createPost(t, author, fmt.Sprintf("chunk post %d", i), nil)
	}

	var wg sync.WaitGroup
	for _, pid := range postIDs {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			svc.EnqueuePostCreated(id, author, false)
		}(pid)
	}
	wg.Wait()
	svc.Close()

	// Verify both first-chunk follower (idx 0) and second-chunk follower (idx 519) received all 5 posts.
	for _, checkIdx := range []int{0, 499, 500, 519} {
		fid := followerIDs[checkIdx]
		n, err := env.rdb.ZCard(ctx, homeTimelineKey(fid)).Result()
		if err != nil {
			t.Fatalf("ZCard follower[%d]: %v", checkIdx, err)
		}
		if n != 5 {
			t.Fatalf("follower[%d] home ZSET size=%d, want 5", checkIdx, n)
		}
	}
}

func extractIDs(posts []model.Post) []int64 {
	out := make([]int64, len(posts))
	for i, p := range posts {
		out[i] = p.ID
	}
	return out
}

func assertStrictlyDesc(t *testing.T, posts []model.Post) {
	t.Helper()
	for i := 1; i < len(posts); i++ {
		if posts[i-1].ID <= posts[i].ID {
			t.Fatalf("posts not strictly id DESC at index %d: %d <= %d", i, posts[i-1].ID, posts[i].ID)
		}
	}
}

func TestProtectedAuthorExcludedFromGlobalTimelineAndSSE(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	protUser := env.createUser(t, "prot_global", 0)
	pubUser := env.createUser(t, "pub_global", 0)
	otherViewer := env.createUser(t, "view_global", 0)

	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_protected = TRUE WHERE id = $1`, protUser); err != nil {
		t.Fatalf("mark protUser protected: %v", err)
	}

	graph := newMockGraphStore()
	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 10})
	defer svc.Close()

	// Subscribe to global SSE and user SSE before publishing.
	globalSub := env.rdb.Subscribe(ctx, globalSSEChannel)
	defer globalSub.Close()
	if _, err := globalSub.ReceiveTimeout(ctx, 2*time.Second); err != nil {
		t.Fatalf("subscribe global SSE: %v", err)
	}
	userSub := env.rdb.Subscribe(ctx, userSSEChannel(protUser))
	defer userSub.Close()
	if _, err := userSub.ReceiveTimeout(ctx, 2*time.Second); err != nil {
		t.Fatalf("subscribe user SSE: %v", err)
	}

	protPost := env.createPost(t, protUser, "secret protected post", nil)
	svc.EnqueuePostCreated(protPost, protUser, false)

	// Protected post MUST arrive on author's own SSE channel, home ZSET, and user ZSET.
	if _, err := userSub.ReceiveTimeout(ctx, 2*time.Second); err != nil {
		t.Fatalf("expected protected post event on author's own SSE channel: %v", err)
	}
	if _, err := env.rdb.ZScore(ctx, userTimelineKey(protUser), strconv.FormatInt(protPost, 10)).Result(); err != nil {
		t.Fatalf("expected protected post in author's user ZSET: %v", err)
	}
	// Protected post MUST NOT be in timeline:global ZSET.
	if _, err := env.rdb.ZScore(ctx, globalTimelineKey, strconv.FormatInt(protPost, 10)).Result(); !errors.Is(err, redis.Nil) {
		t.Fatalf("protected post %d leaked into timeline:global ZSET (err=%v)", protPost, err)
	}

	// Publish a public post so we can confirm global SSE delivers public post without protected post.
	time.Sleep(2 * time.Millisecond)
	pubPost := env.createPost(t, pubUser, "public visible post", nil)
	svc.EnqueuePostCreated(pubPost, pubUser, false)

	msg, err := globalSub.ReceiveTimeout(ctx, 2*time.Second)
	if err != nil {
		t.Fatalf("expected public post on global SSE: %v", err)
	}
	var ev model.TimelineEvent
	if err := json.Unmarshal([]byte(msg.(*redis.Message).Payload), &ev); err != nil {
		t.Fatalf("unmarshal global SSE event: %v", err)
	}
	if ev.PostID == nil || *ev.PostID != pubPost {
		t.Fatalf("expected first global SSE event to be pubPost=%d, got %+v", pubPost, ev)
	}

	// Deleting protected post must NOT emit on sse:global.
	svc.EnqueuePostDeleted(protPost, protUser)
	if leaked, err := globalSub.ReceiveTimeout(ctx, 150*time.Millisecond); err == nil {
		t.Fatalf("protected post delete leaked to sse:global: %+v", leaked)
	}

	// Create a second live protected post to verify RebuildGlobalTimeline, warmGlobalTimeline,
	// queryLatestIDs, and queryLatestIDsExcluding all filter out protected authors.
	protPost2 := env.createPost(t, protUser, "second protected post", nil)

	if _, err := svc.RebuildGlobalTimeline(ctx); err != nil {
		t.Fatalf("RebuildGlobalTimeline: %v", err)
	}
	if _, err := env.rdb.ZScore(ctx, globalTimelineKey, strconv.FormatInt(protPost2, 10)).Result(); !errors.Is(err, redis.Nil) {
		t.Fatalf("RebuildGlobalTimeline leaked protected post %d into timeline:global", protPost2)
	}
	if _, err := env.rdb.ZScore(ctx, globalTimelineKey, strconv.FormatInt(pubPost, 10)).Result(); err != nil {
		t.Fatalf("RebuildGlobalTimeline missing public post %d: %v", pubPost, err)
	}

	// Cold warm path (warmGlobalTimeline).
	_ = env.rdb.Del(ctx, globalTimelineKey, globalTimelineWarm).Err()
	warmPage, err := svc.GetLatestTimeline(ctx, nil, 0, 50)
	if err != nil {
		t.Fatalf("GetLatestTimeline warm: %v", err)
	}
	for _, p := range warmPage.Items {
		if p.ID == protPost2 {
			t.Fatalf("warmGlobalTimeline leaked protected post %d", protPost2)
		}
	}

	// PG-only paths: queryLatestIDs (no exclusions) and queryLatestIDsExcluding (with exclusion).
	pgOnlySvc := New(env.pool, nil, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 10})
	defer pgOnlySvc.Close()

	pgPageNoExcl, err := pgOnlySvc.GetLatestTimeline(ctx, nil, 0, 50)
	if err != nil {
		t.Fatalf("pgOnly GetLatestTimeline(nil): %v", err)
	}
	foundPub := false
	for _, p := range pgPageNoExcl.Items {
		if p.ID == protPost2 {
			t.Fatalf("queryLatestIDs leaked protected post %d", protPost2)
		}
		if p.ID == pubPost {
			foundPub = true
		}
	}
	if !foundPub {
		t.Fatalf("queryLatestIDs missing public post %d", pubPost)
	}

	mutedUser := env.createUser(t, "muted_global", 0)
	graph.addExcluded(otherViewer, mutedUser)
	pgPageExcl, err := pgOnlySvc.GetLatestTimeline(ctx, &otherViewer, 0, 50)
	if err != nil {
		t.Fatalf("pgOnly GetLatestTimeline(with excl): %v", err)
	}
	foundPub = false
	for _, p := range pgPageExcl.Items {
		if p.ID == protPost2 {
			t.Fatalf("queryLatestIDsExcluding leaked protected post %d", protPost2)
		}
		if p.ID == pubPost {
			foundPub = true
		}
	}
	if !foundPub {
		t.Fatalf("queryLatestIDsExcluding missing public post %d", pubPost)
	}
}

func TestFollowingTimelineHybridCapBoundaryPagination(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	viewer := env.createUser(t, "cap_viewer", 0)
	regAuthor := env.createUser(t, "cap_reg", 0)
	celebAuthor := env.createUser(t, "cap_celeb", 100) // >= threshold 10

	graph := newMockGraphStore()
	graph.addFollow(viewer, regAuthor)
	graph.addFollow(viewer, celebAuthor)
	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 10})
	defer svc.Close()

	// Create chronologically ordered posts across regular and celebrity authors:
	//   regOld1 < celebOld1 < regOld2 < boundaryPost < celebNew1 < regNew1
	// where timeline:home:{viewer} is at its 800-item retention cap with oldest member = boundaryPost
	// (so regOld2 and regOld1 were evicted from Redis), while timeline:user:{celeb} is uncapped
	// and still holds both celebNew1 and celebOld1 in Redis.
	regOld1 := env.createPost(t, regAuthor, "reg old 1 (evicted)", nil)
	time.Sleep(2 * time.Millisecond)
	celebOld1 := env.createPost(t, celebAuthor, "celeb old 1 (in redis)", nil)
	time.Sleep(2 * time.Millisecond)
	regOld2 := env.createPost(t, regAuthor, "reg old 2 (evicted)", nil)
	time.Sleep(2 * time.Millisecond)
	boundaryPost := env.createPost(t, regAuthor, "reg boundary (oldest in home zset)", nil)
	time.Sleep(2 * time.Millisecond)
	celebNew1 := env.createPost(t, celebAuthor, "celeb new 1 (in redis)", nil)
	time.Sleep(2 * time.Millisecond)
	regNew1 := env.createPost(t, regAuthor, "reg new 1 (in home zset)", nil)

	homeKey := homeTimelineKey(viewer)
	homeWarm := homeTimelineWarmKey(viewer)
	celebKey := userTimelineKey(celebAuthor)
	celebWarm := userTimelineWarmKey(celebAuthor)
	env.keys = append(env.keys, homeKey, homeWarm, celebKey, celebWarm)

	// Populate timeline:home:{viewer} with exactly HomeTimelineLimit (800) entries:
	// boundaryPost (rank 0 = oldest), regNew1, plus 798 newer filler IDs above cursor.
	homeMembers := make([]redis.Z, 0, HomeTimelineLimit)
	homeMembers = append(homeMembers,
		redis.Z{Score: float64(boundaryPost), Member: strconv.FormatInt(boundaryPost, 10)},
		redis.Z{Score: float64(regNew1), Member: strconv.FormatInt(regNew1, 10)},
	)
	for i := int64(1); i <= HomeTimelineLimit-2; i++ {
		fillerID := regNew1 + 1000 + i
		homeMembers = append(homeMembers, redis.Z{
			Score:  float64(fillerID),
			Member: strconv.FormatInt(fillerID, 10),
		})
	}
	pipe := env.rdb.Pipeline()
	pipe.Del(ctx, homeKey, celebKey)
	pipe.ZAdd(ctx, homeKey, homeMembers...)
	pipe.Set(ctx, homeWarm, "1", timelineWarmTTL)
	pipe.ZAdd(ctx, celebKey,
		redis.Z{Score: float64(celebOld1), Member: strconv.FormatInt(celebOld1, 10)},
		redis.Z{Score: float64(celebNew1), Member: strconv.FormatInt(celebNew1, 10)},
	)
	pipe.Set(ctx, celebWarm, "1", timelineWarmTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatalf("seed capped home + uncapped celeb ZSETs: %v", err)
	}

	// Paginate starting just above regNew1 with small page size (limit=2) across the capBoundary.
	wantOrder := []int64{regNew1, celebNew1, boundaryPost, regOld2, celebOld1, regOld1}
	var gotOrder []int64
	cursor := regNew1 + 1
	for guard := 0; guard < 10; guard++ {
		page, err := svc.GetFollowingTimeline(ctx, viewer, cursor, 2)
		if err != nil {
			t.Fatalf("GetFollowingTimeline(cursor=%d): %v", cursor, err)
		}
		assertStrictlyDesc(t, page.Items)
		for _, p := range page.Items {
			gotOrder = append(gotOrder, p.ID)
		}
		if !page.HasMore {
			break
		}
		nextCur, err := strconv.ParseInt(page.NextCursor, 10, 64)
		if err != nil {
			t.Fatalf("parse NextCursor %q: %v", page.NextCursor, err)
		}
		cursor = nextCur
	}

	if len(gotOrder) != len(wantOrder) {
		t.Fatalf("paginated IDs len = %d (%v), want %d (%v)", len(gotOrder), gotOrder, len(wantOrder), wantOrder)
	}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("paginated ID[%d] = %d, want %d (full got=%v want=%v)", i, gotOrder[i], wantOrder[i], gotOrder, wantOrder)
		}
	}
}

func TestSuspendedAuthorExcludedFromGlobalTimelines(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	suspUser := env.createUser(t, "susp_a", 0)
	activeUser := env.createUser(t, "act_a", 0)
	viewer := env.createUser(t, "susp_v", 0)
	mutedUser := env.createUser(t, "susp_m", 0)

	suspPost := env.createPost(t, suspUser, "post from account about to be suspended", nil)
	time.Sleep(2 * time.Millisecond)
	activePost := env.createPost(t, activeUser, "post from active account", nil)

	if _, err := env.pool.Exec(ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, suspUser); err != nil {
		t.Fatalf("suspend user: %v", err)
	}

	graph := newMockGraphStore()
	graph.addExcluded(viewer, mutedUser)
	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 10})
	defer svc.Close()

	// 1. RebuildGlobalTimeline must exclude suspended authors.
	if _, err := svc.RebuildGlobalTimeline(ctx); err != nil {
		t.Fatalf("RebuildGlobalTimeline: %v", err)
	}
	if _, err := env.rdb.ZScore(ctx, globalTimelineKey, strconv.FormatInt(suspPost, 10)).Result(); !errors.Is(err, redis.Nil) {
		t.Fatalf("RebuildGlobalTimeline leaked suspended post %d (err=%v)", suspPost, err)
	}
	if _, err := env.rdb.ZScore(ctx, globalTimelineKey, strconv.FormatInt(activePost, 10)).Result(); err != nil {
		t.Fatalf("RebuildGlobalTimeline missing active post %d: %v", activePost, err)
	}

	// 2. Cold warmGlobalTimeline path must exclude suspended authors.
	_ = env.rdb.Del(ctx, globalTimelineKey, globalTimelineWarm).Err()
	warmPage, err := svc.GetLatestTimeline(ctx, nil, 0, 50)
	if err != nil {
		t.Fatalf("GetLatestTimeline warm: %v", err)
	}
	foundActive := false
	for _, p := range warmPage.Items {
		if p.ID == suspPost {
			t.Fatalf("warmGlobalTimeline leaked suspended post %d", suspPost)
		}
		if p.ID == activePost {
			foundActive = true
		}
	}
	if !foundActive {
		t.Fatalf("warmGlobalTimeline missing active post %d", activePost)
	}

	// 3. PG-only queryLatestIDs (no exclusions) must exclude suspended authors.
	pgOnlySvc := New(env.pool, nil, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 10})
	defer pgOnlySvc.Close()

	pgNoExcl, err := pgOnlySvc.GetLatestTimeline(ctx, nil, 0, 50)
	if err != nil {
		t.Fatalf("pgOnly GetLatestTimeline(nil): %v", err)
	}
	foundActive = false
	for _, p := range pgNoExcl.Items {
		if p.ID == suspPost {
			t.Fatalf("queryLatestIDs leaked suspended post %d", suspPost)
		}
		if p.ID == activePost {
			foundActive = true
		}
	}
	if !foundActive {
		t.Fatalf("queryLatestIDs missing active post %d", activePost)
	}

	// 4. PG-only queryLatestIDsExcluding (with exclusions) must exclude suspended authors.
	pgExcl, err := pgOnlySvc.GetLatestTimeline(ctx, &viewer, 0, 50)
	if err != nil {
		t.Fatalf("pgOnly GetLatestTimeline(viewer): %v", err)
	}
	foundActive = false
	for _, p := range pgExcl.Items {
		if p.ID == suspPost {
			t.Fatalf("queryLatestIDsExcluding leaked suspended post %d", suspPost)
		}
		if p.ID == activePost {
			foundActive = true
		}
	}
	if !foundActive {
		t.Fatalf("queryLatestIDsExcluding missing active post %d", activePost)
	}
}

func TestCappedTimelinePaginationAfterZRem(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	viewer := env.createUser(t, "zrem_viewer", 0)
	regAuthor := env.createUser(t, "zrem_reg", 0)
	celebAuthor := env.createUser(t, "zrem_celeb", 100) // >= threshold 10

	graph := newMockGraphStore()
	graph.addFollow(viewer, regAuthor)
	graph.addFollow(viewer, celebAuthor)
	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator, &config.Config{FanoutCelebrityThreshold: 10})
	defer svc.Close()

	// Create posts:
	//   regOld1 < celebOld1 < regOld2 < boundaryPost < celebNew1 < regNew1 < regDeleted
	regOld1 := env.createPost(t, regAuthor, "reg old 1 (evicted)", nil)
	time.Sleep(2 * time.Millisecond)
	celebOld1 := env.createPost(t, celebAuthor, "celeb old 1 (in celeb zset)", nil)
	time.Sleep(2 * time.Millisecond)
	regOld2 := env.createPost(t, regAuthor, "reg old 2 (evicted)", nil)
	time.Sleep(2 * time.Millisecond)
	boundaryPost := env.createPost(t, regAuthor, "reg boundary", nil)
	time.Sleep(2 * time.Millisecond)
	celebNew1 := env.createPost(t, celebAuthor, "celeb new 1", nil)
	time.Sleep(2 * time.Millisecond)
	regNew1 := env.createPost(t, regAuthor, "reg new 1", nil)
	time.Sleep(2 * time.Millisecond)
	regDeleted := env.createPost(t, regAuthor, "reg deleted triggering ZRem", nil)

	homeKey := homeTimelineKey(viewer)
	homeWarm := homeTimelineWarmKey(viewer)
	homeCapped := homeTimelineCappedKey(viewer)
	celebKey := userTimelineKey(celebAuthor)
	celebWarm := userTimelineWarmKey(celebAuthor)
	celebCapped := userTimelineCappedKey(celebAuthor)
	env.keys = append(env.keys, homeKey, homeWarm, homeCapped, celebKey, celebWarm, celebCapped, globalTimelineCapped)

	// 1. Seed viewer's home ZSET at exactly HomeTimelineLimit (800) with oldest=regOld2,
	//    then fan out regDeleted so ZRemRangeByRank evicts regOld2 and sets timeline:home:capped:{viewer}.
	homeMembers := make([]redis.Z, 0, HomeTimelineLimit)
	homeMembers = append(homeMembers,
		redis.Z{Score: float64(regOld2), Member: strconv.FormatInt(regOld2, 10)},
		redis.Z{Score: float64(boundaryPost), Member: strconv.FormatInt(boundaryPost, 10)},
		redis.Z{Score: float64(regNew1), Member: strconv.FormatInt(regNew1, 10)},
	)
	for i := int64(1); i <= HomeTimelineLimit-3; i++ {
		fillerID := regDeleted + 1000 + i
		homeMembers = append(homeMembers, redis.Z{
			Score:  float64(fillerID),
			Member: strconv.FormatInt(fillerID, 10),
		})
	}
	pipe := env.rdb.Pipeline()
	pipe.Del(ctx, homeKey, homeCapped, celebKey, celebCapped)
	pipe.ZAdd(ctx, homeKey, homeMembers...)
	pipe.Set(ctx, homeWarm, "1", timelineWarmTTL)
	pipe.ZAdd(ctx, celebKey,
		redis.Z{Score: float64(celebOld1), Member: strconv.FormatInt(celebOld1, 10)},
		redis.Z{Score: float64(celebNew1), Member: strconv.FormatInt(celebNew1, 10)},
	)
	pipe.Set(ctx, celebWarm, "1", timelineWarmTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatalf("seed home + celeb ZSETs: %v", err)
	}

	// Enqueue regDeleted -> pushes to viewer's home ZSET, trims regOld2, and sets :capped marker.
	svc.EnqueuePostCreated(regDeleted, regAuthor, false)
	waitUntil(t, 3*time.Second, func() bool {
		exists, err := env.rdb.Exists(ctx, homeCapped).Result()
		return err == nil && exists == 1
	}, "home capped marker set after ZRemRangeByRank trim")

	// Soft-delete regDeleted in PG and remove it via ZRem -> ZCard drops to HomeTimelineLimit - 1 (799)!
	if _, err := env.pool.Exec(ctx, `UPDATE posts SET deleted_at = NOW() WHERE id = $1`, regDeleted); err != nil {
		t.Fatalf("soft-delete regDeleted: %v", err)
	}
	svc.EnqueuePostDeleted(regDeleted, regAuthor)
	waitUntil(t, 3*time.Second, func() bool {
		card, err := env.rdb.ZCard(ctx, homeKey).Result()
		return err == nil && card == HomeTimelineLimit-1
	}, "home ZSET card drops to HomeTimelineLimit-1 after ZRem")

	// Paginate Following timeline starting just above regNew1:
	// MUST reach boundaryPost, regOld2 (evicted from Redis!), celebOld1, and regOld1 in exact order!
	wantOrder := []int64{regNew1, celebNew1, boundaryPost, regOld2, celebOld1, regOld1}
	var gotOrder []int64
	cursor := regNew1 + 1
	for guard := 0; guard < 10; guard++ {
		page, err := svc.GetFollowingTimeline(ctx, viewer, cursor, 2)
		if err != nil {
			t.Fatalf("GetFollowingTimeline(cursor=%d): %v", cursor, err)
		}
		assertStrictlyDesc(t, page.Items)
		for _, p := range page.Items {
			gotOrder = append(gotOrder, p.ID)
		}
		if !page.HasMore {
			break
		}
		nextCur, err := strconv.ParseInt(page.NextCursor, 10, 64)
		if err != nil {
			t.Fatalf("parse NextCursor %q: %v", page.NextCursor, err)
		}
		cursor = nextCur
	}
	if len(gotOrder) != len(wantOrder) {
		t.Fatalf("Following after ZRem got %d items (%v), want %d (%v)", len(gotOrder), gotOrder, len(wantOrder), wantOrder)
	}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("Following after ZRem[%d] = %d, want %d (got=%v want=%v)", i, gotOrder[i], wantOrder[i], gotOrder, wantOrder)
		}
	}

	// Verify OnUnfollow clears the :capped marker as well.
	if err := svc.OnUnfollow(ctx, viewer, regAuthor); err != nil {
		t.Fatalf("OnUnfollow: %v", err)
	}
	if exists, _ := env.rdb.Exists(ctx, homeCapped).Result(); exists != 0 {
		t.Fatalf("expected OnUnfollow to clear %s", homeCapped)
	}

	// 2. Global Latest timeline: simulate capped ZSET followed by ZRem (card = GlobalTimelineLimit - 1)
	//    where regOld2 and regOld1 are evicted from timeline:global but remain live in PG.
	globalMembers := make([]redis.Z, 0, GlobalTimelineLimit-1)
	globalMembers = append(globalMembers,
		redis.Z{Score: float64(boundaryPost), Member: strconv.FormatInt(boundaryPost, 10)},
		redis.Z{Score: float64(celebNew1), Member: strconv.FormatInt(celebNew1, 10)},
		redis.Z{Score: float64(regNew1), Member: strconv.FormatInt(regNew1, 10)},
	)
	for i := int64(1); i <= GlobalTimelineLimit-4; i++ {
		fillerID := regDeleted + 10000 + i
		globalMembers = append(globalMembers, redis.Z{
			Score:  float64(fillerID),
			Member: strconv.FormatInt(fillerID, 10),
		})
	}
	gpipe := env.rdb.Pipeline()
	gpipe.Del(ctx, globalTimelineKey, globalTimelineCapped)
	gpipe.ZAdd(ctx, globalTimelineKey, globalMembers...)
	gpipe.Set(ctx, globalTimelineWarm, "1", timelineWarmTTL)
	if _, err := gpipe.Exec(ctx); err != nil {
		t.Fatalf("seed global ZSET at limit-1: %v", err)
	}

	// Paginate Latest starting just above regNew1: must cross from Redis into PG and recover regOld2, celebOld1, regOld1!
	seenLatest := map[int64]bool{}
	latCursor := regNew1 + 1
	for guard := 0; guard < 10; guard++ {
		page, err := svc.GetLatestTimeline(ctx, nil, latCursor, 2)
		if err != nil {
			t.Fatalf("GetLatestTimeline(cursor=%d): %v", latCursor, err)
		}
		assertStrictlyDesc(t, page.Items)
		for _, p := range page.Items {
			seenLatest[p.ID] = true
		}
		if seenLatest[regOld1] || !page.HasMore {
			break
		}
		nextCur, err := strconv.ParseInt(page.NextCursor, 10, 64)
		if err != nil {
			t.Fatalf("parse latest NextCursor %q: %v", page.NextCursor, err)
		}
		latCursor = nextCur
	}
	for _, wantID := range wantOrder {
		if !seenLatest[wantID] {
			t.Fatalf("GetLatestTimeline after ZRem missed older PG post %d (seen=%v)", wantID, seenLatest)
		}
	}

	// Full RebuildGlobalTimeline with < GlobalTimelineLimit posts clears globalTimelineCapped.
	_ = env.rdb.Set(ctx, globalTimelineCapped, "1", timelineWarmTTL).Err()
	count, err := svc.RebuildGlobalTimeline(ctx)
	if err != nil {
		t.Fatalf("RebuildGlobalTimeline: %v", err)
	}
	if count < GlobalTimelineLimit {
		if exists, _ := env.rdb.Exists(ctx, globalTimelineCapped).Result(); exists != 0 {
			t.Fatalf("expected RebuildGlobalTimeline (< limit) to clear %s", globalTimelineCapped)
		}
	}
}


