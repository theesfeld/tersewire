package gateway

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/power"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

func (g *gateway) requirePower(w http.ResponseWriter) bool {
	if g.svc.Power == nil {
		writeError(w, model.NewAppError(http.StatusServiceUnavailable, model.ErrCodeInternal, "Power features service is unavailable"))
		return false
	}
	return true
}

/* ============================================================================
 * Muted Words
 * ============================================================================ */

type mutedWordsResponse struct {
	MutedWords []model.MutedWord `json:"muted_words"`
}

type mutedWordResponse struct {
	MutedWord *model.MutedWord `json:"muted_word"`
}

type addMutedWordRequest struct {
	Phrase        string `json:"phrase"`
	MatchMode     string `json:"match_mode"`
	Scope         string `json:"scope"`
	DurationHours int    `json:"duration_hours"`
}

func (g *gateway) handleListMutedWords(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	words, err := g.svc.Power.ListMutedWords(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	if words == nil {
		words = []model.MutedWord{}
	}

	writeJSON(w, http.StatusOK, mutedWordsResponse{MutedWords: words})
}

func (g *gateway) handleAddMutedWord(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	var req addMutedWordRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	word, err := g.svc.Power.AddMutedWord(r.Context(), viewer.ID, req.Phrase, req.MatchMode, req.Scope, req.DurationHours)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, mutedWordResponse{MutedWord: word})
}

func (g *gateway) handleDeleteMutedWord(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	wordID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Power.DeleteMutedWord(r.Context(), viewer.ID, wordID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

/* ============================================================================
 * Bookmark Folders
 * ============================================================================ */

type bookmarkFoldersResponse struct {
	Folders []model.BookmarkFolder `json:"folders"`
}

type bookmarkFolderResponse struct {
	Folder *model.BookmarkFolder `json:"folder"`
}

type bookmarkFolderRequest struct {
	Name string `json:"name"`
}

type assignBookmarkFolderRequest struct {
	FolderID *string `json:"folder_id"`
}

func (g *gateway) handleListBookmarkFolders(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	folders, err := g.svc.Power.ListBookmarkFolders(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	if folders == nil {
		folders = []model.BookmarkFolder{}
	}

	writeJSON(w, http.StatusOK, bookmarkFoldersResponse{Folders: folders})
}

func (g *gateway) handleCreateBookmarkFolder(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	var req bookmarkFolderRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	folder, err := g.svc.Power.CreateBookmarkFolder(r.Context(), viewer.ID, req.Name)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, bookmarkFolderResponse{Folder: folder})
}

func (g *gateway) handleRenameBookmarkFolder(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	folderID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	var req bookmarkFolderRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	folder, err := g.svc.Power.RenameBookmarkFolder(r.Context(), viewer.ID, folderID, req.Name)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, bookmarkFolderResponse{Folder: folder})
}

func (g *gateway) handleDeleteBookmarkFolder(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	folderID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Power.DeleteBookmarkFolder(r.Context(), viewer.ID, folderID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleAssignBookmarkFolder(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	postID, err := parseSnowflakeParam(r, "post_id")
	if err != nil {
		writeError(w, err)
		return
	}

	var req assignBookmarkFolderRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	var folderID *int64
	if req.FolderID != nil {
		raw := strings.TrimSpace(*req.FolderID)
		if raw != "" && raw != "0" {
			fid, parseErr := snowflake.ParseID(raw)
			if parseErr != nil {
				writeError(w, model.ErrValidation("Invalid folder_id"))
				return
			}
			folderID = &fid
		}
	}

	if err := g.svc.Power.AssignBookmarkFolder(r.Context(), viewer.ID, postID, folderID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

/* ============================================================================
 * Drafts & Scheduled Posts
 * ============================================================================ */

type draftsResponse struct {
	Drafts []model.PostDraft `json:"drafts"`
}

type draftResponse struct {
	Draft *model.PostDraft `json:"draft"`
}

type draftRequest struct {
	Body            string     `json:"body"`
	MediaIDs        []string   `json:"media_ids"`
	InReplyToPostID *string    `json:"in_reply_to_post_id"`
	QuoteOfID       *string    `json:"quote_of_id"`
	PollOptions     []string   `json:"poll_options"`
	PollDurationMin int        `json:"poll_duration_min"`
	ScheduledAt     *time.Time `json:"scheduled_at"`
}

func (req draftRequest) toPowerInput() (power.DraftInput, error) {
	in := power.DraftInput{
		Body:            req.Body,
		MediaIDs:        req.MediaIDs,
		PollOptions:     req.PollOptions,
		PollDurationMin: req.PollDurationMin,
		ScheduledAt:     req.ScheduledAt,
	}
	if req.InReplyToPostID != nil && strings.TrimSpace(*req.InReplyToPostID) != "" {
		pid, err := snowflake.ParseID(strings.TrimSpace(*req.InReplyToPostID))
		if err != nil {
			return power.DraftInput{}, model.ErrValidation("Invalid in_reply_to_post_id")
		}
		in.InReplyToPostID = &pid
	}
	if req.QuoteOfID != nil && strings.TrimSpace(*req.QuoteOfID) != "" {
		qid, err := snowflake.ParseID(strings.TrimSpace(*req.QuoteOfID))
		if err != nil {
			return power.DraftInput{}, model.ErrValidation("Invalid quote_of_id")
		}
		in.QuoteOfID = &qid
	}
	return in, nil
}

func (g *gateway) handleListDrafts(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	drafts, err := g.svc.Power.ListDrafts(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	if drafts == nil {
		drafts = []model.PostDraft{}
	}

	writeJSON(w, http.StatusOK, draftsResponse{Drafts: drafts})
}

func (g *gateway) handleCreateDraft(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	var req draftRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	in, err := req.toPowerInput()
	if err != nil {
		writeError(w, err)
		return
	}

	draft, err := g.svc.Power.CreateDraft(r.Context(), viewer.ID, in)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, draftResponse{Draft: draft})
}

func (g *gateway) handleUpdateDraft(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	draftID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	var req draftRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	in, err := req.toPowerInput()
	if err != nil {
		writeError(w, err)
		return
	}

	draft, err := g.svc.Power.UpdateDraft(r.Context(), viewer.ID, draftID, in)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, draftResponse{Draft: draft})
}

func (g *gateway) handleDeleteDraft(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	draftID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Power.DeleteDraft(r.Context(), viewer.ID, draftID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

/* ============================================================================
 * Chronological Lists & Pinned Lists
 * ============================================================================ */

type listsResponse struct {
	Lists []model.UserList `json:"lists"`
}

type listResponse struct {
	List *model.UserList `json:"list"`
}

type listDetailResponse struct {
	List    *model.UserList `json:"list"`
	Members []model.User    `json:"members"`
}

type createListRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	IsPrivate   bool   `json:"is_private"`
}

type updateListRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	IsPrivate   *bool   `json:"is_private"`
}

func (g *gateway) hydrateListOwners(ctx context.Context, lists []model.UserList) {
	if len(lists) == 0 || g.svc.Gizmoduck == nil {
		return
	}
	ids := make([]int64, 0, len(lists))
	seen := make(map[int64]struct{}, len(lists))
	for _, l := range lists {
		if _, ok := seen[l.OwnerID]; !ok {
			seen[l.OwnerID] = struct{}{}
			ids = append(ids, l.OwnerID)
		}
	}
	owners, err := g.svc.Gizmoduck.BatchGetByIDs(ctx, ids)
	if err != nil {
		return
	}
	for i := range lists {
		if u, ok := owners[lists[i].OwnerID]; ok && u != nil {
			lists[i].Owner = g.svc.Gizmoduck.PublicCopy(u)
		}
	}
}

func (g *gateway) handleListLists(w http.ResponseWriter, r *http.Request) {
	if !g.requirePower(w) {
		return
	}

	viewerID := viewerIDFromContext(r.Context())
	ownerHandle := strings.TrimSpace(r.URL.Query().Get("owner"))

	var ownerID int64
	if ownerHandle != "" {
		target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), ownerHandle)
		if err != nil {
			writeError(w, err)
			return
		}
		ownerID = target.ID
	} else {
		viewer, ok := requireViewer(w, r)
		if !ok {
			return
		}
		ownerID = viewer.ID
	}

	lists, err := g.svc.Power.ListUserLists(r.Context(), ownerID, viewerID)
	if err != nil {
		writeError(w, err)
		return
	}
	if lists == nil {
		lists = []model.UserList{}
	}
	g.hydrateListOwners(r.Context(), lists)

	writeJSON(w, http.StatusOK, listsResponse{Lists: lists})
}

func (g *gateway) handleListPinnedLists(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	lists, err := g.svc.Power.ListPinnedLists(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	if lists == nil {
		lists = []model.UserList{}
	}
	g.hydrateListOwners(r.Context(), lists)

	writeJSON(w, http.StatusOK, listsResponse{Lists: lists})
}

func (g *gateway) handleCreateList(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	var req createListRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	list, err := g.svc.Power.CreateList(r.Context(), viewer.ID, req.Name, req.Description, req.IsPrivate)
	if err != nil {
		writeError(w, err)
		return
	}
	list.Owner = g.svc.Gizmoduck.PublicCopy(viewer)

	writeJSON(w, http.StatusCreated, listResponse{List: list})
}

func (g *gateway) handleGetList(w http.ResponseWriter, r *http.Request) {
	if !g.requirePower(w) {
		return
	}

	listID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	viewerID := viewerIDFromContext(r.Context())
	list, err := g.svc.Power.GetList(r.Context(), listID, viewerID)
	if err != nil {
		writeError(w, err)
		return
	}

	if g.svc.Gizmoduck != nil {
		if owners, oErr := g.svc.Gizmoduck.BatchGetByIDs(r.Context(), []int64{list.OwnerID}); oErr == nil {
			if u := owners[list.OwnerID]; u != nil {
				list.Owner = g.svc.Gizmoduck.PublicCopy(u)
			}
		}
	}

	memberIDs, err := g.svc.Power.ListMemberIDs(r.Context(), listID, viewerID)
	if err != nil {
		writeError(w, err)
		return
	}

	members, err := g.hydrateOrderedUsers(r.Context(), memberIDs, viewerID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, listDetailResponse{
		List:    list,
		Members: members,
	})
}

func (g *gateway) handleUpdateList(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	listID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	var req updateListRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	existing, err := g.svc.Power.GetList(r.Context(), listID, &viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	name := existing.Name
	if req.Name != nil {
		name = *req.Name
	}
	description := existing.Description
	if req.Description != nil {
		description = *req.Description
	}
	isPrivate := existing.IsPrivate
	if req.IsPrivate != nil {
		isPrivate = *req.IsPrivate
	}

	updated, err := g.svc.Power.UpdateList(r.Context(), viewer.ID, listID, name, description, isPrivate)
	if err != nil {
		writeError(w, err)
		return
	}
	updated.Owner = g.svc.Gizmoduck.PublicCopy(viewer)

	writeJSON(w, http.StatusOK, listResponse{List: updated})
}

func (g *gateway) handleDeleteList(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	listID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Power.DeleteList(r.Context(), viewer.ID, listID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleAddListMember(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	listID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Power.AddListMember(r.Context(), viewer.ID, listID, target.ID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleRemoveListMember(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	listID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	handle := chi.URLParam(r, "handle")
	target, err := g.svc.Gizmoduck.GetByHandle(r.Context(), handle)
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Power.RemoveListMember(r.Context(), viewer.ID, listID, target.ID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handlePinList(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	listID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Power.PinList(r.Context(), viewer.ID, listID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleUnpinList(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	listID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Power.UnpinList(r.Context(), viewer.ID, listID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (g *gateway) handleListTimeline(w http.ResponseWriter, r *http.Request) {
	if !g.requirePower(w) {
		return
	}

	listID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	cursor, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	viewerID := viewerIDFromContext(r.Context())
	ids, nextCursor, hasMore, err := g.svc.Power.GetListTimelinePostIDs(r.Context(), listID, viewerID, cursor, limit)
	if err != nil {
		writeError(w, err)
		return
	}

	items := []model.Post{}
	if len(ids) > 0 {
		hydrated, hydErr := g.svc.Tweetypie.HydrateOrdered(r.Context(), ids, viewerID)
		if hydErr != nil {
			writeError(w, hydErr)
			return
		}
		if hydrated != nil {
			items = hydrated
		}
	}

	if viewerID != nil && len(items) > 0 {
		if filtered, fErr := g.svc.Power.FilterPosts(r.Context(), *viewerID, items, model.MutedWordScopeTimelines); fErr == nil {
			items = filtered
		}
	}

	page := model.CursorPage[model.Post]{
		Items:   items,
		HasMore: hasMore,
	}
	if hasMore && nextCursor > 0 {
		page.NextCursor = strconv.FormatInt(nextCursor, 10)
	}
	writeJSON(w, http.StatusOK, page)
}

/* ============================================================================
 * Starter Packs
 * ============================================================================ */

type starterPacksResponse struct {
	StarterPacks []model.StarterPack `json:"starter_packs"`
}

type starterPackResponse struct {
	StarterPack *model.StarterPack `json:"starter_pack"`
}

type createStarterPackRequest struct {
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	MemberHandles []string `json:"member_handles"`
	MemberIDs     []string `json:"member_ids"`
}

type followAllStarterPackResponse struct {
	Followed  int `json:"followed"`
	Requested int `json:"requested"`
}

func (g *gateway) hydrateStarterPack(ctx context.Context, pack *model.StarterPack, memberIDs []int64, viewerID *int64) {
	if pack == nil || g.svc.Gizmoduck == nil {
		return
	}

	ids := make([]int64, 0, len(memberIDs)+1)
	ids = append(ids, pack.OwnerID)
	ids = append(ids, memberIDs...)

	byID, err := g.svc.Gizmoduck.BatchGetByIDs(ctx, ids)
	if err != nil {
		return
	}
	if owner := byID[pack.OwnerID]; owner != nil {
		pack.Owner = g.svc.Gizmoduck.PublicCopy(owner)
	}

	members := make([]*model.User, 0, len(memberIDs))
	for _, mid := range memberIDs {
		if u := byID[mid]; u != nil {
			members = append(members, g.svc.Gizmoduck.PublicCopy(u))
		}
	}
	pack.Members = members

	if viewerID != nil && g.svc.Flock != nil {
		toAnnotate := make([]*model.User, 0, len(members)+1)
		if pack.Owner != nil {
			toAnnotate = append(toAnnotate, pack.Owner)
		}
		toAnnotate = append(toAnnotate, members...)
		if len(toAnnotate) > 0 {
			_ = g.svc.Flock.AnnotateUsers(ctx, viewerID, toAnnotate)
		}
	}
}

func (g *gateway) handleListStarterPacks(w http.ResponseWriter, r *http.Request) {
	if !g.requirePower(w) {
		return
	}

	_, limit, err := parseCursorAndLimit(r, defaultPageLimit)
	if err != nil {
		writeError(w, err)
		return
	}

	packs, err := g.svc.Power.ListStarterPacks(r.Context(), limit)
	if err != nil {
		writeError(w, err)
		return
	}
	if packs == nil {
		packs = []model.StarterPack{}
	}

	if len(packs) > 0 && g.svc.Gizmoduck != nil {
		ownerIDs := make([]int64, 0, len(packs))
		seen := make(map[int64]struct{}, len(packs))
		for _, p := range packs {
			if _, ok := seen[p.OwnerID]; !ok {
				seen[p.OwnerID] = struct{}{}
				ownerIDs = append(ownerIDs, p.OwnerID)
			}
		}
		if owners, oErr := g.svc.Gizmoduck.BatchGetByIDs(r.Context(), ownerIDs); oErr == nil {
			for i := range packs {
				if u := owners[packs[i].OwnerID]; u != nil {
					packs[i].Owner = g.svc.Gizmoduck.PublicCopy(u)
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, starterPacksResponse{StarterPacks: packs})
}

func (g *gateway) handleCreateStarterPack(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	var req createStarterPackRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	memberIDs := make([]int64, 0, len(req.MemberHandles)+len(req.MemberIDs))
	if len(req.MemberHandles) > 0 {
		cleanHandles := make([]string, 0, len(req.MemberHandles))
		for _, h := range req.MemberHandles {
			h = strings.TrimPrefix(strings.TrimSpace(h), "@")
			if h != "" {
				cleanHandles = append(cleanHandles, h)
			}
		}
		if len(cleanHandles) > 0 {
			byHandle, err := g.svc.Gizmoduck.BatchGetByHandles(r.Context(), cleanHandles)
			if err != nil {
				writeError(w, err)
				return
			}
			for _, h := range cleanHandles {
				if u, found := byHandle[strings.ToLower(h)]; found && u != nil {
					memberIDs = append(memberIDs, u.ID)
				}
			}
		}
	}
	for _, raw := range req.MemberIDs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		id, parseErr := snowflake.ParseID(trimmed)
		if parseErr != nil {
			writeError(w, model.ErrValidation("Invalid member_id"))
			return
		}
		memberIDs = append(memberIDs, id)
	}

	pack, err := g.svc.Power.CreateStarterPack(r.Context(), viewer.ID, req.Name, req.Description, memberIDs)
	if err != nil {
		writeError(w, err)
		return
	}

	g.hydrateStarterPack(r.Context(), pack, memberIDs, &viewer.ID)
	writeJSON(w, http.StatusCreated, starterPackResponse{StarterPack: pack})
}

func (g *gateway) handleGetStarterPack(w http.ResponseWriter, r *http.Request) {
	if !g.requirePower(w) {
		return
	}

	slug := chi.URLParam(r, "slug")
	pack, memberIDs, err := g.svc.Power.GetStarterPack(r.Context(), slug)
	if err != nil {
		writeError(w, err)
		return
	}

	g.hydrateStarterPack(r.Context(), pack, memberIDs, viewerIDFromContext(r.Context()))
	writeJSON(w, http.StatusOK, starterPackResponse{StarterPack: pack})
}

func (g *gateway) handleFollowAllStarterPack(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	slug := chi.URLParam(r, "slug")
	_, memberIDs, err := g.svc.Power.GetStarterPack(r.Context(), slug)
	if err != nil {
		writeError(w, err)
		return
	}

	if len(memberIDs) == 0 {
		writeJSON(w, http.StatusOK, followAllStarterPackResponse{})
		return
	}

	membersByID, err := g.svc.Gizmoduck.BatchGetByIDs(r.Context(), memberIDs)
	if err != nil {
		writeError(w, err)
		return
	}

	protectedEnabled := g.isProtectedAccountsEnabled()
	followed := 0
	requested := 0

	for _, mid := range memberIDs {
		if mid == viewer.ID {
			continue
		}
		target := membersByID[mid]
		if target == nil || target.SuspendedAt != nil {
			continue
		}

		if target.IsProtected && protectedEnabled {
			alreadyFollowing, _ := g.svc.Flock.IsFollowing(r.Context(), viewer.ID, target.ID)
			if alreadyFollowing {
				continue
			}
			created, reqErr := g.svc.Flock.RequestFollow(r.Context(), viewer.ID, target.ID)
			if reqErr == nil && created {
				requested++
				if g.svc.Notifications != nil {
					_ = g.svc.Notifications.Notify(r.Context(), target.ID, viewer.ID, string(model.NotificationFollowRequest), nil)
				}
			}
			continue
		}

		created, fErr := g.svc.Flock.Follow(r.Context(), viewer.ID, target.ID)
		if fErr == nil && created {
			followed++
			if g.svc.Timeline != nil {
				_ = g.svc.Timeline.OnFollow(r.Context(), viewer.ID, target.ID)
			}
			if g.svc.Notifications != nil {
				_ = g.svc.Notifications.Notify(r.Context(), target.ID, viewer.ID, string(model.NotificationFollow), nil)
			}
		}
	}

	writeJSON(w, http.StatusOK, followAllStarterPackResponse{
		Followed:  followed,
		Requested: requested,
	})
}

func (g *gateway) handleDeleteStarterPack(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	packID, err := parseSnowflakeParam(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}

	if err := g.svc.Power.DeleteStarterPack(r.Context(), viewer.ID, packID); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

/* ============================================================================
 * Timeline Read-Position Markers
 * ============================================================================ */

type timelineMarkerResponse struct {
	Marker *model.TimelineMarker `json:"marker"`
}

type upsertTimelineMarkerRequest struct {
	FeedKey        string `json:"feed_key"`
	LastReadPostID string `json:"last_read_post_id"`
}

func (g *gateway) handleGetTimelineMarker(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	feed := strings.TrimSpace(r.URL.Query().Get("feed"))
	if feed == "" {
		feed = strings.TrimSpace(r.URL.Query().Get("feed_key"))
	}
	if feed == "" {
		writeError(w, model.ErrValidation("feed query parameter is required"))
		return
	}

	marker, err := g.svc.Power.GetMarker(r.Context(), viewer.ID, feed)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, timelineMarkerResponse{Marker: marker})
}

func (g *gateway) handlePutTimelineMarker(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	var req upsertTimelineMarkerRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}

	postID, err := snowflake.ParseID(strings.TrimSpace(req.LastReadPostID))
	if err != nil {
		writeError(w, model.ErrValidation("Invalid last_read_post_id"))
		return
	}

	marker, err := g.svc.Power.UpsertMarker(r.Context(), viewer.ID, req.FeedKey, postID)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, timelineMarkerResponse{Marker: marker})
}

/* ============================================================================
 * Self-Service Portable JSON Account Export
 * ============================================================================ */

func (g *gateway) handleAccountExport(w http.ResponseWriter, r *http.Request) {
	viewer, ok := requireViewer(w, r)
	if !ok || !g.requirePower(w) {
		return
	}

	export, err := g.svc.Power.ExportAccountData(r.Context(), viewer.ID)
	if err != nil {
		writeError(w, err)
		return
	}

	w.Header().Set("Content-Disposition", `attachment; filename="tersewire-export.json"`)
	writeJSON(w, http.StatusOK, export)
}
