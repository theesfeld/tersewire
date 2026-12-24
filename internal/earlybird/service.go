package earlybird

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	defaultSearchLimit    = 20
	maxSearchLimit        = 50
	defaultActiveTagLimit = 10
	maxActiveTagLimit     = 50
	activeTagsCacheKey    = "explore:active_tags"
	activeTagsCacheTTL    = 30 * time.Second
	min24hActiveTags      = 5
)

// GraphStore is the minimal social-graph consumer interface required by Earlybird.
type GraphStore interface {
	GetExcludedAuthorIDs(ctx context.Context, viewerID int64) (map[int64]struct{}, error)
}

// PostHydrator is the minimal post-hydration consumer interface required by Earlybird.
type PostHydrator interface {
	HydrateOrdered(ctx context.Context, postIDs []int64, viewerID *int64) ([]model.Post, error)
}

type userAnnotator interface {
	AnnotateUsers(ctx context.Context, viewerID *int64, users []*model.User) error
}

// Service implements Tersewire's Earlybird full-text search, people search, and
// raw chronological active-tag discovery. All post search results are strictly
// ordered by Snowflake ID DESC with zero algorithmic relevance ranking or boosting.
type Service struct {
	db       *pgxpool.Pool
	rdb      *redis.Client
	graph    GraphStore
	hydrator PostHydrator
}

// New creates an Earlybird search service backed by PostgreSQL, Redis, GraphStore, and PostHydrator.
func New(db *pgxpool.Pool, rdb *redis.Client, graph GraphStore, hydrator PostHydrator) *Service {
	return &Service{
		db:       db,
		rdb:      rdb,
		graph:    graph,
		hydrator: hydrator,
	}
}

// SearchPosts executes a safe, parameterized full-text and operator search across posts,
// ordered STRICTLY reverse-chronologically (p.id DESC) with zero algorithmic ranking.
func (s *Service) SearchPosts(ctx context.Context, rawQuery string, viewerID *int64, cursor int64, limit int) (*model.CursorPage[model.Post], error) {
	limit = clampSearchLimit(limit)
	pq := ParseQuery(rawQuery)
	if pq.IsEmpty() || s.db == nil {
		return emptyPostPage(), nil
	}

	var excluded []int64
	if viewerID != nil && s.graph != nil {
		exclMap, err := s.graph.GetExcludedAuthorIDs(ctx, *viewerID)
		if err != nil {
			return nil, fmt.Errorf("earlybird search excluded authors: %w", err)
		}
		if len(exclMap) > 0 {
			excluded = make([]int64, 0, len(exclMap))
			for id := range exclMap {
				excluded = append(excluded, id)
			}
		}
	}

	collected := make([]model.Post, 0, limit+1)
	scanCursor := cursor
	fetchBatch := max((limit+1)*2, 40)

	for pass := 0; pass < 4 && len(collected) < limit+1; pass++ {
		sqlStr, args := buildSearchPostsSQL(pq, excluded, scanCursor, fetchBatch)
		rows, err := s.db.Query(ctx, sqlStr, args...)
		if err != nil {
			return nil, fmt.Errorf("earlybird search posts query: %w", err)
		}

		ids := make([]int64, 0, fetchBatch)
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("earlybird search posts scan: %w", err)
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("earlybird search posts rows: %w", err)
		}
		if len(ids) == 0 {
			break
		}

		hydrated, err := s.hydrator.HydrateOrdered(ctx, ids, viewerID)
		if err != nil {
			return nil, fmt.Errorf("earlybird search posts hydrate: %w", err)
		}
		for _, p := range hydrated {
			collected = append(collected, p)
			if len(collected) >= limit+1 {
				break
			}
		}

		scanCursor = ids[len(ids)-1]
		if len(ids) < fetchBatch {
			break
		}
	}

	return buildPostCursorPage(collected, limit), nil
}

func buildSearchPostsSQL(pq ParsedQuery, excluded []int64, cursor int64, limit int) (string, []any) {
	var b strings.Builder
	args := make([]any, 0, 8)
	addArg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}

	b.WriteString("SELECT p.id FROM posts p WHERE p.deleted_at IS NULL")

	if cursor > 0 {
		pCur := addArg(cursor)
		b.WriteString(" AND p.id < ")
		b.WriteString(pCur)
	}

	if len(excluded) > 0 {
		pExcl := addArg(excluded)
		b.WriteString(" AND NOT (p.author_id = ANY(")
		b.WriteString(pExcl)
		b.WriteString("::bigint[]))")
	}

	if len(pq.From) > 0 {
		pFrom := addArg(pq.From)
		b.WriteString(" AND EXISTS (SELECT 1 FROM users u WHERE u.id = p.author_id AND u.handle_lower = ANY(")
		b.WriteString(pFrom)
		b.WriteString("::text[]))")
	}

	for _, tag := range pq.Hashtags {
		pTag := addArg(tag)
		b.WriteString(" AND EXISTS (SELECT 1 FROM post_hashtags ph WHERE ph.post_id = p.id AND ph.tag = ")
		b.WriteString(pTag)
		b.WriteString(")")
	}

	for _, mention := range pq.Mentions {
		pMention := addArg(mention)
		b.WriteString(" AND EXISTS (SELECT 1 FROM post_mentions pm JOIN users mu ON mu.id = pm.mentioned_user_id WHERE pm.post_id = p.id AND mu.handle_lower = ")
		b.WriteString(pMention)
		b.WriteString(")")
	}

	for _, phrase := range pq.Phrases {
		pLike := addArg("%" + escapeLike(phrase) + "%")
		b.WriteString(` AND p.body ILIKE `)
		b.WriteString(pLike)
		b.WriteString(` ESCAPE '\'`)
	}

	if len(pq.Terms) > 0 {
		termText := strings.Join(pq.Terms, " ")
		pTerm := addArg(termText)
		pLike := addArg("%" + escapeLike(termText) + "%")
		b.WriteString(" AND (p.search_tsv @@ websearch_to_tsquery('english', ")
		b.WriteString(pTerm)
		b.WriteString(") OR (numnode(websearch_to_tsquery('english', ")
		b.WriteString(pTerm)
		b.WriteString(`)) = 0 AND p.body ILIKE `)
		b.WriteString(pLike)
		b.WriteString(` ESCAPE '\'))`)
	}

	pLimit := addArg(limit)
	// Strictly reverse-chronological by Snowflake ID DESC — ZERO relevance ranking.
	// When full-text or phrase predicates are present, ordering by (p.id + 0) DESC prevents
	// PostgreSQL from choosing a backward posts_pkey index scan over the GIN search indexes.
	if len(pq.Terms) > 0 || len(pq.Phrases) > 0 {
		b.WriteString(" ORDER BY (p.id + 0) DESC LIMIT ")
	} else {
		b.WriteString(" ORDER BY p.id DESC LIMIT ")
	}
	b.WriteString(pLimit)

	return b.String(), args
}

// SearchPeople performs fast pg_trgm / ILIKE prefix and substring search across
// users.handle_lower and users.display_name, excluding bidirectionally blocked accounts.
// Results are ordered deterministically by lexical match tier (exact -> prefix -> substring)
// and Snowflake ID DESC with exact keyset cursor pagination (zero engagement ranking).
func (s *Service) SearchPeople(ctx context.Context, rawQuery string, viewerID *int64, cursor int64, limit int) (*model.CursorPage[model.User], error) {
	limit = clampSearchLimit(limit)
	cleaned := sanitizeInput(rawQuery)
	cleaned = strings.TrimPrefix(cleaned, "@")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" || s.db == nil {
		return emptyUserPage(), nil
	}

	lowerQ := strings.ToLower(cleaned)
	escaped := escapeLike(lowerQ)
	prefixPat := escaped + "%"
	substrPat := "%" + escaped + "%"

	var (
		query string
		args  []any
	)

	viewerParam := int64(0)
	if viewerID != nil {
		viewerParam = *viewerID
	}

	// Deterministic lexical bucket: 0 = exact handle, 1 = prefix on handle/display_name, 2 = substring.
	// Zero engagement/follower scoring; ties break strictly by u.id DESC.
	if cursor == 0 {
		query = `
			WITH matched AS (
				SELECT
					u.id, u.handle, u.display_name, u.bio, u.location,
					u.avatar_url, u.banner_url, u.follower_count,
					u.following_count, u.post_count, u.created_at, u.is_protected,
					CASE
						WHEN u.handle_lower = $1 THEN 0
						WHEN u.handle_lower LIKE $2 ESCAPE '\' OR LOWER(u.display_name) LIKE $2 ESCAPE '\' THEN 1
						ELSE 2
					END AS match_tier
				FROM users u
				WHERE (u.handle_lower LIKE $3 ESCAPE '\' OR LOWER(u.display_name) LIKE $3 ESCAPE '\')
				  AND u.suspended_at IS NULL
				  AND (
					$4::bigint = 0 OR NOT EXISTS (
						SELECT 1 FROM flock_edges fe
						WHERE fe.edge_type = 'BLOCK'
						  AND fe.state = 1
						  AND (
							(fe.source_id = $4 AND fe.destination_id = u.id)
							OR (fe.source_id = u.id AND fe.destination_id = $4)
						  )
					)
				  )
			)
			SELECT
				id, handle, display_name, bio, location,
				avatar_url, banner_url, follower_count,
				following_count, post_count, created_at, is_protected
			FROM matched
			ORDER BY match_tier ASC, id DESC
			LIMIT $5
		`
		args = []any{lowerQ, prefixPat, substrPat, viewerParam, limit + 1}
	} else {
		query = `
			WITH cur AS (
				SELECT
					u.id,
					CASE
						WHEN u.handle_lower = $1 THEN 0
						WHEN u.handle_lower LIKE $2 ESCAPE '\' OR LOWER(u.display_name) LIKE $2 ESCAPE '\' THEN 1
						ELSE 2
					END AS match_tier
				FROM users u
				WHERE u.id = $5
			),
			matched AS (
				SELECT
					u.id, u.handle, u.display_name, u.bio, u.location,
					u.avatar_url, u.banner_url, u.follower_count,
					u.following_count, u.post_count, u.created_at, u.is_protected,
					CASE
						WHEN u.handle_lower = $1 THEN 0
						WHEN u.handle_lower LIKE $2 ESCAPE '\' OR LOWER(u.display_name) LIKE $2 ESCAPE '\' THEN 1
						ELSE 2
					END AS match_tier
				FROM users u
				WHERE (u.handle_lower LIKE $3 ESCAPE '\' OR LOWER(u.display_name) LIKE $3 ESCAPE '\')
				  AND u.suspended_at IS NULL
				  AND (
					$4::bigint = 0 OR NOT EXISTS (
						SELECT 1 FROM flock_edges fe
						WHERE fe.edge_type = 'BLOCK'
						  AND fe.state = 1
						  AND (
							(fe.source_id = $4 AND fe.destination_id = u.id)
							OR (fe.source_id = u.id AND fe.destination_id = $4)
						  )
					)
				  )
			)
			SELECT
				m.id, m.handle, m.display_name, m.bio, m.location,
				m.avatar_url, m.banner_url, m.follower_count,
				m.following_count, m.post_count, m.created_at, m.is_protected
			FROM matched m
			LEFT JOIN cur ON TRUE
			WHERE (
				(cur.id IS NOT NULL AND (m.match_tier > cur.match_tier OR (m.match_tier = cur.match_tier AND m.id < cur.id)))
				OR (cur.id IS NULL AND m.id < $5)
			)
			ORDER BY m.match_tier ASC, m.id DESC
			LIMIT $6
		`
		args = []any{lowerQ, prefixPat, substrPat, viewerParam, cursor, limit + 1}
	}

	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("earlybird search people query: %w", err)
	}
	defer rows.Close()

	users := make([]model.User, 0, limit+1)
	for rows.Next() {
		var u model.User
		if err := rows.Scan(
			&u.ID,
			&u.Handle,
			&u.DisplayName,
			&u.Bio,
			&u.Location,
			&u.AvatarURL,
			&u.BannerURL,
			&u.FollowerCount,
			&u.FollowingCount,
			&u.PostCount,
			&u.CreatedAt,
			&u.IsProtected,
		); err != nil {
			return nil, fmt.Errorf("earlybird search people scan: %w", err)
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("earlybird search people rows: %w", err)
	}

	hasMore := len(users) > limit
	if hasMore {
		users = users[:limit]
	}

	if viewerID != nil && len(users) > 0 {
		if annotator, ok := s.graph.(userAnnotator); ok {
			ptrs := make([]*model.User, len(users))
			for i := range users {
				ptrs[i] = &users[i]
			}
			_ = annotator.AnnotateUsers(ctx, viewerID, ptrs)
		}
	}

	nextCursor := ""
	if hasMore && len(users) > 0 {
		nextCursor = strconv.FormatInt(users[len(users)-1].ID, 10)
	}

	return &model.CursorPage[model.User]{
		Items:      users,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

// GetActiveTags returns raw post counts per #hashtag over the last 24 hours
// (gracefully falling back to the last 7 days if fewer than 5 tags exist in 24h),
// cached in Redis under explore:active_tags for 30s. Zero promotion or boosting.
func (s *Service) GetActiveTags(ctx context.Context, limit int) ([]model.ActiveTag, error) {
	if limit <= 0 {
		limit = defaultActiveTagLimit
	}
	if limit > maxActiveTagLimit {
		limit = maxActiveTagLimit
	}

	// Fast path: serve from 30s Redis cache.
	if s.rdb != nil {
		raw, err := s.rdb.Get(ctx, activeTagsCacheKey).Bytes()
		if err == nil && len(raw) > 0 {
			var cached []model.ActiveTag
			if jsonErr := json.Unmarshal(raw, &cached); jsonErr == nil {
				return sliceActiveTags(cached, limit), nil
			}
		}
	}

	if s.db == nil {
		return []model.ActiveTag{}, nil
	}

	tags, err := s.queryActiveTagsWindow(ctx, 24*time.Hour, maxActiveTagLimit)
	if err != nil {
		return nil, fmt.Errorf("earlybird active tags 24h query: %w", err)
	}

	if len(tags) < min24hActiveTags {
		tags7d, err := s.queryActiveTagsWindow(ctx, 7*24*time.Hour, maxActiveTagLimit)
		if err != nil {
			return nil, fmt.Errorf("earlybird active tags 7d query: %w", err)
		}
		if len(tags7d) >= len(tags) {
			tags = tags7d
		}
	}

	if s.rdb != nil {
		if encoded, err := json.Marshal(tags); err == nil {
			_ = s.rdb.Set(ctx, activeTagsCacheKey, encoded, activeTagsCacheTTL).Err()
		}
	}

	return sliceActiveTags(tags, limit), nil
}

func (s *Service) queryActiveTagsWindow(ctx context.Context, window time.Duration, limit int) ([]model.ActiveTag, error) {
	since := time.Now().UTC().Add(-window)
	rows, err := s.db.Query(ctx, `
		SELECT ph.tag, COUNT(*)::int AS post_count
		FROM post_hashtags ph
		JOIN posts p ON p.id = ph.post_id
		JOIN users u ON u.id = p.author_id
		WHERE p.deleted_at IS NULL
		  AND u.is_protected = FALSE
		  AND u.suspended_at IS NULL
		  AND ph.created_at >= $1
		GROUP BY ph.tag
		ORDER BY post_count DESC, ph.tag ASC
		LIMIT $2
	`, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tags := make([]model.ActiveTag, 0, min(limit, 16))
	for rows.Next() {
		var t model.ActiveTag
		if err := rows.Scan(&t.Tag, &t.PostCount); err != nil {
			return nil, err
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}

func sliceActiveTags(tags []model.ActiveTag, limit int) []model.ActiveTag {
	if len(tags) == 0 {
		return []model.ActiveTag{}
	}
	if len(tags) > limit {
		return tags[:limit]
	}
	return tags
}

func clampSearchLimit(limit int) int {
	if limit <= 0 {
		return defaultSearchLimit
	}
	if limit > maxSearchLimit {
		return maxSearchLimit
	}
	return limit
}

func emptyPostPage() *model.CursorPage[model.Post] {
	return &model.CursorPage[model.Post]{
		Items:   []model.Post{},
		HasMore: false,
	}
}

func emptyUserPage() *model.CursorPage[model.User] {
	return &model.CursorPage[model.User]{
		Items:   []model.User{},
		HasMore: false,
	}
}

func buildPostCursorPage(items []model.Post, limit int) *model.CursorPage[model.Post] {
	if len(items) == 0 {
		return emptyPostPage()
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	nextCursor := ""
	if hasMore && len(items) > 0 {
		nextCursor = strconv.FormatInt(items[len(items)-1].ID, 10)
	}
	return &model.CursorPage[model.Post]{
		Items:      items,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}
}
