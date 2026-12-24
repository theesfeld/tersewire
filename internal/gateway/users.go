package gateway

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/theesfeld/tersewire/internal/gizmoduck"
	"github.com/theesfeld/tersewire/internal/model"
)

type updateMeRequest struct {
	DisplayName *string `json:"display_name"`
	Bio         *string `json:"bio"`
	Location    *string `json:"location"`
	AvatarURL   *string `json:"avatar_url"`
	BannerURL   *string `json:"banner_url"`
	Website     *string `json:"website"`
	URL         *string `json:"url"`
}

type followResponse struct {
	Following bool `json:"following"`
}

type blockResponse struct {
	Blocking bool `json:"blocking"`
}

type muteResponse struct {
	Muting bool `json:"muting"`
}

func (g *gateway) handleGetUser(w http.ResponseWriter, r *http.Request) {
	handle := chi.URLParam(r, "handle")
	user, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	pub := user.PublicCopy()
	if viewerID := viewerIDFromContext(r.Context()); viewerID != nil && g.svc.Flock != nil {
		_ = g.svc.Flock.AnnotateUsers(r.Context(), viewerID, []*model.User{pub})
	}

	writeJSON(w, http.StatusOK, userResponse{User: pub})
}

func (g *gateway) handleUpdateMe(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	var req updateMeRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	// Enforce strict no-bio-links invariant even if a caller attempts to smuggle website/url fields.
	if (req.Website != nil && strings.TrimSpace(*req.Website) != "") ||
		(req.URL != nil && strings.TrimSpace(*req.URL) != "") {
		writeError(w, model.ErrBioLinksForbidden())
		return
	}

	updated, err := g.svc.Gizmoduck.UpdateProfile(r.Context(), viewer.ID, gizmoduck.ProfilePatch{
		DisplayName: req.DisplayName,
		Bio:         req.Bio,
		Location:    req.Location,
		AvatarURL:   req.AvatarURL,
		BannerURL:   req.BannerURL,
	})
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, userResponse{User: updated})
}

func (g *gateway) handleUserPosts(w http.ResponseWriter, r *http.Request) {
	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}
	tab := strings.TrimSpace(r.URL.Query().Get("tab"))
	if tab == "" {
		tab = "posts"
	}

	page, err := g.svc.Timeline.GetUserTimeline(r.Context(), target.ID, viewerIDFromContext(r.Context()), tab, cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, page)
}

func (g *gateway) handleUserFollowers(w http.ResponseWriter, r *http.Request) {
	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	ids, nextCursor, hasMore, err := g.svc.Flock.ListFollowerIDs(r.Context(), target.ID, cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}

	users, err := g.hydrateOrderedUsers(r.Context(), ids, viewerIDFromContext(r.Context()))
	if err != nil {
		writeError(w, err)
		return
	}

	page := model.CursorPage[model.User]{
		Items:   users,
		HasMore: hasMore,
	}
	if hasMore && nextCursor > 0 {
		page.NextCursor = strconv.FormatInt(nextCursor, 10)
	}
	writeJSON(w, http.StatusOK, page)
}

func (g *gateway) handleUserFollowing(w http.ResponseWriter, r *http.Request) {
	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	ids, nextCursor, hasMore, err := g.svc.Flock.ListFollowingIDs(r.Context(), target.ID, cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}

	users, err := g.hydrateOrderedUsers(r.Context(), ids, viewerIDFromContext(r.Context()))
	if err != nil {
		writeError(w, err)
		return
	}

	page := model.CursorPage[model.User]{
		Items:   users,
		HasMore: hasMore,
	}
	if hasMore && nextCursor > 0 {
		page.NextCursor = strconv.FormatInt(nextCursor, 10)
	}
	writeJSON(w, http.StatusOK, page)
}

func (g *gateway) handleMyMuted(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	allIDs, err := g.svc.Flock.ListMutedIDs(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	g.respondPaginatedUserIDs(w, r, allIDs, &viewer.ID, cursor, limit)
}

func (g *gateway) handleMyBlocked(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	allIDs, err := g.svc.Flock.ListBlockedIDs(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	g.respondPaginatedUserIDs(w, r, allIDs, &viewer.ID, cursor, limit)
}

func (g *gateway) respondPaginatedUserIDs(w http.ResponseWriter, r *http.Request, allIDs []int64, viewerID *int64, cursor int64, limit int) {
	slice := allIDs
	if cursor > 0 {
		idx := -1
		for i, id := range allIDs {
			if id == cursor {
				idx = i
				break
			}
		}
		if idx >= 0 {
			slice = allIDs[idx+1:]
		} else {
			slice = nil
		}
	}

	hasMore := len(slice) > limit
	if hasMore {
		slice = slice[:limit]
	}

	users, err := g.hydrateOrderedUsers(r.Context(), slice, viewerID)
	if err != nil {
		writeError(w, err)
		return
	}

	page := model.CursorPage[model.User]{
		Items:   users,
		HasMore: hasMore,
	}
	if hasMore && len(slice) > 0 {
		page.NextCursor = strconv.FormatInt(slice[len(slice)-1], 10)
	}
	writeJSON(w, http.StatusOK, page)
}

func (g *gateway) handleFollow(w http.ResponseWriter, r *http.Request) {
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

	created, err := g.svc.Flock.Follow(r.Context(), viewer.ID, target.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	if created {
		if g.svc.Timeline != nil {
			_ = g.svc.Timeline.OnFollow(r.Context(), viewer.ID, target.ID)
		}
		if g.svc.Notifications != nil {
			_ = g.svc.Notifications.Notify(r.Context(), target.ID, viewer.ID, string(model.NotificationFollow), nil)
		}
	}

	writeJSON(w, http.StatusOK, followResponse{Following: true})
}

func (g *gateway) handleUnfollow(w http.ResponseWriter, r *http.Request) {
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

	removed, err := g.svc.Flock.Unfollow(r.Context(), viewer.ID, target.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	if removed && g.svc.Timeline != nil {
		_ = g.svc.Timeline.OnUnfollow(r.Context(), viewer.ID, target.ID)
	}

	writeJSON(w, http.StatusOK, followResponse{Following: false})
}

func (g *gateway) handleBlock(w http.ResponseWriter, r *http.Request) {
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

	if err := g.svc.Flock.Block(r.Context(), viewer.ID, target.ID); err != nil {
		writeError(w, err)
		return
	}

	if g.svc.Timeline != nil {
		_ = g.svc.Timeline.OnUnfollow(r.Context(), viewer.ID, target.ID)
		_ = g.svc.Timeline.OnUnfollow(r.Context(), target.ID, viewer.ID)
	}

	writeJSON(w, http.StatusOK, blockResponse{Blocking: true})
}

func (g *gateway) handleUnblock(w http.ResponseWriter, r *http.Request) {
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

	if err := g.svc.Flock.Unblock(r.Context(), viewer.ID, target.ID); err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, blockResponse{Blocking: false})
}

func (g *gateway) handleMute(w http.ResponseWriter, r *http.Request) {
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

	if err := g.svc.Flock.Mute(r.Context(), viewer.ID, target.ID); err != nil {
		writeError(w, err)
		return
	}

	if g.svc.Timeline != nil {
		_ = g.svc.Timeline.OnUnfollow(r.Context(), viewer.ID, target.ID)
	}

	writeJSON(w, http.StatusOK, muteResponse{Muting: true})
}

func (g *gateway) handleUnmute(w http.ResponseWriter, r *http.Request) {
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

	if err := g.svc.Flock.Unmute(r.Context(), viewer.ID, target.ID); err != nil {
		writeError(w, err)
		return
	}

	if g.svc.Timeline != nil {
		_ = g.svc.Timeline.OnUnfollow(r.Context(), viewer.ID, target.ID)
	}

	writeJSON(w, http.StatusOK, muteResponse{Muting: false})
}

func (g *gateway) hydrateOrderedUsers(ctx context.Context, ids []int64, viewerID *int64) ([]model.User, error) {
	if len(ids) == 0 {
		return []model.User{}, nil
	}

	byID, err := g.svc.Gizmoduck.BatchGetByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}

	orderedPtrs := make([]*model.User, 0, len(ids))
	for _, id := range ids {
		if u, ok := byID[id]; ok && u != nil {
			cp := *u
			orderedPtrs = append(orderedPtrs, &cp)
		}
	}

	if viewerID != nil && len(orderedPtrs) > 0 && g.svc.Flock != nil {
		_ = g.svc.Flock.AnnotateUsers(ctx, viewerID, orderedPtrs)
	}

	out := make([]model.User, len(orderedPtrs))
	for i, u := range orderedPtrs {
		out[i] = *u
	}
	return out, nil
}
