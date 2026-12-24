package gateway

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

/* ============================================================================
 * Private 1:1 Direct Messages
 * ============================================================================ */

type dmConversationsResponse struct {
	Conversations []model.DMConversation `json:"conversations"`
	UnreadCount   int64                  `json:"unread_count"`
}

type dmConversationResponse struct {
	Conversation *model.DMConversation `json:"conversation"`
}

type sendDMMessageRequest struct {
	Body string `json:"body"`
}

type dmMessageResponse struct {
	Message *model.DMMessage `json:"message"`
}

type markDMReadRequest struct {
	LastMessageID string `json:"last_message_id"`
}

func (g *gateway) requireDMsEnabled(w http.ResponseWriter) bool {
	if g.svc.Instance != nil && !g.svc.Instance.Policies().EnableDMs {
		writeError(w, model.ErrDMDisabled("Direct messages are disabled on this instance"))
		return false
	}
	if g.svc.DM == nil {
		writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Direct messages service is unavailable"))
		return false
	}
	return true
}

func (g *gateway) handleListDMConversations(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requireDMsEnabled(w) {
		return
	}

	_, limit, err := parseCursorAndLimit(r, 30)
	if err != nil {
		writeError(w, err)
		return
	}

	convs, err := g.svc.DM.ListConversations(r.Context(), viewer.ID, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	if convs == nil {
		convs = []model.DMConversation{}
	}

	unread, err := g.svc.DM.TotalUnreadCount(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, dmConversationsResponse{
		Conversations: convs,
		UnreadCount:   unread,
	})
}

func (g *gateway) handleOpenDMWith(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requireDMsEnabled(w) {
		return
	}

	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	conv, err := g.svc.DM.GetOrCreateConversation(r.Context(), viewer.ID, target.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, dmConversationResponse{Conversation: conv})
}

func (g *gateway) handleListDMMessages(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requireDMsEnabled(w) {
		return
	}

	convID, err := parseSnowflakeParam(r, "conv_id")
	if err != nil {
		writeError(w, err)
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, 50)
	if err != nil {
		writeError(w, err)
		return
	}

	page, err := g.svc.DM.ListMessages(r.Context(), viewer.ID, convID, cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, page)
}

func (g *gateway) handleSendDMMessage(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requireDMsEnabled(w) {
		return
	}

	convID, err := parseSnowflakeParam(r, "conv_id")
	if err != nil {
		writeError(w, err)
		return
	}

	var req sendDMMessageRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	msg, err := g.svc.DM.SendMessage(r.Context(), viewer.ID, convID, req.Body)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, dmMessageResponse{Message: msg})
}

func (g *gateway) handleMarkDMRead(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requireDMsEnabled(w) {
		return
	}

	convID, err := parseSnowflakeParam(r, "conv_id")
	if err != nil {
		writeError(w, err)
		return
	}

	var req markDMReadRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	var lastMsgID int64
	if raw := strings.TrimSpace(req.LastMessageID); raw != "" {
		id, parseErr := snowflake.ParseID(raw)
		if parseErr != nil {
			writeError(w, model.ErrValidation("Invalid last_message_id"))
			return
		}
		lastMsgID = id
	}

	if err := g.svc.DM.MarkRead(r.Context(), viewer.ID, convID, lastMsgID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

/* ============================================================================
 * Native RSS 2.0 XML Feeds
 * ============================================================================ */

func (g *gateway) requireRSSEnabled(w http.ResponseWriter) bool {
	if g.svc.Instance != nil && !g.svc.Instance.Policies().EnableRSS {
		writeError(w, model.ErrNotFound("RSS feeds are disabled on this instance"))
		return false
	}
	if g.svc.RSS == nil {
		writeError(w, model.ErrNotFound("RSS feeds are unavailable"))
		return false
	}
	return true
}

func (g *gateway) rssSiteMeta(r *http.Request) (baseURL string, instanceName string) {
	cfg := g.serverConfig()
	instanceName = strings.TrimSpace(cfg.Name)
	if instanceName == "" {
		instanceName = "Tersewire"
	}

	baseURL = strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	if baseURL == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		} else if g.isTrustedProxyRequest(r) {
			xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
			if idx := strings.IndexByte(xfp, ','); idx >= 0 {
				xfp = strings.TrimSpace(xfp[:idx])
			}
			if strings.EqualFold(xfp, "https") {
				scheme = "https"
			}
		}
		host := strings.TrimSpace(r.Host)
		if host == "" {
			if cfg.PublicDomain != "" {
				host = cfg.PublicDomain
			} else {
				host = "localhost:8080"
			}
		}
		baseURL = fmt.Sprintf("%s://%s", scheme, host)
	}

	if cfg.BasePath != "" && !strings.HasSuffix(baseURL, cfg.BasePath) {
		baseURL += cfg.BasePath
	}

	return baseURL, instanceName
}

func writeRSS(w http.ResponseWriter, xmlBytes []byte) {
	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=120")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(xmlBytes)
}

func (g *gateway) handleRSSUserFeed(w http.ResponseWriter, r *http.Request) {
	if !g.requireRSSEnabled(w) {
		return
	}

	raw := strings.TrimSpace(chi.URLParam(r, "handle"))
	handle := strings.TrimSuffix(strings.TrimSuffix(raw, ".xml"), ".rss")
	baseURL, instName := g.rssSiteMeta(r)

	data, err := g.svc.RSS.RenderUserFeed(r.Context(), baseURL, instName, handle)
	if err != nil {
		writeError(w, err)
		return
	}
	writeRSS(w, data)
}

func (g *gateway) handleRSSTagFeed(w http.ResponseWriter, r *http.Request) {
	if !g.requireRSSEnabled(w) {
		return
	}

	raw := strings.TrimSpace(chi.URLParam(r, "tag"))
	tag := strings.TrimSuffix(raw, ".xml")
	baseURL, instName := g.rssSiteMeta(r)

	data, err := g.svc.RSS.RenderTagFeed(r.Context(), baseURL, instName, tag)
	if err != nil {
		writeError(w, err)
		return
	}
	writeRSS(w, data)
}

func (g *gateway) handleRSSListFeed(w http.ResponseWriter, r *http.Request) {
	if !g.requireRSSEnabled(w) {
		return
	}

	raw := strings.TrimSuffix(strings.TrimSpace(chi.URLParam(r, "id")), ".xml")
	listID, err := snowflake.ParseID(raw)
	if err != nil {
		writeError(w, model.ErrNotFound("RSS feed unavailable"))
		return
	}
	baseURL, instName := g.rssSiteMeta(r)

	data, err := g.svc.RSS.RenderListFeed(r.Context(), baseURL, instName, listID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeRSS(w, data)
}
