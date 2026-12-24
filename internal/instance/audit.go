package instance

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/theesfeld/tersewire/internal/model"
)

const (
	defaultAuditLimit = 50
	maxAuditLimit     = 200
)

// LogAudit appends an immutable audit trail entry to admin_audit_logs.
func (s *Service) LogAudit(
	ctx context.Context,
	actorID int64,
	actorHandle, action, targetType, targetID, summary string,
	details map[string]any,
	ipAddress string,
) error {
	if s == nil || s.db == nil {
		return nil
	}
	id, err := s.nextID()
	if err != nil {
		return fmt.Errorf("generate audit log id: %w", err)
	}

	if details == nil {
		details = map[string]any{}
	}
	rawDetails, err := json.Marshal(details)
	if err != nil {
		rawDetails = []byte("{}")
	}

	action = truncateString(strings.TrimSpace(action), 64)
	actorHandle = truncateString(strings.TrimSpace(actorHandle), 30)
	targetType = truncateString(strings.TrimSpace(targetType), 32)
	targetID = truncateString(strings.TrimSpace(targetID), 128)
	ipAddress = truncateString(strings.TrimSpace(ipAddress), 64)

	if _, err := s.db.Exec(ctx, `
		INSERT INTO admin_audit_logs (id, actor_id, actor_handle, action, target_type, target_id, summary, details, ip_address)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, id, actorID, actorHandle, action, targetType, targetID, strings.TrimSpace(summary), rawDetails, ipAddress); err != nil {
		return fmt.Errorf("insert admin_audit_log: %w", err)
	}
	return nil
}

// ListAuditLogs returns cursor-paginated audit logs ordered newest-first, optionally filtered by action.
func (s *Service) ListAuditLogs(ctx context.Context, action string, cursor int64, limit int) (*model.CursorPage[model.AuditLogEntry], error) {
	if limit <= 0 {
		limit = defaultAuditLimit
	}
	if limit > maxAuditLimit {
		limit = maxAuditLimit
	}

	act := strings.TrimSpace(action)
	args := make([]any, 0, 3)
	where := make([]string, 0, 2)
	pos := 1

	if act != "" {
		where = append(where, fmt.Sprintf("action = $%d", pos))
		args = append(args, act)
		pos++
	}
	if cursor > 0 {
		where = append(where, fmt.Sprintf("id < $%d", pos))
		args = append(args, cursor)
		pos++
	}

	whereSQL := ""
	if len(where) > 0 {
		whereSQL = "WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, limit+1)

	query := fmt.Sprintf(`
		SELECT id, actor_id, actor_handle, action, target_type, target_id, summary, details, ip_address, created_at
		FROM admin_audit_logs
		%s
		ORDER BY id DESC
		LIMIT $%d
	`, whereSQL, pos)

	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list admin_audit_logs: %w", err)
	}
	defer rows.Close()

	items := make([]model.AuditLogEntry, 0, limit)
	for rows.Next() {
		var entry model.AuditLogEntry
		var rawDetails []byte
		if err := rows.Scan(
			&entry.ID, &entry.ActorID, &entry.ActorHandle,
			&entry.Action, &entry.TargetType, &entry.TargetID,
			&entry.Summary, &rawDetails, &entry.IPAddress, &entry.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan admin_audit_log: %w", err)
		}
		entry.Details = map[string]any{}
		if len(rawDetails) > 0 {
			_ = json.Unmarshal(rawDetails, &entry.Details)
		}
		items = append(items, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate admin_audit_logs: %w", err)
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}

	page := &model.CursorPage[model.AuditLogEntry]{
		Items:   items,
		HasMore: hasMore,
	}
	if hasMore && len(items) > 0 {
		page.NextCursor = strconv.FormatInt(items[len(items)-1].ID, 10)
	}
	return page, nil
}

func truncateString(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes]
}
