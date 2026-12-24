package flock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/gizmoduck"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
)

type flockTestEnv struct {
	pool  *pgxpool.Pool
	rdb   *redis.Client
	sf    *snowflake.Generator
	users *gizmoduck.Service
	flock *Service
}

func setupFlockEnv(t *testing.T) *flockTestEnv {
	t.Helper()

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	}
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379/0"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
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

	sf, err := snowflake.New(2, 2)
	if err != nil {
		_ = rdb.Close()
		pool.Close()
		t.Fatalf("snowflake.New: %v", err)
	}

	cfg := &config.Config{SessionTTL: 24 * time.Hour}
	userSvc := gizmoduck.New(pool, rdb, sf, cfg)
	flockSvc := New(pool, rdb)

	t.Cleanup(func() {
		_ = rdb.Close()
		pool.Close()
	})

	return &flockTestEnv{
		pool:  pool,
		rdb:   rdb,
		sf:    sf,
		users: userSvc,
		flock: flockSvc,
	}
}

func (e *flockTestEnv) createTestUsers(t *testing.T, count int) []*model.User {
	t.Helper()
	ctx := context.Background()
	suf := time.Now().UnixNano() % 1_000_000_000
	created := make([]*model.User, 0, count)
	ids := make([]int64, 0, count)
	handles := make([]string, 0, count)

	for i := 0; i < count; i++ {
		h := fmt.Sprintf("flk_%d_%d", suf, i)
		email := fmt.Sprintf("flk_%d_%d@tersewire.local", suf, i)
		u, _, err := e.users.Register(ctx, h, email, "password1234", fmt.Sprintf("Flock User %d", i))
		if err != nil {
			t.Fatalf("Register test user %d: %v", i, err)
		}
		created = append(created, u)
		ids = append(ids, u.ID)
		handles = append(handles, u.Handle)
	}

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = e.pool.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1)`, ids)
		keys := make([]string, 0, len(ids)*5)
		for idx, id := range ids {
			keys = append(keys,
				followingSetKey(id),
				followersSetKey(id),
				excludedSetKey(id),
				userCacheKey(id),
				"user:handle:"+handles[idx],
			)
		}
		_ = e.rdb.Del(cleanCtx, keys...).Err()
	})

	return created
}

func TestFlockFollowUnfollowAndCounts(t *testing.T) {
	env := setupFlockEnv(t)
	ctx := context.Background()
	users := env.createTestUsers(t, 2)
	alice, bob := users[0], users[1]

	// Self-follow rejected.
	if _, err := env.flock.Follow(ctx, alice.ID, alice.ID); !isAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected VALIDATION_ERROR on self-follow, got %v", err)
	}

	// First Follow creates edge and increments counts.
	created, err := env.flock.Follow(ctx, alice.ID, bob.ID)
	if err != nil || !created {
		t.Fatalf("expected Follow created=true, got created=%v err=%v", created, err)
	}

	// Second Follow is idempotent (created=false, counts unchanged).
	created, err = env.flock.Follow(ctx, alice.ID, bob.ID)
	if err != nil || created {
		t.Fatalf("expected duplicate Follow created=false, got created=%v err=%v", created, err)
	}

	// Verify fresh counts (also confirms user:{id} cache was invalidated!).
	aFresh, err := env.users.GetByID(ctx, alice.ID)
	if err != nil || aFresh.FollowingCount != 1 || aFresh.FollowerCount != 0 {
		t.Fatalf("unexpected alice counts after follow: %+v err=%v", aFresh, err)
	}
	bFresh, err := env.users.GetByID(ctx, bob.ID)
	if err != nil || bFresh.FollowerCount != 1 || bFresh.FollowingCount != 0 {
		t.Fatalf("unexpected bob counts after follow: %+v err=%v", bFresh, err)
	}

	// Verify GetFollowingIDs & GetFollowerIDs (both PG fallback and Redis cache hit).
	following, err := env.flock.GetFollowingIDs(ctx, alice.ID)
	if err != nil || len(following) != 1 || following[0] != bob.ID {
		t.Fatalf("unexpected alice following IDs: %v err=%v", following, err)
	}
	followingCached, err := env.flock.GetFollowingIDs(ctx, alice.ID)
	if err != nil || len(followingCached) != 1 || followingCached[0] != bob.ID {
		t.Fatalf("unexpected cached alice following IDs: %v err=%v", followingCached, err)
	}
	followers, err := env.flock.GetFollowerIDs(ctx, bob.ID)
	if err != nil || len(followers) != 1 || followers[0] != alice.ID {
		t.Fatalf("unexpected bob follower IDs: %v err=%v", followers, err)
	}

	// Unfollow transitions state to 0 and decrements counts.
	removed, err := env.flock.Unfollow(ctx, alice.ID, bob.ID)
	if err != nil || !removed {
		t.Fatalf("expected Unfollow removed=true, got removed=%v err=%v", removed, err)
	}
	removed, err = env.flock.Unfollow(ctx, alice.ID, bob.ID)
	if err != nil || removed {
		t.Fatalf("expected duplicate Unfollow removed=false, got removed=%v err=%v", removed, err)
	}

	aFresh, _ = env.users.GetByID(ctx, alice.ID)
	bFresh, _ = env.users.GetByID(ctx, bob.ID)
	if aFresh.FollowingCount != 0 || bFresh.FollowerCount != 0 {
		t.Fatalf("expected 0 counts after unfollow, got alice=%d bob=%d", aFresh.FollowingCount, bFresh.FollowerCount)
	}

	// Verify empty set caching returns empty slice cleanly.
	emptyFollowing, err := env.flock.GetFollowingIDs(ctx, alice.ID)
	if err != nil || len(emptyFollowing) != 0 {
		t.Fatalf("expected empty following slice, got %v err=%v", emptyFollowing, err)
	}
	emptyFollowingCached, err := env.flock.GetFollowingIDs(ctx, alice.ID)
	if err != nil || len(emptyFollowingCached) != 0 {
		t.Fatalf("expected cached empty following slice, got %v err=%v", emptyFollowingCached, err)
	}

	// Re-follow reactivates state=0 -> state=1.
	created, err = env.flock.Follow(ctx, alice.ID, bob.ID)
	if err != nil || !created {
		t.Fatalf("expected re-follow created=true, got created=%v err=%v", created, err)
	}
}

func TestFlockBlockMuteAndExcludedAuthors(t *testing.T) {
	env := setupFlockEnv(t)
	ctx := context.Background()
	users := env.createTestUsers(t, 4)
	alice, bob, carol, dave := users[0], users[1], users[2], users[3]

	// Establish mutual follow between alice and bob.
	if _, err := env.flock.Follow(ctx, alice.ID, bob.ID); err != nil {
		t.Fatalf("alice->bob follow: %v", err)
	}
	if _, err := env.flock.Follow(ctx, bob.ID, alice.ID); err != nil {
		t.Fatalf("bob->alice follow: %v", err)
	}

	// Alice blocks Bob -> must atomically sever BOTH follows and zero counts.
	if err := env.flock.Block(ctx, alice.ID, bob.ID); err != nil {
		t.Fatalf("alice block bob: %v", err)
	}

	aFresh, _ := env.users.GetByID(ctx, alice.ID)
	bFresh, _ := env.users.GetByID(ctx, bob.ID)
	if aFresh.FollowingCount != 0 || aFresh.FollowerCount != 0 || bFresh.FollowingCount != 0 || bFresh.FollowerCount != 0 {
		t.Fatalf("expected all counts 0 after block, got alice=(%d,%d) bob=(%d,%d)",
			aFresh.FollowingCount, aFresh.FollowerCount, bFresh.FollowingCount, bFresh.FollowerCount)
	}

	// Bidirectional block check.
	blockedAB, err := env.flock.IsBlockedEitherWay(ctx, alice.ID, bob.ID)
	blockedBA, err2 := env.flock.IsBlockedEitherWay(ctx, bob.ID, alice.ID)
	if err != nil || err2 != nil || !blockedAB || !blockedBA {
		t.Fatalf("expected bidirectional block true, got ab=%v ba=%v err=%v/%v", blockedAB, blockedBA, err, err2)
	}

	// Neither direction can follow while blocked.
	if _, err := env.flock.Follow(ctx, alice.ID, bob.ID); !isAppErr(err, model.ErrCodeBlocked) {
		t.Fatalf("expected BLOCKED on alice->bob follow, got %v", err)
	}
	if _, err := env.flock.Follow(ctx, bob.ID, alice.ID); !isAppErr(err, model.ErrCodeBlocked) {
		t.Fatalf("expected BLOCKED on bob->alice follow, got %v", err)
	}

	// Carol blocks Alice (reverse block), Alice mutes Dave.
	if err := env.flock.Block(ctx, carol.ID, alice.ID); err != nil {
		t.Fatalf("carol block alice: %v", err)
	}
	if err := env.flock.Mute(ctx, alice.ID, dave.ID); err != nil {
		t.Fatalf("alice mute dave: %v", err)
	}

	// Alice's excluded authors must be {bob, carol, dave}.
	excluded, err := env.flock.GetExcludedAuthorIDs(ctx, alice.ID)
	if err != nil {
		t.Fatalf("GetExcludedAuthorIDs: %v", err)
	}
	if len(excluded) != 3 {
		t.Fatalf("expected 3 excluded authors, got %d (%v)", len(excluded), excluded)
	}
	for _, want := range []int64{bob.ID, carol.ID, dave.ID} {
		if _, ok := excluded[want]; !ok {
			t.Fatalf("expected %d in excluded set %v", want, excluded)
		}
	}

	// ListBlockedIDs and ListMutedIDs.
	blockedList, err := env.flock.ListBlockedIDs(ctx, alice.ID)
	if err != nil || len(blockedList) != 1 || blockedList[0] != bob.ID {
		t.Fatalf("unexpected ListBlockedIDs: %v err=%v", blockedList, err)
	}
	mutedList, err := env.flock.ListMutedIDs(ctx, alice.ID)
	if err != nil || len(mutedList) != 1 || mutedList[0] != dave.ID {
		t.Fatalf("unexpected ListMutedIDs: %v err=%v", mutedList, err)
	}

	// Unmute Dave and Unblock Bob -> excluded set cache invalidated and updated.
	if err := env.flock.Unmute(ctx, alice.ID, dave.ID); err != nil {
		t.Fatalf("Unmute: %v", err)
	}
	if err := env.flock.Unblock(ctx, alice.ID, bob.ID); err != nil {
		t.Fatalf("Unblock: %v", err)
	}

	excludedAfter, err := env.flock.GetExcludedAuthorIDs(ctx, alice.ID)
	if err != nil {
		t.Fatalf("GetExcludedAuthorIDs after unblock/unmute: %v", err)
	}
	if len(excludedAfter) != 1 {
		t.Fatalf("expected only carol in excluded set, got %v", excludedAfter)
	}
	if _, ok := excludedAfter[carol.ID]; !ok {
		t.Fatalf("expected carol (%d) in excluded set %v", carol.ID, excludedAfter)
	}

	// Alice can follow Bob again after unblock.
	if created, err := env.flock.Follow(ctx, alice.ID, bob.ID); err != nil || !created {
		t.Fatalf("expected follow after unblock to succeed, got created=%v err=%v", created, err)
	}
}

func TestFlockPaginationAndAnnotateUsers(t *testing.T) {
	env := setupFlockEnv(t)
	ctx := context.Background()
	users := env.createTestUsers(t, 6)
	hub := users[0]
	peers := users[1:] // 5 peers

	// Rapidly create 5 follows hub -> peers[0..4] and peers[0..4] -> hub.
	for _, p := range peers {
		if _, err := env.flock.Follow(ctx, hub.ID, p.ID); err != nil {
			t.Fatalf("hub follow peer: %v", err)
		}
		if _, err := env.flock.Follow(ctx, p.ID, hub.ID); err != nil {
			t.Fatalf("peer follow hub: %v", err)
		}
	}

	// Paginate following with limit=2 (expect 2 + 2 + 1 = 5 in strict reverse order).
	var gotFollowing []int64
	var cursor int64
	for page := 0; page < 5; page++ {
		ids, next, hasMore, err := env.flock.ListFollowingIDs(ctx, hub.ID, cursor, 2)
		if err != nil {
			t.Fatalf("ListFollowingIDs page %d: %v", page, err)
		}
		gotFollowing = append(gotFollowing, ids...)
		if !hasMore {
			if next != 0 {
				t.Fatalf("expected nextCursor=0 when hasMore=false, got %d", next)
			}
			break
		}
		cursor = next
	}
	if len(gotFollowing) != 5 {
		t.Fatalf("expected 5 paginated following IDs, got %d (%v)", len(gotFollowing), gotFollowing)
	}
	for i := 0; i < 5; i++ {
		want := peers[4-i].ID
		if gotFollowing[i] != want {
			t.Fatalf("following[%d]: want %d, got %d", i, want, gotFollowing[i])
		}
	}

	// Paginate followers with limit=3 (expect 3 + 2 = 5).
	p1, c1, more1, err := env.flock.ListFollowerIDs(ctx, hub.ID, 0, 3)
	if err != nil || len(p1) != 3 || !more1 || c1 == 0 {
		t.Fatalf("followers page 1 unexpected: ids=%v cursor=%d more=%v err=%v", p1, c1, more1, err)
	}
	p2, c2, more2, err := env.flock.ListFollowerIDs(ctx, hub.ID, c1, 3)
	if err != nil || len(p2) != 2 || more2 || c2 != 0 {
		t.Fatalf("followers page 2 unexpected: ids=%v cursor=%d more=%v err=%v", p2, c2, more2, err)
	}

	// Set up varied relationships for AnnotateUsers:
	// hub follows peers[0] (mutual)
	// hub unfollows peers[1] (followed-by only)
	// hub mutes peers[2] (mutual + muting)
	// hub blocks peers[3] (blocking only, follows severed)
	if _, err := env.flock.Unfollow(ctx, hub.ID, peers[1].ID); err != nil {
		t.Fatalf("unfollow peers[1]: %v", err)
	}
	if err := env.flock.Mute(ctx, hub.ID, peers[2].ID); err != nil {
		t.Fatalf("mute peers[2]: %v", err)
	}
	if err := env.flock.Block(ctx, hub.ID, peers[3].ID); err != nil {
		t.Fatalf("block peers[3]: %v", err)
	}

	// Unauthenticated viewer (nil) leaves all flags nil.
	anonSlice := []*model.User{{ID: hub.ID}, {ID: peers[0].ID}}
	if err := env.flock.AnnotateUsers(ctx, nil, anonSlice); err != nil {
		t.Fatalf("AnnotateUsers nil viewer: %v", err)
	}
	if anonSlice[1].IsFollowing != nil || anonSlice[1].IsFollowedBy != nil {
		t.Fatalf("expected nil flags for unauthenticated viewer, got %+v", anonSlice[1])
	}

	// Authenticated viewer (hub).
	targets := []*model.User{
		{ID: hub.ID},
		{ID: peers[0].ID},
		{ID: peers[1].ID},
		{ID: peers[2].ID},
		{ID: peers[3].ID},
	}
	if err := env.flock.AnnotateUsers(ctx, model.Int64Ptr(hub.ID), targets); err != nil {
		t.Fatalf("AnnotateUsers: %v", err)
	}

	// Self must keep flags nil.
	if targets[0].IsFollowing != nil || targets[0].IsFollowedBy != nil || targets[0].IsBlocking != nil || targets[0].IsMuting != nil {
		t.Fatalf("expected nil flags on self, got %+v", targets[0])
	}

	assertFlags := func(name string, u *model.User, following, followedBy, blocking, muting bool) {
		t.Helper()
		if u.IsFollowing == nil || *u.IsFollowing != following ||
			u.IsFollowedBy == nil || *u.IsFollowedBy != followedBy ||
			u.IsBlocking == nil || *u.IsBlocking != blocking ||
			u.IsMuting == nil || *u.IsMuting != muting {
			t.Fatalf("%s flags mismatch: got following=%v followedBy=%v blocking=%v muting=%v",
				name, ptrBool(u.IsFollowing), ptrBool(u.IsFollowedBy), ptrBool(u.IsBlocking), ptrBool(u.IsMuting))
		}
	}

	assertFlags("peers[0] mutual", targets[1], true, true, false, false)
	assertFlags("peers[1] followedBy", targets[2], false, true, false, false)
	assertFlags("peers[2] muted+mutual", targets[3], true, true, false, true)
	assertFlags("peers[3] blocked", targets[4], false, false, true, false)
}

func TestFlockConcurrentDeadlockFreeAndCounterAccuracy(t *testing.T) {
	env := setupFlockEnv(t)
	ctx := context.Background()
	users := env.createTestUsers(t, 2)
	a, b := users[0], users[1]

	var wg sync.WaitGroup
	errCh := make(chan error, 40)

	for i := 0; i < 10; i++ {
		wg.Add(4)
		go func() {
			defer wg.Done()
			if _, err := env.flock.Follow(ctx, a.ID, b.ID); err != nil && !isAppErr(err, model.ErrCodeBlocked) {
				errCh <- err
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := env.flock.Follow(ctx, b.ID, a.ID); err != nil && !isAppErr(err, model.ErrCodeBlocked) {
				errCh <- err
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := env.flock.Unfollow(ctx, a.ID, b.ID); err != nil {
				errCh <- err
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := env.flock.Unfollow(ctx, b.ID, a.ID); err != nil {
				errCh <- err
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("unexpected concurrent flock error: %v", err)
	}

	// Verify counters in users table match actual active FOLLOW edges in flock_edges.
	var actualAFollowing, actualBFollowing int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM flock_edges WHERE source_id = $1 AND edge_type = 'FOLLOW' AND state = 1
	`, a.ID).Scan(&actualAFollowing); err != nil {
		t.Fatalf("count a following: %v", err)
	}
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM flock_edges WHERE source_id = $1 AND edge_type = 'FOLLOW' AND state = 1
	`, b.ID).Scan(&actualBFollowing); err != nil {
		t.Fatalf("count b following: %v", err)
	}

	aFresh, err := env.users.GetByID(ctx, a.ID)
	if err != nil {
		t.Fatalf("get a: %v", err)
	}
	bFresh, err := env.users.GetByID(ctx, b.ID)
	if err != nil {
		t.Fatalf("get b: %v", err)
	}

	if aFresh.FollowingCount != actualAFollowing || bFresh.FollowerCount != actualAFollowing ||
		bFresh.FollowingCount != actualBFollowing || aFresh.FollowerCount != actualBFollowing {
		t.Fatalf("counter drift detected: actual=(a->b:%d, b->a:%d), stored a=(ing:%d,er:%d) b=(ing:%d,er:%d)",
			actualAFollowing, actualBFollowing,
			aFresh.FollowingCount, aFresh.FollowerCount,
			bFresh.FollowingCount, bFresh.FollowerCount)
	}
}

func isAppErr(err error, code model.ErrorCode) bool {
	var appErr *model.AppError
	return errors.As(err, &appErr) && appErr.Code == code
}

func ptrBool(b *bool) string {
	if b == nil {
		return "<nil>"
	}
	if *b {
		return "true"
	}
	return "false"
}

func waitForFlockBlockingPeer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, holderPID int32, doneCh <-chan error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-doneCh:
			t.Fatalf("expected concurrent Mute to block on tx1 lock (pid=%d), but it exited early with err=%v", holderPID, err)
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
	t.Fatalf("timed out waiting for concurrent Mute to block on tx1 (pid=%d)", holderPID)
}

func TestMuteLockOrder_UsersAscNoDeadlock(t *testing.T) {
	env := setupFlockEnv(t)
	ctx := context.Background()

	users := env.createTestUsers(t, 2)
	lowUser, highUser := users[0], users[1]
	if lowUser.ID > highUser.ID {
		lowUser, highUser = highUser, lowUser
	}

	t.Run("deterministic_mute_higher_to_lower_vs_users_asc_for_update", func(t *testing.T) {
		tx1, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx1: %v", err)
		}
		defer func() { _ = tx1.Rollback(ctx) }()

		var tx1PID int32
		if err := tx1.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&tx1PID); err != nil {
			t.Fatalf("get tx1 pid: %v", err)
		}

		// tx1 holds users(lowUser.ID) FOR UPDATE first (matching Follow/Block/DeleteUserAccount).
		var lockedID int64
		if err := tx1.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, lowUser.ID).Scan(&lockedID); err != nil {
			t.Fatalf("tx1 lock lowUser FOR UPDATE: %v", err)
		}

		// Launch Mute(highUser.ID, lowUser.ID). Without pre-locking users in id ASC order,
		// PG FK triggers on flock_edges acquire users(highUser.ID) BEFORE users(lowUser.ID),
		// causing an immediate deadlock when tx1 subsequently locks users(highUser.ID) FOR UPDATE.
		muteDone := make(chan error, 1)
		go func() {
			muteDone <- env.flock.Mute(ctx, highUser.ID, lowUser.ID)
		}()

		waitForFlockBlockingPeer(t, ctx, env.pool, tx1PID, muteDone)

		lockCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := tx1.QueryRow(lockCtx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, highUser.ID).Scan(&lockedID); err != nil {
			t.Fatalf("tx1 lock highUser FOR UPDATE deadlocked/failed: %v", err)
		}

		if err := tx1.Commit(ctx); err != nil {
			t.Fatalf("commit tx1: %v", err)
		}

		select {
		case err := <-muteDone:
			if err != nil {
				t.Fatalf("Mute failed after tx1 commit: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for Mute to finish after tx1 commit")
		}

		muted, err := env.flock.ListMutedIDs(ctx, highUser.ID)
		if err != nil {
			t.Fatalf("ListMutedIDs: %v", err)
		}
		if len(muted) != 1 || muted[0] != lowUser.ID {
			t.Fatalf("expected muted=[%d], got %v", lowUser.ID, muted)
		}
	})

	t.Run("concurrent_mute_higher_to_lower_vs_follow_and_block", func(t *testing.T) {
		var wg sync.WaitGroup
		errCh := make(chan error, 40)

		for i := 0; i < 10; i++ {
			wg.Add(4)
			go func() {
				defer wg.Done()
				if err := env.flock.Mute(ctx, highUser.ID, lowUser.ID); err != nil {
					errCh <- err
				}
			}()
			go func() {
				defer wg.Done()
				if err := env.flock.Unmute(ctx, highUser.ID, lowUser.ID); err != nil {
					errCh <- err
				}
			}()
			go func() {
				defer wg.Done()
				if _, err := env.flock.Follow(ctx, lowUser.ID, highUser.ID); err != nil && !isAppErr(err, model.ErrCodeBlocked) {
					errCh <- err
				}
			}()
			go func() {
				defer wg.Done()
				if err := env.flock.Block(ctx, lowUser.ID, highUser.ID); err != nil {
					errCh <- err
				}
				if err := env.flock.Unblock(ctx, lowUser.ID, highUser.ID); err != nil {
					errCh <- err
				}
			}()
		}

		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("concurrent Mute/Follow/Block error: %v", err)
		}
	})

	t.Run("mute_missing_user_returns_not_found", func(t *testing.T) {
		missingID := env.sf.MustNextID()
		if err := env.flock.Mute(ctx, highUser.ID, missingID); !isAppErr(err, model.ErrCodeNotFound) {
			t.Fatalf("expected NOT_FOUND muting missing user, got %v", err)
		}
	})
}
