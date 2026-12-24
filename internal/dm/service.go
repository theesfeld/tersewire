package dm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/rivo/uniseg"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

const (
	// MaxMessageGraphemes is the maximum allowed length of a single direct message body.
	MaxMessageGraphemes = 1000

	// EventDMMessage is the live SSE event type emitted to sse:user:{peerID} on new DMs.
	EventDMMessage model.TimelineEventType = "dm_message"

	defaultConversationsLimit = 30
	maxConversationsLimit     = 100
	defaultMessagesLimit      = 50
	maxMessagesLimit          = 100

	pgForeignKeyViolation = "23503"
)

// UserBatcher resolves user profiles in bulk without circular imports with gizmoduck.
type UserBatcher interface {
	BatchGetByIDs(ctx context.Context, ids []int64) (map[int64]*model.User, error)
}

// GraphChecker checks bidirectional blocks and follow relationships without circular imports with flock.
type GraphChecker interface {
	IsBlockedEitherWay(ctx context.Context, a, b int64) (bool, error)
	IsFollowing(ctx context.Context, sourceID, targetID int64) (bool, error)
}

// Service manages private 1:1 direct message conversations, messages, read cursors,
// and live Redis Pub/Sub SSE delivery.
type Service struct {
	db    *pgxpool.Pool
	rdb   *redis.Client
	sf    *snowflake.Generator
	users UserBatcher
	graph GraphChecker
}

// New constructs a Direct Messages Service backed by PostgreSQL, Redis Pub/Sub, and Snowflake IDs.
func New(
	db *pgxpool.Pool,
	rdb *redis.Client,
	sf *snowflake.Generator,
	users UserBatcher,
	graph GraphChecker,
) *Service {
	return &Service{
		db:    db,
		rdb:   rdb,
		sf:    sf,
		users: users,
		graph: graph,
	}
}

// GetOrCreateConversation opens an existing 1:1 conversation between userID and targetID,
// or creates a new one after enforcing self-DM, bidirectional block, and recipient dm_policy rules.
func (s *Service) GetOrCreateConversation(ctx context.Context, userID, targetID int64) (*model.DMConversation, error) {
	if userID <= 0 || targetID <= 0 {
		return nil, model.ErrValidation("Valid user IDs are required")
	}
	if userID == targetID {
		return nil, model.ErrValidation("You cannot start a direct message conversation with yourself")
	}

	blocked, err := s.isBlockedEitherWay(ctx, userID, targetID)
	if err != nil {
		return nil, fmt.Errorf("check block status: %w", err)
	}
	if blocked {
		return nil, model.ErrBlocked("You cannot message this account")
	}

	userA, userB := orderPair(userID, targetID)

	// Return existing conversation immediately (respecting existing threads).
	if existing, found, err := s.fetchConversationByPair(ctx, userID, userA, userB); err != nil {
		return nil, err
	} else if found {
		return existing, nil
	}

	// Verify target exists, is not suspended, and check target's dm_policy before creating a new thread.
	var dmPolicy string
	var suspendedAt *time.Time
	err = s.db.QueryRow(ctx, `
		SELECT dm_policy, suspended_at
		FROM users
		WHERE id = $1
	`, targetID).Scan(&dmPolicy, &suspendedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("load target dm_policy: %w", err)
	}
	if suspendedAt != nil {
		return nil, model.ErrDMDisabled("This account does not accept direct messages")
	}

	switch dmPolicy {
	case model.DMPolicyNobody:
		return nil, model.ErrDMDisabled("This account does not accept direct messages")
	case model.DMPolicyFollowing:
		following, followErr := s.isFollowing(ctx, targetID, userID)
		if followErr != nil {
			return nil, fmt.Errorf("check target follow relationship: %w", followErr)
		}
		if !following {
			return nil, model.ErrDMDisabled("This account only accepts messages from people they follow")
		}
	case model.DMPolicyEveryone, "":
		// Permitted for all unblocked accounts.
	default:
		return nil, model.ErrDMDisabled("This account does not accept direct messages")
	}

	convID, err := s.sf.NextID()
	if err != nil {
		return nil, fmt.Errorf("generate conversation snowflake id: %w", err)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create dm conversation tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Enforce global PostgreSQL lock DAG: Tier 5 (users id ASC) -> Tier 6 (dm_conversations).
	if err := lockUserPairKeyShare(ctx, tx, userA, userB); err != nil {
		return nil, err
	}

	var conv model.DMConversation
	err = tx.QueryRow(ctx, `
		INSERT INTO dm_conversations (id, user_a_id, user_b_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (user_a_id, user_b_id) DO NOTHING
		RETURNING id, user_a_id, user_b_id, last_message_id, last_message_at, created_at
	`, convID, userA, userB).Scan(
		&conv.ID,
		&conv.UserAID,
		&conv.UserBID,
		&conv.LastMessageID,
		&conv.LastMessageAt,
		&conv.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			_ = tx.Rollback(ctx)
			// Concurrent creation race: load the winning row.
			existing, found, fetchErr := s.fetchConversationByPair(ctx, userID, userA, userB)
			if fetchErr != nil {
				return nil, fetchErr
			}
			if found {
				return existing, nil
			}
			return nil, fmt.Errorf("conversation vanished after conflict")
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgForeignKeyViolation {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("insert dm conversation: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create dm conversation tx: %w", err)
	}

	if err := s.hydrateSingleConversation(ctx, userID, &conv); err != nil {
		return nil, err
	}
	return &conv, nil
}

// SendMessage validates and persists a 1:1 direct message, advances the conversation's
// last-message metadata and sender's read cursor atomically, and publishes a live SSE event
// to Redis Pub/Sub channel sse:user:{peerID}.
func (s *Service) SendMessage(ctx context.Context, senderID, convID int64, body string) (*model.DMMessage, error) {
	if senderID <= 0 || convID <= 0 {
		return nil, model.ErrValidation("Valid sender and conversation IDs are required")
	}

	trimmed, err := validateMessageBody(body)
	if err != nil {
		return nil, err
	}

	var userA, userB int64
	err = s.db.QueryRow(ctx, `
		SELECT user_a_id, user_b_id
		FROM dm_conversations
		WHERE id = $1
	`, convID).Scan(&userA, &userB)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("Conversation not found")
		}
		return nil, fmt.Errorf("load conversation participants: %w", err)
	}

	var peerID int64
	var isUserA bool
	switch senderID {
	case userA:
		peerID = userB
		isUserA = true
	case userB:
		peerID = userA
		isUserA = false
	default:
		return nil, model.ErrForbidden("You are not a participant in this conversation")
	}

	blocked, err := s.isBlockedEitherWay(ctx, senderID, peerID)
	if err != nil {
		return nil, fmt.Errorf("check block status: %w", err)
	}
	if blocked {
		return nil, model.ErrBlocked("You cannot message this account")
	}

	msgID, err := s.sf.NextID()
	if err != nil {
		return nil, fmt.Errorf("generate message snowflake id: %w", err)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin send message tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Enforce global PostgreSQL lock DAG: Tier 5 (users id ASC) -> Tier 6 (dm_conversations -> dm_messages).
	// Pre-locking sorted participants FOR KEY SHARE before touching dm_conversations/dm_messages
	// prevents dm_messages_conversation_id_fkey from locking dm_conversations before users(sender_id),
	// which would otherwise invert DeleteUserAccount (users FOR UPDATE -> cascade dm_conversations).
	loUser, hiUser := orderPair(senderID, peerID)
	rows, err := tx.Query(ctx, `
		SELECT id, suspended_at
		FROM users
		WHERE id = ANY($1::bigint[])
		ORDER BY id ASC
		FOR KEY SHARE
	`, []int64{loUser, hiUser})
	if err != nil {
		return nil, fmt.Errorf("lock dm participants: %w", err)
	}
	var (
		peerFound         bool
		peerSuspendedAt   *time.Time
		senderFound       bool
		senderSuspendedAt *time.Time
	)
	for rows.Next() {
		var uid int64
		var suspendedAt *time.Time
		if scanErr := rows.Scan(&uid, &suspendedAt); scanErr != nil {
			rows.Close()
			return nil, fmt.Errorf("scan locked dm participant: %w", scanErr)
		}
		if uid == peerID {
			peerFound = true
			peerSuspendedAt = suspendedAt
		}
		if uid == senderID {
			senderFound = true
			senderSuspendedAt = suspendedAt
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate locked dm participants: %w", err)
	}
	if !peerFound || peerSuspendedAt != nil {
		return nil, model.ErrDMDisabled("Cannot send direct messages to this account")
	}
	if !senderFound || senderSuspendedAt != nil {
		return nil, model.ErrForbidden("Account is suspended")
	}

	// Lock the conversation row (Tier 6) after users (Tier 5) and before inserting into dm_messages.
	var lockedConvID int64
	err = tx.QueryRow(ctx, `
		SELECT id
		FROM dm_conversations
		WHERE id = $1
		FOR NO KEY UPDATE
	`, convID).Scan(&lockedConvID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("Conversation not found")
		}
		return nil, fmt.Errorf("lock dm conversation: %w", err)
	}

	var createdAt time.Time
	err = tx.QueryRow(ctx, `
		INSERT INTO dm_messages (id, conversation_id, sender_id, body)
		VALUES ($1, $2, $3, $4)
		RETURNING created_at
	`, msgID, convID, senderID, trimmed).Scan(&createdAt)
	if err != nil {
		return nil, fmt.Errorf("insert dm message: %w", err)
	}

	var updateQuery string
	if isUserA {
		updateQuery = `
			UPDATE dm_conversations
			SET last_message_id = CASE
			        WHEN last_message_id IS NULL OR $2 > last_message_id THEN $2
			        ELSE last_message_id
			    END,
			    last_message_at = GREATEST(last_message_at, $3),
			    user_a_last_read_id = GREATEST(user_a_last_read_id, $2)
			WHERE id = $1
		`
	} else {
		updateQuery = `
			UPDATE dm_conversations
			SET last_message_id = CASE
			        WHEN last_message_id IS NULL OR $2 > last_message_id THEN $2
			        ELSE last_message_id
			    END,
			    last_message_at = GREATEST(last_message_at, $3),
			    user_b_last_read_id = GREATEST(user_b_last_read_id, $2)
			WHERE id = $1
		`
	}
	if _, err := tx.Exec(ctx, updateQuery, convID, msgID, createdAt); err != nil {
		return nil, fmt.Errorf("update dm conversation metadata: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit send message tx: %w", err)
	}

	msg := model.DMMessage{
		ID:             msgID,
		ConversationID: convID,
		SenderID:       senderID,
		Body:           trimmed,
		CreatedAt:      createdAt,
	}

	// Best-effort live SSE broadcast to the recipient's personal channel.
	if s.rdb != nil {
		ev := model.TimelineEvent{
			Type:     EventDMMessage,
			PostID:   model.Int64Ptr(msg.ID),
			AuthorID: model.Int64Ptr(senderID),
		}
		if payload, marshalErr := json.Marshal(ev); marshalErr == nil {
			channel := fmt.Sprintf("sse:user:%d", peerID)
			_ = s.rdb.Publish(ctx, channel, payload).Err()
		}
	}

	if s.users != nil {
		userMap, batchErr := s.users.BatchGetByIDs(ctx, []int64{senderID})
		if batchErr != nil {
			return nil, fmt.Errorf("hydrate dm sender: %w", batchErr)
		}
		if u := userMap[senderID]; u != nil {
			msg.Sender = u.PublicCopy()
		}
	}

	return &msg, nil
}

// ListConversations returns userID's DM conversations ordered reverse-chronologically by
// last_message_at DESC, batch-hydrating peer profiles, last messages, and exact unread counts
// with zero N+1 queries.
func (s *Service) ListConversations(ctx context.Context, userID int64, limit int) ([]model.DMConversation, error) {
	if userID <= 0 {
		return nil, model.ErrValidation("Valid user ID is required")
	}
	if limit <= 0 {
		limit = defaultConversationsLimit
	}
	if limit > maxConversationsLimit {
		limit = maxConversationsLimit
	}

	rows, err := s.db.Query(ctx, `
		SELECT
			c.id,
			c.user_a_id,
			c.user_b_id,
			c.last_message_id,
			c.last_message_at,
			c.created_at,
			COALESCE((
				SELECT COUNT(*)::int
				FROM dm_messages m
				WHERE m.conversation_id = c.id
				  AND m.sender_id <> $1
				  AND m.id > CASE
				      WHEN c.user_a_id = $1 THEN c.user_a_last_read_id
				      ELSE c.user_b_last_read_id
				  END
			), 0) AS unread_count,
			lm.id,
			lm.conversation_id,
			lm.sender_id,
			lm.body,
			lm.created_at
		FROM dm_conversations c
		LEFT JOIN dm_messages lm ON lm.id = c.last_message_id
		WHERE c.user_a_id = $1 OR c.user_b_id = $1
		ORDER BY c.last_message_at DESC, c.id DESC
		LIMIT $2
	`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list dm conversations: %w", err)
	}
	defer rows.Close()

	convs := make([]model.DMConversation, 0)
	userIDSet := make(map[int64]struct{})
	userIDs := make([]int64, 0)

	addUserID := func(id int64) {
		if _, ok := userIDSet[id]; !ok {
			userIDSet[id] = struct{}{}
			userIDs = append(userIDs, id)
		}
	}

	for rows.Next() {
		var c model.DMConversation
		var lmID, lmConvID, lmSenderID *int64
		var lmBody *string
		var lmCreatedAt *time.Time

		if err := rows.Scan(
			&c.ID,
			&c.UserAID,
			&c.UserBID,
			&c.LastMessageID,
			&c.LastMessageAt,
			&c.CreatedAt,
			&c.UnreadCount,
			&lmID,
			&lmConvID,
			&lmSenderID,
			&lmBody,
			&lmCreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan dm conversation: %w", err)
		}

		peerID := peerIDFor(userID, c.UserAID, c.UserBID)
		addUserID(peerID)

		if lmID != nil && lmConvID != nil && lmSenderID != nil && lmBody != nil && lmCreatedAt != nil {
			c.LastMessage = &model.DMMessage{
				ID:             *lmID,
				ConversationID: *lmConvID,
				SenderID:       *lmSenderID,
				Body:           *lmBody,
				CreatedAt:      *lmCreatedAt,
			}
			addUserID(*lmSenderID)
		}

		convs = append(convs, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dm conversations: %w", err)
	}

	if len(convs) == 0 || s.users == nil || len(userIDs) == 0 {
		return convs, nil
	}

	userMap, err := s.users.BatchGetByIDs(ctx, userIDs)
	if err != nil {
		return nil, fmt.Errorf("batch hydrate dm conversation users: %w", err)
	}

	for i := range convs {
		peerID := peerIDFor(userID, convs[i].UserAID, convs[i].UserBID)
		if u := userMap[peerID]; u != nil {
			convs[i].OtherUser = u.PublicCopy()
		}
		if convs[i].LastMessage != nil {
			if u := userMap[convs[i].LastMessage.SenderID]; u != nil {
				convs[i].LastMessage.Sender = u.PublicCopy()
			}
		}
	}

	return convs, nil
}

// ListMessages returns cursor-paginated messages for convID after verifying userID is a participant.
// Messages are returned in reverse-chronological Snowflake order (id DESC) with cursor paginating
// into older messages (id < cursor), matching CursorPage conventions across Tersewire.
func (s *Service) ListMessages(ctx context.Context, userID, convID int64, cursor int64, limit int) (*model.CursorPage[model.DMMessage], error) {
	if userID <= 0 || convID <= 0 {
		return nil, model.ErrValidation("Valid user and conversation IDs are required")
	}
	if limit <= 0 {
		limit = defaultMessagesLimit
	}
	if limit > maxMessagesLimit {
		limit = maxMessagesLimit
	}

	var userA, userB int64
	err := s.db.QueryRow(ctx, `
		SELECT user_a_id, user_b_id
		FROM dm_conversations
		WHERE id = $1
	`, convID).Scan(&userA, &userB)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("Conversation not found")
		}
		return nil, fmt.Errorf("verify conversation participant: %w", err)
	}
	if userID != userA && userID != userB {
		return nil, model.ErrForbidden("You are not a participant in this conversation")
	}

	var rows pgx.Rows
	if cursor > 0 {
		rows, err = s.db.Query(ctx, `
			SELECT id, conversation_id, sender_id, body, created_at
			FROM dm_messages
			WHERE conversation_id = $1 AND id < $2
			ORDER BY id DESC
			LIMIT $3
		`, convID, cursor, limit+1)
	} else {
		rows, err = s.db.Query(ctx, `
			SELECT id, conversation_id, sender_id, body, created_at
			FROM dm_messages
			WHERE conversation_id = $1
			ORDER BY id DESC
			LIMIT $2
		`, convID, limit+1)
	}
	if err != nil {
		return nil, fmt.Errorf("list dm messages: %w", err)
	}
	defer rows.Close()

	items := make([]model.DMMessage, 0, limit+1)
	for rows.Next() {
		var m model.DMMessage
		if scanErr := rows.Scan(&m.ID, &m.ConversationID, &m.SenderID, &m.Body, &m.CreatedAt); scanErr != nil {
			return nil, fmt.Errorf("scan dm message: %w", scanErr)
		}
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dm messages: %w", err)
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}

	var nextCursor string
	if hasMore && len(items) > 0 {
		nextCursor = snowflake.FormatID(items[len(items)-1].ID)
	}

	if len(items) > 0 && s.users != nil {
		senderSet := make(map[int64]struct{}, 2)
		senderIDs := make([]int64, 0, 2)
		for _, m := range items {
			if _, ok := senderSet[m.SenderID]; !ok {
				senderSet[m.SenderID] = struct{}{}
				senderIDs = append(senderIDs, m.SenderID)
			}
		}
		userMap, batchErr := s.users.BatchGetByIDs(ctx, senderIDs)
		if batchErr != nil {
			return nil, fmt.Errorf("batch hydrate dm message senders: %w", batchErr)
		}
		for i := range items {
			if u := userMap[items[i].SenderID]; u != nil {
				items[i].Sender = u.PublicCopy()
			}
		}
	}

	return &model.CursorPage[model.DMMessage]{
		Items:      items,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

// MarkRead monotonically advances userID's last-read message cursor in convID.
// Passing lastMsgID == 0 marks up to the conversation's current last_message_id.
func (s *Service) MarkRead(ctx context.Context, userID, convID int64, lastMsgID int64) error {
	if userID <= 0 || convID <= 0 {
		return model.ErrValidation("Valid user and conversation IDs are required")
	}
	if lastMsgID < 0 {
		return model.ErrValidation("last_message_id must be non-negative")
	}

	var userA, userB int64
	var currentLastMsgID *int64
	err := s.db.QueryRow(ctx, `
		SELECT user_a_id, user_b_id, last_message_id
		FROM dm_conversations
		WHERE id = $1
	`, convID).Scan(&userA, &userB, &currentLastMsgID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Conversation not found")
		}
		return fmt.Errorf("load conversation for mark read: %w", err)
	}

	var isUserA bool
	switch userID {
	case userA:
		isUserA = true
	case userB:
		isUserA = false
	default:
		return model.ErrForbidden("You are not a participant in this conversation")
	}

	targetID := lastMsgID
	if targetID == 0 {
		if currentLastMsgID == nil {
			return nil
		}
		targetID = *currentLastMsgID
	}

	var query string
	if isUserA {
		query = `
			UPDATE dm_conversations
			SET user_a_last_read_id = GREATEST(user_a_last_read_id, $2)
			WHERE id = $1
		`
	} else {
		query = `
			UPDATE dm_conversations
			SET user_b_last_read_id = GREATEST(user_b_last_read_id, $2)
			WHERE id = $1
		`
	}
	if _, err := s.db.Exec(ctx, query, convID, targetID); err != nil {
		return fmt.Errorf("advance dm read cursor: %w", err)
	}
	return nil
}

// TotalUnreadCount returns the total number of unread peer messages across all of userID's
// direct message conversations.
func (s *Service) TotalUnreadCount(ctx context.Context, userID int64) (int64, error) {
	if userID <= 0 {
		return 0, model.ErrValidation("Valid user ID is required")
	}

	var count int64
	err := s.db.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM dm_messages m
		JOIN dm_conversations c ON c.id = m.conversation_id
		WHERE (c.user_a_id = $1 OR c.user_b_id = $1)
		  AND m.sender_id <> $1
		  AND m.id > CASE
		      WHEN c.user_a_id = $1 THEN c.user_a_last_read_id
		      ELSE c.user_b_last_read_id
		  END
	`, userID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count total unread dm messages: %w", err)
	}
	return count, nil
}

func (s *Service) fetchConversationByPair(ctx context.Context, viewerID, userA, userB int64) (*model.DMConversation, bool, error) {
	var c model.DMConversation
	var lmID, lmConvID, lmSenderID *int64
	var lmBody *string
	var lmCreatedAt *time.Time

	err := s.db.QueryRow(ctx, `
		SELECT
			c.id,
			c.user_a_id,
			c.user_b_id,
			c.last_message_id,
			c.last_message_at,
			c.created_at,
			COALESCE((
				SELECT COUNT(*)::int
				FROM dm_messages m
				WHERE m.conversation_id = c.id
				  AND m.sender_id <> $1
				  AND m.id > CASE
				      WHEN c.user_a_id = $1 THEN c.user_a_last_read_id
				      ELSE c.user_b_last_read_id
				  END
			), 0) AS unread_count,
			lm.id,
			lm.conversation_id,
			lm.sender_id,
			lm.body,
			lm.created_at
		FROM dm_conversations c
		LEFT JOIN dm_messages lm ON lm.id = c.last_message_id
		WHERE c.user_a_id = $2 AND c.user_b_id = $3
	`, viewerID, userA, userB).Scan(
		&c.ID,
		&c.UserAID,
		&c.UserBID,
		&c.LastMessageID,
		&c.LastMessageAt,
		&c.CreatedAt,
		&c.UnreadCount,
		&lmID,
		&lmConvID,
		&lmSenderID,
		&lmBody,
		&lmCreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("lookup existing dm conversation: %w", err)
	}

	if lmID != nil && lmConvID != nil && lmSenderID != nil && lmBody != nil && lmCreatedAt != nil {
		c.LastMessage = &model.DMMessage{
			ID:             *lmID,
			ConversationID: *lmConvID,
			SenderID:       *lmSenderID,
			Body:           *lmBody,
			CreatedAt:      *lmCreatedAt,
		}
	}

	if err := s.hydrateSingleConversation(ctx, viewerID, &c); err != nil {
		return nil, false, err
	}
	return &c, true, nil
}

func (s *Service) hydrateSingleConversation(ctx context.Context, viewerID int64, c *model.DMConversation) error {
	if s.users == nil {
		return nil
	}
	peerID := peerIDFor(viewerID, c.UserAID, c.UserBID)
	ids := []int64{peerID}
	if c.LastMessage != nil && c.LastMessage.SenderID != peerID {
		ids = append(ids, c.LastMessage.SenderID)
	}
	userMap, err := s.users.BatchGetByIDs(ctx, ids)
	if err != nil {
		return fmt.Errorf("hydrate dm conversation users: %w", err)
	}
	if u := userMap[peerID]; u != nil {
		c.OtherUser = u.PublicCopy()
	}
	if c.LastMessage != nil {
		if u := userMap[c.LastMessage.SenderID]; u != nil {
			c.LastMessage.Sender = u.PublicCopy()
		}
	}
	return nil
}

func (s *Service) isBlockedEitherWay(ctx context.Context, a, b int64) (bool, error) {
	if s.graph != nil {
		return s.graph.IsBlockedEitherWay(ctx, a, b)
	}
	var blocked bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM flock_edges
			WHERE edge_type = 'BLOCK'
			  AND state = 1
			  AND (
			      (source_id = $1 AND destination_id = $2)
			      OR (source_id = $2 AND destination_id = $1)
			  )
		)
	`, a, b).Scan(&blocked)
	return blocked, err
}

func (s *Service) isFollowing(ctx context.Context, sourceID, targetID int64) (bool, error) {
	if s.graph != nil {
		return s.graph.IsFollowing(ctx, sourceID, targetID)
	}
	var following bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM flock_edges
			WHERE source_id = $1
			  AND destination_id = $2
			  AND edge_type = 'FOLLOW'
			  AND state = 1
		)
	`, sourceID, targetID).Scan(&following)
	return following, err
}

func validateMessageBody(body string) (string, error) {
	trimmed := strings.TrimSpace(body)
	if !utf8.ValidString(trimmed) || strings.ContainsRune(trimmed, 0) {
		return "", model.ErrValidation("Message contains invalid UTF-8 characters")
	}
	graphemes := uniseg.GraphemeClusterCount(trimmed)
	if graphemes == 0 {
		return "", model.ErrValidation("Message cannot be empty")
	}
	if graphemes > MaxMessageGraphemes || utf8.RuneCountInString(trimmed) > MaxMessageGraphemes {
		return "", model.ErrValidation(fmt.Sprintf("Message exceeds maximum length of %d characters", MaxMessageGraphemes))
	}
	return trimmed, nil
}

func orderPair(a, b int64) (int64, int64) {
	if a < b {
		return a, b
	}
	return b, a
}

func peerIDFor(viewerID, userA, userB int64) int64 {
	if viewerID == userA {
		return userB
	}
	return userA
}

// lockUserPairKeyShare locks two distinct user rows in ascending ID order with FOR KEY SHARE
// so FK triggers never acquire user locks in descending order or after Tier 6 tables.
func lockUserPairKeyShare(ctx context.Context, tx pgx.Tx, userA, userB int64) error {
	lo, hi := orderPair(userA, userB)
	rows, err := tx.Query(ctx, `
		SELECT id
		FROM users
		WHERE id = ANY($1::bigint[])
		ORDER BY id ASC
		FOR KEY SHARE
	`, []int64{lo, hi})
	if err != nil {
		return fmt.Errorf("lock dm users: %w", err)
	}
	count := 0
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			rows.Close()
			return fmt.Errorf("scan locked dm user: %w", scanErr)
		}
		count++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate locked dm users: %w", err)
	}
	if count < 2 {
		return model.ErrNotFound("User not found")
	}
	return nil
}
