package engagement_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/engagement"
	"github.com/theesfeld/tersewire/internal/flock"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
)

type stubGraph struct {
	mu      sync.RWMutex
	blocked map[[2]int64]bool
}

func newStubGraph() *stubGraph {
	return &stubGraph{blocked: make(map[[2]int64]bool)}
}

func (g *stubGraph) block(a, b int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.blocked[[2]int64{a, b}] = true
	g.blocked[[2]int64{b, a}] = true
}

func (g *stubGraph) IsBlockedEitherWay(_ context.Context, a, b int64) (bool, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.blocked[[2]int64{a, b}], nil
}

type notifEvent struct {
	recipientID int64
	actorID     int64
	notifType   string
	postID      int64
}

type stubNotify struct {
	mu     sync.Mutex
	events []notifEvent
}

func (n *stubNotify) Notify(_ context.Context, recipientID, actorID int64, notifType string, postID *int64) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	var pid int64
	if postID != nil {
		pid = *postID
	}
	n.events = append(n.events, notifEvent{
		recipientID: recipientID,
		actorID:     actorID,
		notifType:   notifType,
		postID:      pid,
	})
	return nil
}

type engEnv struct {
	ctx    context.Context
	db     *pgxpool.Pool
	rdb    *redis.Client
	sf     *snowflake.Generator
	graph  *stubGraph
	notify *stubNotify
	svc    *engagement.Service

	mu         sync.Mutex
	userIDs    []int64
	postIDs    []int64
	dedupKeys  []string
	dirtyField []string
}

func setupEngagementEnv(t *testing.T) *engEnv {
	t.Helper()

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	}
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379/0"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	db, err := storage.NewPostgresPool(ctx, dbURL)
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	t.Cleanup(db.Close)

	if err := storage.RunMigrations(ctx, db); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}

	rdb, err := storage.NewRedisClient(ctx, redisURL)
	if err != nil {
		t.Fatalf("NewRedisClient: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })

	sf, err := snowflake.New(1, 12)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}

	graph := newStubGraph()
	notify := &stubNotify{}
	svc := engagement.New(db, rdb, graph, notify)

	env := &engEnv{
		ctx:    ctx,
		db:     db,
		rdb:    rdb,
		sf:     sf,
		graph:  graph,
		notify: notify,
		svc:    svc,
	}

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()

		env.mu.Lock()
		uids := append([]int64(nil), env.userIDs...)
		pids := append([]int64(nil), env.postIDs...)
		dkeys := append([]string(nil), env.dedupKeys...)
		dfields := append([]string(nil), env.dirtyField...)
		env.mu.Unlock()

		if len(uids) > 0 {
			_, _ = db.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1::bigint[])`, uids)
		}
		var delKeys []string
		for _, pid := range pids {
			delKeys = append(delKeys, fmt.Sprintf("post:%d", pid))
		}
		delKeys = append(delKeys, dkeys...)
		if len(delKeys) > 0 {
			_ = rdb.Del(cleanCtx, delKeys...).Err()
		}
		if len(dfields) > 0 {
			_ = rdb.HDel(cleanCtx, engagement.ViewsDirtyKey, dfields...).Err()
		}
	})

	return env
}

func (e *engEnv) createUser(t *testing.T, prefix string) int64 {
	t.Helper()
	id := e.sf.MustNextID()
	handle := fmt.Sprintf("%s_%d", prefix, id%100000000)
	if len(handle) > 30 {
		handle = handle[:30]
	}
	_, err := e.db.Exec(e.ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name)
		VALUES ($1, $2, $3, $4, 'hash', $5)
	`, id, handle, strings.ToLower(handle), handle+"@eng.test.local", "User "+prefix)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	e.mu.Lock()
	e.userIDs = append(e.userIDs, id)
	e.mu.Unlock()
	return id
}

func (e *engEnv) createPost(t *testing.T, authorID int64, body string) int64 {
	t.Helper()
	id := e.sf.MustNextID()
	_, err := e.db.Exec(e.ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id)
		VALUES ($1, $2, $3, $1)
	`, id, authorID, body)
	if err != nil {
		t.Fatalf("insert post: %v", err)
	}
	e.mu.Lock()
	e.postIDs = append(e.postIDs, id)
	e.dirtyField = append(e.dirtyField, fmt.Sprintf("%d", id))
	e.mu.Unlock()
	return id
}

func (e *engEnv) trackDedup(postID int64, viewerKey string) {
	e.mu.Lock()
	e.dedupKeys = append(e.dedupKeys, fmt.Sprintf("view:dedup:%d:%s", postID, viewerKey))
	e.mu.Unlock()
}

func TestLikeAndUnlike(t *testing.T) {
	env := setupEngagementEnv(t)
	alice := env.createUser(t, "alice")
	bob := env.createUser(t, "bob")
	blocked := env.createUser(t, "blk")
	postID := env.createPost(t, alice, "Hello likes")

	// Seed a cached post entry to verify invalidation on like.
	cacheKey := fmt.Sprintf("post:%d", postID)
	if err := env.rdb.Set(env.ctx, cacheKey, `{"id":1}`, time.Minute).Err(); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	// Bob likes post
	liked, count, err := env.svc.Like(env.ctx, bob, postID)
	if err != nil || !liked || count != 1 {
		t.Fatalf("first Like: got (%v, %d, %v), want (true, 1, nil)", liked, count, err)
	}
	if exists, _ := env.rdb.Exists(env.ctx, cacheKey).Result(); exists != 0 {
		t.Fatalf("expected post cache to be invalidated after Like")
	}

	// Idempotent duplicate like
	liked, count, err = env.svc.Like(env.ctx, bob, postID)
	if err != nil || !liked || count != 1 {
		t.Fatalf("duplicate Like: got (%v, %d, %v), want (true, 1, nil)", liked, count, err)
	}

	// Only 1 LIKE notification sent to alice
	env.notify.mu.Lock()
	notifCount := len(env.notify.events)
	env.notify.mu.Unlock()
	if notifCount != 1 || env.notify.events[0].notifType != string(model.NotificationLike) || env.notify.events[0].recipientID != alice {
		t.Fatalf("expected 1 LIKE notification for alice, got %+v", env.notify.events)
	}

	// Self-like increments count to 2 without sending self-notification
	liked, count, err = env.svc.Like(env.ctx, alice, postID)
	if err != nil || !liked || count != 2 {
		t.Fatalf("self Like: got (%v, %d, %v), want (true, 2, nil)", liked, count, err)
	}
	env.notify.mu.Lock()
	if len(env.notify.events) != 1 {
		t.Fatalf("self-like must not emit notification, got %+v", env.notify.events)
	}
	env.notify.mu.Unlock()

	// Blocked user cannot like
	env.graph.block(alice, blocked)
	if _, err := env.db.Exec(env.ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
		VALUES ($1, $2, 'BLOCK', 1, 1000)
		ON CONFLICT (source_id, edge_type, destination_id) DO UPDATE SET state = 1
	`, alice, blocked); err != nil {
		t.Fatalf("insert block edge: %v", err)
	}
	_, _, err = env.svc.Like(env.ctx, blocked, postID)
	var appErr *model.AppError
	if !errors.As(err, &appErr) || appErr.Status != http.StatusForbidden || appErr.Code != model.ErrCodeBlocked {
		t.Fatalf("expected 403 BLOCKED, got %v", err)
	}

	// Unlike + idempotent repeat unlike
	liked, count, err = env.svc.Unlike(env.ctx, bob, postID)
	if err != nil || liked || count != 1 {
		t.Fatalf("first Unlike: got (%v, %d, %v), want (false, 1, nil)", liked, count, err)
	}
	liked, count, err = env.svc.Unlike(env.ctx, bob, postID)
	if err != nil || liked || count != 1 {
		t.Fatalf("duplicate Unlike: got (%v, %d, %v), want (false, 1, nil)", liked, count, err)
	}

	// Non-existent post returns 404
	_, _, err = env.svc.Like(env.ctx, bob, env.sf.MustNextID())
	if !errors.As(err, &appErr) || appErr.Status != http.StatusNotFound || appErr.Code != model.ErrCodeNotFound {
		t.Fatalf("expected 404 NOT_FOUND, got %v", err)
	}
}

func TestBookmarksListAndClear(t *testing.T) {
	env := setupEngagementEnv(t)
	alice := env.createUser(t, "alice")
	bob := env.createUser(t, "bob")

	p1 := env.createPost(t, alice, "Bookmark 1")
	p2 := env.createPost(t, alice, "Bookmark 2")
	p3 := env.createPost(t, alice, "Bookmark 3")

	// Alice bookmarks p1, p2, p3 with distinct timestamps; bob also bookmarks p1.
	for i, pid := range []int64{p1, p2, p3} {
		bm, cnt, err := env.svc.Bookmark(env.ctx, alice, pid)
		if err != nil || !bm || cnt != 1 {
			t.Fatalf("Bookmark %d: got (%v, %d, %v)", i, bm, cnt, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Duplicate bookmark is idempotent
	bm, cnt, err := env.svc.Bookmark(env.ctx, alice, p2)
	if err != nil || !bm || cnt != 1 {
		t.Fatalf("duplicate Bookmark: got (%v, %d, %v)", bm, cnt, err)
	}
	// Bob bookmarks p1 -> count becomes 2
	bm, cnt, err = env.svc.Bookmark(env.ctx, bob, p1)
	if err != nil || !bm || cnt != 2 {
		t.Fatalf("bob Bookmark p1: got (%v, %d, %v)", bm, cnt, err)
	}

	// List alice's bookmarks with cursor pagination (limit 2 -> [p3, p2], then [p1])
	page1, nextCur, hasMore, err := env.svc.ListBookmarkPostIDs(env.ctx, alice, 0, 2)
	if err != nil {
		t.Fatalf("ListBookmarkPostIDs page 1: %v", err)
	}
	if !hasMore || nextCur != p2 || len(page1) != 2 || page1[0] != p3 || page1[1] != p2 {
		t.Fatalf("page 1 = %v (next=%d, more=%v), want [%d %d] (next=%d, more=true)", page1, nextCur, hasMore, p3, p2, p2)
	}

	page2, nextCur2, hasMore2, err := env.svc.ListBookmarkPostIDs(env.ctx, alice, nextCur, 2)
	if err != nil {
		t.Fatalf("ListBookmarkPostIDs page 2: %v", err)
	}
	if hasMore2 || nextCur2 != 0 || len(page2) != 1 || page2[0] != p1 {
		t.Fatalf("page 2 = %v (next=%d, more=%v), want [%d] (next=0, more=false)", page2, nextCur2, hasMore2, p1)
	}

	// Unbookmark p3
	bm, cnt, err = env.svc.Unbookmark(env.ctx, alice, p3)
	if err != nil || bm || cnt != 0 {
		t.Fatalf("Unbookmark p3: got (%v, %d, %v), want (false, 0, nil)", bm, cnt, err)
	}

	// Seed Redis cache on p1 & p2, then ClearBookmarks for alice
	_ = env.rdb.Set(env.ctx, fmt.Sprintf("post:%d", p1), "cached", time.Minute).Err()
	_ = env.rdb.Set(env.ctx, fmt.Sprintf("post:%d", p2), "cached", time.Minute).Err()

	if err := env.svc.ClearBookmarks(env.ctx, alice); err != nil {
		t.Fatalf("ClearBookmarks: %v", err)
	}

	// Alice now has 0 bookmarks; p1 bookmark_count decremented from 2 -> 1 (bob's kept), p2 from 1 -> 0!
	remaining, _, _, err := env.svc.ListBookmarkPostIDs(env.ctx, alice, 0, 20)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected 0 bookmarks after clear, got %v (err=%v)", remaining, err)
	}

	var p1Count, p2Count int
	_ = env.db.QueryRow(env.ctx, `SELECT bookmark_count FROM posts WHERE id = $1`, p1).Scan(&p1Count)
	_ = env.db.QueryRow(env.ctx, `SELECT bookmark_count FROM posts WHERE id = $1`, p2).Scan(&p2Count)
	if p1Count != 1 || p2Count != 0 {
		t.Fatalf("expected p1 bookmark_count=1 and p2 bookmark_count=0 after clear, got p1=%d p2=%d", p1Count, p2Count)
	}
	if exists, _ := env.rdb.Exists(env.ctx, fmt.Sprintf("post:%d", p1)).Result(); exists != 0 {
		t.Fatalf("expected p1 cache to be invalidated on ClearBookmarks")
	}
}

func TestViewsDedupAndBulkFlush(t *testing.T) {
	env := setupEngagementEnv(t)
	alice := env.createUser(t, "alice")
	p1 := env.createPost(t, alice, "View post 1")
	p2 := env.createPost(t, alice, "View post 2")

	v1 := engagement.ViewerKeyForUser(env.sf.MustNextID())
	v2 := engagement.ViewerKeyForAnon("198.51.100.10", "TersewireTest/1.0")
	env.trackDedup(p1, v1)
	env.trackDedup(p2, v1)
	env.trackDedup(p1, v2)

	// Same viewer views p1 twice in one batch + repeats in a second call -> only +1!
	accepted, err := env.svc.RecordViews(env.ctx, []int64{p1, p1, p2}, v1)
	if err != nil || accepted != 2 {
		t.Fatalf("first RecordViews: got (%d, %v), want (2, nil)", accepted, err)
	}
	accepted, err = env.svc.RecordViews(env.ctx, []int64{p1}, v1)
	if err != nil || accepted != 0 {
		t.Fatalf("duplicate RecordViews same viewer: got (%d, %v), want (0, nil)", accepted, err)
	}

	// Second viewer views p1 -> +1 (total for p1 = 2, p2 = 1)
	accepted, err = env.svc.RecordViews(env.ctx, []int64{p1}, v2)
	if err != nil || accepted != 1 {
		t.Fatalf("second viewer RecordViews: got (%d, %v), want (1, nil)", accepted, err)
	}

	// Seed Redis cache for p1 to confirm FlushViews invalidates it.
	_ = env.rdb.Set(env.ctx, fmt.Sprintf("post:%d", p1), "cached", time.Minute).Err()

	flushed, err := env.svc.FlushViews(env.ctx)
	if err != nil || flushed < 3 {
		t.Fatalf("FlushViews: got (%d, %v), want >= 3", flushed, err)
	}

	var c1, c2 int64
	if err := env.db.QueryRow(env.ctx, `SELECT view_count FROM posts WHERE id = $1`, p1).Scan(&c1); err != nil {
		t.Fatalf("query p1 view_count: %v", err)
	}
	if err := env.db.QueryRow(env.ctx, `SELECT view_count FROM posts WHERE id = $1`, p2).Scan(&c2); err != nil {
		t.Fatalf("query p2 view_count: %v", err)
	}
	if c1 != 2 || c2 != 1 {
		t.Fatalf("expected PG view_counts p1=2 p2=1, got p1=%d p2=%d", c1, c2)
	}

	if exists, _ := env.rdb.Exists(env.ctx, fmt.Sprintf("post:%d", p1)).Result(); exists != 0 {
		t.Fatalf("expected p1 Redis cache invalidated after FlushViews")
	}

	// Verify 50-ID batch cap
	batch60 := make([]int64, 60)
	v3 := engagement.ViewerKeyForUser(env.sf.MustNextID())
	for i := range batch60 {
		batch60[i] = env.sf.MustNextID()
		if i < 50 {
			env.trackDedup(batch60[i], v3)
		}
	}
	accepted, err = env.svc.RecordViews(env.ctx, batch60, v3)
	if err != nil || accepted != engagement.MaxViewsBatch {
		t.Fatalf("60-ID batch RecordViews: got (%d, %v), want (%d, nil)", accepted, err, engagement.MaxViewsBatch)
	}
	// Clean up synthetic dirty entries
	_, _ = env.svc.FlushViews(env.ctx)
}

func TestStartFlusherAndHighConcurrencyStress(t *testing.T) {
	env := setupEngagementEnv(t)
	alice := env.createUser(t, "alice")
	postID := env.createPost(t, alice, "High throughput target")

	const numUsers = 25
	likers := make([]int64, numUsers)
	for i := 0; i < numUsers; i++ {
		likers[i] = env.createUser(t, fmt.Sprintf("u%d", i))
	}

	flusherCtx, flusherCancel := context.WithCancel(env.ctx)
	flusherDone := env.svc.StartFlusher(flusherCtx, 25*time.Millisecond)

	const uniqueViewers = 200
	var totalAccepted atomic.Int64
	var wg sync.WaitGroup

	// 200 unique viewers each fire 2 concurrent view requests (400 total calls -> exactly 200 accepted!)
	for i := 0; i < uniqueViewers; i++ {
		viewerKey := fmt.Sprintf("stress:%d:%d", postID, i)
		env.trackDedup(postID, viewerKey)
		for attempt := 0; attempt < 2; attempt++ {
			wg.Add(1)
			go func(vk string) {
				defer wg.Done()
				acc, err := env.svc.RecordViews(env.ctx, []int64{postID}, vk)
				if err != nil {
					t.Errorf("RecordViews(%s): %v", vk, err)
					return
				}
				totalAccepted.Add(int64(acc))
			}(viewerKey)
		}
	}

	// Concurrently, 25 users each race 2 Like calls + 2 Bookmark calls on the same post.
	for _, uid := range likers {
		for attempt := 0; attempt < 2; attempt++ {
			wg.Add(2)
			go func(u int64) {
				defer wg.Done()
				if _, _, err := env.svc.Like(env.ctx, u, postID); err != nil {
					t.Errorf("concurrent Like(%d): %v", u, err)
				}
			}(uid)
			go func(u int64) {
				defer wg.Done()
				if _, _, err := env.svc.Bookmark(env.ctx, u, postID); err != nil {
					t.Errorf("concurrent Bookmark(%d): %v", u, err)
				}
			}(uid)
		}
	}

	wg.Wait()

	// Cancel flusher and wait for final graceful flush to finish.
	flusherCancel()
	<-flusherDone

	if got := totalAccepted.Load(); got != uniqueViewers {
		t.Fatalf("totalAccepted = %d, want exactly %d", got, uniqueViewers)
	}

	var viewCount int64
	var likeCount, bookmarkCount int
	err := env.db.QueryRow(env.ctx, `
		SELECT view_count, like_count, bookmark_count
		FROM posts WHERE id = $1
	`, postID).Scan(&viewCount, &likeCount, &bookmarkCount)
	if err != nil {
		t.Fatalf("query final stress counts: %v", err)
	}
	if viewCount != uniqueViewers {
		t.Fatalf("PG view_count = %d, want %d", viewCount, uniqueViewers)
	}
	if likeCount != numUsers {
		t.Fatalf("PG like_count = %d, want %d", likeCount, numUsers)
	}
	if bookmarkCount != numUsers {
		t.Fatalf("PG bookmark_count = %d, want %d", bookmarkCount, numUsers)
	}
}

func isAppErrCode(err error, code model.ErrorCode) bool {
	var appErr *model.AppError
	return errors.As(err, &appErr) && appErr.Code == code
}

func TestLikeAndBookmarkProtectedAndSuspendedAccounts(t *testing.T) {
	env := setupEngagementEnv(t)

	protAuthor := env.createUser(t, "prot")
	follower := env.createUser(t, "foll")
	stranger := env.createUser(t, "strg")
	suspendedAuthor := env.createUser(t, "susp")

	if _, err := env.db.Exec(env.ctx, `UPDATE users SET is_protected = TRUE WHERE id = $1`, protAuthor); err != nil {
		t.Fatalf("set protected: %v", err)
	}
	if _, err := env.db.Exec(env.ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, suspendedAuthor); err != nil {
		t.Fatalf("set suspended: %v", err)
	}
	if _, err := env.db.Exec(env.ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
		VALUES ($1, $2, 'FOLLOW', 1, 1000)
	`, follower, protAuthor); err != nil {
		t.Fatalf("insert follow edge: %v", err)
	}

	protPost := env.createPost(t, protAuthor, "Protected post")
	suspPost := env.createPost(t, suspendedAuthor, "Suspended author post")

	// Stranger cannot Like or Bookmark protected author's post.
	if _, _, err := env.svc.Like(env.ctx, stranger, protPost); !isAppErrCode(err, model.ErrCodeForbidden) {
		t.Fatalf("expected FORBIDDEN on stranger Like of protected post, got %v", err)
	}
	if _, _, err := env.svc.Bookmark(env.ctx, stranger, protPost); !isAppErrCode(err, model.ErrCodeForbidden) {
		t.Fatalf("expected FORBIDDEN on stranger Bookmark of protected post, got %v", err)
	}

	// Self and approved follower CAN Like and Bookmark protected author's post.
	if liked, cnt, err := env.svc.Like(env.ctx, protAuthor, protPost); err != nil || !liked || cnt != 1 {
		t.Fatalf("self Like on protected post: liked=%v cnt=%d err=%v", liked, cnt, err)
	}
	if liked, cnt, err := env.svc.Like(env.ctx, follower, protPost); err != nil || !liked || cnt != 2 {
		t.Fatalf("follower Like on protected post: liked=%v cnt=%d err=%v", liked, cnt, err)
	}
	if bm, cnt, err := env.svc.Bookmark(env.ctx, protAuthor, protPost); err != nil || !bm || cnt != 1 {
		t.Fatalf("self Bookmark on protected post: bm=%v cnt=%d err=%v", bm, cnt, err)
	}
	if bm, cnt, err := env.svc.Bookmark(env.ctx, follower, protPost); err != nil || !bm || cnt != 2 {
		t.Fatalf("follower Bookmark on protected post: bm=%v cnt=%d err=%v", bm, cnt, err)
	}

	// Posts by suspended authors cannot be Liked or Bookmarked (returns NOT_FOUND).
	if _, _, err := env.svc.Like(env.ctx, stranger, suspPost); !isAppErrCode(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND on Like of suspended author's post, got %v", err)
	}
	if _, _, err := env.svc.Bookmark(env.ctx, stranger, suspPost); !isAppErrCode(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND on Bookmark of suspended author's post, got %v", err)
	}
}

func TestMigration006IndexesExistAndIdempotent(t *testing.T) {
	env := setupEngagementEnv(t)

	// Re-running migrations must be 100% idempotent.
	if err := storage.RunMigrations(env.ctx, env.db); err != nil {
		t.Fatalf("re-run storage.RunMigrations: %v", err)
	}

	wantIndexes := []string{
		"idx_posts_author_id",
		"idx_posts_in_reply_to_user_id",
		"idx_notifications_actor_id",
		"idx_notifications_post_id",
		"idx_poll_votes_user_id",
		"idx_starter_pack_members_user_id",
		"idx_bookmarks_folder_id",
		"idx_post_drafts_scheduled_active",
		"idx_dm_messages_sender_id",
		"idx_reports_reporter_id",
		"idx_reports_target_user_id",
		"idx_reports_target_post_id",
		"idx_reports_resolved_by",
	}
	for _, idxName := range wantIndexes {
		var exists bool
		if err := env.db.QueryRow(env.ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_indexes
				WHERE schemaname = current_schema() AND indexname = $1
			)
		`, idxName).Scan(&exists); err != nil {
			t.Fatalf("query pg_indexes for %s: %v", idxName, err)
		}
		if !exists {
			t.Fatalf("expected migration 006 index %q to exist in PostgreSQL", idxName)
		}
	}
}

func TestLikeAndBookmarkSingleConnPoolNoDeadlock(t *testing.T) {
	env := setupEngagementEnv(t)
	alice := env.createUser(t, "p1_alice")
	bob := env.createUser(t, "p1_bob")
	blocked := env.createUser(t, "p1_blk")
	postID := env.createPost(t, alice, "Single-conn pool test post")

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	}
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.MaxConns = 1
	cfg.MinConns = 1
	pool1, err := pgxpool.NewWithConfig(env.ctx, cfg)
	if err != nil {
		t.Fatalf("NewWithConfig MaxConns=1: %v", err)
	}
	defer pool1.Close()

	// Wire real *flock.Service backed by the SAME 1-connection pool;
	// calling s.graph inside tx would immediately self-deadlock here!
	flockSvc := flock.New(pool1, env.rdb)
	svc1 := engagement.New(pool1, env.rdb, flockSvc, nil)

	if err := flockSvc.Block(env.ctx, alice, blocked); err != nil {
		t.Fatalf("flock Block: %v", err)
	}

	callCtx, cancel := context.WithTimeout(env.ctx, 5*time.Second)
	defer cancel()

	if liked, cnt, err := svc1.Like(callCtx, bob, postID); err != nil || !liked || cnt != 1 {
		t.Fatalf("MaxConns=1 Like(bob): got (%v, %d, %v)", liked, cnt, err)
	}
	if bm, cnt, err := svc1.Bookmark(callCtx, bob, postID); err != nil || !bm || cnt != 1 {
		t.Fatalf("MaxConns=1 Bookmark(bob): got (%v, %d, %v)", bm, cnt, err)
	}
	if _, _, err := svc1.Like(callCtx, blocked, postID); !isAppErrCode(err, model.ErrCodeBlocked) {
		t.Fatalf("MaxConns=1 Like(blocked): want BLOCKED, got %v", err)
	}
	if _, _, err := svc1.Bookmark(callCtx, blocked, postID); !isAppErrCode(err, model.ErrCodeBlocked) {
		t.Fatalf("MaxConns=1 Bookmark(blocked): want BLOCKED, got %v", err)
	}
}

func TestFlushViewsAndClearBookmarksSortedNoDeadlock(t *testing.T) {
	env := setupEngagementEnv(t)
	alice := env.createUser(t, "sort_alice")
	bob := env.createUser(t, "sort_bob")
	carol := env.createUser(t, "sort_carol")

	const numPosts = 12
	posts := make([]int64, numPosts)
	for i := 0; i < numPosts; i++ {
		posts[i] = env.createPost(t, alice, fmt.Sprintf("Post %d", i))
	}

	// Bob bookmarks posts in ascending order; Carol bookmarks them in descending order.
	for i := 0; i < numPosts; i++ {
		if _, _, err := env.svc.Bookmark(env.ctx, bob, posts[i]); err != nil {
			t.Fatalf("bob Bookmark[%d]: %v", i, err)
		}
		if _, _, err := env.svc.Bookmark(env.ctx, carol, posts[numPosts-1-i]); err != nil {
			t.Fatalf("carol Bookmark[%d]: %v", i, err)
		}
	}

	// Record views for all posts.
	for i := 0; i < 5; i++ {
		vk := fmt.Sprintf("sort_viewer_%d_%d", posts[0], i)
		for _, pid := range posts {
			env.trackDedup(pid, vk)
		}
		if _, err := env.svc.RecordViews(env.ctx, posts, vk); err != nil {
			t.Fatalf("RecordViews: %v", err)
		}
	}

	// Race FlushViews + ClearBookmarks(bob) + ClearBookmarks(carol) concurrently!
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 3)

	wg.Add(3)
	go func() {
		defer wg.Done()
		<-start
		_, err := env.svc.FlushViews(env.ctx)
		if err != nil {
			errs <- fmt.Errorf("FlushViews: %w", err)
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		if err := env.svc.ClearBookmarks(env.ctx, bob); err != nil {
			errs <- fmt.Errorf("ClearBookmarks(bob): %w", err)
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		if err := env.svc.ClearBookmarks(env.ctx, carol); err != nil {
			errs <- fmt.Errorf("ClearBookmarks(carol): %w", err)
		}
	}()
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent FlushViews/ClearBookmarks failed: %v", err)
	}

	for _, pid := range posts {
		var vc int64
		var bc int
		if err := env.db.QueryRow(env.ctx, `SELECT view_count, bookmark_count FROM posts WHERE id = $1`, pid).Scan(&vc, &bc); err != nil {
			t.Fatalf("query post %d: %v", pid, err)
		}
		if vc != 5 || bc != 0 {
			t.Fatalf("post %d counts: view_count=%d (want 5), bookmark_count=%d (want 0)", pid, vc, bc)
		}
	}

	// Ensure no stray views:flushing:* keys remain in Redis after FlushViews.
	flushingKeys, err := env.rdb.Keys(env.ctx, "views:flushing:*").Result()
	if err != nil {
		t.Fatalf("keys views:flushing:*: %v", err)
	}
	if len(flushingKeys) != 0 {
		t.Fatalf("expected 0 leaked views:flushing:* keys, found %v", flushingKeys)
	}
}

func TestEngagementLockOrderPostsBeforeLikesAndBookmarksNoDeadlock(t *testing.T) {
	env := setupEngagementEnv(t)
	alice := env.createUser(t, "dag_alice")
	bob := env.createUser(t, "dag_bob")
	carol := env.createUser(t, "dag_carol")

	// 1. Like vs concurrent tx locking posts FOR UPDATE -> likes
	t.Run("Like", func(t *testing.T) {
		postID := env.createPost(t, alice, "Like lock order test")

		txA, err := env.db.Begin(env.ctx)
		if err != nil {
			t.Fatalf("begin txA: %v", err)
		}
		defer func() { _ = txA.Rollback(env.ctx) }()

		var lockedID int64
		if err := txA.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, postID).Scan(&lockedID); err != nil {
			t.Fatalf("txA lock post: %v", err)
		}

		type likeRes struct {
			liked bool
			count int
			err   error
		}
		done := make(chan likeRes, 1)
		go func() {
			l, c, e := env.svc.Like(env.ctx, bob, postID)
			done <- likeRes{liked: l, count: c, err: e}
		}()

		// Give Like time to reach its first lock (must block on posts BEFORE touching likes).
		time.Sleep(80 * time.Millisecond)

		// Probe the exact (bob, postID) likes tuple under a savepoint: on inverted
		// likes -> posts ordering, Like would already hold an uncommitted insert on
		// (bob, postID) while blocked on posts, causing an immediate 40P01 deadlock.
		if _, err := txA.Exec(env.ctx, `SAVEPOINT probe_like`); err != nil {
			t.Fatalf("txA savepoint: %v", err)
		}
		if _, err := txA.Exec(env.ctx, `INSERT INTO likes (user_id, post_id) VALUES ($1, $2)`, bob, postID); err != nil {
			t.Fatalf("txA probe insert like (deadlock if Like touched likes before posts): %v", err)
		}
		if _, err := txA.Exec(env.ctx, `ROLLBACK TO SAVEPOINT probe_like`); err != nil {
			t.Fatalf("txA rollback savepoint: %v", err)
		}
		if err := txA.Commit(env.ctx); err != nil {
			t.Fatalf("txA commit: %v", err)
		}

		res := <-done
		if res.err != nil || !res.liked || res.count != 1 {
			t.Fatalf("Like after txA commit: got (%v, %d, %v), want (true, 1, nil)", res.liked, res.count, res.err)
		}
		var likeCount int
		if err := env.db.QueryRow(env.ctx, `SELECT like_count FROM posts WHERE id = $1`, postID).Scan(&likeCount); err != nil || likeCount != 1 {
			t.Fatalf("post like_count = %d (err=%v), want 1", likeCount, err)
		}
	})

	// 2. Unlike vs concurrent tx locking posts FOR UPDATE -> likes FOR UPDATE
	t.Run("Unlike", func(t *testing.T) {
		postID := env.createPost(t, alice, "Unlike lock order test")
		if _, _, err := env.svc.Like(env.ctx, bob, postID); err != nil {
			t.Fatalf("seed bob Like: %v", err)
		}
		if _, _, err := env.svc.Like(env.ctx, carol, postID); err != nil {
			t.Fatalf("seed carol Like: %v", err)
		}

		txA, err := env.db.Begin(env.ctx)
		if err != nil {
			t.Fatalf("begin txA: %v", err)
		}
		defer func() { _ = txA.Rollback(env.ctx) }()

		var lockedID int64
		if err := txA.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, postID).Scan(&lockedID); err != nil {
			t.Fatalf("txA lock post: %v", err)
		}

		type unlikeRes struct {
			liked bool
			count int
			err   error
		}
		done := make(chan unlikeRes, 1)
		go func() {
			l, c, e := env.svc.Unlike(env.ctx, bob, postID)
			done <- unlikeRes{liked: l, count: c, err: e}
		}()

		time.Sleep(80 * time.Millisecond)

		var uid int64
		if err := txA.QueryRow(env.ctx, `SELECT user_id FROM likes WHERE user_id = $1 AND post_id = $2 FOR UPDATE`, bob, postID).Scan(&uid); err != nil {
			t.Fatalf("txA lock likes row (deadlock if Unlike deleted likes before locking posts): %v", err)
		}
		if err := txA.Commit(env.ctx); err != nil {
			t.Fatalf("txA commit: %v", err)
		}

		res := <-done
		if res.err != nil || res.liked || res.count != 1 {
			t.Fatalf("Unlike after txA commit: got (%v, %d, %v), want (false, 1, nil)", res.liked, res.count, res.err)
		}
		var likeCount int
		if err := env.db.QueryRow(env.ctx, `SELECT like_count FROM posts WHERE id = $1`, postID).Scan(&likeCount); err != nil || likeCount != 1 {
			t.Fatalf("post like_count = %d (err=%v), want 1", likeCount, err)
		}
	})

	// 3. Bookmark vs concurrent tx locking posts FOR UPDATE -> bookmarks
	t.Run("Bookmark", func(t *testing.T) {
		postID := env.createPost(t, alice, "Bookmark lock order test")

		txA, err := env.db.Begin(env.ctx)
		if err != nil {
			t.Fatalf("begin txA: %v", err)
		}
		defer func() { _ = txA.Rollback(env.ctx) }()

		var lockedID int64
		if err := txA.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, postID).Scan(&lockedID); err != nil {
			t.Fatalf("txA lock post: %v", err)
		}

		type bmRes struct {
			bm    bool
			count int
			err   error
		}
		done := make(chan bmRes, 1)
		go func() {
			b, c, e := env.svc.Bookmark(env.ctx, bob, postID)
			done <- bmRes{bm: b, count: c, err: e}
		}()

		time.Sleep(80 * time.Millisecond)

		if _, err := txA.Exec(env.ctx, `SAVEPOINT probe_bm`); err != nil {
			t.Fatalf("txA savepoint: %v", err)
		}
		if _, err := txA.Exec(env.ctx, `INSERT INTO bookmarks (user_id, post_id) VALUES ($1, $2)`, bob, postID); err != nil {
			t.Fatalf("txA probe insert bookmark (deadlock if Bookmark touched bookmarks before posts): %v", err)
		}
		if _, err := txA.Exec(env.ctx, `ROLLBACK TO SAVEPOINT probe_bm`); err != nil {
			t.Fatalf("txA rollback savepoint: %v", err)
		}
		if err := txA.Commit(env.ctx); err != nil {
			t.Fatalf("txA commit: %v", err)
		}

		res := <-done
		if res.err != nil || !res.bm || res.count != 1 {
			t.Fatalf("Bookmark after txA commit: got (%v, %d, %v), want (true, 1, nil)", res.bm, res.count, res.err)
		}
		var bmCount int
		if err := env.db.QueryRow(env.ctx, `SELECT bookmark_count FROM posts WHERE id = $1`, postID).Scan(&bmCount); err != nil || bmCount != 1 {
			t.Fatalf("post bookmark_count = %d (err=%v), want 1", bmCount, err)
		}
	})

	// 4. Unbookmark vs concurrent tx locking posts FOR UPDATE -> bookmarks FOR UPDATE
	t.Run("Unbookmark", func(t *testing.T) {
		postID := env.createPost(t, alice, "Unbookmark lock order test")
		if _, _, err := env.svc.Bookmark(env.ctx, bob, postID); err != nil {
			t.Fatalf("seed bob Bookmark: %v", err)
		}
		if _, _, err := env.svc.Bookmark(env.ctx, carol, postID); err != nil {
			t.Fatalf("seed carol Bookmark: %v", err)
		}

		txA, err := env.db.Begin(env.ctx)
		if err != nil {
			t.Fatalf("begin txA: %v", err)
		}
		defer func() { _ = txA.Rollback(env.ctx) }()

		var lockedID int64
		if err := txA.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, postID).Scan(&lockedID); err != nil {
			t.Fatalf("txA lock post: %v", err)
		}

		type bmRes struct {
			bm    bool
			count int
			err   error
		}
		done := make(chan bmRes, 1)
		go func() {
			b, c, e := env.svc.Unbookmark(env.ctx, bob, postID)
			done <- bmRes{bm: b, count: c, err: e}
		}()

		time.Sleep(80 * time.Millisecond)

		var uid int64
		if err := txA.QueryRow(env.ctx, `SELECT user_id FROM bookmarks WHERE user_id = $1 AND post_id = $2 FOR UPDATE`, bob, postID).Scan(&uid); err != nil {
			t.Fatalf("txA lock bookmarks row (deadlock if Unbookmark deleted bookmarks before locking posts): %v", err)
		}
		if err := txA.Commit(env.ctx); err != nil {
			t.Fatalf("txA commit: %v", err)
		}

		res := <-done
		if res.err != nil || res.bm || res.count != 1 {
			t.Fatalf("Unbookmark after txA commit: got (%v, %d, %v), want (false, 1, nil)", res.bm, res.count, res.err)
		}
		var bmCount int
		if err := env.db.QueryRow(env.ctx, `SELECT bookmark_count FROM posts WHERE id = $1`, postID).Scan(&bmCount); err != nil || bmCount != 1 {
			t.Fatalf("post bookmark_count = %d (err=%v), want 1", bmCount, err)
		}
	})

	// 5. ClearBookmarks vs concurrent tx locking posts (id ASC) FOR UPDATE -> bookmarks FOR UPDATE
	t.Run("ClearBookmarks", func(t *testing.T) {
		p1 := env.createPost(t, alice, "ClearBM 1")
		p2 := env.createPost(t, alice, "ClearBM 2")
		p3 := env.createPost(t, alice, "ClearBM 3")

		for _, pid := range []int64{p3, p1, p2} {
			if _, _, err := env.svc.Bookmark(env.ctx, bob, pid); err != nil {
				t.Fatalf("bob Bookmark(%d): %v", pid, err)
			}
		}
		if _, _, err := env.svc.Bookmark(env.ctx, carol, p2); err != nil {
			t.Fatalf("carol Bookmark(p2): %v", err)
		}

		txA, err := env.db.Begin(env.ctx)
		if err != nil {
			t.Fatalf("begin txA: %v", err)
		}
		defer func() { _ = txA.Rollback(env.ctx) }()

		if _, err := txA.Exec(env.ctx, `
			SELECT id FROM posts WHERE id = ANY($1::bigint[]) ORDER BY id ASC FOR UPDATE
		`, []int64{p1, p2, p3}); err != nil {
			t.Fatalf("txA lock posts: %v", err)
		}

		done := make(chan error, 1)
		go func() {
			done <- env.svc.ClearBookmarks(env.ctx, bob)
		}()

		time.Sleep(80 * time.Millisecond)

		// Lock bob's bookmarks rows while holding posts FOR UPDATE: would deadlock if
		// ClearBookmarks deleted bookmarks before locking posts.
		if _, err := txA.Exec(env.ctx, `
			SELECT post_id FROM bookmarks WHERE user_id = $1 ORDER BY post_id ASC FOR UPDATE
		`, bob); err != nil {
			t.Fatalf("txA lock bookmarks (deadlock if ClearBookmarks mutated bookmarks before posts): %v", err)
		}
		if err := txA.Commit(env.ctx); err != nil {
			t.Fatalf("txA commit: %v", err)
		}

		if err := <-done; err != nil {
			t.Fatalf("ClearBookmarks after txA commit: %v", err)
		}

		remaining, _, _, err := env.svc.ListBookmarkPostIDs(env.ctx, bob, 0, 20)
		if err != nil || len(remaining) != 0 {
			t.Fatalf("expected 0 bookmarks for bob, got %v (err=%v)", remaining, err)
		}
		wantCounts := map[int64]int{p1: 0, p2: 1, p3: 0}
		for pid, want := range wantCounts {
			var got int
			if err := env.db.QueryRow(env.ctx, `SELECT bookmark_count FROM posts WHERE id = $1`, pid).Scan(&got); err != nil {
				t.Fatalf("query bookmark_count(%d): %v", pid, err)
			}
			if got != want {
				t.Fatalf("post %d bookmark_count = %d, want %d", pid, got, want)
			}
		}

		// Calling ClearBookmarks when 0 bookmarks exist must be a clean no-op.
		if err := env.svc.ClearBookmarks(env.ctx, bob); err != nil {
			t.Fatalf("empty ClearBookmarks: %v", err)
		}
	})

	// 6. ClearBookmarks savepoint retry catches a lower-ID bookmark inserted while waiting on higher-ID post lock
	t.Run("ClearBookmarksSavepointRetryLowerPostID", func(t *testing.T) {
		pLow := env.createPost(t, alice, "ClearBM low")
		pHigh := env.createPost(t, alice, "ClearBM high")
		if pLow >= pHigh {
			t.Fatalf("expected snowflake pLow (%d) < pHigh (%d)", pLow, pHigh)
		}

		if _, _, err := env.svc.Bookmark(env.ctx, bob, pHigh); err != nil {
			t.Fatalf("seed bob Bookmark(pHigh): %v", err)
		}

		txA, err := env.db.Begin(env.ctx)
		if err != nil {
			t.Fatalf("begin txA: %v", err)
		}
		defer func() { _ = txA.Rollback(env.ctx) }()

		var lockedID int64
		if err := txA.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, pHigh).Scan(&lockedID); err != nil {
			t.Fatalf("txA lock pHigh: %v", err)
		}

		done := make(chan error, 1)
		go func() {
			done <- env.svc.ClearBookmarks(env.ctx, bob)
		}()

		// Wait until ClearBookmarks has snapshotted [pHigh] and blocked on pHigh FOR NO KEY UPDATE.
		time.Sleep(80 * time.Millisecond)

		// Concurrently bookmark pLow (< pHigh) and commit while ClearBookmarks is blocked on pHigh.
		if bm, cnt, err := env.svc.Bookmark(env.ctx, bob, pLow); err != nil || !bm || cnt != 1 {
			t.Fatalf("concurrent Bookmark(pLow): got (%v, %d, %v)", bm, cnt, err)
		}

		if err := txA.Commit(env.ctx); err != nil {
			t.Fatalf("txA commit: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("ClearBookmarks with concurrent lower-ID bookmark: %v", err)
		}

		remaining, _, _, err := env.svc.ListBookmarkPostIDs(env.ctx, bob, 0, 20)
		if err != nil || len(remaining) != 0 {
			t.Fatalf("expected 0 bookmarks after savepoint retry, got %v (err=%v)", remaining, err)
		}
		for _, pid := range []int64{pLow, pHigh} {
			var got int
			if err := env.db.QueryRow(env.ctx, `SELECT bookmark_count FROM posts WHERE id = $1`, pid).Scan(&got); err != nil {
				t.Fatalf("query bookmark_count(%d): %v", pid, err)
			}
			if got != 0 {
				t.Fatalf("post %d bookmark_count = %d, want 0", pid, got)
			}
		}
	})
}

func isEngagementDeadlockErr(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

func waitForBlockingPeerEngagement(t *testing.T, ctx context.Context, pool *pgxpool.Pool, holderPID int32, doneCh <-chan error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-doneCh:
			t.Fatalf("expected concurrent ClearBookmarks to block on txA lock (pid=%d), but it exited early with err=%v", holderPID, err)
		default:
		}

		var blocking bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM pg_stat_activity
				WHERE pid <> $1
				  AND $1 = ANY(pg_blocking_pids(pid))
			)
		`, holderPID).Scan(&blocking)
		if err != nil {
			t.Fatalf("query pg_blocking_pids: %v", err)
		}
		if blocking {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for concurrent ClearBookmarks to block on txA (pid=%d)", holderPID)
}

func TestClearBookmarksAscendingPostIDLockOrderNoDeadlock(t *testing.T) {
	env := setupEngagementEnv(t)
	alice := env.createUser(t, "cbm_alice")
	bob := env.createUser(t, "cbm_bob")
	carol := env.createUser(t, "cbm_carol")
	dave := env.createUser(t, "cbm_dave")

	const numPosts = 30
	postsAsc := make([]int64, numPosts)
	for i := 0; i < numPosts; i++ {
		postsAsc[i] = env.createPost(t, alice, fmt.Sprintf("Reverse bookmark post %d", i+1))
	}
	for i := 1; i < numPosts; i++ {
		if postsAsc[i] <= postsAsc[i-1] {
			t.Fatalf("expected strictly ascending snowflake post IDs: postsAsc[%d]=%d <= postsAsc[%d]=%d", i, postsAsc[i], i-1, postsAsc[i-1])
		}
	}

	postsDesc := make([]int64, numPosts)
	for i := 0; i < numPosts; i++ {
		postsDesc[i] = postsAsc[numPosts-1-i]
	}

	// Carol bookmarks a subset so we also verify ClearBookmarks preserves other users' bookmark counts.
	carolPosts := map[int64]bool{
		postsAsc[0]:            true,
		postsAsc[numPosts/2]:   true,
		postsAsc[numPosts-1]:   true,
	}
	for pid := range carolPosts {
		if _, _, err := env.svc.Bookmark(env.ctx, carol, pid); err != nil {
			t.Fatalf("carol Bookmark(%d): %v", pid, err)
		}
	}

	// 1. Deterministic lock-order proof: insert dave's bookmarks in reverse post_id order (P30..P1)
	// so heap TID order opposes post_id ASC, then hold Tier 1 posts FOR KEY SHARE (compatible with
	// ClearBookmarks' FOR NO KEY UPDATE) + Tier 2 bookmarks(dave, P1) FOR NO KEY UPDATE.
	t.Run("deterministic_reverse_heap_order_vs_ascending_for_no_key_update", func(t *testing.T) {
		for _, pid := range postsDesc {
			if _, _, err := env.svc.Bookmark(env.ctx, dave, pid); err != nil {
				t.Fatalf("dave Bookmark(%d): %v", pid, err)
			}
		}
		if _, err := env.db.Exec(env.ctx, `ANALYZE bookmarks`); err != nil {
			t.Fatalf("ANALYZE bookmarks: %v", err)
		}

		txA, err := env.db.Begin(env.ctx)
		if err != nil {
			t.Fatalf("begin txA: %v", err)
		}
		defer func() { _ = txA.Rollback(env.ctx) }()

		var txAPID int32
		if err := txA.QueryRow(env.ctx, `SELECT pg_backend_pid()`).Scan(&txAPID); err != nil {
			t.Fatalf("get txA pid: %v", err)
		}

		// Tier 1: mimic power.DeleteBookmarkFolder locking posts ORDER BY id ASC FOR KEY SHARE.
		// FOR KEY SHARE is compatible with ClearBookmarks' FOR NO KEY UPDATE on posts, so
		// ClearBookmarks passes Tier 1 and reaches Tier 2 bookmarks concurrently.
		if _, err := txA.Exec(env.ctx, `
			SELECT id
			FROM posts
			WHERE id = ANY($1::bigint[])
			ORDER BY id ASC
			FOR KEY SHARE
		`, postsAsc); err != nil {
			t.Fatalf("txA lock posts FOR KEY SHARE: %v", err)
		}

		// Tier 2: txA locks only the lowest post_id bookmark (P1) FOR NO KEY UPDATE first.
		var lockedP1 int64
		if err := txA.QueryRow(env.ctx, `
			SELECT post_id
			FROM bookmarks
			WHERE user_id = $1
			  AND post_id = $2
			ORDER BY post_id ASC
			FOR NO KEY UPDATE
		`, dave, postsAsc[0]).Scan(&lockedP1); err != nil {
			t.Fatalf("txA lock lowest bookmark P1 FOR NO KEY UPDATE: %v", err)
		}

		doneCh := make(chan error, 1)
		go func() {
			doneCh <- env.svc.ClearBookmarks(env.ctx, dave)
		}()

		// Wait until ClearBookmarks blocks on txA's lock on P1.
		// Without the ascending post_id CTE fix, an unordered DELETE scanning heap TID order (P30..P1)
		// locks P30..P2 FOR UPDATE before blocking on P1, causing an immediate 40P01 deadlock below.
		waitForBlockingPeerEngagement(t, env.ctx, env.db, txAPID, doneCh)

		lockCtx, cancel := context.WithTimeout(env.ctx, 3*time.Second)
		defer cancel()
		if _, err := txA.Exec(lockCtx, `
			SELECT post_id
			FROM bookmarks
			WHERE user_id = $1
			  AND post_id = ANY($2::bigint[])
			ORDER BY post_id ASC
			FOR NO KEY UPDATE
		`, dave, postsAsc); err != nil {
			if isEngagementDeadlockErr(err) {
				t.Fatalf("txA hit SQLSTATE 40P01 deadlock against ClearBookmarks: %v", err)
			}
			t.Fatalf("txA lock bookmarks ORDER BY post_id ASC FOR NO KEY UPDATE: %v", err)
		}
		if _, err := txA.Exec(lockCtx, `
			UPDATE bookmarks
			SET folder_id = NULL
			WHERE user_id = $1
			  AND post_id = ANY($2::bigint[])
		`, dave, postsAsc); err != nil {
			t.Fatalf("txA detach bookmarks: %v", err)
		}
		if err := txA.Commit(env.ctx); err != nil {
			t.Fatalf("txA commit: %v", err)
		}

		select {
		case err := <-doneCh:
			if err != nil {
				if isEngagementDeadlockErr(err) {
					t.Fatalf("ClearBookmarks hit SQLSTATE 40P01 deadlock: %v", err)
				}
				t.Fatalf("ClearBookmarks failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for ClearBookmarks after txA commit")
		}

		remaining, _, _, err := env.svc.ListBookmarkPostIDs(env.ctx, dave, 0, 50)
		if err != nil || len(remaining) != 0 {
			t.Fatalf("expected 0 bookmarks for dave after ClearBookmarks, got %v (err=%v)", remaining, err)
		}
		for _, pid := range postsAsc {
			want := 0
			if carolPosts[pid] {
				want = 1
			}
			var got int
			if err := env.db.QueryRow(env.ctx, `SELECT bookmark_count FROM posts WHERE id = $1`, pid).Scan(&got); err != nil {
				t.Fatalf("query bookmark_count(%d): %v", pid, err)
			}
			if got != want {
				t.Fatalf("post %d bookmark_count = %d, want %d", pid, got, want)
			}
		}
	})

	// 2. Concurrent race: repeatedly insert P30..P1 in reverse order and race ClearBookmarks
	// against concurrent DeleteBookmarkFolder-style (posts FOR KEY SHARE -> bookmarks post_id ASC FOR NO KEY UPDATE).
	t.Run("concurrent_race_reverse_heap_order_vs_folder_delete_pattern", func(t *testing.T) {
		const iterations = 10
		for iter := 0; iter < iterations; iter++ {
			// Insert bob's 30 bookmarks in reverse post_id order (P30..P1) so heap TID order opposes post_id ASC.
			if _, err := env.db.Exec(env.ctx, `
				INSERT INTO bookmarks (user_id, post_id)
				SELECT $1, pid
				FROM unnest($2::bigint[]) AS pid
			`, bob, postsDesc); err != nil {
				t.Fatalf("iter %d seed reverse bookmarks: %v", iter, err)
			}
			if _, err := env.db.Exec(env.ctx, `
				UPDATE posts
				SET bookmark_count = bookmark_count + 1
				WHERE id = ANY($1::bigint[])
			`, postsAsc); err != nil {
				t.Fatalf("iter %d increment bookmark_count: %v", iter, err)
			}
			if iter == 0 {
				if _, err := env.db.Exec(env.ctx, `ANALYZE bookmarks`); err != nil {
					t.Fatalf("ANALYZE bookmarks: %v", err)
				}
			}

			start := make(chan struct{})
			var wg sync.WaitGroup
			errCh := make(chan error, 3)

			wg.Add(3)
			go func() {
				defer wg.Done()
				<-start
				if err := env.svc.ClearBookmarks(env.ctx, bob); err != nil {
					errCh <- fmt.Errorf("ClearBookmarks: %w", err)
				}
			}()

			for worker := 0; worker < 2; worker++ {
				go func(w int) {
					defer wg.Done()
					<-start
					tx, err := env.db.Begin(env.ctx)
					if err != nil {
						errCh <- fmt.Errorf("worker %d begin tx: %w", w, err)
						return
					}
					defer func() { _ = tx.Rollback(env.ctx) }()

					if _, err := tx.Exec(env.ctx, `
						SELECT id
						FROM posts
						WHERE id = ANY($1::bigint[])
						ORDER BY id ASC
						FOR KEY SHARE
					`, postsAsc); err != nil {
						errCh <- fmt.Errorf("worker %d lock posts FOR KEY SHARE: %w", w, err)
						return
					}
					if _, err := tx.Exec(env.ctx, `
						SELECT post_id
						FROM bookmarks
						WHERE user_id = $1
						  AND post_id = ANY($2::bigint[])
						ORDER BY post_id ASC
						FOR NO KEY UPDATE
					`, bob, postsAsc); err != nil {
						errCh <- fmt.Errorf("worker %d lock bookmarks FOR NO KEY UPDATE: %w", w, err)
						return
					}
					if _, err := tx.Exec(env.ctx, `
						UPDATE bookmarks
						SET folder_id = NULL
						WHERE user_id = $1
						  AND post_id = ANY($2::bigint[])
					`, bob, postsAsc); err != nil {
						errCh <- fmt.Errorf("worker %d update bookmarks folder_id: %w", w, err)
						return
					}
					if err := tx.Commit(env.ctx); err != nil {
						errCh <- fmt.Errorf("worker %d commit: %w", w, err)
					}
				}(worker)
			}

			close(start)
			wg.Wait()
			close(errCh)

			for err := range errCh {
				if isEngagementDeadlockErr(err) {
					t.Fatalf("iter %d hit SQLSTATE 40P01 deadlock: %v", iter, err)
				}
				t.Fatalf("iter %d failed: %v", iter, err)
			}

			remaining, _, _, err := env.svc.ListBookmarkPostIDs(env.ctx, bob, 0, 50)
			if err != nil || len(remaining) != 0 {
				t.Fatalf("iter %d expected 0 bookmarks for bob, got %v (err=%v)", iter, remaining, err)
			}
			for _, pid := range postsAsc {
				want := 0
				if carolPosts[pid] {
					want = 1
				}
				var got int
				if err := env.db.QueryRow(env.ctx, `SELECT bookmark_count FROM posts WHERE id = $1`, pid).Scan(&got); err != nil {
					t.Fatalf("iter %d query bookmark_count(%d): %v", iter, pid, err)
				}
				if got != want {
					t.Fatalf("iter %d post %d bookmark_count = %d, want %d", iter, pid, got, want)
				}
			}
		}
	})
}


