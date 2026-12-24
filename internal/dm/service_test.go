package dm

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
	mu    sync.RWMutex
	calls atomic.Int32
	users map[int64]*model.User
}

func newStubUserBatcher() *stubUserBatcher {
	return &stubUserBatcher{
		users: make(map[int64]*model.User),
	}
}

func (s *stubUserBatcher) Put(u *model.User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[u.ID] = u
}

func (s *stubUserBatcher) BatchGetByIDs(_ context.Context, ids []int64) (map[int64]*model.User, error) {
	s.calls.Add(1)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[int64]*model.User, len(ids))
	for _, id := range ids {
		if u, ok := s.users[id]; ok {
			cp := *u
			out[id] = &cp
		}
	}
	return out, nil
}

type stubGraphChecker struct {
	mu      sync.RWMutex
	blocks  map[[2]int64]bool
	follows map[[2]int64]bool
}

func newStubGraphChecker() *stubGraphChecker {
	return &stubGraphChecker{
		blocks:  make(map[[2]int64]bool),
		follows: make(map[[2]int64]bool),
	}
}

func (g *stubGraphChecker) SetBlock(source, target int64, blocked bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.blocks[[2]int64{source, target}] = blocked
}

func (g *stubGraphChecker) SetFollow(source, target int64, following bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.follows[[2]int64{source, target}] = following
}

func (g *stubGraphChecker) IsBlockedEitherWay(_ context.Context, a, b int64) (bool, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.blocks[[2]int64{a, b}] || g.blocks[[2]int64{b, a}], nil
}

func (g *stubGraphChecker) IsFollowing(_ context.Context, sourceID, targetID int64) (bool, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.follows[[2]int64{sourceID, targetID}], nil
}

type dmTestEnv struct {
	svc   *Service
	pool  *pgxpool.Pool
	rdb   *redis.Client
	sf    *snowflake.Generator
	users *stubUserBatcher
	graph *stubGraphChecker
}

func setupDMTest(t *testing.T) *dmTestEnv {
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

	sf, err := snowflake.New(1, 7)
	if err != nil {
		t.Fatalf("new snowflake: %v", err)
	}

	users := newStubUserBatcher()
	graph := newStubGraphChecker()
	svc := New(pool, rdb, sf, users, graph)

	return &dmTestEnv{
		svc:   svc,
		pool:  pool,
		rdb:   rdb,
		sf:    sf,
		users: users,
		graph: graph,
	}
}

func (e *dmTestEnv) insertUser(t *testing.T, dmPolicy string) *model.User {
	t.Helper()
	ctx := context.Background()
	id := e.sf.MustNextID()
	handle := fmt.Sprintf("dm_%d", id%1000000000)
	if dmPolicy == "" {
		dmPolicy = model.DMPolicyEveryone
	}
	_, err := e.pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name, dm_policy)
		VALUES ($1, $2, $3, $4, 'not-a-real-hash', $5, $6)
	`, id, handle, strings.ToLower(handle), handle+"@test.local", "User "+handle, dmPolicy)
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	u := &model.User{
		ID:          id,
		Handle:      handle,
		DisplayName: "User " + handle,
		DMPolicy:    dmPolicy,
		Role:        model.RoleUser,
		CreatedAt:   time.Now().UTC(),
	}
	e.users.Put(u)
	return u
}

func assertAppError(t *testing.T, err error, wantStatus int, wantCode model.ErrorCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error (%d %s), got nil", wantStatus, wantCode)
	}
	var appErr *model.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *model.AppError, got %T: %v", err, err)
	}
	if appErr.Status != wantStatus || appErr.Code != wantCode {
		t.Fatalf("expected error (%d %s), got (%d %s: %s)", wantStatus, wantCode, appErr.Status, appErr.Code, appErr.Message)
	}
}

func TestGetOrCreateConversation_PoliciesAndValidation(t *testing.T) {
	env := setupDMTest(t)
	ctx := context.Background()

	alice := env.insertUser(t, model.DMPolicyEveryone)
	bobEveryone := env.insertUser(t, model.DMPolicyEveryone)
	carolFollowing := env.insertUser(t, model.DMPolicyFollowing)
	daveNobody := env.insertUser(t, model.DMPolicyNobody)

	// Self-DM rejected with 422.
	_, err := env.svc.GetOrCreateConversation(ctx, alice.ID, alice.ID)
	assertAppError(t, err, http.StatusUnprocessableEntity, model.ErrCodeValidationError)

	// Non-existent target -> 404.
	_, err = env.svc.GetOrCreateConversation(ctx, alice.ID, env.sf.MustNextID())
	assertAppError(t, err, http.StatusNotFound, model.ErrCodeNotFound)

	// dm_policy = 'nobody' -> 403 DM_DISABLED.
	_, err = env.svc.GetOrCreateConversation(ctx, alice.ID, daveNobody.ID)
	assertAppError(t, err, http.StatusForbidden, model.ErrCodeDMDisabled)

	// dm_policy = 'following': alice following carol is NOT enough; carol must follow alice!
	env.graph.SetFollow(alice.ID, carolFollowing.ID, true)
	_, err = env.svc.GetOrCreateConversation(ctx, alice.ID, carolFollowing.ID)
	assertAppError(t, err, http.StatusForbidden, model.ErrCodeDMDisabled)

	// Once carol follows alice, conversation creation succeeds.
	env.graph.SetFollow(carolFollowing.ID, alice.ID, true)
	convAC, err := env.svc.GetOrCreateConversation(ctx, alice.ID, carolFollowing.ID)
	if err != nil {
		t.Fatalf("expected conversation with following policy to succeed, got: %v", err)
	}
	if convAC.UserAID >= convAC.UserBID {
		t.Fatalf("expected canonical ordering user_a_id < user_b_id, got %d >= %d", convAC.UserAID, convAC.UserBID)
	}
	if convAC.OtherUser == nil || convAC.OtherUser.ID != carolFollowing.ID {
		t.Fatalf("expected OtherUser=%d, got %+v", carolFollowing.ID, convAC.OtherUser)
	}
	// PublicCopy strips private settings like DMPolicy and Role.
	if convAC.OtherUser.DMPolicy != "" || convAC.OtherUser.Role != "" {
		t.Fatalf("expected PublicCopy on OtherUser, got dm_policy=%q role=%q", convAC.OtherUser.DMPolicy, convAC.OtherUser.Role)
	}

	// dm_policy = 'everyone' succeeds, and calling in reverse order returns the exact same conversation ID.
	convAB1, err := env.svc.GetOrCreateConversation(ctx, alice.ID, bobEveryone.ID)
	if err != nil {
		t.Fatalf("create alice->bob conversation: %v", err)
	}
	// Even if Bob later switches dm_policy to 'nobody', existing conversation is still returned!
	if _, err := env.pool.Exec(ctx, `UPDATE users SET dm_policy = 'nobody' WHERE id = $1`, bobEveryone.ID); err != nil {
		t.Fatalf("update bob dm_policy: %v", err)
	}
	convAB2, err := env.svc.GetOrCreateConversation(ctx, bobEveryone.ID, alice.ID)
	if err != nil {
		t.Fatalf("get existing bob->alice conversation: %v", err)
	}
	if convAB1.ID != convAB2.ID {
		t.Fatalf("expected same conversation ID %d, got %d", convAB1.ID, convAB2.ID)
	}
	if convAB2.OtherUser == nil || convAB2.OtherUser.ID != alice.ID {
		t.Fatalf("expected bob's OtherUser=%d, got %+v", alice.ID, convAB2.OtherUser)
	}
}

func TestGetOrCreateConversation_ConcurrentRace(t *testing.T) {
	env := setupDMTest(t)
	ctx := context.Background()

	alice := env.insertUser(t, model.DMPolicyEveryone)
	bob := env.insertUser(t, model.DMPolicyEveryone)

	const workers = 6
	var wg sync.WaitGroup
	ids := make([]int64, workers)
	errs := make([]error, workers)

	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			from, to := alice.ID, bob.ID
			if idx%2 == 1 {
				from, to = bob.ID, alice.ID
			}
			c, err := env.svc.GetOrCreateConversation(ctx, from, to)
			errs[idx] = err
			if c != nil {
				ids[idx] = c.ID
			}
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d failed: %v", i, err)
		}
		if ids[i] != ids[0] || ids[0] == 0 {
			t.Fatalf("worker %d got conversation ID %d, want %d", i, ids[i], ids[0])
		}
	}
}

func TestBlockRejection_CreateAndSend(t *testing.T) {
	env := setupDMTest(t)
	ctx := context.Background()

	alice := env.insertUser(t, model.DMPolicyEveryone)
	bob := env.insertUser(t, model.DMPolicyEveryone)
	carol := env.insertUser(t, model.DMPolicyEveryone)

	// Block before creation (target blocks initiator).
	env.graph.SetBlock(carol.ID, alice.ID, true)
	_, err := env.svc.GetOrCreateConversation(ctx, alice.ID, carol.ID)
	assertAppError(t, err, http.StatusForbidden, model.ErrCodeBlocked)

	// Block before creation (initiator blocks target).
	_, err = env.svc.GetOrCreateConversation(ctx, carol.ID, alice.ID)
	assertAppError(t, err, http.StatusForbidden, model.ErrCodeBlocked)

	// Create conversation while unblocked, then block later -> SendMessage must fail with 403 BLOCKED.
	conv, err := env.svc.GetOrCreateConversation(ctx, alice.ID, bob.ID)
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	env.graph.SetBlock(bob.ID, alice.ID, true)
	_, err = env.svc.SendMessage(ctx, alice.ID, conv.ID, "hello?")
	assertAppError(t, err, http.StatusForbidden, model.ErrCodeBlocked)
}

func TestSendMessage_ReadCursors_UnreadCounts_Pagination_And_SSE(t *testing.T) {
	env := setupDMTest(t)
	ctx := context.Background()

	alice := env.insertUser(t, model.DMPolicyEveryone)
	bob := env.insertUser(t, model.DMPolicyEveryone)
	carol := env.insertUser(t, model.DMPolicyEveryone)

	convAB, err := env.svc.GetOrCreateConversation(ctx, alice.ID, bob.ID)
	if err != nil {
		t.Fatalf("create alice-bob conv: %v", err)
	}
	convAC, err := env.svc.GetOrCreateConversation(ctx, alice.ID, carol.ID)
	if err != nil {
		t.Fatalf("create alice-carol conv: %v", err)
	}

	// Body validation: empty, whitespace-only, > 1000 graphemes rejected.
	_, err = env.svc.SendMessage(ctx, alice.ID, convAB.ID, "   \n\t  ")
	assertAppError(t, err, http.StatusUnprocessableEntity, model.ErrCodeValidationError)

	_, err = env.svc.SendMessage(ctx, alice.ID, convAB.ID, strings.Repeat("a", 1001))
	assertAppError(t, err, http.StatusUnprocessableEntity, model.ErrCodeValidationError)

	// Non-participant rejected with 403.
	_, err = env.svc.SendMessage(ctx, carol.ID, convAB.ID, "intruder")
	assertAppError(t, err, http.StatusForbidden, model.ErrCodeForbidden)
	_, err = env.svc.ListMessages(ctx, carol.ID, convAB.ID, 0, 20)
	assertAppError(t, err, http.StatusForbidden, model.ErrCodeForbidden)
	err = env.svc.MarkRead(ctx, carol.ID, convAB.ID, 0)
	assertAppError(t, err, http.StatusForbidden, model.ErrCodeForbidden)

	// Subscribe to Bob's personal SSE channel before Alice sends a message.
	bobChannel := fmt.Sprintf("sse:user:%d", bob.ID)
	pubsub := env.rdb.Subscribe(ctx, bobChannel)
	defer func() { _ = pubsub.Close() }()
	subCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := pubsub.Receive(subCtx); err != nil {
		t.Fatalf("subscribe to %s: %v", bobChannel, err)
	}

	// Alice sends 3 messages (including 1000-char boundary and trimmed whitespace).
	msg1, err := env.svc.SendMessage(ctx, alice.ID, convAB.ID, "  first hello  ")
	if err != nil {
		t.Fatalf("send msg1: %v", err)
	}
	if msg1.Body != "first hello" {
		t.Fatalf("expected trimmed body %q, got %q", "first hello", msg1.Body)
	}
	if msg1.Sender == nil || msg1.Sender.ID != alice.ID {
		t.Fatalf("expected hydrated sender %d, got %+v", alice.ID, msg1.Sender)
	}

	// Verify live SSE Pub/Sub delivery to Bob's channel.
	select {
	case raw := <-pubsub.Channel():
		var ev model.TimelineEvent
		if err := json.Unmarshal([]byte(raw.Payload), &ev); err != nil {
			t.Fatalf("unmarshal SSE payload: %v", err)
		}
		if ev.Type != EventDMMessage {
			t.Fatalf("expected SSE type %q, got %q", EventDMMessage, ev.Type)
		}
		if ev.PostID == nil || *ev.PostID != msg1.ID {
			t.Fatalf("expected SSE PostID=%d, got %v", msg1.ID, ev.PostID)
		}
		if ev.AuthorID == nil || *ev.AuthorID != alice.ID {
			t.Fatalf("expected SSE AuthorID=%d, got %v", alice.ID, ev.AuthorID)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for SSE event on %s", bobChannel)
	}

	msg2, err := env.svc.SendMessage(ctx, alice.ID, convAB.ID, strings.Repeat("x", 1000))
	if err != nil {
		t.Fatalf("send 1000-char msg2: %v", err)
	}
	msg3, err := env.svc.SendMessage(ctx, alice.ID, convAB.ID, "third message")
	if err != nil {
		t.Fatalf("send msg3: %v", err)
	}

	// Carol also sends 1 message to Alice so Alice has 1 unread across convAC (and 0 on convAB!).
	carolMsg, err := env.svc.SendMessage(ctx, carol.ID, convAC.ID, "hey from carol")
	if err != nil {
		t.Fatalf("send carolMsg: %v", err)
	}

	// Alice sent msg1..msg3 so her own messages are already marked read; only carolMsg is unread for Alice.
	aliceUnread, err := env.svc.TotalUnreadCount(ctx, alice.ID)
	if err != nil {
		t.Fatalf("alice TotalUnreadCount: %v", err)
	}
	if aliceUnread != 1 {
		t.Fatalf("expected alice unread=1, got %d", aliceUnread)
	}

	// Bob has 3 unread messages from Alice.
	bobUnread, err := env.svc.TotalUnreadCount(ctx, bob.ID)
	if err != nil {
		t.Fatalf("bob TotalUnreadCount: %v", err)
	}
	if bobUnread != 3 {
		t.Fatalf("expected bob unread=3, got %d", bobUnread)
	}

	// ListConversations for Alice: convAC is newest (carolMsg sent last), ZERO N+1 (1 BatchGetByIDs call!).
	env.users.calls.Store(0)
	aliceConvs, err := env.svc.ListConversations(ctx, alice.ID, 20)
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	if env.users.calls.Load() != 1 {
		t.Fatalf("expected exactly 1 BatchGetByIDs call (zero N+1), got %d", env.users.calls.Load())
	}
	if len(aliceConvs) != 2 {
		t.Fatalf("expected 2 conversations for alice, got %d", len(aliceConvs))
	}
	if aliceConvs[0].ID != convAC.ID || aliceConvs[1].ID != convAB.ID {
		t.Fatalf("expected reverse-chronological order [convAC, convAB], got [%d, %d]", aliceConvs[0].ID, aliceConvs[1].ID)
	}
	if aliceConvs[0].UnreadCount != 1 || aliceConvs[1].UnreadCount != 0 {
		t.Fatalf("expected unread counts [1, 0], got [%d, %d]", aliceConvs[0].UnreadCount, aliceConvs[1].UnreadCount)
	}
	if aliceConvs[0].LastMessage == nil || aliceConvs[0].LastMessage.ID != carolMsg.ID {
		t.Fatalf("expected hydrated LastMessage=%d on convAC, got %+v", carolMsg.ID, aliceConvs[0].LastMessage)
	}
	if aliceConvs[0].OtherUser == nil || aliceConvs[0].OtherUser.ID != carol.ID {
		t.Fatalf("expected OtherUser=%d on convAC, got %+v", carol.ID, aliceConvs[0].OtherUser)
	}

	// Bob marks read up to msg1 -> 2 unread remain.
	if err := env.svc.MarkRead(ctx, bob.ID, convAB.ID, msg1.ID); err != nil {
		t.Fatalf("MarkRead msg1: %v", err)
	}
	bobUnread, err = env.svc.TotalUnreadCount(ctx, bob.ID)
	if err != nil {
		t.Fatalf("bob TotalUnreadCount after msg1: %v", err)
	}
	if bobUnread != 2 {
		t.Fatalf("expected bob unread=2 after marking msg1 read, got %d", bobUnread)
	}

	// MarkRead monotonicity: marking an older ID (msg1.ID - 1) must NOT regress the cursor!
	if err := env.svc.MarkRead(ctx, bob.ID, convAB.ID, msg1.ID-1); err != nil {
		t.Fatalf("MarkRead older id: %v", err)
	}
	bobUnread, err = env.svc.TotalUnreadCount(ctx, bob.ID)
	if err != nil {
		t.Fatalf("bob TotalUnreadCount after older mark: %v", err)
	}
	if bobUnread != 2 {
		t.Fatalf("expected monotonic read cursor (still 2 unread), got %d", bobUnread)
	}

	// MarkRead with lastMsgID == 0 marks up to conversation's current last_message_id (msg3) -> 0 unread.
	if err := env.svc.MarkRead(ctx, bob.ID, convAB.ID, 0); err != nil {
		t.Fatalf("MarkRead latest: %v", err)
	}
	bobUnread, err = env.svc.TotalUnreadCount(ctx, bob.ID)
	if err != nil {
		t.Fatalf("bob TotalUnreadCount after latest: %v", err)
	}
	if bobUnread != 0 {
		t.Fatalf("expected bob unread=0, got %d", bobUnread)
	}

	// ListMessages pagination across 3 messages with limit=2 -> page1=[msg3, msg2], page2=[msg1].
	env.users.calls.Store(0)
	page1, err := env.svc.ListMessages(ctx, bob.ID, convAB.ID, 0, 2)
	if err != nil {
		t.Fatalf("ListMessages page1: %v", err)
	}
	if env.users.calls.Load() != 1 {
		t.Fatalf("expected 1 BatchGetByIDs call on ListMessages, got %d", env.users.calls.Load())
	}
	if !page1.HasMore || page1.NextCursor == "" || len(page1.Items) != 2 {
		t.Fatalf("unexpected page1: len=%d hasMore=%v cursor=%q", len(page1.Items), page1.HasMore, page1.NextCursor)
	}
	if page1.Items[0].ID != msg3.ID || page1.Items[1].ID != msg2.ID {
		t.Fatalf("expected page1 [msg3, msg2], got [%d, %d]", page1.Items[0].ID, page1.Items[1].ID)
	}

	cursorID, err := snowflake.ParseID(page1.NextCursor)
	if err != nil {
		t.Fatalf("parse next cursor %q: %v", page1.NextCursor, err)
	}
	page2, err := env.svc.ListMessages(ctx, bob.ID, convAB.ID, cursorID, 2)
	if err != nil {
		t.Fatalf("ListMessages page2: %v", err)
	}
	if page2.HasMore || page2.NextCursor != "" || len(page2.Items) != 1 || page2.Items[0].ID != msg1.ID {
		t.Fatalf("unexpected page2: %+v", page2)
	}
}

func TestSendMessageBlockedWhenPeerOrSenderSuspended(t *testing.T) {
	env := setupDMTest(t)
	ctx := context.Background()

	alice := env.insertUser(t, model.DMPolicyEveryone)
	bob := env.insertUser(t, model.DMPolicyEveryone)

	conv, err := env.svc.GetOrCreateConversation(ctx, alice.ID, bob.ID)
	if err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}
	if _, err := env.svc.SendMessage(ctx, alice.ID, conv.ID, "initial message before suspension"); err != nil {
		t.Fatalf("initial SendMessage: %v", err)
	}

	// Suspend recipient Bob -> Alice cannot send messages to Bob in the existing conversation.
	if _, err := env.pool.Exec(ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, bob.ID); err != nil {
		t.Fatalf("suspend bob: %v", err)
	}
	_, err = env.svc.SendMessage(ctx, alice.ID, conv.ID, "should fail while bob suspended")
	assertAppError(t, err, http.StatusForbidden, model.ErrCodeDMDisabled)

	// Restore Bob and suspend sender Alice -> Alice cannot send messages while suspended.
	if _, err := env.pool.Exec(ctx, `UPDATE users SET suspended_at = NULL WHERE id = $1`, bob.ID); err != nil {
		t.Fatalf("restore bob: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, alice.ID); err != nil {
		t.Fatalf("suspend alice: %v", err)
	}
	_, err = env.svc.SendMessage(ctx, alice.ID, conv.ID, "should fail while alice suspended")
	assertAppError(t, err, http.StatusForbidden, model.ErrCodeForbidden)
}

func waitForDMBlockingPeer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, holderPID int32, doneCh <-chan error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-doneCh:
			t.Fatalf("expected concurrent SendMessage to block on tx1 lock (pid=%d), but it exited early with err=%v", holderPID, err)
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
	t.Fatalf("timed out waiting for concurrent SendMessage to block on tx1 (pid=%d)", holderPID)
}

func TestSendMessageLockOrder_UsersBeforeConversations(t *testing.T) {
	env := setupDMTest(t)
	ctx := context.Background()

	u1 := env.insertUser(t, model.DMPolicyEveryone)
	u2 := env.insertUser(t, model.DMPolicyEveryone)
	lowUser, highUser := u1, u2
	if lowUser.ID > highUser.ID {
		lowUser, highUser = highUser, lowUser
	}

	conv, err := env.svc.GetOrCreateConversation(ctx, lowUser.ID, highUser.ID)
	if err != nil {
		t.Fatalf("GetOrCreateConversation: %v", err)
	}

	for _, tc := range []struct {
		name     string
		senderID int64
	}{
		{name: "sender_is_low_user", senderID: lowUser.ID},
		{name: "sender_is_high_user", senderID: highUser.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx1, err := env.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx1: %v", err)
			}
			defer func() { _ = tx1.Rollback(ctx) }()

			var tx1PID int32
			if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&tx1PID); err != nil {
				t.Fatalf("get tx1 pid: %v", err)
			}

			// Tier 5: tx1 holds users(senderID) FOR UPDATE (matching DeleteUserAccount).
			var lockedUserID int64
			if err := tx1.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, tc.senderID).Scan(&lockedUserID); err != nil {
				t.Fatalf("tx1 lock sender FOR UPDATE: %v", err)
			}

			// Without the fix, SendMessage's INSERT INTO dm_messages locks dm_conversations(conv.ID)
			// FOR KEY SHARE BEFORE waiting on users(senderID) FOR KEY SHARE, causing an immediate
			// deadlock when tx1 subsequently locks dm_conversations(conv.ID) FOR UPDATE.
			doneCh := make(chan error, 1)
			var sentMsg *model.DMMessage
			go func() {
				var sendErr error
				sentMsg, sendErr = env.svc.SendMessage(ctx, tc.senderID, conv.ID, "dag check "+tc.name)
				doneCh <- sendErr
			}()

			waitForDMBlockingPeer(t, ctx, env.pool, tx1PID, doneCh)

			// Tier 6: tx1 locks dm_conversations(conv.ID) FOR UPDATE while SendMessage waits on Tier 5 (users).
			lockCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			var lockedConvID int64
			if err := tx1.QueryRow(lockCtx, `SELECT id FROM dm_conversations WHERE id = $1 FOR UPDATE`, conv.ID).Scan(&lockedConvID); err != nil {
				t.Fatalf("tx1 lock dm_conversations FOR UPDATE deadlocked/failed: %v", err)
			}

			if err := tx1.Commit(ctx); err != nil {
				t.Fatalf("commit tx1: %v", err)
			}

			select {
			case err := <-doneCh:
				if err != nil {
					t.Fatalf("SendMessage failed after tx1 commit: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for SendMessage to finish after tx1 commit")
			}

			if sentMsg == nil || sentMsg.Body != "dag check "+tc.name {
				t.Fatalf("unexpected sent message: %+v", sentMsg)
			}
		})
	}

	t.Run("users_id_asc_when_sender_is_higher_id", func(t *testing.T) {
		tx1, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer func() { _ = tx1.Rollback(ctx) }()

		var tx1PID int32
		if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&tx1PID); err != nil {
			t.Fatalf("get tx1 pid: %v", err)
		}

		// Hold lower user ID first; SendMessage from highUser must block on lowUser before locking highUser or conv.
		var lockedID int64
		if err := tx1.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, lowUser.ID).Scan(&lockedID); err != nil {
			t.Fatalf("tx1 lock lowUser FOR UPDATE: %v", err)
		}

		doneCh := make(chan error, 1)
		go func() {
			_, sendErr := env.svc.SendMessage(ctx, highUser.ID, conv.ID, "ascending user lock check")
			doneCh <- sendErr
		}()

		waitForDMBlockingPeer(t, ctx, env.pool, tx1PID, doneCh)

		lockCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := tx1.QueryRow(lockCtx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, highUser.ID).Scan(&lockedID); err != nil {
			t.Fatalf("tx1 lock highUser FOR UPDATE deadlocked/failed: %v", err)
		}
		if err := tx1.QueryRow(lockCtx, `SELECT id FROM dm_conversations WHERE id = $1 FOR UPDATE`, conv.ID).Scan(&lockedID); err != nil {
			t.Fatalf("tx1 lock dm_conversations FOR UPDATE deadlocked/failed: %v", err)
		}

		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit tx1: %v", err)
		}

		select {
		case err := <-doneCh:
			if err != nil {
				t.Fatalf("SendMessage failed after tx1 commit: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for SendMessage to finish after tx1 commit")
		}
	})
}

