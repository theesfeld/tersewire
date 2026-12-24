package power

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	maxListNameLen = 50
	maxListDescLen = 160
)

// CreateList creates a new curated chronological list owned by ownerID.
func (s *Service) CreateList(ctx context.Context, ownerID int64, name, description string, isPrivate bool) (*model.UserList, error) {
	name, description, err := validateListFields(name, description)
	if err != nil {
		return nil, err
	}

	id, err := s.nextID()
	if err != nil {
		return nil, fmt.Errorf("generate list id: %w", err)
	}

	var l model.UserList
	err = s.db.QueryRow(ctx, `
		INSERT INTO lists (id, owner_id, name, description, is_private)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, owner_id, name, description, is_private, member_count, created_at
	`, id, ownerID, name, description, isPrivate).Scan(
		&l.ID, &l.OwnerID, &l.Name, &l.Description, &l.IsPrivate, &l.MemberCount, &l.CreatedAt,
	)
	if err != nil {
		if isPgErrCode(err, pgForeignKeyViolation) {
			return nil, model.ErrNotFound("Owner user not found")
		}
		return nil, fmt.Errorf("create list: %w", err)
	}
	return &l, nil
}

// UpdateList updates a list's metadata and privacy flag. Only the list owner may update it.
// Making a list private removes any other users' pins on that list.
func (s *Service) UpdateList(ctx context.Context, ownerID, listID int64, name, description string, isPrivate bool) (*model.UserList, error) {
	name, description, err := validateListFields(name, description)
	if err != nil {
		return nil, err
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin update list tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var dbOwnerID int64
	err = tx.QueryRow(ctx, `SELECT owner_id FROM lists WHERE id = $1`, listID).Scan(&dbOwnerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("List not found")
		}
		return nil, fmt.Errorf("lookup list for update: %w", err)
	}
	if dbOwnerID != ownerID {
		return nil, model.ErrForbidden("Only the list owner can update this list")
	}

	var l model.UserList
	err = tx.QueryRow(ctx, `
		UPDATE lists
		SET name        = $1,
		    description = $2,
		    is_private  = $3
		WHERE id = $4
		RETURNING id, owner_id, name, description, is_private, member_count, created_at
	`, name, description, isPrivate, listID).Scan(
		&l.ID, &l.OwnerID, &l.Name, &l.Description, &l.IsPrivate, &l.MemberCount, &l.CreatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("update list: %w", err)
	}

	if isPrivate {
		if _, err := tx.Exec(ctx, `
			DELETE FROM user_pinned_lists
			WHERE list_id = $1 AND user_id <> $2
		`, listID, ownerID); err != nil {
			return nil, fmt.Errorf("prune non-owner pins on private list: %w", err)
		}
	}

	var pinned bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM user_pinned_lists WHERE user_id = $1 AND list_id = $2
		)
	`, ownerID, listID).Scan(&pinned)
	if err != nil {
		return nil, fmt.Errorf("check list pinned state: %w", err)
	}
	l.IsPinned = pinned

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit update list tx: %w", err)
	}
	return &l, nil
}

// DeleteList deletes a list owned by ownerID.
func (s *Service) DeleteList(ctx context.Context, ownerID, listID int64) error {
	var dbOwnerID int64
	err := s.db.QueryRow(ctx, `SELECT owner_id FROM lists WHERE id = $1`, listID).Scan(&dbOwnerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("List not found")
		}
		return fmt.Errorf("lookup list for delete: %w", err)
	}
	if dbOwnerID != ownerID {
		return model.ErrForbidden("Only the list owner can delete this list")
	}

	_, err = s.db.Exec(ctx, `DELETE FROM lists WHERE id = $1 AND owner_id = $2`, listID, ownerID)
	if err != nil {
		return fmt.Errorf("delete list: %w", err)
	}
	return nil
}

// GetList retrieves a list by ID, enforcing is_private owner-only visibility and annotating IsPinned for viewerID.
func (s *Service) GetList(ctx context.Context, listID int64, viewerID *int64) (*model.UserList, error) {
	var vID int64
	if viewerID != nil {
		vID = *viewerID
	}

	var l model.UserList
	err := s.db.QueryRow(ctx, `
		SELECT l.id, l.owner_id, l.name, l.description, l.is_private, l.member_count,
		       (upl.list_id IS NOT NULL) AS is_pinned,
		       l.created_at
		FROM lists l
		LEFT JOIN user_pinned_lists upl
		       ON upl.list_id = l.id AND upl.user_id = $2 AND $2 > 0
		WHERE l.id = $1
	`, listID, vID).Scan(
		&l.ID, &l.OwnerID, &l.Name, &l.Description, &l.IsPrivate, &l.MemberCount, &l.IsPinned, &l.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("List not found")
		}
		return nil, fmt.Errorf("get list: %w", err)
	}

	if l.IsPrivate && (viewerID == nil || *viewerID != l.OwnerID) {
		return nil, model.ErrForbidden("This list is private")
	}
	return &l, nil
}

// ListUserLists returns lists owned by ownerID visible to viewerID, annotated with IsPinned for viewerID.
func (s *Service) ListUserLists(ctx context.Context, ownerID int64, viewerID *int64) ([]model.UserList, error) {
	var vID int64
	includePrivate := false
	if viewerID != nil {
		vID = *viewerID
		includePrivate = (*viewerID == ownerID)
	}

	rows, err := s.db.Query(ctx, `
		SELECT l.id, l.owner_id, l.name, l.description, l.is_private, l.member_count,
		       (upl.list_id IS NOT NULL) AS is_pinned,
		       l.created_at
		FROM lists l
		LEFT JOIN user_pinned_lists upl
		       ON upl.list_id = l.id AND upl.user_id = $2 AND $2 > 0
		WHERE l.owner_id = $1
		  AND ($3::boolean OR l.is_private = FALSE)
		ORDER BY l.id DESC
	`, ownerID, vID, includePrivate)
	if err != nil {
		return nil, fmt.Errorf("list user lists: %w", err)
	}
	defer rows.Close()

	lists := make([]model.UserList, 0)
	for rows.Next() {
		var l model.UserList
		if err := rows.Scan(
			&l.ID, &l.OwnerID, &l.Name, &l.Description, &l.IsPrivate, &l.MemberCount, &l.IsPinned, &l.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan user list: %w", err)
		}
		lists = append(lists, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate user lists: %w", err)
	}
	return lists, nil
}

// AddListMember idempotently adds targetUserID to listID and atomically increments lists.member_count.
func (s *Service) AddListMember(ctx context.Context, ownerID, listID, targetUserID int64) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin add list member tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var dbOwnerID int64
	err = tx.QueryRow(ctx, `SELECT owner_id FROM lists WHERE id = $1 FOR UPDATE`, listID).Scan(&dbOwnerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("List not found")
		}
		return fmt.Errorf("lookup list for add member: %w", err)
	}
	if dbOwnerID != ownerID {
		return model.ErrForbidden("Only the list owner can add members")
	}

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, targetUserID).Scan(&exists); err != nil {
		return fmt.Errorf("check target user exists: %w", err)
	}
	if !exists {
		return model.ErrNotFound("Target user not found")
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO list_members (list_id, user_id)
		VALUES ($1, $2)
		ON CONFLICT (list_id, user_id) DO NOTHING
	`, listID, targetUserID)
	if err != nil {
		return fmt.Errorf("insert list member: %w", err)
	}

	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE lists SET member_count = member_count + 1 WHERE id = $1
		`, listID); err != nil {
			return fmt.Errorf("increment list member_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit add list member tx: %w", err)
	}
	return nil
}

// RemoveListMember idempotently removes targetUserID from listID and atomically decrements lists.member_count.
func (s *Service) RemoveListMember(ctx context.Context, ownerID, listID, targetUserID int64) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin remove list member tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var dbOwnerID int64
	err = tx.QueryRow(ctx, `SELECT owner_id FROM lists WHERE id = $1 FOR UPDATE`, listID).Scan(&dbOwnerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("List not found")
		}
		return fmt.Errorf("lookup list for remove member: %w", err)
	}
	if dbOwnerID != ownerID {
		return model.ErrForbidden("Only the list owner can remove members")
	}

	tag, err := tx.Exec(ctx, `
		DELETE FROM list_members
		WHERE list_id = $1 AND user_id = $2
	`, listID, targetUserID)
	if err != nil {
		return fmt.Errorf("delete list member: %w", err)
	}

	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE lists SET member_count = GREATEST(member_count - 1, 0) WHERE id = $1
		`, listID); err != nil {
			return fmt.Errorf("decrement list member_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit remove list member tx: %w", err)
	}
	return nil
}

// ListMemberIDs returns the member user IDs of listID after verifying read visibility for viewerID.
func (s *Service) ListMemberIDs(ctx context.Context, listID int64, viewerID *int64) ([]int64, error) {
	if _, err := s.GetList(ctx, listID, viewerID); err != nil {
		return nil, err
	}

	rows, err := s.db.Query(ctx, `
		SELECT user_id
		FROM list_members
		WHERE list_id = $1
		ORDER BY added_at DESC, user_id DESC
	`, listID)
	if err != nil {
		return nil, fmt.Errorf("list member ids: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0)
	for rows.Next() {
		var uid int64
		if err := rows.Scan(&uid); err != nil {
			return nil, fmt.Errorf("scan list member id: %w", err)
		}
		ids = append(ids, uid)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate list member ids: %w", err)
	}
	return ids, nil
}

// PinList pins listID for userID, enforcing read visibility and a maximum of 5 pinned lists per user.
func (s *Service) PinList(ctx context.Context, userID, listID int64) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin pin list tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Acquire FOR SHARE on the target list BEFORE locking users FOR UPDATE so global
	// lock ordering (posts -> lists -> users) matches DeleteUserAccount and UpdateList.
	var listOwnerID int64
	var isPrivate bool
	err = tx.QueryRow(ctx, `SELECT owner_id, is_private FROM lists WHERE id = $1 FOR SHARE`, listID).Scan(&listOwnerID, &isPrivate)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("List not found")
		}
		return fmt.Errorf("lookup list for pin: %w", err)
	}
	if isPrivate && listOwnerID != userID {
		return model.ErrForbidden("Cannot pin a private list owned by another user")
	}

	// Lock user row to serialize concurrent pin cap checks for the same user.
	var lockID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&lockID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("User not found")
		}
		return fmt.Errorf("lock user for pin list: %w", err)
	}

	// Idempotent if already pinned.
	var alreadyPinned bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM user_pinned_lists WHERE user_id = $1 AND list_id = $2)
	`, userID, listID).Scan(&alreadyPinned); err != nil {
		return fmt.Errorf("check already pinned: %w", err)
	}
	if alreadyPinned {
		return tx.Commit(ctx)
	}

	var pinnedCount int
	var maxPos int16
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)::int, COALESCE(MAX(upl.position), -1)::smallint
		FROM user_pinned_lists upl
		JOIN lists l ON l.id = upl.list_id
		WHERE upl.user_id = $1
		  AND (l.is_private = FALSE OR l.owner_id = $1)
	`, userID).Scan(&pinnedCount, &maxPos); err != nil {
		return fmt.Errorf("count pinned lists: %w", err)
	}
	if pinnedCount >= maxPinnedLists {
		return model.ErrValidation(fmt.Sprintf("You can pin at most %d lists", maxPinnedLists))
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO user_pinned_lists (user_id, list_id, position)
		VALUES ($1, $2, $3)
		ON CONFLICT (user_id, list_id) DO NOTHING
	`, userID, listID, maxPos+1); err != nil {
		return fmt.Errorf("insert pinned list: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit pin list tx: %w", err)
	}
	return nil
}

// UnpinList removes a pinned list entry for userID (idempotent).
func (s *Service) UnpinList(ctx context.Context, userID, listID int64) error {
	if _, err := s.db.Exec(ctx, `
		DELETE FROM user_pinned_lists
		WHERE user_id = $1 AND list_id = $2
	`, userID, listID); err != nil {
		return fmt.Errorf("unpin list: %w", err)
	}
	return nil
}

// ListPinnedLists returns all pinned lists for userID in pinned position order.
func (s *Service) ListPinnedLists(ctx context.Context, userID int64) ([]model.UserList, error) {
	rows, err := s.db.Query(ctx, `
		SELECT l.id, l.owner_id, l.name, l.description, l.is_private, l.member_count, l.created_at
		FROM user_pinned_lists upl
		JOIN lists l ON l.id = upl.list_id
		WHERE upl.user_id = $1
		  AND (l.is_private = FALSE OR l.owner_id = $1)
		ORDER BY upl.position ASC, upl.pinned_at ASC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list pinned lists: %w", err)
	}
	defer rows.Close()

	lists := make([]model.UserList, 0)
	for rows.Next() {
		var l model.UserList
		if err := rows.Scan(
			&l.ID, &l.OwnerID, &l.Name, &l.Description, &l.IsPrivate, &l.MemberCount, &l.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan pinned list: %w", err)
		}
		l.IsPinned = true
		lists = append(lists, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pinned lists: %w", err)
	}
	return lists, nil
}

// GetListTimelinePostIDs returns post IDs authored by members of listID in strict
// reverse-chronological order (p.id DESC), enforcing list privacy, excluding deleted posts,
// suspended accounts, bidirectional blocks, and protected accounts not followed by viewerID.
func (s *Service) GetListTimelinePostIDs(ctx context.Context, listID int64, viewerID *int64, cursor int64, limit int) ([]int64, int64, bool, error) {
	if _, err := s.GetList(ctx, listID, viewerID); err != nil {
		return nil, 0, false, err
	}

	limit = clampLimit(limit, defaultPageLimit, maxPageLimit)

	var b strings.Builder
	args := make([]any, 0, 5)
	addArg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}

	b.WriteString(`
		SELECT p.id
		FROM posts p
		JOIN list_members lm ON lm.user_id = p.author_id AND lm.list_id = `)
	b.WriteString(addArg(listID))
	b.WriteString(`
		JOIN users u ON u.id = p.author_id
		WHERE p.deleted_at IS NULL
		  AND u.suspended_at IS NULL`)

	if viewerID == nil {
		b.WriteString(`
		  AND u.is_protected = FALSE`)
	} else {
		vArg := addArg(*viewerID)
		b.WriteString(`
		  AND NOT EXISTS (
			  SELECT 1 FROM flock_edges blk
			  WHERE blk.edge_type = 'BLOCK'
			    AND blk.state = 1
			    AND (
					(blk.source_id = `)
		b.WriteString(vArg)
		b.WriteString(` AND blk.destination_id = p.author_id)
					OR (blk.source_id = p.author_id AND blk.destination_id = `)
		b.WriteString(vArg)
		b.WriteString(`)
			    )
		  )
		  AND (
			  u.is_protected = FALSE
			  OR u.id = `)
		b.WriteString(vArg)
		b.WriteString(`
			  OR EXISTS (
				  SELECT 1 FROM flock_edges flw
				  WHERE flw.source_id = `)
		b.WriteString(vArg)
		b.WriteString(`
				    AND flw.destination_id = u.id
				    AND flw.edge_type = 'FOLLOW'
				    AND flw.state = 1
			  )
		  )`)
	}

	if cursor > 0 {
		b.WriteString(" AND p.id < ")
		b.WriteString(addArg(cursor))
	}

	b.WriteString(" ORDER BY p.id DESC LIMIT ")
	b.WriteString(addArg(limit + 1))

	rows, err := s.db.Query(ctx, b.String(), args...)
	if err != nil {
		return nil, 0, false, fmt.Errorf("list timeline post ids: %w", err)
	}
	defer rows.Close()

	ids := make([]int64, 0, limit+1)
	for rows.Next() {
		var pid int64
		if err := rows.Scan(&pid); err != nil {
			return nil, 0, false, fmt.Errorf("scan list timeline post id: %w", err)
		}
		ids = append(ids, pid)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, fmt.Errorf("iterate list timeline post ids: %w", err)
	}

	hasMore := len(ids) > limit
	if hasMore {
		ids = ids[:limit]
	}
	var nextCursor int64
	if hasMore && len(ids) > 0 {
		nextCursor = ids[len(ids)-1]
	}
	return ids, nextCursor, hasMore, nil
}

func validateListFields(name, description string) (string, string, error) {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if name == "" {
		return "", "", model.ErrValidation("List name cannot be empty")
	}
	if utf8.RuneCountInString(name) > maxListNameLen {
		return "", "", model.ErrValidation(fmt.Sprintf("List name cannot exceed %d characters", maxListNameLen))
	}
	if utf8.RuneCountInString(description) > maxListDescLen {
		return "", "", model.ErrValidation(fmt.Sprintf("List description cannot exceed %d characters", maxListDescLen))
	}
	return name, description, nil
}
