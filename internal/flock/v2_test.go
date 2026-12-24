package flock

import (
	"context"
	"errors"
	"testing"

	"github.com/theesfeld/tersewire/internal/model"
)

func isFlockAppErr(err error, code model.ErrorCode) bool {
	var appErr *model.AppError
	return errors.As(err, &appErr) && appErr.Code == code
}

func TestFlockV2IsFollowingAndGetFollowingMap(t *testing.T) {
	env := setupFlockEnv(t)
	ctx := context.Background()

	users := env.createTestUsers(t, 4)
	alice, bob, carol, dave := users[0], users[1], users[2], users[3]

	// Initially false.
	ok, err := env.flock.IsFollowing(ctx, alice.ID, bob.ID)
	if err != nil || ok {
		t.Fatalf("expected IsFollowing=false initially, got ok=%v err=%v", ok, err)
	}
	// Self is always false.
	ok, err = env.flock.IsFollowing(ctx, alice.ID, alice.ID)
	if err != nil || ok {
		t.Fatalf("expected IsFollowing(self)=false, got ok=%v err=%v", ok, err)
	}

	if _, err := env.flock.Follow(ctx, alice.ID, bob.ID); err != nil {
		t.Fatalf("Follow bob: %v", err)
	}
	if _, err := env.flock.Follow(ctx, alice.ID, carol.ID); err != nil {
		t.Fatalf("Follow carol: %v", err)
	}
	if _, err := env.flock.Follow(ctx, alice.ID, dave.ID); err != nil {
		t.Fatalf("Follow dave: %v", err)
	}
	if _, err := env.flock.Unfollow(ctx, alice.ID, dave.ID); err != nil {
		t.Fatalf("Unfollow dave: %v", err)
	}

	ok, err = env.flock.IsFollowing(ctx, alice.ID, bob.ID)
	if err != nil || !ok {
		t.Fatalf("expected IsFollowing(alice, bob)=true, got ok=%v err=%v", ok, err)
	}
	ok, err = env.flock.IsFollowing(ctx, alice.ID, dave.ID)
	if err != nil || ok {
		t.Fatalf("expected IsFollowing(alice, dave)=false after unfollow, got ok=%v err=%v", ok, err)
	}

	fmap, err := env.flock.GetFollowingMap(ctx, alice.ID, []int64{alice.ID, bob.ID, carol.ID, dave.ID, bob.ID})
	if err != nil {
		t.Fatalf("GetFollowingMap: %v", err)
	}
	if !fmap[bob.ID] || !fmap[carol.ID] || fmap[dave.ID] || fmap[alice.ID] {
		t.Fatalf("unexpected GetFollowingMap result: %+v", fmap)
	}
}

func TestFlockV2FollowRequestsAndAnnotateUsers(t *testing.T) {
	env := setupFlockEnv(t)
	ctx := context.Background()

	users := env.createTestUsers(t, 4)
	alice, bob, carol, dave := users[0], users[1], users[2], users[3]

	// Reject self follow request.
	if _, err := env.flock.RequestFollow(ctx, alice.ID, alice.ID); !isFlockAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for self follow request, got %v", err)
	}

	// Bob and Carol request to follow Alice (protected target).
	created, err := env.flock.RequestFollow(ctx, bob.ID, alice.ID)
	if err != nil || !created {
		t.Fatalf("RequestFollow bob->alice: created=%v err=%v", created, err)
	}
	// Idempotent duplicate request returns created=false.
	createdAgain, err := env.flock.RequestFollow(ctx, bob.ID, alice.ID)
	if err != nil || createdAgain {
		t.Fatalf("duplicate RequestFollow bob->alice: created=%v err=%v", createdAgain, err)
	}
	if _, err := env.flock.RequestFollow(ctx, carol.ID, alice.ID); err != nil {
		t.Fatalf("RequestFollow carol->alice: %v", err)
	}
	if _, err := env.flock.RequestFollow(ctx, dave.ID, alice.ID); err != nil {
		t.Fatalf("RequestFollow dave->alice: %v", err)
	}

	// ListFollowRequests returns all 3 incoming requests.
	reqs, err := env.flock.ListFollowRequests(ctx, alice.ID, 10)
	if err != nil {
		t.Fatalf("ListFollowRequests: %v", err)
	}
	if len(reqs) != 3 {
		t.Fatalf("expected 3 follow requests, got %d", len(reqs))
	}

	// AnnotateUsers batch-populates FollowRequestPending for Bob viewing [Alice, Carol, Bob].
	aliceCopy := alice.PublicCopy()
	carolCopy := carol.PublicCopy()
	bobSelf := bob.PublicCopy()
	if err := env.flock.AnnotateUsers(ctx, &bob.ID, []*model.User{aliceCopy, carolCopy, bobSelf}); err != nil {
		t.Fatalf("AnnotateUsers: %v", err)
	}
	if !aliceCopy.FollowRequestPending {
		t.Fatalf("expected FollowRequestPending=true for alice when viewed by bob")
	}
	if carolCopy.FollowRequestPending {
		t.Fatalf("expected FollowRequestPending=false for carol when viewed by bob")
	}
	if bobSelf.FollowRequestPending {
		t.Fatalf("expected FollowRequestPending=false for self")
	}

	// Dave cancels his own request.
	if err := env.flock.CancelFollowRequest(ctx, dave.ID, alice.ID); err != nil {
		t.Fatalf("CancelFollowRequest: %v", err)
	}

	// Alice declines Carol's request -> no follow edge created.
	if err := env.flock.DeclineFollowRequest(ctx, alice.ID, carol.ID); err != nil {
		t.Fatalf("DeclineFollowRequest: %v", err)
	}
	if following, _ := env.flock.IsFollowing(ctx, carol.ID, alice.ID); following {
		t.Fatalf("declined request must not create follow edge")
	}

	// Alice approves Bob's request -> removes request + creates FOLLOW edge + updates counts.
	approved, err := env.flock.ApproveFollowRequest(ctx, alice.ID, bob.ID)
	if err != nil || !approved {
		t.Fatalf("ApproveFollowRequest: approved=%v err=%v", approved, err)
	}
	// Approving again returns approved=false.
	approvedAgain, err := env.flock.ApproveFollowRequest(ctx, alice.ID, bob.ID)
	if err != nil || approvedAgain {
		t.Fatalf("second ApproveFollowRequest: approved=%v err=%v", approvedAgain, err)
	}

	if following, err := env.flock.IsFollowing(ctx, bob.ID, alice.ID); err != nil || !following {
		t.Fatalf("expected bob following alice after approval, got following=%v err=%v", following, err)
	}
	aliceFresh, _ := env.users.GetByID(ctx, alice.ID)
	bobFresh, _ := env.users.GetByID(ctx, bob.ID)
	if aliceFresh.FollowerCount != 1 || bobFresh.FollowingCount != 1 {
		t.Fatalf("expected follower/following counts 1/1, got %d/%d", aliceFresh.FollowerCount, bobFresh.FollowingCount)
	}

	// AnnotateUsers after approval: IsFollowing=true, FollowRequestPending=false.
	aliceAfter := alice.PublicCopy()
	if err := env.flock.AnnotateUsers(ctx, &bob.ID, []*model.User{aliceAfter}); err != nil {
		t.Fatalf("AnnotateUsers after approval: %v", err)
	}
	if aliceAfter.IsFollowing == nil || !*aliceAfter.IsFollowing || aliceAfter.FollowRequestPending {
		t.Fatalf("expected IsFollowing=true and FollowRequestPending=false after approval, got %+v", aliceAfter)
	}

	// Already following -> RequestFollow is a no-op (created=false).
	createdAlready, err := env.flock.RequestFollow(ctx, bob.ID, alice.ID)
	if err != nil || createdAlready {
		t.Fatalf("expected no-op RequestFollow when already following, got created=%v err=%v", createdAlready, err)
	}

	// Blocking rejects follow requests in both directions and clears any pending requests.
	if _, err := env.flock.RequestFollow(ctx, carol.ID, alice.ID); err != nil {
		t.Fatalf("re-request carol->alice: %v", err)
	}
	if err := env.flock.Block(ctx, alice.ID, carol.ID); err != nil {
		t.Fatalf("Block alice->carol: %v", err)
	}
	reqsAfterBlock, err := env.flock.ListFollowRequests(ctx, alice.ID, 10)
	if err != nil {
		t.Fatalf("ListFollowRequests after block: %v", err)
	}
	if len(reqsAfterBlock) != 0 {
		t.Fatalf("expected 0 follow requests after block, got %d", len(reqsAfterBlock))
	}
	if _, err := env.flock.RequestFollow(ctx, carol.ID, alice.ID); !isFlockAppErr(err, model.ErrCodeBlocked) {
		t.Fatalf("expected BLOCKED error on RequestFollow after block, got %v", err)
	}
	if _, err := env.flock.RequestFollow(ctx, alice.ID, carol.ID); !isFlockAppErr(err, model.ErrCodeBlocked) {
		t.Fatalf("expected BLOCKED error on reverse RequestFollow after block, got %v", err)
	}
}

func TestFlockProtectedFollowBypassAndAtomicApprove(t *testing.T) {
	env := setupFlockEnv(t)
	ctx := context.Background()

	users := env.createTestUsers(t, 4)
	protectedUser, bob, carol, suspendedUser := users[0], users[1], users[2], users[3]

	// Mark protectedUser as protected and suspendedUser as suspended.
	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_protected = TRUE WHERE id = $1`, protectedUser.ID); err != nil {
		t.Fatalf("set protected: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, suspendedUser.ID); err != nil {
		t.Fatalf("set suspended: %v", err)
	}

	// Direct Follow on protected account MUST fail with FORBIDDEN.
	if created, err := env.flock.Follow(ctx, bob.ID, protectedUser.ID); created || !isFlockAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected FORBIDDEN direct Follow on protected account, got created=%v err=%v", created, err)
	}
	if following, _ := env.flock.IsFollowing(ctx, bob.ID, protectedUser.ID); following {
		t.Fatalf("bob must not be following protectedUser after rejected direct Follow")
	}

	// Direct Follow on suspended account MUST fail with NOT_FOUND.
	if created, err := env.flock.Follow(ctx, bob.ID, suspendedUser.ID); created || !isFlockAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND direct Follow on suspended account, got created=%v err=%v", created, err)
	}

	// RequestFollow + ApproveFollowRequest succeeds atomically for protected account.
	if created, err := env.flock.RequestFollow(ctx, bob.ID, protectedUser.ID); err != nil || !created {
		t.Fatalf("RequestFollow bob->protectedUser: created=%v err=%v", created, err)
	}
	if approved, err := env.flock.ApproveFollowRequest(ctx, protectedUser.ID, bob.ID); err != nil || !approved {
		t.Fatalf("ApproveFollowRequest bob->protectedUser: approved=%v err=%v", approved, err)
	}
	if following, err := env.flock.IsFollowing(ctx, bob.ID, protectedUser.ID); err != nil || !following {
		t.Fatalf("expected bob following protectedUser after approval, got following=%v err=%v", following, err)
	}

	// Atomic rollback test: if followLockedTx fails during ApproveFollowRequest (e.g., due to a
	// concurrent block), the follow_requests row MUST NOT be lost!
	if created, err := env.flock.RequestFollow(ctx, carol.ID, protectedUser.ID); err != nil || !created {
		t.Fatalf("RequestFollow carol->protectedUser: created=%v err=%v", created, err)
	}
	// Insert a BLOCK edge directly to simulate a block racing with approval.
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
		VALUES ($1, $2, 'BLOCK', 1, 999999)
	`, carol.ID, protectedUser.ID); err != nil {
		t.Fatalf("insert synthetic block edge: %v", err)
	}
	if approved, err := env.flock.ApproveFollowRequest(ctx, protectedUser.ID, carol.ID); approved || !isFlockAppErr(err, model.ErrCodeBlocked) {
		t.Fatalf("expected BLOCKED on ApproveFollowRequest with active block, got approved=%v err=%v", approved, err)
	}
	// Verify follow_requests row was rolled back intact and NOT lost.
	reqs, err := env.flock.ListFollowRequests(ctx, protectedUser.ID, 10)
	if err != nil {
		t.Fatalf("ListFollowRequests after rolled-back approval: %v", err)
	}
	foundCarol := false
	for _, r := range reqs {
		if r.RequesterID == carol.ID {
			foundCarol = true
		}
	}
	if !foundCarol {
		t.Fatalf("expected carol's follow_requests row to be preserved on rollback, got %+v", reqs)
	}
}

func TestFlockRequestFollowRejectsSuspendedTarget(t *testing.T) {
	env := setupFlockEnv(t)
	ctx := context.Background()

	users := env.createTestUsers(t, 2)
	requester, suspendedProtected := users[0], users[1]

	if _, err := env.pool.Exec(ctx, `
		UPDATE users
		SET is_protected = TRUE, suspended_at = NOW()
		WHERE id = $1
	`, suspendedProtected.ID); err != nil {
		t.Fatalf("mark target protected and suspended: %v", err)
	}

	created, err := env.flock.RequestFollow(ctx, requester.ID, suspendedProtected.ID)
	if created {
		t.Fatalf("expected created=false when requesting to follow suspended target")
	}
	var appErr *model.AppError
	if !errors.As(err, &appErr) || appErr.Status != 404 || appErr.Code != model.ErrCodeNotFound {
		t.Fatalf("expected 404 NOT_FOUND on RequestFollow to suspended target, got %v", err)
	}

	var rowCount int
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM follow_requests WHERE requester_id = $1 AND target_id = $2
	`, requester.ID, suspendedProtected.ID).Scan(&rowCount); err != nil {
		t.Fatalf("count follow_requests: %v", err)
	}
	if rowCount != 0 {
		t.Fatalf("expected 0 follow_requests rows created for suspended target, got %d", rowCount)
	}
}

