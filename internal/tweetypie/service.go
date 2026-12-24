package tweetypie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/text/unicode/norm"

	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

const (
	postCacheTTL       = 15 * time.Minute
	maxThreadAncestors = 25
	defaultThreadLimit = 20
	maxThreadLimit     = 50

	// ViewsDirtyKey is the Redis hash key where buffered plain view deltas live
	// until the engagement write-behind flusher persists them to PostgreSQL.
	ViewsDirtyKey = "views:dirty"
)

// UserStore resolves user profiles in bulk without circular package imports.
type UserStore interface {
	GetByID(ctx context.Context, id int64) (*model.User, error)
	BatchGetByIDs(ctx context.Context, ids []int64) (map[int64]*model.User, error)
	BatchGetByHandles(ctx context.Context, handles []string) (map[string]*model.User, error)
}

// GraphStore checks bidirectional blocks and viewer block/mute exclusions.
type GraphStore interface {
	IsBlockedEitherWay(ctx context.Context, a, b int64) (bool, error)
	GetExcludedAuthorIDs(ctx context.Context, viewerID int64) (map[int64]struct{}, error)
}

// MediaStore validates attachment ownership and batch-loads media for posts.
type MediaStore interface {
	ValidateOwnership(ctx context.Context, ownerID int64, mediaIDs []int64) error
	BatchGetByPostIDs(ctx context.Context, postIDs []int64) (map[int64][]model.Media, error)
}

// PostHook receives lifecycle events after posts are created or soft-deleted
// (e.g. timeline fan-out and real-time SSE publishing).
type PostHook interface {
	OnPostCreated(ctx context.Context, post *model.Post, mentionedUserIDs []int64)
	OnPostDeleted(ctx context.Context, post *model.Post)
}

// NotifyHook delivers chronological inbox notifications for replies, quotes,
// reposts, and mentions.
type NotifyHook interface {
	Notify(ctx context.Context, recipientID, actorID int64, notifType string, postID *int64) error
}

// ContentPolicyChecker enforces live superadmin content policies without circular imports.
type ContentPolicyChecker interface {
	MaxPostChars() int
	MaxMediaPerPost() int
	CheckPostContent(body string, hashtags, mentions, urls []string) error
}

// CreatePostInput holds validated input fields for creating a post, reply, quote, or poll.
type CreatePostInput struct {
	Body            string
	MediaIDs        []int64
	InReplyToPostID *int64
	QuoteOfID       *int64
	Poll            *model.CreatePollInput
}

// Service implements Tweetypie: post lifecycle, thread retrieval, and batch hydration.
type Service struct {
	db    *pgxpool.Pool
	rdb   *redis.Client
	sf    *snowflake.Generator
	cfg   *config.Config
	users UserStore
	graph GraphStore
	media MediaStore

	hookMu           sync.RWMutex
	postHook         PostHook
	notifyHook       NotifyHook
	maxCharsFn       func() int
	policyChecker    ContentPolicyChecker
	showCountryTagFn func() bool
}

// New constructs a Tweetypie Service. Optional hooks (postHook, notifyHook),
// graph, media, and rdb may be nil when not needed.
func New(
	db *pgxpool.Pool,
	rdb *redis.Client,
	sf *snowflake.Generator,
	cfg *config.Config,
	users UserStore,
	graph GraphStore,
	media MediaStore,
	postHook PostHook,
	notifyHook NotifyHook,
) *Service {
	return &Service{
		db:         db,
		rdb:        rdb,
		sf:         sf,
		cfg:        cfg,
		users:      users,
		graph:      graph,
		media:      media,
		postHook:   postHook,
		notifyHook: notifyHook,
	}
}

// SetPostHook wires or replaces the PostHook after construction.
func (s *Service) SetPostHook(h PostHook) {
	s.hookMu.Lock()
	s.postHook = h
	s.hookMu.Unlock()
}

// SetNotifyHook wires or replaces the NotifyHook after construction.
func (s *Service) SetNotifyHook(h NotifyHook) {
	s.hookMu.Lock()
	s.notifyHook = h
	s.hookMu.Unlock()
}

// SetMaxCharsFunc wires an optional dynamic provider for the live maximum post
// character limit (e.g. from instance_settings). Falls back to cfg.PostMaxChars when unset.
func (s *Service) SetMaxCharsFunc(fn func() int) {
	s.hookMu.Lock()
	s.maxCharsFn = fn
	s.hookMu.Unlock()
}

// SetPolicyChecker wires an optional live content policy provider (e.g. *instance.Service).
func (s *Service) SetPolicyChecker(p ContentPolicyChecker) {
	s.hookMu.Lock()
	s.policyChecker = p
	s.hookMu.Unlock()
}

// SetShowCountryTagFunc wires an optional superadmin toggle controlling whether
// hydrated post authors expose OriginCountry (default false).
func (s *Service) SetShowCountryTagFunc(fn func() bool) {
	s.hookMu.Lock()
	s.showCountryTagFn = fn
	s.hookMu.Unlock()
}

func (s *Service) showCountryTag() bool {
	s.hookMu.RLock()
	fn := s.showCountryTagFn
	s.hookMu.RUnlock()
	return fn != nil && fn()
}

func (s *Service) getPolicyChecker() ContentPolicyChecker {
	s.hookMu.RLock()
	p := s.policyChecker
	s.hookMu.RUnlock()
	return p
}

func (s *Service) getHooks() (PostHook, NotifyHook) {
	s.hookMu.RLock()
	ph, nh := s.postHook, s.notifyHook
	s.hookMu.RUnlock()
	return ph, nh
}

func (s *Service) maxPostChars() int {
	s.hookMu.RLock()
	fn := s.maxCharsFn
	pc := s.policyChecker
	s.hookMu.RUnlock()
	if fn != nil {
		if n := fn(); n > 0 {
			return n
		}
	}
	if pc != nil {
		if n := pc.MaxPostChars(); n > 0 {
			return n
		}
	}
	if s.cfg != nil && s.cfg.PostMaxChars > 0 {
		return s.cfg.PostMaxChars
	}
	return 256
}

func (s *Service) maxMediaPerPost() int {
	if pc := s.getPolicyChecker(); pc != nil {
		n := pc.MaxMediaPerPost()
		if n >= 0 && n <= 4 {
			return n
		}
	}
	if s.cfg != nil && s.cfg.MaxMediaPerPost > 0 {
		return s.cfg.MaxMediaPerPost
	}
	return 4
}

// PostCacheKey returns the Redis key used to cache a raw post row.
func PostCacheKey(id int64) string {
	return "post:" + strconv.FormatInt(id, 10)
}

func userCacheKey(id int64) string {
	return "user:" + strconv.FormatInt(id, 10)
}

// InvalidatePostCache deletes cached raw post entries from Redis.
func (s *Service) InvalidatePostCache(ctx context.Context, postIDs ...int64) {
	if s.rdb == nil || len(postIDs) == 0 {
		return
	}
	keys := make([]string, 0, len(postIDs))
	for _, id := range postIDs {
		if id > 0 {
			keys = append(keys, PostCacheKey(id))
		}
	}
	if len(keys) > 0 {
		_ = s.rdb.Del(ctx, keys...).Err()
	}
}

// CreatePost validates and persists a new post, reply, or quote post in a single
// PostgreSQL transaction, caches the raw post in Redis, and invokes configured hooks.
func (s *Service) CreatePost(ctx context.Context, authorID int64, req CreatePostInput) (*model.Post, error) {
	maxChars := s.maxPostChars()
	// Guard against Zalgo / combining-mark amplification before running Unicode NFC normalization.
	// maxChars*8 runes accommodates up to 256 multi-rune ZWJ emoji sequences (7 runes / 25 bytes each),
	// and maxChars*32 bytes is the exact UTF-8 upper bound for maxChars*8 4-byte runes.
	if len(req.Body) > maxChars*32 {
		return nil, model.ErrPostTooLong(maxChars)
	}

	body := norm.NFC.String(req.Body)
	if strings.TrimSpace(body) == "" && len(req.MediaIDs) == 0 && req.QuoteOfID == nil {
		return nil, model.ErrPostEmpty()
	}

	if CountGraphemes(body) > maxChars || utf8.RuneCountInString(body) > maxChars*8 || len(body) > maxChars*32 {
		return nil, model.ErrPostTooLong(maxChars)
	}

	maxMedia := s.maxMediaPerPost()
	if len(req.MediaIDs) > maxMedia {
		return nil, model.ErrValidation(fmt.Sprintf("Post may contain at most %d media attachments", maxMedia))
	}
	if len(req.MediaIDs) > 0 {
		seenMedia := make(map[int64]struct{}, len(req.MediaIDs))
		for _, mid := range req.MediaIDs {
			if mid <= 0 {
				return nil, model.ErrValidation("Invalid media ID")
			}
			if _, dup := seenMedia[mid]; dup {
				return nil, model.ErrValidation("Duplicate media IDs are not allowed")
			}
			seenMedia[mid] = struct{}{}
		}
		if s.media == nil {
			return nil, model.ErrValidation("Media attachments are not enabled")
		}
		if err := s.media.ValidateOwnership(ctx, authorID, req.MediaIDs); err != nil {
			return nil, err
		}
	}

	var pollLabels []string
	if req.Poll != nil {
		var pollErr error
		pollLabels, pollErr = validateCreatePollInput(req.Poll)
		if pollErr != nil {
			return nil, pollErr
		}
	}

	entities := ExtractEntities(body)
	if pc := s.getPolicyChecker(); pc != nil {
		if err := pc.CheckPostContent(body, entities.Hashtags, entities.Mentions, entities.URLs); err != nil {
			return nil, err
		}
	}
	entitiesJSON, err := json.Marshal(entities)
	if err != nil {
		return nil, fmt.Errorf("marshal entities: %w", err)
	}

	// Resolve @mentions to user IDs before opening the DB transaction.
	var mentionedUserIDs []int64
	if len(entities.Mentions) > 0 && s.users != nil {
		lowerHandles := make([]string, len(entities.Mentions))
		for i, h := range entities.Mentions {
			lowerHandles[i] = strings.ToLower(h)
		}
		resolved, err := s.users.BatchGetByHandles(ctx, lowerHandles)
		if err != nil {
			return nil, fmt.Errorf("resolve mentions: %w", err)
		}
		seenUIDs := make(map[int64]struct{}, len(resolved))
		for _, h := range entities.Mentions {
			u, ok := resolved[strings.ToLower(h)]
			if !ok {
				u = resolved[h]
			}
			if u != nil {
				if _, dup := seenUIDs[u.ID]; !dup {
					seenUIDs[u.ID] = struct{}{}
					mentionedUserIDs = append(mentionedUserIDs, u.ID)
				}
			}
		}
	}

	postID, err := s.sf.NextID()
	if err != nil {
		return nil, fmt.Errorf("generate post snowflake: %w", err)
	}

	conversationID := postID
	var (
		inReplyToPostID *int64
		inReplyToUserID *int64
		parentAuthorID  int64
		quoteOfID       *int64
		quotedAuthorID  int64
	)

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create post tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Validate reply target if present.
	if req.InReplyToPostID != nil {
		pid := *req.InReplyToPostID
		var pAuthorID, pConvID int64
		err := tx.QueryRow(ctx, `
			SELECT author_id, conversation_id
			FROM posts
			WHERE id = $1 AND deleted_at IS NULL
		`, pid).Scan(&pAuthorID, &pConvID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, model.ErrNotFound("Parent post not found")
			}
			return nil, fmt.Errorf("lookup parent post: %w", err)
		}
		if s.graph != nil && pAuthorID != authorID {
			blocked, err := s.graph.IsBlockedEitherWay(ctx, authorID, pAuthorID)
			if err != nil {
				return nil, fmt.Errorf("check reply block: %w", err)
			}
			if blocked {
				return nil, model.ErrBlocked("Cannot reply to this post due to a block")
			}
		}
		if pAuthorID != authorID {
			viewerID := authorID
			if err := s.checkAuthorVisibility(ctx, pAuthorID, &viewerID); err != nil {
				return nil, err
			}
		}
		inReplyToPostID = &pid
		inReplyToUserID = &pAuthorID
		parentAuthorID = pAuthorID
		conversationID = pConvID
	}

	// Validate quote target if present (resolving bare reposts to their underlying post).
	if req.QuoteOfID != nil {
		qid := *req.QuoteOfID
		var qAuthorID int64
		var qRepostOf *int64
		err := tx.QueryRow(ctx, `
			SELECT author_id, repost_of_id
			FROM posts
			WHERE id = $1 AND deleted_at IS NULL
		`, qid).Scan(&qAuthorID, &qRepostOf)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, model.ErrNotFound("Quoted post not found")
			}
			return nil, fmt.Errorf("lookup quoted post: %w", err)
		}
		if qRepostOf != nil {
			if qAuthorID != authorID {
				viewerID := authorID
				if err := s.checkAuthorVisibility(ctx, qAuthorID, &viewerID); err != nil {
					return nil, err
				}
			}
			qid = *qRepostOf
			err = tx.QueryRow(ctx, `
				SELECT author_id
				FROM posts
				WHERE id = $1 AND deleted_at IS NULL
			`, qid).Scan(&qAuthorID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil, model.ErrNotFound("Quoted post not found")
				}
				return nil, fmt.Errorf("lookup underlying quoted post: %w", err)
			}
		}
		if s.graph != nil && qAuthorID != authorID {
			blocked, err := s.graph.IsBlockedEitherWay(ctx, authorID, qAuthorID)
			if err != nil {
				return nil, fmt.Errorf("check quote block: %w", err)
			}
			if blocked {
				return nil, model.ErrBlocked("Cannot quote this post due to a block")
			}
		}
		if qAuthorID != authorID {
			viewerID := authorID
			if err := s.checkAuthorVisibility(ctx, qAuthorID, &viewerID); err != nil {
				return nil, err
			}
		}
		quoteOfID = &qid
		quotedAuthorID = qAuthorID
	}

	var createdAt time.Time
	err = tx.QueryRow(ctx, `
		INSERT INTO posts (
			id, author_id, body, entities,
			in_reply_to_post_id, in_reply_to_user_id, conversation_id,
			quote_of_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING created_at
	`, postID, authorID, body, entitiesJSON, inReplyToPostID, inReplyToUserID, conversationID, quoteOfID).Scan(&createdAt)
	if err != nil {
		return nil, fmt.Errorf("insert post: %w", err)
	}

	if inReplyToPostID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE posts SET reply_count = reply_count + 1
			WHERE id = $1 AND deleted_at IS NULL
		`, *inReplyToPostID); err != nil {
			return nil, fmt.Errorf("increment parent reply_count: %w", err)
		}
	}

	if quoteOfID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE posts SET quote_count = quote_count + 1
			WHERE id = $1 AND deleted_at IS NULL
		`, *quoteOfID); err != nil {
			return nil, fmt.Errorf("increment quoted quote_count: %w", err)
		}
	}

	if len(entities.Hashtags) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO post_hashtags (tag, post_id, created_at)
			SELECT t, $2, $3 FROM unnest($1::text[]) AS t
			ON CONFLICT (tag, post_id) DO NOTHING
		`, entities.Hashtags, postID, createdAt); err != nil {
			return nil, fmt.Errorf("insert post_hashtags: %w", err)
		}
	}

	if len(mentionedUserIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO post_mentions (mentioned_user_id, post_id)
			SELECT uid, $2 FROM unnest($1::bigint[]) AS uid
			ON CONFLICT (mentioned_user_id, post_id) DO NOTHING
		`, mentionedUserIDs, postID); err != nil {
			return nil, fmt.Errorf("insert post_mentions: %w", err)
		}
	}

	if len(req.MediaIDs) > 0 {
		positions := make([]int16, len(req.MediaIDs))
		for i := range req.MediaIDs {
			positions[i] = int16(i)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO post_media (post_id, media_id, position)
			SELECT $1, m.mid, m.pos
			FROM unnest($2::bigint[], $3::smallint[]) AS m(mid, pos)
		`, postID, req.MediaIDs, positions); err != nil {
			return nil, fmt.Errorf("insert post_media: %w", err)
		}
	}

	if req.Poll != nil && len(pollLabels) > 0 {
		expiresAt := createdAt.Add(time.Duration(req.Poll.DurationMin) * time.Minute)
		if _, err := tx.Exec(ctx, `
			INSERT INTO polls (post_id, expires_at, created_at)
			VALUES ($1, $2, $3)
		`, postID, expiresAt, createdAt); err != nil {
			return nil, fmt.Errorf("insert poll: %w", err)
		}
		positions := make([]int16, len(pollLabels))
		for i := range pollLabels {
			positions[i] = int16(i)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO poll_options (poll_id, position, label)
			SELECT $1, o.pos, o.lbl
			FROM unnest($2::smallint[], $3::text[]) AS o(pos, lbl)
		`, postID, positions, pollLabels); err != nil {
			return nil, fmt.Errorf("insert poll_options: %w", err)
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE users SET post_count = post_count + 1 WHERE id = $1
	`, authorID); err != nil {
		return nil, fmt.Errorf("increment user post_count: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create post tx: %w", err)
	}

	// Cache raw post JSON in Redis and invalidate affected caches in one pipeline.
	raw := &cachedPost{
		ID:              postID,
		AuthorID:        authorID,
		Body:            body,
		Entities:        entities,
		InReplyToPostID: inReplyToPostID,
		InReplyToUserID: inReplyToUserID,
		ConversationID:  conversationID,
		QuoteOfID:       quoteOfID,
		CreatedAt:       createdAt,
	}
	s.cacheRawAndInvalidate(ctx, raw, authorID, inReplyToPostID, quoteOfID)

	hydratedMap, err := s.HydratePosts(ctx, []int64{postID}, &authorID)
	if err != nil {
		return nil, fmt.Errorf("hydrate created post: %w", err)
	}
	post := hydratedMap[postID]
	if post == nil {
		post = raw.toModelPost()
	}

	postHook, notifyHook := s.getHooks()
	if postHook != nil {
		postHook.OnPostCreated(ctx, post, mentionedUserIDs)
	}
	if notifyHook != nil {
		if inReplyToPostID != nil && parentAuthorID != authorID {
			_ = notifyHook.Notify(ctx, parentAuthorID, authorID, string(model.NotificationReply), &postID)
		}
		if quoteOfID != nil && quotedAuthorID != authorID {
			_ = notifyHook.Notify(ctx, quotedAuthorID, authorID, string(model.NotificationQuote), &postID)
		}
		for _, uid := range mentionedUserIDs {
			if uid == authorID {
				continue
			}
			if inReplyToPostID != nil && uid == parentAuthorID {
				continue
			}
			_ = notifyHook.Notify(ctx, uid, authorID, string(model.NotificationMention), &postID)
		}
	}

	return post, nil
}

// Repost creates an idempotent repost of targetPostID by userID. If targetPostID
// is itself a bare repost, it resolves to the underlying original post first.
func (s *Service) Repost(ctx context.Context, userID, targetPostID int64) (*model.Post, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin repost tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	resolvedTargetID := targetPostID
	var targetAuthorID int64
	var targetRepostOf *int64

	err = tx.QueryRow(ctx, `
		SELECT author_id, repost_of_id
		FROM posts
		WHERE id = $1 AND deleted_at IS NULL
	`, resolvedTargetID).Scan(&targetAuthorID, &targetRepostOf)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("Post not found")
		}
		return nil, fmt.Errorf("lookup repost target: %w", err)
	}

	// Cannot repost a bare repost: resolve to the underlying original post.
	if targetRepostOf != nil {
		if targetAuthorID != userID {
			viewerID := userID
			if err := s.checkAuthorVisibility(ctx, targetAuthorID, &viewerID); err != nil {
				return nil, err
			}
		}
		resolvedTargetID = *targetRepostOf
		err = tx.QueryRow(ctx, `
			SELECT author_id
			FROM posts
			WHERE id = $1 AND deleted_at IS NULL
		`, resolvedTargetID).Scan(&targetAuthorID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, model.ErrNotFound("Original post not found")
			}
			return nil, fmt.Errorf("lookup underlying repost target: %w", err)
		}
	}

	if s.graph != nil && targetAuthorID != userID {
		blocked, err := s.graph.IsBlockedEitherWay(ctx, userID, targetAuthorID)
		if err != nil {
			return nil, fmt.Errorf("check repost block: %w", err)
		}
		if blocked {
			return nil, model.ErrBlocked("Cannot repost this post due to a block")
		}
	}

	if targetAuthorID != userID {
		var targetProtected bool
		var targetSuspendedAt *time.Time
		if err := tx.QueryRow(ctx, `
			SELECT is_protected, suspended_at
			FROM users
			WHERE id = $1
		`, targetAuthorID).Scan(&targetProtected, &targetSuspendedAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, model.ErrNotFound("Author not found")
			}
			return nil, fmt.Errorf("check repost target protection: %w", err)
		}
		if targetSuspendedAt != nil {
			return nil, model.ErrNotFound("Post not found")
		}
		if targetProtected {
			return nil, model.ErrForbidden("Cannot repost posts from a protected account")
		}
	}

	repostID, err := s.sf.NextID()
	if err != nil {
		return nil, fmt.Errorf("generate repost snowflake: %w", err)
	}

	emptyEntities := []byte(`{"mentions":[],"hashtags":[],"urls":[]}`)
	var createdAt time.Time
	created := false

	err = tx.QueryRow(ctx, `
		INSERT INTO posts (id, author_id, body, entities, conversation_id, repost_of_id)
		VALUES ($1, $2, '', $3, $1, $4)
		ON CONFLICT (author_id, repost_of_id)
		WHERE repost_of_id IS NOT NULL AND deleted_at IS NULL
		DO NOTHING
		RETURNING created_at
	`, repostID, userID, emptyEntities, resolvedTargetID).Scan(&createdAt)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("insert repost: %w", err)
		}
		// Already reposted — look up existing active repost row idempotently.
		err = tx.QueryRow(ctx, `
			SELECT id, created_at
			FROM posts
			WHERE author_id = $1 AND repost_of_id = $2 AND deleted_at IS NULL
		`, userID, resolvedTargetID).Scan(&repostID, &createdAt)
		if err != nil {
			return nil, fmt.Errorf("lookup existing repost: %w", err)
		}
	} else {
		created = true
		if _, err := tx.Exec(ctx, `
			UPDATE posts SET repost_count = repost_count + 1
			WHERE id = $1 AND deleted_at IS NULL
		`, resolvedTargetID); err != nil {
			return nil, fmt.Errorf("increment repost_count: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET post_count = post_count + 1 WHERE id = $1
		`, userID); err != nil {
			return nil, fmt.Errorf("increment user post_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit repost tx: %w", err)
	}

	if created {
		raw := &cachedPost{
			ID:             repostID,
			AuthorID:       userID,
			Body:           "",
			Entities:       model.PostEntities{Mentions: []string{}, Hashtags: []string{}, URLs: []string{}},
			ConversationID: repostID,
			RepostOfID:     &resolvedTargetID,
			CreatedAt:      createdAt,
		}
		s.cacheRawAndInvalidate(ctx, raw, userID, &resolvedTargetID, nil)
	}

	hydratedMap, err := s.HydratePosts(ctx, []int64{repostID}, &userID)
	if err != nil {
		return nil, fmt.Errorf("hydrate repost: %w", err)
	}
	repost := hydratedMap[repostID]
	if repost == nil {
		repost = &model.Post{
			ID:             repostID,
			AuthorID:       userID,
			Entities:       model.PostEntities{Mentions: []string{}, Hashtags: []string{}, URLs: []string{}},
			ConversationID: repostID,
			RepostOfID:     &resolvedTargetID,
			Media:          []model.Media{},
			CreatedAt:      createdAt,
		}
	}

	if created {
		postHook, notifyHook := s.getHooks()
		if postHook != nil {
			postHook.OnPostCreated(ctx, repost, nil)
		}
		if notifyHook != nil && targetAuthorID != userID {
			_ = notifyHook.Notify(ctx, targetAuthorID, userID, string(model.NotificationRepost), &resolvedTargetID)
		}
	}

	return repost, nil
}

// Unrepost soft-deletes userID's repost of targetPostID idempotently, decrements
// counts, invalidates caches, and fires PostHook.OnPostDeleted when a repost was removed.
func (s *Service) Unrepost(ctx context.Context, userID, targetPostID int64) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin unrepost tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	resolvedTargetID := targetPostID
	var targetRepostOf *int64
	err = tx.QueryRow(ctx, `
		SELECT repost_of_id FROM posts WHERE id = $1
	`, targetPostID).Scan(&targetRepostOf)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("resolve unrepost target: %w", err)
	}
	if targetRepostOf != nil {
		resolvedTargetID = *targetRepostOf
	}

	var repostID int64
	err = tx.QueryRow(ctx, `
		UPDATE posts
		SET deleted_at = NOW()
		WHERE author_id = $1 AND repost_of_id = $2 AND deleted_at IS NULL
		RETURNING id
	`, userID, resolvedTargetID).Scan(&repostID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("soft-delete repost: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE posts SET repost_count = GREATEST(repost_count - 1, 0)
		WHERE id = $1
	`, resolvedTargetID); err != nil {
		return fmt.Errorf("decrement repost_count: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE users SET post_count = GREATEST(post_count - 1, 0)
		WHERE id = $1
	`, userID); err != nil {
		return fmt.Errorf("decrement user post_count: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit unrepost tx: %w", err)
	}

	if s.rdb != nil {
		_ = s.rdb.Del(ctx, PostCacheKey(repostID), PostCacheKey(resolvedTargetID), userCacheKey(userID)).Err()
	}

	postHook, _ := s.getHooks()
	if postHook != nil {
		postHook.OnPostDeleted(ctx, &model.Post{
			ID:             repostID,
			AuthorID:       userID,
			ConversationID: repostID,
			RepostOfID:     &resolvedTargetID,
		})
	}

	return nil
}

// DeletePost soft-deletes a post owned by userID, decrements associated counters,
// deletes Redis cache entries, and fires PostHook.OnPostDeleted.
func (s *Service) DeletePost(ctx context.Context, userID, postID int64) error {
	return s.deletePostInternal(ctx, userID, postID, true)
}

// AdminDeletePost soft-deletes any post by ID for staff moderation, decrementing
// associated counters, invalidating Redis caches, and firing PostHook.OnPostDeleted.
func (s *Service) AdminDeletePost(ctx context.Context, postID int64) error {
	return s.deletePostInternal(ctx, 0, postID, false)
}

func (s *Service) deletePostInternal(ctx context.Context, userID, postID int64, requireOwner bool) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete post tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		authorID        int64
		inReplyToPostID *int64
		repostOfID      *int64
		quoteOfID       *int64
		conversationID  int64
	)

	err = tx.QueryRow(ctx, `
		SELECT author_id, in_reply_to_post_id, repost_of_id, quote_of_id, conversation_id
		FROM posts
		WHERE id = $1 AND deleted_at IS NULL
		FOR UPDATE
	`, postID).Scan(&authorID, &inReplyToPostID, &repostOfID, &quoteOfID, &conversationID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Post not found")
		}
		return fmt.Errorf("lookup post for delete: %w", err)
	}

	if requireOwner && authorID != userID {
		return model.ErrForbidden("You can only delete your own posts")
	}

	if _, err := tx.Exec(ctx, `
		UPDATE posts SET deleted_at = NOW() WHERE id = $1
	`, postID); err != nil {
		return fmt.Errorf("soft-delete post: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE users SET post_count = GREATEST(post_count - 1, 0) WHERE id = $1
	`, authorID); err != nil {
		return fmt.Errorf("decrement user post_count: %w", err)
	}

	if inReplyToPostID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE posts SET reply_count = GREATEST(reply_count - 1, 0) WHERE id = $1
		`, *inReplyToPostID); err != nil {
			return fmt.Errorf("decrement parent reply_count: %w", err)
		}
	}

	if repostOfID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE posts SET repost_count = GREATEST(repost_count - 1, 0) WHERE id = $1
		`, *repostOfID); err != nil {
			return fmt.Errorf("decrement repost_count: %w", err)
		}
	}

	if quoteOfID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE posts SET quote_count = GREATEST(quote_count - 1, 0) WHERE id = $1
		`, *quoteOfID); err != nil {
			return fmt.Errorf("decrement quote_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete post tx: %w", err)
	}

	if s.rdb != nil {
		delKeys := []string{PostCacheKey(postID), userCacheKey(authorID)}
		if inReplyToPostID != nil {
			delKeys = append(delKeys, PostCacheKey(*inReplyToPostID))
		}
		if repostOfID != nil {
			delKeys = append(delKeys, PostCacheKey(*repostOfID))
		}
		if quoteOfID != nil {
			delKeys = append(delKeys, PostCacheKey(*quoteOfID))
		}
		_ = s.rdb.Del(ctx, delKeys...).Err()
	}

	postHook, _ := s.getHooks()
	if postHook != nil {
		postHook.OnPostDeleted(ctx, &model.Post{
			ID:              postID,
			AuthorID:        authorID,
			InReplyToPostID: inReplyToPostID,
			ConversationID:  conversationID,
			RepostOfID:      repostOfID,
			QuoteOfID:       quoteOfID,
		})
	}

	return nil
}

// GetPost fetches and hydrates a single post by ID.
func (s *Service) GetPost(ctx context.Context, postID int64, viewerID *int64) (*model.Post, error) {
	hydrated, err := s.HydratePosts(ctx, []int64{postID}, viewerID)
	if err != nil {
		return nil, err
	}
	post, ok := hydrated[postID]
	if !ok {
		if viewerID != nil && s.graph != nil {
			var authorID int64
			if err := s.db.QueryRow(ctx, `SELECT author_id FROM posts WHERE id = $1 AND deleted_at IS NULL`, postID).Scan(&authorID); err == nil {
				if blocked, berr := s.graph.IsBlockedEitherWay(ctx, *viewerID, authorID); berr == nil && blocked {
					return nil, model.ErrBlocked("Cannot view this post due to a block")
				}
			}
		}
		return nil, model.ErrNotFound("Post not found")
	}
	return post, nil
}

// GetThread returns the ancestor chain (up to 25, root-first), the focal post,
// and chronological direct replies (id ASC) hydrated in a single batch call.
func (s *Service) GetThread(ctx context.Context, postID int64, viewerID *int64, cursor int64, limit int) (*model.ThreadResponse, error) {
	if limit <= 0 {
		limit = defaultThreadLimit
	}
	if limit > maxThreadLimit {
		limit = maxThreadLimit
	}

	// Single recursive CTE walks up to 25 live ancestors (ordered root-first via depth DESC).
	rows, err := s.db.Query(ctx, `
		WITH RECURSIVE chain AS (
			SELECT id, author_id, in_reply_to_post_id, 0 AS depth
			FROM posts
			WHERE id = $1 AND deleted_at IS NULL
			UNION ALL
			SELECT p.id, p.author_id, p.in_reply_to_post_id, c.depth + 1
			FROM posts p
			JOIN chain c ON p.id = c.in_reply_to_post_id
			WHERE p.deleted_at IS NULL AND c.depth < $2
		)
		SELECT id, author_id, depth
		FROM chain
		ORDER BY depth DESC
	`, postID, maxThreadAncestors)
	if err != nil {
		return nil, fmt.Errorf("query thread ancestors: %w", err)
	}
	defer rows.Close()

	var (
		ancestorIDs   []int64
		focalFound    bool
		focalAuthorID int64
	)
	for rows.Next() {
		var id, authorID int64
		var depth int
		if err := rows.Scan(&id, &authorID, &depth); err != nil {
			return nil, fmt.Errorf("scan thread chain: %w", err)
		}
		if depth == 0 {
			focalFound = true
			focalAuthorID = authorID
		} else {
			ancestorIDs = append(ancestorIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate thread chain: %w", err)
	}
	if !focalFound {
		return nil, model.ErrNotFound("Post not found")
	}

	excludedSlice := []int64{}
	if viewerID != nil && s.graph != nil {
		if focalAuthorID != *viewerID {
			blocked, err := s.graph.IsBlockedEitherWay(ctx, *viewerID, focalAuthorID)
			if err != nil {
				return nil, fmt.Errorf("check thread focal block: %w", err)
			}
			if blocked {
				return nil, model.ErrBlocked("Cannot view this post due to a block")
			}
		}
		excludedMap, err := s.graph.GetExcludedAuthorIDs(ctx, *viewerID)
		if err != nil {
			return nil, fmt.Errorf("get excluded authors for thread: %w", err)
		}
		if len(excludedMap) > 0 {
			excludedSlice = make([]int64, 0, len(excludedMap))
			for uid := range excludedMap {
				excludedSlice = append(excludedSlice, uid)
			}
		}
	}

	// Fetch direct replies in chronological order (id ASC) with cursor pagination.
	replyRows, err := s.db.Query(ctx, `
		SELECT id
		FROM posts
		WHERE in_reply_to_post_id = $1
		  AND deleted_at IS NULL
		  AND ($2::bigint = 0 OR id > $2::bigint)
		  AND (COALESCE(cardinality($3::bigint[]), 0) = 0 OR NOT (author_id = ANY($3::bigint[])))
		ORDER BY id ASC
		LIMIT $4
	`, postID, cursor, excludedSlice, limit+1)
	if err != nil {
		return nil, fmt.Errorf("query thread replies: %w", err)
	}
	defer replyRows.Close()

	replyIDs := make([]int64, 0, limit+1)
	for replyRows.Next() {
		var rid int64
		if err := replyRows.Scan(&rid); err != nil {
			return nil, fmt.Errorf("scan reply id: %w", err)
		}
		replyIDs = append(replyIDs, rid)
	}
	if err := replyRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate replies: %w", err)
	}

	hasMore := len(replyIDs) > limit
	if hasMore {
		replyIDs = replyIDs[:limit]
	}

	var nextCursor string
	if hasMore && len(replyIDs) > 0 {
		nextCursor = snowflake.FormatID(replyIDs[len(replyIDs)-1])
	}

	// Hydrate ancestors + focal post + direct replies in ONE batch call.
	allIDs := make([]int64, 0, len(ancestorIDs)+1+len(replyIDs))
	allIDs = append(allIDs, ancestorIDs...)
	allIDs = append(allIDs, postID)
	allIDs = append(allIDs, replyIDs...)

	hydrated, err := s.HydratePosts(ctx, allIDs, viewerID)
	if err != nil {
		return nil, fmt.Errorf("hydrate thread: %w", err)
	}

	focalPost := hydrated[postID]
	if focalPost == nil {
		return nil, model.ErrNotFound("Post not found")
	}

	ancestors := make([]*model.Post, 0, len(ancestorIDs))
	for _, aid := range ancestorIDs {
		if p, ok := hydrated[aid]; ok {
			ancestors = append(ancestors, p)
		}
	}

	replies := make([]*model.Post, 0, len(replyIDs))
	for _, rid := range replyIDs {
		if p, ok := hydrated[rid]; ok {
			replies = append(replies, p)
		}
	}

	return &model.ThreadResponse{
		Ancestors:  ancestors,
		Post:       focalPost,
		Replies:    replies,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (s *Service) cacheRawAndInvalidate(ctx context.Context, raw *cachedPost, authorID int64, ref1, ref2 *int64) {
	if s.rdb == nil {
		return
	}
	payload, err := json.Marshal(raw)
	if err != nil {
		return
	}
	pipe := s.rdb.Pipeline()
	pipe.Set(ctx, PostCacheKey(raw.ID), payload, postCacheTTL)
	delKeys := []string{userCacheKey(authorID)}
	if ref1 != nil {
		delKeys = append(delKeys, PostCacheKey(*ref1))
	}
	if ref2 != nil {
		delKeys = append(delKeys, PostCacheKey(*ref2))
	}
	pipe.Del(ctx, delKeys...)
	_, _ = pipe.Exec(ctx)
}
