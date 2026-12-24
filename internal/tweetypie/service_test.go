package tweetypie_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
	"github.com/theesfeld/tersewire/internal/tweetypie"
)

// --- Unit Tests (pure, no DB required) ---

func TestCountGraphemes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want int
	}{
		{"empty", "", 0},
		{"ascii", "hello world", 11},
		{"combining_acute_nfc", "e\u0301", 1},
		{"precomposed_acute", "\u00e9", 1},
		{"cafe_decomposed", "cafe\u0301", 4},
		{"zwj_family_emoji", "👨‍👩‍👧‍👦", 1},
		{"flag_emoji", "🇺🇸", 1},
		{"skin_tone_wave", "👋🏽", 1},
		{"mixed_emoji_and_text", "Hi 👨‍👩‍👧‍👦 🇺🇸!", 7},
		{"exactly_256_zwj", strings.Repeat("👨‍👩‍👧‍👦", 256), 256},
		{"257_graphemes", strings.Repeat("a", 256) + "👋🏽", 257},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tweetypie.CountGraphemes(tc.in); got != tc.want {
				t.Fatalf("CountGraphemes(%q) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestExtractEntities(t *testing.T) {
	t.Parallel()

	body := "Hello @Ada and @ada and @bob_2! Email me at test@example.com. " +
		"Tags: #GoLang #golang #TerseWire #2026. " +
		"Links: https://tersewire.com/docs/@fake#anchor, (https://en.wikipedia.org/wiki/Foo_(bar)), " +
		"https://tersewire.com/docs/@fake#anchor."

	got := tweetypie.ExtractEntities(body)

	wantMentions := []string{"Ada", "bob_2"}
	if !equalStrings(got.Mentions, wantMentions) {
		t.Fatalf("Mentions = %v, want %v", got.Mentions, wantMentions)
	}

	wantHashtags := []string{"golang", "tersewire", "2026"}
	if !equalStrings(got.Hashtags, wantHashtags) {
		t.Fatalf("Hashtags = %v, want %v", got.Hashtags, wantHashtags)
	}

	wantURLs := []string{
		"https://tersewire.com/docs/@fake#anchor",
		"https://en.wikipedia.org/wiki/Foo_(bar)",
	}
	if !equalStrings(got.URLs, wantURLs) {
		t.Fatalf("URLs = %v, want %v", got.URLs, wantURLs)
	}

	// Empty body yields non-nil empty slices.
	empty := tweetypie.ExtractEntities("")
	if empty.Mentions == nil || empty.Hashtags == nil || empty.URLs == nil {
		t.Fatalf("expected non-nil empty slices for empty body, got %+v", empty)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// --- Test Doubles for Consumer Interfaces ---

type stubUserStore struct {
	mu          sync.RWMutex
	byID        map[int64]*model.User
	byHandle    map[string]*model.User
	batchIDCall int
}

func newStubUserStore() *stubUserStore {
	return &stubUserStore{
		byID:     make(map[int64]*model.User),
		byHandle: make(map[string]*model.User),
	}
}

func (s *stubUserStore) add(u *model.User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[u.ID] = u
	s.byHandle[strings.ToLower(u.Handle)] = u
}

func (s *stubUserStore) GetByID(_ context.Context, id int64) (*model.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.byID[id]
	if !ok {
		return nil, model.ErrNotFound("user not found")
	}
	cp := *u
	return &cp, nil
}

func (s *stubUserStore) BatchGetByIDs(_ context.Context, ids []int64) (map[int64]*model.User, error) {
	s.mu.Lock()
	s.batchIDCall++
	s.mu.Unlock()

	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[int64]*model.User, len(ids))
	for _, id := range ids {
		if u, ok := s.byID[id]; ok {
			cp := *u
			out[id] = &cp
		}
	}
	return out, nil
}

func (s *stubUserStore) BatchGetByHandles(_ context.Context, handles []string) (map[string]*model.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]*model.User, len(handles))
	for _, h := range handles {
		lower := strings.ToLower(h)
		if u, ok := s.byHandle[lower]; ok {
			cp := *u
			out[lower] = &cp
		}
	}
	return out, nil
}

type stubGraphStore struct {
	mu       sync.RWMutex
	blocked  map[[2]int64]bool
	excluded map[int64]map[int64]struct{}
}

func newStubGraphStore() *stubGraphStore {
	return &stubGraphStore{
		blocked:  make(map[[2]int64]bool),
		excluded: make(map[int64]map[int64]struct{}),
	}
}

func (g *stubGraphStore) setBlock(a, b int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.blocked[[2]int64{a, b}] = true
	g.blocked[[2]int64{b, a}] = true
	if g.excluded[a] == nil {
		g.excluded[a] = make(map[int64]struct{})
	}
	if g.excluded[b] == nil {
		g.excluded[b] = make(map[int64]struct{})
	}
	g.excluded[a][b] = struct{}{}
	g.excluded[b][a] = struct{}{}
}

func (g *stubGraphStore) setMute(viewer, target int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.excluded[viewer] == nil {
		g.excluded[viewer] = make(map[int64]struct{})
	}
	g.excluded[viewer][target] = struct{}{}
}

func (g *stubGraphStore) IsBlockedEitherWay(_ context.Context, a, b int64) (bool, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.blocked[[2]int64{a, b}], nil
}

func (g *stubGraphStore) GetExcludedAuthorIDs(_ context.Context, viewerID int64) (map[int64]struct{}, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make(map[int64]struct{})
	for uid := range g.excluded[viewerID] {
		out[uid] = struct{}{}
	}
	return out, nil
}

type stubMediaStore struct {
	db     *pgxpool.Pool
	mu     sync.RWMutex
	owners map[int64]int64
}

func newStubMediaStore(db *pgxpool.Pool) *stubMediaStore {
	return &stubMediaStore{
		db:     db,
		owners: make(map[int64]int64),
	}
}

func (m *stubMediaStore) ValidateOwnership(_ context.Context, ownerID int64, mediaIDs []int64) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, mid := range mediaIDs {
		owner, ok := m.owners[mid]
		if !ok {
			return model.ErrNotFound("media not found")
		}
		if owner != ownerID {
			return model.ErrForbidden("media belongs to another user")
		}
	}
	return nil
}

func (m *stubMediaStore) BatchGetByPostIDs(ctx context.Context, postIDs []int64) (map[int64][]model.Media, error) {
	out := make(map[int64][]model.Media)
	if len(postIDs) == 0 {
		return out, nil
	}
	rows, err := m.db.Query(ctx, `
		SELECT pm.post_id, m.id, m.storage_key, m.mime_type, m.width, m.height, m.alt_text
		FROM post_media pm
		JOIN media m ON m.id = pm.media_id
		WHERE pm.post_id = ANY($1::bigint[])
		ORDER BY pm.post_id, pm.position ASC
	`, postIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var postID int64
		var item model.Media
		var key string
		if err := rows.Scan(&postID, &item.ID, &key, &item.MimeType, &item.Width, &item.Height, &item.AltText); err != nil {
			return nil, err
		}
		item.URL = "/media/" + key
		out[postID] = append(out[postID], item)
	}
	return out, rows.Err()
}

type recordedPostEvent struct {
	post             *model.Post
	mentionedUserIDs []int64
}

type stubPostHook struct {
	mu      sync.Mutex
	created []recordedPostEvent
	deleted []*model.Post
}

func (h *stubPostHook) OnPostCreated(_ context.Context, post *model.Post, mentionedUserIDs []int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cp := *post
	h.created = append(h.created, recordedPostEvent{post: &cp, mentionedUserIDs: append([]int64(nil), mentionedUserIDs...)})
}

func (h *stubPostHook) OnPostDeleted(_ context.Context, post *model.Post) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cp := *post
	h.deleted = append(h.deleted, &cp)
}

type recordedNotif struct {
	recipientID int64
	actorID     int64
	notifType   string
	postID      *int64
}

type stubNotifyHook struct {
	mu     sync.Mutex
	events []recordedNotif
}

func (n *stubNotifyHook) Notify(_ context.Context, recipientID, actorID int64, notifType string, postID *int64) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	var pid *int64
	if postID != nil {
		v := *postID
		pid = &v
	}
	n.events = append(n.events, recordedNotif{
		recipientID: recipientID,
		actorID:     actorID,
		notifType:   notifType,
		postID:      pid,
	})
	return nil
}

// --- Integration Test Harness ---

type testEnv struct {
	ctx        context.Context
	db         *pgxpool.Pool
	rdb        *redis.Client
	sf         *snowflake.Generator
	svc        *tweetypie.Service
	users      *stubUserStore
	graph      *stubGraphStore
	media      *stubMediaStore
	postHook   *stubPostHook
	notifyHook *stubNotifyHook

	mu          sync.Mutex
	userIDs     []int64
	redisKeys   []string
	dirtyFields []string
}

func setupTweetypieEnv(t *testing.T) *testEnv {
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

	sf, err := snowflake.New(1, 11)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}

	cfg := &config.Config{
		PostMaxChars:    256,
		MaxMediaPerPost: 4,
	}

	users := newStubUserStore()
	graph := newStubGraphStore()
	media := newStubMediaStore(db)
	postHook := &stubPostHook{}
	notifyHook := &stubNotifyHook{}

	svc := tweetypie.New(db, rdb, sf, cfg, users, graph, media, postHook, notifyHook)

	env := &testEnv{
		ctx:        ctx,
		db:         db,
		rdb:        rdb,
		sf:         sf,
		svc:        svc,
		users:      users,
		graph:      graph,
		media:      media,
		postHook:   postHook,
		notifyHook: notifyHook,
	}

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()

		env.mu.Lock()
		uids := append([]int64(nil), env.userIDs...)
		rkeys := append([]string(nil), env.redisKeys...)
		dfields := append([]string(nil), env.dirtyFields...)
		env.mu.Unlock()

		if len(uids) > 0 {
			// Also collect post cache keys before cascading user delete.
			rows, err := db.Query(cleanCtx, `SELECT id FROM posts WHERE author_id = ANY($1::bigint[])`, uids)
			if err == nil {
				for rows.Next() {
					var pid int64
					if rows.Scan(&pid) == nil {
						rkeys = append(rkeys, tweetypie.PostCacheKey(pid))
					}
				}
				rows.Close()
			}
			_, _ = db.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1::bigint[])`, uids)
		}
		if len(rkeys) > 0 {
			_ = rdb.Del(cleanCtx, rkeys...).Err()
		}
		if len(dfields) > 0 {
			_ = rdb.HDel(cleanCtx, tweetypie.ViewsDirtyKey, dfields...).Err()
		}
	})

	return env
}

func (e *testEnv) createUser(t *testing.T, prefix string) *model.User {
	t.Helper()
	id := e.sf.MustNextID()
	handle := fmt.Sprintf("%s_%d", prefix, id%100000000)
	if len(handle) > 30 {
		handle = handle[:30]
	}
	email := fmt.Sprintf("%s@test.tersewire.local", handle)
	display := "User " + prefix

	var createdAt time.Time
	err := e.db.QueryRow(e.ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name)
		VALUES ($1, $2, $3, $4, 'testhash', $5)
		RETURNING created_at
	`, id, handle, strings.ToLower(handle), email, display).Scan(&createdAt)
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}

	u := &model.User{
		ID:          id,
		Handle:      handle,
		DisplayName: display,
		CreatedAt:   createdAt,
	}
	e.users.add(u)

	e.mu.Lock()
	e.userIDs = append(e.userIDs, id)
	e.redisKeys = append(e.redisKeys, fmt.Sprintf("user:%d", id))
	e.mu.Unlock()

	return u
}

func (e *testEnv) createMedia(t *testing.T, ownerID int64, alt string) int64 {
	t.Helper()
	id := e.sf.MustNextID()
	key := fmt.Sprintf("%d.png", id)
	_, err := e.db.Exec(e.ctx, `
		INSERT INTO media (id, owner_id, storage_key, mime_type, width, height, size_bytes, alt_text)
		VALUES ($1, $2, $3, 'image/png', 800, 600, 12345, $4)
	`, id, ownerID, key, alt)
	if err != nil {
		t.Fatalf("insert test media: %v", err)
	}
	e.media.mu.Lock()
	e.media.owners[id] = ownerID
	e.media.mu.Unlock()
	return id
}

func assertAppErrorCode(t *testing.T, err error, wantStatus int, wantCode model.ErrorCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error (%d %s), got nil", wantStatus, wantCode)
	}
	var appErr *model.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *model.AppError (%d %s), got %T: %v", wantStatus, wantCode, err, err)
	}
	if appErr.Status != wantStatus || appErr.Code != wantCode {
		t.Fatalf("got AppError (%d %s: %s), want (%d %s)", appErr.Status, appErr.Code, appErr.Message, wantStatus, wantCode)
	}
}

// --- Integration Tests ---

func TestCreatePostValidationAndEntities(t *testing.T) {
	env := setupTweetypieEnv(t)
	alice := env.createUser(t, "alice")
	bob := env.createUser(t, "bob")

	// 1. Empty post rejected
	_, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: "   "})
	assertAppErrorCode(t, err, http.StatusUnprocessableEntity, model.ErrCodePostEmpty)

	// 2. 257 graphemes rejected
	tooLong := strings.Repeat("👨‍👩‍👧‍👦", 257)
	_, err = env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: tooLong})
	assertAppErrorCode(t, err, http.StatusUnprocessableEntity, model.ErrCodePostTooLong)

	// 3. Exactly 256 ZWJ emoji graphemes succeeds
	exact256 := strings.Repeat("👨‍👩‍👧‍👦", 256)
	p256, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: exact256})
	if err != nil {
		t.Fatalf("CreatePost 256 ZWJ graphemes failed: %v", err)
	}
	if p256.ConversationID != p256.ID {
		t.Fatalf("expected conversation_id == id, got %d vs %d", p256.ConversationID, p256.ID)
	}

	// 3b. 1-grapheme Zalgo combining-mark bomb rejected with 422 POST_TOO_LONG
	zalgoBomb := "a" + strings.Repeat("\u0301", 3000)
	if got := tweetypie.CountGraphemes(zalgoBomb); got != 1 {
		t.Fatalf("expected 1 grapheme for Zalgo bomb, got %d", got)
	}
	_, err = env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: zalgoBomb})
	assertAppErrorCode(t, err, http.StatusUnprocessableEntity, model.ErrCodePostTooLong)

	// 4. Too many media IDs (>4) rejected
	m1 := env.createMedia(t, alice.ID, "img 1")
	m2 := env.createMedia(t, alice.ID, "img 2")
	m3 := env.createMedia(t, alice.ID, "img 3")
	m4 := env.createMedia(t, alice.ID, "img 4")
	m5 := env.createMedia(t, alice.ID, "img 5")
	_, err = env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{
		Body:     "too many images",
		MediaIDs: []int64{m1, m2, m3, m4, m5},
	})
	assertAppErrorCode(t, err, http.StatusUnprocessableEntity, model.ErrCodeValidationError)

	// 5. Media owned by another user rejected
	bobMedia := env.createMedia(t, bob.ID, "bob img")
	_, err = env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{
		Body:     "stolen image",
		MediaIDs: []int64{bobMedia},
	})
	assertAppErrorCode(t, err, http.StatusForbidden, model.ErrCodeForbidden)

	// 6. Media-only post (empty body) succeeds
	mediaOnly, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{
		MediaIDs: []int64{m1, m2},
	})
	if err != nil {
		t.Fatalf("CreatePost media-only failed: %v", err)
	}
	if len(mediaOnly.Media) != 2 || mediaOnly.Media[0].ID != m1 || mediaOnly.Media[1].ID != m2 {
		t.Fatalf("expected 2 media attachments in order, got %+v", mediaOnly.Media)
	}

	// 7. Post with mentions, hashtags, URLs, and media writes all tables, Redis cache, and fires hooks
	body := fmt.Sprintf("Hey @%s check #TerseWire #golang https://tersewire.com", bob.Handle)
	post, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{
		Body:     body,
		MediaIDs: []int64{m3},
	})
	if err != nil {
		t.Fatalf("CreatePost with entities failed: %v", err)
	}

	if post.Author == nil || post.Author.ID != alice.ID {
		t.Fatalf("expected hydrated author %d, got %+v", alice.ID, post.Author)
	}
	if !equalStrings(post.Entities.Hashtags, []string{"tersewire", "golang"}) {
		t.Fatalf("unexpected hashtags: %v", post.Entities.Hashtags)
	}

	// Check DB side-effects: post_hashtags, post_mentions, users.post_count
	var hashCount, mentionCount, userPostCount int
	if err := env.db.QueryRow(env.ctx, `SELECT COUNT(*) FROM post_hashtags WHERE post_id = $1`, post.ID).Scan(&hashCount); err != nil || hashCount != 2 {
		t.Fatalf("expected 2 post_hashtags rows, got %d (err=%v)", hashCount, err)
	}
	if err := env.db.QueryRow(env.ctx, `SELECT COUNT(*) FROM post_mentions WHERE post_id = $1 AND mentioned_user_id = $2`, post.ID, bob.ID).Scan(&mentionCount); err != nil || mentionCount != 1 {
		t.Fatalf("expected 1 post_mentions row for bob, got %d (err=%v)", mentionCount, err)
	}
	if err := env.db.QueryRow(env.ctx, `SELECT post_count FROM users WHERE id = $1`, alice.ID).Scan(&userPostCount); err != nil || userPostCount != 3 {
		t.Fatalf("expected alice post_count=3, got %d (err=%v)", userPostCount, err)
	}

	// Verify Redis cache populated
	exists, err := env.rdb.Exists(env.ctx, tweetypie.PostCacheKey(post.ID)).Result()
	if err != nil || exists != 1 {
		t.Fatalf("expected Redis key %s to exist, got %d (err=%v)", tweetypie.PostCacheKey(post.ID), exists, err)
	}

	// Verify hooks fired
	env.postHook.mu.Lock()
	lastCreated := env.postHook.created[len(env.postHook.created)-1]
	env.postHook.mu.Unlock()
	if lastCreated.post.ID != post.ID || len(lastCreated.mentionedUserIDs) != 1 || lastCreated.mentionedUserIDs[0] != bob.ID {
		t.Fatalf("unexpected PostHook event: %+v", lastCreated)
	}

	env.notifyHook.mu.Lock()
	foundMentionNotif := false
	for _, ev := range env.notifyHook.events {
		if ev.recipientID == bob.ID && ev.actorID == alice.ID && ev.notifType == string(model.NotificationMention) && ev.postID != nil && *ev.postID == post.ID {
			foundMentionNotif = true
		}
	}
	env.notifyHook.mu.Unlock()
	if !foundMentionNotif {
		t.Fatalf("expected MENTION notification for bob")
	}
}

func TestRepliesAndThreadPagination(t *testing.T) {
	env := setupTweetypieEnv(t)
	alice := env.createUser(t, "alice")
	bob := env.createUser(t, "bob")
	carol := env.createUser(t, "carol")

	root, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: "Root post"})
	if err != nil {
		t.Fatalf("create root: %v", err)
	}

	r1, err := env.svc.CreatePost(env.ctx, bob.ID, tweetypie.CreatePostInput{
		Body:            "First level reply",
		InReplyToPostID: &root.ID,
	})
	if err != nil {
		t.Fatalf("create r1: %v", err)
	}
	if r1.ConversationID != root.ID {
		t.Fatalf("expected r1 conversation_id=%d, got %d", root.ID, r1.ConversationID)
	}
	if r1.InReplyToHandle != alice.Handle {
		t.Fatalf("expected r1 in_reply_to_handle=%q, got %q", alice.Handle, r1.InReplyToHandle)
	}

	r2, err := env.svc.CreatePost(env.ctx, carol.ID, tweetypie.CreatePostInput{
		Body:            "Second level reply",
		InReplyToPostID: &r1.ID,
	})
	if err != nil {
		t.Fatalf("create r2: %v", err)
	}
	if r2.ConversationID != root.ID {
		t.Fatalf("expected r2 conversation_id=%d, got %d", root.ID, r2.ConversationID)
	}

	// Add 3 chronological direct replies to r2
	var childIDs []int64
	for i := 1; i <= 3; i++ {
		c, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{
			Body:            fmt.Sprintf("Child reply %d", i),
			InReplyToPostID: &r2.ID,
		})
		if err != nil {
			t.Fatalf("create child %d: %v", i, err)
		}
		childIDs = append(childIDs, c.ID)
	}

	// Fetch thread page 1 (limit 2)
	page1, err := env.svc.GetThread(env.ctx, r2.ID, &alice.ID, 0, 2)
	if err != nil {
		t.Fatalf("GetThread page 1: %v", err)
	}
	if len(page1.Ancestors) != 2 || page1.Ancestors[0].ID != root.ID || page1.Ancestors[1].ID != r1.ID {
		t.Fatalf("expected root-first ancestors [%d, %d], got %+v", root.ID, r1.ID, page1.Ancestors)
	}
	if page1.Post == nil || page1.Post.ID != r2.ID || page1.Post.ReplyCount != 3 {
		t.Fatalf("expected focal r2 with reply_count=3, got %+v", page1.Post)
	}
	if !page1.HasMore || page1.NextCursor == "" {
		t.Fatalf("expected HasMore=true and non-empty NextCursor, got %+v", page1)
	}
	if len(page1.Replies) != 2 || page1.Replies[0].ID != childIDs[0] || page1.Replies[1].ID != childIDs[1] {
		t.Fatalf("unexpected page1 replies: %+v", page1.Replies)
	}

	// Fetch thread page 2 using cursor
	cursor, err := snowflake.ParseID(page1.NextCursor)
	if err != nil {
		t.Fatalf("ParseID(NextCursor): %v", err)
	}
	page2, err := env.svc.GetThread(env.ctx, r2.ID, &alice.ID, cursor, 2)
	if err != nil {
		t.Fatalf("GetThread page 2: %v", err)
	}
	if page2.HasMore || page2.NextCursor != "" {
		t.Fatalf("expected HasMore=false on last page, got %+v", page2)
	}
	if len(page2.Replies) != 1 || page2.Replies[0].ID != childIDs[2] {
		t.Fatalf("expected final reply %d, got %+v", childIDs[2], page2.Replies)
	}

	// Bidirectional block prevents replying
	env.graph.setBlock(alice.ID, bob.ID)
	if _, err := env.db.Exec(env.ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
		VALUES ($1, $2, 'BLOCK', 1, 1000)
		ON CONFLICT (source_id, edge_type, destination_id) DO UPDATE SET state = 1
	`, alice.ID, bob.ID); err != nil {
		t.Fatalf("insert block edge: %v", err)
	}
	_, err = env.svc.CreatePost(env.ctx, bob.ID, tweetypie.CreatePostInput{
		Body:            "blocked reply",
		InReplyToPostID: &root.ID,
	})
	assertAppErrorCode(t, err, http.StatusForbidden, model.ErrCodeBlocked)
}

func TestRepostIdempotencyQuoteAndSoftDelete(t *testing.T) {
	env := setupTweetypieEnv(t)
	alice := env.createUser(t, "alice")
	bob := env.createUser(t, "bob")
	carol := env.createUser(t, "carol")

	orig, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: "Original signal"})
	if err != nil {
		t.Fatalf("create orig: %v", err)
	}

	// Bob reposts orig twice — must be strictly idempotent
	rp1, err := env.svc.Repost(env.ctx, bob.ID, orig.ID)
	if err != nil {
		t.Fatalf("first repost: %v", err)
	}
	if rp1.RepostOfID == nil || *rp1.RepostOfID != orig.ID {
		t.Fatalf("expected repost_of_id=%d, got %v", orig.ID, rp1.RepostOfID)
	}
	if rp1.RepostOf == nil || rp1.RepostOf.RepostCount != 1 {
		t.Fatalf("expected hydrated RepostOf with repost_count=1, got %+v", rp1.RepostOf)
	}

	rp2, err := env.svc.Repost(env.ctx, bob.ID, orig.ID)
	if err != nil {
		t.Fatalf("second (idempotent) repost: %v", err)
	}
	if rp2.ID != rp1.ID {
		t.Fatalf("expected idempotent repost ID %d, got %d", rp1.ID, rp2.ID)
	}
	if rp2.RepostOf == nil || rp2.RepostOf.RepostCount != 1 {
		t.Fatalf("expected repost_count to remain 1 after duplicate repost, got %+v", rp2.RepostOf)
	}

	// Carol reposts Bob's bare repost -> must resolve to underlying orig!
	carolRp, err := env.svc.Repost(env.ctx, carol.ID, rp1.ID)
	if err != nil {
		t.Fatalf("repost of bare repost: %v", err)
	}
	if carolRp.RepostOfID == nil || *carolRp.RepostOfID != orig.ID {
		t.Fatalf("expected bare repost to resolve to orig %d, got %v", orig.ID, carolRp.RepostOfID)
	}
	if carolRp.RepostOf == nil || carolRp.RepostOf.RepostCount != 2 {
		t.Fatalf("expected orig repost_count=2, got %+v", carolRp.RepostOf)
	}

	// Carol quotes Bob's bare repost -> resolves to underlying orig and increments quote_count
	quote, err := env.svc.CreatePost(env.ctx, carol.ID, tweetypie.CreatePostInput{
		Body:      "Adding commentary",
		QuoteOfID: &rp1.ID,
	})
	if err != nil {
		t.Fatalf("quote post: %v", err)
	}
	if quote.QuoteOfID == nil || *quote.QuoteOfID != orig.ID {
		t.Fatalf("expected quote_of_id=%d, got %v", orig.ID, quote.QuoteOfID)
	}
	if quote.QuoteOf == nil || quote.QuoteOf.QuoteCount != 1 {
		t.Fatalf("expected hydrated QuoteOf with quote_count=1, got %+v", quote.QuoteOf)
	}

	// Bob unreposts orig (idempotent)
	if err := env.svc.Unrepost(env.ctx, bob.ID, orig.ID); err != nil {
		t.Fatalf("first unrepost: %v", err)
	}
	if err := env.svc.Unrepost(env.ctx, bob.ID, orig.ID); err != nil {
		t.Fatalf("second unrepost (idempotent): %v", err)
	}

	refreshedOrig, err := env.svc.GetPost(env.ctx, orig.ID, &bob.ID)
	if err != nil {
		t.Fatalf("GetPost orig after unrepost: %v", err)
	}
	if refreshedOrig.RepostCount != 1 {
		t.Fatalf("expected repost_count=1 after bob unrepost, got %d", refreshedOrig.RepostCount)
	}
	if refreshedOrig.Reposted {
		t.Fatalf("expected Reposted=false for bob after unrepost")
	}

	// Non-owner cannot delete carol's quote post (403 FORBIDDEN)
	err = env.svc.DeletePost(env.ctx, bob.ID, quote.ID)
	assertAppErrorCode(t, err, http.StatusForbidden, model.ErrCodeForbidden)

	// Carol deletes her quote post -> decrements orig.quote_count back to 0 and evicts cache
	if err := env.svc.DeletePost(env.ctx, carol.ID, quote.ID); err != nil {
		t.Fatalf("carol delete quote: %v", err)
	}
	exists, _ := env.rdb.Exists(env.ctx, tweetypie.PostCacheKey(quote.ID)).Result()
	if exists != 0 {
		t.Fatalf("expected deleted post cache key to be evicted")
	}

	refreshedOrig, err = env.svc.GetPost(env.ctx, orig.ID, &alice.ID)
	if err != nil {
		t.Fatalf("GetPost orig after quote delete: %v", err)
	}
	if refreshedOrig.QuoteCount != 0 {
		t.Fatalf("expected quote_count=0 after deleting quote, got %d", refreshedOrig.QuoteCount)
	}

	// Deleting already deleted post returns 404
	err = env.svc.DeletePost(env.ctx, carol.ID, quote.ID)
	assertAppErrorCode(t, err, http.StatusNotFound, model.ErrCodeNotFound)
}

func TestBatchHydrationLiveViewsAndFiltering(t *testing.T) {
	env := setupTweetypieEnv(t)
	alice := env.createUser(t, "alice")
	bob := env.createUser(t, "bob")
	muted := env.createUser(t, "muted")

	p1, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: "Post one"})
	if err != nil {
		t.Fatalf("create p1: %v", err)
	}
	p2, err := env.svc.CreatePost(env.ctx, bob.ID, tweetypie.CreatePostInput{Body: "Post two"})
	if err != nil {
		t.Fatalf("create p2: %v", err)
	}
	pMuted, err := env.svc.CreatePost(env.ctx, muted.ID, tweetypie.CreatePostInput{Body: "Muted post"})
	if err != nil {
		t.Fatalf("create pMuted: %v", err)
	}
	// Alice reposts muted user's post; for bob (who mutes `muted`), this bare repost must also be hidden!
	rpMuted, err := env.svc.Repost(env.ctx, alice.ID, pMuted.ID)
	if err != nil {
		t.Fatalf("repost muted post: %v", err)
	}

	// Seed a like and bookmark by bob on p1 directly in DB, and a pending views:dirty delta in Redis.
	_, err = env.db.Exec(env.ctx, `INSERT INTO likes (user_id, post_id) VALUES ($1, $2)`, bob.ID, p1.ID)
	if err != nil {
		t.Fatalf("insert like: %v", err)
	}
	_, err = env.db.Exec(env.ctx, `INSERT INTO bookmarks (user_id, post_id) VALUES ($1, $2)`, bob.ID, p1.ID)
	if err != nil {
		t.Fatalf("insert bookmark: %v", err)
	}

	p1Field := fmt.Sprintf("%d", p1.ID)
	env.mu.Lock()
	env.dirtyFields = append(env.dirtyFields, p1Field)
	env.mu.Unlock()
	if err := env.rdb.HIncrBy(env.ctx, tweetypie.ViewsDirtyKey, p1Field, 42).Err(); err != nil {
		t.Fatalf("seed views:dirty: %v", err)
	}

	// Evict p2 from Redis to verify mixed cache hit (p1) + PG fallback (p2) + cache repopulation.
	env.svc.InvalidatePostCache(env.ctx, p2.ID)

	env.graph.setMute(bob.ID, muted.ID)

	env.users.mu.Lock()
	callsBefore := env.users.batchIDCall
	env.users.mu.Unlock()

	ordered, err := env.svc.HydrateOrdered(env.ctx, []int64{p2.ID, pMuted.ID, rpMuted.ID, p1.ID}, &bob.ID)
	if err != nil {
		t.Fatalf("HydrateOrdered: %v", err)
	}

	// Exactly ONE BatchGetByIDs call for all posts (zero N+1)!
	env.users.mu.Lock()
	callsAfter := env.users.batchIDCall
	env.users.mu.Unlock()
	if callsAfter-callsBefore != 1 {
		t.Fatalf("expected 1 BatchGetByIDs call (zero N+1), got %d", callsAfter-callsBefore)
	}

	if len(ordered) != 2 {
		t.Fatalf("expected 2 visible posts (p2, p1), got %d: %+v", len(ordered), ordered)
	}
	if ordered[0].ID != p2.ID || ordered[1].ID != p1.ID {
		t.Fatalf("expected order [%d, %d], got [%d, %d]", p2.ID, p1.ID, ordered[0].ID, ordered[1].ID)
	}
	if !ordered[1].Liked || !ordered[1].Bookmarked {
		t.Fatalf("expected p1 Liked=true & Bookmarked=true for bob, got Liked=%v Bookmarked=%v", ordered[1].Liked, ordered[1].Bookmarked)
	}
	if ordered[1].ViewCount != 42 {
		t.Fatalf("expected live views:dirty overlay of 42 on p1, got %d", ordered[1].ViewCount)
	}

	// Verify p2 cache miss was repopulated in Redis.
	exists, err := env.rdb.Exists(env.ctx, tweetypie.PostCacheKey(p2.ID)).Result()
	if err != nil || exists != 1 {
		t.Fatalf("expected p2 to be cached in Redis after PG fallback, exists=%d err=%v", exists, err)
	}
}

func TestDynamicMaxCharsFunc(t *testing.T) {
	env := setupTweetypieEnv(t)
	alice := env.createUser(t, "alice")

	limit := 80
	env.svc.SetMaxCharsFunc(func() int { return limit })

	// 80 chars succeeds; 81 chars fails with 422 POST_TOO_LONG.
	if _, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: strings.Repeat("a", 80)}); err != nil {
		t.Fatalf("expected 80-char post to succeed at limit=80: %v", err)
	}
	_, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: strings.Repeat("a", 81)})
	assertAppErrorCode(t, err, http.StatusUnprocessableEntity, model.ErrCodePostTooLong)

	// Dynamically raise limit to 320 without restarting service -> 300-char post succeeds.
	limit = 320
	if _, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: strings.Repeat("b", 300)}); err != nil {
		t.Fatalf("expected 300-char post to succeed at limit=320: %v", err)
	}
	_, err = env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: strings.Repeat("b", 321)})
	assertAppErrorCode(t, err, http.StatusUnprocessableEntity, model.ErrCodePostTooLong)

	// Unsetting SetMaxCharsFunc falls back to cfg.PostMaxChars (256).
	env.svc.SetMaxCharsFunc(nil)
	_, err = env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: strings.Repeat("c", 257)})
	assertAppErrorCode(t, err, http.StatusUnprocessableEntity, model.ErrCodePostTooLong)
}

func TestCreatePostReplyAndQuoteLockOrderingAndDeletedTargets(t *testing.T) {
	env := setupTweetypieEnv(t)
	alice := env.createUser(t, "alice")
	bob := env.createUser(t, "bob")
	carol := env.createUser(t, "carol")

	pEarly, err := env.svc.CreatePost(env.ctx, alice.ID, tweetypie.CreatePostInput{Body: "Earlier post"})
	if err != nil {
		t.Fatalf("create pEarly: %v", err)
	}
	pLate, err := env.svc.CreatePost(env.ctx, bob.ID, tweetypie.CreatePostInput{Body: "Later post"})
	if err != nil {
		t.Fatalf("create pLate: %v", err)
	}
	if pEarly.ID >= pLate.ID {
		t.Fatalf("expected pEarly.ID (%d) < pLate.ID (%d)", pEarly.ID, pLate.ID)
	}

	readPostCounts := func(postID int64) (replyCnt, quoteCnt int) {
		t.Helper()
		if err := env.db.QueryRow(env.ctx, `SELECT reply_count, quote_count FROM posts WHERE id = $1`, postID).Scan(&replyCnt, &quoteCnt); err != nil {
			t.Fatalf("query post %d counters: %v", postID, err)
		}
		return replyCnt, quoteCnt
	}
	readUserPosts := func(userID int64) int {
		t.Helper()
		var cnt int
		if err := env.db.QueryRow(env.ctx, `SELECT post_count FROM users WHERE id = $1`, userID).Scan(&cnt); err != nil {
			t.Fatalf("query user %d post_count: %v", userID, err)
		}
		return cnt
	}

	// 1. Reply to earlier post while quoting later post (inReplyToPostID < quoteOfID).
	rq1, err := env.svc.CreatePost(env.ctx, carol.ID, tweetypie.CreatePostInput{
		Body:            "Reply early, quote late",
		InReplyToPostID: &pEarly.ID,
		QuoteOfID:       &pLate.ID,
	})
	if err != nil {
		t.Fatalf("CreatePost reply-early+quote-late: %v", err)
	}
	if rq1.ConversationID != pEarly.ID || rq1.InReplyToPostID == nil || *rq1.InReplyToPostID != pEarly.ID || rq1.QuoteOfID == nil || *rq1.QuoteOfID != pLate.ID {
		t.Fatalf("unexpected rq1 refs: %+v", rq1)
	}
	if r, q := readPostCounts(pEarly.ID); r != 1 || q != 0 {
		t.Fatalf("pEarly counters after rq1 = (%d,%d), want (1,0)", r, q)
	}
	if r, q := readPostCounts(pLate.ID); r != 0 || q != 1 {
		t.Fatalf("pLate counters after rq1 = (%d,%d), want (0,1)", r, q)
	}

	// 2. Reply to later post while quoting earlier post (inReplyToPostID > quoteOfID).
	rq2, err := env.svc.CreatePost(env.ctx, carol.ID, tweetypie.CreatePostInput{
		Body:            "Reply late, quote early",
		InReplyToPostID: &pLate.ID,
		QuoteOfID:       &pEarly.ID,
	})
	if err != nil {
		t.Fatalf("CreatePost reply-late+quote-early: %v", err)
	}
	if rq2.ConversationID != pLate.ID || rq2.InReplyToPostID == nil || *rq2.InReplyToPostID != pLate.ID || rq2.QuoteOfID == nil || *rq2.QuoteOfID != pEarly.ID {
		t.Fatalf("unexpected rq2 refs: %+v", rq2)
	}
	if r, q := readPostCounts(pEarly.ID); r != 1 || q != 1 {
		t.Fatalf("pEarly counters after rq2 = (%d,%d), want (1,1)", r, q)
	}
	if r, q := readPostCounts(pLate.ID); r != 1 || q != 1 {
		t.Fatalf("pLate counters after rq2 = (%d,%d), want (1,1)", r, q)
	}

	// 3. Reply to and quote the exact same post (deduplicated lock).
	rq3, err := env.svc.CreatePost(env.ctx, carol.ID, tweetypie.CreatePostInput{
		Body:            "Reply and quote same post",
		InReplyToPostID: &pEarly.ID,
		QuoteOfID:       &pEarly.ID,
	})
	if err != nil {
		t.Fatalf("CreatePost reply+quote same post: %v", err)
	}
	if rq3.InReplyToPostID == nil || *rq3.InReplyToPostID != pEarly.ID || rq3.QuoteOfID == nil || *rq3.QuoteOfID != pEarly.ID {
		t.Fatalf("unexpected rq3 refs: %+v", rq3)
	}
	if r, q := readPostCounts(pEarly.ID); r != 2 || q != 2 {
		t.Fatalf("pEarly counters after rq3 = (%d,%d), want (2,2)", r, q)
	}
	if got := readUserPosts(carol.ID); got != 3 {
		t.Fatalf("carol post_count after rq3 = %d, want 3", got)
	}

	// 4. Concurrent opposite-direction reply+quote storm must never deadlock (40P01).
	const pairs = 6
	startCh := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, pairs*2)
	for i := 0; i < pairs; i++ {
		wg.Add(2)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			if _, err := env.svc.CreatePost(env.ctx, carol.ID, tweetypie.CreatePostInput{
				Body:            fmt.Sprintf("concurrent early->late %d", idx),
				InReplyToPostID: &pEarly.ID,
				QuoteOfID:       &pLate.ID,
			}); err != nil {
				errCh <- err
			}
		}(i)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			if _, err := env.svc.CreatePost(env.ctx, carol.ID, tweetypie.CreatePostInput{
				Body:            fmt.Sprintf("concurrent late->early %d", idx),
				InReplyToPostID: &pLate.ID,
				QuoteOfID:       &pEarly.ID,
			}); err != nil {
				errCh <- err
			}
		}(i)
	}
	close(startCh)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent reply+quote failed (deadlock or error): %v", err)
	}

	if r, q := readPostCounts(pEarly.ID); r != 2+pairs || q != 2+pairs {
		t.Fatalf("pEarly counters after concurrent storm = (%d,%d), want (%d,%d)", r, q, 2+pairs, 2+pairs)
	}
	if r, q := readPostCounts(pLate.ID); r != 1+pairs || q != 1+pairs {
		t.Fatalf("pLate counters after concurrent storm = (%d,%d), want (%d,%d)", r, q, 1+pairs, 1+pairs)
	}
	if got := readUserPosts(carol.ID); got != 3+pairs*2 {
		t.Fatalf("carol post_count after concurrent storm = %d, want %d", got, 3+pairs*2)
	}

	// 5. Reject when either parent or quoted post is soft-deleted, leaving counters untouched.
	pDeleted, err := env.svc.CreatePost(env.ctx, bob.ID, tweetypie.CreatePostInput{Body: "Soon deleted"})
	if err != nil {
		t.Fatalf("create pDeleted: %v", err)
	}
	if err := env.svc.DeletePost(env.ctx, bob.ID, pDeleted.ID); err != nil {
		t.Fatalf("delete pDeleted: %v", err)
	}

	_, err = env.svc.CreatePost(env.ctx, carol.ID, tweetypie.CreatePostInput{
		Body:            "reply to deleted + quote live",
		InReplyToPostID: &pDeleted.ID,
		QuoteOfID:       &pEarly.ID,
	})
	assertAppErrorCode(t, err, http.StatusNotFound, model.ErrCodeNotFound)

	_, err = env.svc.CreatePost(env.ctx, carol.ID, tweetypie.CreatePostInput{
		Body:            "reply to live + quote deleted",
		InReplyToPostID: &pEarly.ID,
		QuoteOfID:       &pDeleted.ID,
	})
	assertAppErrorCode(t, err, http.StatusNotFound, model.ErrCodeNotFound)

	if r, q := readPostCounts(pEarly.ID); r != 2+pairs || q != 2+pairs {
		t.Fatalf("pEarly counters changed after rejected reply/quote: got (%d,%d)", r, q)
	}
	if got := readUserPosts(carol.ID); got != 3+pairs*2 {
		t.Fatalf("carol post_count changed after rejected reply/quote: got %d", got)
	}

	// 6. Race CreatePost(reply to pRace + quote pEarly) against DeletePost(pRace).
	earlyR, earlyQ := readPostCounts(pEarly.ID)
	carolPosts := readUserPosts(carol.ID)
	for round := 0; round < 8; round++ {
		pRace, err := env.svc.CreatePost(env.ctx, bob.ID, tweetypie.CreatePostInput{Body: fmt.Sprintf("race target %d", round)})
		if err != nil {
			t.Fatalf("round %d create pRace: %v", round, err)
		}

		rStart := make(chan struct{})
		var rwg sync.WaitGroup
		var createErr, deleteErr error
		rwg.Add(2)
		go func() {
			defer rwg.Done()
			<-rStart
			_, createErr = env.svc.CreatePost(env.ctx, carol.ID, tweetypie.CreatePostInput{
				Body:            fmt.Sprintf("racing reply+quote %d", round),
				InReplyToPostID: &pRace.ID,
				QuoteOfID:       &pEarly.ID,
			})
		}()
		go func() {
			defer rwg.Done()
			<-rStart
			deleteErr = env.svc.DeletePost(env.ctx, bob.ID, pRace.ID)
		}()
		close(rStart)
		rwg.Wait()

		if deleteErr != nil {
			t.Fatalf("round %d DeletePost failed: %v", round, deleteErr)
		}
		if createErr == nil {
			earlyQ++
			carolPosts++
		} else {
			assertAppErrorCode(t, createErr, http.StatusNotFound, model.ErrCodeNotFound)
		}

		gotR, gotQ := readPostCounts(pEarly.ID)
		if gotR != earlyR || gotQ != earlyQ {
			t.Fatalf("round %d pEarly counters = (%d,%d), want (%d,%d)", round, gotR, gotQ, earlyR, earlyQ)
		}
		if got := readUserPosts(carol.ID); got != carolPosts {
			t.Fatalf("round %d carol post_count = %d, want %d", round, got, carolPosts)
		}
	}
}

func TestCreatePostUsersAscendingLockOrderNoDeadlock(t *testing.T) {
	env := setupTweetypieEnv(t)

	lowUser := env.createUser(t, "u_low")
	midUser := env.createUser(t, "u_mid")
	highUser := env.createUser(t, "u_high")
	if !(lowUser.ID < midUser.ID && midUser.ID < highUser.ID) {
		t.Fatalf("expected strict user ID ordering low < mid < high, got %d, %d, %d", lowUser.ID, midUser.ID, highUser.ID)
	}

	lowPost, err := env.svc.CreatePost(env.ctx, lowUser.ID, tweetypie.CreatePostInput{
		Body: "Root post by lowest-ID user",
	})
	if err != nil {
		t.Fatalf("CreatePost lowPost: %v", err)
	}

	// 1. Deterministic lock-order proof against DeleteUserAccount/Flock (users.id ASC FOR UPDATE):
	//    Tx A locks users(lowUser) FOR UPDATE FIRST, lets CreatePost(author=highUser, reply=lowPost,
	//    mentions=[highUser, midUser, lowUser]) start, and THEN locks users(midUser) and users(highUser) FOR UPDATE.
	//    If CreatePost acquired FK FOR KEY SHARE on users(highUser) before users(lowUser),
	//    PostgreSQL would abort with 40P01 deadlock!
	txA, err := env.db.Begin(env.ctx)
	if err != nil {
		t.Fatalf("begin txA: %v", err)
	}
	defer func() { _ = txA.Rollback(env.ctx) }()

	var lockedID int64
	if err := txA.QueryRow(env.ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, lowUser.ID).Scan(&lockedID); err != nil {
		t.Fatalf("txA lock lowUser: %v", err)
	}

	type createRes struct {
		post *model.Post
		err  error
	}
	createCh := make(chan createRes, 1)
	go func() {
		p, cErr := env.svc.CreatePost(env.ctx, highUser.ID, tweetypie.CreatePostInput{
			Body:            fmt.Sprintf("Replying with reverse mentions @%s @%s @%s", highUser.Handle, midUser.Handle, lowUser.Handle),
			InReplyToPostID: &lowPost.ID,
		})
		createCh <- createRes{post: p, err: cErr}
	}()

	// Give CreatePost time to lock lowPost (Tier 1) and block on users(lowUser) FOR KEY SHARE (Tier 5).
	time.Sleep(60 * time.Millisecond)

	// Now txA locks midUser and highUser in ascending users.id order and commits.
	if err := txA.QueryRow(env.ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, midUser.ID).Scan(&lockedID); err != nil {
		t.Fatalf("txA lock midUser (deadlock indicates CreatePost inverted users.id ASC lock order!): %v", err)
	}
	if err := txA.QueryRow(env.ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, highUser.ID).Scan(&lockedID); err != nil {
		t.Fatalf("txA lock highUser (deadlock indicates CreatePost inverted users.id ASC lock order!): %v", err)
	}
	if err := txA.Commit(env.ctx); err != nil {
		t.Fatalf("commit txA: %v", err)
	}

	res := <-createCh
	if res.err != nil {
		t.Fatalf("CreatePost failed under users.id ASC contention: %v", res.err)
	}
	var mentionCnt int
	if err := env.db.QueryRow(env.ctx, `SELECT COUNT(*) FROM post_mentions WHERE post_id = $1`, res.post.ID).Scan(&mentionCnt); err != nil {
		t.Fatalf("count post_mentions: %v", err)
	}
	if mentionCnt != 3 {
		t.Fatalf("expected 3 post_mentions rows, got %d", mentionCnt)
	}

	// 2. Concurrent storm: highUser replying to lowPost and mentioning lowUser/midUser
	//    concurrently with users(id ASC) FOR UPDATE transactions must never deadlock (40P01).
	const workers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, workers*2)
	allUIDs := []int64{lowUser.ID, midUser.ID, highUser.ID}

	for i := 0; i < workers; i++ {
		wg.Add(2)
		go func(idx int) {
			defer wg.Done()
			<-start
			if _, cErr := env.svc.CreatePost(env.ctx, highUser.ID, tweetypie.CreatePostInput{
				Body:            fmt.Sprintf("Storm #%d @%s @%s", idx, midUser.Handle, lowUser.Handle),
				InReplyToPostID: &lowPost.ID,
			}); cErr != nil {
				errCh <- fmt.Errorf("CreatePost storm %d: %w", idx, cErr)
			}
		}(i)
		go func(idx int) {
			defer wg.Done()
			<-start
			tx, bErr := env.db.Begin(env.ctx)
			if bErr != nil {
				errCh <- fmt.Errorf("begin locker %d: %w", idx, bErr)
				return
			}
			defer func() { _ = tx.Rollback(env.ctx) }()
			rows, qErr := tx.Query(env.ctx, `SELECT id FROM users WHERE id = ANY($1::bigint[]) ORDER BY id ASC FOR UPDATE`, allUIDs)
			if qErr != nil {
				errCh <- fmt.Errorf("lock users ASC %d: %w", idx, qErr)
				return
			}
			for rows.Next() {
				var id int64
				_ = rows.Scan(&id)
			}
			rows.Close()
			if cErr := tx.Commit(env.ctx); cErr != nil {
				errCh <- fmt.Errorf("commit locker %d: %w", idx, cErr)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent CreatePost vs users(id ASC) FOR UPDATE failed: %v", err)
	}
}
