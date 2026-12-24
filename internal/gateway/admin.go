package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/theesfeld/tersewire/internal/model"
)

type rulesResponse struct {
	RulesMarkdown string `json:"rules_markdown"`
	ContactEmail  string `json:"contact_email"`
}

type reportResponse struct {
	Report *model.Report `json:"report"`
}

type adminSettingsResponse struct {
	Settings model.InstanceSettings `json:"settings"`
	Config   model.ServerConfig     `json:"config"`
}

type adminInvitesResponse struct {
	Invites []model.InviteCode `json:"invites"`
}

type adminCreateInviteRequest struct {
	Note     string `json:"note"`
	MaxUses  int    `json:"max_uses"`
	TTLHours int    `json:"ttl_hours"`
}

type adminInviteResponse struct {
	Invite *model.InviteCode `json:"invite"`
}

type adminUsersResponse struct {
	Users []model.User `json:"users"`
}

type adminSetRoleRequest struct {
	Role string `json:"role"`
}

type adminForceLogoutResponse struct {
	RevokedSessions int64 `json:"revoked_sessions"`
}

type adminConfigExport struct {
	ExportedAt time.Time              `json:"exported_at"`
	Settings   model.InstanceSettings `json:"settings"`
	Config     model.ServerConfig     `json:"config"`
}

func (g *gateway) requireSuperadmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		viewer, ok := requireViewer(w, r)
		if !ok {
			return
		}
		if !viewer.IsSuperadmin() {
			writeError(w, model.ErrForbidden("Superadmin access required"))
			return
		}
		if g.svc.Instance == nil {
			writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Instance administration is unavailable"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (g *gateway) requireStaff(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		viewer, ok := requireViewer(w, r)
		if !ok {
			return
		}
		if !viewer.IsStaff() {
			writeError(w, model.ErrForbidden("Moderator or superadmin access required"))
			return
		}
		if g.svc.Instance == nil {
			writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Instance administration is unavailable"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (g *gateway) logAudit(r *http.Request, viewer *model.User, action, targetType, targetID, summary string, details map[string]any) {
	if g.svc.Instance == nil || viewer == nil {
		return
	}
	_ = g.svc.Instance.LogAudit(
		r.Context(),
		viewer.ID,
		viewer.Handle,
		action,
		targetType,
		targetID,
		summary,
		details,
		clientIP(r),
	)
}

func (g *gateway) handleRules(w http.ResponseWriter, _ *http.Request) {
	if g.svc.Instance == nil {
		writeJSON(w, http.StatusOK, rulesResponse{})
		return
	}
	p := g.svc.Instance.Policies()
	writeJSON(w, http.StatusOK, rulesResponse{
		RulesMarkdown: p.RulesMarkdown,
		ContactEmail:  p.ContactEmail,
	})
}

func (g *gateway) handleCreateReport(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}
	if g.svc.Instance == nil {
		writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Reporting is unavailable"))
		return
	}

	var req model.CreateReportRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	rep, err := g.svc.Instance.CreateReport(r.Context(), viewer.ID, req)
	if err != nil {
		writeError(w, err)
		return
	}

	if rep != nil && viewer.Role != model.RoleSuperadmin && viewer.Role != model.RoleModerator {
		rep.TargetPostBody = ""
	}

	writeJSON(w, http.StatusCreated, reportResponse{Report: rep})
}

func (g *gateway) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	overview, err := g.svc.Instance.GetOverview(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, overview)
}

func (g *gateway) handleAdminGetSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, adminSettingsResponse{
		Settings: g.svc.Instance.SettingsMasked(),
		Config:   g.serverConfig(),
	})
}

func (g *gateway) handleAdminUpdateSettings(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	var patch model.AdminSettingsPatch
	if err := decodeJSON(w, r, &patch); err != nil {
		writeError(w, err)
		return
	}

	updated, err := g.svc.Instance.SaveSettings(r.Context(), patch)
	if err != nil {
		writeError(w, err)
		return
	}

	// Hot-update live rate limiter RPS immediately without server restart.
	if patch.Policies != nil && patch.Policies.RateLimitRPS != nil && g.limiter != nil {
		g.limiter.SetRPS(float64(updated.Policies.RateLimitRPS))
	}

	g.logAudit(r, viewer, "settings.update", "instance", "1", "Updated instance settings and policies", map[string]any{
		"instance_name":     updated.InstanceName,
		"max_post_chars":    updated.MaxPostChars,
		"registration_mode": updated.RegistrationMode,
		"rate_limit_rps":    updated.Policies.RateLimitRPS,
	})

	writeJSON(w, http.StatusOK, adminSettingsResponse{
		Settings: g.svc.Instance.SettingsMasked(),
		Config:   g.serverConfig(),
	})
}

func (g *gateway) handleAdminTestSMTP(w http.ResponseWriter, r *http.Request) {
	var req model.SMTPTestRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	latencyMs, err := g.svc.Instance.TestSMTP(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusOK, model.SMTPTestResponse{
			OK:        false,
			LatencyMs: latencyMs,
			Error:     err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, model.SMTPTestResponse{
		OK:        true,
		LatencyMs: latencyMs,
		Message:   "SMTP connection verified",
	})
}

func (g *gateway) handleAdminListInvites(w http.ResponseWriter, r *http.Request) {
	invites, err := g.svc.Instance.ListInvites(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, adminInvitesResponse{Invites: invites})
}

func (g *gateway) handleAdminCreateInvite(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	var req adminCreateInviteRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	inv, err := g.svc.Instance.CreateInvite(r.Context(), viewer.ID, req.Note, req.MaxUses, req.TTLHours)
	if err != nil {
		writeError(w, err)
		return
	}

	g.logAudit(r, viewer, "invite.create", "invite", inv.Code, fmt.Sprintf("Created invite code %s", inv.Code), map[string]any{
		"max_uses": inv.MaxUses,
		"note":     inv.Note,
	})

	writeJSON(w, http.StatusCreated, adminInviteResponse{Invite: inv})
}

func (g *gateway) handleAdminRevokeInvite(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	code := chi.URLParam(r, "code")
	if err := g.svc.Instance.RevokeInvite(r.Context(), code); err != nil {
		writeError(w, err)
		return
	}

	g.logAudit(r, viewer, "invite.revoke", "invite", strings.ToUpper(strings.TrimSpace(code)), fmt.Sprintf("Revoked invite code %s", code), nil)
	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleAdminListUsers(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := 0
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n <= 0 {
			writeError(w, model.ErrValidation("Invalid limit parameter"))
			return
		}
		limit = n
	}

	users, err := g.svc.Instance.ListUsers(r.Context(), q, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, adminUsersResponse{Users: users})
}

func (g *gateway) handleAdminSuspendUser(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Instance.SuspendUser(r.Context(), viewer.ID, target.ID); err != nil {
		writeError(w, err)
		return
	}

	g.logAudit(r, viewer, "user.suspend", "user", target.Handle, fmt.Sprintf("Suspended @%s", target.Handle), map[string]any{
		"target_user_id": strconv.FormatInt(target.ID, 10),
	})

	updated, err := g.svc.Gizmoduck.GetByID(r.Context(), target.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, userResponse{User: updated})
}

func (g *gateway) handleAdminRestoreUser(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Instance.RestoreUser(r.Context(), target.ID); err != nil {
		writeError(w, err)
		return
	}

	g.logAudit(r, viewer, "user.restore", "user", target.Handle, fmt.Sprintf("Restored @%s", target.Handle), map[string]any{
		"target_user_id": strconv.FormatInt(target.ID, 10),
	})

	updated, err := g.svc.Gizmoduck.GetByID(r.Context(), target.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, userResponse{User: updated})
}

func (g *gateway) handleAdminSetUserRole(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	var req adminSetRoleRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Instance.SetUserRole(r.Context(), viewer.ID, target.ID, req.Role); err != nil {
		writeError(w, err)
		return
	}

	newRole := strings.ToLower(strings.TrimSpace(req.Role))
	g.logAudit(r, viewer, "user.role_change", "user", target.Handle, fmt.Sprintf("Changed @%s role to %s", target.Handle, newRole), map[string]any{
		"target_user_id": strconv.FormatInt(target.ID, 10),
		"role":           newRole,
	})

	updated, err := g.svc.Gizmoduck.GetByID(r.Context(), target.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, userResponse{User: updated})
}

func (g *gateway) handleAdminForceLogoutUser(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	revoked, err := g.svc.Instance.ForceLogoutUser(r.Context(), target.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	g.logAudit(r, viewer, "user.force_logout", "user", target.Handle, fmt.Sprintf("Forced logout for @%s (%d sessions revoked)", target.Handle, revoked), map[string]any{
		"target_user_id":   strconv.FormatInt(target.ID, 10),
		"revoked_sessions": revoked,
	})

	writeJSON(w, http.StatusOK, adminForceLogoutResponse{RevokedSessions: revoked})
}

func (g *gateway) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Instance.DeleteUserAccount(r.Context(), viewer.ID, target.ID); err != nil {
		writeError(w, err)
		return
	}

	g.logAudit(r, viewer, "user.delete", "user", target.Handle, fmt.Sprintf("Deleted user account @%s", target.Handle), map[string]any{
		"target_user_id": strconv.FormatInt(target.ID, 10),
	})

	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleAdminListReports(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	cursor, limit, err := parseCursorAndLimit(r, 30)
	if err != nil {
		writeError(w, err)
		return
	}

	page, err := g.svc.Instance.ListReports(r.Context(), status, cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (g *gateway) handleAdminResolveReport(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	reportID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	var req model.ResolveReportRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	var deletePostFn func(ctx context.Context, postID int64) error
	if g.svc.Tweetypie != nil {
		deletePostFn = g.svc.Tweetypie.AdminDeletePost
	}

	resolved, err := g.svc.Instance.ResolveReport(r.Context(), reportID, viewer.ID, req, deletePostFn)
	if err != nil {
		writeError(w, err)
		return
	}

	g.logAudit(r, viewer, "report.resolve", "report", strconv.FormatInt(reportID, 10), fmt.Sprintf("Resolved report %d with action %s", reportID, req.Action), map[string]any{
		"action":          req.Action,
		"status":          resolved.Status,
		"resolution_note": resolved.ResolutionNote,
	})

	writeJSON(w, http.StatusOK, reportResponse{Report: resolved})
}

func (g *gateway) handleAdminFlushViews(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	var flushed int64
	if g.svc.Engagement != nil {
		var err error
		flushed, err = g.svc.Engagement.FlushViews(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
	}

	g.logAudit(r, viewer, "maintenance.flush_views", "maintenance", "views", fmt.Sprintf("Flushed %d buffered view increments", flushed), map[string]any{
		"affected": flushed,
	})

	writeJSON(w, http.StatusOK, model.MaintenanceResult{
		Action:   "flush_views",
		Affected: flushed,
		Message:  fmt.Sprintf("Flushed %d buffered view increments to PostgreSQL", flushed),
	})
}

func (g *gateway) handleAdminRebuildTimelines(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	var indexed int64
	if g.svc.Timeline != nil {
		var err error
		indexed, err = g.svc.Timeline.RebuildGlobalTimeline(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
	}

	g.logAudit(r, viewer, "maintenance.rebuild_timelines", "maintenance", "timeline:global", fmt.Sprintf("Rebuilt global timeline index (%d posts)", indexed), map[string]any{
		"affected": indexed,
	})

	writeJSON(w, http.StatusOK, model.MaintenanceResult{
		Action:   "rebuild_timelines",
		Affected: indexed,
		Message:  fmt.Sprintf("Rebuilt timeline:global with %d posts", indexed),
	})
}

func (g *gateway) handleAdminPruneSessions(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	pruned, err := g.svc.Instance.PruneExpiredSessions(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}

	g.logAudit(r, viewer, "maintenance.prune_sessions", "maintenance", "sessions", fmt.Sprintf("Pruned %d expired sessions", pruned), map[string]any{
		"affected": pruned,
	})

	writeJSON(w, http.StatusOK, model.MaintenanceResult{
		Action:   "prune_sessions",
		Affected: pruned,
		Message:  fmt.Sprintf("Pruned %d expired session rows", pruned),
	})
}

func (g *gateway) handleAdminExportConfig(w http.ResponseWriter, _ *http.Request) {
	settings := g.svc.Instance.SettingsMasked()
	// Redact secrets completely on export.
	if settings.Policies.SMTPPassword != "" {
		settings.Policies.SMTPPassword = ""
	}

	w.Header().Set("Content-Disposition", `attachment; filename="tersewire-config.json"`)
	writeJSON(w, http.StatusOK, adminConfigExport{
		ExportedAt: time.Now().UTC(),
		Settings:   settings,
		Config:     g.serverConfig(),
	})
}

func (g *gateway) handleAdminListAuditLogs(w http.ResponseWriter, r *http.Request) {
	action := strings.TrimSpace(r.URL.Query().Get("action"))
	cursor, limit, err := parseCursorAndLimit(r, 50)
	if err != nil {
		writeError(w, err)
		return
	}

	page, err := g.svc.Instance.ListAuditLogs(r.Context(), action, cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}
