package earlybird

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
)

type mockGraphStore struct {
	mu       sync.RWMutex
	excluded map[int64]map[int64]struct{}
}

func newMockGraphStore() *mockGraphStore {
	return &mockGraphStore{
		excluded: make(map[int64]map[int64]struct{}),
	}
}

func (m *mockGraphStore) addExcluded(viewerID, authorID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.excluded[viewerID] == nil {
		m.excluded[viewerID] = make(map[int64]struct{})
	}
	m.excluded[viewerID][authorID] = struct{}{}
}

func (m *mockGraphStore) GetExcludedAuthorIDs(_ context.Context, viewerID int64) (map[int64]struct{}, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[int64]struct{}, len(m.excluded[viewerID]))
	for id := range m.excluded[viewerID] {
		out[id] = struct{}{}
	}
	return out, nil
}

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
		SELECT id, author_id, body, conversation_id, created_at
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
		if err := rows.Scan(&p.ID, &p.AuthorID, &p.Body, &p.ConversationID, &p.CreatedAt); err != nil {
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

	// Dedicated datacenter/worker pair (4, 17) so IDs never collide with sibling tests.
	sf, err := snowflake.New(4, 17)
	if err != nil {
		t.Fatalf("snowflake.New: %v", err)
	}

	env := &testEnv{pool: pool, rdb: rdb, sf: sf}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_ = rdb.Del(cleanCtx, activeTagsCacheKey).Err()
		if len(env.userIDs) > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1::bigint[])`, env.userIDs)
		}
		_ = rdb.Close()
		pool.Close()
	})
	return env
}

func (e *testEnv) createUser(t *testing.T, handle, displayName string) int64 {
	t.Helper()
	id := e.sf.MustNextID()
	lower := handle
	_, err := e.pool.Exec(context.Background(), `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name)
		VALUES ($1, $2, LOWER($3), $4, 'test-hash', $5)
	`, id, handle, lower, fmt.Sprintf("%s_%d@tersewire.local", handle, id), displayName)
	if err != nil {
		t.Fatalf("createUser %s: %v", handle, err)
	}
	e.userIDs = append(e.userIDs, id)
	return id
}

func (e *testEnv) createPost(t *testing.T, authorID int64, body string, tags []string, mentionedIDs []int64, deleted bool, tagCreatedAt *time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	id := e.sf.MustNextID()
	var deletedAt *time.Time
	if deleted {
		now := time.Now().UTC()
		deletedAt = &now
	}
	_, err := e.pool.Exec(ctx, `
		INSERT INTO posts (id, author_id, body, conversation_id, deleted_at)
		VALUES ($1, $2, $3, $1, $4)
	`, id, authorID, body, deletedAt)
	if err != nil {
		t.Fatalf("createPost: %v", err)
	}
	for _, tag := range tags {
		ts := time.Now().UTC()
		if tagCreatedAt != nil {
			ts = *tagCreatedAt
		}
		_, err := e.pool.Exec(ctx, `
			INSERT INTO post_hashtags (tag, post_id, created_at) VALUES ($1, $2, $3)
		`, tag, id, ts)
		if err != nil {
			t.Fatalf("insert post_hashtag %s: %v", tag, err)
		}
	}
	for _, mid := range mentionedIDs {
		_, err := e.pool.Exec(ctx, `
			INSERT INTO post_mentions (mentioned_user_id, post_id) VALUES ($1, $2)
		`, mid, id)
		if err != nil {
			t.Fatalf("insert post_mention %d: %v", mid, err)
		}
	}
	return id
}

func TestParseQuery(t *testing.T) {
	tests := []struct {
		name         string
		raw          string
		wantFrom     []string
		wantHashtags []string
		wantMentions []string
		wantPhrases  []string
		wantTerms    []string
		wantEmpty    bool
	}{
		{
			name:      "empty and whitespace",
			raw:       "   \t\n  ",
			wantEmpty: true,
		},
		{
			name:         "combined operators and phrase",
			raw:          `FROM:@Ada_01 #Tersewire, @Babbage. "strictly chronological" redis pipeline`,
			wantFrom:     []string{"ada_01"},
			wantHashtags: []string{"tersewire"},
			wantMentions: []string{"babbage"},
			wantPhrases:  []string{"strictly chronological"},
			wantTerms:    []string{"redis", "pipeline"},
		},
		{
			name:         "deduplicates operators and handles unclosed quote",
			raw:          `from:ada from:ADA #go #GO @bob @BOB "unclosed phrase`,
			wantFrom:     []string{"ada"},
			wantHashtags: []string{"go"},
			wantMentions: []string{"bob"},
			wantPhrases:  []string{"unclosed phrase"},
		},
		{
			name:      "ignores empty operators and empty quotes",
			raw:       `from: # @ ""`,
			wantEmpty: true,
		},
		{
			name:        "sql injection stays safely tokenized",
			raw:         `from:ada';DROP TABLE posts;-- "100%_test\slash"`,
			wantFrom:    []string{"ada"},
			wantPhrases: []string{`100%_test\slash`},
			wantTerms:   []string{"TABLE", "posts;--"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseQuery(tc.raw)
			if got.IsEmpty() != tc.wantEmpty {
				t.Fatalf("IsEmpty()=%v, want %v (parsed=%+v)", got.IsEmpty(), tc.wantEmpty, got)
			}
			if !reflect.DeepEqual(got.From, tc.wantFrom) {
				t.Errorf("From=%v, want %v", got.From, tc.wantFrom)
			}
			if !reflect.DeepEqual(got.Hashtags, tc.wantHashtags) {
				t.Errorf("Hashtags=%v, want %v", got.Hashtags, tc.wantHashtags)
			}
			if !reflect.DeepEqual(got.Mentions, tc.wantMentions) {
				t.Errorf("Mentions=%v, want %v", got.Mentions, tc.wantMentions)
			}
			if !reflect.DeepEqual(got.Phrases, tc.wantPhrases) {
				t.Errorf("Phrases=%v, want %v", got.Phrases, tc.wantPhrases)
			}
			if !reflect.DeepEqual(got.Terms, tc.wantTerms) {
				t.Errorf("Terms=%v, want %v", got.Terms, tc.wantTerms)
			}
		})
	}
}

func TestSearchPostsOperatorsAndStrictChronologicalOrder(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	token := fmt.Sprintf("ebtok%d", time.Now().UnixNano()%1_000_000)
	adaHandle := "eb_ada_" + token
	babHandle := "eb_bab_" + token
	mutedHandle := "eb_mut_" + token
	tagUnique := "tag_" + token

	viewer := env.createUser(t, "eb_view_"+token, "Viewer")
	ada := env.createUser(t, adaHandle, "Ada Lovelace")
	babbage := env.createUser(t, babHandle, "Charles Babbage")
	muted := env.createUser(t, mutedHandle, "Muted Account")

	// Older post repeats the search keyword 4 times; newer post mentions it once.
	// Strict chronological order MUST put newer post FIRST (zero relevance ranking!).
	p1 := env.createPost(t, ada, fmt.Sprintf("%s %s %s %s strictly chronological engine #%s @%s", token, token, token, token, tagUnique, babHandle), []string{tagUnique}, []int64{babbage}, false, nil)
	time.Sleep(2 * time.Millisecond)
	p2 := env.createPost(t, babbage, fmt.Sprintf("%s analytical engine notes #%s", token, tagUnique), []string{tagUnique}, nil, false, nil)
	time.Sleep(2 * time.Millisecond)
	p3 := env.createPost(t, ada, fmt.Sprintf("%s strictly chronological update", token), nil, nil, false, nil)
	time.Sleep(2 * time.Millisecond)
	// Soft-deleted post must NEVER appear.
	_ = env.createPost(t, ada, fmt.Sprintf("%s strictly chronological deleted #%s", token, tagUnique), []string{tagUnique}, []int64{babbage}, true, nil)
	time.Sleep(2 * time.Millisecond)
	// Muted author post must be excluded for viewer.
	pMuted := env.createPost(t, muted, fmt.Sprintf("%s muted post", token), nil, nil, false, nil)

	graph := newMockGraphStore()
	graph.addExcluded(viewer, muted)
	hydrator := &pgTestHydrator{db: env.pool, graph: graph}
	svc := New(env.pool, env.rdb, graph, hydrator)

	// 1. Free-text search as viewer: strictly p3, p2, p1 (newest first, muted & deleted excluded).
	res, err := svc.SearchPosts(ctx, token, &viewer, 0, 20)
	if err != nil {
		t.Fatalf("SearchPosts free-text: %v", err)
	}
	if got := postIDs(res.Items); !reflect.DeepEqual(got, []int64{p3, p2, p1}) {
		t.Fatalf("free-text got=%v, want [%d, %d, %d]", got, p3, p2, p1)
	}

	// Unauthenticated search sees muted author too (pMuted > p3 > p2 > p1).
	anonRes, err := svc.SearchPosts(ctx, token, nil, 0, 20)
	if err != nil {
		t.Fatalf("SearchPosts anon: %v", err)
	}
	if got := postIDs(anonRes.Items); !reflect.DeepEqual(got, []int64{pMuted, p3, p2, p1}) {
		t.Fatalf("anon free-text got=%v, want [%d, %d, %d, %d]", got, pMuted, p3, p2, p1)
	}

	// 2. from:handle (case-insensitive)
	fromRes, err := svc.SearchPosts(ctx, "FROM:"+adaHandle, &viewer, 0, 20)
	if err != nil {
		t.Fatalf("SearchPosts from:: %v", err)
	}
	if got := postIDs(fromRes.Items); !reflect.DeepEqual(got, []int64{p3, p1}) {
		t.Fatalf("from:ada got=%v, want [%d, %d]", got, p3, p1)
	}

	// 3. #hashtag
	tagRes, err := svc.SearchPosts(ctx, "#"+tagUnique, &viewer, 0, 20)
	if err != nil {
		t.Fatalf("SearchPosts #hashtag: %v", err)
	}
	if got := postIDs(tagRes.Items); !reflect.DeepEqual(got, []int64{p2, p1}) {
		t.Fatalf("#hashtag got=%v, want [%d, %d]", got, p2, p1)
	}

	// 4. @mention
	mentionRes, err := svc.SearchPosts(ctx, "@"+babHandle, &viewer, 0, 20)
	if err != nil {
		t.Fatalf("SearchPosts @mention: %v", err)
	}
	if got := postIDs(mentionRes.Items); !reflect.DeepEqual(got, []int64{p1}) {
		t.Fatalf("@mention got=%v, want [%d]", got, p1)
	}

	// 5. "quoted exact phrase" + combined operators
	phraseRes, err := svc.SearchPosts(ctx, fmt.Sprintf(`"%s" "strictly chronological"`, token), &viewer, 0, 20)
	if err != nil {
		t.Fatalf("SearchPosts phrase: %v", err)
	}
	if got := postIDs(phraseRes.Items); !reflect.DeepEqual(got, []int64{p3, p1}) {
		t.Fatalf("exact phrase got=%v, want [%d, %d]", got, p3, p1)
	}

	// Reversed phrase must NOT match.
	noPhrase, err := svc.SearchPosts(ctx, fmt.Sprintf(`%s "chronological strictly"`, token), &viewer, 0, 20)
	if err != nil {
		t.Fatalf("SearchPosts non-matching phrase: %v", err)
	}
	if len(noPhrase.Items) != 0 {
		t.Fatalf("expected 0 items for reversed exact phrase, got %v", postIDs(noPhrase.Items))
	}

	// Combined: from: + #tag + @mention + phrase + term
	combo := fmt.Sprintf(`from:%s #%s @%s "strictly chronological" %s`, adaHandle, tagUnique, babHandle, token)
	comboRes, err := svc.SearchPosts(ctx, combo, &viewer, 0, 20)
	if err != nil {
		t.Fatalf("SearchPosts combo: %v", err)
	}
	if got := postIDs(comboRes.Items); !reflect.DeepEqual(got, []int64{p1}) {
		t.Fatalf("combo got=%v, want [%d]", got, p1)
	}

	// 6. Cursor pagination (limit = 2) across [p3, p2, p1]
	page1, err := svc.SearchPosts(ctx, token, &viewer, 0, 2)
	if err != nil {
		t.Fatalf("SearchPosts page1: %v", err)
	}
	if got := postIDs(page1.Items); !reflect.DeepEqual(got, []int64{p3, p2}) || !page1.HasMore {
		t.Fatalf("page1 got=%v hasMore=%v, want [%d, %d] true", got, page1.HasMore, p3, p2)
	}
	cur, _ := strconv.ParseInt(page1.NextCursor, 10, 64)
	page2, err := svc.SearchPosts(ctx, token, &viewer, cur, 2)
	if err != nil {
		t.Fatalf("SearchPosts page2: %v", err)
	}
	if got := postIDs(page2.Items); !reflect.DeepEqual(got, []int64{p1}) || page2.HasMore {
		t.Fatalf("page2 got=%v hasMore=%v, want [%d] false", got, page2.HasMore, p1)
	}

	// 7. SQL injection payload executes cleanly without error.
	if _, err := svc.SearchPosts(ctx, `'; DROP TABLE posts; -- "%_\"`, &viewer, 0, 10); err != nil {
		t.Fatalf("SQL injection payload caused error: %v", err)
	}
}

func TestSearchPeoplePrefixSubstringAndBlockExclusion(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	tok := fmt.Sprintf("zp%d", time.Now().UnixNano()%1_000_000)
	viewer := env.createUser(t, "view_"+tok, "Viewer Person")
	exact := env.createUser(t, tok, "Exact Match")
	prefix := env.createUser(t, tok+"_dev", "Prefix Dev")
	substr := env.createUser(t, "mid_"+tok+"_end", "Substr User")
	byName := env.createUser(t, "unrelated_"+tok[:4], "Dr. "+tok+" Lovelace")
	blockedByViewer := env.createUser(t, tok+"_blk1", "Blocked By Viewer")
	blockedViewer := env.createUser(t, tok+"_blk2", "Blocked Viewer")

	// Insert bidirectional BLOCK edges in flock_edges.
	_, err := env.pool.Exec(ctx, `
		INSERT INTO flock_edges (source_id, destination_id, edge_type, state, position) VALUES
			($1, $2, 'BLOCK', 1, 100),
			($3, $1, 'BLOCK', 1, 101)
	`, viewer, blockedByViewer, blockedViewer)
	if err != nil {
		t.Fatalf("insert block edges: %v", err)
	}

	svc := New(env.pool, env.rdb, newMockGraphStore(), &pgTestHydrator{db: env.pool})

	// Paginate with limit=2 across all matching accounts for viewer.
	var gotIDs []int64
	var cursor int64
	for {
		page, err := svc.SearchPeople(ctx, "@"+tok, &viewer, cursor, 2)
		if err != nil {
			t.Fatalf("SearchPeople: %v", err)
		}
		for _, u := range page.Items {
			gotIDs = append(gotIDs, u.ID)
		}
		if !page.HasMore {
			break
		}
		cursor, err = strconv.ParseInt(page.NextCursor, 10, 64)
		if err != nil {
			t.Fatalf("parse next_cursor: %v", err)
		}
	}

	// Exact handle match must come first; prefix before substring; blocked accounts absent.
	if len(gotIDs) == 0 || gotIDs[0] != exact {
		t.Fatalf("expected exact handle %d first, got %v", exact, gotIDs)
	}
	seen := make(map[int64]bool, len(gotIDs))
	for _, id := range gotIDs {
		if seen[id] {
			t.Fatalf("duplicate user ID %d in paginated SearchPeople: %v", id, gotIDs)
		}
		seen[id] = true
		if id == blockedByViewer || id == blockedViewer {
			t.Fatalf("blocked user %d must be excluded from SearchPeople", id)
		}
	}
	for _, want := range []int64{exact, prefix, substr, byName} {
		if !seen[want] {
			t.Fatalf("expected user %d in SearchPeople results, got %v", want, gotIDs)
		}
	}
}

func TestGetActiveTagsAndRedisCache(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	// Clear cache before testing.
	_ = env.rdb.Del(ctx, activeTagsCacheKey).Err()

	tok := fmt.Sprintf("at%d", time.Now().UnixNano()%1_000_000)
	author := env.createUser(t, "eb_tags_"+tok, "Tag Author")
	tagHot := "hot_" + tok
	tagWarm := "warm_" + tok
	tagOld := "old_" + tok

	// 3 live posts + 1 deleted post for tagHot; 2 live posts for tagWarm; 1 post 3 days ago for tagOld.
	for i := 0; i < 3; i++ {
		env.createPost(t, author, "post #"+tagHot, []string{tagHot}, nil, false, nil)
	}
	env.createPost(t, author, "deleted #"+tagHot, []string{tagHot}, nil, true, nil)
	for i := 0; i < 2; i++ {
		env.createPost(t, author, "post #"+tagWarm, []string{tagWarm}, nil, false, nil)
	}
	threeDaysAgo := time.Now().UTC().Add(-72 * time.Hour)
	env.createPost(t, author, "old #"+tagOld, []string{tagOld}, nil, false, &threeDaysAgo)

	svc := New(env.pool, env.rdb, newMockGraphStore(), &pgTestHydrator{db: env.pool})

	tags, err := svc.GetActiveTags(ctx, 50)
	if err != nil {
		t.Fatalf("GetActiveTags: %v", err)
	}

	counts := make(map[string]int, len(tags))
	for _, tg := range tags {
		counts[tg.Tag] = tg.PostCount
	}
	if counts[tagHot] != 3 {
		t.Fatalf("expected %s count=3 (excluding soft-deleted), got %d (tags=%v)", tagHot, counts[tagHot], tags)
	}
	if counts[tagWarm] != 2 {
		t.Fatalf("expected %s count=2, got %d", tagWarm, counts[tagWarm])
	}
	// Verify tags are sorted descending by raw post_count.
	for i := 1; i < len(tags); i++ {
		if tags[i-1].PostCount < tags[i].PostCount {
			t.Fatalf("active tags not sorted by post_count DESC: %v", tags)
		}
	}

	// Verify 30s Redis cache key was written.
	ttl, err := env.rdb.TTL(ctx, activeTagsCacheKey).Result()
	if err != nil {
		t.Fatalf("redis TTL %s: %v", activeTagsCacheKey, err)
	}
	if ttl <= 0 || ttl > activeTagsCacheTTL {
		t.Fatalf("expected %s TTL in (0, %v], got %v", activeTagsCacheKey, activeTagsCacheTTL, ttl)
	}

	// Second call hits Redis cache and respects smaller limit.
	cached, err := svc.GetActiveTags(ctx, 2)
	if err != nil {
		t.Fatalf("GetActiveTags cached: %v", err)
	}
	if len(cached) > 2 {
		t.Fatalf("expected <= 2 tags when limit=2, got %d", len(cached))
	}
}

func postIDs(posts []model.Post) []int64 {
	out := make([]int64, len(posts))
	for i, p := range posts {
		out[i] = p.ID
	}
	return out
}

func TestEarlybirdProtectedHashtagsSearchPeopleIsProtectedAndPlannerHint(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	// 1. Verify buildSearchPostsSQL uses ORDER BY (p.id + 0) DESC for text/phrase searches
	//    and ORDER BY p.id DESC for operator-only searches.
	sqlTerms, _ := buildSearchPostsSQL(ParseQuery("chronological"), nil, 0, 20)
	if !strings.Contains(sqlTerms, "ORDER BY (p.id + 0) DESC") {
		t.Fatalf("expected ORDER BY (p.id + 0) DESC for term search, got: %s", sqlTerms)
	}
	sqlPhrase, _ := buildSearchPostsSQL(ParseQuery(`"exact phrase"`), nil, 0, 20)
	if !strings.Contains(sqlPhrase, "ORDER BY (p.id + 0) DESC") {
		t.Fatalf("expected ORDER BY (p.id + 0) DESC for phrase search, got: %s", sqlPhrase)
	}
	sqlOpOnly, _ := buildSearchPostsSQL(ParseQuery("#golang"), nil, 0, 20)
	if !strings.Contains(sqlOpOnly, "ORDER BY p.id DESC") {
		t.Fatalf("expected ORDER BY p.id DESC for operator-only search, got: %s", sqlOpOnly)
	}

	// 2. Active tags MUST exclude hashtags from protected and suspended authors.
	_ = env.rdb.Del(ctx, activeTagsCacheKey).Err()
	tok := fmt.Sprintf("aud%d", time.Now().UnixNano()%1_000_000)

	pubUser := env.createUser(t, "pub_"+tok, "Public "+tok)
	protUser := env.createUser(t, "prot_"+tok, "Protected "+tok)
	suspUser := env.createUser(t, "susp_"+tok, "Suspended "+tok)

	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_protected = TRUE WHERE id = $1`, protUser); err != nil {
		t.Fatalf("set protected: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE users SET suspended_at = NOW() WHERE id = $1`, suspUser); err != nil {
		t.Fatalf("set suspended: %v", err)
	}

	tagPub := "pubtag_" + tok
	tagProt := "prottag_" + tok
	tagSusp := "susptag_" + tok
	env.createPost(t, pubUser, "public #"+tagPub, []string{tagPub}, nil, false, nil)
	env.createPost(t, protUser, "secret #"+tagProt, []string{tagProt}, nil, false, nil)
	env.createPost(t, suspUser, "banned #"+tagSusp, []string{tagSusp}, nil, false, nil)

	svc := New(env.pool, env.rdb, newMockGraphStore(), &pgTestHydrator{db: env.pool})
	tags, err := svc.GetActiveTags(ctx, 50)
	if err != nil {
		t.Fatalf("GetActiveTags: %v", err)
	}
	tagCounts := make(map[string]int, len(tags))
	for _, tg := range tags {
		tagCounts[tg.Tag] = tg.PostCount
	}
	if tagCounts[tagPub] != 1 {
		t.Fatalf("expected public tag %s count=1, got %d", tagPub, tagCounts[tagPub])
	}
	if tagCounts[tagProt] != 0 {
		t.Fatalf("protected author's hashtag %s leaked into active tags (count=%d)", tagProt, tagCounts[tagProt])
	}
	if tagCounts[tagSusp] != 0 {
		t.Fatalf("suspended author's hashtag %s leaked into active tags (count=%d)", tagSusp, tagCounts[tagSusp])
	}

	// 3. SearchPeople MUST populate IsProtected in both cursor == 0 and cursor > 0 branches.
	foundProtected := map[int64]bool{}
	var cursor int64
	for guard := 0; guard < 10; guard++ {
		page, err := svc.SearchPeople(ctx, tok, nil, cursor, 1)
		if err != nil {
			t.Fatalf("SearchPeople(cursor=%d): %v", cursor, err)
		}
		for _, u := range page.Items {
			foundProtected[u.ID] = u.IsProtected
		}
		if !page.HasMore {
			break
		}
		cursor, err = strconv.ParseInt(page.NextCursor, 10, 64)
		if err != nil {
			t.Fatalf("parse NextCursor: %v", err)
		}
	}
	if protFlag, ok := foundProtected[protUser]; !ok || !protFlag {
		t.Fatalf("expected SearchPeople to return IsProtected=true for protUser (%d), got ok=%v isProtected=%v", protUser, ok, protFlag)
	}
	if protFlag, ok := foundProtected[pubUser]; !ok || protFlag {
		t.Fatalf("expected SearchPeople to return IsProtected=false for pubUser (%d), got ok=%v isProtected=%v", pubUser, ok, protFlag)
	}
	if _, leaked := foundProtected[suspUser]; leaked {
		t.Fatalf("suspended user %d leaked into SearchPeople results", suspUser)
	}
}

func TestSearchPeopleExcludesSuspendedUsersAcrossCursorPagination(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	tok := fmt.Sprintf("sp%d", time.Now().UnixNano()%1_000_000)
	suspExact := env.createUser(t, tok, "Suspended Exact")
	active1 := env.createUser(t, tok+"_a1", "Active One")
	suspPrefix := env.createUser(t, tok+"_s2", "Suspended Prefix")
	active2 := env.createUser(t, tok+"_a2", "Active Two")
	suspSubstr := env.createUser(t, "mid_"+tok+"_s3", "Suspended Substr")
	active3 := env.createUser(t, "mid_"+tok+"_a3", "Active Three")

	if _, err := env.pool.Exec(ctx, `
		UPDATE users SET suspended_at = NOW() WHERE id = ANY($1::bigint[])
	`, []int64{suspExact, suspPrefix, suspSubstr}); err != nil {
		t.Fatalf("suspend users: %v", err)
	}

	svc := New(env.pool, env.rdb, newMockGraphStore(), &pgTestHydrator{db: env.pool})

	// Paginate with limit=1 so both cursor == 0 and multiple cursor > 0 queries run.
	var gotIDs []int64
	var cursor int64
	pages := 0
	for {
		page, err := svc.SearchPeople(ctx, tok, nil, cursor, 1)
		if err != nil {
			t.Fatalf("SearchPeople(cursor=%d): %v", cursor, err)
		}
		pages++
		for _, u := range page.Items {
			gotIDs = append(gotIDs, u.ID)
		}
		if !page.HasMore {
			break
		}
		cursor, err = strconv.ParseInt(page.NextCursor, 10, 64)
		if err != nil {
			t.Fatalf("parse NextCursor: %v", err)
		}
		if pages > 10 {
			t.Fatalf("pagination loop exceeded expected bound: got=%v", gotIDs)
		}
	}

	if pages < 3 {
		t.Fatalf("expected at least 3 pages (exercising cursor == 0 and cursor > 0), got %d", pages)
	}
	seen := make(map[int64]bool, len(gotIDs))
	for _, id := range gotIDs {
		seen[id] = true
		if id == suspExact || id == suspPrefix || id == suspSubstr {
			t.Fatalf("suspended user %d leaked into SearchPeople results: %v", id, gotIDs)
		}
	}
	for _, want := range []int64{active1, active2, active3} {
		if !seen[want] {
			t.Fatalf("expected active user %d in SearchPeople results, got %v", want, gotIDs)
		}
	}
}

