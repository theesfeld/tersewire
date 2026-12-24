package tweetypie_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/flock"
	"github.com/theesfeld/tersewire/internal/gizmoduck"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

func isTweetypieAppErr(err error, code model.ErrorCode) bool {
	var appErr *model.AppError
	return errors.As(err, &appErr) && appErr.Code == code
}

func TestTweetypieV2PollsCreateVoteAndBatchHydrate(t *testing.T) {
	env := setupTweetypieEnv(t)
	alice := env.createUser(t, "poll_alice")
	bob := env.createUser(t, "poll_bob")
	carol := env.createUser(t, "poll_carol")

	// Validation errors.
	badPolls := []struct {
		name string
		in   *model.CreatePollInput
	}{
		{"too_few_options", &model.CreatePollInput{Options: []string{"Only one"}, DurationMin: 60}},
		{"too_many_options", &model.CreatePollInput{Options: []string{"1", "2", "3", "4", "5"}, DurationMin: 60}},
		{"empty_option", &model.CreatePollInput{Options: []string{"Yes", "   "}, DurationMin: 60}},
		{"option_too_long", &model.CreatePollInput{Options: []string{"Yes", strings.Repeat("x", 51)}, DurationMin: 60}},
		{"duration_too_short", &model.CreatePollInput{Options: []string{"Yes", "No"}, DurationMin: 59}},
		{"duration_too_long", &model.CreatePollInput{Options: []string{"Yes", "No"}, DurationMin: 10081}},
	}
	for _, tc := range badPolls {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{
				Body: "Pick one?",
				Poll: tc.in,
			})
			if !isTweetypieAppErr(err, model.ErrCodeValidationError) {
				t.Fatalf("expected validation error for %s, got %v", tc.name, err)
			}
		})
	}

	// Create valid poll post.
	pollPost, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{
		Body: "Favorite systems language?",
		Poll: &model.CreatePollInput{
			Options:     []string{"Go", "Rust", "C"},
			DurationMin: 120,
		},
	})
	if err != nil {
		t.Fatalf("CreatePost with poll: %v", err)
	}
	if pollPost.Poll == nil || len(pollPost.Poll.Options) != 3 || pollPost.Poll.TotalVotes != 0 || pollPost.Poll.Expired || pollPost.Poll.ViewerVote != nil {
		t.Fatalf("unexpected initial poll: %+v", pollPost.Poll)
	}

	// Plain post alongside poll post for batch hydration check.
	plainPost, err := env.svc.CreatePost(env.ctx, bob.ID, tweetypie.CreatePostInput{Body: "No poll here"})
	if err != nil {
		t.Fatalf("CreatePost plain: %v", err)
	}

	// Bob votes option 0 ("Go"), Carol votes option 1 ("Rust").
	votedBob, err := env.svc.VotePoll(env.ctx, bob.ID, pollPost.ID, 0)
	if err != nil {
		t.Fatalf("VotePoll bob: %v", err)
	}
	if votedBob.TotalVotes != 1 || votedBob.ViewerVote == nil || *votedBob.ViewerVote != 0 || votedBob.Options[0].VoteCount != 1 || votedBob.Options[0].Percent != 100 {
		t.Fatalf("unexpected poll after bob vote: %+v", votedBob)
	}

	// Duplicate vote by Bob is rejected cleanly without incrementing vote_count.
	if _, err := env.svc.VotePoll(env.ctx, bob.ID, pollPost.ID, 1); !isTweetypieAppErr(err, model.ErrCodeConflict) {
		t.Fatalf("expected CONFLICT on duplicate vote, got %v", err)
	}

	// Invalid option index rejected.
	if _, err := env.svc.VotePoll(env.ctx, carol.ID, pollPost.ID, 3); !isTweetypieAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for nonexistent option 3, got %v", err)
	}

	votedCarol, err := env.svc.VotePoll(env.ctx, carol.ID, pollPost.ID, 1)
	if err != nil {
		t.Fatalf("VotePoll carol: %v", err)
	}
	if votedCarol.TotalVotes != 2 || votedCarol.ViewerVote == nil || *votedCarol.ViewerVote != 1 || votedCarol.Options[0].Percent != 50 || votedCarol.Options[1].Percent != 50 {
		t.Fatalf("unexpected poll after carol vote: %+v", votedCarol)
	}

	// Batch HydratePosts hydrates polls for multiple posts + viewer-specific ViewerVote.
	hydratedForBob, err := env.svc.HydratePosts(env.ctx, []int64{pollPost.ID, plainPost.ID}, &bob.ID)
	if err != nil {
		t.Fatalf("HydratePosts bob: %v", err)
	}
	if hydratedForBob[plainPost.ID].Poll != nil {
		t.Fatalf("expected nil poll on plain post")
	}
	pBob := hydratedForBob[pollPost.ID].Poll
	if pBob == nil || pBob.TotalVotes != 2 || pBob.ViewerVote == nil || *pBob.ViewerVote != 0 {
		t.Fatalf("unexpected hydrated poll for bob: %+v", pBob)
	}

	// Guest sees TotalVotes=2 and ViewerVote=nil.
	hydratedGuest, err := env.svc.HydratePosts(env.ctx, []int64{pollPost.ID}, nil)
	if err != nil {
		t.Fatalf("HydratePosts guest: %v", err)
	}
	if hydratedGuest[pollPost.ID].Poll.ViewerVote != nil {
		t.Fatalf("expected nil ViewerVote for guest")
	}

	// Expire poll -> voting returns POLL_CLOSED (422) and hydration reports Expired=true.
	if _, err := env.db.Exec(env.ctx, `UPDATE polls SET expires_at = NOW() - INTERVAL '1 minute' WHERE post_id = $1`, pollPost.ID); err != nil {
		t.Fatalf("expire poll: %v", err)
	}
	if _, err := env.svc.VotePoll(env.ctx, alice.ID, pollPost.ID, 2); !isTweetypieAppErr(err, model.ErrCodePollClosed) {
		t.Fatalf("expected POLL_CLOSED on expired poll, got %v", err)
	}
	hydratedExpired, err := env.svc.HydratePosts(env.ctx, []int64{pollPost.ID}, &alice.ID)
	if err != nil {
		t.Fatalf("HydratePosts expired: %v", err)
	}
	if !hydratedExpired[pollPost.ID].Poll.Expired {
		t.Fatalf("expected Expired=true after expiry")
	}
}

func TestTweetypieV2EditPostAndEditHistory(t *testing.T) {
	env := setupTweetypieEnv(t)
	alice := env.createUser(t, "edit_alice")
	bob := env.createUser(t, "edit_bob")

	post, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{
		Body: "Hello #v1 world",
	})
	if err != nil {
		t.Fatalf("CreatePost: %v", err)
	}

	// Non-owner cannot edit.
	if _, err := env.svc.EditPost(env.ctx, bob.ID, post.ID, "Hacked", 15); !isTweetypieAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected forbidden for non-owner edit, got %v", err)
	}

	// Bare repost cannot be edited.
	repost, err := env.svc.Repost(env.ctx, bob.ID, post.ID)
	if err != nil {
		t.Fatalf("Repost: %v", err)
	}
	if _, err := env.svc.EditPost(env.ctx, bob.ID, repost.ID, "Nope", 15); !isTweetypieAppErr(err, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error editing bare repost, got %v", err)
	}

	// First edit updates body, hashtags, mentions, edited_at, edit_count, and invalidates Redis cache.
	edited1, err := env.svc.EditPost(env.ctx, alice.ID, post.ID, "Hello #v2 @"+bob.Handle, 15)
	if err != nil {
		t.Fatalf("EditPost 1: %v", err)
	}
	if edited1.Body != "Hello #v2 @"+bob.Handle || edited1.EditCount != 1 || edited1.EditedAt == nil {
		t.Fatalf("unexpected edited1: %+v", edited1)
	}
	if len(edited1.Entities.Hashtags) != 1 || edited1.Entities.Hashtags[0] != "v2" {
		t.Fatalf("unexpected edited1 hashtags: %+v", edited1.Entities.Hashtags)
	}

	// Verify post_hashtags and post_mentions tables were refreshed cleanly.
	var oldTagCount, newTagCount, mentionCount int
	_ = env.db.QueryRow(env.ctx, `SELECT COUNT(*) FROM post_hashtags WHERE post_id = $1 AND tag = 'v1'`, post.ID).Scan(&oldTagCount)
	_ = env.db.QueryRow(env.ctx, `SELECT COUNT(*) FROM post_hashtags WHERE post_id = $1 AND tag = 'v2'`, post.ID).Scan(&newTagCount)
	_ = env.db.QueryRow(env.ctx, `SELECT COUNT(*) FROM post_mentions WHERE post_id = $1 AND mentioned_user_id = $2`, post.ID, bob.ID).Scan(&mentionCount)
	if oldTagCount != 0 || newTagCount != 1 || mentionCount != 1 {
		t.Fatalf("expected hashtags (v1=0, v2=1) and mention=1, got (%d, %d, %d)", oldTagCount, newTagCount, mentionCount)
	}

	// Second edit appends another chronological snapshot.
	edited2, err := env.svc.EditPost(env.ctx, alice.ID, post.ID, "Hello #v3 final", 15)
	if err != nil {
		t.Fatalf("EditPost 2: %v", err)
	}
	if edited2.EditCount != 2 {
		t.Fatalf("expected EditCount=2, got %d", edited2.EditCount)
	}

	// GetEditHistory returns chronological snapshots ["Hello #v1 world", "Hello #v2 @..."].
	history, err := env.svc.GetEditHistory(env.ctx, post.ID, &bob.ID)
	if err != nil {
		t.Fatalf("GetEditHistory: %v", err)
	}
	if len(history) != 2 {
		t.Fatalf("expected 2 edit snapshots, got %d", len(history))
	}
	if history[0].PreviousBody != "Hello #v1 world" || history[1].PreviousBody != "Hello #v2 @"+bob.Handle {
		t.Fatalf("unexpected edit history order/content: %+v", history)
	}

	// Blocked user cannot view edit history.
	env.graph.setBlock(alice.ID, bob.ID)
	if _, err := env.svc.GetEditHistory(env.ctx, post.ID, &bob.ID); !isTweetypieAppErr(err, model.ErrCodeBlocked) {
		t.Fatalf("expected BLOCKED on GetEditHistory, got %v", err)
	}

	// Expired edit window returns EDIT_WINDOW_EXPIRED (403).
	if _, err := env.db.Exec(env.ctx, `UPDATE posts SET created_at = NOW() - INTERVAL '20 minutes' WHERE id = $1`, post.ID); err != nil {
		t.Fatalf("backdate created_at: %v", err)
	}
	if _, err := env.svc.EditPost(env.ctx, alice.ID, post.ID, "Too late", 15); !isTweetypieAppErr(err, model.ErrCodeEditWindowExpired) {
		t.Fatalf("expected EDIT_WINDOW_EXPIRED, got %v", err)
	}
}

func TestTweetypieV2ProtectedVisibilityAndCountryTag(t *testing.T) {
	env := setupTweetypieEnv(t)
	ctx := env.ctx

	// Wire real Gizmoduck + Flock + Tweetypie for end-to-end protected visibility and ShowCountryTag tests.
	userSvc := gizmoduck.New(env.db, env.rdb, env.sf, &config.Config{SessionTTL: time.Hour})
	flockSvc := flock.New(env.db, env.rdb)
	postSvc := tweetypie.New(env.db, env.rdb, env.sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, userSvc, flockSvc, nil, nil, nil)

	suf := time.Now().UnixNano() % 1_000_000_000
	var seq atomic.Int64
	reg := func(prefix string) *model.User {
		n := seq.Add(1)
		h := fmt.Sprintf("%s_%d_%d", prefix, suf, n)
		u, _, err := userSvc.Register(ctx, h, h+"@tersewire.local", "password1234", prefix)
		if err != nil {
			t.Fatalf("Register %s: %v", prefix, err)
		}
		env.mu.Lock()
		env.userIDs = append(env.userIDs, u.ID)
		env.mu.Unlock()
		return u
	}

	protectedAuthor := reg("prot")
	follower := reg("foll")
	stranger := reg("strg")
	publicUser := reg("publ")

	// Mark protectedAuthor as protected and set OriginCountry="JP".
	protTrue := true
	if _, err := userSvc.UpdateAccountSettings(ctx, protectedAuthor.ID, gizmoduck.AccountSettingsPatch{IsProtected: &protTrue}); err != nil {
		t.Fatalf("UpdateAccountSettings: %v", err)
	}
	if err := userSvc.SetOriginCountry(ctx, protectedAuthor.ID, "jp"); err != nil {
		t.Fatalf("SetOriginCountry: %v", err)
	}
	if err := userSvc.SetOriginCountry(ctx, publicUser.ID, "de"); err != nil {
		t.Fatalf("SetOriginCountry public: %v", err)
	}

	// Approved follower follows protectedAuthor via follow request approval.
	if _, err := flockSvc.RequestFollow(ctx, follower.ID, protectedAuthor.ID); err != nil {
		t.Fatalf("RequestFollow: %v", err)
	}
	if approved, err := flockSvc.ApproveFollowRequest(ctx, protectedAuthor.ID, follower.ID); err != nil || !approved {
		t.Fatalf("ApproveFollowRequest: approved=%v err=%v", approved, err)
	}

	// Protected author creates a post and edits it once.
	secretPost, err := postSvc.CreatePost(ctx, protectedAuthor.ID, tweetypie.CreatePostInput{
		Body: "Protected secret v1",
	})
	if err != nil {
		t.Fatalf("CreatePost secret: %v", err)
	}
	if _, err := postSvc.EditPost(ctx, protectedAuthor.ID, secretPost.ID, "Protected secret v2", 15); err != nil {
		t.Fatalf("EditPost secret: %v", err)
	}

	// Public user creates a root post, and protected author replies to it.
	pubRoot, err := postSvc.CreatePost(ctx, publicUser.ID, tweetypie.CreatePostInput{
		Body: "Public root post",
	})
	if err != nil {
		t.Fatalf("CreatePost pubRoot: %v", err)
	}
	protReply, err := postSvc.CreatePost(ctx, protectedAuthor.ID, tweetypie.CreatePostInput{
		Body:            "Protected reply",
		InReplyToPostID: &pubRoot.ID,
	})
	if err != nil {
		t.Fatalf("CreatePost protReply: %v", err)
	}

	// 1. HydratePosts / GetPost visibility:
	// Guest & stranger cannot see secretPost.
	if hGuest, err := postSvc.HydratePosts(ctx, []int64{secretPost.ID}, nil); err != nil || len(hGuest) != 0 {
		t.Fatalf("expected secretPost hidden from guest, got len=%d err=%v", len(hGuest), err)
	}
	if hStranger, err := postSvc.HydratePosts(ctx, []int64{secretPost.ID}, &stranger.ID); err != nil || len(hStranger) != 0 {
		t.Fatalf("expected secretPost hidden from stranger, got len=%d err=%v", len(hStranger), err)
	}
	// Self & approved follower CAN see secretPost.
	if hSelf, err := postSvc.HydratePosts(ctx, []int64{secretPost.ID}, &protectedAuthor.ID); err != nil || hSelf[secretPost.ID] == nil {
		t.Fatalf("expected secretPost visible to self, got err=%v", err)
	}
	if hFollower, err := postSvc.HydratePosts(ctx, []int64{secretPost.ID}, &follower.ID); err != nil || hFollower[secretPost.ID] == nil {
		t.Fatalf("expected secretPost visible to follower, got err=%v", err)
	}

	// 2. GetThread hides protected focal post and protected replies from stranger, shows them to follower.
	if _, err := postSvc.GetThread(ctx, secretPost.ID, &stranger.ID, 0, 20); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected GetThread on protected focal to return NOT_FOUND for stranger, got %v", err)
	}
	if thFoll, err := postSvc.GetThread(ctx, secretPost.ID, &follower.ID, 0, 20); err != nil || thFoll.Post.ID != secretPost.ID {
		t.Fatalf("expected GetThread on protected focal visible to follower, got err=%v", err)
	}
	thPubStranger, err := postSvc.GetThread(ctx, pubRoot.ID, &stranger.ID, 0, 20)
	if err != nil {
		t.Fatalf("GetThread pubRoot stranger: %v", err)
	}
	if len(thPubStranger.Replies) != 0 {
		t.Fatalf("expected protected reply hidden from stranger in GetThread, got %d replies", len(thPubStranger.Replies))
	}
	thPubFollower, err := postSvc.GetThread(ctx, pubRoot.ID, &follower.ID, 0, 20)
	if err != nil {
		t.Fatalf("GetThread pubRoot follower: %v", err)
	}
	if len(thPubFollower.Replies) != 1 || thPubFollower.Replies[0].ID != protReply.ID {
		t.Fatalf("expected protected reply visible to follower in GetThread, got %+v", thPubFollower.Replies)
	}

	// 3. GetEditHistory enforces protected visibility.
	if _, err := postSvc.GetEditHistory(ctx, secretPost.ID, nil); !isTweetypieAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected forbidden on protected edit history for guest, got %v", err)
	}
	if _, err := postSvc.GetEditHistory(ctx, secretPost.ID, &stranger.ID); !isTweetypieAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected forbidden on protected edit history for stranger, got %v", err)
	}
	if hist, err := postSvc.GetEditHistory(ctx, secretPost.ID, &follower.ID); err != nil || len(hist) != 1 {
		t.Fatalf("expected edit history visible to follower, got len=%d err=%v", len(hist), err)
	}

	// 4. ShowCountryTag policy on hydrated post authors: OFF by default, ON when toggled!
	pubDefault, err := postSvc.GetPost(ctx, pubRoot.ID, nil)
	if err != nil {
		t.Fatalf("GetPost pubRoot default: %v", err)
	}
	if pubDefault.Author.OriginCountry != "" {
		t.Fatalf("expected empty OriginCountry by default, got %q", pubDefault.Author.OriginCountry)
	}

	var showFlag atomic.Bool
	showFlag.Store(true)
	userSvc.SetShowCountryTagFunc(showFlag.Load)
	postSvc.SetShowCountryTagFunc(showFlag.Load)

	pubEnabled, err := postSvc.GetPost(ctx, pubRoot.ID, nil)
	if err != nil {
		t.Fatalf("GetPost pubRoot enabled: %v", err)
	}
	if pubEnabled.Author.OriginCountry != "DE" {
		t.Fatalf("expected OriginCountry=DE when ShowCountryTag enabled, got %q", pubEnabled.Author.OriginCountry)
	}

	// Even if userSvc returns OriginCountry, flipping tweetypie toggle OFF strips it on post authors!
	postSvc.SetShowCountryTagFunc(func() bool { return false })
	pubStripped, err := postSvc.GetPost(ctx, pubRoot.ID, nil)
	if err != nil {
		t.Fatalf("GetPost pubRoot stripped: %v", err)
	}
	if pubStripped.Author.OriginCountry != "" {
		t.Fatalf("expected OriginCountry stripped when tweetypie ShowCountryTag=false, got %q", pubStripped.Author.OriginCountry)
	}
}

type failingUserStore struct {
	err error
}

func (f *failingUserStore) GetByID(_ context.Context, _ int64) (*model.User, error) {
	return nil, f.err
}

func (f *failingUserStore) BatchGetByIDs(_ context.Context, _ []int64) (map[int64]*model.User, error) {
	return nil, f.err
}

func (f *failingUserStore) BatchGetByHandles(_ context.Context, _ []string) (map[string]*model.User, error) {
	return nil, f.err
}

func TestTweetypieProtectedRepliesQuotesRepostsAndFailClosed(t *testing.T) {
	env := setupTweetypieEnv(t)
	ctx := env.ctx

	userSvc := gizmoduck.New(env.db, env.rdb, env.sf, &config.Config{SessionTTL: time.Hour})
	flockSvc := flock.New(env.db, env.rdb)
	postSvc := tweetypie.New(env.db, env.rdb, env.sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, userSvc, flockSvc, nil, nil, nil)

	suf := time.Now().UnixNano() % 1_000_000_000
	var seq atomic.Int64
	reg := func(prefix string) *model.User {
		n := seq.Add(1)
		h := fmt.Sprintf("prq_%s_%d_%d", prefix, suf, n)
		u, _, err := userSvc.Register(ctx, h, h+"@tersewire.local", "password1234", prefix)
		if err != nil {
			t.Fatalf("Register %s: %v", prefix, err)
		}
		env.mu.Lock()
		env.userIDs = append(env.userIDs, u.ID)
		env.mu.Unlock()
		return u
	}

	protAuthor := reg("prot")
	follower := reg("foll")
	stranger := reg("strg")

	protTrue := true
	if _, err := userSvc.UpdateAccountSettings(ctx, protAuthor.ID, gizmoduck.AccountSettingsPatch{IsProtected: &protTrue}); err != nil {
		t.Fatalf("UpdateAccountSettings: %v", err)
	}
	if _, err := flockSvc.RequestFollow(ctx, follower.ID, protAuthor.ID); err != nil {
		t.Fatalf("RequestFollow: %v", err)
	}
	if approved, err := flockSvc.ApproveFollowRequest(ctx, protAuthor.ID, follower.ID); err != nil || !approved {
		t.Fatalf("ApproveFollowRequest: approved=%v err=%v", approved, err)
	}

	protPost, err := postSvc.CreatePost(ctx, protAuthor.ID, tweetypie.CreatePostInput{
		Body: "Protected post for reply/quote/repost checks",
	})
	if err != nil {
		t.Fatalf("CreatePost protPost: %v", err)
	}

	// Stranger cannot reply to or quote protected author's post.
	if _, err := postSvc.CreatePost(ctx, stranger.ID, tweetypie.CreatePostInput{
		Body:            "Unauthorized reply",
		InReplyToPostID: &protPost.ID,
	}); !isTweetypieAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected FORBIDDEN for stranger reply to protected post, got %v", err)
	}
	if _, err := postSvc.CreatePost(ctx, stranger.ID, tweetypie.CreatePostInput{
		Body:      "Unauthorized quote",
		QuoteOfID: &protPost.ID,
	}); !isTweetypieAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected FORBIDDEN for stranger quote of protected post, got %v", err)
	}

	// Approved follower CAN reply to and quote protected author's post.
	if _, err := postSvc.CreatePost(ctx, follower.ID, tweetypie.CreatePostInput{
		Body:            "Authorized follower reply",
		InReplyToPostID: &protPost.ID,
	}); err != nil {
		t.Fatalf("expected follower reply to succeed, got %v", err)
	}
	if _, err := postSvc.CreatePost(ctx, follower.ID, tweetypie.CreatePostInput{
		Body:      "Authorized follower quote",
		QuoteOfID: &protPost.ID,
	}); err != nil {
		t.Fatalf("expected follower quote to succeed, got %v", err)
	}

	// Neither stranger NOR approved follower may repost a protected account's post.
	if _, err := postSvc.Repost(ctx, stranger.ID, protPost.ID); !isTweetypieAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected FORBIDDEN for stranger repost of protected post, got %v", err)
	}
	if _, err := postSvc.Repost(ctx, follower.ID, protPost.ID); !isTweetypieAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected FORBIDDEN for follower repost of protected post, got %v", err)
	}
	// Protected author CAN repost their own post.
	if _, err := postSvc.Repost(ctx, protAuthor.ID, protPost.ID); err != nil {
		t.Fatalf("expected self-repost by protected author to succeed, got %v", err)
	}

	// Fail-closed check: if UserStore fails during checkAuthorVisibility, access MUST fail with error.
	dbErr := errors.New("simulated user store outage")
	failSvc := tweetypie.New(env.db, env.rdb, env.sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, &failingUserStore{err: dbErr}, flockSvc, nil, nil, nil)
	if _, err := failSvc.GetEditHistory(ctx, protPost.ID, &stranger.ID); !errors.Is(err, dbErr) {
		t.Fatalf("expected fail-closed error wrapping dbErr on GetEditHistory, got %v", err)
	}
	if _, err := failSvc.CreatePost(ctx, stranger.ID, tweetypie.CreatePostInput{
		Body:            "Should fail closed",
		InReplyToPostID: &protPost.ID,
	}); !errors.Is(err, dbErr) {
		t.Fatalf("expected fail-closed error wrapping dbErr on CreatePost reply, got %v", err)
	}
}

func TestRepostBareRepostAuthorVisibilityCheck(t *testing.T) {
	env := setupTweetypieEnv(t)
	ctx := env.ctx

	userSvc := gizmoduck.New(env.db, env.rdb, env.sf, &config.Config{SessionTTL: time.Hour})
	flockSvc := flock.New(env.db, env.rdb)
	postSvc := tweetypie.New(env.db, env.rdb, env.sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, userSvc, flockSvc, nil, nil, nil)

	suf := time.Now().UnixNano() % 1_000_000_000
	var seq atomic.Int64
	reg := func(prefix string) *model.User {
		n := seq.Add(1)
		h := fmt.Sprintf("brv_%s_%d_%d", prefix, suf, n)
		u, _, err := userSvc.Register(ctx, h, h+"@tersewire.local", "password1234", prefix)
		if err != nil {
			t.Fatalf("Register %s: %v", prefix, err)
		}
		env.mu.Lock()
		env.userIDs = append(env.userIDs, u.ID)
		env.mu.Unlock()
		return u
	}

	pubAuthor := reg("pub")
	protReposter := reg("prot")
	blockedReposter := reg("blk")
	follower := reg("foll")
	stranger := reg("strg")

	protTrue := true
	if _, err := userSvc.UpdateAccountSettings(ctx, protReposter.ID, gizmoduck.AccountSettingsPatch{IsProtected: &protTrue}); err != nil {
		t.Fatalf("UpdateAccountSettings: %v", err)
	}
	if _, err := flockSvc.RequestFollow(ctx, follower.ID, protReposter.ID); err != nil {
		t.Fatalf("RequestFollow: %v", err)
	}
	if approved, err := flockSvc.ApproveFollowRequest(ctx, protReposter.ID, follower.ID); err != nil || !approved {
		t.Fatalf("ApproveFollowRequest: approved=%v err=%v", approved, err)
	}
	if err := flockSvc.Block(ctx, blockedReposter.ID, stranger.ID); err != nil {
		t.Fatalf("Block: %v", err)
	}

	pubPost, err := postSvc.CreatePost(ctx, pubAuthor.ID, tweetypie.CreatePostInput{
		Body: "Public original post for bare-repost visibility check",
	})
	if err != nil {
		t.Fatalf("CreatePost pubPost: %v", err)
	}

	protRepost, err := postSvc.Repost(ctx, protReposter.ID, pubPost.ID)
	if err != nil {
		t.Fatalf("Repost by protReposter: %v", err)
	}
	blockedRepost, err := postSvc.Repost(ctx, blockedReposter.ID, pubPost.ID)
	if err != nil {
		t.Fatalf("Repost by blockedReposter: %v", err)
	}

	// Stranger cannot repost through a protected account's bare repost.
	if _, err := postSvc.Repost(ctx, stranger.ID, protRepost.ID); !isTweetypieAppErr(err, model.ErrCodeForbidden) {
		t.Fatalf("expected FORBIDDEN when stranger reposts protected bare repost, got %v", err)
	}

	// Stranger cannot repost through a blocked account's bare repost.
	if _, err := postSvc.Repost(ctx, stranger.ID, blockedRepost.ID); !isTweetypieAppErr(err, model.ErrCodeBlocked) {
		t.Fatalf("expected BLOCKED when stranger reposts blocked user's bare repost, got %v", err)
	}

	// Approved follower of protReposter CAN repost through protRepost, resolving to pubPost.
	follRepost, err := postSvc.Repost(ctx, follower.ID, protRepost.ID)
	if err != nil {
		t.Fatalf("expected approved follower repost of protRepost to succeed, got %v", err)
	}
	if follRepost.RepostOfID == nil || *follRepost.RepostOfID != pubPost.ID {
		t.Fatalf("expected follower repost to resolve to root post %d, got %v", pubPost.ID, follRepost.RepostOfID)
	}
}

func TestHydratePostsPrunesDeletedAuthorsAndBareReposts(t *testing.T) {
	env := setupTweetypieEnv(t)
	ctx := env.ctx

	userSvc := gizmoduck.New(env.db, env.rdb, env.sf, &config.Config{SessionTTL: time.Hour})
	flockSvc := flock.New(env.db, env.rdb)
	postSvc := tweetypie.New(env.db, env.rdb, env.sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, userSvc, flockSvc, nil, nil, nil)

	suf := time.Now().UnixNano() % 1_000_000_000
	var seq atomic.Int64
	reg := func(prefix string) *model.User {
		n := seq.Add(1)
		h := fmt.Sprintf("delauth_%s_%d_%d", prefix, suf, n)
		u, _, err := userSvc.Register(ctx, h, h+"@tersewire.local", "password1234", prefix)
		if err != nil {
			t.Fatalf("Register %s: %v", prefix, err)
		}
		env.mu.Lock()
		env.userIDs = append(env.userIDs, u.ID)
		env.mu.Unlock()
		return u
	}

	deletedAuthor := reg("gone")
	reposter := reg("reposter")
	quoter := reg("quoter")
	viewer := reg("viewer")

	origPost, err := postSvc.CreatePost(ctx, deletedAuthor.ID, tweetypie.CreatePostInput{
		Body: "Post from soon-to-be-deleted author",
	})
	if err != nil {
		t.Fatalf("CreatePost origPost: %v", err)
	}
	bareRepost, err := postSvc.Repost(ctx, reposter.ID, origPost.ID)
	if err != nil {
		t.Fatalf("Repost origPost: %v", err)
	}
	quotePost, err := postSvc.CreatePost(ctx, quoter.ID, tweetypie.CreatePostInput{
		Body:      "Quoting deleted author's post",
		QuoteOfID: &origPost.ID,
	})
	if err != nil {
		t.Fatalf("CreatePost quotePost: %v", err)
	}
	normalPost, err := postSvc.CreatePost(ctx, quoter.ID, tweetypie.CreatePostInput{
		Body: "Normal post from surviving author",
	})
	if err != nil {
		t.Fatalf("CreatePost normalPost: %v", err)
	}

	// Ensure all posts are warm in Redis cache before deleting the author.
	if _, err := postSvc.HydratePosts(ctx, []int64{origPost.ID, bareRepost.ID, quotePost.ID, normalPost.ID}, &viewer.ID); err != nil {
		t.Fatalf("warm HydratePosts: %v", err)
	}

	// Simulate permanent user deletion where stale post:{id} keys still sit in Redis,
	// while the user row and user cache entry are gone.
	if _, err := env.db.Exec(ctx, `DELETE FROM users WHERE id = $1`, deletedAuthor.ID); err != nil {
		t.Fatalf("delete user row: %v", err)
	}
	_ = env.rdb.Del(ctx, fmt.Sprintf("user:%d", deletedAuthor.ID), "user:handle:"+strings.ToLower(deletedAuthor.Handle)).Err()

	// Confirm the stale cached post key is still present in Redis for this hydrator defense test.
	if exists := env.rdb.Exists(ctx, tweetypie.PostCacheKey(origPost.ID)).Val(); exists == 0 {
		t.Fatalf("expected stale Redis cache key %s to exist for hydrator test", tweetypie.PostCacheKey(origPost.ID))
	}

	hydrated, err := postSvc.HydratePosts(ctx, []int64{origPost.ID, bareRepost.ID, quotePost.ID, normalPost.ID}, &viewer.ID)
	if err != nil {
		t.Fatalf("HydratePosts after author deletion: %v", err)
	}

	if p, ok := hydrated[origPost.ID]; ok {
		t.Fatalf("expected cached post of deleted author to be dropped, got %+v", p)
	}
	if p, ok := hydrated[bareRepost.ID]; ok {
		t.Fatalf("expected bare repost targeting deleted-author post to be dropped, got %+v", p)
	}
	qp, ok := hydrated[quotePost.ID]
	if !ok || qp == nil {
		t.Fatalf("expected quote post by surviving author to remain hydrated")
	}
	if qp.Author == nil || qp.Author.ID != quoter.ID {
		t.Fatalf("expected quote post author to be quoter, got %+v", qp.Author)
	}
	if qp.QuoteOf != nil {
		t.Fatalf("expected quoted target from deleted author to be pruned (QuoteOf=nil), got %+v", qp.QuoteOf)
	}
	np, ok := hydrated[normalPost.ID]
	if !ok || np == nil || np.Author == nil || np.Author.ID != quoter.ID {
		t.Fatalf("expected normal post to remain hydrated with author, got %+v", np)
	}
}

func TestSuspendedAuthorBlockedAcrossVisibilityAndRepost(t *testing.T) {
	env := setupTweetypieEnv(t)
	ctx := env.ctx

	author := env.createUser(t, "susp_author")
	viewer := env.createUser(t, "susp_viewer")

	post, err := env.svc.CreatePost(ctx, author.ID, tweetypie.CreatePostInput{
		Body: "Original post before suspension",
	})
	if err != nil {
		t.Fatalf("CreatePost: %v", err)
	}
	if _, err := env.svc.EditPost(ctx, author.ID, post.ID, "Edited post before suspension", 15); err != nil {
		t.Fatalf("EditPost: %v", err)
	}

	pollPost, err := env.svc.CreatePost(ctx, author.ID, tweetypie.CreatePostInput{
		Body: "Poll before suspension",
		Poll: &model.CreatePollInput{
			Options:     []string{"Alpha", "Beta"},
			DurationMin: 120,
		},
	})
	if err != nil {
		t.Fatalf("CreatePost poll: %v", err)
	}

	// Suspend author in DB, stub user store, and evict Redis user cache.
	if _, err := env.db.Exec(ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, author.ID); err != nil {
		t.Fatalf("suspend author: %v", err)
	}
	now := time.Now().UTC()
	suspAuthorCopy := *author
	suspAuthorCopy.SuspendedAt = &now
	env.users.add(&suspAuthorCopy)
	_ = env.rdb.Del(ctx, fmt.Sprintf("user:%d", author.ID)).Err()

	// 1. UserStore-backed service path (s.users != nil):
	if _, err := env.svc.CreatePost(ctx, viewer.ID, tweetypie.CreatePostInput{
		Body:            "replying to suspended",
		InReplyToPostID: &post.ID,
	}); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND replying to suspended author (users store), got %v", err)
	}
	if _, err := env.svc.CreatePost(ctx, viewer.ID, tweetypie.CreatePostInput{
		Body:      "quoting suspended",
		QuoteOfID: &post.ID,
	}); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND quoting suspended author (users store), got %v", err)
	}
	if _, err := env.svc.Repost(ctx, viewer.ID, post.ID); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND reposting suspended author, got %v", err)
	}
	if _, err := env.svc.VotePoll(ctx, viewer.ID, pollPost.ID, 0); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND voting on suspended author's poll (users store), got %v", err)
	}
	if _, err := env.svc.GetEditHistory(ctx, post.ID, &viewer.ID); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND viewing suspended author's edit history (users store), got %v", err)
	}

	// 2. DB-fallback path (s.users == nil):
	dbFallbackSvc := tweetypie.New(env.db, env.rdb, env.sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, nil, env.graph, nil, nil, nil)
	if _, err := dbFallbackSvc.CreatePost(ctx, viewer.ID, tweetypie.CreatePostInput{
		Body:            "replying to suspended via db fallback",
		InReplyToPostID: &post.ID,
	}); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND replying to suspended author (DB fallback), got %v", err)
	}
	if _, err := dbFallbackSvc.VotePoll(ctx, viewer.ID, pollPost.ID, 0); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND voting on suspended author's poll (DB fallback), got %v", err)
	}
	if _, err := dbFallbackSvc.GetEditHistory(ctx, post.ID, &viewer.ID); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected NOT_FOUND viewing suspended author's edit history (DB fallback), got %v", err)
	}
}

type publicOnlyUserStore struct {
	inner *gizmoduck.Service
}

func (p *publicOnlyUserStore) GetByID(ctx context.Context, id int64) (*model.User, error) {
	u, err := p.inner.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return u.PublicCopy(), nil
}

func (p *publicOnlyUserStore) BatchGetByIDs(ctx context.Context, ids []int64) (map[int64]*model.User, error) {
	return p.inner.BatchGetByIDs(ctx, ids)
}

func (p *publicOnlyUserStore) BatchGetByHandles(ctx context.Context, handles []string) (map[string]*model.User, error) {
	return p.inner.BatchGetByHandles(ctx, handles)
}

func TestHydratePostsFiltersSuspendedAuthorsAndBareReposts(t *testing.T) {
	env := setupTweetypieEnv(t)
	ctx := env.ctx

	userSvc := gizmoduck.New(env.db, env.rdb, env.sf, &config.Config{SessionTTL: time.Hour})
	flockSvc := flock.New(env.db, env.rdb)
	postSvc := tweetypie.New(env.db, env.rdb, env.sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, userSvc, flockSvc, nil, nil, nil)

	suf := time.Now().UnixNano() % 1_000_000_000
	var seq atomic.Int64
	reg := func(prefix string) *model.User {
		n := seq.Add(1)
		h := fmt.Sprintf("susph_%s_%d_%d", prefix, suf, n)
		u, _, err := userSvc.Register(ctx, h, h+"@tersewire.local", "password1234", prefix)
		if err != nil {
			t.Fatalf("Register %s: %v", prefix, err)
		}
		env.mu.Lock()
		env.userIDs = append(env.userIDs, u.ID)
		env.mu.Unlock()
		return u
	}

	suspAuthor := reg("susp")
	reposter := reg("repost")
	quoter := reg("quote")
	viewer := reg("view")

	origPost, err := postSvc.CreatePost(ctx, suspAuthor.ID, tweetypie.CreatePostInput{
		Body: "Post from soon-to-be-suspended author",
	})
	if err != nil {
		t.Fatalf("CreatePost origPost: %v", err)
	}
	bareRepost, err := postSvc.Repost(ctx, reposter.ID, origPost.ID)
	if err != nil {
		t.Fatalf("Repost origPost: %v", err)
	}
	quotePost, err := postSvc.CreatePost(ctx, quoter.ID, tweetypie.CreatePostInput{
		Body:      "Quoting soon-to-be-suspended author",
		QuoteOfID: &origPost.ID,
	})
	if err != nil {
		t.Fatalf("CreatePost quotePost: %v", err)
	}
	normalPost, err := postSvc.CreatePost(ctx, quoter.ID, tweetypie.CreatePostInput{
		Body: "Surviving root post",
	})
	if err != nil {
		t.Fatalf("CreatePost normalPost: %v", err)
	}
	suspReply, err := postSvc.CreatePost(ctx, suspAuthor.ID, tweetypie.CreatePostInput{
		Body:            "Reply from soon-to-be-suspended author",
		InReplyToPostID: &normalPost.ID,
	})
	if err != nil {
		t.Fatalf("CreatePost suspReply: %v", err)
	}

	// Warm post and user caches before suspending.
	if _, err := postSvc.HydratePosts(ctx, []int64{origPost.ID, bareRepost.ID, quotePost.ID, normalPost.ID, suspReply.ID}, &viewer.ID); err != nil {
		t.Fatalf("warm HydratePosts: %v", err)
	}

	// Suspend suspAuthor in PostgreSQL and invalidate their user cache entry.
	if _, err := env.db.Exec(ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, suspAuthor.ID); err != nil {
		t.Fatalf("suspend user: %v", err)
	}
	userSvc.InvalidateUserCache(ctx, suspAuthor.ID)

	// 1. Gizmoduck BatchGetSuspendedIDs works on both cold cache miss (PG) and warm Redis JSON.
	coldSusp, err := userSvc.BatchGetSuspendedIDs(ctx, []int64{suspAuthor.ID, reposter.ID, quoter.ID})
	if err != nil {
		t.Fatalf("BatchGetSuspendedIDs cold: %v", err)
	}
	if !coldSusp[suspAuthor.ID] || coldSusp[reposter.ID] || coldSusp[quoter.ID] {
		t.Fatalf("unexpected cold BatchGetSuspendedIDs: %+v", coldSusp)
	}
	// Populate Redis user:{id} cache via BatchGetByIDs (stores full JSON before PublicCopy).
	if _, err := userSvc.BatchGetByIDs(ctx, []int64{suspAuthor.ID, reposter.ID, quoter.ID}); err != nil {
		t.Fatalf("BatchGetByIDs: %v", err)
	}
	warmSusp, err := userSvc.BatchGetSuspendedIDs(ctx, []int64{suspAuthor.ID, reposter.ID, quoter.ID})
	if err != nil {
		t.Fatalf("BatchGetSuspendedIDs warm: %v", err)
	}
	if !warmSusp[suspAuthor.ID] || warmSusp[reposter.ID] || warmSusp[quoter.ID] {
		t.Fatalf("unexpected warm BatchGetSuspendedIDs: %+v", warmSusp)
	}

	// 2. HydratePosts via real Gizmoduck (suspendedBatchChecker) drops suspended posts & bare reposts.
	hydrated, err := postSvc.HydratePosts(ctx, []int64{origPost.ID, bareRepost.ID, quotePost.ID, normalPost.ID, suspReply.ID}, &viewer.ID)
	if err != nil {
		t.Fatalf("HydratePosts after suspension: %v", err)
	}
	if _, ok := hydrated[origPost.ID]; ok {
		t.Fatalf("expected suspended author's post %d to be dropped", origPost.ID)
	}
	if _, ok := hydrated[suspReply.ID]; ok {
		t.Fatalf("expected suspended author's reply %d to be dropped", suspReply.ID)
	}
	if _, ok := hydrated[bareRepost.ID]; ok {
		t.Fatalf("expected bare repost %d of suspended author's post to be dropped", bareRepost.ID)
	}
	qp := hydrated[quotePost.ID]
	if qp == nil || qp.Author == nil || qp.Author.ID != quoter.ID {
		t.Fatalf("expected quotePost by surviving author to remain hydrated, got %+v", qp)
	}
	if qp.QuoteOf != nil {
		t.Fatalf("expected QuoteOf targeting suspended author to be pruned, got %+v", qp.QuoteOf)
	}
	if hydrated[normalPost.ID] == nil {
		t.Fatalf("expected normalPost to remain hydrated")
	}

	// 3. GetPost and GetThread drop suspended posts and replies cleanly.
	if _, err := postSvc.GetPost(ctx, origPost.ID, &viewer.ID); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected GetPost on suspended post to return NOT_FOUND, got %v", err)
	}
	if _, err := postSvc.GetPost(ctx, bareRepost.ID, &viewer.ID); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected GetPost on bare repost of suspended post to return NOT_FOUND, got %v", err)
	}
	if _, err := postSvc.GetThread(ctx, origPost.ID, &viewer.ID, 0, 20); !isTweetypieAppErr(err, model.ErrCodeNotFound) {
		t.Fatalf("expected GetThread on suspended focal post to return NOT_FOUND, got %v", err)
	}
	th, err := postSvc.GetThread(ctx, normalPost.ID, &viewer.ID, 0, 20)
	if err != nil {
		t.Fatalf("GetThread normalPost: %v", err)
	}
	if len(th.Replies) != 0 {
		t.Fatalf("expected suspended reply excluded from GetThread, got %+v", th.Replies)
	}

	// 4. Fallback path: UserStore without suspendedBatchChecker (stripping SuspendedAt) uses DB fallback.
	fallbackStoreSvc := tweetypie.New(env.db, env.rdb, env.sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, &publicOnlyUserStore{inner: userSvc}, flockSvc, nil, nil, nil)
	hFallback, err := fallbackStoreSvc.HydratePosts(ctx, []int64{origPost.ID, bareRepost.ID, normalPost.ID}, &viewer.ID)
	if err != nil {
		t.Fatalf("HydratePosts fallback store: %v", err)
	}
	if _, ok := hFallback[origPost.ID]; ok {
		t.Fatalf("expected fallback store to drop suspended post %d", origPost.ID)
	}
	if _, ok := hFallback[bareRepost.ID]; ok {
		t.Fatalf("expected fallback store to drop bare repost %d of suspended post", bareRepost.ID)
	}
	if hFallback[normalPost.ID] == nil {
		t.Fatalf("expected fallback store to keep normalPost")
	}

	// 5. DB-only fallback (s.users == nil) also drops suspended posts & bare reposts.
	nilUserSvc := tweetypie.New(env.db, env.rdb, env.sf, &config.Config{PostMaxChars: 256, MaxMediaPerPost: 4}, nil, flockSvc, nil, nil, nil)
	hNilUser, err := nilUserSvc.HydratePosts(ctx, []int64{origPost.ID, bareRepost.ID, normalPost.ID}, &viewer.ID)
	if err != nil {
		t.Fatalf("HydratePosts nil user store: %v", err)
	}
	if _, ok := hNilUser[origPost.ID]; ok || hNilUser[bareRepost.ID] != nil || hNilUser[normalPost.ID] == nil {
		t.Fatalf("unexpected nil-user-store hydration: %+v", hNilUser)
	}

	// 6. Restoring suspAuthor makes their posts and bare reposts visible again.
	if _, err := env.db.Exec(ctx, `UPDATE users SET suspended_at = NULL WHERE id = $1`, suspAuthor.ID); err != nil {
		t.Fatalf("restore user: %v", err)
	}
	userSvc.InvalidateUserCache(ctx, suspAuthor.ID)

	restored, err := postSvc.HydratePosts(ctx, []int64{origPost.ID, bareRepost.ID}, &viewer.ID)
	if err != nil {
		t.Fatalf("HydratePosts after restore: %v", err)
	}
	if restored[origPost.ID] == nil || restored[bareRepost.ID] == nil {
		t.Fatalf("expected origPost and bareRepost visible after restore, got %+v", restored)
	}
}




