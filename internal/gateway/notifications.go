package gateway

import (
	"net/http"
	"strings"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

type notificationPageResponse struct {
	Items       []model.Notification `json:"items"`
	NextCursor  string               `json:"next_cursor,omitempty"`
	HasMore     bool                 `json:"has_more"`
	UnreadCount int64                `json:"unread_count"`
}

type unreadCountResponse struct {
	UnreadCount int64 `json:"unread_count"`
}

type markReadRequest struct {
	UpToID *string `json:"up_to_id"`
}

func (g *gateway) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	filter := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("filter")))
	if filter == "" {
		filter = "all"
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	page, err := g.svc.Notifications.List(r.Context(), viewer.ID, filter, cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}

	unread, err := g.svc.Notifications.UnreadCount(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	items := page.Items
	if items == nil {
		items = []model.Notification{}
	}

	writeJSON(w, http.StatusOK, notificationPageResponse{
		Items:       items,
		NextCursor:  page.NextCursor,
		HasMore:     page.HasMore,
		UnreadCount: unread,
	})
}

func (g *gateway) handleUnreadCount(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	unread, err := g.svc.Notifications.UnreadCount(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, unreadCountResponse{UnreadCount: unread})
}

func (g *gateway) handleMarkNotificationsRead(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	var req markReadRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	if req.UpToID != nil && strings.TrimSpace(*req.UpToID) != "" {
		maxID, err := snowflake.ParseID(strings.TrimSpace(*req.UpToID))
		if err != nil {
			writeError(w, model.ErrValidation("Invalid up_to_id parameter"))
			return
		}
		if err := g.svc.Notifications.MarkReadUpTo(r.Context(), viewer.ID, maxID); err != nil {
			writeError(w, err)
			return
		}
	} else {
		if err := g.svc.Notifications.MarkAllRead(r.Context(), viewer.ID); err != nil {
			writeError(w, err)
			return
		}
	}

	unread, err := g.svc.Notifications.UnreadCount(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, unreadCountResponse{UnreadCount: unread})
}
