package power_test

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

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/power"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
)

type testEnv struct {
	ctx    context.Context
	pool   *pgxpool.Pool
	sf     *snowflake.Generator
	svc    *power.Service
	schema string
}

func setupPowerEnv(t *testing.T) *testEnv {
	t.Helper()

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	adminPool, err := storage.NewPostgresPool(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect admin postgres: %v", err)
	}

	schema := fmt.Sprintf("test_power_%d", time.Now().UnixNano())
	if _, err := adminPool.Exec(ctx, fmt.Sprintf("CREATE SCHEMA %s", schema)); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated schema %s: %v", schema, err)
	}
	_, _ = adminPool.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pg_trgm`)
	adminPool.Close()

	poolCfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatalf("parse db url: %v", err)
	}
	if poolCfg.ConnConfig.RuntimeParams == nil {
		poolCfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	poolCfg.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	poolCfg.MaxConns = 15

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}

	if err := storage.RunMigrations(ctx, pool); err != nil {
		pool.Close()
		t.Fatalf("RunMigrations in %s: %v", schema, err)
	}

	sf, err := snowflake.New(1, 7)
	if err != nil {
		pool.Close()
		t.Fatalf("snowflake.New: %v", err)
	}

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE", schema))
		pool.Close()
	})

	return &testEnv{
		ctx:    ctx,
		pool:   pool,
		sf:     sf,
		svc:    power.New(pool, sf),
		schema: schema,
	}
}

func (e *testEnv) createUser(t *testing.T, handle string, opts ...func(*userOpts)) int64 {
	t.Helper()
	o := userOpts{
		displayName:    handle,
		dmPolicy:       model.DMPolicyEveryone,
		autoDeleteDays: 0,
	}
	for _, fn := range opts {
		fn(&o)
	}
	id := e.sf.MustNextID()
	lower := strings.ToLower(handle)
	_, err := e.pool.Exec(e.ctx, `
		INSERT INTO users (
			id, handle, handle_lower, email, password_hash, display_name, bio,
			origin_country, is_protected, dm_policy, auto_delete_days, totp_enabled,
			suspended_at
		)
		VALUES ($1, $2, $3, $4, 'hash', $5, $6, $7, $8, $9, $10, $11, $12)
	`, id, handle, lower, lower+"@example.com", o.displayName, o.bio,
		o.originCountry, o.isProtected, o.dmPolicy, o.autoDeleteDays, o.totpEnabled, o.suspendedAt)
	if err != nil {
		t.Fatalf("createUser(%s): %v", handle, err)
	}
	return id
}

type userOpts struct {
	displayName    string
	bio            string
	originCountry  *string
	isProtected    bool
	dmPolicy       string
	autoDeleteDays int
	totpEnabled    bool
	suspendedAt    *time.Time
}

func (e *testEnv) createPost(t *testing.T, authorID int64, body string, createdAt ...time.Time) int64 {
	t.Helper()
	id := e.sf.MustNextID()
	ts := time.Now().UTC()
	if len(createdAt) > 0 {
		ts = createdAt[0].UTC()
	}
	_, err := e.pool.Exec(e.ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id, created_at)
		VALUES ($1, $2, $3, $1, $4)
	`, id, authorID, body, ts)
	if err != nil {
		t.Fatalf("createPost: %v", err)
	}
	_, err = e.pool.Exec(e.ctx, `UPDATE users SET post_count = post_count + 1 WHERE id = $1`, authorID)
	if err != nil {
		t.Fatalf("increment post_count: %v", err)
	}
	return id
}

func (e *testEnv) addFlockEdge(t *testing.T, src, dst int64, edgeType model.FlockEdgeType, state int16) {
	t.Helper()
	pos := e.sf.MustNextID()
	_, err := e.pool.Exec(e.ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (source_id, edge_type, destination_id)
		DO UPDATE SET state = EXCLUDED.state, position = EXCLUDED.position
	`, src, dst, string(edgeType), state, pos)
	if err != nil {
		t.Fatalf("addFlockEdge(%s): %v", edgeType, err)
	}
}

func (e *testEnv) addBookmark(t *testing.T, userID, postID int64) {
	t.Helper()
	_, err := e.pool.Exec(e.ctx, `INSERT INTO bookmarks (user_id, post_id) VALUES ($1, $2)`, userID, postID)
	if err != nil {
		t.Fatalf("addBookmark: %v", err)
	}
}

func isAppErr(err error, status int, code model.ErrorCode) bool {
	var ae *model.AppError
	return errors.As(err, &ae) && ae.Status == status && ae.Code == code
}

func TestMutedWordsCRUDAndFiltering(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_mw")
	bob := env.createUser(t, "bob_mw")

	// Validation checks.
	if _, err := env.svc.AddMutedWord(env.ctx, alice, "   ", "contains", "both", 0); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for empty phrase, got %v", err)
	}
	if _, err := env.svc.AddMutedWord(env.ctx, alice, strings.Repeat("a", 101), "contains", "both", 0); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for >100 char phrase, got %v", err)
	}
	if _, err := env.svc.AddMutedWord(env.ctx, alice, "spoiler", "regex", "both", 0); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for bad matchMode, got %v", err)
	}
	if _, err := env.svc.AddMutedWord(env.ctx, alice, "spoiler", "contains", "dms", 0); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for bad scope, got %v", err)
	}
	if _, err := env.svc.AddMutedWord(env.ctx, alice, "spoiler", "contains", "both", -1); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for negative durationHours, got %v", err)
	}

	// Add rules across all modes and scopes.
	mwContains, err := env.svc.AddMutedWord(env.ctx, alice, "Spoiler", model.MutedWordMatchContains, model.MutedWordScopeBoth, 0)
	if err != nil {
		t.Fatalf("AddMutedWord contains: %v", err)
	}
	if mwContains.ExpiresAt != nil {
		t.Fatalf("expected nil ExpiresAt for durationHours=0, got %v", mwContains.ExpiresAt)
	}

	mwWhole, err := env.svc.AddMutedWord(env.ctx, alice, "cat", model.MutedWordMatchWholeWord, model.MutedWordScopeTimelines, 24)
	if err != nil {
		t.Fatalf("AddMutedWord whole_word: %v", err)
	}
	if mwWhole.ExpiresAt == nil || !mwWhole.ExpiresAt.After(time.Now().UTC().Add(23*time.Hour)) {
		t.Fatalf("expected ~24h ExpiresAt, got %v", mwWhole.ExpiresAt)
	}

	mwTag, err := env.svc.AddMutedWord(env.ctx, alice, "#politics", model.MutedWordMatchHashtag, model.MutedWordScopeNotifications, 0)
	if err != nil {
		t.Fatalf("AddMutedWord hashtag: %v", err)
	}

	mwExpired, err := env.svc.AddMutedWord(env.ctx, alice, "oldnews", model.MutedWordMatchContains, model.MutedWordScopeBoth, 1)
	if err != nil {
		t.Fatalf("AddMutedWord expired candidate: %v", err)
	}
	// Backdate expiration in DB.
	if _, err := env.pool.Exec(env.ctx, `UPDATE user_muted_words SET expires_at = NOW() - interval '5 minutes' WHERE id = $1`, mwExpired.ID); err != nil {
		t.Fatalf("expire muted word: %v", err)
	}

	// ListMutedWords should return only active (3) rules.
	listed, err := env.svc.ListMutedWords(env.ctx, alice)
	if err != nil {
		t.Fatalf("ListMutedWords: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("expected 3 active muted words, got %d: %+v", len(listed), listed)
	}

	posts := []model.Post{
		{ID: 10, AuthorID: alice, Body: "My own SPOILER about a cat #politics"},                                                      // viewer's own post: NEVER hidden
		{ID: 9, AuthorID: bob, Body: "Big spoiler alert!"},                                                                           // hidden by contains (both)
		{ID: 8, AuthorID: bob, Body: "Look at my cat!"},                                                                              // hidden by whole_word (timelines)
		{ID: 7, AuthorID: bob, Body: "Category scatter cat_food bobcat"},                                                             // NOT matched by whole_word "cat"
		{ID: 6, AuthorID: bob, Body: "Check #Politics now"},                                                                          // hidden only in notifications/both
		{ID: 5, AuthorID: bob, Body: "Talking about politics without hash"},                                                          // NOT matched by hashtag
		{ID: 4, AuthorID: bob, Body: "Harmless comment", QuoteOf: &model.Post{ID: 99, AuthorID: bob, Body: "Quoted SPOILER inside"}}, // hidden via QuoteOf
		{ID: 3, AuthorID: bob, Body: "This has oldnews which expired"},                                                               // kept (rule expired)
		{ID: 2, AuthorID: bob, Body: "Clean post", Entities: model.PostEntities{Hashtags: []string{"politics"}}},                     // matched by Entities.Hashtags in notifications
	}

	// Filter with timelines scope: hides ID 9 (both), ID 8 (timelines), ID 4 (quote both).
	// Keeps ID 10 (own), 7 (non-whole-word), 6 (notifications-only), 5, 3 (expired), 2 (notifications-only).
	tlFiltered, err := env.svc.FilterPosts(env.ctx, alice, posts, model.MutedWordScopeTimelines)
	if err != nil {
		t.Fatalf("FilterPosts timelines: %v", err)
	}
	wantTL := []int64{10, 7, 6, 5, 3, 2}
	if len(tlFiltered) != len(wantTL) {
		t.Fatalf("timelines filtered count = %d, want %d; got %+v", len(tlFiltered), len(wantTL), postIDsOf(tlFiltered))
	}
	for i, id := range wantTL {
		if tlFiltered[i].ID != id {
			t.Fatalf("timelines[%d] = %d, want %d (all: %v)", i, tlFiltered[i].ID, id, postIDsOf(tlFiltered))
		}
	}

	// Filter with notifications scope: hides ID 9 (both), ID 6 (#politics), ID 4 (quote both), ID 2 (entity hashtag).
	// Keeps ID 10 (own), 8 (timelines-only), 7, 5 (no hash), 3 (expired).
	notifFiltered, err := env.svc.FilterPosts(env.ctx, alice, posts, model.MutedWordScopeNotifications)
	if err != nil {
		t.Fatalf("FilterPosts notifications: %v", err)
	}
	wantNotif := []int64{10, 8, 7, 5, 3}
	if len(notifFiltered) != len(wantNotif) {
		t.Fatalf("notifications filtered count = %d, want %d; got %v", len(notifFiltered), len(wantNotif), postIDsOf(notifFiltered))
	}
	for i, id := range wantNotif {
		if notifFiltered[i].ID != id {
			t.Fatalf("notifications[%d] = %d, want %d", i, notifFiltered[i].ID, id)
		}
	}

	// DeleteMutedWord ownership enforcement.
	if err := env.svc.DeleteMutedWord(env.ctx, bob, mwTag.ID); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		t.Fatalf("expected 404 deleting another user's muted word, got %v", err)
	}
	if err := env.svc.DeleteMutedWord(env.ctx, alice, mwTag.ID); err != nil {
		t.Fatalf("DeleteMutedWord: %v", err)
	}
	listed, err = env.svc.ListMutedWords(env.ctx, alice)
	if err != nil || len(listed) != 2 {
		t.Fatalf("expected 2 muted words after delete, got %d (err=%v)", len(listed), err)
	}
}

func postIDsOf(posts []model.Post) []int64 {
	out := make([]int64, len(posts))
	for i, p := range posts {
		out[i] = p.ID
	}
	return out
}

func TestBookmarkFoldersAndSearch(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_bm")
	bob := env.createUser(t, "bob_bm")

	fTech, err := env.svc.CreateBookmarkFolder(env.ctx, alice, "Tech Reads")
	if err != nil {
		t.Fatalf("CreateBookmarkFolder Tech: %v", err)
	}
	fRecipes, err := env.svc.CreateBookmarkFolder(env.ctx, alice, "Recipes")
	if err != nil {
		t.Fatalf("CreateBookmarkFolder Recipes: %v", err)
	}
	bobFolder, err := env.svc.CreateBookmarkFolder(env.ctx, bob, "Bob Secret")
	if err != nil {
		t.Fatalf("CreateBookmarkFolder Bob: %v", err)
	}

	// Duplicate folder name for same user -> 409 Conflict.
	if _, err := env.svc.CreateBookmarkFolder(env.ctx, alice, "Tech Reads"); !isAppErr(err, http.StatusConflict, model.ErrCodeConflict) {
		t.Fatalf("expected 409 conflict for duplicate folder, got %v", err)
	}

	// Rename folder.
	fTech, err = env.svc.RenameBookmarkFolder(env.ctx, alice, fTech.ID, "Engineering")
	if err != nil || fTech.Name != "Engineering" {
		t.Fatalf("RenameBookmarkFolder: %+v, err=%v", fTech, err)
	}

	p1 := env.createPost(t, bob, "PostgreSQL 16 indexing internals and vacuum tuning")
	p2 := env.createPost(t, bob, "She runs fast marathons every Sunday morning")
	p3 := env.createPost(t, bob, "100% self-hosted Go services with zero cloud dependencies")
	p4 := env.createPost(t, bob, "Soft deleted post should not appear")
	env.addBookmark(t, alice, p1)
	env.addBookmark(t, alice, p2)
	env.addBookmark(t, alice, p3)
	env.addBookmark(t, alice, p4)

	// Assign folders.
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p1, &fTech.ID); err != nil {
		t.Fatalf("AssignBookmarkFolder p1: %v", err)
	}
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p3, &fTech.ID); err != nil {
		t.Fatalf("AssignBookmarkFolder p3: %v", err)
	}
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p4, &fTech.ID); err != nil {
		t.Fatalf("AssignBookmarkFolder p4: %v", err)
	}
	// Soft-delete p4; count should ignore it.
	if _, err := env.pool.Exec(env.ctx, `UPDATE posts SET deleted_at = NOW() WHERE id = $1`, p4); err != nil {
		t.Fatalf("soft-delete p4: %v", err)
	}

	// Assigning to Bob's folder must fail with 403.
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p2, &bobFolder.ID); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 assigning another user's folder, got %v", err)
	}

	// ListBookmarkFolders returns single-query counts: Engineering=2 (p1, p3; p4 deleted), Recipes=0.
	folders, err := env.svc.ListBookmarkFolders(env.ctx, alice)
	if err != nil {
		t.Fatalf("ListBookmarkFolders: %v", err)
	}
	if len(folders) != 2 {
		t.Fatalf("expected 2 folders, got %d", len(folders))
	}
	counts := map[int64]int{}
	for _, f := range folders {
		counts[f.ID] = f.ItemCount
	}
	if counts[fTech.ID] != 2 || counts[fRecipes.ID] != 0 {
		t.Fatalf("unexpected folder item counts: %+v", counts)
	}

	// Search all bookmarks with cursor pagination (strictly p.id DESC: p3, p2, p1).
	page1, nextCur, hasMore, err := env.svc.SearchBookmarkPostIDs(env.ctx, alice, nil, "", 0, 2)
	if err != nil {
		t.Fatalf("SearchBookmarkPostIDs page1: %v", err)
	}
	if !hasMore || len(page1) != 2 || page1[0] != p3 || page1[1] != p2 || nextCur != p2 {
		t.Fatalf("page1 mismatch: ids=%v nextCur=%d hasMore=%v (want [%d %d])", page1, nextCur, hasMore, p3, p2)
	}
	page2, nextCur2, hasMore2, err := env.svc.SearchBookmarkPostIDs(env.ctx, alice, nil, "", nextCur, 2)
	if err != nil {
		t.Fatalf("SearchBookmarkPostIDs page2: %v", err)
	}
	if hasMore2 || nextCur2 != 0 || len(page2) != 1 || page2[0] != p1 {
		t.Fatalf("page2 mismatch: ids=%v nextCur=%d hasMore=%v (want [%d])", page2, nextCur2, hasMore2, p1)
	}

	// Search by folder + stemmed tsvector / ILIKE.
	engIDs, _, _, err := env.svc.SearchBookmarkPostIDs(env.ctx, alice, &fTech.ID, "100%", 0, 10)
	if err != nil || len(engIDs) != 1 || engIDs[0] != p3 {
		t.Fatalf("expected literal 100%% search to match p3 only, got %v (err=%v)", engIDs, err)
	}
	// Stemmed tsvector match ("running" -> "runs").
	stemIDs, _, _, err := env.svc.SearchBookmarkPostIDs(env.ctx, alice, nil, "running", 0, 10)
	if err != nil || len(stemIDs) != 1 || stemIDs[0] != p2 {
		t.Fatalf("expected tsvector stem match for 'running' -> p2, got %v (err=%v)", stemIDs, err)
	}
	// Unfiled filter (folderID = 0 -> p2 only).
	zero := int64(0)
	unfiledIDs, _, _, err := env.svc.SearchBookmarkPostIDs(env.ctx, alice, &zero, "", 0, 10)
	if err != nil || len(unfiledIDs) != 1 || unfiledIDs[0] != p2 {
		t.Fatalf("expected unfiled bookmarks [p2], got %v (err=%v)", unfiledIDs, err)
	}
	// Searching Bob's folder must return 403.
	if _, _, _, err := env.svc.SearchBookmarkPostIDs(env.ctx, alice, &bobFolder.ID, "", 0, 10); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 searching bob's folder, got %v", err)
	}

	// Verify GetBookmarkFolderMap returns folder IDs for filed posts, nil for unfiled, omits non-bookmarked.
	folderMap, err := env.svc.GetBookmarkFolderMap(env.ctx, alice, []int64{p1, p2, p3, 999999})
	if err != nil {
		t.Fatalf("GetBookmarkFolderMap: %v", err)
	}
	if folderMap[p1] == nil || *folderMap[p1] != fTech.ID {
		t.Fatalf("expected p1 mapped to fTech (%d), got %v", fTech.ID, folderMap[p1])
	}
	if folderMap[p3] == nil || *folderMap[p3] != fTech.ID {
		t.Fatalf("expected p3 mapped to fTech (%d), got %v", fTech.ID, folderMap[p3])
	}
	if v, ok := folderMap[p2]; !ok || v != nil {
		t.Fatalf("expected unfiled p2 present with nil folder_id, got ok=%v val=%v", ok, v)
	}
	if _, ok := folderMap[999999]; ok {
		t.Fatalf("expected non-bookmarked post omitted from folderMap")
	}
	emptyMap, err := env.svc.GetBookmarkFolderMap(env.ctx, alice, nil)
	if err != nil || len(emptyMap) != 0 {
		t.Fatalf("expected empty map for nil postIDs, got %v err=%v", emptyMap, err)
	}

	// Delete folder unassigns bookmarks without deleting them.
	if err := env.svc.DeleteBookmarkFolder(env.ctx, alice, fTech.ID); err != nil {
		t.Fatalf("DeleteBookmarkFolder: %v", err)
	}
	allAfterDel, _, _, err := env.svc.SearchBookmarkPostIDs(env.ctx, alice, nil, "", 0, 10)
	if err != nil || len(allAfterDel) != 3 {
		t.Fatalf("expected all 3 bookmarks preserved after folder deletion, got %v (err=%v)", allAfterDel, err)
	}
}

func TestDraftsAndScheduledPublishing(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_draft")
	bob := env.createUser(t, "bob_draft")

	backdateDraft := func(draftID int64) {
		t.Helper()
		if _, err := env.pool.Exec(env.ctx, `UPDATE post_drafts SET scheduled_at = NOW() - INTERVAL '2 minutes' WHERE id = $1`, draftID); err != nil {
			t.Fatalf("backdate draft %d: %v", draftID, err)
		}
	}

	// Empty draft rejected.
	if _, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for empty draft, got %v", err)
	}
	// Body > 4096 graphemes rejected.
	if _, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: strings.Repeat("a", 4097)}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for >4096 grapheme draft body, got %v", err)
	}
	// Invalid media_ids rejected.
	for _, badMedia := range [][]string{{"not-a-number"}, {"0"}, {"-42"}, {"1", "2", "3", "4", "5"}} {
		if _, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "hi", MediaIDs: badMedia}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
			t.Fatalf("expected validation error for media_ids=%v, got %v", badMedia, err)
		}
	}
	// 1 poll option or >50 grapheme poll option rejected.
	if _, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "poll", PollOptions: []string{"Only one"}}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for 1 poll option, got %v", err)
	}
	if _, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "poll", PollOptions: []string{"ok", strings.Repeat("x", 51)}}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for >50 char poll option, got %v", err)
	}
	// Past scheduled_at (> 1 minute in the past) rejected on create and update.
	tooFarPast := time.Now().UTC().Add(-2 * time.Minute)
	if _, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "stale", ScheduledAt: &tooFarPast}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for past scheduled_at on create, got %v", err)
	}

	// Plain draft + update.
	dPlain, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{
		Body:            "Work in progress",
		MediaIDs:        []string{"12345"},
		PollOptions:     []string{"Yes", "No"},
		PollDurationMin: 60,
	})
	if err != nil {
		t.Fatalf("CreateDraft plain: %v", err)
	}
	if _, err := env.svc.UpdateDraft(env.ctx, alice, dPlain.ID, power.DraftInput{Body: "stale update", ScheduledAt: &tooFarPast}); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for past scheduled_at on update, got %v", err)
	}
	dPlain, err = env.svc.UpdateDraft(env.ctx, alice, dPlain.ID, power.DraftInput{
		Body: "Updated draft body",
	})
	if err != nil || dPlain.Body != "Updated draft body" {
		t.Fatalf("UpdateDraft: %+v, err=%v", dPlain, err)
	}
	// Bob cannot update or delete Alice's draft.
	if _, err := env.svc.UpdateDraft(env.ctx, bob, dPlain.ID, power.DraftInput{Body: "hijack"}); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		t.Fatalf("expected 404 when bob updates alice draft, got %v", err)
	}
	if err := env.svc.DeleteDraft(env.ctx, bob, dPlain.ID); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		t.Fatalf("expected 404 when bob deletes alice draft, got %v", err)
	}

	// Future scheduled draft (must NOT publish yet).
	future := time.Now().UTC().Add(2 * time.Hour)
	dFuture, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{
		Body:        "Future post",
		ScheduledAt: &future,
	})
	if err != nil {
		t.Fatalf("CreateDraft future: %v", err)
	}

	// Due scheduled drafts: create 5 scheduled drafts, backdate them due, and publish concurrently
	// from 4 workers to verify SKIP LOCKED!
	dueIDs := make(map[int64]bool)
	for i := 0; i < 5; i++ {
		d, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{
			Body:        fmt.Sprintf("Scheduled post #%d", i),
			ScheduledAt: &future,
		})
		if err != nil {
			t.Fatalf("CreateDraft due #%d: %v", i, err)
		}
		backdateDraft(d.ID)
		dueIDs[d.ID] = true
	}

	var (
		pubMu        sync.Mutex
		publishedMap = map[int64]int{}
		totalPub     atomic.Int64
	)
	publishFn := func(_ context.Context, d model.PostDraft) (int64, error) {
		time.Sleep(15 * time.Millisecond) // maximize overlap across goroutines
		pubMu.Lock()
		publishedMap[d.ID]++
		pubMu.Unlock()
		return env.sf.MustNextID(), nil
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := env.svc.PublishDueScheduled(env.ctx, publishFn)
			if err != nil {
				t.Errorf("concurrent PublishDueScheduled err: %v", err)
			}
			totalPub.Add(int64(n))
		}()
	}
	wg.Wait()

	if totalPub.Load() != 5 {
		t.Fatalf("expected exactly 5 total published across concurrent workers, got %d", totalPub.Load())
	}
	for id := range dueIDs {
		if publishedMap[id] != 1 {
			t.Fatalf("draft %d published %d times, want exactly 1", id, publishedMap[id])
		}
	}

	// ListDrafts should only show dPlain and dFuture (all 5 due drafts are now published).
	remaining, err := env.svc.ListDrafts(env.ctx, alice)
	if err != nil {
		t.Fatalf("ListDrafts: %v", err)
	}
	if len(remaining) != 2 {
		t.Fatalf("expected 2 remaining unpublished drafts, got %d", len(remaining))
	}
	if remaining[0].ID != dFuture.ID && remaining[1].ID != dFuture.ID {
		t.Fatalf("expected future draft %d in remaining drafts", dFuture.ID)
	}

	// Permanent client/validation error quarantines the bad draft immediately on attempt 1 (no starvation).
	dPermFail, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "PERM_FAIL", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft perm fail: %v", err)
	}
	backdateDraft(dPermFail.ID)
	dOK, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "SUCCEED_ME", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft ok: %v", err)
	}
	backdateDraft(dOK.ID)

	var permCalls int
	nPub, pubErr := env.svc.PublishDueScheduled(env.ctx, func(_ context.Context, d model.PostDraft) (int64, error) {
		if d.ID == dPermFail.ID {
			permCalls++
			return 0, model.ErrValidation("post contains blocked domain")
		}
		return env.sf.MustNextID(), nil
	})
	if pubErr == nil {
		t.Fatalf("expected error from permanently failing draft")
	}
	if nPub != 1 {
		t.Fatalf("expected 1 succeeding draft published despite 1 permanent failure, got %d", nPub)
	}
	// Verify DB recorded publish_attempts=1, last_error, and non-null failed_at.
	var (
		attempts  int
		lastError string
		failedAt  *time.Time
	)
	if err := env.pool.QueryRow(env.ctx, `SELECT publish_attempts, last_error, failed_at FROM post_drafts WHERE id = $1`, dPermFail.ID).Scan(&attempts, &lastError, &failedAt); err != nil {
		t.Fatalf("query failed draft state: %v", err)
	}
	if attempts != 1 || !strings.Contains(lastError, "blocked domain") || failedAt == nil {
		t.Fatalf("expected quarantined permanent failure (attempts=1, failed_at!=nil), got attempts=%d lastError=%q failedAt=%v", attempts, lastError, failedAt)
	}
	// Subsequent tick must NOT re-claim the quarantined draft!
	nPub2, pubErr2 := env.svc.PublishDueScheduled(env.ctx, func(_ context.Context, d model.PostDraft) (int64, error) {
		if d.ID == dPermFail.ID {
			permCalls++
		}
		return env.sf.MustNextID(), nil
	})
	if pubErr2 != nil || nPub2 != 0 || permCalls != 1 {
		t.Fatalf("quarantined draft was re-claimed! nPub2=%d err=%v permCalls=%d", nPub2, pubErr2, permCalls)
	}

	// Transient errors retry up to 3 attempts, then quarantine on attempt 3.
	dTransFail, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "TRANS_FAIL", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft transient fail: %v", err)
	}
	backdateDraft(dTransFail.ID)
	var transCalls int
	for tick := 1; tick <= 4; tick++ {
		_, _ = env.svc.PublishDueScheduled(env.ctx, func(_ context.Context, d model.PostDraft) (int64, error) {
			if d.ID == dTransFail.ID {
				transCalls++
				return 0, errors.New("temporary downstream timeout")
			}
			return env.sf.MustNextID(), nil
		})
	}
	if transCalls != 3 {
		t.Fatalf("expected exactly 3 attempts before quarantine on transient error, got %d", transCalls)
	}
	if err := env.pool.QueryRow(env.ctx, `SELECT publish_attempts, failed_at FROM post_drafts WHERE id = $1`, dTransFail.ID).Scan(&attempts, &failedAt); err != nil {
		t.Fatalf("query transient failed draft: %v", err)
	}
	if attempts != 3 || failedAt == nil {
		t.Fatalf("expected attempts=3 and failed_at!=nil after 3 transient failures, got attempts=%d failedAt=%v", attempts, failedAt)
	}

	// Graceful shutdown cancellation right after publishFn succeeds must STILL commit published_post_id!
	dShutdown, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "SHUTDOWN_RACE", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft shutdown race: %v", err)
	}
	backdateDraft(dShutdown.ID)
	shutdownCtx, shutdownCancel := context.WithCancel(env.ctx)
	wantPostID := env.sf.MustNextID()
	nShutdown, shutdownErr := env.svc.PublishDueScheduled(shutdownCtx, func(_ context.Context, d model.PostDraft) (int64, error) {
		shutdownCancel() // Simulate SIGTERM cancelling ctx immediately after CreatePost succeeds!
		return wantPostID, nil
	})
	if nShutdown != 1 {
		t.Fatalf("expected shutdown-raced draft to commit published_post_id (n=1), got n=%d err=%v", nShutdown, shutdownErr)
	}
	var gotPubPostID *int64
	if err := env.pool.QueryRow(env.ctx, `SELECT published_post_id FROM post_drafts WHERE id = $1`, dShutdown.ID).Scan(&gotPubPostID); err != nil {
		t.Fatalf("query shutdown draft published_post_id: %v", err)
	}
	if gotPubPostID == nil || *gotPubPostID != wantPostID {
		t.Fatalf("expected published_post_id=%d committed despite ctx cancel, got %v", wantPostID, gotPubPostID)
	}

	// Clean up failed drafts before testing background scheduler.
	_ = env.svc.DeleteDraft(env.ctx, alice, dPermFail.ID)
	_ = env.svc.DeleteDraft(env.ctx, alice, dTransFail.ID)

	// Test StartScheduler background worker and clean cancellation.
	dSched, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "Background scheduled", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft bg: %v", err)
	}
	backdateDraft(dSched.ID)
	schedCtx, schedCancel := context.WithCancel(env.ctx)
	var bgDone atomic.Bool
	doneCh := env.svc.StartScheduler(schedCtx, 25*time.Millisecond, func(_ context.Context, d model.PostDraft) (int64, error) {
		if d.ID == dSched.ID {
			bgDone.Store(true)
		}
		return env.sf.MustNextID(), nil
	})

	deadline := time.Now().Add(2 * time.Second)
	for !bgDone.Load() && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	schedCancel()
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("StartScheduler did not exit promptly after cancel")
	}
	if !bgDone.Load() {
		t.Fatalf("StartScheduler did not publish due draft %d", dSched.ID)
	}
}

func TestListsPinningAndListTimeline(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_list")
	bob := env.createUser(t, "bob_list")
	carol := env.createUser(t, "carol_prot", func(o *userOpts) { o.isProtected = true })
	dave := env.createUser(t, "dave_blk")
	suspTime := time.Now().UTC()
	eve := env.createUser(t, "eve_susp", func(o *userOpts) { o.suspendedAt = &suspTime })

	pubList, err := env.svc.CreateList(env.ctx, alice, "Core Devs", "Go and PG engineers", false)
	if err != nil {
		t.Fatalf("CreateList public: %v", err)
	}
	privList, err := env.svc.CreateList(env.ctx, alice, "Private Watch", "Secret list", true)
	if err != nil {
		t.Fatalf("CreateList private: %v", err)
	}

	// Private visibility enforcement.
	if _, err := env.svc.GetList(env.ctx, privList.ID, nil); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 for guest viewing private list, got %v", err)
	}
	if _, err := env.svc.GetList(env.ctx, privList.ID, &bob); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 for bob viewing alice's private list, got %v", err)
	}
	if got, err := env.svc.GetList(env.ctx, privList.ID, &alice); err != nil || got.ID != privList.ID {
		t.Fatalf("owner GetList private failed: %+v, err=%v", got, err)
	}

	// Bob cannot update or delete Alice's list.
	if _, err := env.svc.UpdateList(env.ctx, bob, pubList.ID, "Hijack", "", false); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 for non-owner UpdateList, got %v", err)
	}
	if err := env.svc.DeleteList(env.ctx, bob, pubList.ID); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 for non-owner DeleteList, got %v", err)
	}

	// Add/remove members + atomic member_count + idempotency.
	for _, uid := range []int64{bob, carol, dave, eve} {
		if err := env.svc.AddListMember(env.ctx, alice, pubList.ID, uid); err != nil {
			t.Fatalf("AddListMember %d: %v", uid, err)
		}
	}
	// Duplicate add must NOT double-increment member_count.
	if err := env.svc.AddListMember(env.ctx, alice, pubList.ID, bob); err != nil {
		t.Fatalf("duplicate AddListMember: %v", err)
	}
	gotPub, err := env.svc.GetList(env.ctx, pubList.ID, &alice)
	if err != nil || gotPub.MemberCount != 4 {
		t.Fatalf("expected member_count=4, got %+v (err=%v)", gotPub, err)
	}

	members, err := env.svc.ListMemberIDs(env.ctx, pubList.ID, &bob)
	if err != nil || len(members) != 4 {
		t.Fatalf("expected 4 member IDs, got %v (err=%v)", members, err)
	}

	// Create posts across members to test timeline filtering.
	pBob1 := env.createPost(t, bob, "Bob post 1")
	pCarol := env.createPost(t, carol, "Carol protected post")
	pDave := env.createPost(t, dave, "Dave blocked post")
	_ = env.createPost(t, eve, "Eve suspended post")
	pBobDel := env.createPost(t, bob, "Bob deleted post")
	pBob2 := env.createPost(t, bob, "Bob post 2")
	if _, err := env.pool.Exec(env.ctx, `UPDATE posts SET deleted_at = NOW() WHERE id = $1`, pBobDel); err != nil {
		t.Fatalf("soft-delete pBobDel: %v", err)
	}

	// Dave blocks Alice (reverse block direction!).
	env.addFlockEdge(t, dave, alice, model.EdgeBlock, model.EdgeStateNormal)

	// Guest sees only live, non-suspended, non-protected posts: [pBob2, pDave, pBob1].
	guestIDs, _, _, err := env.svc.GetListTimelinePostIDs(env.ctx, pubList.ID, nil, 0, 10)
	if err != nil {
		t.Fatalf("GetListTimelinePostIDs guest: %v", err)
	}
	wantGuest := []int64{pBob2, pDave, pBob1}
	if !equalInt64Slice(guestIDs, wantGuest) {
		t.Fatalf("guest timeline = %v, want %v", guestIDs, wantGuest)
	}

	// Alice (blocked by Dave, not following protected Carol) sees only [pBob2, pBob1].
	aliceIDs, _, _, err := env.svc.GetListTimelinePostIDs(env.ctx, pubList.ID, &alice, 0, 10)
	if err != nil {
		t.Fatalf("GetListTimelinePostIDs alice before follow: %v", err)
	}
	wantAliceBefore := []int64{pBob2, pBob1}
	if !equalInt64Slice(aliceIDs, wantAliceBefore) {
		t.Fatalf("alice timeline before follow = %v, want %v", aliceIDs, wantAliceBefore)
	}

	// Once Alice follows protected Carol, Carol's post appears strictly in Snowflake ID DESC order!
	env.addFlockEdge(t, alice, carol, model.EdgeFollow, model.EdgeStateNormal)
	aliceIDsAfter, nextCur, hasMore, err := env.svc.GetListTimelinePostIDs(env.ctx, pubList.ID, &alice, 0, 2)
	if err != nil {
		t.Fatalf("GetListTimelinePostIDs alice after follow page1: %v", err)
	}
	if !hasMore || !equalInt64Slice(aliceIDsAfter, []int64{pBob2, pCarol}) || nextCur != pCarol {
		t.Fatalf("alice page1 = %v nextCur=%d hasMore=%v, want [%d %d]", aliceIDsAfter, nextCur, hasMore, pBob2, pCarol)
	}
	alicePage2, _, hasMore2, err := env.svc.GetListTimelinePostIDs(env.ctx, pubList.ID, &alice, nextCur, 2)
	if err != nil || hasMore2 || !equalInt64Slice(alicePage2, []int64{pBob1}) {
		t.Fatalf("alice page2 = %v hasMore=%v err=%v, want [%d]", alicePage2, hasMore2, err, pBob1)
	}

	// RemoveListMember atomically decrements member_count.
	if err := env.svc.RemoveListMember(env.ctx, alice, pubList.ID, eve); err != nil {
		t.Fatalf("RemoveListMember: %v", err)
	}
	gotPub, err = env.svc.GetList(env.ctx, pubList.ID, &alice)
	if err != nil || gotPub.MemberCount != 3 {
		t.Fatalf("expected member_count=3 after remove, got %+v (err=%v)", gotPub, err)
	}

	// Pinning: Bob cannot pin Alice's private list.
	if err := env.svc.PinList(env.ctx, bob, privList.ID); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 pinning another user's private list, got %v", err)
	}
	// Bob pins Alice's public list; ListUserLists annotates IsPinned for Bob and hides private list.
	if err := env.svc.PinList(env.ctx, bob, pubList.ID); err != nil {
		t.Fatalf("Bob PinList public: %v", err)
	}
	bobViewLists, err := env.svc.ListUserLists(env.ctx, alice, &bob)
	if err != nil || len(bobViewLists) != 1 || !bobViewLists[0].IsPinned {
		t.Fatalf("expected Bob to see 1 public pinned list, got %+v (err=%v)", bobViewLists, err)
	}

	// Alice pins 5 lists -> 6th pin rejected!
	extraLists := make([]*model.UserList, 0, 6)
	extraLists = append(extraLists, pubList, privList)
	for i := 0; i < 4; i++ {
		l, err := env.svc.CreateList(env.ctx, alice, fmt.Sprintf("Extra %d", i), "", false)
		if err != nil {
			t.Fatalf("CreateList extra %d: %v", i, err)
		}
		extraLists = append(extraLists, l)
	}
	for i := 0; i < 5; i++ {
		if err := env.svc.PinList(env.ctx, alice, extraLists[i].ID); err != nil {
			t.Fatalf("PinList #%d: %v", i, err)
		}
	}
	// Re-pinning an already pinned list is idempotent even at cap 5.
	if err := env.svc.PinList(env.ctx, alice, extraLists[0].ID); err != nil {
		t.Fatalf("idempotent re-pin at cap: %v", err)
	}
	// 6th distinct list must fail with 422.
	if err := env.svc.PinList(env.ctx, alice, extraLists[5].ID); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected 422 on 6th pinned list, got %v", err)
	}

	pinned, err := env.svc.ListPinnedLists(env.ctx, alice)
	if err != nil || len(pinned) != 5 {
		t.Fatalf("expected 5 pinned lists, got %d (err=%v)", len(pinned), err)
	}

	// Making pubList private prunes Bob's pin on pubList.
	if _, err := env.svc.UpdateList(env.ctx, alice, pubList.ID, "Core Devs Private", "Now private", true); err != nil {
		t.Fatalf("UpdateList to private: %v", err)
	}
	bobPinned, err := env.svc.ListPinnedLists(env.ctx, bob)
	if err != nil || len(bobPinned) != 0 {
		t.Fatalf("expected Bob's pin pruned after list became private, got %+v (err=%v)", bobPinned, err)
	}

	// Unpinning allows pinning the 6th list.
	if err := env.svc.UnpinList(env.ctx, alice, extraLists[4].ID); err != nil {
		t.Fatalf("UnpinList: %v", err)
	}
	if err := env.svc.PinList(env.ctx, alice, extraLists[5].ID); err != nil {
		t.Fatalf("PinList after unpin: %v", err)
	}

	// DeleteList cleans up.
	if err := env.svc.DeleteList(env.ctx, alice, extraLists[5].ID); err != nil {
		t.Fatalf("DeleteList: %v", err)
	}
}

func TestStarterPacks(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_sp")
	bob := env.createUser(t, "bob_sp")
	carol := env.createUser(t, "carol_sp")

	// First pack gets clean slug "go-systems".
	p1, err := env.svc.CreateStarterPack(env.ctx, alice, "Go & Systems!", "Low-level builders", []int64{bob, bob, carol})
	if err != nil {
		t.Fatalf("CreateStarterPack p1: %v", err)
	}
	if p1.Slug != "go-systems" {
		t.Fatalf("expected slug 'go-systems', got %q", p1.Slug)
	}
	if p1.MemberCount != 2 {
		t.Fatalf("expected deduplicated member_count=2, got %d", p1.MemberCount)
	}

	// Second pack with same name gets unique collision-free slug.
	p2, err := env.svc.CreateStarterPack(env.ctx, bob, "Go & Systems!", "Another bundle", nil)
	if err != nil {
		t.Fatalf("CreateStarterPack p2 collision: %v", err)
	}
	if p2.Slug == p1.Slug || !strings.HasPrefix(p2.Slug, "go-systems-") {
		t.Fatalf("expected suffixed unique slug for p2, got %q", p2.Slug)
	}

	// GetStarterPack by slug.
	gotPack, memberIDs, err := env.svc.GetStarterPack(env.ctx, p1.Slug)
	if err != nil {
		t.Fatalf("GetStarterPack: %v", err)
	}
	if gotPack.ID != p1.ID || len(memberIDs) != 2 {
		t.Fatalf("GetStarterPack mismatch: pack=%+v members=%v", gotPack, memberIDs)
	}

	// ListStarterPacks returns newest first (p2, p1).
	packs, err := env.svc.ListStarterPacks(env.ctx, 10)
	if err != nil || len(packs) != 2 || packs[0].ID != p2.ID || packs[1].ID != p1.ID {
		t.Fatalf("ListStarterPacks order mismatch: %+v (err=%v)", packs, err)
	}

	// Non-owner cannot add/remove/delete.
	if err := env.svc.AddStarterPackMember(env.ctx, bob, p1.ID, alice); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 for non-owner AddStarterPackMember, got %v", err)
	}
	if err := env.svc.AddStarterPackMember(env.ctx, alice, p1.ID, alice); err != nil {
		t.Fatalf("AddStarterPackMember: %v", err)
	}
	if err := env.svc.RemoveStarterPackMember(env.ctx, alice, p1.ID, carol); err != nil {
		t.Fatalf("RemoveStarterPackMember: %v", err)
	}
	gotPack, memberIDs, err = env.svc.GetStarterPack(env.ctx, p1.Slug)
	if err != nil || gotPack.MemberCount != 2 || len(memberIDs) != 2 {
		t.Fatalf("after add+remove expected member_count=2, got pack=%+v members=%v (err=%v)", gotPack, memberIDs, err)
	}

	// Enforcing MaxStarterPackMembers (150) on CreateStarterPack.
	tooMany := make([]int64, power.MaxStarterPackMembers+1)
	for i := range tooMany {
		tooMany[i] = int64(i + 1)
	}
	if _, err := env.svc.CreateStarterPack(env.ctx, alice, "Too Large Pack", "Over cap", tooMany); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected 422 exceeding MaxStarterPackMembers, got %v", err)
	}

	// Suspended members must be excluded by GetStarterPack.
	suspAt := time.Now().UTC()
	suspUser := env.createUser(t, "susp_sp", func(o *userOpts) { o.suspendedAt = &suspAt })
	pWithSusp, err := env.svc.CreateStarterPack(env.ctx, alice, "Active Only Pack", "Filters suspended", []int64{bob, suspUser, carol})
	if err != nil {
		t.Fatalf("CreateStarterPack pWithSusp: %v", err)
	}
	gotSuspPack, activeMembers, err := env.svc.GetStarterPack(env.ctx, pWithSusp.Slug)
	if err != nil {
		t.Fatalf("GetStarterPack pWithSusp: %v", err)
	}
	if len(activeMembers) != 2 || gotSuspPack.MemberCount != 2 {
		t.Fatalf("expected 2 non-suspended members, got pack=%+v members=%v", gotSuspPack, activeMembers)
	}
	for _, uid := range activeMembers {
		if uid == suspUser {
			t.Fatalf("suspended user %d must be excluded from GetStarterPack", suspUser)
		}
	}

	if err := env.svc.DeleteStarterPack(env.ctx, bob, p1.ID); !isAppErr(err, http.StatusForbidden, model.ErrCodeForbidden) {
		t.Fatalf("expected 403 for non-owner DeleteStarterPack, got %v", err)
	}
	if err := env.svc.DeleteStarterPack(env.ctx, alice, p1.ID); err != nil {
		t.Fatalf("DeleteStarterPack: %v", err)
	}
	if _, _, err := env.svc.GetStarterPack(env.ctx, p1.Slug); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		t.Fatalf("expected 404 after delete, got %v", err)
	}
}

func TestTimelineMarkers(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_mk")

	// Missing marker returns (nil, nil).
	m, err := env.svc.GetMarker(env.ctx, alice, "following")
	if err != nil || m != nil {
		t.Fatalf("expected (nil, nil) for unset marker, got (%+v, %v)", m, err)
	}

	// Invalid feed keys rejected.
	for _, bad := range []string{"", "home", "list:", "list:abc", "list:-5", "list:0", "list:0123", strings.Repeat("a", 33)} {
		if _, err := env.svc.UpsertMarker(env.ctx, alice, bad, 100); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
			t.Fatalf("expected validation error for feedKey %q, got %v", bad, err)
		}
	}
	if _, err := env.svc.UpsertMarker(env.ctx, alice, "latest", 0); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected validation error for postID=0, got %v", err)
	}

	// Upsert following, latest, and list:<id>.
	m1, err := env.svc.UpsertMarker(env.ctx, alice, "FOLLOWING", 1001)
	if err != nil || m1.FeedKey != "following" || m1.LastReadPostID != 1001 {
		t.Fatalf("UpsertMarker following: %+v, err=%v", m1, err)
	}
	m2, err := env.svc.UpsertMarker(env.ctx, alice, "following", 2002)
	if err != nil || m2.LastReadPostID != 2002 {
		t.Fatalf("UpsertMarker update: %+v, err=%v", m2, err)
	}
	got, err := env.svc.GetMarker(env.ctx, alice, "following")
	if err != nil || got == nil || got.LastReadPostID != 2002 {
		t.Fatalf("GetMarker after update: %+v, err=%v", got, err)
	}

	mList, err := env.svc.UpsertMarker(env.ctx, alice, "list:987654321", 5555)
	if err != nil || mList.FeedKey != "list:987654321" || mList.LastReadPostID != 5555 {
		t.Fatalf("UpsertMarker list:<id>: %+v, err=%v", mList, err)
	}
}

func TestAccountExportAndAutoDelete(t *testing.T) {
	env := setupPowerEnv(t)
	us := "US"
	alice := env.createUser(t, "alice_exp", func(o *userOpts) {
		o.bio = "Export bio"
		o.originCountry = &us
		o.isProtected = true
		o.dmPolicy = model.DMPolicyFollowing
		o.autoDeleteDays = 30
		o.totpEnabled = true
	})
	bob := env.createUser(t, "bob_exp", func(o *userOpts) {
		o.autoDeleteDays = 0
	})
	// Privacy test users for bookmarked posts export filtering.
	blockedByUser := env.createUser(t, "blocker_exp")
	aliceBlockedUser := env.createUser(t, "blocked_by_alice_exp")
	suspTime := time.Now().UTC()
	suspendedUser := env.createUser(t, "suspended_exp", func(o *userOpts) { o.suspendedAt = &suspTime })
	unfollowedProtected := env.createUser(t, "prot_unfollowed_exp", func(o *userOpts) { o.isProtected = true })
	followedProtected := env.createUser(t, "prot_followed_exp", func(o *userOpts) { o.isProtected = true })

	// Set custom instance name.
	if _, err := env.pool.Exec(env.ctx, `UPDATE instance_settings SET instance_name = 'Tersewire HQ' WHERE id = 1`); err != nil {
		t.Fatalf("update instance_name: %v", err)
	}

	now := time.Now().UTC()
	pOldPinned := env.createPost(t, alice, "Pinned old post (60d)", now.Add(-60*24*time.Hour))
	pOld1 := env.createPost(t, alice, "Old post 1 (45d)", now.Add(-45*24*time.Hour))
	pOld2 := env.createPost(t, alice, "Old post 2 (90d)", now.Add(-90*24*time.Hour))
	pRecent := env.createPost(t, alice, "Recent post (2d)", now.Add(-2*24*time.Hour))
	pBobOld := env.createPost(t, bob, "Bob 400d old post", now.Add(-400*24*time.Hour))
	pBlockedBy := env.createPost(t, blockedByUser, "Secret post from user who blocked Alice")
	pAliceBlocked := env.createPost(t, aliceBlockedUser, "Post from user Alice blocked")
	pSuspended := env.createPost(t, suspendedUser, "Post from suspended user")
	pUnfollowedProt := env.createPost(t, unfollowedProtected, "Private post from unfollowed protected user")
	pFollowedProt := env.createPost(t, followedProtected, "Visible post from followed protected user")

	// Pin pOldPinned on Alice.
	if _, err := env.pool.Exec(env.ctx, `UPDATE users SET pinned_post_id = $1 WHERE id = $2`, pOldPinned, alice); err != nil {
		t.Fatalf("set pinned_post_id: %v", err)
	}

	// Attach media to pRecent.
	mediaID := env.sf.MustNextID()
	if _, err := env.pool.Exec(env.ctx, `
		INSERT INTO media (id, owner_id, storage_key, mime_type, width, height, size_bytes, alt_text)
		VALUES ($1, $2, 'photo.jpg', 'image/jpeg', 800, 600, 12345, 'A test photo')
	`, mediaID, alice); err != nil {
		t.Fatalf("insert media: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `
		INSERT INTO post_media (post_id, media_id, position) VALUES ($1, $2, 0)
	`, pRecent, mediaID); err != nil {
		t.Fatalf("insert post_media: %v", err)
	}

	// Social graph, blocks, likes, bookmarks, folder, list, muted word.
	env.addFlockEdge(t, alice, bob, model.EdgeFollow, model.EdgeStateNormal)
	env.addFlockEdge(t, bob, alice, model.EdgeFollow, model.EdgeStateNormal)
	env.addFlockEdge(t, alice, followedProtected, model.EdgeFollow, model.EdgeStateNormal)
	env.addFlockEdge(t, blockedByUser, alice, model.EdgeBlock, model.EdgeStateNormal)
	env.addFlockEdge(t, alice, aliceBlockedUser, model.EdgeBlock, model.EdgeStateNormal)
	if _, err := env.pool.Exec(env.ctx, `INSERT INTO likes (user_id, post_id) VALUES ($1, $2)`, alice, pRecent); err != nil {
		t.Fatalf("insert like: %v", err)
	}
	// Bookmark all posts, including ones that MUST be filtered out on export.
	for _, pid := range []int64{pBobOld, pRecent, pFollowedProt, pBlockedBy, pAliceBlocked, pSuspended, pUnfollowedProt} {
		env.addBookmark(t, alice, pid)
	}
	folder, err := env.svc.CreateBookmarkFolder(env.ctx, alice, "Saved")
	if err != nil {
		t.Fatalf("CreateBookmarkFolder: %v", err)
	}
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, pBobOld, &folder.ID); err != nil {
		t.Fatalf("AssignBookmarkFolder: %v", err)
	}
	if _, err := env.svc.CreateList(env.ctx, alice, "My Friends", "Close circle", true); err != nil {
		t.Fatalf("CreateList: %v", err)
	}
	if _, err := env.svc.AddMutedWord(env.ctx, alice, "spoilers", model.MutedWordMatchContains, model.MutedWordScopeBoth, 0); err != nil {
		t.Fatalf("AddMutedWord: %v", err)
	}

	// Export account data and verify full fidelity, privacy filtering & JSON serialization.
	exp, err := env.svc.ExportAccountData(env.ctx, alice)
	if err != nil {
		t.Fatalf("ExportAccountData: %v", err)
	}
	if exp.Instance != "Tersewire HQ" {
		t.Fatalf("expected Instance 'Tersewire HQ', got %q", exp.Instance)
	}
	if exp.User == nil || exp.User.Handle != "alice_exp" || exp.User.OriginCountry != "US" || !exp.User.IsProtected || exp.User.AutoDeleteDays != 30 || !exp.User.TOTPEnabled {
		t.Fatalf("unexpected exported user: %+v", exp.User)
	}
	if len(exp.Posts) != 4 {
		t.Fatalf("expected 4 live authored posts, got %d", len(exp.Posts))
	}
	// Check media & flags on exported posts.
	foundPinned, foundMediaLiked := false, false
	for _, p := range exp.Posts {
		if p.ID == pOldPinned && p.IsPinned {
			foundPinned = true
		}
		if p.ID == pRecent && p.Liked && len(p.Media) == 1 && p.Media[0].URL == "/media/photo.jpg" {
			foundMediaLiked = true
		}
	}
	if !foundPinned || !foundMediaLiked {
		t.Fatalf("expected pinned=%v and media+liked=%v on exported posts", foundPinned, foundMediaLiked)
	}
	if len(exp.Following) != 2 {
		t.Fatalf("unexpected following export: %v", exp.Following)
	}
	if len(exp.Followers) != 1 || exp.Followers[0] != "bob_exp" {
		t.Fatalf("unexpected followers export: %v", exp.Followers)
	}
	// Bookmarks export MUST contain ONLY pBobOld (public), pRecent (own protected), and pFollowedProt (followed protected).
	// Blocked (either direction), suspended, and unfollowed protected posts MUST NOT leak!
	bmSet := make(map[int64]bool, len(exp.Bookmarks))
	for _, bm := range exp.Bookmarks {
		bmSet[bm.ID] = true
		if !bm.Bookmarked {
			t.Fatalf("expected Bookmarked=true on exported bookmark %d", bm.ID)
		}
	}
	if len(bmSet) != 3 || !bmSet[pBobOld] || !bmSet[pRecent] || !bmSet[pFollowedProt] {
		t.Fatalf("expected bookmarks export to contain only [pBobOld, pRecent, pFollowedProt], got %v", bmSet)
	}
	for _, forbiddenID := range []int64{pBlockedBy, pAliceBlocked, pSuspended, pUnfollowedProt} {
		if bmSet[forbiddenID] {
			t.Fatalf("privacy leak: forbidden bookmarked post %d was exported!", forbiddenID)
		}
	}
	if len(exp.BookmarkFolders) != 1 || exp.BookmarkFolders[0].ItemCount != 1 {
		t.Fatalf("unexpected bookmark folders export: %+v", exp.BookmarkFolders)
	}
	if len(exp.Lists) != 1 || len(exp.MutedWords) != 1 {
		t.Fatalf("unexpected lists/muted_words counts: %d/%d", len(exp.Lists), len(exp.MutedWords))
	}
	rawJSON, err := json.Marshal(exp)
	if err != nil || strings.Contains(string(rawJSON), "password_hash") || strings.Contains(string(rawJSON), "totp_secret") {
		t.Fatalf("export JSON marshal failed or leaked secret: err=%v", err)
	}

	// Nonexistent user export -> 404.
	if _, err := env.svc.ExportAccountData(env.ctx, 999999999); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		t.Fatalf("expected 404 for unknown user export, got %v", err)
	}

	// Register AutoDeleteHook to verify cache/timeline invalidation callback receives each deleted (postID, authorID).
	var (
		hookMu      sync.Mutex
		hookDeleted = map[int64]int64{}
	)
	env.svc.SetAutoDeleteHook(func(_ context.Context, postID, authorID int64, _ []int64) {
		hookMu.Lock()
		hookDeleted[postID] = authorID
		hookMu.Unlock()
	})

	// RunAutoDelete: should soft-delete pOld1 and pOld2 ONLY (preserving pOldPinned, pRecent, and pBobOld).
	deleted, err := env.svc.RunAutoDelete(env.ctx)
	if err != nil {
		t.Fatalf("RunAutoDelete: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("expected 2 auto-deleted posts, got %d", deleted)
	}
	hookMu.Lock()
	if len(hookDeleted) != 2 || hookDeleted[pOld1] != alice || hookDeleted[pOld2] != alice {
		hookMu.Unlock()
		t.Fatalf("AutoDeleteHook mismatch: got %v, want {%d:%d, %d:%d}", hookDeleted, pOld1, alice, pOld2, alice)
	}
	hookMu.Unlock()

	// Verify DB state: pOld1 & pOld2 deleted; pOldPinned, pRecent, pBobOld live.
	var liveCount int
	if err := env.pool.QueryRow(env.ctx, `SELECT COUNT(*) FROM posts WHERE author_id = $1 AND deleted_at IS NULL`, alice).Scan(&liveCount); err != nil {
		t.Fatalf("count alice live posts: %v", err)
	}
	if liveCount != 2 {
		t.Fatalf("expected 2 live posts for alice (pinned + recent), got %d", liveCount)
	}
	var pinnedDeletedAt *time.Time
	if err := env.pool.QueryRow(env.ctx, `SELECT deleted_at FROM posts WHERE id = $1`, pOldPinned).Scan(&pinnedDeletedAt); err != nil || pinnedDeletedAt != nil {
		t.Fatalf("pinned post must NEVER be auto-deleted: deleted_at=%v err=%v", pinnedDeletedAt, err)
	}
	var old1DeletedAt, old2DeletedAt *time.Time
	_ = env.pool.QueryRow(env.ctx, `SELECT deleted_at FROM posts WHERE id = $1`, pOld1).Scan(&old1DeletedAt)
	_ = env.pool.QueryRow(env.ctx, `SELECT deleted_at FROM posts WHERE id = $1`, pOld2).Scan(&old2DeletedAt)
	if old1DeletedAt == nil || old2DeletedAt == nil {
		t.Fatalf("expected old unpinned posts soft-deleted: old1=%v old2=%v", old1DeletedAt, old2DeletedAt)
	}

	// Verify users.post_count decremented from 4 -> 2 for Alice, unchanged (1) for Bob.
	var alicePostCount, bobPostCount int
	_ = env.pool.QueryRow(env.ctx, `SELECT post_count FROM users WHERE id = $1`, alice).Scan(&alicePostCount)
	_ = env.pool.QueryRow(env.ctx, `SELECT post_count FROM users WHERE id = $1`, bob).Scan(&bobPostCount)
	if alicePostCount != 2 || bobPostCount != 1 {
		t.Fatalf("unexpected post_counts after auto-delete: alice=%d (want 2), bob=%d (want 1)", alicePostCount, bobPostCount)
	}

	// Second RunAutoDelete is idempotent (0 deleted).
	deleted2, err := env.svc.RunAutoDelete(env.ctx)
	if err != nil || deleted2 != 0 {
		t.Fatalf("expected 0 on second RunAutoDelete, got %d (err=%v)", deleted2, err)
	}

	// StartAutoDeleteWorker picks up a newly inserted old post and exits cleanly on cancel.
	pOld3 := env.createPost(t, alice, "Old post 3 for worker", now.Add(-40*24*time.Hour))
	workerCtx, workerCancel := context.WithCancel(env.ctx)
	doneCh := env.svc.StartAutoDeleteWorker(workerCtx, 25*time.Millisecond)

	deadline := time.Now().Add(2 * time.Second)
	var old3DeletedAt *time.Time
	for time.Now().Before(deadline) {
		_ = env.pool.QueryRow(env.ctx, `SELECT deleted_at FROM posts WHERE id = $1`, pOld3).Scan(&old3DeletedAt)
		if old3DeletedAt != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	workerCancel()
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("StartAutoDeleteWorker did not exit promptly after cancel")
	}
	if old3DeletedAt == nil {
		t.Fatalf("StartAutoDeleteWorker did not soft-delete eligible post %d", pOld3)
	}
	hookMu.Lock()
	if hookDeleted[pOld3] != alice {
		hookMu.Unlock()
		t.Fatalf("AutoDeleteHook was not invoked by background worker for pOld3=%d", pOld3)
	}
	hookMu.Unlock()
}

func TestScheduledDraftBlockedForSuspendedAccount(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_susp_draft")

	future := time.Now().UTC().Add(1 * time.Hour)
	draft, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{
		Body:        "Must never publish once suspended",
		ScheduledAt: &future,
	})
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `UPDATE post_drafts SET scheduled_at = NOW() - INTERVAL '2 minutes' WHERE id = $1`, draft.ID); err != nil {
		t.Fatalf("backdate draft: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, alice); err != nil {
		t.Fatalf("suspend alice: %v", err)
	}

	called := 0
	published, pubErr := env.svc.PublishDueScheduled(env.ctx, func(_ context.Context, _ model.PostDraft) (int64, error) {
		called++
		return env.sf.MustNextID(), nil
	})
	if published != 0 {
		t.Fatalf("expected 0 published drafts for suspended user, got %d", published)
	}
	if called != 0 {
		t.Fatalf("publishFn must NEVER be called for suspended user, called %d times", called)
	}
	if !isAppErr(pubErr, http.StatusForbidden, model.ErrCodeAccountSuspended) {
		t.Fatalf("expected ACCOUNT_SUSPENDED error, got %v", pubErr)
	}

	var (
		publishedPostID *int64
		attempts        int
		lastError       string
		failedAt        *time.Time
	)
	if err := env.pool.QueryRow(env.ctx, `
		SELECT published_post_id, publish_attempts, last_error, failed_at
		FROM post_drafts
		WHERE id = $1
	`, draft.ID).Scan(&publishedPostID, &attempts, &lastError, &failedAt); err != nil {
		t.Fatalf("query quarantined draft: %v", err)
	}
	if publishedPostID != nil {
		t.Fatalf("expected published_post_id=nil, got %d", *publishedPostID)
	}
	if attempts != 1 || lastError == "" || failedAt == nil {
		t.Fatalf("expected attempts=1, non-empty last_error, non-nil failed_at; got attempts=%d last_error=%q failed_at=%v", attempts, lastError, failedAt)
	}

	// Second run must skip the permanently quarantined draft without retrying.
	published2, pubErr2 := env.svc.PublishDueScheduled(env.ctx, func(_ context.Context, _ model.PostDraft) (int64, error) {
		called++
		return env.sf.MustNextID(), nil
	})
	if published2 != 0 || pubErr2 != nil || called != 0 {
		t.Fatalf("expected quarantined draft to be skipped on retry, got published=%d err=%v called=%d", published2, pubErr2, called)
	}
}

func TestRunAutoDeleteDecrementsParentCountersAndInvalidatesRelated(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_autodel_cnt")
	bob := env.createUser(t, "bob_autodel_cnt")

	if _, err := env.pool.Exec(env.ctx, `UPDATE users SET auto_delete_days = 30 WHERE id = $1`, alice); err != nil {
		t.Fatalf("set alice auto_delete_days: %v", err)
	}

	now := time.Now().UTC()
	bobPost := env.createPost(t, bob, "Bob root post", now.Add(-60*24*time.Hour))

	// Create 3 old posts by Alice referencing bobPost (reply, repost, quote) and set Bob's counters.
	oldTime := now.Add(-45 * 24 * time.Hour)
	replyID := env.sf.MustNextID()
	repostID := env.sf.MustNextID()
	quoteID := env.sf.MustNextID()

	if _, err := env.pool.Exec(env.ctx, `
		INSERT INTO posts (id, author_id, body, entities, in_reply_to_post_id, in_reply_to_user_id, conversation_id, created_at)
		VALUES ($1, $2, 'Old reply', '{"mentions":[],"hashtags":[],"urls":[]}'::jsonb, $3, $4, $3, $5)
	`, replyID, alice, bobPost, bob, oldTime); err != nil {
		t.Fatalf("insert old reply: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id, repost_of_id, created_at)
		VALUES ($1, $2, '', '{"mentions":[],"hashtags":[],"urls":[]}'::jsonb, $1, $3, $4)
	`, repostID, alice, bobPost, oldTime); err != nil {
		t.Fatalf("insert old repost: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id, quote_of_id, created_at)
		VALUES ($1, $2, 'Old quote', '{"mentions":[],"hashtags":[],"urls":[]}'::jsonb, $1, $3, $4)
	`, quoteID, alice, bobPost, oldTime); err != nil {
		t.Fatalf("insert old quote: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `UPDATE users SET post_count = 3 WHERE id = $1`, alice); err != nil {
		t.Fatalf("set alice post_count: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `
		UPDATE posts SET reply_count = 2, repost_count = 1, quote_count = 1 WHERE id = $1
	`, bobPost); err != nil {
		t.Fatalf("set bobPost counters: %v", err)
	}

	var (
		hookMu       sync.Mutex
		relatedSeen  = map[int64][]int64{}
		hookCtxValid = true
	)
	env.svc.SetAutoDeleteHook(func(hookCtx context.Context, postID, _ int64, relatedPostIDs []int64) {
		hookMu.Lock()
		defer hookMu.Unlock()
		if hookCtx.Err() != nil {
			hookCtxValid = false
		}
		relatedSeen[postID] = append([]int64(nil), relatedPostIDs...)
	})

	deleted, err := env.svc.RunAutoDelete(env.ctx)
	if err != nil {
		t.Fatalf("RunAutoDelete: %v", err)
	}
	if deleted != 3 {
		t.Fatalf("expected 3 auto-deleted posts, got %d", deleted)
	}

	var replyCnt, repostCnt, quoteCnt int
	if err := env.pool.QueryRow(env.ctx, `
		SELECT reply_count, repost_count, quote_count FROM posts WHERE id = $1
	`, bobPost).Scan(&replyCnt, &repostCnt, &quoteCnt); err != nil {
		t.Fatalf("query bobPost counters: %v", err)
	}
	if replyCnt != 1 || repostCnt != 0 || quoteCnt != 0 {
		t.Fatalf("unexpected bobPost counters after RunAutoDelete: reply=%d (want 1) repost=%d (want 0) quote=%d (want 0)", replyCnt, repostCnt, quoteCnt)
	}

	hookMu.Lock()
	defer hookMu.Unlock()
	if !hookCtxValid {
		t.Fatal("expected AutoDeleteHook to receive a non-canceled hookCtx")
	}
	for _, id := range []int64{replyID, repostID, quoteID} {
		rel := relatedSeen[id]
		if len(rel) != 1 || rel[0] != bobPost {
			t.Fatalf("expected relatedPostIDs=[%d] for deleted post %d, got %v", bobPost, id, rel)
		}
	}
}

func equalInt64Slice(a, b []int64) bool {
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

func TestRunAutoDeleteCascadesBareRepostsAndHook(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_autodel_rp")
	bob := env.createUser(t, "bob_autodel_rp")
	carol := env.createUser(t, "carol_autodel_rp")

	if _, err := env.pool.Exec(env.ctx, `UPDATE users SET auto_delete_days = 30 WHERE id = $1`, alice); err != nil {
		t.Fatalf("set alice auto_delete_days: %v", err)
	}

	now := time.Now().UTC()
	oldPost := env.createPost(t, alice, "Alice old post", now.Add(-45*24*time.Hour))

	// Bob and Carol recently bare-reposted Alice's old post (neither has auto-delete enabled).
	bobRepost := env.sf.MustNextID()
	carolRepost := env.sf.MustNextID()
	if _, err := env.pool.Exec(env.ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id, repost_of_id, created_at)
		VALUES
			($1, $2, '', '{"mentions":[],"hashtags":[],"urls":[]}'::jsonb, $1, $3, $4),
			($5, $6, '', '{"mentions":[],"hashtags":[],"urls":[]}'::jsonb, $5, $3, $4)
	`, bobRepost, bob, oldPost, now.Add(-1*time.Hour), carolRepost, carol); err != nil {
		t.Fatalf("insert bare reposts: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `
		UPDATE users SET post_count = 1 WHERE id = ANY($1::bigint[])
	`, []int64{alice, bob, carol}); err != nil {
		t.Fatalf("set initial post_counts: %v", err)
	}

	var (
		hookMu      sync.Mutex
		hookSeen    = map[int64]int64{}
		hookRelated = map[int64][]int64{}
	)
	env.svc.SetAutoDeleteHook(func(_ context.Context, postID, authorID int64, relatedPostIDs []int64) {
		hookMu.Lock()
		defer hookMu.Unlock()
		hookSeen[postID] = authorID
		hookRelated[postID] = append([]int64(nil), relatedPostIDs...)
	})

	deleted, err := env.svc.RunAutoDelete(env.ctx)
	if err != nil {
		t.Fatalf("RunAutoDelete: %v", err)
	}
	if deleted != 3 {
		t.Fatalf("expected 3 soft-deleted posts (1 doomed + 2 cascaded bare reposts), got %d", deleted)
	}

	// All 3 posts must be soft-deleted.
	var liveCount int
	if err := env.pool.QueryRow(env.ctx, `
		SELECT COUNT(*) FROM posts WHERE id = ANY($1::bigint[]) AND deleted_at IS NULL
	`, []int64{oldPost, bobRepost, carolRepost}).Scan(&liveCount); err != nil {
		t.Fatalf("query live posts: %v", err)
	}
	if liveCount != 0 {
		t.Fatalf("expected 0 live posts after cascade auto-delete, got %d", liveCount)
	}

	// All 3 users' post_count must be decremented to 0.
	for _, tc := range []struct {
		name string
		uid  int64
	}{
		{"alice", alice},
		{"bob", bob},
		{"carol", carol},
	} {
		var pc int
		if err := env.pool.QueryRow(env.ctx, `SELECT post_count FROM users WHERE id = $1`, tc.uid).Scan(&pc); err != nil {
			t.Fatalf("query %s post_count: %v", tc.name, err)
		}
		if pc != 0 {
			t.Fatalf("expected %s post_count=0 after cascade auto-delete, got %d", tc.name, pc)
		}
	}

	// AutoDeleteHook must have been invoked for oldPost AND both cascaded bare reposts.
	hookMu.Lock()
	defer hookMu.Unlock()
	if hookSeen[oldPost] != alice || hookSeen[bobRepost] != bob || hookSeen[carolRepost] != carol {
		t.Fatalf("unexpected AutoDeleteHook invocations: %+v", hookSeen)
	}
	if !equalInt64Slice(hookRelated[bobRepost], []int64{oldPost}) || !equalInt64Slice(hookRelated[carolRepost], []int64{oldPost}) {
		t.Fatalf("expected cascaded bare repost hooks to include target %d, got bob=%v carol=%v", oldPost, hookRelated[bobRepost], hookRelated[carolRepost])
	}
}

func TestPinListVsUpdateListPrivateQuotaRace(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_pinrace")
	bob := env.createUser(t, "bob_pinrace")

	// 1. Stale/invisible private list pin row must NOT consume Bob's 5-pin visible quota.
	stalePriv, err := env.svc.CreateList(env.ctx, alice, "Stale Private", "", true)
	if err != nil {
		t.Fatalf("CreateList stalePriv: %v", err)
	}
	// Simulate a legacy/direct DB stale pin row by Bob on Alice's private list.
	if _, err := env.pool.Exec(env.ctx, `
		INSERT INTO user_pinned_lists (user_id, list_id, position) VALUES ($1, $2, 0)
	`, bob, stalePriv.ID); err != nil {
		t.Fatalf("seed stale invisible pin: %v", err)
	}

	var pubLists []*model.UserList
	for i := 0; i < 6; i++ {
		l, err := env.svc.CreateList(env.ctx, alice, fmt.Sprintf("Pub Quota %d", i), "", false)
		if err != nil {
			t.Fatalf("CreateList pub %d: %v", i, err)
		}
		pubLists = append(pubLists, l)
	}
	// Bob must be able to pin 5 visible public lists despite the invisible private pin row.
	for i := 0; i < 5; i++ {
		if err := env.svc.PinList(env.ctx, bob, pubLists[i].ID); err != nil {
			t.Fatalf("PinList visible #%d failed unexpectedly: %v", i+1, err)
		}
	}
	// 6th visible list pin MUST be rejected!
	if err := env.svc.PinList(env.ctx, bob, pubLists[5].ID); !isAppErr(err, http.StatusUnprocessableEntity, model.ErrCodeValidationError) {
		t.Fatalf("expected 422 validation error on 6th visible pin, got %v", err)
	}
	// Unpin all of Bob's pins for the concurrency race test below.
	for i := 0; i < 5; i++ {
		_ = env.svc.UnpinList(env.ctx, bob, pubLists[i].ID)
	}

	// 2. Concurrent race: PinList(bob, L) vs UpdateList(alice, L, isPrivate=true) across 15 rounds.
	//    In every round, once both finish, Bob MUST have 0 pin rows for the now-private list L!
	for round := 0; round < 15; round++ {
		l, err := env.svc.CreateList(env.ctx, alice, fmt.Sprintf("Race List %d", round), "", false)
		if err != nil {
			t.Fatalf("CreateList race %d: %v", round, err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		var pinErr, updErr error

		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			pinErr = env.svc.PinList(env.ctx, bob, l.ID)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, updErr = env.svc.UpdateList(env.ctx, alice, l.ID, l.Name, l.Description, true)
		}()
		close(start)
		wg.Wait()

		if updErr != nil {
			t.Fatalf("round %d UpdateList failed: %v", round, updErr)
		}
		if pinErr != nil && !isAppErr(pinErr, http.StatusForbidden, model.ErrCodeForbidden) {
			t.Fatalf("round %d PinList unexpected error (expected nil or 403): %v", round, pinErr)
		}

		var leaked int
		if err := env.pool.QueryRow(env.ctx, `
			SELECT COUNT(*) FROM user_pinned_lists WHERE user_id = $1 AND list_id = $2
		`, bob, l.ID).Scan(&leaked); err != nil {
			t.Fatalf("round %d check leaked pin: %v", round, err)
		}
		if leaked != 0 {
			t.Fatalf("round %d leaked non-owner pin row on private list %d", round, l.ID)
		}
	}
}

func TestPublishDueScheduledSingleConnPoolNoDeadlock(t *testing.T) {
	env := setupPowerEnv(t)

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"
	}
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = env.schema + ",public"
	cfg.MaxConns = 1
	cfg.MinConns = 1

	pool1, err := pgxpool.NewWithConfig(env.ctx, cfg)
	if err != nil {
		t.Fatalf("NewWithConfig MaxConns=1: %v", err)
	}
	defer pool1.Close()

	svc1 := power.New(pool1, env.sf)

	alice := env.createUser(t, "sched_pool1_act")
	suspTime := time.Now().UTC()
	suspUser := env.createUser(t, "sched_pool1_susp", func(o *userOpts) { o.suspendedAt = &suspTime })

	future := time.Now().UTC().Add(10 * time.Minute)
	dAct, err := svc1.CreateDraft(env.ctx, alice, power.DraftInput{Body: "Active draft", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft active: %v", err)
	}
	dSusp, err := svc1.CreateDraft(env.ctx, suspUser, power.DraftInput{Body: "Suspended draft", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft suspended: %v", err)
	}
	dExpiredLease, err := svc1.CreateDraft(env.ctx, alice, power.DraftInput{Body: "Expired lease draft", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft expired lease: %v", err)
	}
	dActiveLease, err := svc1.CreateDraft(env.ctx, alice, power.DraftInput{Body: "Active lease draft", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft active lease: %v", err)
	}
	if _, err := pool1.Exec(env.ctx, `
		UPDATE post_drafts SET scheduled_at = NOW() - INTERVAL '2 minutes' WHERE id = ANY($1::bigint[])
	`, []int64{dAct.ID, dSusp.ID, dExpiredLease.ID, dActiveLease.ID}); err != nil {
		t.Fatalf("backdate drafts: %v", err)
	}
	// Mark dExpiredLease with a stale (>5m) lease and dActiveLease with a fresh lease.
	if _, err := pool1.Exec(env.ctx, `
		UPDATE post_drafts SET claimed_at = NOW() - INTERVAL '6 minutes' WHERE id = $1
	`, dExpiredLease.ID); err != nil {
		t.Fatalf("set expired lease: %v", err)
	}
	if _, err := pool1.Exec(env.ctx, `
		UPDATE post_drafts SET claimed_at = NOW() WHERE id = $1
	`, dActiveLease.ID); err != nil {
		t.Fatalf("set active lease: %v", err)
	}

	// Pass an unbounded context (simulating StartScheduler's bgCtx) and verify publishFn
	// receives a bounded deadline AND can open a nested tx on the SAME MaxConns=1 pool!
	var (
		gotDeadlines int
		createdPosts = map[int64]int64{}
	)
	published, pubErr := svc1.PublishDueScheduled(context.Background(), func(pubCtx context.Context, d model.PostDraft) (int64, error) {
		if _, ok := pubCtx.Deadline(); ok {
			gotDeadlines++
		}
		// Open a full transaction on the SAME 1-connection pool (mirrors tweetypie.CreatePost).
		// If claimAndPublishOne held Tx 1 open across publishFn, this would immediately self-deadlock!
		tx, beginErr := pool1.Begin(pubCtx)
		if beginErr != nil {
			return 0, fmt.Errorf("begin publish tx on MaxConns=1 pool: %w", beginErr)
		}
		defer func() { _ = tx.Rollback(pubCtx) }()

		pid := env.sf.MustNextID()
		if _, insErr := tx.Exec(pubCtx, `
			INSERT INTO posts (id, author_id, body, conversation_id)
			VALUES ($1, $2, $3, $1)
		`, pid, d.AuthorID, d.Body); insErr != nil {
			return 0, insErr
		}
		if _, updErr := tx.Exec(pubCtx, `
			UPDATE users SET post_count = post_count + 1 WHERE id = $1
		`, d.AuthorID); updErr != nil {
			return 0, updErr
		}
		if commitErr := tx.Commit(pubCtx); commitErr != nil {
			return 0, commitErr
		}
		createdPosts[d.ID] = pid
		return pid, nil
	})
	if published != 2 {
		t.Fatalf("expected 2 published drafts (active + expired lease) on MaxConns=1 pool, got %d (err=%v)", published, pubErr)
	}
	if gotDeadlines != 2 {
		t.Fatalf("expected publishFn to receive bounded deadline on both calls, got %d", gotDeadlines)
	}
	if !isAppErr(pubErr, http.StatusForbidden, model.ErrCodeAccountSuspended) {
		t.Fatalf("expected ACCOUNT_SUSPENDED for suspended user's draft, got %v", pubErr)
	}
	if createdPosts[dAct.ID] <= 0 || createdPosts[dExpiredLease.ID] <= 0 {
		t.Fatalf("expected posts created for active and expired-lease drafts, got %v", createdPosts)
	}
	if _, doubleClaimed := createdPosts[dActiveLease.ID]; doubleClaimed {
		t.Fatalf("actively leased draft %d must NOT be double-claimed", dActiveLease.ID)
	}

	// Active lease must guard against UpdateDraft (409 Conflict); once expired, UpdateDraft succeeds and clears claimed_at.
	if _, err := svc1.UpdateDraft(env.ctx, alice, dActiveLease.ID, power.DraftInput{
		Body:        "Should fail while actively leased",
		ScheduledAt: &future,
	}); !isAppErr(err, http.StatusConflict, model.ErrCodeConflict) {
		t.Fatalf("expected 409 conflict updating actively leased draft, got %v", err)
	}
	if _, err := pool1.Exec(env.ctx, `
		UPDATE post_drafts SET claimed_at = NOW() - INTERVAL '6 minutes' WHERE id = $1
	`, dActiveLease.ID); err != nil {
		t.Fatalf("expire dActiveLease: %v", err)
	}
	if _, err := svc1.UpdateDraft(env.ctx, alice, dActiveLease.ID, power.DraftInput{
		Body:        "Edited after lease expiry",
		ScheduledAt: &future,
	}); err != nil {
		t.Fatalf("UpdateDraft after lease expiry: %v", err)
	}
	var claimedAt *time.Time
	if err := pool1.QueryRow(env.ctx, `SELECT claimed_at FROM post_drafts WHERE id = $1`, dActiveLease.ID).Scan(&claimedAt); err != nil {
		t.Fatalf("query claimed_at after UpdateDraft: %v", err)
	}
	if claimedAt != nil {
		t.Fatalf("expected UpdateDraft to clear expired claimed_at, got %v", claimedAt)
	}
}

func TestDraftActiveLeaseGuardsAndStaleWorkerFinalization(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_lease_guard")
	future := time.Now().UTC().Add(1 * time.Hour)

	// 1. Fresh claimed_at rejects both UpdateDraft and DeleteDraft with 409 Conflict.
	d1, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{
		Body:        "Original leased body",
		ScheduledAt: &future,
	})
	if err != nil {
		t.Fatalf("CreateDraft d1: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `UPDATE post_drafts SET claimed_at = NOW() WHERE id = $1`, d1.ID); err != nil {
		t.Fatalf("stamp fresh lease on d1: %v", err)
	}

	_, updErr := env.svc.UpdateDraft(env.ctx, alice, d1.ID, power.DraftInput{
		Body:        "Attempted overwrite while leased",
		ScheduledAt: &future,
	})
	if !isAppErr(updErr, http.StatusConflict, model.ErrCodeConflict) || !strings.Contains(updErr.Error(), "currently being published") {
		t.Fatalf("expected 409 Conflict (currently being published) on UpdateDraft, got %v", updErr)
	}
	delErr := env.svc.DeleteDraft(env.ctx, alice, d1.ID)
	if !isAppErr(delErr, http.StatusConflict, model.ErrCodeConflict) || !strings.Contains(delErr.Error(), "currently being published") {
		t.Fatalf("expected 409 Conflict (currently being published) on DeleteDraft, got %v", delErr)
	}

	// Verify d1 remained untouched in DB.
	var bodyAfter string
	var claimedAfter *time.Time
	if err := env.pool.QueryRow(env.ctx, `SELECT body, claimed_at FROM post_drafts WHERE id = $1`, d1.ID).Scan(&bodyAfter, &claimedAfter); err != nil {
		t.Fatalf("query d1 after blocked mutations: %v", err)
	}
	if bodyAfter != "Original leased body" || claimedAfter == nil {
		t.Fatalf("expected d1 unchanged while actively leased, got body=%q claimed_at=%v", bodyAfter, claimedAfter)
	}

	// 2. Once lease expires (>5m), UpdateDraft succeeds and clears claimed_at; DeleteDraft also succeeds.
	if _, err := env.pool.Exec(env.ctx, `UPDATE post_drafts SET claimed_at = NOW() - INTERVAL '6 minutes' WHERE id = $1`, d1.ID); err != nil {
		t.Fatalf("expire d1 lease: %v", err)
	}
	updated, err := env.svc.UpdateDraft(env.ctx, alice, d1.ID, power.DraftInput{
		Body:        "Updated after expiry",
		ScheduledAt: &future,
	})
	if err != nil || updated.Body != "Updated after expiry" {
		t.Fatalf("expected UpdateDraft after lease expiry to succeed, got %+v err=%v", updated, err)
	}
	if err := env.pool.QueryRow(env.ctx, `SELECT claimed_at FROM post_drafts WHERE id = $1`, d1.ID).Scan(&claimedAfter); err != nil {
		t.Fatalf("query d1 claimed_at after update: %v", err)
	}
	if claimedAfter != nil {
		t.Fatalf("expected claimed_at cleared after UpdateDraft, got %v", claimedAfter)
	}

	// Stamp expired lease again and verify DeleteDraft succeeds.
	if _, err := env.pool.Exec(env.ctx, `UPDATE post_drafts SET claimed_at = NOW() - INTERVAL '6 minutes' WHERE id = $1`, d1.ID); err != nil {
		t.Fatalf("set expired lease for delete: %v", err)
	}
	if err := env.svc.DeleteDraft(env.ctx, alice, d1.ID); err != nil {
		t.Fatalf("expected DeleteDraft after lease expiry to succeed, got %v", err)
	}

	// 3. Already-published draft returns 409 Conflict ("already been published") on UpdateDraft and DeleteDraft.
	dPub, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "Already published", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft dPub: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `UPDATE post_drafts SET published_post_id = $2 WHERE id = $1`, dPub.ID, env.sf.MustNextID()); err != nil {
		t.Fatalf("mark dPub published: %v", err)
	}
	if _, err := env.svc.UpdateDraft(env.ctx, alice, dPub.ID, power.DraftInput{Body: "Edit published"}); !isAppErr(err, http.StatusConflict, model.ErrCodeConflict) || !strings.Contains(err.Error(), "already been published") {
		t.Fatalf("expected 409 Conflict (already been published) on UpdateDraft, got %v", err)
	}
	if err := env.svc.DeleteDraft(env.ctx, alice, dPub.ID); !isAppErr(err, http.StatusConflict, model.ErrCodeConflict) || !strings.Contains(err.Error(), "already been published") {
		t.Fatalf("expected 409 Conflict (already been published) on DeleteDraft, got %v", err)
	}

	// 4. Expired worker cannot overwrite a fresh worker's lease or published_post_id!
	dWorkerRace, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "Worker lease race", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft dWorkerRace: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `UPDATE post_drafts SET scheduled_at = NOW() - INTERVAL '2 minutes' WHERE id = $1`, dWorkerRace.ID); err != nil {
		t.Fatalf("backdate dWorkerRace: %v", err)
	}

	workerAClaimed := make(chan struct{})
	releaseWorkerA := make(chan struct{})
	workerBClaimed := make(chan struct{})
	releaseWorkerB := make(chan struct{})

	stalePostID := env.sf.MustNextID()
	freshPostID := env.sf.MustNextID()

	type pubRes struct {
		n   int
		err error
	}
	resA := make(chan pubRes, 1)
	go func() {
		n, pErr := env.svc.PublishDueScheduled(env.ctx, func(_ context.Context, d model.PostDraft) (int64, error) {
			if d.ID != dWorkerRace.ID {
				return env.sf.MustNextID(), nil
			}
			close(workerAClaimed)
			<-releaseWorkerA
			return stalePostID, nil
		})
		resA <- pubRes{n: n, err: pErr}
	}()

	<-workerAClaimed

	// While Worker A is stalled in publishFn, its lease expires (>5m) and Worker B legitimately claims it.
	if _, err := env.pool.Exec(env.ctx, `UPDATE post_drafts SET claimed_at = NOW() - INTERVAL '6 minutes' WHERE id = $1`, dWorkerRace.ID); err != nil {
		t.Fatalf("expire worker A lease: %v", err)
	}

	resB := make(chan pubRes, 1)
	go func() {
		n, pErr := env.svc.PublishDueScheduled(env.ctx, func(_ context.Context, d model.PostDraft) (int64, error) {
			if d.ID != dWorkerRace.ID {
				return env.sf.MustNextID(), nil
			}
			close(workerBClaimed)
			<-releaseWorkerB
			return freshPostID, nil
		})
		resB <- pubRes{n: n, err: pErr}
	}()

	<-workerBClaimed

	// Release stale Worker A first; its finalization UPDATE must match 0 rows and preserve Worker B's fresh lease!
	close(releaseWorkerA)
	gotA := <-resA
	if gotA.n != 0 || gotA.err == nil {
		t.Fatalf("expected stale Worker A to fail finalization with n=0 and lease-lost error, got n=%d err=%v", gotA.n, gotA.err)
	}

	var midPubID *int64
	var midClaimedAt *time.Time
	if err := env.pool.QueryRow(env.ctx, `SELECT published_post_id, claimed_at FROM post_drafts WHERE id = $1`, dWorkerRace.ID).Scan(&midPubID, &midClaimedAt); err != nil {
		t.Fatalf("query dWorkerRace after stale worker A: %v", err)
	}
	if midPubID != nil || midClaimedAt == nil {
		t.Fatalf("stale Worker A corrupted Worker B's fresh lease: published_post_id=%v claimed_at=%v", midPubID, midClaimedAt)
	}

	// Now release Worker B; it owns the current lease token and must finalize cleanly.
	close(releaseWorkerB)
	gotB := <-resB
	if gotB.n != 1 || gotB.err != nil {
		t.Fatalf("expected Worker B to publish cleanly (n=1, err=nil), got n=%d err=%v", gotB.n, gotB.err)
	}

	var finalPubID *int64
	var finalClaimedAt *time.Time
	if err := env.pool.QueryRow(env.ctx, `SELECT published_post_id, claimed_at FROM post_drafts WHERE id = $1`, dWorkerRace.ID).Scan(&finalPubID, &finalClaimedAt); err != nil {
		t.Fatalf("query dWorkerRace final state: %v", err)
	}
	if finalPubID == nil || *finalPubID != freshPostID || finalClaimedAt != nil {
		t.Fatalf("expected final published_post_id=%d and claimed_at=nil, got pub=%v claimed_at=%v", freshPostID, finalPubID, finalClaimedAt)
	}

	// 5. Expired worker also cannot overwrite a draft edited via UpdateDraft after lease expiry!
	dEditRace, err := env.svc.CreateDraft(env.ctx, alice, power.DraftInput{Body: "Pre-edit body", ScheduledAt: &future})
	if err != nil {
		t.Fatalf("CreateDraft dEditRace: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `UPDATE post_drafts SET scheduled_at = NOW() - INTERVAL '2 minutes' WHERE id = $1`, dEditRace.ID); err != nil {
		t.Fatalf("backdate dEditRace: %v", err)
	}

	editWorkerClaimed := make(chan struct{})
	releaseEditWorker := make(chan struct{})
	resEditW := make(chan pubRes, 1)
	go func() {
		n, pErr := env.svc.PublishDueScheduled(env.ctx, func(_ context.Context, d model.PostDraft) (int64, error) {
			if d.ID != dEditRace.ID {
				return env.sf.MustNextID(), nil
			}
			close(editWorkerClaimed)
			<-releaseEditWorker
			return env.sf.MustNextID(), nil
		})
		resEditW <- pubRes{n: n, err: pErr}
	}()

	<-editWorkerClaimed
	if _, err := env.pool.Exec(env.ctx, `UPDATE post_drafts SET claimed_at = NOW() - INTERVAL '6 minutes' WHERE id = $1`, dEditRace.ID); err != nil {
		t.Fatalf("expire dEditRace lease: %v", err)
	}
	if _, err := env.svc.UpdateDraft(env.ctx, alice, dEditRace.ID, power.DraftInput{
		Body:        "Post-expiry edited body",
		ScheduledAt: &future,
	}); err != nil {
		t.Fatalf("UpdateDraft after expiry on dEditRace: %v", err)
	}

	close(releaseEditWorker)
	gotEditW := <-resEditW
	if gotEditW.n != 0 || gotEditW.err == nil {
		t.Fatalf("expected stale worker after UpdateDraft to lose lease (n=0, err!=nil), got n=%d err=%v", gotEditW.n, gotEditW.err)
	}

	var editRaceBody string
	var editRacePubID *int64
	if err := env.pool.QueryRow(env.ctx, `SELECT body, published_post_id FROM post_drafts WHERE id = $1`, dEditRace.ID).Scan(&editRaceBody, &editRacePubID); err != nil {
		t.Fatalf("query dEditRace final state: %v", err)
	}
	if editRaceBody != "Post-expiry edited body" || editRacePubID != nil {
		t.Fatalf("stale worker overwrote edited draft! body=%q published_post_id=%v", editRaceBody, editRacePubID)
	}
}

func TestRunAutoDeleteSinglePassLockOrderInterleavedBareRepost(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_interleaved_ad", func(o *userOpts) { o.autoDeleteDays = 30 })
	bob := env.createUser(t, "bob_interleaved_ad")

	now := time.Now().UTC()
	oldTime := now.Add(-45 * 24 * time.Hour)

	// Create p1 < bobRepost < p2 so the cascaded bare repost ID lies strictly between
	// two auto-delete candidate post IDs (mirroring 100 < 200 < 500).
	p1 := env.createPost(t, alice, "Alice old post 1", oldTime)

	bobRepost := env.sf.MustNextID()
	if _, err := env.pool.Exec(env.ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id, repost_of_id, created_at)
		VALUES ($1, $2, '', '{"mentions":[],"hashtags":[],"urls":[]}'::jsonb, $1, $3, $4)
	`, bobRepost, bob, p1, now.Add(-1*time.Hour)); err != nil {
		t.Fatalf("insert interleaved bare repost: %v", err)
	}
	if _, err := env.pool.Exec(env.ctx, `UPDATE users SET post_count = post_count + 1 WHERE id = $1`, bob); err != nil {
		t.Fatalf("increment bob post_count: %v", err)
	}

	p2 := env.createPost(t, alice, "Alice old post 2", oldTime)

	if !(p1 < bobRepost && bobRepost < p2) {
		t.Fatalf("expected strict ID ordering p1 < bobRepost < p2, got %d, %d, %d", p1, bobRepost, p2)
	}

	// Deterministic lock-order proof against concurrent ascending-ID locker (e.g., FlushViews / ClearBookmarks):
	// Tx B locks bobRepost (200) FIRST, lets RunAutoDelete reach its FOR UPDATE pass, and THEN locks p2 (500).
	// Under two-pass locking ([100, 500] then [200]), RunAutoDelete holds 500 and waits on 200 -> 40P01 deadlock!
	// Under single-pass ascending locking ([100, 200, 500]), RunAutoDelete blocks on 200 BEFORE touching 500 -> zero deadlock!
	txB, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatalf("begin txB: %v", err)
	}
	defer func() { _ = txB.Rollback(env.ctx) }()

	var lockedID int64
	if err := txB.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, bobRepost).Scan(&lockedID); err != nil {
		t.Fatalf("txB lock bobRepost: %v", err)
	}

	var (
		hookMu   sync.Mutex
		hookSeen = map[int64]int64{}
	)
	env.svc.SetAutoDeleteHook(func(_ context.Context, postID, authorID int64, _ []int64) {
		hookMu.Lock()
		defer hookMu.Unlock()
		hookSeen[postID] = authorID
	})

	type adResult struct {
		deleted int64
		err     error
	}
	adCh := make(chan adResult, 1)
	go func() {
		n, adErr := env.svc.RunAutoDelete(env.ctx)
		adCh <- adResult{deleted: n, err: adErr}
	}()

	// Give RunAutoDelete time to enter its FOR UPDATE pass and block on bobRepost.
	time.Sleep(60 * time.Millisecond)

	// Now txB locks p2 (> bobRepost) in ascending posts.id order and commits.
	if err := txB.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, p2).Scan(&lockedID); err != nil {
		t.Fatalf("txB lock p2 (deadlock indicates RunAutoDelete inverted posts.id ASC lock order!): %v", err)
	}
	if err := txB.Commit(env.ctx); err != nil {
		t.Fatalf("commit txB: %v", err)
	}

	res := <-adCh
	if res.err != nil {
		t.Fatalf("RunAutoDelete failed under interleaved bare repost contention: %v", res.err)
	}
	if res.deleted != 3 {
		t.Fatalf("expected 3 soft-deleted posts (p1, bobRepost, p2), got %d", res.deleted)
	}

	var liveCount int
	if err := env.pool.QueryRow(env.ctx, `
		SELECT COUNT(*) FROM posts WHERE id = ANY($1::bigint[]) AND deleted_at IS NULL
	`, []int64{p1, bobRepost, p2}).Scan(&liveCount); err != nil {
		t.Fatalf("count live posts: %v", err)
	}
	if liveCount != 0 {
		t.Fatalf("expected 0 live posts after RunAutoDelete, got %d", liveCount)
	}

	var alicePC, bobPC int
	_ = env.pool.QueryRow(env.ctx, `SELECT post_count FROM users WHERE id = $1`, alice).Scan(&alicePC)
	_ = env.pool.QueryRow(env.ctx, `SELECT post_count FROM users WHERE id = $1`, bob).Scan(&bobPC)
	if alicePC != 0 || bobPC != 0 {
		t.Fatalf("expected post_counts alice=0 bob=0, got alice=%d bob=%d", alicePC, bobPC)
	}

	hookMu.Lock()
	defer hookMu.Unlock()
	if hookSeen[p1] != alice || hookSeen[bobRepost] != bob || hookSeen[p2] != alice {
		t.Fatalf("unexpected AutoDeleteHook invocations: %+v", hookSeen)
	}
}

func TestPinListLocksListBeforeUserNoDeadlock(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_pin_order")
	bob := env.createUser(t, "bob_pin_order")

	pubList, err := env.svc.CreateList(env.ctx, alice, "Lock Order List", "Public", false)
	if err != nil {
		t.Fatalf("CreateList: %v", err)
	}

	// Deterministic lock-order proof against DeleteUserAccount's lists -> users order:
	// Tx A locks lists(pubList) FOR UPDATE FIRST, lets PinList(bob, pubList) start,
	// and THEN locks users(bob) FOR UPDATE.
	// If PinList locked users(bob) before lists(pubList), PostgreSQL aborts with 40P01 deadlock!
	txA, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatalf("begin txA: %v", err)
	}
	defer func() { _ = txA.Rollback(env.ctx) }()

	var lockedID int64
	if err := txA.QueryRow(env.ctx, `SELECT id FROM lists WHERE id = $1 FOR UPDATE`, pubList.ID).Scan(&lockedID); err != nil {
		t.Fatalf("txA lock list: %v", err)
	}

	pinCh := make(chan error, 1)
	go func() {
		pinCh <- env.svc.PinList(env.ctx, bob, pubList.ID)
	}()

	// Give PinList time to reach its first lock (lists FOR SHARE) and block behind txA.
	time.Sleep(60 * time.Millisecond)

	// Now txA locks users(bob) FOR UPDATE (matching global lists -> users order) and commits.
	if err := txA.QueryRow(env.ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, bob).Scan(&lockedID); err != nil {
		t.Fatalf("txA lock user (deadlock indicates PinList inverted lists -> users lock order!): %v", err)
	}
	if err := txA.Commit(env.ctx); err != nil {
		t.Fatalf("commit txA: %v", err)
	}

	if err := <-pinCh; err != nil {
		t.Fatalf("PinList failed after lock-order contention: %v", err)
	}

	pinned, err := env.svc.ListPinnedLists(env.ctx, bob)
	if err != nil || len(pinned) != 1 || pinned[0].ID != pubList.ID {
		t.Fatalf("expected bob to have pubList %d pinned, got %+v (err=%v)", pubList.ID, pinned, err)
	}
}

func TestCreateStarterPackUsersAscendingLockOrderNoDeadlock(t *testing.T) {
	env := setupPowerEnv(t)
	u1 := env.createUser(t, "sp_order_u1")
	u2 := env.createUser(t, "sp_order_u2")
	u3 := env.createUser(t, "sp_order_u3")
	if !(u1 < u2 && u2 < u3) {
		t.Fatalf("expected strict user ID ordering u1 < u2 < u3, got %d, %d, %d", u1, u2, u3)
	}

	// 1. Deterministic lock-order proof against Flock / DeleteUserAccount (users id ASC FOR UPDATE):
	//    txA locks users(u1) FOR UPDATE FIRST, lets CreateStarterPack(owner=u2, members=[u3, u1]) start,
	//    and THEN locks users(u2) and users(u3) FOR UPDATE before committing.
	//    If CreateStarterPack acquired FK FOR KEY SHARE on users(u2) or users(u3) before users(u1),
	//    PostgreSQL would abort with a 40P01 deadlock!
	txA, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatalf("begin txA: %v", err)
	}
	defer func() { _ = txA.Rollback(env.ctx) }()

	var lockedID int64
	if err := txA.QueryRow(env.ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, u1).Scan(&lockedID); err != nil {
		t.Fatalf("txA lock u1: %v", err)
	}

	type packRes struct {
		pack *model.StarterPack
		err  error
	}
	packCh := make(chan packRes, 1)
	go func() {
		p, cErr := env.svc.CreateStarterPack(env.ctx, u2, "Ascending Lock Order Pack", "owner=u2 members=[u3,u1]", []int64{u3, u1})
		packCh <- packRes{pack: p, err: cErr}
	}()

	// Give CreateStarterPack time to enter its ORDER BY id ASC FOR KEY SHARE pass and block on u1.
	time.Sleep(60 * time.Millisecond)

	// Now txA locks u2 and u3 in ascending users.id order and commits.
	if err := txA.QueryRow(env.ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, u2).Scan(&lockedID); err != nil {
		t.Fatalf("txA lock u2 (deadlock indicates CreateStarterPack inverted users.id ASC lock order!): %v", err)
	}
	if err := txA.QueryRow(env.ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, u3).Scan(&lockedID); err != nil {
		t.Fatalf("txA lock u3 (deadlock indicates CreateStarterPack inverted users.id ASC lock order!): %v", err)
	}
	if err := txA.Commit(env.ctx); err != nil {
		t.Fatalf("commit txA: %v", err)
	}

	res := <-packCh
	if res.err != nil {
		t.Fatalf("CreateStarterPack failed under users.id ASC contention: %v", res.err)
	}
	if res.pack.OwnerID != u2 || res.pack.MemberCount != 2 {
		t.Fatalf("unexpected created pack: %+v", res.pack)
	}
	gotPack, memberIDs, err := env.svc.GetStarterPack(env.ctx, res.pack.Slug)
	if err != nil {
		t.Fatalf("GetStarterPack: %v", err)
	}
	if gotPack.MemberCount != 2 || len(memberIDs) != 2 {
		t.Fatalf("expected 2 members, got pack=%+v members=%v", gotPack, memberIDs)
	}
	memberSet := map[int64]bool{}
	for _, id := range memberIDs {
		memberSet[id] = true
	}
	if !memberSet[u1] || !memberSet[u3] {
		t.Fatalf("expected members {%d, %d}, got %v", u1, u3, memberIDs)
	}

	// 2. Non-existent owner must return 404 NotFound.
	if _, err := env.svc.CreateStarterPack(env.ctx, 999999999, "Ghost Owner Pack", "", []int64{u3}); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		t.Fatalf("expected 404 NotFound for missing owner, got %v", err)
	}

	// 3. Concurrent deletion of a member (u1) while CreateStarterPack waits on users(u1) FOR KEY SHARE:
	//    CreateStarterPack filters to surviving locked users without deadlocking or throwing FK errors.
	txB, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatalf("begin txB: %v", err)
	}
	defer func() { _ = txB.Rollback(env.ctx) }()

	if err := txB.QueryRow(env.ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, u1).Scan(&lockedID); err != nil {
		t.Fatalf("txB lock u1: %v", err)
	}

	packCh2 := make(chan packRes, 1)
	go func() {
		p, cErr := env.svc.CreateStarterPack(env.ctx, u2, "Surviving Members Pack", "u1 deleted mid-wait", []int64{u3, u1})
		packCh2 <- packRes{pack: p, err: cErr}
	}()

	time.Sleep(60 * time.Millisecond)

	if _, err := txB.Exec(env.ctx, `DELETE FROM users WHERE id = $1`, u1); err != nil {
		t.Fatalf("txB delete u1: %v", err)
	}
	if err := txB.Commit(env.ctx); err != nil {
		t.Fatalf("commit txB: %v", err)
	}

	res2 := <-packCh2
	if res2.err != nil {
		t.Fatalf("CreateStarterPack failed when member u1 was deleted concurrently: %v", res2.err)
	}
	if res2.pack.MemberCount != 1 {
		t.Fatalf("expected surviving member_count=1, got %+v", res2.pack)
	}
	_, survivingIDs, err := env.svc.GetStarterPack(env.ctx, res2.pack.Slug)
	if err != nil {
		t.Fatalf("GetStarterPack surviving: %v", err)
	}
	if !equalInt64Slice(survivingIDs, []int64{u3}) {
		t.Fatalf("expected surviving members [%d], got %v", u3, survivingIDs)
	}
}

func isDeadlockErr(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

func TestDeleteBookmarkFolderLockOrderNoDeadlock(t *testing.T) {
	env := setupPowerEnv(t)
	alice := env.createUser(t, "alice_bm_lock")
	bob := env.createUser(t, "bob_bm_lock")

	p1 := env.createPost(t, bob, "Lock order post 1")
	p2 := env.createPost(t, bob, "Lock order post 2")
	p3 := env.createPost(t, bob, "Lock order post 3")
	if !(p1 < p2 && p2 < p3) {
		t.Fatalf("expected strict post ID ordering p1 < p2 < p3, got %d, %d, %d", p1, p2, p3)
	}

	// 0. Ownership and empty-folder baseline checks.
	bobFolder, err := env.svc.CreateBookmarkFolder(env.ctx, bob, "Bob Protected Folder")
	if err != nil {
		t.Fatalf("CreateBookmarkFolder bob: %v", err)
	}
	if err := env.svc.DeleteBookmarkFolder(env.ctx, alice, bobFolder.ID); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		t.Fatalf("expected 404 deleting foreign folder, got %v", err)
	}
	if err := env.svc.DeleteBookmarkFolder(env.ctx, alice, 999999999); !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		t.Fatalf("expected 404 deleting missing folder, got %v", err)
	}
	emptyFolder, err := env.svc.CreateBookmarkFolder(env.ctx, alice, "Empty Folder")
	if err != nil {
		t.Fatalf("CreateBookmarkFolder empty: %v", err)
	}
	if err := env.svc.DeleteBookmarkFolder(env.ctx, alice, emptyFolder.ID); err != nil {
		t.Fatalf("DeleteBookmarkFolder empty: %v", err)
	}

	// 1. Deterministic proof against DeleteUserAccount's Tier 1 (posts FOR UPDATE) ->
	//    Tier 2 (DELETE FROM bookmarks) -> Tier 6 (DELETE FROM bookmark_folders):
	//    Under the old code, DeleteBookmarkFolder locked bookmark_folders(f1) FOR UPDATE
	//    first and PG16's ON DELETE SET NULL blocked on txA's bookmarks lock, causing an
	//    immediate deterministic SQLSTATE 40P01 deadlock when txA deleted bookmark_folders(f1).
	f1, err := env.svc.CreateBookmarkFolder(env.ctx, alice, "Race DeleteUserAccount")
	if err != nil {
		t.Fatalf("CreateBookmarkFolder f1: %v", err)
	}
	env.addBookmark(t, alice, p1)
	env.addBookmark(t, alice, p2)
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p1, &f1.ID); err != nil {
		t.Fatalf("AssignBookmarkFolder p1->f1: %v", err)
	}
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p2, &f1.ID); err != nil {
		t.Fatalf("AssignBookmarkFolder p2->f1: %v", err)
	}

	txA, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatalf("begin txA: %v", err)
	}
	defer func() { _ = txA.Rollback(env.ctx) }()

	// Tier 1: lock posts in ascending order FOR UPDATE (matching DeleteUserAccount).
	if _, err := txA.Exec(env.ctx, `
		SELECT id FROM posts WHERE id = ANY($1::bigint[]) ORDER BY id ASC FOR UPDATE
	`, []int64{p1, p2}); err != nil {
		t.Fatalf("txA lock posts: %v", err)
	}
	// Tier 2: delete user's bookmarks (matching DeleteUserAccount).
	if _, err := txA.Exec(env.ctx, `DELETE FROM bookmarks WHERE user_id = $1`, alice); err != nil {
		t.Fatalf("txA delete bookmarks: %v", err)
	}

	delCh1 := make(chan error, 1)
	go func() {
		delCh1 <- env.svc.DeleteBookmarkFolder(env.ctx, alice, f1.ID)
	}()

	// Give DeleteBookmarkFolder time to reach Tier 1 (posts FOR KEY SHARE) and block behind txA.
	time.Sleep(60 * time.Millisecond)

	// Tier 6: txA deletes bookmark_folders(f1) and commits. Must NEVER deadlock (40P01)!
	if _, err := txA.Exec(env.ctx, `DELETE FROM bookmark_folders WHERE id = $1 AND user_id = $2`, f1.ID, alice); err != nil {
		t.Fatalf("txA delete bookmark_folders (40P01 indicates Tier 6 -> Tier 2 inversion!): %v", err)
	}
	if err := txA.Commit(env.ctx); err != nil {
		t.Fatalf("commit txA: %v", err)
	}

	if err := <-delCh1; !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		if isDeadlockErr(err) {
			t.Fatalf("DeleteBookmarkFolder hit SQLSTATE 40P01 deadlock: %v", err)
		}
		t.Fatalf("expected 404 NotFound after concurrent DeleteUserAccount deleted folder, got %v", err)
	}

	// 2. Deterministic proof when txB locks Tier 1 -> Tier 2 -> Tier 6 and commits without deleting:
	//    DeleteBookmarkFolder must wait cleanly at Tier 1, then detach bookmarks (folder_id = NULL)
	//    and delete f2 with zero deadlocks.
	f2, err := env.svc.CreateBookmarkFolder(env.ctx, alice, "Race Contended Keep")
	if err != nil {
		t.Fatalf("CreateBookmarkFolder f2: %v", err)
	}
	env.addBookmark(t, alice, p1)
	env.addBookmark(t, alice, p2)
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p1, &f2.ID); err != nil {
		t.Fatalf("AssignBookmarkFolder p1->f2: %v", err)
	}
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p2, &f2.ID); err != nil {
		t.Fatalf("AssignBookmarkFolder p2->f2: %v", err)
	}

	txB, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatalf("begin txB: %v", err)
	}
	defer func() { _ = txB.Rollback(env.ctx) }()

	var lockedID int64
	if err := txB.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, p1).Scan(&lockedID); err != nil {
		t.Fatalf("txB lock p1: %v", err)
	}

	delCh2 := make(chan error, 1)
	go func() {
		delCh2 <- env.svc.DeleteBookmarkFolder(env.ctx, alice, f2.ID)
	}()

	time.Sleep(60 * time.Millisecond)

	if err := txB.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, p2).Scan(&lockedID); err != nil {
		t.Fatalf("txB lock p2: %v", err)
	}
	if _, err := txB.Exec(env.ctx, `
		SELECT post_id FROM bookmarks
		WHERE user_id = $1 AND post_id = ANY($2::bigint[])
		ORDER BY post_id ASC
		FOR UPDATE
	`, alice, []int64{p1, p2}); err != nil {
		t.Fatalf("txB lock bookmarks: %v", err)
	}
	if err := txB.QueryRow(env.ctx, `SELECT id FROM bookmark_folders WHERE id = $1 FOR UPDATE`, f2.ID).Scan(&lockedID); err != nil {
		t.Fatalf("txB lock bookmark_folders: %v", err)
	}
	if err := txB.Commit(env.ctx); err != nil {
		t.Fatalf("commit txB: %v", err)
	}

	if err := <-delCh2; err != nil {
		t.Fatalf("DeleteBookmarkFolder failed under Tier 1->2->6 contention: %v", err)
	}

	var f2Count int
	if err := env.pool.QueryRow(env.ctx, `SELECT COUNT(*) FROM bookmark_folders WHERE id = $1`, f2.ID).Scan(&f2Count); err != nil {
		t.Fatalf("count f2: %v", err)
	}
	if f2Count != 0 {
		t.Fatalf("expected f2 deleted, got count=%d", f2Count)
	}
	fMap, err := env.svc.GetBookmarkFolderMap(env.ctx, alice, []int64{p1, p2})
	if err != nil {
		t.Fatalf("GetBookmarkFolderMap after f2 delete: %v", err)
	}
	if v, ok := fMap[p1]; !ok || v != nil {
		t.Fatalf("expected p1 preserved with nil folder_id, got ok=%v val=%v", ok, v)
	}
	if v, ok := fMap[p2]; !ok || v != nil {
		t.Fatalf("expected p2 preserved with nil folder_id, got ok=%v val=%v", ok, v)
	}

	// 3. Deterministic SAVEPOINT retry proof: while DeleteBookmarkFolder is blocked at Tier 1 on p1,
	//    a concurrent AssignBookmarkFolder moves p3 into f3 and commits. DeleteBookmarkFolder must
	//    detect p3 under its Tier 6 lock, roll back to SAVEPOINT, re-lock [p1, p3] in Tier 1->2->6
	//    order, detach both, and delete f3 cleanly.
	f3, err := env.svc.CreateBookmarkFolder(env.ctx, alice, "Race Savepoint Retry")
	if err != nil {
		t.Fatalf("CreateBookmarkFolder f3: %v", err)
	}
	env.addBookmark(t, alice, p3)
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p1, &f3.ID); err != nil {
		t.Fatalf("AssignBookmarkFolder p1->f3: %v", err)
	}

	txC, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatalf("begin txC: %v", err)
	}
	defer func() { _ = txC.Rollback(env.ctx) }()

	if err := txC.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, p1).Scan(&lockedID); err != nil {
		t.Fatalf("txC lock p1: %v", err)
	}

	delCh3 := make(chan error, 1)
	go func() {
		delCh3 <- env.svc.DeleteBookmarkFolder(env.ctx, alice, f3.ID)
	}()

	time.Sleep(60 * time.Millisecond)

	// Sneak p3 into f3 while DeleteBookmarkFolder is paused at Tier 1 on p1.
	if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p3, &f3.ID); err != nil {
		t.Fatalf("AssignBookmarkFolder p3->f3 mid-delete: %v", err)
	}
	if err := txC.Commit(env.ctx); err != nil {
		t.Fatalf("commit txC: %v", err)
	}

	if err := <-delCh3; err != nil {
		t.Fatalf("DeleteBookmarkFolder savepoint retry failed: %v", err)
	}
	fMap3, err := env.svc.GetBookmarkFolderMap(env.ctx, alice, []int64{p1, p3})
	if err != nil {
		t.Fatalf("GetBookmarkFolderMap after f3 delete: %v", err)
	}
	if v, ok := fMap3[p1]; !ok || v != nil {
		t.Fatalf("expected p1 preserved with nil folder_id, got ok=%v val=%v", ok, v)
	}
	if v, ok := fMap3[p3]; !ok || v != nil {
		t.Fatalf("expected snuck-in p3 preserved with nil folder_id, got ok=%v val=%v", ok, v)
	}

	// 4. Deterministic AssignBookmarkFolder Tier 1 -> Tier 2 -> Tier 6 lock-order proof:
	//    txD locks Tier 1 posts(p1) FOR UPDATE, lets AssignBookmarkFolder(alice, p1, f4) block
	//    at Tier 1 posts(p1) FOR KEY SHARE, then locks Tier 2 bookmarks(alice, p1) and deletes
	//    Tier 6 bookmark_folders(f4) before committing. AssignBookmarkFolder must neither deadlock
	//    nor return 500; it must cleanly return 404 NotFound.
	f4, err := env.svc.CreateBookmarkFolder(env.ctx, alice, "Race Assign Folder")
	if err != nil {
		t.Fatalf("CreateBookmarkFolder f4: %v", err)
	}

	txD, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatalf("begin txD: %v", err)
	}
	defer func() { _ = txD.Rollback(env.ctx) }()

	if err := txD.QueryRow(env.ctx, `SELECT id FROM posts WHERE id = $1 FOR UPDATE`, p1).Scan(&lockedID); err != nil {
		t.Fatalf("txD lock p1: %v", err)
	}

	assignCh := make(chan error, 1)
	go func() {
		assignCh <- env.svc.AssignBookmarkFolder(env.ctx, alice, p1, &f4.ID)
	}()

	time.Sleep(60 * time.Millisecond)

	if err := txD.QueryRow(env.ctx, `
		SELECT post_id FROM bookmarks WHERE user_id = $1 AND post_id = $2 FOR UPDATE
	`, alice, p1).Scan(&lockedID); err != nil {
		t.Fatalf("txD lock bookmark (40P01 indicates AssignBookmarkFolder skipped Tier 1 posts lock!): %v", err)
	}
	if _, err := txD.Exec(env.ctx, `DELETE FROM bookmark_folders WHERE id = $1`, f4.ID); err != nil {
		t.Fatalf("txD delete f4: %v", err)
	}
	if err := txD.Commit(env.ctx); err != nil {
		t.Fatalf("commit txD: %v", err)
	}

	if err := <-assignCh; !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
		if isDeadlockErr(err) {
			t.Fatalf("AssignBookmarkFolder hit SQLSTATE 40P01 deadlock: %v", err)
		}
		t.Fatalf("expected 404 NotFound when folder deleted concurrently during AssignBookmarkFolder, got %v", err)
	}

	// 5. High-concurrency stress race: DeleteBookmarkFolder vs AssignBookmarkFolder vs
	//    DeleteUserAccount-order locker (Tier 1 posts -> Tier 2 bookmarks -> Tier 6 bookmark_folders).
	//    Must produce ZERO SQLSTATE 40P01 deadlocks across all iterations.
	var deadlocks atomic.Int64
	for iter := 0; iter < 15; iter++ {
		fIter, err := env.svc.CreateBookmarkFolder(env.ctx, alice, fmt.Sprintf("Stress_%d", iter))
		if err != nil {
			t.Fatalf("CreateBookmarkFolder stress %d: %v", iter, err)
		}
		if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p1, &fIter.ID); err != nil {
			t.Fatalf("seed stress %d p1: %v", iter, err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(4)

		go func() {
			defer wg.Done()
			<-start
			if err := env.svc.DeleteBookmarkFolder(env.ctx, alice, fIter.ID); err != nil {
				if isDeadlockErr(err) {
					deadlocks.Add(1)
				} else if !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
					t.Errorf("iter %d DeleteBookmarkFolder unexpected err: %v", iter, err)
				}
			}
		}()

		go func() {
			defer wg.Done()
			<-start
			if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p2, &fIter.ID); err != nil {
				if isDeadlockErr(err) {
					deadlocks.Add(1)
				} else if !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
					t.Errorf("iter %d AssignBookmarkFolder p2 unexpected err: %v", iter, err)
				}
			}
		}()

		go func() {
			defer wg.Done()
			<-start
			if err := env.svc.AssignBookmarkFolder(env.ctx, alice, p3, &fIter.ID); err != nil {
				if isDeadlockErr(err) {
					deadlocks.Add(1)
				} else if !isAppErr(err, http.StatusNotFound, model.ErrCodeNotFound) {
					t.Errorf("iter %d AssignBookmarkFolder p3 unexpected err: %v", iter, err)
				}
			}
		}()

		go func() {
			defer wg.Done()
			<-start
			tx, txErr := env.pool.Begin(env.ctx)
			if txErr != nil {
				t.Errorf("iter %d begin locker tx: %v", iter, txErr)
				return
			}
			defer func() { _ = tx.Rollback(env.ctx) }()

			if _, txErr = tx.Exec(env.ctx, `
				SELECT id FROM posts WHERE id = ANY($1::bigint[]) ORDER BY id ASC FOR UPDATE
			`, []int64{p1, p2, p3}); txErr != nil {
				if isDeadlockErr(txErr) {
					deadlocks.Add(1)
				} else {
					t.Errorf("iter %d locker posts err: %v", iter, txErr)
				}
				return
			}
			if _, txErr = tx.Exec(env.ctx, `
				SELECT post_id FROM bookmarks
				WHERE user_id = $1 AND post_id = ANY($2::bigint[])
				ORDER BY post_id ASC
				FOR NO KEY UPDATE
			`, alice, []int64{p1, p2, p3}); txErr != nil {
				if isDeadlockErr(txErr) {
					deadlocks.Add(1)
				} else {
					t.Errorf("iter %d locker bookmarks err: %v", iter, txErr)
				}
				return
			}
			if _, txErr = tx.Exec(env.ctx, `
				SELECT id FROM bookmark_folders WHERE id = $1 FOR UPDATE
			`, fIter.ID); txErr != nil {
				if isDeadlockErr(txErr) {
					deadlocks.Add(1)
				} else {
					t.Errorf("iter %d locker bookmark_folders err: %v", iter, txErr)
				}
				return
			}
			_ = tx.Commit(env.ctx)
		}()

		close(start)
		wg.Wait()
	}

	if deadlocks.Load() != 0 {
		t.Fatalf("observed %d SQLSTATE 40P01 deadlocks in bookmark folder stress race", deadlocks.Load())
	}
}
