package tweetypie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
		if pAuthorID != authorID {
			blocked, err := s.isBlockedEitherWayTx(ctx, tx, authorID, pAuthorID)
			if err != nil {
				return nil, fmt.Errorf("check reply block: %w", err)
			}
			if blocked {
				return nil, model.ErrBlocked("Cannot reply to this post due to a block")
			}
			viewerID := authorID
			if err := s.checkAuthorVisibilityTx(ctx, tx, pAuthorID, &viewerID); err != nil {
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
				if err := s.checkAuthorVisibilityTx(ctx, tx, qAuthorID, &viewerID); err != nil {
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
		if qAuthorID != authorID {
			blocked, err := s.isBlockedEitherWayTx(ctx, tx, authorID, qAuthorID)
			if err != nil {
				return nil, fmt.Errorf("check quote block: %w", err)
			}
			if blocked {
				return nil, model.ErrBlocked("Cannot quote this post due to a block")
			}
			viewerID := authorID
			if err := s.checkAuthorVisibilityTx(ctx, tx, qAuthorID, &viewerID); err != nil {
				return nil, err
			}
		}
		quoteOfID = &qid
		quotedAuthorID = qAuthorID
	}

	// Lock referenced parent/quoted posts in strict global posts.id ASC order BEFORE
	// INSERT INTO posts (which acquires FK FOR KEY SHARE locks on users(author_id) and
	// users(in_reply_to_user_id)). This enforces global posts (id ASC) -> users order
	// against DeleteUserAccount and prevents AB-BA deadlocks and orphan replies/quotes.
	if inReplyToPostID != nil || quoteOfID != nil {
		lockPostIDs := make([]int64, 0, 2)
		if inReplyToPostID != nil {
			lockPostIDs = append(lockPostIDs, *inReplyToPostID)
		}
		if quoteOfID != nil && (inReplyToPostID == nil || *quoteOfID != *inReplyToPostID) {
			lockPostIDs = append(lockPostIDs, *quoteOfID)
		}
		slices.Sort(lockPostIDs)

		lockRows, err := tx.Query(ctx, `
			SELECT id, deleted_at
			FROM posts
			WHERE id = ANY($1::bigint[])
			ORDER BY id ASC
			FOR NO KEY UPDATE
		`, lockPostIDs)
		if err != nil {
			return nil, fmt.Errorf("lock referenced posts: %w", err)
		}
		livePosts := make(map[int64]bool, len(lockPostIDs))
		for lockRows.Next() {
			var (
				pid       int64
				deletedAt *time.Time
			)
			if scanErr := lockRows.Scan(&pid, &deletedAt); scanErr != nil {
				lockRows.Close()
				return nil, fmt.Errorf("scan locked referenced post: %w", scanErr)
			}
			livePosts[pid] = deletedAt == nil
		}
		if err := lockRows.Err(); err != nil {
			lockRows.Close()
			return nil, fmt.Errorf("iterate locked referenced posts: %w", err)
		}
		lockRows.Close()

		if inReplyToPostID != nil && !livePosts[*inReplyToPostID] {
			return nil, model.ErrNotFound("Parent post not found")
		}
		if quoteOfID != nil && !livePosts[*quoteOfID] {
			return nil, model.ErrNotFound("Quoted post not found")
		}
	}

	// Resolve @mentions inside tx and lock ALL referenced users rows (authorID,
	// inReplyToUserID, mentionedUserIDs) in strict global users.id ASC FOR KEY SHARE order
	// BEFORE INSERT INTO posts / INSERT INTO post_mentions so FK locks never invert against
	// DeleteUserAccount or Flock (users id ASC FOR UPDATE).
	var candidateMentionIDs []int64
	if len(entities.Mentions) > 0 {
		lowerHandles := make([]string, len(entities.Mentions))
		for i, h := range entities.Mentions {
			lowerHandles[i] = strings.ToLower(h)
		}
		mRows, err := tx.Query(ctx, `
			SELECT id
			FROM users
			WHERE handle_lower = ANY($1::text[])
		`, lowerHandles)
		if err != nil {
			return nil, fmt.Errorf("resolve mentions: %w", err)
		}
		for mRows.Next() {
			var uid int64
			if scanErr := mRows.Scan(&uid); scanErr != nil {
				mRows.Close()
				return nil, fmt.Errorf("scan mentioned user id: %w", scanErr)
			}
			candidateMentionIDs = append(candidateMentionIDs, uid)
		}
		if err := mRows.Err(); err != nil {
			mRows.Close()
			return nil, fmt.Errorf("iterate mentioned user ids: %w", err)
		}
		mRows.Close()
		slices.Sort(candidateMentionIDs)
		candidateMentionIDs = slices.Compact(candidateMentionIDs)
	}

	userLockIDs := make([]int64, 0, 2+len(candidateMentionIDs))
	userLockIDs = append(userLockIDs, authorID)
	if inReplyToUserID != nil {
		userLockIDs = append(userLockIDs, *inReplyToUserID)
	}
	userLockIDs = append(userLockIDs, candidateMentionIDs...)
	slices.Sort(userLockIDs)
	userLockIDs = slices.Compact(userLockIDs)

	userLockRows, err := tx.Query(ctx, `
		SELECT id
		FROM users
		WHERE id = ANY($1::bigint[])
		ORDER BY id ASC
		FOR KEY SHARE
	`, userLockIDs)
	if err != nil {
		return nil, fmt.Errorf("lock referenced users: %w", err)
	}
	lockedUsers := make(map[int64]bool, len(userLockIDs))
	for userLockRows.Next() {
		var uid int64
		if scanErr := userLockRows.Scan(&uid); scanErr != nil {
			userLockRows.Close()
			return nil, fmt.Errorf("scan locked user id: %w", scanErr)
		}
		lockedUsers[uid] = true
	}
	if err := userLockRows.Err(); err != nil {
		userLockRows.Close()
		return nil, fmt.Errorf("iterate locked user ids: %w", err)
	}
	userLockRows.Close()

	if !lockedUsers[authorID] {
		return nil, model.ErrNotFound("Author not found")
	}
	if inReplyToUserID != nil && !lockedUsers[*inReplyToUserID] {
		return nil, model.ErrNotFound("Parent post not found")
	}

	var mentionedUserIDs []int64
	if len(candidateMentionIDs) > 0 {
		mentionedUserIDs = make([]int64, 0, len(candidateMentionIDs))
		for _, uid := range candidateMentionIDs {
			if lockedUsers[uid] {
				mentionedUserIDs = append(mentionedUserIDs, uid)
			}
		}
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

	// Update referenced parent/quoted posts (already locked FOR NO KEY UPDATE in id ASC order above).
	if inReplyToPostID != nil && quoteOfID != nil {
		replyID := *inReplyToPostID
		quoteID := *quoteOfID
		if replyID == quoteID {
			if _, err := tx.Exec(ctx, `
				UPDATE posts
				SET reply_count = reply_count + 1,
				    quote_count = quote_count + 1
				WHERE id = $1 AND deleted_at IS NULL
			`, replyID); err != nil {
				return nil, fmt.Errorf("increment parent reply_count and quote_count: %w", err)
			}
		} else if replyID < quoteID {
			if _, err := tx.Exec(ctx, `
				UPDATE posts SET reply_count = reply_count + 1
				WHERE id = $1 AND deleted_at IS NULL
			`, replyID); err != nil {
				return nil, fmt.Errorf("increment parent reply_count: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE posts SET quote_count = quote_count + 1
				WHERE id = $1 AND deleted_at IS NULL
			`, quoteID); err != nil {
				return nil, fmt.Errorf("increment quoted quote_count: %w", err)
			}
		} else {
			if _, err := tx.Exec(ctx, `
				UPDATE posts SET quote_count = quote_count + 1
				WHERE id = $1 AND deleted_at IS NULL
			`, quoteID); err != nil {
				return nil, fmt.Errorf("increment quoted quote_count: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE posts SET reply_count = reply_count + 1
				WHERE id = $1 AND deleted_at IS NULL
			`, replyID); err != nil {
				return nil, fmt.Errorf("increment parent reply_count: %w", err)
			}
		}
	} else if inReplyToPostID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE posts SET reply_count = reply_count + 1
			WHERE id = $1 AND deleted_at IS NULL
		`, *inReplyToPostID); err != nil {
			return nil, fmt.Errorf("increment parent reply_count: %w", err)
		}
	} else if quoteOfID != nil {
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
			if err := s.checkAuthorVisibilityTx(ctx, tx, targetAuthorID, &viewerID); err != nil {
				return nil, err
			}
		}
		resolvedTargetID = *targetRepostOf
	}

	// Lock the resolved target post row so concurrent DeletePost cannot commit soft-deletion
	// and orphan a newly inserted bare repost. FOR NO KEY UPDATE serializes cleanly against
	// both DeletePost (FOR UPDATE) and concurrent Reposts of the same target post (avoiding
	// FOR SHARE -> UPDATE lock-upgrade deadlocks).
	err = tx.QueryRow(ctx, `
		SELECT author_id
		FROM posts
		WHERE id = $1 AND deleted_at IS NULL
		FOR NO KEY UPDATE
	`, resolvedTargetID).Scan(&targetAuthorID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if targetRepostOf != nil {
				return nil, model.ErrNotFound("Original post not found")
			}
			return nil, model.ErrNotFound("Post not found")
		}
		return nil, fmt.Errorf("lock resolved repost target: %w", err)
	}

	if targetAuthorID != userID {
		blocked, err := s.isBlockedEitherWayTx(ctx, tx, userID, targetAuthorID)
		if err != nil {
			return nil, fmt.Errorf("check repost block: %w", err)
		}
		if blocked {
			return nil, model.ErrBlocked("Cannot repost this post due to a block")
		}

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
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("resolve unrepost target: %w", err)
	}
	if targetRepostOf != nil {
		resolvedTargetID = *targetRepostOf
	}

	// Lock the target post first (targetID < repostID) to preserve global posts id ASC lock order
	// against concurrent DeletePost(targetID) which locks targetID then cascades to bare reposts.
	var lockedTargetID int64
	err = tx.QueryRow(ctx, `
		SELECT id FROM posts WHERE id = $1 FOR NO KEY UPDATE
	`, resolvedTargetID).Scan(&lockedTargetID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("lock unrepost target: %w", err)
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

	// Read immutable parent/target pointers first so we can lock all affected post rows
	// in strict global posts.id ASC order before performing any updates.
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

	// Lock parent/target rows and postID in strict global posts.id ASC order.
	lockPostSet := map[int64]struct{}{postID: {}}
	if inReplyToPostID != nil && *inReplyToPostID > 0 {
		lockPostSet[*inReplyToPostID] = struct{}{}
	}
	if repostOfID != nil && *repostOfID > 0 {
		lockPostSet[*repostOfID] = struct{}{}
	}
	if quoteOfID != nil && *quoteOfID > 0 {
		lockPostSet[*quoteOfID] = struct{}{}
	}
	lockPostIDs := make([]int64, 0, len(lockPostSet))
	for pid := range lockPostSet {
		lockPostIDs = append(lockPostIDs, pid)
	}
	slices.Sort(lockPostIDs)

	lockRows, err := tx.Query(ctx, `
		SELECT id, deleted_at IS NULL AS is_live
		FROM posts
		WHERE id = ANY($1::bigint[])
		ORDER BY id ASC
		FOR UPDATE
	`, lockPostIDs)
	if err != nil {
		return fmt.Errorf("lock posts for delete: %w", err)
	}
	targetLive := false
	for lockRows.Next() {
		var (
			id     int64
			isLive bool
		)
		if scanErr := lockRows.Scan(&id, &isLive); scanErr != nil {
			lockRows.Close()
			return fmt.Errorf("scan locked post for delete: %w", scanErr)
		}
		if id == postID && isLive {
			targetLive = true
		}
	}
	if err := lockRows.Err(); err != nil {
		lockRows.Close()
		return fmt.Errorf("iterate locked posts for delete: %w", err)
	}
	lockRows.Close()

	if !targetLive {
		return model.ErrNotFound("Post not found")
	}

	if _, err := tx.Exec(ctx, `
		UPDATE posts SET deleted_at = NOW() WHERE id = $1
	`, postID); err != nil {
		return fmt.Errorf("soft-delete post: %w", err)
	}

	// Cascade soft-delete to all live bare reposts targeting postID (locked in id ASC order;
	// bare reposts always have id > postID, preserving strict global posts.id ASC lock order).
	type cascadedRepost struct {
		id       int64
		authorID int64
	}
	var cascaded []cascadedRepost
	repostRows, err := tx.Query(ctx, `
		WITH doomed_reposts AS (
			SELECT id
			FROM posts
			WHERE repost_of_id = $1 AND deleted_at IS NULL
			ORDER BY id ASC
			FOR UPDATE
		)
		UPDATE posts p
		SET deleted_at = NOW()
		FROM doomed_reposts dr
		WHERE p.id = dr.id
		RETURNING p.id, p.author_id
	`, postID)
	if err != nil {
		return fmt.Errorf("cascade soft-delete bare reposts: %w", err)
	}
	for repostRows.Next() {
		var cr cascadedRepost
		if scanErr := repostRows.Scan(&cr.id, &cr.authorID); scanErr != nil {
			repostRows.Close()
			return fmt.Errorf("scan cascaded bare repost: %w", scanErr)
		}
		cascaded = append(cascaded, cr)
	}
	if err := repostRows.Err(); err != nil {
		repostRows.Close()
		return fmt.Errorf("iterate cascaded bare reposts: %w", err)
	}
	repostRows.Close()

	// Decrement referenced parent/target post counters sorted by posts.id ASC BEFORE updating users.
	type parentDelta struct {
		replyDec  int
		repostDec int
		quoteDec  int
	}
	parentDeltas := make(map[int64]*parentDelta)
	getParentDelta := func(pid int64) *parentDelta {
		d, ok := parentDeltas[pid]
		if !ok {
			d = &parentDelta{}
			parentDeltas[pid] = d
		}
		return d
	}
	if inReplyToPostID != nil && *inReplyToPostID > 0 {
		getParentDelta(*inReplyToPostID).replyDec++
	}
	if repostOfID != nil && *repostOfID > 0 {
		getParentDelta(*repostOfID).repostDec++
	}
	if quoteOfID != nil && *quoteOfID > 0 {
		getParentDelta(*quoteOfID).quoteDec++
	}
	if len(parentDeltas) > 0 {
		parentIDs := make([]int64, 0, len(parentDeltas))
		for pid := range parentDeltas {
			parentIDs = append(parentIDs, pid)
		}
		slices.Sort(parentIDs)
		for _, pid := range parentIDs {
			d := parentDeltas[pid]
			if _, err := tx.Exec(ctx, `
				UPDATE posts
				SET reply_count  = GREATEST(reply_count - $2, 0),
				    repost_count = GREATEST(repost_count - $3, 0),
				    quote_count  = GREATEST(quote_count - $4, 0)
				WHERE id = $1
			`, pid, d.replyDec, d.repostDec, d.quoteDec); err != nil {
				return fmt.Errorf("decrement parent post counters: %w", err)
			}
		}
	}

	// Decrement users.post_count for the post author AND all cascaded bare-repost authors
	// in strict users.id ASC order (locking each affected user row once).
	userDecs := map[int64]int{authorID: 1}
	for _, cr := range cascaded {
		userDecs[cr.authorID]++
	}
	userIDs := make([]int64, 0, len(userDecs))
	for uid := range userDecs {
		userIDs = append(userIDs, uid)
	}
	slices.Sort(userIDs)
	for _, uid := range userIDs {
		if _, err := tx.Exec(ctx, `
			UPDATE users SET post_count = GREATEST(post_count - $2, 0) WHERE id = $1
		`, uid, userDecs[uid]); err != nil {
			return fmt.Errorf("decrement user post_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete post tx: %w", err)
	}

	if s.rdb != nil {
		delKeys := make([]string, 0, 2+len(parentDeltas)+len(cascaded)+len(userIDs))
		delKeys = append(delKeys, PostCacheKey(postID))
		for pid := range parentDeltas {
			delKeys = append(delKeys, PostCacheKey(pid))
		}
		for _, cr := range cascaded {
			delKeys = append(delKeys, PostCacheKey(cr.id))
		}
		for _, uid := range userIDs {
			delKeys = append(delKeys, userCacheKey(uid))
		}
		const delChunk = 500
		if len(delKeys) <= delChunk {
			_ = s.rdb.Del(ctx, delKeys...).Err()
		} else {
			pipe := s.rdb.Pipeline()
			for i := 0; i < len(delKeys); i += delChunk {
				end := min(i+delChunk, len(delKeys))
				pipe.Del(ctx, delKeys[i:end]...)
			}
			_, _ = pipe.Exec(ctx)
		}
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
		for _, cr := range cascaded {
			target := postID
			postHook.OnPostDeleted(ctx, &model.Post{
				ID:             cr.id,
				AuthorID:       cr.authorID,
				ConversationID: cr.id,
				RepostOfID:     &target,
			})
		}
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
