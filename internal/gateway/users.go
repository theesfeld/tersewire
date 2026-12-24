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
	Requested bool `json:"requested,omitempty"`
}

type updateMySettingsRequest struct {
	IsProtected    *bool   `json:"is_protected"`
	DMPolicy       *string `json:"dm_policy"`
	AutoDeleteDays *int    `json:"auto_delete_days"`
}

type followRequestsResponse struct {
	Requests []model.FollowRequest `json:"requests"`
}

type approveFollowRequestResponse struct {
	Approved bool `json:"approved"`
}

type blockResponse struct {
	Blocking bool `json:"blocking"`
}

type muteResponse struct {
	Muting bool `json:"muting"`
}

func (g *gateway) isProtectedAccountsEnabled() bool {
	if g.svc.Instance == nil {
		return true
	}
	return g.svc.Instance.Policies().EnableProtectedAccounts
}

func (g *gateway) handleGetUser(w http.ResponseWriter, r *http.Request) {
	handle := chi.URLParam(r, "handle")
	user, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	pub := g.svc.Gizmoduck.PublicCopy(user)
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

func (g *gateway) handleUpdateMySettings(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	var req updateMySettingsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	if req.IsProtected != nil && *req.IsProtected && !g.isProtectedAccountsEnabled() {
		writeError(w, model.ErrForbidden("Protected accounts are disabled on this instance"))
		return
	}

	updated, err := g.svc.Gizmoduck.UpdateAccountSettings(r.Context(), viewer.ID, gizmoduck.AccountSettingsPatch{
		IsProtected:    req.IsProtected,
		DMPolicy:       req.DMPolicy,
		AutoDeleteDays: req.AutoDeleteDays,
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

	viewerID := viewerIDFromContext(r.Context())

	// Protected accounts only expose posts to themselves and approved followers.
	if target.IsProtected {
		allowed := viewerID != nil && *viewerID == target.ID
		if !allowed && viewerID != nil && g.svc.Flock != nil {
			if following, fErr := g.svc.Flock.IsFollowing(r.Context(), *viewerID, target.ID); fErr == nil && following {
				allowed = true
			}
		}
		if !allowed {
			writeJSON(w, http.StatusOK, model.CursorPage[model.Post]{
				Items:   []model.Post{},
				HasMore: false,
			})
			return
		}
	}

	page, err := g.svc.Timeline.GetUserTimeline(r.Context(), target.ID, viewerID, tab, cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}

	// On the first page of the "posts" tab, prepend the author's pinned post (deduplicating from chronological items).
	if tab == "posts" && cursor == 0 && target.PinnedPostID != nil && *target.PinnedPostID > 0 {
		pinnedID := *target.PinnedPostID
		if pinned, pErr := g.svc.Tweetypie.GetPost(r.Context(), pinnedID, viewerID); pErr == nil && pinned != nil && pinned.AuthorID == target.ID {
			pinnedCopy := *pinned
			pinnedCopy.IsPinned = true

			merged := make([]model.Post, 0, len(page.Items)+1)
			merged = append(merged, pinnedCopy)
			for _, item := range page.Items {
				if item.ID == pinnedCopy.ID {
					continue
				}
				merged = append(merged, item)
			}
			page.Items = merged
		}
	}

	writeJSON(w, http.StatusOK, page)
}

func (g *gateway) checkSocialGraphAccess(w http.ResponseWriter, r *http.Request, target *model.User, viewerID *int64) bool {
	if target.SuspendedAt != nil {
		writeError(w, model.ErrNotFound("User not found"))
		return false
	}

	var vID int64
	if viewerID != nil {
		vID = *viewerID
	}

	if vID != 0 && vID != target.ID && g.svc.Flock != nil {
		blocked, err := g.svc.Flock.IsBlockedEitherWay(r.Context(), vID, target.ID)
		if err != nil {
			writeError(w, err)
			return false
		}
		if blocked {
			writeJSON(w, http.StatusOK, model.CursorPage[model.User]{
				Items:   []model.User{},
				HasMore: false,
			})
			return false
		}
	}

	if target.IsProtected && g.isProtectedAccountsEnabled() && vID != target.ID {
		allowed := false
		if vID != 0 && g.svc.Flock != nil {
			following, err := g.svc.Flock.IsFollowing(r.Context(), vID, target.ID)
			if err != nil {
				writeError(w, err)
				return false
			}
			allowed = following
		}
		if !allowed {
			writeJSON(w, http.StatusOK, model.CursorPage[model.User]{
				Items:   []model.User{},
				HasMore: false,
			})
			return false
		}
	}

	return true
}

func (g *gateway) handleUserFollowers(w http.ResponseWriter, r *http.Request) {
	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	viewerID := viewerIDFromContext(r.Context())
	if !g.checkSocialGraphAccess(w, r, target, viewerID) {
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

	users, err := g.hydrateOrderedUsers(r.Context(), ids, viewerID)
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

	viewerID := viewerIDFromContext(r.Context())
	if !g.checkSocialGraphAccess(w, r, target, viewerID) {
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

	users, err := g.hydrateOrderedUsers(r.Context(), ids, viewerID)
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

	// Protected accounts require follow approval rather than immediate following.
	if target.IsProtected && g.isProtectedAccountsEnabled() && target.ID != viewer.ID {
		alreadyFollowing, fErr := g.svc.Flock.IsFollowing(r.Context(), viewer.ID, target.ID)
		if fErr != nil {
			writeError(w, fErr)
			return
		}
		if alreadyFollowing {
			writeJSON(w, http.StatusOK, followResponse{Following: true})
			return
		}

		created, reqErr := g.svc.Flock.RequestFollow(r.Context(), viewer.ID, target.ID)
		if reqErr != nil {
			writeError(w, reqErr)
			return
		}
		if created && g.svc.Notifications != nil {
			_ = g.svc.Notifications.Notify(r.Context(), target.ID, viewer.ID, string(model.NotificationFollowRequest), nil)
		}
		writeJSON(w, http.StatusOK, followResponse{Following: false, Requested: true})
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
	_ = g.svc.Flock.CancelFollowRequest(r.Context(), viewer.ID, target.ID)

	if removed && g.svc.Timeline != nil {
		_ = g.svc.Timeline.OnUnfollow(r.Context(), viewer.ID, target.ID)
	}

	writeJSON(w, http.StatusOK, followResponse{Following: false})
}

func (g *gateway) handleListFollowRequests(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	_, limit, err := parseCursorAndLimit(r, 50)
	if err != nil {
		writeError(w, err)
		return
	}

	reqs, err := g.svc.Flock.ListFollowRequests(r.Context(), viewer.ID, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	if reqs == nil {
		reqs = []model.FollowRequest{}
	}

	if len(reqs) > 0 && g.svc.Gizmoduck != nil {
		ids := make([]int64, 0, len(reqs))
		for _, req := range reqs {
			ids = append(ids, req.RequesterID)
		}
		byID, bErr := g.svc.Gizmoduck.BatchGetByIDs(r.Context(), ids)
		if bErr == nil {
			for i := range reqs {
				if u := byID[reqs[i].RequesterID]; u != nil {
					reqs[i].Requester = g.svc.Gizmoduck.PublicCopy(u)
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, followRequestsResponse{Requests: reqs})
}

func (g *gateway) handleApproveFollowRequest(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	handle := chi.URLParam(r, "handle")
	requester, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	approved, err := g.svc.Flock.ApproveFollowRequest(r.Context(), viewer.ID, requester.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	if approved {
		if g.svc.Timeline != nil {
			_ = g.svc.Timeline.OnFollow(r.Context(), requester.ID, viewer.ID)
		}
		if g.svc.Notifications != nil {
			_ = g.svc.Notifications.Notify(r.Context(), requester.ID, viewer.ID, string(model.NotificationFollow), nil)
		}
	}

	writeJSON(w, http.StatusOK, approveFollowRequestResponse{Approved: approved})
}

func (g *gateway) handleDeclineFollowRequest(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok {
		return
	}

	handle := chi.URLParam(r, "handle")
	requester, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Flock.DeclineFollowRequest(r.Context(), viewer.ID, requester.ID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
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
