package power

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	// MaxStarterPackMembers is the hard cap on unique members in a single starter pack.
	MaxStarterPackMembers = 150

	maxStarterPackNameLen = 60
	maxStarterPackDescLen = 200
	maxStarterPackSlugLen = 64
)

// CreateStarterPack creates a curated starter pack with a clean URL slug and optional initial members.
func (s *Service) CreateStarterPack(ctx context.Context, ownerID int64, name, description string, memberIDs []int64) (*model.StarterPack, error) {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if name == "" {
		return nil, model.ErrValidation("Starter pack name cannot be empty")
	}
	if utf8.RuneCountInString(name) > maxStarterPackNameLen {
		return nil, model.ErrValidation(fmt.Sprintf("Starter pack name cannot exceed %d characters", maxStarterPackNameLen))
	}
	if utf8.RuneCountInString(description) > maxStarterPackDescLen {
		return nil, model.ErrValidation(fmt.Sprintf("Starter pack description cannot exceed %d characters", maxStarterPackDescLen))
	}

	uniqueMembers := dedupePositiveInt64(memberIDs)
	if len(uniqueMembers) > MaxStarterPackMembers {
		return nil, model.ErrValidation(fmt.Sprintf("Starter pack cannot exceed %d members", MaxStarterPackMembers))
	}

	packID, err := s.nextID()
	if err != nil {
		return nil, fmt.Errorf("generate starter pack id: %w", err)
	}

	baseSlug := slugify(name)

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create starter pack tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Pre-lock owner and all member users in strict global users.id ASC FOR KEY SHARE
	// order BEFORE INSERT INTO starter_packs / starter_pack_members so FK locks never
	// invert against DeleteUserAccount or Flock (users id ASC FOR UPDATE).
	userLockIDs := make([]int64, 0, 1+len(uniqueMembers))
	userLockIDs = append(userLockIDs, ownerID)
	userLockIDs = append(userLockIDs, uniqueMembers...)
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
		return nil, fmt.Errorf("lock starter pack users: %w", err)
	}
	lockedUsers := make(map[int64]bool, len(userLockIDs))
	for userLockRows.Next() {
		var uid int64
		if scanErr := userLockRows.Scan(&uid); scanErr != nil {
			userLockRows.Close()
			return nil, fmt.Errorf("scan locked starter pack user id: %w", scanErr)
		}
		lockedUsers[uid] = true
	}
	if err := userLockRows.Err(); err != nil {
		userLockRows.Close()
		return nil, fmt.Errorf("iterate locked starter pack user ids: %w", err)
	}
	userLockRows.Close()

	if !lockedUsers[ownerID] {
		return nil, model.ErrNotFound("Owner user not found")
	}

	survivingMembers := make([]int64, 0, len(uniqueMembers))
	for _, uid := range uniqueMembers {
		if lockedUsers[uid] {
			survivingMembers = append(survivingMembers, uid)
		}
	}

	var pack model.StarterPack
	var inserted bool
	for attempt := 0; attempt < 5; attempt++ {
		candidateSlug := buildCandidateSlug(baseSlug, packID, attempt)

		// Use a savepoint so a slug collision does not abort the outer transaction.
		sp := fmt.Sprintf("sp_slug_%d", attempt)
		if _, err := tx.Exec(ctx, "SAVEPOINT "+sp); err != nil {
			return nil, fmt.Errorf("create slug savepoint: %w", err)
		}

		err = tx.QueryRow(ctx, `
			INSERT INTO starter_packs (id, slug, owner_id, name, description, member_count)
			VALUES ($1, $2, $3, $4, $5, 0)
			RETURNING id, slug, owner_id, name, description, member_count, created_at
		`, packID, candidateSlug, ownerID, name, description).Scan(
			&pack.ID, &pack.Slug, &pack.OwnerID, &pack.Name, &pack.Description, &pack.MemberCount, &pack.CreatedAt,
		)
		if err == nil {
			_, _ = tx.Exec(ctx, "RELEASE SAVEPOINT "+sp)
			inserted = true
			break
		}
		_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+sp)
		if isPgErrCode(err, pgUniqueViolation) {
			continue
		}
		if isPgErrCode(err, pgForeignKeyViolation) {
			return nil, model.ErrNotFound("Owner user not found")
		}
		return nil, fmt.Errorf("insert starter pack: %w", err)
	}
	if !inserted {
		return nil, model.ErrConflict("Could not allocate a unique slug for starter pack")
	}

	if len(survivingMembers) > 0 {
		tag, err := tx.Exec(ctx, `
			INSERT INTO starter_pack_members (pack_id, user_id)
			SELECT $1, u.uid
			FROM unnest($2::bigint[]) WITH ORDINALITY AS u(uid, ord)
			ORDER BY u.ord ASC
			ON CONFLICT (pack_id, user_id) DO NOTHING
		`, pack.ID, survivingMembers)
		if err != nil {
			if isPgErrCode(err, pgForeignKeyViolation) {
				return nil, model.ErrNotFound("One or more member users were not found")
			}
			return nil, fmt.Errorf("batch insert starter pack members: %w", err)
		}

		addedCount := int(tag.RowsAffected())
		if addedCount > 0 {
			err = tx.QueryRow(ctx, `
				UPDATE starter_packs
				SET member_count = $1
				WHERE id = $2
				RETURNING member_count
			`, addedCount, pack.ID).Scan(&pack.MemberCount)
			if err != nil {
				return nil, fmt.Errorf("update starter pack member_count: %w", err)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create starter pack tx: %w", err)
	}
	return &pack, nil
}

// GetStarterPack looks up a starter pack by its URL slug and returns the pack along with its active
// (non-suspended) member user IDs.
func (s *Service) GetStarterPack(ctx context.Context, slug string) (*model.StarterPack, []int64, error) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if slug == "" {
		return nil, nil, model.ErrNotFound("Starter pack not found")
	}

	var pack model.StarterPack
	err := s.db.QueryRow(ctx, `
		SELECT id, slug, owner_id, name, description, member_count, created_at
		FROM starter_packs
		WHERE slug = $1
	`, slug).Scan(
		&pack.ID, &pack.Slug, &pack.OwnerID, &pack.Name, &pack.Description, &pack.MemberCount, &pack.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, model.ErrNotFound("Starter pack not found")
		}
		return nil, nil, fmt.Errorf("get starter pack: %w", err)
	}

	rows, err := s.db.Query(ctx, `
		SELECT m.user_id
		FROM starter_pack_members m
		JOIN users u ON u.id = m.user_id
		WHERE m.pack_id = $1
		  AND u.suspended_at IS NULL
		ORDER BY m.added_at ASC, m.user_id ASC
	`, pack.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("list starter pack members: %w", err)
	}
	defer rows.Close()

	memberIDs := make([]int64, 0, pack.MemberCount)
	for rows.Next() {
		var uid int64
		if err := rows.Scan(&uid); err != nil {
			return nil, nil, fmt.Errorf("scan starter pack member id: %w", err)
		}
		memberIDs = append(memberIDs, uid)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate starter pack member ids: %w", err)
	}
	pack.MemberCount = len(memberIDs)

	return &pack, memberIDs, nil
}

// ListStarterPacks returns starter packs ordered strictly reverse-chronologically (id DESC).
func (s *Service) ListStarterPacks(ctx context.Context, limit int) ([]model.StarterPack, error) {
	limit = clampLimit(limit, defaultPageLimit, maxPageLimit)

	rows, err := s.db.Query(ctx, `
		SELECT id, slug, owner_id, name, description, member_count, created_at
		FROM starter_packs
		ORDER BY id DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list starter packs: %w", err)
	}
	defer rows.Close()

	packs := make([]model.StarterPack, 0)
	for rows.Next() {
		var p model.StarterPack
		if err := rows.Scan(
			&p.ID, &p.Slug, &p.OwnerID, &p.Name, &p.Description, &p.MemberCount, &p.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan starter pack: %w", err)
		}
		packs = append(packs, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate starter packs: %w", err)
	}
	return packs, nil
}

// AddStarterPackMember idempotently adds memberID to packID and atomically increments member_count,
// enforcing MaxStarterPackMembers.
func (s *Service) AddStarterPackMember(ctx context.Context, ownerID, packID, memberID int64) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin add starter pack member tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		dbOwnerID   int64
		memberCount int
	)
	err = tx.QueryRow(ctx, `SELECT owner_id, member_count FROM starter_packs WHERE id = $1 FOR UPDATE`, packID).Scan(&dbOwnerID, &memberCount)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Starter pack not found")
		}
		return fmt.Errorf("lookup starter pack for add member: %w", err)
	}
	if dbOwnerID != ownerID {
		return model.ErrForbidden("Only the starter pack owner can add members")
	}

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, memberID).Scan(&exists); err != nil {
		return fmt.Errorf("check member user exists: %w", err)
	}
	if !exists {
		return model.ErrNotFound("Member user not found")
	}

	var alreadyMember bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM starter_pack_members WHERE pack_id = $1 AND user_id = $2)
	`, packID, memberID).Scan(&alreadyMember); err != nil {
		return fmt.Errorf("check starter pack existing member: %w", err)
	}
	if alreadyMember {
		return tx.Commit(ctx)
	}

	if memberCount >= MaxStarterPackMembers {
		return model.ErrValidation(fmt.Sprintf("Starter pack cannot exceed %d members", MaxStarterPackMembers))
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO starter_pack_members (pack_id, user_id)
		VALUES ($1, $2)
		ON CONFLICT (pack_id, user_id) DO NOTHING
	`, packID, memberID)
	if err != nil {
		if isPgErrCode(err, pgForeignKeyViolation) {
			return model.ErrNotFound("Member user not found")
		}
		return fmt.Errorf("insert starter pack member: %w", err)
	}

	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE starter_packs SET member_count = member_count + 1 WHERE id = $1
		`, packID); err != nil {
			return fmt.Errorf("increment starter pack member_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit add starter pack member tx: %w", err)
	}
	return nil
}

// RemoveStarterPackMember idempotently removes memberID from packID and atomically decrements member_count.
func (s *Service) RemoveStarterPackMember(ctx context.Context, ownerID, packID, memberID int64) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin remove starter pack member tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var dbOwnerID int64
	err = tx.QueryRow(ctx, `SELECT owner_id FROM starter_packs WHERE id = $1 FOR UPDATE`, packID).Scan(&dbOwnerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Starter pack not found")
		}
		return fmt.Errorf("lookup starter pack for remove member: %w", err)
	}
	if dbOwnerID != ownerID {
		return model.ErrForbidden("Only the starter pack owner can remove members")
	}

	tag, err := tx.Exec(ctx, `
		DELETE FROM starter_pack_members
		WHERE pack_id = $1 AND user_id = $2
	`, packID, memberID)
	if err != nil {
		return fmt.Errorf("delete starter pack member: %w", err)
	}

	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE starter_packs SET member_count = GREATEST(member_count - 1, 0) WHERE id = $1
		`, packID); err != nil {
			return fmt.Errorf("decrement starter pack member_count: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit remove starter pack member tx: %w", err)
	}
	return nil
}

// DeleteStarterPack deletes a starter pack owned by ownerID.
func (s *Service) DeleteStarterPack(ctx context.Context, ownerID, packID int64) error {
	var dbOwnerID int64
	err := s.db.QueryRow(ctx, `SELECT owner_id FROM starter_packs WHERE id = $1`, packID).Scan(&dbOwnerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrNotFound("Starter pack not found")
		}
		return fmt.Errorf("lookup starter pack for delete: %w", err)
	}
	if dbOwnerID != ownerID {
		return model.ErrForbidden("Only the starter pack owner can delete this starter pack")
	}

	_, err = s.db.Exec(ctx, `DELETE FROM starter_packs WHERE id = $1 AND owner_id = $2`, packID, ownerID)
	if err != nil {
		return fmt.Errorf("delete starter pack: %w", err)
	}
	return nil
}

func slugify(name string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if unicode.IsSpace(r) || r == '-' || r == '_' || r == '/' || r == '.' {
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		s = "pack"
	}
	if len(s) > 48 {
		s = strings.TrimRight(s[:48], "-")
		if s == "" {
			s = "pack"
		}
	}
	return s
}

func buildCandidateSlug(base string, packID int64, attempt int) string {
	if attempt == 0 {
		if len(base) <= maxStarterPackSlugLen {
			return base
		}
		return base[:maxStarterPackSlugLen]
	}
	suffix := strconv.FormatInt(packID+int64(attempt), 36)
	if len(suffix) > 8 {
		suffix = suffix[len(suffix)-8:]
	}
	maxBase := maxStarterPackSlugLen - len(suffix) - 1
	if len(base) > maxBase {
		base = strings.TrimRight(base[:maxBase], "-")
		if base == "" {
			base = "pack"
		}
	}
	return base + "-" + suffix
}

func dedupePositiveInt64(in []int64) []int64 {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[int64]struct{}, len(in))
	out := make([]int64, 0, len(in))
	for _, id := range in {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
