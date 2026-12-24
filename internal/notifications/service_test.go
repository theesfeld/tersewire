package notifications

import (
	"context"
	"encoding/json"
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

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
)

const (
	defaultTestDBURL    = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	defaultTestRedisURL = "redis://localhost:6379/0"
)

func testDatabaseURL() string {
	if v := strings.TrimSpace(os.Getenv("DATABASE_URL")); v != "" {
		return v
	}
	return defaultTestDBURL
}

func testRedisURL() string {
	if v := strings.TrimSpace(os.Getenv("REDIS_URL")); v != "" {
		return v
	}
	return defaultTestRedisURL
}

type stubUserBatcher struct {
	calls atomic.Int32
	users map[int64]*model.User
}

func (s *stubUserBatcher) BatchGetByIDs(_ context.Context, ids []int64) (map[int64]*model.User, error) {
	s.calls.Add(1)
	out := make(map[int64]*model.User, len(ids))
	for _, id := range ids {
		if u, ok := s.users[id]; ok {
			out[id] = u
		}
	}
	return out, nil
}

type stubPostHydrator struct {
	calls atomic.Int32
	posts map[int64]*model.Post
}

func (s *stubPostHydrator) HydratePosts(_ context.Context, postIDs []int64, _ *int64) (map[int64]*model.Post, error) {
	s.calls.Add(1)
	out := make(map[int64]*model.Post, len(postIDs))
	for _, id := range postIDs {
		if p, ok := s.posts[id]; ok {
			out[id] = p
		}
	}
	return out, nil
}

type stubBlockMuteChecker struct {
	mu       sync.RWMutex
	excluded map[int64]map[int64]struct{}
}

func newStubBlockMuteChecker() *stubBlockMuteChecker {
	return &stubBlockMuteChecker{
		excluded: make(map[int64]map[int64]struct{}),
	}
}

func (s *stubBlockMuteChecker) Exclude(viewerID, actorID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.excluded[viewerID] == nil {
		s.excluded[viewerID] = make(map[int64]struct{})
	}
	s.excluded[viewerID][actorID] = struct{}{}
}

func (s *stubBlockMuteChecker) GetExcludedAuthorIDs(_ context.Context, viewerID int64) (map[int64]struct{}, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	src := s.excluded[viewerID]
	out := make(map[int64]struct{}, len(src))
	for k := range src {
		out[k] = struct{}{}
	}
	return out, nil
}

func setupNotifTest(t *testing.T) (*Service, *pgxpool.Pool, *redis.Client, *snowflake.Generator) {
	t.Helper()
	ctx := context.Background()

	pool, err := storage.NewPostgresPool(ctx, testDatabaseURL())
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := storage.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	rdb, err := storage.NewRedisClient(ctx, testRedisURL())
	if err != nil {
		t.Fatalf("connect redis: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })

	sf, err := snowflake.New(1, 3)
	if err != nil {
		t.Fatalf("new snowflake: %v", err)
	}

	svc := New(pool, rdb, sf)
	return svc, pool, rdb, sf
}

func insertNotifTestUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sf *snowflake.Generator) *model.User {
	t.Helper()
	id := sf.MustNextID()
	handle := fmt.Sprintf("ntest_%d", id%100000000)
	_, err := pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name)
		VALUES ($1, $2, $3, $4, 'not-a-real-hash', $5)
	`, id, handle, strings.ToLower(handle), handle+"@test.local", "User "+handle)
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	return &model.User{
		ID:          id,
		Handle:      handle,
		DisplayName: "User " + handle,
	}
}

func insertNotifTestPost(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sf *snowflake.Generator, authorID int64, body string) *model.Post {
	t.Helper()
	id := sf.MustNextID()
	_, err := pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id)
		VALUES ($1, $2, $3, $1)
	`, id, authorID, body)
	if err != nil {
		t.Fatalf("insert test post: %v", err)
	}
	return &model.Post{
		ID:             id,
		AuthorID:       authorID,
		Body:           body,
		ConversationID: id,
	}
}

func TestNotifyPublishesSSEAndSkipsSelfOrBlocked(t *testing.T) {
	svc, pool, rdb, sf := setupNotifTest(t)
	ctx := context.Background()

	recipient := insertNotifTestUser(t, ctx, pool, sf)
	actor := insertNotifTestUser(t, ctx, pool, sf)
	blocked := insertNotifTestUser(t, ctx, pool, sf)
	post := insertNotifTestPost(t, ctx, pool, sf, actor.ID, "hello @recipient")

	blocker := newStubBlockMuteChecker()
	blocker.Exclude(recipient.ID, blocked.ID)
	svc.SetBlockMuteChecker(blocker)

	// Subscribe to recipient's SSE Redis Pub/Sub channel before triggering Notify.
	channel := fmt.Sprintf("sse:user:%d", recipient.ID)
	pubsub := rdb.Subscribe(ctx, channel)
	t.Cleanup(func() { _ = pubsub.Close() })
	if _, err := pubsub.Receive(ctx); err != nil {
		t.Fatalf("subscribe %s: %v", channel, err)
	}

	// Self-notification should be skipped cleanly.
	if err := svc.Notify(ctx, recipient.ID, recipient.ID, string(model.NotificationLike), &post.ID); err != nil {
		t.Fatalf("self notify returned err: %v", err)
	}

	// Blocked actor notification should be skipped cleanly.
	if err := svc.Notify(ctx, recipient.ID, blocked.ID, string(model.NotificationFollow), nil); err != nil {
		t.Fatalf("blocked notify returned err: %v", err)
	}

	// Invalid type should return 422 validation error.
	err := svc.Notify(ctx, recipient.ID, actor.ID, "UNKNOWN_TYPE", nil)
	var appErr *model.AppError
	if !errors.As(err, &appErr) || appErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 AppError for invalid type, got %v", err)
	}

	// Valid notification should persist and publish to Redis Pub/Sub.
	if err := svc.Notify(ctx, recipient.ID, actor.ID, string(model.NotificationReply), &post.ID); err != nil {
		t.Fatalf("Notify REPLY failed: %v", err)
	}

	select {
	case msg := <-pubsub.Channel():
		var ev model.TimelineEvent
		if err := json.Unmarshal([]byte(msg.Payload), &ev); err != nil {
			t.Fatalf("unmarshal TimelineEvent: %v", err)
		}
		if ev.Type != model.EventNotification {
			t.Fatalf("event type = %q, want %q", ev.Type, model.EventNotification)
		}
		if ev.NotificationID == nil || *ev.NotificationID <= 0 {
			t.Fatalf("expected positive notification_id, got %v", ev.NotificationID)
		}
		if ev.AuthorID == nil || *ev.AuthorID != actor.ID {
			t.Fatalf("author_id = %v, want %d", ev.AuthorID, actor.ID)
		}
		if ev.PostID == nil || *ev.PostID != post.ID {
			t.Fatalf("post_id = %v, want %d", ev.PostID, post.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for SSE event on %s", channel)
	}

	unread, err := svc.UnreadCount(ctx, recipient.ID)
	if err != nil {
		t.Fatalf("UnreadCount: %v", err)
	}
	if unread != 1 {
		t.Fatalf("UnreadCount = %d, want 1", unread)
	}
}

func TestListFilterPaginationBatchHydrationAndReadState(t *testing.T) {
	svc, pool, _, sf := setupNotifTest(t)
	ctx := context.Background()

	recipient := insertNotifTestUser(t, ctx, pool, sf)
	actor1 := insertNotifTestUser(t, ctx, pool, sf)
	actor2 := insertNotifTestUser(t, ctx, pool, sf)
	post1 := insertNotifTestPost(t, ctx, pool, sf, actor1.ID, "first post")
	post2 := insertNotifTestPost(t, ctx, pool, sf, actor2.ID, "second post")

	userBatcher := &stubUserBatcher{
		users: map[int64]*model.User{
			actor1.ID: actor1,
			actor2.ID: actor2,
		},
	}
	postHydrator := &stubPostHydrator{
		posts: map[int64]*model.Post{
			post1.ID: post1,
			post2.ID: post2,
		},
	}
	blocker := newStubBlockMuteChecker()
	svc.SetDependencies(userBatcher, postHydrator, blocker)

	// Insert 6 chronological notifications covering all 6 types.
	seq := []struct {
		actorID int64
		nType   model.NotificationType
		postID  *int64
	}{
		{actor1.ID, model.NotificationFollow, nil},
		{actor2.ID, model.NotificationLike, &post1.ID},
		{actor1.ID, model.NotificationMention, &post1.ID},
		{actor2.ID, model.NotificationRepost, &post2.ID},
		{actor1.ID, model.NotificationReply, &post2.ID},
		{actor2.ID, model.NotificationQuote, &post2.ID},
	}
	for _, s := range seq {
		if err := svc.Notify(ctx, recipient.ID, s.actorID, string(s.nType), s.postID); err != nil {
			t.Fatalf("Notify %s: %v", s.nType, err)
		}
	}

	// Paginate all notifications with limit=2 (3 pages total, strictly reverse-chronological).
	page1, err := svc.List(ctx, recipient.ID, "all", 0, 2)
	if err != nil {
		t.Fatalf("List page1: %v", err)
	}
	if len(page1.Items) != 2 || !page1.HasMore || page1.NextCursor == "" {
		t.Fatalf("unexpected page1: len=%d hasMore=%v next=%q", len(page1.Items), page1.HasMore, page1.NextCursor)
	}
	if page1.Items[0].Type != model.NotificationQuote || page1.Items[1].Type != model.NotificationReply {
		t.Fatalf("unexpected page1 types: %s, %s", page1.Items[0].Type, page1.Items[1].Type)
	}
	if page1.Items[0].Actor == nil || page1.Items[0].Actor.ID != actor2.ID {
		t.Fatalf("expected hydrated actor2, got %+v", page1.Items[0].Actor)
	}
	if page1.Items[0].Post == nil || page1.Items[0].Post.ID != post2.ID {
		t.Fatalf("expected hydrated post2, got %+v", page1.Items[0].Post)
	}
	// Verify single batch call per List (ZERO N+1).
	if userBatcher.calls.Load() != 1 || postHydrator.calls.Load() != 1 {
		t.Fatalf("expected 1 batch call each, got users=%d posts=%d", userBatcher.calls.Load(), postHydrator.calls.Load())
	}

	cursor1, err := snowflake.ParseID(page1.NextCursor)
	if err != nil {
		t.Fatalf("parse cursor1: %v", err)
	}
	page2, err := svc.List(ctx, recipient.ID, "all", cursor1, 2)
	if err != nil {
		t.Fatalf("List page2: %v", err)
	}
	if len(page2.Items) != 2 || !page2.HasMore {
		t.Fatalf("unexpected page2: len=%d hasMore=%v", len(page2.Items), page2.HasMore)
	}
	if page2.Items[0].Type != model.NotificationRepost || page2.Items[1].Type != model.NotificationMention {
		t.Fatalf("unexpected page2 types: %s, %s", page2.Items[0].Type, page2.Items[1].Type)
	}

	cursor2, err := snowflake.ParseID(page2.NextCursor)
	if err != nil {
		t.Fatalf("parse cursor2: %v", err)
	}
	page3, err := svc.List(ctx, recipient.ID, "all", cursor2, 2)
	if err != nil {
		t.Fatalf("List page3: %v", err)
	}
	if len(page3.Items) != 2 || page3.HasMore || page3.NextCursor != "" {
		t.Fatalf("unexpected page3: len=%d hasMore=%v next=%q", len(page3.Items), page3.HasMore, page3.NextCursor)
	}
	if page3.Items[0].Type != model.NotificationLike || page3.Items[1].Type != model.NotificationFollow {
		t.Fatalf("unexpected page3 types: %s, %s", page3.Items[0].Type, page3.Items[1].Type)
	}
	if page3.Items[1].Post != nil {
		t.Fatalf("FOLLOW notification should have nil Post, got %+v", page3.Items[1].Post)
	}

	// Mentions filter returns ONLY REPLY and MENTION in reverse-chronological order.
	mentions, err := svc.List(ctx, recipient.ID, "mentions", 0, 20)
	if err != nil {
		t.Fatalf("List mentions: %v", err)
	}
	if len(mentions.Items) != 2 {
		t.Fatalf("mentions len = %d, want 2", len(mentions.Items))
	}
	if mentions.Items[0].Type != model.NotificationReply || mentions.Items[1].Type != model.NotificationMention {
		t.Fatalf("unexpected mentions order/types: %+v", mentions.Items)
	}

	// Invalid filter returns 422.
	if _, err := svc.List(ctx, recipient.ID, "bogus", 0, 10); err == nil {
		t.Fatalf("expected error for invalid filter")
	}

	// MarkReadUpTo marks older notifications read and leaves newer ones unread.
	allBefore, err := svc.List(ctx, recipient.ID, "all", 0, 20)
	if err != nil {
		t.Fatalf("List all: %v", err)
	}
	// Items are sorted newest-first: [0]=newest .. [5]=oldest.
	// Mark up to index 3 (marks indices 3, 4, 5 read -> 3 unread remaining).
	if err := svc.MarkReadUpTo(ctx, recipient.ID, allBefore.Items[3].ID); err != nil {
		t.Fatalf("MarkReadUpTo: %v", err)
	}
	unread, err := svc.UnreadCount(ctx, recipient.ID)
	if err != nil {
		t.Fatalf("UnreadCount after MarkReadUpTo: %v", err)
	}
	if unread != 3 {
		t.Fatalf("UnreadCount = %d, want 3", unread)
	}

	// Post-hoc mute/block of actor2 hides actor2's notifications from both List and UnreadCount.
	// Remaining unread notifications are: [0] QUOTE (actor2), [1] REPLY (actor1), [2] REPOST (actor2).
	// Excluding actor2 leaves 1 unread (REPLY from actor1) and 3 total visible items from actor1.
	blocker.Exclude(recipient.ID, actor2.ID)
	unreadFiltered, err := svc.UnreadCount(ctx, recipient.ID)
	if err != nil {
		t.Fatalf("UnreadCount filtered: %v", err)
	}
	if unreadFiltered != 1 {
		t.Fatalf("filtered UnreadCount = %d, want 1", unreadFiltered)
	}
	visible, err := svc.List(ctx, recipient.ID, "all", 0, 20)
	if err != nil {
		t.Fatalf("List filtered: %v", err)
	}
	if len(visible.Items) != 3 {
		t.Fatalf("filtered list len = %d, want 3", len(visible.Items))
	}
	for _, item := range visible.Items {
		if item.Actor != nil && item.Actor.ID == actor2.ID {
			t.Fatalf("excluded actor2 leaked into notification list")
		}
	}

	// MarkAllRead clears remaining unread notifications.
	if err := svc.MarkAllRead(ctx, recipient.ID); err != nil {
		t.Fatalf("MarkAllRead: %v", err)
	}
	unreadAfterAll, err := svc.UnreadCount(ctx, recipient.ID)
	if err != nil {
		t.Fatalf("UnreadCount after MarkAllRead: %v", err)
	}
	if unreadAfterAll != 0 {
		t.Fatalf("UnreadCount = %d, want 0", unreadAfterAll)
	}
}

func TestNotifyConcurrent(t *testing.T) {
	svc, pool, _, sf := setupNotifTest(t)
	ctx := context.Background()

	recipient := insertNotifTestUser(t, ctx, pool, sf)
	actor := insertNotifTestUser(t, ctx, pool, sf)

	const n = 20
	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := svc.Notify(ctx, recipient.ID, actor.ID, string(model.NotificationFollow), nil); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent Notify failed: %v", err)
	}

	unread, err := svc.UnreadCount(ctx, recipient.ID)
	if err != nil {
		t.Fatalf("UnreadCount: %v", err)
	}
	if unread != n {
		t.Fatalf("UnreadCount = %d, want %d", unread, n)
	}
}

func TestNotifyFollowRequestType(t *testing.T) {
	svc, pool, _, sf := setupNotifTest(t)
	ctx := context.Background()

	recipient := insertNotifTestUser(t, ctx, pool, sf)
	requester := insertNotifTestUser(t, ctx, pool, sf)

	if err := svc.Notify(ctx, recipient.ID, requester.ID, string(model.NotificationFollowRequest), nil); err != nil {
		t.Fatalf("Notify FOLLOW_REQUEST failed: %v", err)
	}

	page, err := svc.List(ctx, recipient.ID, "all", 0, 10)
	if err != nil {
		t.Fatalf("List notifications: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].Type != model.NotificationFollowRequest {
		t.Fatalf("expected 1 FOLLOW_REQUEST notification, got %+v", page.Items)
	}
}

func waitForBlockingPeer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, holderPID int32, doneCh <-chan error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-doneCh:
			t.Fatalf("expected concurrent Notify to block on tx1 lock (pid=%d), but it exited early with err=%v", holderPID, err)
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
	t.Fatalf("timed out waiting for concurrent Notify to block on tx1 (pid=%d)", holderPID)
}

func TestNotifyLockOrder_PostsBeforeUsersAndUsersAsc(t *testing.T) {
	svc, pool, _, sf := setupNotifTest(t)
	ctx := context.Background()

	t.Run("posts_before_users_id_asc", func(t *testing.T) {
		u1 := insertNotifTestUser(t, ctx, pool, sf)
		u2 := insertNotifTestUser(t, ctx, pool, sf)
		lowUser, highUser := u1, u2
		if lowUser.ID > highUser.ID {
			lowUser, highUser = highUser, lowUser
		}
		post := insertNotifTestPost(t, ctx, pool, sf, lowUser.ID, "lock order test post")

		tx1, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer func() { _ = tx1.Rollback(ctx) }()

		var tx1PID int32
		if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&tx1PID); err != nil {
			t.Fatalf("get tx1 pid: %v", err)
		}

		// Tier 1: tx1 holds posts(post.ID) FOR UPDATE first.
		var lockedPostID int64
		if err := tx1.QueryRow(ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, post.ID).Scan(&lockedPostID); err != nil {
			t.Fatalf("tx1 lock post FOR UPDATE: %v", err)
		}

		// Launch Notify with recipientID (highUser) > actorID (lowUser) and non-nil postID.
		// Without the fix, PG FK triggers would lock users(high) -> users(low) BEFORE blocking on posts(post.ID),
		// causing an immediate deadlock when tx1 subsequently locks users FOR UPDATE.
		notifyDone := make(chan error, 1)
		go func() {
			notifyDone <- svc.Notify(ctx, highUser.ID, lowUser.ID, string(model.NotificationLike), &post.ID)
		}()

		waitForBlockingPeer(t, ctx, pool, tx1PID, notifyDone)

		// Tier 5: tx1 acquires users (id ASC) FOR UPDATE while Notify is blocked on Tier 1 (posts).
		lockCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		rows, err := tx1.Query(lockCtx, `
			SELECT id FROM users
			WHERE id = ANY($1::bigint[])
			ORDER BY id ASC
			FOR UPDATE
		`, []int64{lowUser.ID, highUser.ID})
		if err != nil {
			t.Fatalf("tx1 lock users FOR UPDATE deadlocked/failed: %v", err)
		}
		lockedCount := 0
		for rows.Next() {
			var id int64
			if scanErr := rows.Scan(&id); scanErr != nil {
				rows.Close()
				t.Fatalf("scan locked user: %v", scanErr)
			}
			lockedCount++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate locked users: %v", err)
		}
		if lockedCount != 2 {
			t.Fatalf("expected 2 locked users, got %d", lockedCount)
		}

		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit tx1: %v", err)
		}

		select {
		case err := <-notifyDone:
			if err != nil {
				t.Fatalf("Notify failed after tx1 commit: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for Notify to finish after tx1 commit")
		}

		unread, err := svc.UnreadCount(ctx, highUser.ID)
		if err != nil {
			t.Fatalf("UnreadCount: %v", err)
		}
		if unread != 1 {
			t.Fatalf("UnreadCount = %d, want 1", unread)
		}
	})

	t.Run("users_id_asc_without_post", func(t *testing.T) {
		u1 := insertNotifTestUser(t, ctx, pool, sf)
		u2 := insertNotifTestUser(t, ctx, pool, sf)
		lowUser, highUser := u1, u2
		if lowUser.ID > highUser.ID {
			lowUser, highUser = highUser, lowUser
		}

		tx1, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer func() { _ = tx1.Rollback(ctx) }()

		var tx1PID int32
		if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&tx1PID); err != nil {
			t.Fatalf("get tx1 pid: %v", err)
		}

		// tx1 holds users(lowUser.ID) FOR UPDATE first.
		var lockedID int64
		if err := tx1.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, lowUser.ID).Scan(&lockedID); err != nil {
			t.Fatalf("tx1 lock lowUser FOR UPDATE: %v", err)
		}

		// Notify with recipientID=highUser > actorID=lowUser and postID=nil must lock lowUser before highUser.
		notifyDone := make(chan error, 1)
		go func() {
			notifyDone <- svc.Notify(ctx, highUser.ID, lowUser.ID, string(model.NotificationFollow), nil)
		}()

		waitForBlockingPeer(t, ctx, pool, tx1PID, notifyDone)

		// Now tx1 locks users(highUser.ID) FOR UPDATE; this deadlocks if Notify locked highUser first.
		lockCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := tx1.QueryRow(lockCtx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, highUser.ID).Scan(&lockedID); err != nil {
			t.Fatalf("tx1 lock highUser FOR UPDATE deadlocked/failed: %v", err)
		}

		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit tx1: %v", err)
		}

		select {
		case err := <-notifyDone:
			if err != nil {
				t.Fatalf("Notify failed after tx1 commit: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for Notify to finish after tx1 commit")
		}

		unread, err := svc.UnreadCount(ctx, highUser.ID)
		if err != nil {
			t.Fatalf("UnreadCount: %v", err)
		}
		if unread != 1 {
			t.Fatalf("UnreadCount = %d, want 1", unread)
		}
	})

	t.Run("deleted_post_or_user_returns_nil_cleanly", func(t *testing.T) {
		recipient := insertNotifTestUser(t, ctx, pool, sf)
		actor := insertNotifTestUser(t, ctx, pool, sf)
		missingPostID := sf.MustNextID()
		missingUserID := sf.MustNextID()

		if err := svc.Notify(ctx, recipient.ID, actor.ID, string(model.NotificationLike), &missingPostID); err != nil {
			t.Fatalf("Notify for missing post returned err: %v", err)
		}
		if err := svc.Notify(ctx, missingUserID, actor.ID, string(model.NotificationFollow), nil); err != nil {
			t.Fatalf("Notify for missing recipient returned err: %v", err)
		}
		if err := svc.Notify(ctx, recipient.ID, missingUserID, string(model.NotificationFollow), nil); err != nil {
			t.Fatalf("Notify for missing actor returned err: %v", err)
		}

		// Concurrent deletion of the target post while Notify waits on posts FOR KEY SHARE.
		post := insertNotifTestPost(t, ctx, pool, sf, actor.ID, "ephemeral post")
		tx1, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer func() { _ = tx1.Rollback(ctx) }()

		var tx1PID int32
		if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&tx1PID); err != nil {
			t.Fatalf("get tx1 pid: %v", err)
		}
		var lockedPostID int64
		if err := tx1.QueryRow(ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, post.ID).Scan(&lockedPostID); err != nil {
			t.Fatalf("tx1 lock post: %v", err)
		}

		notifyDone := make(chan error, 1)
		go func() {
			notifyDone <- svc.Notify(ctx, recipient.ID, actor.ID, string(model.NotificationLike), &post.ID)
		}()

		waitForBlockingPeer(t, ctx, pool, tx1PID, notifyDone)

		if _, err := tx1.Exec(ctx, `DELETE FROM posts WHERE id = $1`, post.ID); err != nil {
			t.Fatalf("delete post in tx1: %v", err)
		}
		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit delete post tx1: %v", err)
		}

		select {
		case err := <-notifyDone:
			if err != nil {
				t.Fatalf("Notify on concurrently deleted post returned err: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for Notify after post deletion")
		}

		unread, err := svc.UnreadCount(ctx, recipient.ID)
		if err != nil {
			t.Fatalf("UnreadCount: %v", err)
		}
		if unread != 0 {
			t.Fatalf("UnreadCount = %d, want 0", unread)
		}
	})
}

func isDeadlockErr(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

func seedUnreadNotifications(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sf *snowflake.Generator, recipientID, actorID int64, n int) []int64 {
	t.Helper()
	ids := make([]int64, n)
	for i := 0; i < n; i++ {
		ids[i] = sf.MustNextID()
	}
	_, err := pool.Exec(ctx, `
		INSERT INTO notifications (id, recipient_id, actor_id, type)
		SELECT id, $2, $3, 'FOLLOW'
		FROM unnest($1::bigint[]) AS id
	`, ids, recipientID, actorID)
	if err != nil {
		t.Fatalf("seed %d unread notifications: %v", n, err)
	}
	return ids
}

func TestMarkReadAscendingLockOrderNoDeadlock(t *testing.T) {
	svc, pool, _, sf := setupNotifTest(t)
	ctx := context.Background()

	// Seed noise notifications for a separate user and ANALYZE notifications so the
	// planner selects idx_notifications_recipient_unread (recipient_id, id DESC) rather
	// than a sequential scan.
	noiseRecipient := insertNotifTestUser(t, ctx, pool, sf)
	noiseActor := insertNotifTestUser(t, ctx, pool, sf)
	seedUnreadNotifications(t, ctx, pool, sf, noiseRecipient.ID, noiseActor.ID, 250)
	if _, err := pool.Exec(ctx, `ANALYZE notifications`); err != nil {
		t.Fatalf("ANALYZE notifications: %v", err)
	}

	t.Run("MarkAllRead_deterministic_ascending_lock_order", func(t *testing.T) {
		recipient := insertNotifTestUser(t, ctx, pool, sf)
		actor := insertNotifTestUser(t, ctx, pool, sf)

		const total = 50
		ids := seedUnreadNotifications(t, ctx, pool, sf, recipient.ID, actor.ID, total)
		if _, err := pool.Exec(ctx, `ANALYZE notifications`); err != nil {
			t.Fatalf("ANALYZE notifications: %v", err)
		}

		tx1, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer func() { _ = tx1.Rollback(ctx) }()

		var tx1PID int32
		if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&tx1PID); err != nil {
			t.Fatalf("get tx1 pid: %v", err)
		}

		// tx1 holds the lowest-ID unread notification FOR UPDATE first (ascending order start).
		var lockedLow int64
		if err := tx1.QueryRow(ctx, `
			SELECT id FROM notifications
			WHERE id = $1
			ORDER BY id ASC
			FOR UPDATE
		`, ids[0]).Scan(&lockedLow); err != nil {
			t.Fatalf("tx1 lock lowest notification: %v", err)
		}

		doneCh := make(chan error, 1)
		go func() {
			doneCh <- svc.MarkAllRead(ctx, recipient.ID)
		}()

		// Wait until MarkAllRead blocks on tx1's lock on ids[0].
		// Without the ascending PK CTE fix, scanning idx_notifications_recipient_unread DESC
		// locks ids[49..1] BEFORE blocking on ids[0], causing a deterministic 40P01 deadlock below.
		waitForBlockingPeer(t, ctx, pool, tx1PID, doneCh)

		// Delete ids[0] and ids[25..49] (26 rows) in ascending PK order, matching cleanNotificationsTx.
		toDelete := make([]int64, 0, 1+(total-25))
		toDelete = append(toDelete, ids[0])
		toDelete = append(toDelete, ids[25:]...)

		lockCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if _, err := tx1.Exec(lockCtx, `
			SELECT id
			FROM notifications
			WHERE recipient_id = $1
			  AND id = ANY($2::bigint[])
			ORDER BY id ASC
			FOR UPDATE
		`, recipient.ID, toDelete); err != nil {
			if isDeadlockErr(err) {
				t.Fatalf("tx1 hit SQLSTATE 40P01 deadlock against MarkAllRead: %v", err)
			}
			t.Fatalf("tx1 ascending lock notifications: %v", err)
		}
		if _, err := tx1.Exec(lockCtx, `
			DELETE FROM notifications
			WHERE recipient_id = $1
			  AND id = ANY($2::bigint[])
		`, recipient.ID, toDelete); err != nil {
			t.Fatalf("tx1 delete notifications: %v", err)
		}
		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit tx1: %v", err)
		}

		select {
		case err := <-doneCh:
			if err != nil {
				if isDeadlockErr(err) {
					t.Fatalf("MarkAllRead hit SQLSTATE 40P01 deadlock: %v", err)
				}
				t.Fatalf("MarkAllRead failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for MarkAllRead after tx1 commit")
		}

		unread, err := svc.UnreadCount(ctx, recipient.ID)
		if err != nil {
			t.Fatalf("UnreadCount: %v", err)
		}
		if unread != 0 {
			t.Fatalf("UnreadCount = %d, want 0", unread)
		}

		var remaining int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM notifications WHERE recipient_id = $1`, recipient.ID).Scan(&remaining); err != nil {
			t.Fatalf("count remaining notifications: %v", err)
		}
		wantRemaining := total - len(toDelete)
		if remaining != wantRemaining {
			t.Fatalf("remaining notifications = %d, want %d", remaining, wantRemaining)
		}
	})

	t.Run("MarkReadUpTo_deterministic_ascending_lock_order", func(t *testing.T) {
		recipient := insertNotifTestUser(t, ctx, pool, sf)
		actor := insertNotifTestUser(t, ctx, pool, sf)

		const total = 50
		ids := seedUnreadNotifications(t, ctx, pool, sf, recipient.ID, actor.ID, total)
		if _, err := pool.Exec(ctx, `ANALYZE notifications`); err != nil {
			t.Fatalf("ANALYZE notifications: %v", err)
		}

		// MarkReadUpTo covers ids[0..39]; ids[40..49] must remain unread (10 unread).
		upToID := ids[39]

		tx1, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer func() { _ = tx1.Rollback(ctx) }()

		var tx1PID int32
		if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&tx1PID); err != nil {
			t.Fatalf("get tx1 pid: %v", err)
		}

		var lockedLow int64
		if err := tx1.QueryRow(ctx, `
			SELECT id FROM notifications
			WHERE id = $1
			ORDER BY id ASC
			FOR UPDATE
		`, ids[0]).Scan(&lockedLow); err != nil {
			t.Fatalf("tx1 lock lowest notification: %v", err)
		}

		doneCh := make(chan error, 1)
		go func() {
			doneCh <- svc.MarkReadUpTo(ctx, recipient.ID, upToID)
		}()

		waitForBlockingPeer(t, ctx, pool, tx1PID, doneCh)

		// Lock and delete ids[0] and ids[20..39] (21 rows) in ascending PK order.
		toDelete := make([]int64, 0, 21)
		toDelete = append(toDelete, ids[0])
		toDelete = append(toDelete, ids[20:40]...)

		lockCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if _, err := tx1.Exec(lockCtx, `
			SELECT id
			FROM notifications
			WHERE recipient_id = $1
			  AND id = ANY($2::bigint[])
			ORDER BY id ASC
			FOR UPDATE
		`, recipient.ID, toDelete); err != nil {
			if isDeadlockErr(err) {
				t.Fatalf("tx1 hit SQLSTATE 40P01 deadlock against MarkReadUpTo: %v", err)
			}
			t.Fatalf("tx1 ascending lock notifications: %v", err)
		}
		if _, err := tx1.Exec(lockCtx, `
			DELETE FROM notifications
			WHERE recipient_id = $1
			  AND id = ANY($2::bigint[])
		`, recipient.ID, toDelete); err != nil {
			t.Fatalf("tx1 delete notifications: %v", err)
		}
		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit tx1: %v", err)
		}

		select {
		case err := <-doneCh:
			if err != nil {
				if isDeadlockErr(err) {
					t.Fatalf("MarkReadUpTo hit SQLSTATE 40P01 deadlock: %v", err)
				}
				t.Fatalf("MarkReadUpTo failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for MarkReadUpTo after tx1 commit")
		}

		unread, err := svc.UnreadCount(ctx, recipient.ID)
		if err != nil {
			t.Fatalf("UnreadCount: %v", err)
		}
		if unread != 10 {
			t.Fatalf("UnreadCount = %d, want 10", unread)
		}

		var remaining, readCount int
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*), COUNT(*) FILTER (WHERE read_at IS NOT NULL)
			FROM notifications
			WHERE recipient_id = $1
		`, recipient.ID).Scan(&remaining, &readCount); err != nil {
			t.Fatalf("count remaining/read notifications: %v", err)
		}
		if remaining != total-len(toDelete) || readCount != 19 {
			t.Fatalf("remaining=%d read=%d, want remaining=%d read=19", remaining, readCount, total-len(toDelete))
		}
	})

	t.Run("concurrent_race_cleanNotificationsTx_vs_MarkAllRead_and_MarkReadUpTo", func(t *testing.T) {
		recipient := insertNotifTestUser(t, ctx, pool, sf)
		actorDelete := insertNotifTestUser(t, ctx, pool, sf)
		actorKeep := insertNotifTestUser(t, ctx, pool, sf)

		const iterations = 10
		const perIter = 40
		for iter := 0; iter < iterations; iter++ {
			if _, err := pool.Exec(ctx, `DELETE FROM notifications WHERE recipient_id = $1`, recipient.ID); err != nil {
				t.Fatalf("iter %d clear notifications: %v", iter, err)
			}

			ids := make([]int64, perIter)
			actors := make([]int64, perIter)
			for i := 0; i < perIter; i++ {
				ids[i] = sf.MustNextID()
				if i%2 == 0 {
					actors[i] = actorDelete.ID
				} else {
					actors[i] = actorKeep.ID
				}
			}
			if _, err := pool.Exec(ctx, `
				INSERT INTO notifications (id, recipient_id, actor_id, type)
				SELECT u.id, $2, u.actor_id, 'FOLLOW'
				FROM unnest($1::bigint[], $3::bigint[]) AS u(id, actor_id)
			`, ids, recipient.ID, actors); err != nil {
				t.Fatalf("iter %d seed notifications: %v", iter, err)
			}
			if iter == 0 {
				if _, err := pool.Exec(ctx, `ANALYZE notifications`); err != nil {
					t.Fatalf("ANALYZE notifications: %v", err)
				}
			}

			useUpTo := iter%2 == 1
			upToID := ids[29] // ids[30..39] have 5 actorKeep rows (odd indices 31,33,35,37,39)

			start := make(chan struct{})
			var wg sync.WaitGroup
			errCh := make(chan error, 2)

			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				tx, err := pool.Begin(ctx)
				if err != nil {
					errCh <- fmt.Errorf("begin clean tx: %w", err)
					return
				}
				defer func() { _ = tx.Rollback(ctx) }()

				if _, err := tx.Exec(ctx, `
					SELECT id
					FROM notifications
					WHERE recipient_id = $1
					  AND actor_id = $2
					ORDER BY id ASC
					FOR UPDATE
				`, recipient.ID, actorDelete.ID); err != nil {
					errCh <- fmt.Errorf("clean lock: %w", err)
					return
				}
				if _, err := tx.Exec(ctx, `
					DELETE FROM notifications
					WHERE recipient_id = $1
					  AND actor_id = $2
				`, recipient.ID, actorDelete.ID); err != nil {
					errCh <- fmt.Errorf("clean delete: %w", err)
					return
				}
				if err := tx.Commit(ctx); err != nil {
					errCh <- fmt.Errorf("clean commit: %w", err)
				}
			}()

			go func() {
				defer wg.Done()
				<-start
				var err error
				if useUpTo {
					err = svc.MarkReadUpTo(ctx, recipient.ID, upToID)
				} else {
					err = svc.MarkAllRead(ctx, recipient.ID)
				}
				if err != nil {
					errCh <- fmt.Errorf("mark read (upTo=%v): %w", useUpTo, err)
				}
			}()

			close(start)
			wg.Wait()
			close(errCh)

			for err := range errCh {
				if isDeadlockErr(err) {
					t.Fatalf("iter %d hit SQLSTATE 40P01 deadlock: %v", iter, err)
				}
				t.Fatalf("iter %d failed: %v", iter, err)
			}

			unread, err := svc.UnreadCount(ctx, recipient.ID)
			if err != nil {
				t.Fatalf("iter %d UnreadCount: %v", iter, err)
			}
			wantUnread := int64(0)
			if useUpTo {
				wantUnread = 5
			}
			if unread != wantUnread {
				t.Fatalf("iter %d (upTo=%v) UnreadCount = %d, want %d", iter, useUpTo, unread, wantUnread)
			}
		}
	})
}
