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

const maxBookmarkFolderNameLen = 50

// CreateBookmarkFolder creates a new bookmark folder owned by userID.
func (s *Service) CreateBookmarkFolder(ctx context.Context, userID int64, name string) (*model.BookmarkFolder, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, model.ErrValidation("Folder name cannot be empty")
	}
	if utf8.RuneCountInString(name) > maxBookmarkFolderNameLen {
		return nil, model.ErrValidation(fmt.Sprintf("Folder name cannot exceed %d characters", maxBookmarkFolderNameLen))
	}

	id, err := s.nextID()
	if err != nil {
		return nil, fmt.Errorf("generate bookmark folder id: %w", err)
	}

	var f model.BookmarkFolder
	err = s.db.QueryRow(ctx, `
		INSERT INTO bookmark_folders (id, user_id, name)
		VALUES ($1, $2, $3)
		RETURNING id, user_id, name, created_at
	`, id, userID, name).Scan(&f.ID, &f.UserID, &f.Name, &f.CreatedAt)
	if err != nil {
		if isPgErrCode(err, pgUniqueViolation) {
			return nil, model.ErrConflict("A bookmark folder with that name already exists")
		}
		if isPgErrCode(err, pgForeignKeyViolation) {
			return nil, model.ErrNotFound("User not found")
		}
		return nil, fmt.Errorf("create bookmark folder: %w", err)
	}

	return &f, nil
}

// RenameBookmarkFolder renames an existing bookmark folder owned by userID.
func (s *Service) RenameBookmarkFolder(ctx context.Context, userID, folderID int64, name string) (*model.BookmarkFolder, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, model.ErrValidation("Folder name cannot be empty")
	}
	if utf8.RuneCountInString(name) > maxBookmarkFolderNameLen {
		return nil, model.ErrValidation(fmt.Sprintf("Folder name cannot exceed %d characters", maxBookmarkFolderNameLen))
	}

	var f model.BookmarkFolder
	err := s.db.QueryRow(ctx, `
		UPDATE bookmark_folders f
		SET name = $1
		WHERE f.id = $2 AND f.user_id = $3
		RETURNING f.id, f.user_id, f.name,
		          (
		              SELECT COUNT(p.id)::int
		              FROM bookmarks b
		              JOIN posts p ON p.id = b.post_id AND p.deleted_at IS NULL
		              WHERE b.user_id = f.user_id AND b.folder_id = f.id
		          ),
		          f.created_at
	`, name, folderID, userID).Scan(&f.ID, &f.UserID, &f.Name, &f.ItemCount, &f.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("Bookmark folder not found")
		}
		if isPgErrCode(err, pgUniqueViolation) {
			return nil, model.ErrConflict("A bookmark folder with that name already exists")
		}
		return nil, fmt.Errorf("rename bookmark folder: %w", err)
	}

	return &f, nil
}

// DeleteBookmarkFolder deletes a bookmark folder owned by userID.
// Existing bookmarks in the folder remain saved with folder_id set to NULL.
//
// Enforces the global PostgreSQL lock DAG:
//
//	Tier 1 (posts id ASC FOR KEY SHARE) -> Tier 2 (bookmarks post_id ASC) -> Tier 6 (bookmark_folders FOR UPDATE)
//
// Pre-clearing bookmarks inside a bounded SAVEPOINT loop before locking and deleting
// bookmark_folders ensures PostgreSQL's bookmarks_folder_id_fkey ON DELETE SET NULL
// trigger finds zero rows and never locks Tier 2 bookmarks while holding Tier 6
// bookmark_folders (which would invert DeleteUserAccount and cause SQLSTATE 40P01).
func (s *Service) DeleteBookmarkFolder(ctx context.Context, userID, folderID int64) error {
	// Read-only pre-check (zero locks) so missing or foreign folders immediately return ErrNotFound.
	var exists int
	if err := s.db.QueryRow(ctx, `
		SELECT 1
		FROM bookmark_folders
		WHERE id = $1 AND user_id = $2
	`, folderID, userID).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Bookmark folder not found")
		}
		return fmt.Errorf("lookup bookmark folder for delete: %w", err)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete bookmark folder tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const maxDeleteFolderAttempts = 8
	clearedAll := false
	for attempt := 0; attempt < maxDeleteFolderAttempts; attempt++ {
		if _, err := tx.Exec(ctx, `SAVEPOINT before_delete_bookmark_folder`); err != nil {
			return fmt.Errorf("create delete bookmark folder savepoint: %w", err)
		}

		rows, err := tx.Query(ctx, `
			SELECT post_id
			FROM bookmarks
			WHERE user_id = $1 AND folder_id = $2
			ORDER BY post_id ASC
		`, userID, folderID)
		if err != nil {
			return fmt.Errorf("discover folder bookmarks: %w", err)
		}
		var postIDs []int64
		for rows.Next() {
			var pid int64
			if scanErr := rows.Scan(&pid); scanErr != nil {
				rows.Close()
				return fmt.Errorf("scan folder bookmark post id: %w", scanErr)
			}
			postIDs = append(postIDs, pid)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("iterate folder bookmark post ids: %w", err)
		}
		rows.Close()

		if len(postIDs) > 0 {
			// Tier 1: lock posts in strict ascending id order BEFORE touching Tier 2 bookmarks.
			if _, err := tx.Exec(ctx, `
				SELECT id
				FROM posts
				WHERE id = ANY($1::bigint[])
				ORDER BY id ASC
				FOR KEY SHARE
			`, postIDs); err != nil {
				return fmt.Errorf("lock posts for delete bookmark folder: %w", err)
			}

			// Tier 2: lock bookmarks in strict ascending post_id order, then detach from folder.
			if _, err := tx.Exec(ctx, `
				SELECT post_id
				FROM bookmarks
				WHERE user_id = $1
				  AND folder_id = $2
				  AND post_id = ANY($3::bigint[])
				ORDER BY post_id ASC
				FOR NO KEY UPDATE
			`, userID, folderID, postIDs); err != nil {
				return fmt.Errorf("lock bookmarks for delete bookmark folder: %w", err)
			}

			if _, err := tx.Exec(ctx, `
				UPDATE bookmarks
				SET folder_id = NULL
				WHERE user_id = $1
				  AND folder_id = $2
				  AND post_id = ANY($3::bigint[])
			`, userID, folderID, postIDs); err != nil {
				return fmt.Errorf("unassign bookmarks for delete bookmark folder: %w", err)
			}
		}

		// Tier 6: lock bookmark_folders(folderID) FOR UPDATE so no concurrent AssignBookmarkFolder
		// can commit a new FK reference to folderID while we verify completeness.
		var lockedFolderID int64
		if err := tx.QueryRow(ctx, `
			SELECT id
			FROM bookmark_folders
			WHERE id = $1 AND user_id = $2
			FOR UPDATE
		`, folderID, userID).Scan(&lockedFolderID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return model.ErrNotFound("Bookmark folder not found")
			}
			return fmt.Errorf("lock bookmark folder for delete: %w", err)
		}

		// Verify under the held Tier 6 FOR UPDATE lock that no concurrent AssignBookmarkFolder
		// snuck a bookmark into folderID before we acquired Tier 6. If one did, release all locks
		// via savepoint and retry from Tier 1 -> Tier 2 -> Tier 6.
		var remaining bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM bookmarks
				WHERE user_id = $1 AND folder_id = $2
			)
		`, userID, folderID).Scan(&remaining); err != nil {
			return fmt.Errorf("recheck folder bookmarks for delete: %w", err)
		}
		if remaining {
			if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_delete_bookmark_folder`); err != nil {
				return fmt.Errorf("rollback delete bookmark folder savepoint: %w", err)
			}
			continue
		}

		if _, err := tx.Exec(ctx, `RELEASE SAVEPOINT before_delete_bookmark_folder`); err != nil {
			return fmt.Errorf("release delete bookmark folder savepoint: %w", err)
		}
		clearedAll = true
		break
	}
	if !clearedAll {
		return fmt.Errorf("delete bookmark folder: exceeded %d retries due to concurrent bookmark updates", maxDeleteFolderAttempts)
	}

	tag, err := tx.Exec(ctx, `
		DELETE FROM bookmark_folders
		WHERE id = $1 AND user_id = $2
	`, folderID, userID)
	if err != nil {
		return fmt.Errorf("delete bookmark folder: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound("Bookmark folder not found")
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete bookmark folder tx: %w", err)
	}
	return nil
}

// ListBookmarkFolders returns all bookmark folders owned by userID along with live item counts
// computed via a single LEFT JOIN GROUP BY query.
func (s *Service) ListBookmarkFolders(ctx context.Context, userID int64) ([]model.BookmarkFolder, error) {
	rows, err := s.db.Query(ctx, `
		SELECT f.id, f.user_id, f.name, COUNT(p.id)::int AS item_count, f.created_at
		FROM bookmark_folders f
		LEFT JOIN bookmarks b ON b.folder_id = f.id AND b.user_id = f.user_id
		LEFT JOIN posts p ON p.id = b.post_id AND p.deleted_at IS NULL
		WHERE f.user_id = $1
		GROUP BY f.id, f.user_id, f.name, f.created_at
		ORDER BY f.id DESC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list bookmark folders: %w", err)
	}
	defer rows.Close()

	folders := make([]model.BookmarkFolder, 0)
	for rows.Next() {
		var f model.BookmarkFolder
		if err := rows.Scan(&f.ID, &f.UserID, &f.Name, &f.ItemCount, &f.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan bookmark folder: %w", err)
		}
		folders = append(folders, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bookmark folders: %w", err)
	}
	return folders, nil
}

// AssignBookmarkFolder assigns (or unassigns when folderID is nil) a user's bookmark to a folder.
// Verifies folder ownership whenever folderID is non-nil and enforces global
// Tier 1 (posts FOR KEY SHARE) -> Tier 2 (bookmarks) -> Tier 6 (bookmark_folders FK FOR KEY SHARE)
// lock ordering.
func (s *Service) AssignBookmarkFolder(ctx context.Context, userID, postID int64, folderID *int64) error {
	if folderID != nil {
		if err := s.verifyBookmarkFolderOwnership(ctx, userID, *folderID); err != nil {
			return err
		}
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin assign bookmark folder tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Tier 1: lock posts(postID) FOR KEY SHARE BEFORE updating Tier 2 bookmarks (which fires
	// FK FOR KEY SHARE on Tier 6 bookmark_folders when folderID is non-nil).
	var lockedPostID int64
	if err := tx.QueryRow(ctx, `
		SELECT id
		FROM posts
		WHERE id = $1
		FOR KEY SHARE
	`, postID).Scan(&lockedPostID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Bookmark not found")
		}
		return fmt.Errorf("lock post for assign bookmark folder: %w", err)
	}

	tag, err := tx.Exec(ctx, `
		UPDATE bookmarks
		SET folder_id = $1
		WHERE user_id = $2 AND post_id = $3
	`, folderID, userID, postID)
	if err != nil {
		if isPgErrCode(err, pgForeignKeyViolation) {
			return model.ErrNotFound("Bookmark folder not found")
		}
		return fmt.Errorf("assign bookmark folder: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound("Bookmark not found")
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit assign bookmark folder tx: %w", err)
	}
	return nil
}

// SearchBookmarkPostIDs returns bookmarked post IDs for userID in strict reverse-chronological
// order (p.id DESC) with optional folder filtering and tsvector/ILIKE full-text search.
// When folderID is non-nil and > 0, results are restricted to that owned folder.
// When folderID is non-nil and == 0, results are restricted to unfiled bookmarks (folder_id IS NULL).
func (s *Service) SearchBookmarkPostIDs(ctx context.Context, userID int64, folderID *int64, query string, cursor int64, limit int) (ids []int64, nextCursor int64, hasMore bool, err error) {
	limit = clampLimit(limit, defaultPageLimit, maxPageLimit)

	if folderID != nil && *folderID > 0 {
		if err := s.verifyBookmarkFolderOwnership(ctx, userID, *folderID); err != nil {
			return nil, 0, false, err
		}
	}

	var b strings.Builder
	args := make([]any, 0, 6)
	addArg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}

	b.WriteString(`
		SELECT p.id
		FROM bookmarks b
		JOIN posts p ON p.id = b.post_id AND p.deleted_at IS NULL
		WHERE b.user_id = `)
	b.WriteString(addArg(userID))

	if folderID != nil {
		if *folderID > 0 {
			b.WriteString(" AND b.folder_id = ")
			b.WriteString(addArg(*folderID))
		} else {
			b.WriteString(" AND b.folder_id IS NULL")
		}
	}

	trimmed := strings.TrimSpace(query)
	if trimmed != "" {
		qArg := addArg(trimmed)
		likeArg := addArg("%" + escapeLike(trimmed) + "%")
		b.WriteString(" AND (p.search_tsv @@ websearch_to_tsquery('english', ")
		b.WriteString(qArg)
		b.WriteString(") OR p.body ILIKE ")
		b.WriteString(likeArg)
		b.WriteString(` ESCAPE '\')`)
	}

	if cursor > 0 {
		b.WriteString(" AND p.id < ")
		b.WriteString(addArg(cursor))
	}

	b.WriteString(" ORDER BY p.id DESC LIMIT ")
	b.WriteString(addArg(limit + 1))

	rows, err := s.db.Query(ctx, b.String(), args...)
	if err != nil {
		return nil, 0, false, fmt.Errorf("search bookmark post ids: %w", err)
	}
	defer rows.Close()

	ids = make([]int64, 0, limit+1)
	for rows.Next() {
		var pid int64
		if err := rows.Scan(&pid); err != nil {
			return nil, 0, false, fmt.Errorf("scan bookmark post id: %w", err)
		}
		ids = append(ids, pid)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, fmt.Errorf("iterate bookmark post ids: %w", err)
	}

	if len(ids) > limit {
		hasMore = true
		ids = ids[:limit]
	}
	if hasMore && len(ids) > 0 {
		nextCursor = ids[len(ids)-1]
	}
	return ids, nextCursor, hasMore, nil
}

// GetBookmarkFolderMap returns a map of post_id -> folder_id (nil if unfiled) for the given
// userID and postIDs in a single ANY($2) query.
func (s *Service) GetBookmarkFolderMap(ctx context.Context, userID int64, postIDs []int64) (map[int64]*int64, error) {
	res := make(map[int64]*int64, len(postIDs))
	if len(postIDs) == 0 {
		return res, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT post_id, folder_id
		FROM bookmarks
		WHERE user_id = $1
		  AND post_id = ANY($2::bigint[])
	`, userID, postIDs)
	if err != nil {
		return nil, fmt.Errorf("get bookmark folder map: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			postID   int64
			folderID *int64
		)
		if err := rows.Scan(&postID, &folderID); err != nil {
			return nil, fmt.Errorf("scan bookmark folder map row: %w", err)
		}
		res[postID] = folderID
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bookmark folder map: %w", err)
	}
	return res, nil
}

func (s *Service) verifyBookmarkFolderOwnership(ctx context.Context, userID, folderID int64) error {
	var ownerID int64
	err := s.db.QueryRow(ctx, `
		SELECT user_id FROM bookmark_folders WHERE id = $1
	`, folderID).Scan(&ownerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Bookmark folder not found")
		}
		return fmt.Errorf("lookup bookmark folder: %w", err)
	}
	if ownerID != userID {
		return model.ErrForbidden("You do not own this bookmark folder")
	}
	return nil
}
